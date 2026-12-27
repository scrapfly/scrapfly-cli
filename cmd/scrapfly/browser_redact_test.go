package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scrapfly/scrapfly-cli/internal/cdp/cdptest"
	"github.com/scrapfly/scrapfly-cli/internal/sessiond"
)

// redactSecrets are the fake credentials a ws_url carries: one per URLSecretParams entry.
var redactSecrets = []struct{ param, value string }{
	{"api_key", "fake-api-key"},
	{"vault_key", "fake-vault-key"},
	{"vnc_password", "fake-vnc-pass"},
	{"rtc_password", "fake-rtc-pass"},
	{"key", "fake-key"},
	{"byop_proxy", "http://user:fake-proxy-pass@httpbin.dev"},
}

// credentialQuery is the query of the URL the tests print, in the order the user typed it.
func credentialQuery() string {
	var parts []string
	for _, s := range redactSecrets {
		parts = append(parts, s.param+"="+url.QueryEscape(s.value))
	}
	return strings.Join(parts, "&") + "&session=s1"
}

// redactRows are the ways the opt-in is given: the --redact flag, SCRAPFLY_REDACT, or neither.
var redactRows = []struct {
	name   string
	args   []string
	env    *string
	masked bool
}{
	{"unset", nil, nil, false},
	{"empty variable", nil, ptr(""), false},
	{"variable 0", nil, ptr("0"), false},
	{"variable false", nil, ptr("false"), false},
	{"variable FALSE", nil, ptr("FALSE"), false},
	{"variable 1", nil, ptr("1"), true},
	{"variable true", nil, ptr("true"), true},
	{"variable yes", nil, ptr("yes"), true},
	{"variable on", nil, ptr("on"), true},
	{"variable unreadable", nil, ptr("masked please"), true},
	{"flag", []string{"--redact"}, nil, true},
	{"flag over variable 0", []string{"--redact"}, ptr("0"), true},
}

func ptr(s string) *string { return &s }

// setRedactEnv sets SCRAPFLY_REDACT for the test, or leaves it unset when env is nil.
func setRedactEnv(t *testing.T, env *string) {
	t.Helper()
	t.Setenv("SCRAPFLY_NO_UPDATE_CHECK", "1")
	t.Setenv("SCRAPFLY_REDACT", "")
	if env == nil {
		os.Unsetenv("SCRAPFLY_REDACT")
		return
	}
	t.Setenv("SCRAPFLY_REDACT", *env)
}

// requireNoSecret fails when text holds one of redactSecrets' values.
func requireNoSecret(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range redactSecrets {
		if strings.Contains(text, s.value) || strings.Contains(text, url.QueryEscape(s.value)) {
			t.Errorf("%s holds the %s value:\n%s", what, s.param, text)
		}
	}
}

// redactArgs point the CLI at the fake browser and at an API that fails the test when reached, with the fake key.
func redactArgs(flags *rootFlags, rest ...string) []string {
	return append([]string{"--api-key", "fake-api-key", "--host", flags.host, "--browser-host", flags.browserHost}, rest...)
}

// readyEnvelope is the stdout of browser execute once it is attached: the JSON envelope with its fields in order.
func readyEnvelope(wsURL string) string {
	quoted, _ := json.Marshal(wsURL)
	return fmt.Sprintf("{\n  \"success\": true,\n  \"product\": \"browser.execute.ready\",\n  \"data\": {\n    \"run_id\": \"run-1\",\n"+
		"    \"session_id\": \"\",\n    \"target_id\": \"T1\",\n    \"ws_url\": %s\n  }\n}\n", quoted)
}

const maskedQuery = "api_key=REDACTED&byop_proxy=REDACTED&key=REDACTED&rtc_password=REDACTED&session=s1&vault_key=REDACTED&vnc_password=REDACTED"

func TestBrowserExecuteWSURL(t *testing.T) {
	for _, row := range redactRows {
		t.Run(row.name, func(t *testing.T) {
			setRedactEnv(t, row.env)
			browser := &cdptest.Browser{RunID: "run-1"}
			flags := browserTestFlags(t, browser)
			script := filepath.Join(t.TempDir(), "actions.jsonl")
			if err := os.WriteFile(script, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			wsURL := flags.browserHost + "?" + credentialQuery()
			want := readyEnvelope(wsURL)
			if row.masked {
				want = readyEnvelope(flags.browserHost + "?" + maskedQuery)
			}
			args := redactArgs(flags, append([]string{"browser", "execute", "--script", script, "--ws", wsURL}, row.args...)...)

			var err error
			stdout, stderr := captureStdio(t, func() { err = execute(args) })

			if err != nil {
				t.Fatalf("execute: %v", err)
			}
			query := upgradeQuery(t, browser)
			for _, secret := range redactSecrets {
				if query.Get(secret.param) != secret.value {
					t.Errorf("upgrade changed %s", secret.param)
				}
			}
			if stdout != want {
				t.Errorf("stdout =\n%s\nwant\n%s", stdout, want)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want nothing", stderr)
			}
			if row.masked {
				requireNoSecret(t, "stdout", stdout)
			}
		})
	}
}

func TestBrowserExecuteFailure(t *testing.T) {
	for _, tc := range []struct{ name, message string }{
		{"dial", "cdp dial:"},
		{"unblock", "unblock request failed"},
		{"unblock with a user", "/unblock?key=REDACTED"},
	} {
		for _, row := range redactRows {
			t.Run(tc.name+"/"+row.name, func(t *testing.T) {
				setRedactEnv(t, row.env)
				var reached atomic.Bool
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch tc.name {
					case "dial":
						reached.Store(r.Header.Get("Upgrade") == "websocket" && r.URL.Query().Get("api_key") == "fake-api-key")
					case "unblock with a user":
						reached.Store(r.Method == "POST" && r.URL.Path == "/unblock" && r.URL.Query().Get("key") == "fake-api-key")
					default:
						reached.Store(r.Method == "POST" && r.URL.Path == "/unblock" && r.URL.RawQuery == "" && r.Header.Get("Authorization") == "Bearer fake-api-key")
					}
					panic(http.ErrAbortHandler)
				}))
				defer server.Close()
				flags := browserTestFlags(t, &cdptest.Browser{})
				flags.browserHost = server.URL
				if tc.name == "unblock with a user" {
					flags.browserHost = withUser(server.URL)
				}
				args := []string{"browser", "execute"}
				if tc.name == "dial" {
					args = append(args, "--ws", "ws"+strings.TrimPrefix(server.URL, "http")+"?"+credentialQuery())
				} else {
					args = append(args, "--url", browserTestPage, "--unblock")
				}
				var err error
				stdout, stderr := captureStdio(t, func() {
					err = execute(redactArgs(flags, append(args, row.args...)...))
				})
				if !reached.Load() || err == nil || !strings.Contains(stderr, tc.message) {
					t.Fatalf("reached=%v, error=%v, stderr=%q", reached.Load(), err, stderr)
				}
				requireNoSecret(t, "stdout", stdout)
				requireNoSecret(t, "stderr", stderr)
			})
		}
	}
}

func startSession(t *testing.T, flags *rootFlags, wsURL string) string {
	t.Helper()
	const sid = "redact-status"
	ready := make(chan struct{})
	done := make(chan error, 1)
	ctx := t.Context()
	go func() {
		done <- sessiond.Serve(ctx, sid, wsURL, nil, "", flags.timeout, func(_, _ string) {
			close(ready)
		})
	}()
	select {
	case err := <-done:
		t.Fatalf("session startup: %v", err)
	case <-ready:
	}
	t.Cleanup(func() {
		if err := <-done; err != nil {
			t.Errorf("session shutdown: %v", err)
		}
	})
	return sid
}

func TestBrowserStatusOffline(t *testing.T) {
	for _, row := range redactRows {
		if !row.masked {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			setRedactEnv(t, row.env)
			flags := browserTestFlags(t, &cdptest.Browser{})
			const sid = "offline"
			_, path, err := sessiond.PathsFor(sid)
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(sessiond.Meta{SessionID: sid, WSURL: flags.browserHost + "?" + credentialQuery()})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"browser", "--session", sid, "status"}, row.args...)
			stdout, stderr := captureStdio(t, func() {
				if err := execute(redactArgs(flags, args...)); err != nil {
					t.Error(err)
				}
			})
			if !strings.Contains(stdout, `"alive": false`) || !strings.Contains(stdout, "vault_key=REDACTED") {
				t.Errorf("offline status = %s", stdout)
			}
			requireNoSecret(t, "stdout", stdout)
			requireNoSecret(t, "stderr", stderr)
		})
	}
}

func TestBrowserStatusWSURL(t *testing.T) {
	for _, row := range redactRows {
		t.Run(row.name, func(t *testing.T) {
			setRedactEnv(t, row.env)
			browser := &cdptest.Browser{RunID: "run-1"}
			flags := browserTestFlags(t, browser)
			wsURL := flags.browserHost + "?" + credentialQuery()
			sid := startSession(t, flags, wsURL)
			meta, err := sessiond.LoadMeta(sid)
			if err != nil {
				t.Fatal(err)
			}
			want := flags.browserHost + "?api_key=fake-api-key&byop_proxy=http%3A%2F%2Fuser%3Afake-proxy-pass%40httpbin.dev&key=fake-key&rtc_password=fake-rtc-pass&session=s1&vnc_password=fake-vnc-pass"
			if row.masked {
				want = flags.browserHost + "?api_key=REDACTED&byop_proxy=REDACTED&key=REDACTED&rtc_password=REDACTED&session=s1&vnc_password=REDACTED"
			}
			if meta.WSURL != flags.browserHost+"?api_key=fake-api-key&byop_proxy=http%3A%2F%2Fuser%3Afake-proxy-pass%40httpbin.dev&key=fake-key&rtc_password=fake-rtc-pass&session=s1&vnc_password=fake-vnc-pass" {
				t.Fatalf("the session stored %q, want the URL without its vault key", meta.WSURL)
			}

			stdout, stderr := captureStdio(t, func() {
				if err := execute(redactArgs(flags, append([]string{"browser", "--session", sid, "status"}, row.args...)...)); err != nil {
					t.Errorf("status: %v", err)
				}
			})

			started, _ := json.Marshal(meta.StartedAt)
			quoted, _ := json.Marshal(want)
			expected := fmt.Sprintf(`{
  "success": true,
  "product": "browser.status",
  "data": {
    "alive": true,
    "pid": %d,
    "session_id": %q,
    "started_at": %s,
    "ws_url": %s
  }
}
`, meta.PID, meta.SessionID, started, quoted)
			if stdout != expected {
				t.Errorf("status = %q, want %q", stdout, expected)
			}
			if stderr != "" {
				t.Errorf("stderr = %q, want nothing", stderr)
			}
			if row.masked {
				requireNoSecret(t, "stdout", stdout)
			}
		})
	}
}

// TestBrowserConnectableURL checks that browser <url> and browser <url> --unblock print the URL with its key, with or without the opt-in.
func TestBrowserConnectableURL(t *testing.T) {
	unblock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"ws_url":"wss://browser.web-scraping.dev/?api_key=fake-api-key&session=s1","session_id":"s1","run_id":"run-1"}`)
	}))
	t.Cleanup(unblock.Close)
	for _, row := range []struct {
		name string
		env  *string
	}{{"unset", nil}, {"variable 1", ptr("1")}} {
		t.Run("browser/"+row.name, func(t *testing.T) {
			setRedactEnv(t, row.env)
			flags := browserTestFlags(t, &cdptest.Browser{RunID: "run-1"})

			stdout, _ := captureStdio(t, func() {
				if err := execute(redactArgs(flags, "browser", browserTestPage)); err != nil {
					t.Errorf("browser: %v", err)
				}
			})

			if !strings.Contains(stdout, "api_key=fake-api-key") {
				t.Errorf("stdout = %s, want the ws_url with its key", stdout)
			}
		})
		t.Run("unblock/"+row.name, func(t *testing.T) {
			setRedactEnv(t, row.env)
			flags := browserTestFlags(t, &cdptest.Browser{})
			flags.browserHost = unblock.URL

			stdout, _ := captureStdio(t, func() {
				if err := execute(redactArgs(flags, "browser", browserTestPage, "--unblock")); err != nil {
					t.Errorf("browser --unblock: %v", err)
				}
			})

			if !strings.Contains(stdout, "api_key=fake-api-key") {
				t.Errorf("stdout = %s, want the ws_url with its key", stdout)
			}
		})
	}
}

// TestBrowserRedactFlagRefused checks that --redact is not a flag of the commands whose purpose is the URL to connect to.
func TestBrowserRedactFlagRefused(t *testing.T) {
	cases := map[string][]string{
		"browser":           {"browser", browserTestPage, "--redact"},
		"browser --unblock": {"browser", browserTestPage, "--unblock", "--redact"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			setRedactEnv(t, nil)
			flags := browserTestFlags(t, &cdptest.Browser{})

			var err error
			stdout, stderr := captureStdio(t, func() { err = execute(redactArgs(flags, args...)) })

			if err == nil || !strings.Contains(err.Error(), "unknown flag: --redact") {
				t.Errorf("err = %v, want an unknown flag", err)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want nothing", stdout)
			}
			requireNoSecret(t, "stderr", stderr)
		})
	}
}

func TestRedactWSURLCredentials(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"each credential", "ws://httpbin.dev?" + credentialQuery(), "ws://httpbin.dev?" + maskedQuery},
		{"repeated", "ws://httpbin.dev?api_key=one&api_key=two", "ws://httpbin.dev?api_key=REDACTED&api_key=REDACTED"},
		{"empty first value", "ws://httpbin.dev?api_key=&api_key=fake-api-key&session=s1", "ws://httpbin.dev?api_key=&api_key=REDACTED&session=s1"},
		{"userinfo name and password", "ws://user:fake-pass@httpbin.dev?session=s1", "ws://REDACTED:REDACTED@httpbin.dev?session=s1"},
		{"userinfo name only", "ws://fake-api-key@httpbin.dev?session=s1", "ws://REDACTED@httpbin.dev?session=s1"},
		{"no credential", "ws://httpbin.dev?session=s1", "ws://httpbin.dev?session=s1"},
		{"unparseable", "ws://httpbin.dev/%zz", "<unparseable ws url>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactWSURL(tc.in); got != tc.want {
				t.Errorf("redactWSURL(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

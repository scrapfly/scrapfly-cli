package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scrapfly/scrapfly-cli/internal/cdp/cdptest"
	"github.com/scrapfly/scrapfly-cli/internal/sessiond"
)

const browserTestPage = "https://web-scraping.dev/products"

// browserTestAuthorization is the Authorization header of browserTestFlags' key with --basic-auth: Basic base64("test-key:").
const browserTestAuthorization = "Basic dGVzdC1rZXk6"

// browserTestFlags point the CLI at a fake browser and at an API that fails the test when reached, with a home of its own (short enough for
// a unix socket on macOS) and no session left by another test.
func browserTestFlags(t *testing.T, browser *cdptest.Browser) *rootFlags {
	t.Helper()
	home, err := os.MkdirTemp("", "h")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SCRAPFLY_SESSION", "")
	sessionIDFlag = ""
	t.Cleanup(func() { sessionIDFlag = "" })
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the API was reached: %s %s", r.Method, r.URL.Path)
		http.Error(w, "not in this test", http.StatusTeapot)
	}))
	t.Cleanup(api.Close)
	return &rootFlags{apiKey: "test-key", host: api.URL, browserHost: browser.Serve(t), timeout: 10 * time.Second}
}

// upgradeQuery is the query of the first WebSocket upgrade the browser received: the URL the CLI dialed.
func upgradeQuery(t *testing.T, browser *cdptest.Browser) url.Values {
	t.Helper()
	for _, r := range browser.Requests() {
		if uri, ok := strings.CutPrefix(r, "GET "); ok {
			u, err := url.Parse(uri)
			if err != nil {
				t.Fatalf("upgrade %q: %v", uri, err)
			}
			return u.Query()
		}
	}
	t.Fatalf("requests = %q: the browser was never dialed", browser.Requests())
	return nil
}

func TestABrowserURLWithoutUnblockOpensASessionOnThePageAndLeavesItOpen(t *testing.T) {
	const named = "https://web-scraping.dev/"
	cases := []struct {
		name   string
		args   []string
		target string
		vncURL string
		// the handshake's Authorization header and the api_key of the dialed and printed URLs
		authorization string
		key           string
	}{
		{"the page declared as the session's target", []string{browserTestPage}, browserTestPage, "", "", "test-key"},
		{"a --target-url kept", []string{browserTestPage, "--target-url", named}, named, "", "", "test-key"},
		{"with VNC", []string{browserTestPage, "--enable-vnc", "--vnc-password", "secret"}, browserTestPage, "vnc://run-1@127.0.0.1:5901", "", "test-key"},
		{"with --basic-auth", []string{browserTestPage, "--basic-auth"}, browserTestPage, "", browserTestAuthorization, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			browser := &cdptest.Browser{RunID: "run-1"}
			cmd := newBrowserCmd(browserTestFlags(t, browser))
			cmd.SetArgs(tc.args)

			stdout, stderr := captureStdio(t, func() {
				if err := cmd.Execute(); err != nil {
					t.Errorf("browser %q: %v", tc.args, err)
				}
			})

			if got := browser.Navigations(); len(got) != 1 || got[0] != "Page.navigate "+browserTestPage+" on S1" {
				t.Fatalf("navigations = %q, want the page opened once on the attached tab", got)
			}
			if slices.Contains(browser.Calls(), "Target.closeTarget") {
				t.Fatalf("calls = %q: the tab on the page was closed before the CLI left", browser.Calls())
			}
			var env struct {
				Data map[string]string `json:"data"`
			}
			if err := json.Unmarshal([]byte(stdout), &env); err != nil {
				t.Fatalf("stdout is not the JSON envelope: %v\n%s", err, stdout)
			}
			ws, err := url.Parse(env.Data["ws_url"])
			if err != nil {
				t.Fatalf("ws_url %q: %v", env.Data["ws_url"], err)
			}
			query := ws.Query()
			if env.Data["session"] == "" || query.Get("session") != env.Data["session"] {
				t.Errorf("ws_url %q, session %q: the URL must resume the session it printed", env.Data["ws_url"], env.Data["session"])
			}
			if query.Get("auto_close") != "false" {
				t.Errorf("ws_url %q has no auto_close=false: the browser closes with the CLI's connection", env.Data["ws_url"])
			}
			if query.Get("target_url") != tc.target || upgradeQuery(t, browser).Get("target_url") != tc.target {
				t.Errorf("ws_url %q, dialed with target_url %q: want target_url %q on both", env.Data["ws_url"], upgradeQuery(t, browser).Get("target_url"), tc.target)
			}
			if env.Data["url"] != browserTestPage || env.Data["run_id"] != "run-1" {
				t.Errorf("url = %q, run_id = %q, want %q and the run id the upgrade named", env.Data["url"], env.Data["run_id"], browserTestPage)
			}
			if upgrades := browser.Upgrades(); len(upgrades) != 1 || upgrades[0].Get("Authorization") != tc.authorization {
				t.Errorf("upgrades = %v, want one with Authorization %q", upgrades, tc.authorization)
			}
			if dialed := upgradeQuery(t, browser).Get("api_key"); dialed != tc.key || query.Get("api_key") != tc.key {
				t.Errorf("dialed api_key %q, ws_url %q: want api_key %q on both", dialed, env.Data["ws_url"], tc.key)
			}
			salt, password := "", ""
			if tc.vncURL != "" {
				salt, password = "62af8704", "62af8704-secret"
			}
			if env.Data["project_salt"] != salt {
				t.Errorf("project_salt = %q, want %q", env.Data["project_salt"], salt)
			}
			if env.Data["vnc_password"] != password {
				t.Errorf("vnc_password = %q, want %q", env.Data["vnc_password"], password)
			}
			if env.Data["vnc_url"] != tc.vncURL {
				t.Errorf("vnc_url = %q, want %q", env.Data["vnc_url"], tc.vncURL)
			}
			if release := "scrapfly browser close " + env.Data["session"]; !strings.Contains(stderr, release) {
				t.Errorf("stderr = %q, want %q: nothing says how to release the browser", stderr, release)
			}
		})
	}
}

func TestABrowserURLWhosePageFailsToOpenReleasesTheSessionItMadeAlone(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		stopStatus int
		stopped    bool
		named      bool
	}{
		{"a session it made", []string{browserTestPage}, http.StatusOK, true, false},
		{"a session it made, which the dial never allocated", []string{browserTestPage}, http.StatusNotFound, true, false},
		{"a session it made, which could not be stopped", []string{browserTestPage}, http.StatusForbidden, true, true},
		{"a session the caller named", []string{browserTestPage, "--session", "mine"}, http.StatusOK, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			browser := &cdptest.Browser{FailNavigate: "net::ERR_NAME_NOT_RESOLVED", HTTPStatus: tc.stopStatus}
			cmd := newBrowserCmd(browserTestFlags(t, browser))
			cmd.SetArgs(tc.args)
			cmd.SilenceUsage = true

			var err error
			captureStdio(t, func() { err = cmd.Execute() })

			if err == nil || !strings.Contains(err.Error(), "net::ERR_NAME_NOT_RESOLVED") {
				t.Fatalf("err = %v, want the page's failure", err)
			}
			session := upgradeQuery(t, browser).Get("session")
			stop := "POST /session/" + session + "/stop?"
			if stopped := slices.ContainsFunc(browser.Requests(), func(r string) bool { return strings.HasPrefix(r, stop) }); stopped != tc.stopped {
				t.Errorf("requests = %q: session %s stopped %v, want %v", browser.Requests(), session, stopped, tc.stopped)
			}
			if named := strings.Contains(err.Error(), "scrapfly browser close "+session); named != tc.named {
				t.Errorf("err = %v: names the session to release %v, want %v", err, named, tc.named)
			}
		})
	}
}

func TestBrowserStartNavigate(t *testing.T) {
	active := make(chan string, 1)
	queued := make(chan struct{})
	release := sync.OnceFunc(func() { close(queued) })
	browser := &cdptest.Browser{BeforeUpgrade: func() {
		sid, _ := sessiond.Resolve("")
		active <- sid
		<-queued
	}}
	cmd := newBrowserCmd(browserTestFlags(t, browser))
	cmd.SetArgs([]string{"--session", "next", "start"})
	if err := sessiond.SetCurrent("previous"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan struct{})
	var startErr error
	go func() {
		defer close(done)
		startErr = cmd.ExecuteContext(ctx)
	}()
	defer func() {
		release()
		cancel()
		select {
		case <-done:
			if startErr != nil {
				t.Errorf("start: %v", startErr)
			}
			if got := sessiond.ReadCurrent(); got != "" {
				t.Errorf("active session after shutdown = %q", got)
			}
		case <-time.After(5 * time.Second):
			t.Error("daemon shutdown timed out")
		}
	}()

	select {
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-done:
		t.Fatalf("start: %v", startErr)
	case sid := <-active:
		if sid != "next" {
			t.Fatalf("active session during upgrade = %q", sid)
		}
		if err := sessiond.Serve(ctx, sid, "", nil, "", 0, nil); err == nil || !strings.Contains(err.Error(), "already running") {
			t.Fatalf("duplicate start = %v", err)
		}
		if got := sessiond.ReadCurrent(); got != sid {
			t.Fatalf("active session after duplicate start = %q", got)
		}
		sock, _, err := sessiond.PathsFor(sid)
		if err != nil {
			t.Fatal(err)
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		deadline, _ := ctx.Deadline()
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if err := json.NewEncoder(conn).Encode(sessiond.Request{Action: "navigate", URL: browserTestPage}); err != nil {
			t.Fatal(err)
		}
		release()
		var reply sessiond.Response
		if err := json.NewDecoder(conn).Decode(&reply); err != nil || !reply.OK {
			t.Fatalf("navigate: %v, %s", err, reply.Error)
		}
	}

	if got := browser.Navigations(); len(got) != 1 || got[0] != "Page.navigate "+browserTestPage+" on S1" {
		t.Fatalf("first navigation = %q", got)
	}
}

func TestBrowserStartFailure(t *testing.T) {
	for _, tc := range []struct {
		name, previous, concurrent, want string
	}{
		{"empty", "", "", ""},
		{"previous", "previous", "", "previous"},
		{"stopped", "previous", "", ""},
		{"concurrent", "previous", "other", "other"},
		{"same ID", "previous", "next", "next"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var previous net.Listener
			browser := &cdptest.Browser{FailNavigate: "net::ERR_NAME_NOT_RESOLVED", BeforeUpgrade: func() {
				if got := sessiond.ReadCurrent(); got != "next" {
					t.Errorf("active session during upgrade = %q", got)
				}
				if tc.name == "stopped" {
					if err := previous.Close(); err != nil {
						t.Error(err)
					}
				}
				if tc.concurrent != "" {
					if err := sessiond.SetCurrent(tc.concurrent); err != nil {
						t.Error(err)
					}
				}
			}}
			cmd := newBrowserCmd(browserTestFlags(t, browser))
			cmd.SetArgs([]string{"--session", "next", "start", "--url", browserTestPage})
			cmd.SilenceUsage = true
			if tc.previous != "" {
				sock, _, err := sessiond.PathsFor(tc.previous)
				if err != nil {
					t.Fatal(err)
				}
				previous, err = net.Listen("unix", sock)
				if err != nil {
					t.Fatal(err)
				}
				defer previous.Close()
				if err := sessiond.SetCurrent(tc.previous); err != nil {
					t.Fatal(err)
				}
			}

			err := cmd.Execute()

			if err == nil || !strings.Contains(err.Error(), browser.FailNavigate) {
				t.Fatalf("start error = %v", err)
			}
			if got := sessiond.ReadCurrent(); got != tc.want {
				t.Errorf("active session = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBrowserStartWithAURLAndNoUnblockOpensThePage(t *testing.T) {
	cases := []struct {
		name string
		args func(browserURL string) []string
		// the target_url the dial declares: the page when start mints the URL, none on a --ws URL minted elsewhere
		target string
		// the handshake's Authorization header and the dialed URL's api_key
		authorization string
		key           string
	}{
		{"minted from the launch flags", func(string) []string { return []string{"--session", "start-url", "start", "--url", browserTestPage} }, browserTestPage, "", "test-key"},
		{"minted with a --target-url of its own", func(string) []string {
			return []string{"--session", "start-target", "start", "--url", browserTestPage, "--target-url", "https://web-scraping.dev/"}
		}, "https://web-scraping.dev/", "", "test-key"},
		{"minted with --basic-auth", func(string) []string {
			return []string{"--session", "start-basic", "start", "--url", browserTestPage, "--basic-auth"}
		}, browserTestPage, browserTestAuthorization, ""},
		{"attached with --ws", func(ws string) []string {
			return []string{"--session", "start-ws", "start", "--ws", ws, "--url", browserTestPage}
		}, "", "", ""},
		{"attached with --ws and --basic-auth", func(ws string) []string {
			return []string{"--session", "start-ws-basic", "start", "--ws", ws, "--url", browserTestPage, "--basic-auth"}
		}, "", browserTestAuthorization, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			browser := &cdptest.Browser{}
			flags := browserTestFlags(t, browser)
			args := tc.args(flags.browserHost)
			cmd := newBrowserCmd(flags)
			cmd.SetArgs(args)
			read, written, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			stderr := os.Stderr
			os.Stderr = written
			defer func() { os.Stderr = stderr }()

			done := make(chan error, 1)
			go func() {
				done <- cmd.Execute()
				written.Close()
			}()
			// the daemon says it is ready once its tab has opened the start URL
			ready := false
			lines := bufio.NewScanner(read)
			for lines.Scan() {
				if strings.Contains(lines.Text(), "ready; socket=") {
					ready = true
					break
				}
			}
			go io.Copy(io.Discard, read)
			if !ready {
				t.Fatalf("start ended before it was ready: %v", <-done)
			}
			if current := sessiond.ReadCurrent(); current != args[1] {
				t.Errorf("active session = %q, want %q", current, args[1])
			}
			got := browser.Navigations()
			_, _ = sessiond.Send(args[1], sessiond.Request{Action: "shutdown"})
			if err := <-done; err != nil {
				t.Errorf("start: %v", err)
			}
			if current := sessiond.ReadCurrent(); current != "" {
				t.Errorf("active session after shutdown = %q", current)
			}

			if len(got) != 1 || got[0] != "Page.navigate "+browserTestPage+" on S1" {
				t.Fatalf("navigations when ready = %q, want --url opened on the session's tab", got)
			}
			if target := upgradeQuery(t, browser).Get("target_url"); target != tc.target {
				t.Errorf("dialed with target_url %q, want %q", target, tc.target)
			}
			if key := upgradeQuery(t, browser).Get("api_key"); key != tc.key {
				t.Errorf("dialed with api_key %q, want %q", key, tc.key)
			}
			if upgrades := browser.Upgrades(); len(upgrades) != 1 || upgrades[0].Get("Authorization") != tc.authorization {
				t.Errorf("upgrades = %v, want one with Authorization %q", upgrades, tc.authorization)
			}
		})
	}
}

func TestBrowserStartVNC(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"password", "[session vnc] vnc vnc://run-1@127.0.0.1:5901\n[session vnc] vnc password 62af8704-secret\n", []string{"--enable-vnc", "--vnc-password", "secret"}},
		{"source IP", "[session vnc] vnc vnc://run-1@127.0.0.1:5901 (authenticated by source IP)\n", []string{"--enable-vnc", "--hitl-allowed-network", "127.0.0.0/8"}},
		{"no VNC", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newBrowserCmd(browserTestFlags(t, &cdptest.Browser{RunID: "run-1"}))
			cmd.SetArgs(append([]string{"--session", "vnc", "start"}, tc.args...))
			read, written, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			stderr := os.Stderr
			os.Stderr = written
			defer func() { os.Stderr = stderr }()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- cmd.ExecuteContext(ctx)
				written.Close()
			}()

			var got strings.Builder
			lines := bufio.NewScanner(read)
			for lines.Scan() {
				if strings.Contains(lines.Text(), "ready; socket=") {
					go sessiond.Send("vnc", sessiond.Request{Action: "shutdown"})
				}
				if strings.Contains(lines.Text(), "] vnc ") {
					got.WriteString(lines.Text() + "\n")
				}
			}
			if err := <-done; err != nil {
				t.Fatalf("start: %v", err)
			}

			if got.String() != tc.want {
				t.Errorf("stderr = %q, want %q", got.String(), tc.want)
			}
		})
	}
}

func TestUnblockWithoutAURLIsRefused(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"one-shot", []string{"--unblock"}},
		{"start", []string{"--session", "unblock-no-url", "start", "--unblock"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			browser := &cdptest.Browser{}
			cmd := newBrowserCmd(browserTestFlags(t, browser))
			cmd.SetArgs(tc.args)
			cmd.SilenceUsage = true

			var err error
			stillRunning := false
			stdout, _ := captureStdio(t, func() {
				done := make(chan error, 1)
				go func() { done <- cmd.Execute() }()
				select {
				case err = <-done:
				case <-time.After(5 * time.Second):
					stillRunning = true
				}
			})

			if stillRunning {
				t.Fatal("still running after 5 s: a session was opened")
			}
			if err == nil || !strings.Contains(err.Error(), "--unblock needs a URL") {
				t.Fatalf("err = %v, stdout %q: want --unblock refused for want of a URL", err, stdout)
			}
			if requests := browser.Requests(); len(requests) != 0 {
				t.Errorf("requests = %q: the browser host was reached before the refusal", requests)
			}
		})
	}
}

func TestSetWSURLParamSetsOneParamAndKeepsTheOthers(t *testing.T) {
	cases := []struct {
		name string
		got  string
		want string
	}{
		{"a parsed URL", setWSURLParam("ws://h/?api_key=k&auto_close=true", "auto_close", "false"), "ws://h/?api_key=k&auto_close=false"},
		{"an unparsed URL with a query", setWSURLParam("ws://h\x7f?api_key=k", "solve_captcha", "true"), "ws://h\x7f?api_key=k&solve_captcha=true"},
		{"an unparsed URL without a query", setWSURLParam("ws://h\x7f", "solve_captcha", "true"), "ws://h\x7f?solve_captcha=true"},
		{"no captcha solver asked", appendSolveCaptchaParam("ws://h/?api_key=k", false), "ws://h/?api_key=k"},
		{"a captcha solver asked", appendSolveCaptchaParam("ws://h/?api_key=k", true), "ws://h/?api_key=k&solve_captcha=true"},
	}
	for _, tc := range cases {
		if tc.got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

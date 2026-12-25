package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scrapfly/scrapfly-cli/internal/cdp/cdptest"
)

func TestBrowserExecuteBasicAuth(t *testing.T) {
	cases := []struct {
		name          string
		args          func(ws string) []string
		authorization string
		key           string
	}{
		{"minted from the launch flags", func(string) []string { return nil }, "", "test-key"},
		{"minted with --basic-auth", func(string) []string { return []string{"--basic-auth"} }, browserTestAuthorization, ""},
		{"attached with --ws and --basic-auth", func(ws string) []string { return []string{"--ws", ws, "--basic-auth"} }, browserTestAuthorization, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			browser := &cdptest.Browser{}
			flags := browserTestFlags(t, browser)
			script := filepath.Join(t.TempDir(), "actions.jsonl")
			if err := os.WriteFile(script, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := newBrowserCmd(flags)
			cmd.SetArgs(append([]string{"execute", "--script", script}, tc.args(flags.browserHost)...))

			captureStdio(t, func() {
				if err := cmd.Execute(); err != nil {
					t.Errorf("execute: %v", err)
				}
			})

			if upgrades := browser.Upgrades(); len(upgrades) != 1 || upgrades[0].Get("Authorization") != tc.authorization {
				t.Errorf("upgrades = %v, want one with Authorization %q", upgrades, tc.authorization)
			}
			if key := upgradeQuery(t, browser).Get("api_key"); key != tc.key {
				t.Errorf("dialed with api_key %q, want %q", key, tc.key)
			}
		})
	}
}

func TestBrowserBasicAuthRefused(t *testing.T) {
	cases := []struct {
		name string
		args func(ws string) []string
		want string
	}{
		{"start --ws with an api_key", func(ws string) []string {
			return []string{"--session", "basic-ws-key", "start", "--ws", ws + "?api_key=other-key", "--basic-auth"}
		}, "--ws URL that carries an api_key"},
		{"execute --ws with an api_key", func(ws string) []string {
			return []string{"execute", "--ws", ws + "?api_key=other-key", "--basic-auth"}
		}, "--ws URL that carries an api_key"},
		{"execute --ws that does not parse", func(string) []string {
			return []string{"execute", "--ws", "ws://%zz", "--basic-auth"}
		}, "--ws: "},
		{"one-shot --unblock", func(string) []string { return []string{browserTestPage, "--unblock", "--basic-auth"} }, "--unblock cannot carry --basic-auth"},
		{"start --url with --unblock", func(string) []string {
			return []string{"--session", "basic-unblock", "start", "--url", browserTestPage, "--unblock", "--basic-auth"}
		}, "--url with --unblock cannot carry --basic-auth"},
		{"execute --url with --unblock", func(string) []string {
			return []string{"execute", "--url", browserTestPage, "--unblock", "--basic-auth"}
		}, "--url with --unblock cannot carry --basic-auth"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			browser := &cdptest.Browser{}
			flags := browserTestFlags(t, browser)
			cmd := newBrowserCmd(flags)
			cmd.SetArgs(tc.args(flags.browserHost))
			cmd.SilenceUsage = true

			var err error
			captureStdio(t, func() { err = cmd.Execute() })

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if requests := browser.Requests(); len(requests) != 0 {
				t.Errorf("requests = %q: the browser host was reached before the refusal", requests)
			}
		})
	}
}

func TestAgentBasicAuth(t *testing.T) {
	llmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"refused"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(llmServer.Close)
	cases := []struct {
		name          string
		args          func(ws string) []string
		refusal       string
		authorization string
	}{
		{"--url with --basic-auth", func(string) []string { return []string{"--url", browserTestPage, "--basic-auth"} }, "--url cannot carry --basic-auth", ""},
		{"--ws with an api_key", func(ws string) []string { return []string{"--ws", ws + "?api_key=other-key", "--basic-auth"} }, "--ws URL that carries an api_key", ""},
		{"--ws with --basic-auth", func(ws string) []string { return []string{"--ws", ws, "--basic-auth"} }, "", browserTestAuthorization},
		{"--ws without a browser host", func(ws string) []string { return []string{"--ws", ws, "--basic-auth"} }, "", browserTestAuthorization},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			browser := &cdptest.Browser{}
			flags := browserTestFlags(t, browser)
			ws := flags.browserHost
			if tc.name == "--ws without a browser host" {
				t.Setenv("SCRAPFLY_BROWSER_HOST", "")
				flags.host, flags.browserHost = "http://127.0.0.1:9", ""
			}
			cmd := newAgentCmd(flags)
			cmd.SetArgs(append([]string{"read the page", "--provider", "openai", "--llm-key", "x", "--llm-base-url", llmServer.URL}, tc.args(ws)...))
			cmd.SilenceUsage = true

			var err error
			captureStdio(t, func() { err = cmd.Execute() })

			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("err = %v, want %q", err, tc.refusal)
				}
				if requests := browser.Requests(); len(requests) != 0 {
					t.Errorf("requests = %q: the browser host was reached before the refusal", requests)
				}
				return
			}
			if upgrades := browser.Upgrades(); len(upgrades) != 1 || upgrades[0].Get("Authorization") != tc.authorization {
				t.Errorf("upgrades = %v, want one with Authorization %q", upgrades, tc.authorization)
			}
		})
	}
}

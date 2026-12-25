package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	scrapfly "github.com/scrapfly/go-scrapfly"
	"github.com/scrapfly/scrapfly-cli/internal/cdp/cdptest"
	"github.com/scrapfly/scrapfly-cli/internal/llm"
	"github.com/scrapfly/scrapfly-cli/internal/sessiond"
)

func TestBrowserHostResolution(t *testing.T) {
	sdk, err := scrapfly.New("fake-api-key")
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := url.Parse(sdk.CloudBrowser(&scrapfly.CloudBrowserConfig{}))
	if err != nil {
		t.Fatal(err)
	}
	production := "https://" + endpoint.Host
	const custom = "https://api.web-scraping.dev"
	const browser = "https://browser.web-scraping.dev"
	cases := []struct {
		name string
		// the flags, the variables and the config file's host, each empty when not given
		browserFlag, browserEnv, apiFlag, apiEnv, apiConfig string
		// the browser host, empty when refused
		want   string
		notice bool
	}{
		{name: "default", want: production},
		{name: "production", apiConfig: defaultAPIHost, want: production},
		{name: "https port", apiFlag: defaultAPIHost + ":443/", want: production},
		{name: "custom port", apiFlag: defaultAPIHost + ":8443", want: production, notice: true},
		{name: "config", apiConfig: custom, want: production, notice: true},
		{name: "environment", apiConfig: defaultAPIHost, apiEnv: custom, want: production, notice: true},
		{name: "flag", apiEnv: defaultAPIHost, apiFlag: custom, want: production, notice: true},
		{name: "bare host", apiFlag: "api.web-scraping.dev", want: production, notice: true},
		{name: "custom domain", apiConfig: "https://httpbin.dev", want: production, notice: true},
		{name: "public address", apiFlag: "https://192.0.2.1", want: production, notice: true},
		{name: "private 10/8", apiFlag: "http://10.0.0.1:8080", want: production, notice: true},
		{name: "private 172.16/12", apiFlag: "http://172.16.0.1", want: production, notice: true},
		{name: "private 192.168/16", apiFlag: "http://192.168.0.1", want: production, notice: true},
		{name: "local label", apiFlag: "https://home.httpbin.dev", want: production, notice: true},
		{name: "local suffix", apiFlag: "https://mylocalhost", want: production, notice: true},
		{name: "localhost", apiFlag: "http://localhost:8080"},
		{name: "localhost bare", apiFlag: "localhost:8080"},
		{name: "IPv4 loopback", apiConfig: "http://127.0.0.1"},
		{name: "IPv6 loopback", apiEnv: "http://[::1]:8080"},
		{name: "IPv6 unbracketed", apiFlag: "::1"},
		{name: "IPv6 unbracketed port", apiFlag: "http://::1:8080"},
		{name: "home domain", apiConfig: "https://api.example.home"},
		{name: "localhost domain", apiFlag: "https://API.LOCALHOST."},
		{name: "test domain", apiFlag: "https://api.example.test"},
		{name: "local browser flag", apiFlag: "http://localhost", browserFlag: browser, want: browser},
		{name: "browser environment", apiConfig: custom, browserEnv: browser, want: browser},
		{name: "browser flag", apiConfig: custom, browserEnv: "https://httpbin.dev", browserFlag: browser, want: browser},
		{name: "websocket", apiConfig: custom, browserFlag: "wss://browser.web-scraping.dev", want: browser},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("SCRAPFLY_API_KEY", "")
			t.Setenv("SCRAPFLY_BROWSER_HOST", tc.browserEnv)
			t.Setenv("SCRAPFLY_API_HOST", tc.apiEnv)
			if _, err := saveConfig(&configFile{APIKey: "fake-api-key", Host: tc.apiConfig}); err != nil {
				t.Fatal(err)
			}
			flags := &rootFlags{host: tc.apiFlag, browserHost: tc.browserFlag}
			var rest string
			var restErr error
			restOut, restNotice := captureStdio(t, func() { rest, _, restErr = resolveBrowserRESTHost(flags) })
			var client *scrapfly.Client
			var err error
			out, notice := captureStdio(t, func() { client, err = buildBrowserClient(flags) })
			if restOut+out != "" {
				t.Errorf("stdout = %q", restOut+out)
			}
			for _, stderr := range []string{restNotice, notice} {
				lines := strings.Count(stderr, "\n")
				if tc.notice && (lines != 1 || !strings.Contains(stderr, endpoint.Host) || !strings.Contains(stderr, "--browser-host") || !strings.Contains(stderr, "SCRAPFLY_BROWSER_HOST")) {
					t.Errorf("notice = %q", stderr)
				}
				if !tc.notice && stderr != "" {
					t.Errorf("unexpected notice %q", stderr)
				}
			}
			if tc.want == "" {
				if client != nil || err == nil || !strings.Contains(err.Error(), "--browser-host") {
					t.Errorf("browser client error = %v", err)
				}
				if rest != "" || restErr == nil || !strings.Contains(restErr.Error(), "--browser-host") {
					t.Errorf("REST host = %q, error = %v", rest, restErr)
				}
				return
			}
			if restErr != nil {
				t.Fatal(restErr)
			}
			if err != nil {
				t.Fatalf("buildClient: %v", err)
			}
			dialed, err := url.Parse(client.CloudBrowser(&scrapfly.CloudBrowserConfig{}))
			if err != nil {
				t.Fatal(err)
			}

			if rest != tc.want {
				t.Errorf("REST host = %q, want %q", rest, tc.want)
			}
			want, _ := url.Parse(tc.want)
			if dialed.Host != want.Host || dialed.Scheme != map[string]string{"https": "wss", "http": "ws"}[want.Scheme] {
				t.Errorf("CDP URL = %q, want the host of %q", dialed, tc.want)
			}
		})
	}
}

func TestBrowserHostRequired(t *testing.T) {
	originalTransport, originalClient := http.DefaultTransport, http.DefaultClient
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil || !net.ParseIP(host).IsLoopback() {
				return nil, fmt.Errorf("unexpected address %q", addr)
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}
	http.DefaultTransport = transport
	http.DefaultClient = &http.Client{Transport: transport, Timeout: 5 * time.Second}
	t.Cleanup(func() {
		http.DefaultTransport, http.DefaultClient = originalTransport, originalClient
		transport.CloseIdleConnections()
	})

	for _, args := range [][]string{
		{"browser", browserTestPage},
		{"browser", "execute"},
		{"browser", "--session", "next", "start"},
		{"browser", "close", "redact-status"},
		{"agent", "read the page", "--provider", "openai", "--llm-key", "fake"},
		{"vault", "list"},
		{"vault", "service", "sync", "demo"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			flags := browserTestFlags(t, &cdptest.Browser{})
			t.Setenv("SCRAPFLY_NO_UPDATE_CHECK", "1")
			t.Setenv("SCRAPFLY_BROWSER_HOST", "")
			t.Setenv(envVaultKey, "fake-vault-key")
			var sid string
			if args[1] == "close" {
				sid = startSession(t, flags, flags.browserHost)
			}
			if err := sessiond.SetCurrent("previous"); err != nil {
				t.Fatal(err)
			}
			var err error
			captureStdio(t, func() {
				err = execute(append([]string{"--api-key", flags.apiKey, "--host", flags.host}, args...))
			})
			if err == nil || !strings.Contains(err.Error(), "--browser-host") {
				t.Fatalf("error = %v", err)
			}
			if sessiond.ReadCurrent() != "previous" {
				t.Error("active session changed")
			}
			if sid != "" {
				if _, err := sessiond.Send(sid, sessiond.Request{Action: "ping"}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestBrowserConfigError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SCRAPFLY_API_HOST", "")
	t.Setenv("SCRAPFLY_BROWSER_HOST", "")
	path, err := saveConfig(&configFile{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SCRAPFLY_API_KEY", "")
	if client, err := buildBrowserClient(&rootFlags{}); err == nil || !strings.Contains(err.Error(), path) || client != nil {
		t.Errorf("browser config error = %v", err)
	}
	if host, _, err := resolveBrowserRESTHost(&rootFlags{}); err == nil || !strings.Contains(err.Error(), path) || host != "" {
		t.Errorf("REST host = %q, error = %v", host, err)
	}

	flags := &rootFlags{apiKey: "fake-api-key"}
	_, notice := captureStdio(t, func() {
		host, key, err := resolveBrowserRESTHost(flags)
		if err != nil || host != "https://"+defaultBrowserHost || key != flags.apiKey {
			t.Errorf("REST host = %q, error = %v", host, err)
		}
	})
	if strings.Count(notice, "\n") != 1 || !strings.Contains(notice, path) || !strings.Contains(notice, defaultBrowserHost) {
		t.Errorf("notice = %q", notice)
	}

	for _, source := range []string{"flag", "environment"} {
		t.Run(source, func(t *testing.T) {
			const browser = "https://browser.httpbin.dev"
			explicit := *flags
			if source == "flag" {
				explicit.browserHost = browser
			} else {
				t.Setenv("SCRAPFLY_BROWSER_HOST", browser)
			}
			if _, err := buildBrowserClient(&explicit); err != nil {
				t.Fatal(err)
			}
			host, key, err := resolveBrowserRESTHost(&explicit)
			if err != nil || host != browser || key != flags.apiKey {
				t.Errorf("REST host = %q, error = %v", host, err)
			}
		})
	}
}

func TestAgentUnblockHostRequired(t *testing.T) {
	flags := browserTestFlags(t, &cdptest.Browser{})
	t.Setenv("SCRAPFLY_BROWSER_HOST", "")
	flags.browserHost = ""
	rt := &agentRuntime{ctx: t.Context(), sfClient: func() (*scrapfly.Client, error) { return buildBrowserClient(flags) }}

	_, err := runAgentTool(rt, llm.ToolCall{Name: "unblock", Input: json.RawMessage(`{"url":"` + browserTestPage + `"}`)})

	if err == nil || !strings.HasPrefix(err.Error(), "unblock: ") || !strings.Contains(err.Error(), "--browser-host") {
		t.Errorf("error = %v", err)
	}
}

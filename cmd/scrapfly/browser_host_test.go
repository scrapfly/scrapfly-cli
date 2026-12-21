package main

import (
	"context"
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
		want                                                string
	}{
		{name: "default", want: production},
		{name: "production", apiConfig: defaultAPIHost, want: production},
		{name: "https port", apiFlag: defaultAPIHost + ":443/", want: production},
		{name: "custom port", apiFlag: defaultAPIHost + ":8443"},
		{name: "config", apiConfig: custom},
		{name: "environment", apiConfig: defaultAPIHost, apiEnv: custom},
		{name: "flag", apiEnv: defaultAPIHost, apiFlag: custom},
		{name: "bare host", apiFlag: "api.web-scraping.dev"},
		{name: "custom domain", apiConfig: "https://httpbin.dev"},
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
			rest, _, restErr := resolveBrowserRESTHost(flags)
			client, err := buildBrowserClient(flags)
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
	flags := &rootFlags{apiKey: "fake-api-key"}
	if client, err := buildBrowserClient(flags); err == nil || client != nil {
		t.Errorf("browser config error = %v", err)
	}
	if host, _, err := resolveBrowserRESTHost(flags); err == nil || host != "" {
		t.Errorf("REST host = %q, error = %v", host, err)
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

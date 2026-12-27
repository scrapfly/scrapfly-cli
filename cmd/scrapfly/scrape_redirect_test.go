package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestScrapeRedirect: the redirect of the page is the result, and its address is not requested.
func TestScrapeRedirect(t *testing.T) {
	for name, row := range map[string]struct {
		args []string
		want string
	}{
		"head":      {args: []string{"--method", "HEAD"}, want: `"status_code": 302`},
		"proxified": {args: []string{"--proxified"}, want: "moved"},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			page := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
			t.Cleanup(page.Close)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", page.URL)
				w.WriteHeader(http.StatusFound)
				_, _ = w.Write([]byte("moved"))
			}))
			t.Cleanup(api.Close)
			cmd := newScrapeCmd(&rootFlags{apiKey: "test-key", host: api.URL})
			cmd.SetArgs(append([]string{"https://web-scraping.dev/"}, row.args...))

			var err error
			stdout, _ := captureStdio(t, func() { err = cmd.Execute() })

			if err != nil {
				t.Fatalf("scrape: %v", err)
			}
			if !strings.Contains(stdout, row.want) {
				t.Errorf("stdout = %s, want %s", stdout, row.want)
			}
			if requests.Load() != 0 {
				t.Errorf("%d requests to the redirect, want none", requests.Load())
			}
		})
	}
}

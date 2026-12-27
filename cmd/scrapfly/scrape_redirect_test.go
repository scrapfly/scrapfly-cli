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
		args    []string
		status  int
		want    string
		notices int
	}{
		"head":           {args: []string{"--method", "HEAD"}, status: http.StatusFound, want: `"status_code": 302`},
		"proxified":      {args: []string{"--proxified"}, status: http.StatusFound, want: "moved", notices: 1},
		"proxified page": {args: []string{"--proxified"}, status: http.StatusCreated, want: "moved"},
		"proxified 404":  {args: []string{"--proxified"}, status: http.StatusNotFound, want: "moved"},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			page := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
			t.Cleanup(page.Close)
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", page.URL)
				w.WriteHeader(row.status)
				_, _ = w.Write([]byte("moved"))
			}))
			t.Cleanup(api.Close)
			cmd := newScrapeCmd(&rootFlags{apiKey: "test-key", host: api.URL})
			cmd.SetArgs(append([]string{"https://web-scraping.dev/"}, row.args...))

			var err error
			stdout, stderr := captureStdio(t, func() { err = cmd.Execute() })

			if err != nil {
				t.Fatalf("scrape: %v", err)
			}
			if !strings.Contains(stdout, row.want) {
				t.Errorf("stdout = %s, want %s", stdout, row.want)
			}
			if strings.Count(stderr, "answered 302, location "+page.URL) != row.notices || strings.Count(stderr, "answered") != row.notices {
				t.Errorf("stderr %q, want %d notices of the redirect", stderr, row.notices)
			}
			if requests.Load() != 0 {
				t.Errorf("%d requests to the redirect, want none", requests.Load())
			}
		})
	}
}

package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestScrapeBodyFileSendsTheContentTypeTheCallerNames(t *testing.T) {
	bodyFile := filepath.Join(t.TempDir(), "body.json")
	if err := os.WriteFile(bodyFile, []byte(`{"q":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	flags, served := scrapeAPI(t)
	cmd := newScrapeCmd(flags)
	cmd.SetArgs([]string{wireTarget, "--method", "POST", "--body-file", bodyFile, "--header", "Content-Type=application/json"})

	var err error
	_, _ = captureStdio(t, func() { err = cmd.Execute() })

	if err != nil {
		t.Fatal(err)
	}
	requests := served()
	if len(requests) != 1 {
		t.Fatalf("requests=%d", len(requests))
	}
	var contentTypes []string
	for key, values := range requests[0].URL.Query() {
		if strings.EqualFold(key, "headers[content-type]") {
			contentTypes = append(contentTypes, values...)
		}
	}
	if !slices.Equal(contentTypes, []string{"application/json"}) {
		t.Errorf("content types sent = %q, want only application/json", contentTypes)
	}
	if got := requests[0].Header.Values("Content-Type"); !slices.Equal(got, []string{"application/json"}) {
		t.Errorf("Content-Type to the API = %q, want only application/json", got)
	}
	if body, _ := io.ReadAll(requests[0].Body); string(body) != `{"q":"x"}` {
		t.Errorf("body sent = %q, want the file's", body)
	}
}

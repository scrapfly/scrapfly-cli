package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractOutput(t *testing.T) {
	const (
		queued    = `{"success":true,"job_uuid":"job-1","webhook_name":"my-webhook"}`
		extracted = `{"data":{"name":"Box of Chocolate Candy"},"content_type":"application/json"}`
		job       = `{ "success": true, "product": "extract", "data": { "job_uuid": "job-1", "webhook_enqueued": true } }`
	)
	document := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(document, []byte("<h1>Box of Chocolate Candy</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, row := range map[string]struct {
		webhook  string
		dataOnly bool
		pretty   bool
		status   int
		answer   string
		want     string
	}{
		"webhook":           {webhook: "my-webhook", status: http.StatusCreated, answer: queued, want: job},
		"webhook data only": {webhook: "my-webhook", dataOnly: true, status: http.StatusCreated, answer: queued, want: job},
		"webhook pretty":    {webhook: "my-webhook", pretty: true, status: http.StatusCreated, answer: queued, want: "queued for webhook my-webhook, job job-1"},
		"data": {status: http.StatusOK, answer: extracted,
			want: `{ "success": true, "product": "extract", "data": { "data": { "name": "Box of Chocolate Candy" }, "content_type": "application/json" } }`},
		"data only":   {dataOnly: true, status: http.StatusOK, answer: extracted, want: `{"name":"Box of Chocolate Candy"}`},
		"data pretty": {pretty: true, status: http.StatusOK, answer: extracted, want: "extracted content_type=application/json"},
	} {
		t.Run(name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hook := r.URL.Query().Get("webhook_name"); r.URL.Path != "/extraction" || hook != row.webhook {
					t.Errorf("unexpected %s for webhook %q", r.URL.Path, hook)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(row.status)
				_, _ = w.Write([]byte(row.answer))
			}))
			t.Cleanup(api.Close)
			args := []string{"--file", document, "--content-type", "text/html", "--prompt", "the product name"}
			if row.webhook != "" {
				args = append(args, "--webhook", row.webhook)
			}
			if row.dataOnly {
				args = append(args, "--data-only")
			}
			cmd := newExtractCmd(&rootFlags{apiKey: "test-key", host: api.URL, pretty: row.pretty})
			cmd.SetArgs(args)

			var err error
			stdout, _ := captureStdio(t, func() { err = cmd.Execute() })

			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			if got := strings.Join(strings.Fields(stdout), " "); got != row.want {
				t.Fatalf("stdout = %s, want %s", got, row.want)
			}
		})
	}
}

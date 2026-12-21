// Package cdptest is a fake CDP browser for tests.
package cdptest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

// Browser answers the calls Attach and Open make: one blank page, a load event after each navigation.
type Browser struct {
	// BeforeUpgrade runs before the WebSocket handshake completes.
	BeforeUpgrade func()
	// RunID is the run id the upgrade response names, none when empty.
	RunID string
	// FailNavigate is the errorText a navigation answers, as Chrome names a page it could not load; none when empty.
	FailNavigate string
	// HTTPStatus is the status a plain HTTP request is answered with, 200 when zero.
	HTTPStatus int
	mu         sync.Mutex
	calls      []string
	requests   []string
	upgrades   []http.Header
}

// Serve starts the browser and returns its WebSocket URL.
func (f *Browser) Serve(t testing.TB) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
		f.mu.Unlock()
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			w.Header().Set("Content-Type", "application/json")
			if f.HTTPStatus != 0 {
				w.WriteHeader(f.HTTPStatus)
			}
			_, _ = w.Write([]byte("{}"))
			return
		}
		f.mu.Lock()
		f.upgrades = append(f.upgrades, r.Header.Clone())
		f.mu.Unlock()
		if f.RunID != "" {
			w.Header().Set("X-Browser-Run-Id", f.RunID)
		}
		if f.BeforeUpgrade != nil {
			f.BeforeUpgrade()
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var m struct {
				ID        int             `json:"id"`
				Method    string          `json:"method"`
				Params    json.RawMessage `json:"params"`
				SessionID string          `json:"sessionId"`
			}
			_ = json.Unmarshal(data, &m)
			call := m.Method
			result := `{}`
			switch m.Method {
			case "Target.createTarget":
				result = `{"targetId":"T1"}`
			case "Target.attachToTarget":
				result = `{"sessionId":"S1"}`
			case "Page.navigate":
				var p struct {
					URL string `json:"url"`
				}
				_ = json.Unmarshal(m.Params, &p)
				call += " " + p.URL + " on " + m.SessionID
				result = `{"frameId":"F1","loaderId":"L1"}`
				if f.FailNavigate != "" {
					failed, _ := json.Marshal(map[string]string{"frameId": "F1", "errorText": f.FailNavigate})
					result = string(failed)
				}
			}
			f.mu.Lock()
			f.calls = append(f.calls, call)
			f.mu.Unlock()
			reply, _ := json.Marshal(map[string]any{"id": m.ID, "result": json.RawMessage(result), "sessionId": m.SessionID})
			_ = conn.Write(ctx, websocket.MessageText, reply)
			if m.Method == "Page.navigate" && f.FailNavigate == "" {
				_ = conn.Write(ctx, websocket.MessageText, []byte(`{"method":"Page.loadEventFired","params":{"timestamp":1},"sessionId":"S1"}`))
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

// Calls are the CDP methods received, in order; a navigation carries its URL and session.
func (f *Browser) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.calls...)
}

// Requests are the HTTP requests received, in order, as method and request URI: the WebSocket upgrade with its query, and any other call.
func (f *Browser) Requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.requests...)
}

// Upgrades are the headers of the WebSocket upgrades received, in order.
func (f *Browser) Upgrades() []http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]http.Header{}, f.upgrades...)
}

// Navigations are the Page.navigate calls received, each with its URL and session.
func (f *Browser) Navigations() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []string{}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "Page.navigate") {
			out = append(out, c)
		}
	}
	return out
}

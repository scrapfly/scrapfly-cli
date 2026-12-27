package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const keyedRequestKey = "scp-live-0123456789abcdef+/"

// keyedRequests are the requests the CLI builds itself with the API key in their address.
var keyedRequests = map[string]func(host string) error{
	"exit-peer bundle": func(host string) error {
		_, _, err := downloadBundle(host, keyedRequestKey, "linux", "amd64", false, time.Second)
		return err
	},
	"vault service": func(host string) error {
		flags := &rootFlags{apiKey: keyedRequestKey, browserHost: host, timeout: time.Second}
		_, err := vaultServiceCall(context.Background(), flags, http.MethodGet, vaultServicePath("vault-1", ""), nil, "vault-key", nil)
		return err
	},
}

// TestKeyedRequestError: an error of the request does not hold the key.
func TestKeyedRequestError(t *testing.T) {
	closing := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(closing.Close)
	for name, call := range keyedRequests {
		for host, want := range map[string]string{closing.URL: "EOF", "http://127.0.0.1:port": "invalid port"} {
			t.Run(name+" "+want, func(t *testing.T) {
				err := call(host)

				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("error %v, want %s", err, want)
				}
				if strings.Contains(err.Error(), "0123456789abcdef") {
					t.Errorf("error %q", err)
				}
			})
		}
	}
}

// TestKeyedRequestTimeout: an answer that does not come ends the request at its timeout.
func TestKeyedRequestTimeout(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	t.Cleanup(api.Close)
	for name, call := range keyedRequests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := call(api.URL); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("error %v, want the deadline", err)
			}
		})
	}
}

// TestKeyedRequestStatus: a redirect or a refusal is an error of its status, without the key, and the redirect is not
// requested.
func TestKeyedRequestStatus(t *testing.T) {
	var requests atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	t.Cleanup(other.Close)
	for name, call := range keyedRequests {
		for _, row := range []struct {
			path   string
			status int
		}{{"/", http.StatusTemporaryRedirect}, {"/a%zz", http.StatusTemporaryRedirect}, {"/", http.StatusNotFound}} {
			status, target := strconv.Itoa(row.status), other.URL+row.path+"?"
			t.Run(name+" "+status+" "+row.path, func(t *testing.T) {
				api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					key, _ := url.QueryUnescape(r.URL.RawQuery)
					w.Header().Set("Location", target+r.URL.RawQuery)
					w.WriteHeader(row.status)
					_, _ = w.Write([]byte("moved to " + target + r.URL.RawQuery + " " + key))
				}))
				t.Cleanup(api.Close)

				err := call(api.URL)

				if err == nil || !strings.Contains(err.Error(), status) || strings.Contains(err.Error(), "0123456789abcdef") {
					t.Errorf("error %v, want its status and no key", err)
				}
			})
		}
	}
	if requests.Load() != 0 {
		t.Errorf("%d requests to the redirect, want none", requests.Load())
	}
}

// TestBundleErrorBody: the text of a refusal is cut once the key is masked.
func TestBundleErrorBody(t *testing.T) {
	for name, text := range map[string]string{
		"key across the cut": strings.Repeat("a", 1010) + keyedRequestKey,
		"key repeated":       strings.Repeat(keyedRequestKey+" ", 200),
	} {
		t.Run(name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(text))
			}))
			t.Cleanup(api.Close)

			_, _, err := downloadBundle(api.URL, keyedRequestKey, "linux", "amd64", false, time.Second)

			if err == nil || strings.Contains(err.Error(), keyedRequestKey[:4]) || len(err.Error()) > 1100 {
				t.Errorf("error %v", err)
			}
		})
	}
}

// TestKeyedRequestKey: the key arrives as it is, its reserved characters included, with the user of the host's address.
func TestKeyedRequestKey(t *testing.T) {
	var queries []url.Values
	var user, password string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		user, password, _ = r.BasicAuth()
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(api.Close)
	for name, call := range keyedRequests {
		queries, user, password = nil, "", ""

		err := call(strings.Replace(api.URL, "://", "://reader:secret@", 1))

		if err != nil || len(queries) != 1 || queries[0].Get("key")+queries[0].Get("api_key") != keyedRequestKey {
			t.Errorf("%s: error %v, queries %v", name, err, queries)
		}
		if user != "reader" || password != "secret" {
			t.Errorf("%s: user %q, password %q", name, user, password)
		}
	}
}

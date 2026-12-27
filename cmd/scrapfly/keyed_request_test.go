package main

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const keyedRequestKey = "scp-live-0123456789abcdef+/"

// keyedRequests are the requests the CLI builds itself with the API key.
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

// withUser returns host with a user, for which the key of every request is in its address.
func withUser(host string) string { return strings.Replace(host, "://", "://reader:secret@", 1) }

// holdsSecret reports whether err holds the key or the password of the host.
func holdsSecret(err error) bool {
	return strings.Contains(err.Error(), "0123456789abcdef") || strings.Contains(err.Error(), "secret")
}

// TestKeyedRequestError: an error of the request holds neither the key nor the password.
func TestKeyedRequestError(t *testing.T) {
	closing := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(closing.Close)
	for name, call := range keyedRequests {
		for host, want := range map[string]string{closing.URL: "EOF", "http://127.0.0.1:port": "invalid port"} {
			t.Run(name+" "+want, func(t *testing.T) {
				err := call(withUser(host))

				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("error %v, want %s", err, want)
				}
				if holdsSecret(err) {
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

// TestKeyedRequestStatus: a redirect to another address or a refusal is an error of its status, without the key, and that
// address is not requested.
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

				err := call(withUser(api.URL))

				if err == nil || !strings.Contains(err.Error(), status) || holdsSecret(err) {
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
	var bearer string
	var user, password string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		user, password, _ = r.BasicAuth()
		bearer = r.Header.Get("Authorization")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(api.Close)
	for name, call := range keyedRequests {
		queries, user, password = nil, "", ""

		err := call(withUser(api.URL))

		if err != nil || len(queries) != 1 || queries[0].Get("key")+queries[0].Get("api_key") != keyedRequestKey {
			t.Errorf("%s: error %v, queries %v", name, err, queries)
		}
		if user != "reader" || password != "secret" {
			t.Errorf("%s: user %q, password %q", name, user, password)
		}
	}

	for host, want := range map[string]url.Values{
		api.URL:           {"keep_items": {"true"}},
		withUser(api.URL): {"keep_items": {"true"}, "key": {keyedRequestKey}},
	} {
		queries = nil
		flags := &rootFlags{apiKey: keyedRequestKey, browserHost: host, timeout: time.Second}

		_, err := vaultServiceCall(context.Background(), flags, http.MethodDelete, "/vault/a", url.Values{"keep_items": {"true"}}, "", nil)

		if err != nil || len(queries) != 1 || !maps.EqualFunc(queries[0], want, slices.Equal) {
			t.Errorf("vault service: error %v, queries %v, want %v", err, queries, want)
		}
		if signed := bearer == "Bearer "+keyedRequestKey; signed == want.Has("key") {
			t.Errorf("vault service: Authorization %q, query %v", bearer, want)
		}
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// TestKeyedRequestHTTPS: a request follows its http host to the same address in https once, with its method, body and
// headers, and no other redirect.
func TestKeyedRequestHTTPS(t *testing.T) {
	const asked, secure = "http://browser.web-scraping.dev/vault/a%2Fb?c=d", "https://browser.web-scraping.dev/vault/a%2Fb?c=d"
	for name, row := range map[string]struct {
		method, body, asked, location string
		status, sends                 int
	}{
		"post 308":       {"POST", "e=f", asked, secure, 308, 2},
		"post 307":       {"POST", "e=f", asked, secure, 307, 2},
		"get 301":        {"GET", "", asked, secure, 301, 2},
		"get 302":        {"GET", "", asked, secure, 302, 2},
		"get 303":        {"GET", "", asked, secure, 303, 2},
		"host case":      {"GET", "", "http://Web-Scraping.dev/a", "https://web-scraping.dev/a", 308, 2},
		"IPv6":           {"GET", "", "http://[2001:db8::5:1]/a", "https://[2001:db8::5:1]/a", 308, 2},
		"IPv6 port":      {"GET", "", "http://[2001:db8::5:1]:80/a", "https://[2001:db8::5:1]/a", 308, 2},
		"standard ports": {"GET", "", "http://web-scraping.dev:80/a", "https://web-scraping.dev:443/a", 308, 2},
		"post 301":       {"POST", "e=f", asked, secure, 301, 1},
		"get body 302":   {"GET", "e=f", asked, secure, 302, 1},
		"delete 302":     {"DELETE", "", asked, secure, 302, 1},
		"not a redirect": {"GET", "", asked, secure, 200, 1},
		"http":           {"GET", "", asked, asked, 308, 1},
		"asked in https": {"GET", "", secure, secure, 308, 1},
		"asked port":     {"GET", "", "http://web-scraping.dev:8080/", "https://web-scraping.dev/", 308, 1},
		"other port":     {"GET", "", asked, "https://browser.web-scraping.dev:8443/vault/a%2Fb?c=d", 308, 1},
		"other host":     {"GET", "", asked, "https://web-scraping.dev/vault/a%2Fb?c=d", 308, 1},
		"other path":     {"GET", "", asked, "https://browser.web-scraping.dev/vault/a/b?c=d", 308, 1},
		"other query":    {"GET", "", asked, secure + "1", 308, 1},
		"user":           {"GET", "", asked, "https://u@browser.web-scraping.dev/vault/a%2Fb?c=d", 308, 1},
		"fragment":       {"GET", "", asked, secure + "#g", 308, 1},
		"not a URL":      {"GET", "", asked, "https://web-scraping.dev/%zz", 308, 1},
	} {
		t.Run(name, func(t *testing.T) {
			var body io.Reader
			if row.body != "" {
				body = strings.NewReader(row.body)
			}
			req, err := http.NewRequest(row.method, row.asked, body)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+keyedRequestKey)
			var seen []string
			transport := roundTripper(func(req *http.Request) (*http.Response, error) {
				var sent []byte
				if req.Body != nil {
					sent, _ = io.ReadAll(req.Body)
				}
				seen = append(seen, strings.Join([]string{req.Method, req.URL.Scheme, req.URL.Host, req.Host, req.URL.EscapedPath(), req.URL.RawQuery, string(sent), req.Header.Get("Authorization")}, " "))
				return &http.Response{StatusCode: row.status, Header: http.Header{"Location": {row.location}}, Body: http.NoBody}, nil
			})

			var status int
			err = sendKeyed(req, transport, time.Second, func(resp *http.Response) error {
				status = resp.StatusCode
				return nil
			})

			if err != nil || status != row.status || len(seen) != row.sends {
				t.Fatalf("error %v, status %d, requests %q", err, status, seen)
			}
			if row.sends == 2 && seen[1] != strings.ReplaceAll(strings.Replace(seen[0], " http ", " https ", 1), ":80 ", " ") {
				t.Errorf("requests %q", seen)
			}
		})
	}
}

// Package cdp is a minimal Chrome DevTools Protocol client.
//
// It speaks raw JSON over a single WebSocket (no type generation, no event
// registry) — just enough to drive a Scrapfly-hosted Chromium through a small
// action vocabulary (open / snapshot / click / type / scroll / screenshot /
// eval). For heavier workloads, prefer chromedp + cdproto.
//
// The client is goroutine-safe for Call. A single reader pump dispatches
// responses back to the caller via id-keyed channels; events are buffered and
// delivered through WaitEvent.
package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// errConnClosed is the one error a dead connection reports. readLoop closes
// the pending channels and doneCh for the same failure, so several select arms
// in Call can be ready at once and Go picks between them at random; routing
// every arm through connClosed keeps the reported error independent of that
// pick, and errors.Is(err, errConnClosed) stays true whatever the cause.
var errConnClosed = errors.New("cdp connection closed")

func connClosed(cause error) error {
	if cause == nil {
		return errConnClosed
	}
	return fmt.Errorf("%w: %w", errConnClosed, cause)
}

// Message is the on-wire envelope for both calls and events.
// Responses carry ID + Result (or Error). Events carry Method + Params (no ID).
type Message struct {
	ID        int             `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *RPCError       `json:"error,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`

	// At is when readLoop received an event: the wire carries no clock, and the
	// order and spacing of events is what a protocol-level check reads.
	At time.Time `json:"-"`
}

// RPCError mirrors the CDP error envelope.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e.Data != "" {
		return fmt.Sprintf("cdp error %d: %s (%s)", e.Code, e.Message, e.Data)
	}
	return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message)
}

// Client is a CDP session over a single WebSocket.
type Client struct {
	conn *websocket.Conn

	// runID is read once from the upgrade response before readLoop starts
	// and never mutated, so it needs no lock.
	runID string

	nextID atomic.Int64

	mu       sync.Mutex
	pending  map[int]chan *Message
	eventsMu sync.Mutex
	events   []*Message // capped ring

	doneCh chan struct{}
	// err holds readLoop's terminal failure. It is published under mu in the
	// same critical section that tears the pending map down, so a caller that
	// observes a closed channel always observes the cause behind it.
	err error
}

// closeErr is the disconnect error for a caller that has just seen doneCh or a
// closed pending channel.
func (c *Client) closeErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return connClosed(c.err)
}

// Closed is why the connection ended, nil while it is open: a browser the
// remote side stopped leaves the client in place with every call failing.
func (c *Client) Closed() error {
	select {
	case <-c.doneCh:
		return c.closeErr()
	default:
		return nil
	}
}

// URLSecretParams are the CDP URL query params that carry a credential.
var URLSecretParams = []string{"api_key", "key", "vault_key", "vnc_password", "rtc_password", "byop_proxy"}

// dialError is a failed dial whose text holds no credential of the URL.
type dialError struct {
	msg string
	err error
}

func (e *dialError) Error() string { return e.msg }
func (e *dialError) Unwrap() error { return e.err }

// newDialError masks the URLSecretParams values of wsURL in err's text, which
// quotes the URL the handshake requested: each value as the URL spells it,
// decoded, and as url.QueryEscape spells it.
func newDialError(wsURL string, err error) error {
	u, parseErr := url.Parse(wsURL)
	if parseErr != nil {
		return &dialError{msg: "cdp dial: the CDP URL could not be parsed", err: err}
	}
	msg := err.Error()
	for _, pair := range strings.Split(u.RawQuery, "&") {
		rawKey, rawValue, _ := strings.Cut(pair, "=")
		key, keyErr := url.QueryUnescape(rawKey)
		if keyErr != nil || !slices.Contains(URLSecretParams, key) || rawValue == "" {
			continue
		}
		masked := []string{rawValue, url.QueryEscape(rawValue)}
		if value, valueErr := url.QueryUnescape(rawValue); valueErr == nil && value != "" {
			masked = append(masked, value, url.QueryEscape(value))
		}
		for _, m := range masked {
			msg = strings.ReplaceAll(msg, m, "REDACTED")
		}
	}
	return &dialError{msg: "cdp dial: " + msg, err: err}
}

// Dial connects to a CDP WebSocket URL (typically wss://browser.scrapfly.io/
// ?api_key=...), sending header on the handshake (nil sends none). Pass a
// derived ctx for dial cancellation.
func Dial(ctx context.Context, wsURL string, header http.Header) (*Client, error) {
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return nil, newDialError(wsURL, err)
	}
	// CDP messages can be large (AXTree, screenshots). Disable the 32 KiB cap.
	conn.SetReadLimit(64 * 1024 * 1024)
	c := &Client{
		conn:    conn,
		pending: map[int]chan *Message{},
		doneCh:  make(chan struct{}),
	}
	// Scrapfly stamps the run id on the 101 response, which is the only source
	// for a session minted straight from a CDP URL (the /unblock REST path
	// returns it in the body instead). It doubles as the VNC mux username.
	if resp != nil {
		c.runID = resp.Header.Get("X-Browser-Run-Id")
	}
	go c.readLoop()
	return c, nil
}

// RunID returns the Scrapfly run id advertised on the upgrade response, or ""
// when the peer is not a Scrapfly endpoint.
func (c *Client) RunID() string { return c.runID }

// Close closes the underlying WebSocket. Any pending Call returns the close
// error.
func (c *Client) Close() error {
	err := c.conn.Close(websocket.StatusNormalClosure, "")
	<-c.doneCh
	return err
}

// Call sends method+params and waits for the matching response.
func (c *Client) Call(ctx context.Context, method string, params any, sessionID string) (json.RawMessage, error) {
	id := int(c.nextID.Add(1))
	ch := make(chan *Message, 1)

	c.mu.Lock()
	if c.pending == nil {
		err := connClosed(c.err)
		c.mu.Unlock()
		return nil, err
	}
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("marshal params: %w", err)
		}
		rawParams = b
	}
	msg := Message{ID: id, Method: method, Params: rawParams, SessionID: sessionID}
	payload, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("marshal message: %w", err)
	}
	if err := c.conn.Write(ctx, websocket.MessageText, payload); err != nil {
		return nil, fmt.Errorf("cdp write: %w", err)
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.doneCh:
		return nil, c.closeErr()
	case resp, ok := <-ch:
		// readLoop closes every pending channel when the socket dies, so a
		// closed channel here means "connection lost mid-call", not a reply:
		// reading it as a *Message yields nil, and dereferencing that panics.
		if !ok {
			return nil, c.closeErr()
		}
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	}
}

// WaitEvent blocks until an event with the given method (and optional
// predicate match) is observed. Buffered events are drained first.
func (c *Client) WaitEvent(ctx context.Context, method string, match func(json.RawMessage) bool) (json.RawMessage, error) {
	deadline := time.Now().Add(30 * time.Second)
	if d, ok := ctx.Deadline(); ok {
		deadline = d
	}
	for time.Now().Before(deadline) {
		c.eventsMu.Lock()
		for i, e := range c.events {
			if e.Method == method && (match == nil || match(e.Params)) {
				c.events = append(c.events[:i], c.events[i+1:]...)
				c.eventsMu.Unlock()
				return e.Params, nil
			}
		}
		c.eventsMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.doneCh:
			return nil, fmt.Errorf("cdp closed while waiting for %s", method)
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil, fmt.Errorf("timeout waiting for %s", method)
}

// DrainEvents returns the buffered events of the given methods (every one when
// none is given), oldest first, and removes them from the buffer when clear is
// set. The buffer keeps the last 256 events.
func (c *Client) DrainEvents(methods []string, clear bool) []*Message {
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()

	var picked, kept []*Message
	for _, e := range c.events {
		if len(methods) == 0 || slices.Contains(methods, e.Method) {
			picked = append(picked, e)
			if !clear {
				kept = append(kept, e)
			}

			continue
		}
		kept = append(kept, e)
	}
	c.events = kept

	return picked
}

func (c *Client) readLoop() {
	defer close(c.doneCh)
	ctx := context.Background()
	for {
		_, data, err := c.conn.Read(ctx)
		if err != nil {
			// Publish the cause and signal all pending callers in one
			// critical section: a caller waking on a closed channel must not
			// be able to read err before it is set.
			c.mu.Lock()
			c.err = err
			for _, ch := range c.pending {
				close(ch)
			}
			c.pending = nil
			c.mu.Unlock()
			return
		}
		var m Message
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch, ok := c.pending[m.ID]
			c.mu.Unlock()
			if ok {
				ch <- &m
			}
			continue
		}
		// Event — buffer with a cap.
		m.At = time.Now()
		c.eventsMu.Lock()
		c.events = append(c.events, &m)
		if len(c.events) > 256 {
			c.events = c.events[len(c.events)-256:]
		}
		c.eventsMu.Unlock()
	}
}

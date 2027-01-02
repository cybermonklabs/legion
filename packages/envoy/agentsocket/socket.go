package agentsocket

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/agentsession"
)

// Options selects the socket, harness policy, the maximum time for one call and the User-Agent of
// each request; an empty UserAgent leaves Go's default.
type Options struct {
	Path      string
	Kind      string
	Timeout   time.Duration
	UserAgent string
}

// Client binds one command or tool server to the first valid owner it observes. A GET /session
// answer whose session is not a UUID binds nothing, and the call fails with an error that wraps
// agentsession.ErrInvalidSocketSession and is no *Error. A call whose connection fails before any
// byte of its write went out dials the socket again every 50 ms until Options.Timeout ends, and
// then fails not_connected with nothing written. A write whose bytes went out and whose answer was
// lost is never sent again: it fails OUTCOME_UNKNOWN. A refusal, a status outside 2xx, ends the
// call with that refusal also when its body is cut. A call whose own context ends first stops at
// once and fails CANCELLED: applied no, or unknown when its write's bytes went out; Unwrap gives
// the context's error.
type Client struct {
	options Options
	shared  *binding
	check   func(Session) error
}

type binding struct {
	gate    chan struct{}
	owner   string
	changed bool
}

// New constructs a client without dialing the socket.
func New(options Options) *Client {
	if options.Timeout <= 0 {
		options.Timeout = 10 * time.Second
	}
	return &Client{options: options, shared: &binding{gate: make(chan struct{}, 1)}}
}

// WithCheck returns a view of c for the calls of one operation. The view shares c's socket, its
// bound, its gate and the session c binds. Each call through the view passes the GET /session
// answer that its own connection read to check, after the binding accepted that session and
// before the call's request goes out, so a caller that checks the session as it needs reads GET
// /session once for each call. An error from check ends the call at once with nothing written,
// and the call returns that error unchanged.
func (c *Client) WithCheck(check func(Session) error) *Client {
	view := *c
	view.check = check
	return &view
}

// Session returns the freshly checked owner, reply address and local state.
func (c *Client) Session(ctx context.Context) (Session, error) {
	return c.perform(ctx, "", "", nil, nil)
}

// PrepareWrite checks the current session and, in a Go harness, the turn and reply grant.
func (c *Client) PrepareWrite(ctx context.Context, write Write) (PreparedWrite, error) {
	session, err := c.Session(ctx)
	if err != nil {
		return PreparedWrite{}, err
	}
	if c.options.Kind == "go-harness" {
		return CheckWrite(session, write)
	}
	return PreparedWrite{Session: session, Key: write.Key}, nil
}

// Inbox reads recent messages from the bound session.
func (c *Client) Inbox(ctx context.Context, limit int) (InboxAnswer, error) {
	var answer InboxAnswer
	target := "/inbox"
	if limit != 0 {
		target += "?limit=" + strconv.Itoa(limit)
	}
	_, err := c.perform(ctx, http.MethodGet, target, nil, &answer)
	return answer, err
}

type topicsRequest struct {
	Topics []string `json:"topics,omitempty"`
}

// Subscribe adds topics to the bound session.
func (c *Client) Subscribe(ctx context.Context, topics []string) (SubscribeAnswer, error) {
	var answer SubscribeAnswer
	_, err := c.perform(ctx, http.MethodPost, "/subscribe", topicsRequest{Topics: topics}, &answer)
	return answer, err
}

// Unsubscribe removes the given topics, or all removable topics when topics is empty.
func (c *Client) Unsubscribe(ctx context.Context, topics []string) (UnsubscribeAnswer, error) {
	var answer UnsubscribeAnswer
	_, err := c.perform(ctx, http.MethodPost, "/unsubscribe", topicsRequest{Topics: topics}, &answer)
	return answer, err
}

// Role takes a role for the bound session.
func (c *Client) Role(ctx context.Context, role string) (RoleAnswer, error) {
	var answer RoleAnswer
	_, err := c.perform(ctx, http.MethodPost, "/role", struct {
		Role string `json:"role"`
	}{Role: role}, &answer)
	return answer, err
}

func (c *Client) perform(parent context.Context, method, path string, input, output any) (Session, error) {
	if c.options.Path == "" {
		return Session{}, &Error{Code: "not_connected", Applied: "no", Detail: "no Envoy socket is configured"}
	}
	ctx, cancel := context.WithTimeout(parent, c.options.Timeout)
	defer cancel()
	select {
	case c.shared.gate <- struct{}{}:
		defer func() { <-c.shared.gate }()
	case <-ctx.Done():
		return Session{}, ended(parent)
	}
	if c.shared.changed {
		return Session{}, changedSession()
	}
	var payload []byte
	if input != nil {
		var err error
		payload, err = json.Marshal(input)
		if err != nil {
			return Session{}, &Error{Code: "invalid", Applied: "no", Detail: "cannot encode the socket request"}
		}
	}
	for {
		session, err := c.try(ctx, method, path, payload, output)
		var unknown *Error
		if errors.As(err, &unknown) && unknown.Applied == "unknown" && parent.Err() != nil {
			return Session{}, cancelled(parent.Err(), "unknown")
		}
		if !errors.Is(err, errConnectionLost) {
			return session, err
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Session{}, ended(parent)
		case <-timer.C:
		}
	}
}

func ended(parent context.Context) *Error {
	if parent.Err() != nil {
		return cancelled(parent.Err(), "no")
	}
	return notConnected()
}

func cancelled(cause error, applied string) *Error {
	detail := "the caller cancelled the call before the socket answered"
	if errors.Is(cause, context.DeadlineExceeded) {
		detail = "the call's deadline passed before the socket answered"
	}
	return &Error{Code: "CANCELLED", Applied: applied, Detail: detail, cause: cause}
}

var errConnectionLost = errors.New("socket connection interrupted")

func notConnected() *Error {
	return &Error{Code: "not_connected", Applied: "no", Retryable: true, Detail: "the configured Envoy socket did not answer"}
}
func changedSession() *Error {
	return &Error{Code: "SESSION_CHANGED", Applied: "no", Detail: "the Envoy socket answered for a different session"}
}

func (c *Client) try(ctx context.Context, method, path string, payload []byte, output any) (Session, error) {
	open, err := c.answered(ctx)
	if err != nil {
		return Session{}, err
	}
	defer open.close()
	session := open.session
	owner, ok := agentsession.SessionID(session.Session)
	if !ok {
		return Session{}, fmt.Errorf("%w: %q is not a session id", agentsession.ErrInvalidSocketSession, session.Session)
	}
	if c.shared.owner != "" && c.shared.owner != owner {
		c.shared.changed = true
		return Session{}, changedSession()
	}
	c.shared.owner = owner
	if c.check != nil {
		if err := c.check(session); err != nil {
			return Session{}, err
		}
	}
	if path == "" {
		return session, nil
	}
	if method == http.MethodPost && c.options.Kind == "go-harness" {
		if _, err := CheckWrite(session, Write{Route: path}); err != nil {
			return Session{}, err
		}
	}
	return session, exchange(ctx, open.tracked, open.reader, c.options.UserAgent, method, path, payload, output)
}

type opened struct {
	tracked *countedConn
	reader  *bufio.Reader
	stop    func() bool
	session Session
	err     error
}

func (o *opened) close() {
	if o.tracked != nil {
		o.stop()
		_ = o.tracked.Close()
	}
}

func (c *Client) answered(ctx context.Context) (*opened, error) {
	results := make(chan *opened)
	done := make(chan struct{})
	defer close(done)
	dial := func() {
		o := c.open(ctx)
		select {
		case results <- o:
		case <-done:
			o.close()
		}
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	tick, end := ticker.C, ctx.Done()
	pending := 1
	go dial()
	for {
		select {
		case o := <-results:
			pending--
			switch {
			case o.err == nil:
				return o, nil
			case !errors.Is(o.err, errConnectionLost):
				o.close()
				return nil, o.err
			}
			o.close()
			if end == nil && pending == 0 {
				return nil, errConnectionLost
			}
		case <-tick:
			pending++
			go dial()
		case <-end:
			if pending == 0 {
				return nil, errConnectionLost
			}
			tick, end = nil, nil
		}
	}
}

func (c *Client) open(ctx context.Context) *opened {
	conn, err := new(net.Dialer).DialContext(ctx, "unix", c.options.Path)
	if err != nil {
		return &opened{err: errConnectionLost}
	}
	o := &opened{tracked: &countedConn{Conn: conn}, reader: bufio.NewReader(conn)}
	o.stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		o.err = errConnectionLost
		return o
	}
	o.err = exchange(ctx, o.tracked, o.reader, c.options.UserAgent, http.MethodGet, "/session", nil, &o.session)
	return o
}

type countedConn struct {
	net.Conn
	written int
}

func (c *countedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.written += n
	return n, err
}

func exchange(ctx context.Context, conn *countedConn, reader *bufio.Reader, userAgent, method, path string, payload []byte, output any) error {
	req, err := http.NewRequest(method, "http://envoy"+path, bytes.NewReader(payload))
	if err != nil {
		return &Error{Code: "invalid", Applied: "no", Detail: "cannot build the socket request"}
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	if len(payload) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	before := conn.written
	lost := func() error {
		if method == http.MethodPost && conn.written != before {
			return &Error{Code: "OUTCOME_UNKNOWN", Applied: "unknown", Detail: "the local write was sent and its answer was lost"}
		}
		return errConnectionLost
	}
	if err := req.Write(conn); err != nil {
		return lost()
	}
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return lost()
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	refused := resp.StatusCode < 200 || resp.StatusCode >= 300
	if err != nil && (!refused || ctx.Err() != nil) {
		return lost()
	}
	if refused {
		var refusal struct {
			Code   string `json:"code"`
			Detail string `json:"error"`
		}
		_ = json.Unmarshal(data, &refusal)
		if refusal.Code == "" {
			refusal.Code = "failed"
		}
		if refusal.Detail == "" {
			refusal.Detail = "the socket refused the request"
		}
		return &Error{Code: refusal.Code, Detail: refusal.Detail, Status: resp.StatusCode, Applied: "no", Retryable: refusal.Code == "not_connected"}
	}
	if err := json.Unmarshal(data, output); err != nil || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		if method == http.MethodPost {
			return lost()
		}
		return &Error{Code: "invalid", Applied: "no", Detail: "the socket returned an unreadable answer"}
	}
	return nil
}

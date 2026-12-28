package api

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
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func sendWholeBodyThenRead(t *testing.T, address, target string, header http.Header, body []byte) (*http.Response, []byte) {
	t.Helper()
	return sendPartOfBody(t, address, http.MethodPost, target, header, len(body), body).answer()
}

type heldBackBody struct {
	t          *testing.T
	connection net.Conn
	reader     *bufio.Reader
	sent       int
}

func sendPartOfBody(t *testing.T, address, method, target string, header http.Header, size int, first []byte) *heldBackBody {
	t.Helper()
	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("dial %s: %v", address, err)
	}
	testcleanup.Add(t, func() { connection.Close() })
	bound, _ := testwait.Context(t).Deadline()
	if err := connection.SetDeadline(bound); err != nil {
		t.Fatal(err)
	}
	var head bytes.Buffer
	fmt.Fprintf(&head, "%s %s HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n", method, target, address, size)
	if err := header.Write(&head); err != nil {
		t.Fatal(err)
	}
	head.WriteString("\r\n")
	if _, err := connection.Write(head.Bytes()); err != nil {
		t.Fatalf("send the request's head: %v", err)
	}
	if _, err := connection.Write(first); err != nil {
		t.Fatalf("send %d bytes of the %d-byte body before reading the answer: %v", len(first), size, err)
	}
	return &heldBackBody{t: t, connection: connection, reader: bufio.NewReader(connection), sent: head.Len() + len(first)}
}

func (b *heldBackBody) finish(rest []byte) (*http.Response, []byte) {
	b.t.Helper()
	if _, err := b.connection.Write(rest); err != nil {
		b.t.Fatalf("send the rest of the body: %v", err)
	}
	return b.answer()
}

func (b *heldBackBody) answer() (*http.Response, []byte) {
	b.t.Helper()
	response, err := http.ReadResponse(b.reader, nil)
	if err != nil {
		b.t.Fatalf("read the answer: %v", err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		b.t.Fatalf("read the answer's body: %v", err)
	}
	return response, answer
}

func (b *heldBackBody) closedByServer() bool {
	b.t.Helper()
	bound, _ := testwait.Context(b.t).Deadline()
	if err := b.connection.SetReadDeadline(bound); err != nil {
		b.t.Fatal(err)
	}
	_, err := b.reader.ReadByte()
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)
}

type deadlineListener struct {
	net.Listener
	mu    sync.Mutex
	conns map[string]*deadlineConn
}

func (l *deadlineListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	recorded := &deadlineConn{Conn: conn}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conns == nil {
		l.conns = map[string]*deadlineConn{}
	}
	l.conns[conn.RemoteAddr().String()] = recorded
	return recorded, nil
}

func (l *deadlineListener) of(t *testing.T, local net.Addr) *deadlineConn {
	t.Helper()
	return testwait.Until(t, "the server to accept the connection from "+local.String(), func() (*deadlineConn, bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		conn, accepted := l.conns[local.String()]
		return conn, accepted
	})
}

var netHTTPAbort = time.Unix(1, 0)

type deadlineConn struct {
	net.Conn
	mu            sync.Mutex
	deadline      time.Time
	ended         []time.Time
	read, written int
	reading       bool
	reached       bool
}

func (c *deadlineConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	c.reading = true
	c.mu.Unlock()
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reading = false
	c.read += n
	if errors.Is(err, os.ErrDeadlineExceeded) {
		c.ended = append(c.ended, c.deadline)
	}
	return n, err
}

func (c *deadlineConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.written += len(p)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *deadlineConn) SetReadDeadline(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = at
	return c.Conn.SetReadDeadline(c.onSocketLocked())
}

func (c *deadlineConn) SetDeadline(at time.Time) error {
	if err := c.SetReadDeadline(at); err != nil {
		return err
	}
	return c.Conn.SetWriteDeadline(at)
}

// CloseWrite half-closes the socket, as net/http does a connection it closes after answering a
// request whose body it left unread (closeWriteAndWait, before its pause of rstAvoidanceDelay):
// the client reads the connection's end at once. A connection without CloseWrite is closed only
// after that pause, 500 ms of wall clock.
func (c *deadlineConn) CloseWrite() error {
	return c.Conn.(*net.TCPConn).CloseWrite()
}

func (c *deadlineConn) onSocketLocked() time.Time {
	switch {
	case c.deadline.IsZero() || c.deadline.Equal(netHTTPAbort):
		return c.deadline
	case c.reached:
		return netHTTPAbort
	default:
		return time.Time{}
	}
}

func (c *deadlineConn) reach() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reached = true
	_ = c.Conn.SetReadDeadline(c.onSocketLocked())
}

func (c *deadlineConn) awaitWaitingAt(t *testing.T, want time.Time, sent int) {
	t.Helper()
	testwait.Until(t, "the server to wait for the stalled body under the read deadline "+deadlineStamp(want), func() (string, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.written > 0 {
			t.Fatalf("the server began its answer (%d bytes) before the test reached the drain's deadline %s, having read %d of the %d bytes the client sent",
				c.written, deadlineStamp(want), c.read, sent)
		}
		waiting := c.reading && c.read >= sent
		if waiting && !c.deadline.IsZero() && !c.deadline.Equal(want) {
			t.Fatalf("the server waits for the stalled body under the read deadline %s, want the drain's %s",
				deadlineStamp(c.deadline), deadlineStamp(want))
		}
		return fmt.Sprintf("the server read %d of the %d bytes sent, a read of its own waiting: %t, read deadline %s",
			c.read, sent, c.reading, deadlineStamp(c.deadline)), waiting && c.deadline.Equal(want)
	})
}

func (c *deadlineConn) judge(want time.Time) string {
	c.mu.Lock()
	ended := slices.Clone(c.ended)
	c.mu.Unlock()
	drained := 0
	for _, at := range ended {
		switch {
		case at.IsZero() || at.Equal(netHTTPAbort):
		case at.Equal(want):
			drained++
		default:
			return fmt.Sprintf("a read ended under the deadline %s, which the drain did not set (it set %s)",
				deadlineStamp(at), deadlineStamp(want))
		}
	}
	if drained == 0 {
		return fmt.Sprintf("no read ended under the drain's deadline %s: %d reads ended at a deadline",
			deadlineStamp(want), len(ended))
	}
	return ""
}

func deadlineStamp(at time.Time) string {
	if at.IsZero() {
		return "none"
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func refusalCode(body []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &refusal)
	return refusal.Code
}

func createClosedIssue(t *testing.T, handler http.Handler) model.Issue {
	t.Helper()
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "Closed"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the closed issue: status=%d body=%s", created.Code, created.Body.String())
	}
	closed := decodeBody[model.Issue](t, created)
	closeArtifactIssue(t, handler, closed.Key)
	return closed
}

// An answer given before an upload's body is read -
// 409 KEY_IN_FLIGHT to a repeat whose first upload still runs, 409 ISSUE_CLOSED to an upload to a
// closed issue - reaches the client as that answer over a real connection: a client that sends its
// whole multi-megabyte body before it reads, as WebKit and Firefox do, and net/http's own client,
// which reads while it sends. Without the drain net/http writes the answer with the body unread and
// closes the connection under the client still sending, which resets it. The repeat is the first
// upload sent again, its file the same and its boundary its own, since a repeat is judged by its
// body once it has arrived (TestARepeatFoundInFlightIsJudgedOnceItsBodyHasArrived).
func TestAnEarlyAnswerToAnUploadReachesAClientThatSendsItsWholeBodyFirst(t *testing.T) {
	t.Parallel()
	held := &heldFileStore{Memory: filestest.NewMemory(), reached: make(chan struct{})}
	handler, _, _ := newTestServer(t, testServerOptions{files: held})
	release, releaseOnce := heldUntilReleased(t)
	held.release = release
	served := httptest.NewServer(handler)
	testcleanup.Add(t, served.Close)
	running := createArtifactIssue(t, handler)
	closed := createClosedIssue(t, handler)

	file := bytes.Repeat([]byte("a"), 24<<20)
	first := make(chan sentUpload, 1)
	go func() { first <- sendUpload(t, handler, running.Key, "running-upload", file) }()
	testwait.Receive(t, "the first upload to reach the file store", held.reached)
	testcleanup.Add(t, func() {
		releaseOnce()
		testwait.Receive(t, "the first upload to answer once released", first)
	})

	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "big.bin"}, "big.bin",
		"application/octet-stream", file)
	if err != nil {
		t.Fatal(err)
	}
	upload := body.Bytes()
	for _, early := range []struct {
		name  string
		issue string
		key   string
		code  string
	}{
		{name: "a repeat while its first upload runs", issue: running.Key, key: "running-upload", code: contracts.IdempotencyKeyInFlight},
		{name: "a keyed upload to a closed issue", issue: closed.Key, key: "closed-upload", code: "ISSUE_CLOSED"},
		{name: "an unkeyed upload to a closed issue", issue: closed.Key, code: "ISSUE_CLOSED"},
	} {
		header := http.Header{}
		header.Set("Content-Type", bodyType)
		header.Set("X-Dispatch-User", "alice")
		if early.key != "" {
			header.Set(contracts.IdempotencyKeyHeader, early.key)
		}
		target := "/api/v1/issues/" + early.issue + "/artifacts"
		assertAnswer := func(t *testing.T, status int, answer []byte) {
			t.Helper()
			var refusal struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(answer, &refusal); status != http.StatusConflict || err != nil || refusal.Code != early.code {
				t.Fatalf("status=%d body=%q (%v), want 409 %s", status, answer, err, early.code)
			}
		}
		t.Run(early.name+", to a client that sends its whole body first", func(t *testing.T) {
			response, answer := sendWholeBodyThenRead(t, served.Listener.Addr().String(), target, header, upload)
			assertAnswer(t, response.StatusCode, answer)
		})
		t.Run(early.name+", to net/http's client", func(t *testing.T) {
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, served.URL+target, bytes.NewReader(upload))
			if err != nil {
				t.Fatal(err)
			}
			request.Header = header.Clone()
			response, err := served.Client().Do(request)
			if err != nil {
				t.Fatalf("post the upload: %v", err)
			}
			defer response.Body.Close()
			answer, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatalf("read the answer's body: %v", err)
			}
			assertAnswer(t, response.StatusCode, answer)
		})
	}
}

func endlessBody(n int64) *countingBody {
	return &countingBody{Reader: io.LimitReader(repeatedByte('a'), n)}
}

type repeatedByte byte

func (b repeatedByte) Read(p []byte) (int, error) {
	for index := range p {
		p[index] = byte(b)
	}
	return len(p), nil
}

// An early answer drains at most the route's own limit and one byte
// more (routeRow.BodyLimit): a body that runs past it is answered as the limit answers it, 413 with the
// route's refusal and none of the early answer's headers, and the rest is never read. A body inside
// the limit is read to its end and the early answer stands, whichever layer gave it: the keyed
// layer's KEY_IN_FLIGHT, the closed-issue refusal of an upload, LOGIN_CHANGED on a JSON route. A
// 401 stands past the limit too: a caller that resolves to nobody is refused before any limit is
// judged. A client that asked to be told to continue before sending its body is answered with none
// of it read.
func TestAnEarlyAnswerDrainsTheBodyUpToTheRoutesLimit(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	open := createArtifactIssue(t, handler)
	closed := createClosedIssue(t, handler)
	const uploadPattern = "/api/v1/issues/{key}/artifacts"
	repeated := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+open.Key+"/artifacts", endlessBody(keyedBodyMax))
	repeated.Header.Set("Content-Type", "multipart/form-data; boundary=x")
	repeated.SetPathValue("key", open.Key)
	holdKeyInFlight(t, database, "alice", "held", repeated.URL.Path, requestDigestOf(t, repeated, uploadPattern))

	multipartBody := map[string]string{"Content-Type": "multipart/form-data; boundary=x"}
	keyed := func(key string, header map[string]string) map[string]string {
		with := map[string]string{contracts.IdempotencyKeyHeader: key}
		for name, value := range header {
			with[name] = value
		}
		return with
	}
	toOpen := "/api/v1/issues/" + open.Key + "/artifacts"
	toClosed := "/api/v1/issues/" + closed.Key + "/artifacts"
	message := "/api/v1/issues/" + open.Key + "/messages"
	otherLogin := map[string]string{"Content-Type": "application/json", contracts.DispatchLoginHeader: "bob"}
	jsonBody := map[string]string{"Content-Type": "application/json"}
	for _, early := range []struct {
		name      string
		target    string
		header    map[string]string
		anonymous bool
		size      int64
		status    int
		code      string
		wantRead  int64
	}{
		{
			name: "a repeat while its first upload runs, past the upload limit", target: toOpen, header: keyed("held", multipartBody),
			size: keyedBodyMax + 1<<20, status: http.StatusRequestEntityTooLarge, code: "CAP_EXCEEDED", wantRead: keyedBodyMax + 1,
		},
		{
			name: "a repeat while its first upload runs, inside the upload limit", target: toOpen, header: keyed("held", multipartBody),
			size: keyedBodyMax, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight, wantRead: keyedBodyMax,
		},
		{
			name: "an upload to a closed issue past the upload limit", target: toClosed, header: multipartBody,
			size: keyedBodyMax + 1<<20, status: http.StatusRequestEntityTooLarge, code: "CAP_EXCEEDED", wantRead: keyedBodyMax + 1,
		},
		{
			name: "an upload to a closed issue inside the upload limit", target: toClosed, header: multipartBody,
			size: keyedBodyMax, status: http.StatusConflict, code: "ISSUE_CLOSED", wantRead: keyedBodyMax,
		},
		{
			name: "a message pressed by another login, past the JSON limit", target: message, header: otherLogin,
			size: 2 << 20, status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE", wantRead: maxJSONRequestBytes + 1,
		},
		{
			name: "a message pressed by another login, inside the JSON limit", target: message, header: otherLogin,
			size: 512 << 10, status: http.StatusConflict, code: contracts.DispatchLoginChanged, wantRead: 512 << 10,
		},
		{
			name: "an issue from a caller that resolves to nobody, past the JSON limit", target: "/api/v1/issues", header: jsonBody, anonymous: true,
			size: 8 << 20, status: http.StatusUnauthorized, wantRead: maxJSONRequestBytes + 1,
		},
		{
			name: "an issue from a caller that resolves to nobody, inside the JSON limit", target: "/api/v1/issues", header: jsonBody, anonymous: true,
			size: 512 << 10, status: http.StatusUnauthorized, wantRead: 512 << 10,
		},
		{
			name: "an upload to a closed issue that waits to be told to continue", target: toClosed,
			header: map[string]string{"Content-Type": "multipart/form-data; boundary=x", "Expect": "100-continue"},
			size:   4 << 20, status: http.StatusConflict, code: "ISSUE_CLOSED", wantRead: 0,
		},
	} {
		t.Run(early.name, func(t *testing.T) {
			sent := endlessBody(early.size)
			request := httptest.NewRequest(http.MethodPost, early.target, sent)
			if !early.anonymous {
				request.Header.Set("X-Dispatch-User", "alice")
			}
			for name, value := range early.header {
				request.Header.Set(name, value)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if code, _ := refusalOf(t, response); response.Code != early.status || (early.code != "" && code != early.code) {
				t.Fatalf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), early.status, early.code)
			}
			if read := sent.read.Load(); read != early.wantRead {
				t.Fatalf("read %d bytes of the %d-byte body, want %d", read, early.size, early.wantRead)
			}
			if early.status == http.StatusRequestEntityTooLarge {
				for _, name := range []string{contracts.IdempotencyKeyHeader, "Retry-After"} {
					if value := response.Header().Get(name); value != "" {
						t.Fatalf("the 413 carries the replaced answer's %s: %q", name, value)
					}
				}
				if !strings.Contains(response.Header().Get("Content-Type"), "application/json") {
					t.Fatalf("the 413's Content-Type = %q, want JSON", response.Header().Get("Content-Type"))
				}
			}
		})
	}
}

func holdKeyInFlight(t *testing.T, database *store.Store, login, key, path, digest string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		values ($1, $2, $3, 'POST', $4)
	`, login, key, digest, path); err != nil {
		t.Fatalf("hold the key %s in flight: %v", key, err)
	}
}

type heldFirstRun struct {
	running chan struct{}
	release chan struct{}
	fails   bool
	once    sync.Once
}

type keyedAnswered struct {
	status int
	body   string
	err    error
}

// A repeat whose key a first request still holds when
// it arrives is judged once its body has arrived, by that body's digest, as a fresh repeat is - not
// by what the key held before the body came, which a slow upload outlives. A first request that
// answered while the repeat's body arrived is replayed that answer; a request whose body differs
// from the first's is 422 KEY_REUSED, whether the first has answered or still runs; a first still
// running is 409 KEY_IN_FLIGHT; and one that released its key meanwhile (a 5xx) leaves the repeat
// to ask again, 409 KEY_IN_FLIGHT, since the repeat's body was read and not kept: that ask runs the
// request.
func TestARepeatFoundInFlightIsJudgedOnceItsBodyHasArrived(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		key         string
		repeat      string
		finishFirst bool
		firstFails  bool
		status      int
		code        string
	}{
		{
			name: "a repeat whose first request answers while its body arrives is replayed that answer", key: "answered",
			repeat: `{"n":1}`, finishFirst: true, status: http.StatusCreated,
		},
		{
			name: "a different request under a key whose first request answers while its body arrives", key: "answered-other",
			repeat: `{"n":2}`, finishFirst: true, status: http.StatusUnprocessableEntity, code: contracts.IdempotencyKeyReused,
		},
		{
			name: "a different request under a key whose first request still runs", key: "running-other",
			repeat: `{"n":2}`, status: http.StatusUnprocessableEntity, code: contracts.IdempotencyKeyReused,
		},
		{
			name: "a repeat whose first request still runs once its body has arrived", key: "running",
			repeat: `{"n":1}`, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight,
		},
		{
			name: "a repeat whose first request failed while its body arrived", key: "failed",
			repeat: `{"n":1}`, finishFirst: true, firstFails: true, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight,
		},
	}
	firsts := map[string]*heldFirstRun{}
	for _, judged := range cases {
		firsts[judged.key] = &heldFirstRun{running: make(chan struct{}), release: make(chan struct{}), fails: judged.firstFails}
	}
	rig := newKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		first := firsts[r.Header.Get(contracts.IdempotencyKeyHeader)]
		held := false
		first.once.Do(func() { held = true })
		if held {
			close(first.running)
			<-first.release
			if first.fails {
				WriteJSON(w, http.StatusServiceUnavailable, errorBody{Code: "BROKEN", Error: "the first run failed"})
				return
			}
		}
		answerRun(run, w, r)
	})
	found := make(chan struct{}, 1)
	rig.server.repeatFoundInFlight = func() { found <- struct{}{} }
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	const path = "/test/a/writes"

	for _, judged := range cases {
		t.Run(judged.name, func(t *testing.T) {
			first := firsts[judged.key]
			release := sync.OnceFunc(func() { close(first.release) })
			testcleanup.Add(t, release)
			firstAnswer := make(chan keyedAnswered, 1)
			ctx := testwait.Context(t)
			go func() {
				status, body, _, err := keyedPostContext(ctx, server, path, `{"n":1}`, judged.key)
				firstAnswer <- keyedAnswered{status: status, body: body, err: err}
			}()
			testwait.Receive(t, "the first request to run", first.running)
			header := http.Header{}
			header.Set("Content-Type", "application/json")
			header.Set("X-Dispatch-User", "alice")
			header.Set(contracts.IdempotencyKeyHeader, judged.key)
			repeat := sendPartOfBody(t, server.Listener.Addr().String(), http.MethodPost, path, header, len(judged.repeat), []byte(judged.repeat[:5]))
			testwait.Receive(t, "the repeat to find its key in flight", found)
			finishFirst := func() keyedAnswered {
				t.Helper()
				release()
				answered := testwait.Receive(t, "the first request to answer once released", firstAnswer)
				if answered.err != nil {
					t.Fatalf("the first request: %v", answered.err)
				}
				return answered
			}
			var firstGot keyedAnswered
			if judged.finishFirst {
				firstGot = finishFirst()
			}
			response, body := repeat.finish([]byte(judged.repeat[5:]))
			if !judged.finishFirst {
				firstGot = finishFirst()
			}

			if response.StatusCode != judged.status || refusalCode(body) != judged.code {
				t.Fatalf("the repeat: status=%d body=%s, want %d %s", response.StatusCode, body, judged.status, judged.code)
			}
			if echoed := response.Header.Get(contracts.IdempotencyKeyHeader); echoed != judged.key {
				t.Fatalf("the repeat's answer echoes the key as %q, want %q", echoed, judged.key)
			}
			if judged.status == http.StatusConflict && response.Header.Get("Retry-After") != "1" {
				t.Fatalf("the repeat's 409 carries Retry-After %q, want 1", response.Header.Get("Retry-After"))
			}
			if judged.status == http.StatusCreated &&
				(response.Header.Get(contracts.IdempotencyReplayedHeader) != "?1" || string(body) != firstGot.body) {
				t.Fatalf("the repeat answered %s replayed=%q, want the first request's answer %s replayed",
					body, response.Header.Get(contracts.IdempotencyReplayedHeader), firstGot.body)
			}
			if judged.firstFails {
				if firstGot.status != http.StatusServiceUnavailable {
					t.Fatalf("the first request answered %d %s, want its 503", firstGot.status, firstGot.body)
				}
				status, again, header, err := keyedPostContext(ctx, server, path, judged.repeat, judged.key)
				if err != nil || status != http.StatusCreated || header.Get(contracts.IdempotencyReplayedHeader) != "" {
					t.Fatalf("the ask after the 409: %d %s replayed=%q (%v), want the request run",
						status, again, header.Get(contracts.IdempotencyReplayedHeader), err)
				}
			}
		})
	}
}

// A drain is bounded in time as well as in bytes: a body that stops arriving is waited
// for at most bodyDrainLimit, and then the answer goes out as it stood, with the connection closed
// after it, rather than the request held open for as long as its client cares to. Both drains: the
// one every early answer waits behind (drainBeforeAnswer), here an upload to a closed issue and a
// message pressed by another login, and the keyed layer's reading of a repeat found in flight.
//
// The drain's deadline stays on the connection once a drain ends short of the body's end, whether
// its read failed or the body ran past the route's limit: net/http itself reads on after the
// answer, up to 256 KiB more of a body whose Content-Length leaves that little unread (its discard
// before the answer's header, and its Close of the body once the handler returns), and a deadline
// lifted there let a client that stalled hold the connection open after its answer - with the
// answer withheld too, where the body ran past the limit. So a 100 KB body that stalls is closed as
// soon as its answer is out, and a body that stalls just past the limit is answered 413 within the
// deadline and closed after it, as a 4 MiB body, of which net/http reads nothing more, always was.
//
// The drain's bound is judged by value, not by how long the answer took. The drain's clock is a
// fake that stands at start, so a drain sets its read deadline bodyDrainLimit past start, and the
// connection keeps that deadline off its socket until the test reaches it (deadlineConn). Before
// the test does, a read of the server's must wait on the socket under exactly that deadline, with
// every byte the client sent read and none of the answer written (awaitWaitingAt): an answer that
// did not wait for the drain's deadline, a drain that chose another bound or read another clock,
// and a deadline replaced after the drain set it each fail however loaded the machine is, and a
// right drain passes however long the machine took. Reached, the deadline goes on the socket as
// one already passed and the waiting read ends at once; every read that ended at a deadline must
// have ended under the drain's (judge). Since the socket reads with no deadline until then, a row
// that sends a megabyte past the JSON limit is answered 413 however slowly the drain reads it.
func TestADrainStopsWaitingForABodyThatStalls(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	drainDeadline := start.Add(bodyDrainLimit)
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory(), bodyDrainClock: clocktest.New(start)})
	server := httptest.NewUnstartedServer(handler)
	listener := &deadlineListener{Listener: server.Listener}
	server.Listener = listener
	server.Start()
	testcleanup.Add(t, server.Close)
	open := createArtifactIssue(t, handler)
	closed := createClosedIssue(t, handler)
	toOpen := "/api/v1/issues/" + open.Key + "/artifacts"
	toClosed := "/api/v1/issues/" + closed.Key + "/artifacts"
	message := "/api/v1/issues/" + open.Key + "/messages"
	holdKeyInFlight(t, database, "alice", "held", toOpen, "digest")
	holdKeyInFlight(t, database, "alice", "held-message", message, "digest")
	const multipart, jsonBody = "multipart/form-data; boundary=x", "application/json"
	const jsonLimit = int(maxJSONRequestBytes)
	opening := []byte("--x\r\n")
	pastTheLimit := bytes.Repeat([]byte("a"), jsonLimit+1)
	for _, stalled := range []struct {
		name, target, contentType, key, login string
		size                                  int
		sent                                  []byte
		status                                int
		code                                  string
	}{
		{
			name: "a 4 MiB upload to a closed issue", target: toClosed, contentType: multipart,
			size: 4 << 20, sent: opening, status: http.StatusConflict, code: "ISSUE_CLOSED",
		},
		{
			name: "a 100 KB upload to a closed issue", target: toClosed, contentType: multipart,
			size: 100_000, sent: opening, status: http.StatusConflict, code: "ISSUE_CLOSED",
		},
		{
			name: "a 4 MiB repeat whose first upload still runs", target: toOpen, contentType: multipart, key: "held",
			size: 4 << 20, sent: opening, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight,
		},
		{
			name: "a 100 KB repeat whose first upload still runs", target: toOpen, contentType: multipart, key: "held",
			size: 100_000, sent: opening, status: http.StatusConflict, code: contracts.IdempotencyKeyInFlight,
		},
		{
			name: "a message pressed by another login that stalls past the JSON limit", target: message, contentType: jsonBody,
			login: "bob", size: jsonLimit + 100_000, sent: pastTheLimit,
			status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE",
		},
		{
			name: "a repeat of a message whose first still runs that stalls past the JSON limit", target: message,
			contentType: jsonBody, key: "held-message", size: jsonLimit + 100_000, sent: pastTheLimit,
			status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE",
		},
	} {
		t.Run(stalled.name, func(t *testing.T) {
			header := http.Header{}
			header.Set("Content-Type", stalled.contentType)
			header.Set("X-Dispatch-User", "alice")
			if stalled.key != "" {
				header.Set(contracts.IdempotencyKeyHeader, stalled.key)
			}
			if stalled.login != "" {
				header.Set(contracts.DispatchLoginHeader, stalled.login)
			}
			body := sendPartOfBody(t, server.Listener.Addr().String(), http.MethodPost, stalled.target, header, stalled.size, stalled.sent)
			conn := listener.of(t, body.connection.LocalAddr())
			conn.awaitWaitingAt(t, drainDeadline, body.sent)
			conn.reach()
			response, answer := body.answer()
			if response.StatusCode != stalled.status || refusalCode(answer) != stalled.code {
				t.Fatalf("status=%d body=%s, want %d %s", response.StatusCode, answer, stalled.status, stalled.code)
			}
			if !response.Close {
				t.Fatal("the answer to a stalled body did not say Connection: close")
			}
			if !body.closedByServer() {
				t.Fatalf("the connection stayed open after the answer to a stalled %d-byte body", stalled.size)
			}
			if wrong := conn.judge(drainDeadline); wrong != "" {
				t.Fatalf("the stalled %d-byte body's drain: %s", stalled.size, wrong)
			}
		})
	}
}

// A client that asks to be told to continue before it
// sends its body (Expect: 100-continue) and is refused early gets the refusal with none of its body
// sent and no 100 Continue ahead of it, and the connection closes after it. Nothing of Dispatch
// reads such a body: the drain leaves it (drainBeforeAnswer), and the keyed layer answers a repeat
// found in flight at once rather than reading it to judge its digest. A read would have net/http
// send 100 Continue and wait for the whole body before the refusal went out.
func TestAnEarlyAnswerToAClientWaitingToContinueAsksForNoBody(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	open := createArtifactIssue(t, handler)
	closed := createClosedIssue(t, handler)
	toOpen := "/api/v1/issues/" + open.Key + "/artifacts"
	holdKeyInFlight(t, database, "alice", "held", toOpen, "digest")
	for _, early := range []struct {
		name, target, key, contentType, login, code string
	}{
		{
			name: "an upload to a closed issue", target: "/api/v1/issues/" + closed.Key + "/artifacts",
			contentType: "multipart/form-data; boundary=x", code: "ISSUE_CLOSED",
		},
		{
			name: "a repeat whose first upload still runs", target: toOpen, key: "held",
			contentType: "multipart/form-data; boundary=x", code: contracts.IdempotencyKeyInFlight,
		},
		{
			name: "a message pressed by another login", target: "/api/v1/issues/" + open.Key + "/messages",
			contentType: "application/json", login: "bob", code: contracts.DispatchLoginChanged,
		},
	} {
		t.Run(early.name, func(t *testing.T) {
			header := http.Header{}
			header.Set("Content-Type", early.contentType)
			header.Set("X-Dispatch-User", "alice")
			header.Set("Expect", "100-continue")
			if early.key != "" {
				header.Set(contracts.IdempotencyKeyHeader, early.key)
			}
			if early.login != "" {
				header.Set(contracts.DispatchLoginHeader, early.login)
			}
			body := sendPartOfBody(t, server.Listener.Addr().String(), http.MethodPost, early.target, header, 4<<20, nil)
			response, answer := body.answer()
			if response.StatusCode == http.StatusContinue {
				t.Fatal("the server asked for the body (100 Continue) instead of answering")
			}
			if response.StatusCode != http.StatusConflict || refusalCode(answer) != early.code {
				t.Fatalf("status=%d body=%s, want 409 %s", response.StatusCode, answer, early.code)
			}
			if !response.Close || !body.closedByServer() {
				t.Fatalf("the refusal left open a connection whose body was never sent (Connection: %q)", response.Header.Get("Connection"))
			}
		})
	}
}

// TestADrainAnswersAtOnceAfterAFailedReadOrAtItsOwnDeadline serves drainBeforeAnswer under the
// answer boundary on a drain clock an hour behind, so each drain deadline (readFor) has passed when
// it is set. A handler whose own read failed on a drain deadline is answered within a second,
// saying Connection: close, and no drain reads after it: the handler moves the drain clock two
// hours on, so a second drain would wait on the stalled body. One that then lifted that deadline is
// answered the same way, before net/http could read the rest of the body under the answer's own
// due. A body sent slowly to a handler that reads none of it is answered within a second, saying
// Connection: close, once the drain stopped at its own deadline, which the boundary keeps, so the
// connection closes within that second too.
func TestADrainAnswersAtOnceAfterAFailedReadOrAtItsOwnDeadline(t *testing.T) {
	t.Parallel()
	const margin = time.Second
	for _, row := range []struct {
		name   string
		reads  bool
		lifts  bool
		closes bool
	}{
		{name: "a handler whose read failed on the drain's deadline", reads: true, closes: true},
		{name: "a handler whose read failed on the drain's deadline and that lifted it", reads: true, lifts: true},
		{name: "a body sent slowly whose drain stops at its own deadline", closes: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			drains := clocktest.New(time.Now().Add(-time.Hour))
			served := &server{deps: Deps{BodyDrainClock: drains}}
			handler := served.drainBeforeAnswer(apiRoute{routeRow: routeRow{BodyLimit: jsonBodyLimit}, Version: apiV1}, func(w http.ResponseWriter, r *http.Request) {
				if row.reads {
					lift := served.readFor(w)
					if _, err := io.Copy(io.Discard, r.Body); !errors.Is(err, os.ErrDeadlineExceeded) {
						t.Errorf("the handler's read of the stalled body = %v, want the drain's deadline", err)
					}
					if row.lifts {
						lift()
					}
					drains.Advance(2 * time.Hour)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"code":"KEY_IN_FLIGHT"}`)
			})
			listening, _ := answerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: 5 * time.Second}})
			connection, err := net.Dial("tcp", listening.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = connection.Close() })
			const size = 200 << 10
			if _, err := fmt.Fprintf(connection, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n{\"title\":\"", size); err != nil {
				t.Fatal(err)
			}
			sent := time.Now()
			if !row.reads {
				go func() {
					chunk := bytes.Repeat([]byte("s"), 1<<10)
					pace := time.NewTicker(20 * time.Millisecond)
					defer pace.Stop()
					for written := 0; written < size; written += len(chunk) {
						select {
						case <-t.Context().Done():
							return
						case <-pace.C:
						}
						if _, err := connection.Write(chunk); err != nil {
							return
						}
					}
				}()
			}
			if err := connection.SetReadDeadline(sent.Add(margin)); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(connection)
			response, err := http.ReadResponse(reader, nil)
			if err != nil {
				t.Fatalf("no answer within %s of the request: %v", margin, err)
			}
			if _, err := io.Copy(io.Discard, response.Body); err != nil {
				t.Fatalf("read the answer's body: %v", err)
			}
			if response.StatusCode != http.StatusConflict || !response.Close {
				t.Fatalf("the answer was %d with Connection %q, want 409 with Connection: close", response.StatusCode, response.Header.Get("Connection"))
			}
			if !row.closes {
				return
			}
			if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
				t.Fatalf("the connection was still open %s after the request: %v", time.Since(sent), err)
			}
		})
	}
}

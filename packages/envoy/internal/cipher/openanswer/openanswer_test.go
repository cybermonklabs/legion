package openanswer_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/openanswer"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

const (
	endedPod = "0f7c1c0e-1111-4222-8333-00000000000a"
	otherPod = "0f7c1c0e-1111-4222-8333-00000000000b"

	// inTime is the bound of an end: its caller has lost its authority by then.
	inTime = 10 * time.Second
)

var errNoEnds = errors.New("the ends cannot be read")

type ends struct {
	mu      sync.Mutex
	ended   map[string]bool
	asked   int
	reading func(ctx context.Context, reading int) error
	looks   int
}

func (e *ends) Ended(ctx context.Context, origins ...serviceends.Origin) ([]bool, error) {
	e.mu.Lock()
	answers := make([]bool, len(origins))
	for i, origin := range origins {
		answers[i] = e.ended[origin.Pod]
	}
	e.asked++
	look := 0
	if _, isLook := ctx.Deadline(); isLook {
		e.looks++
		look = e.looks
	}
	e.mu.Unlock()
	if look > 0 && e.reading != nil {
		if err := e.reading(ctx, look); err != nil {
			return nil, err
		}
	}
	return answers, nil
}

func (e *ends) end(pod string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ended = map[string]bool{pod: true}
}

type serverConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}

	mu    sync.Mutex
	waits bool
}

func (c *serverConn) SetLinger(seconds int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waits = seconds != 0
	return nil
}

func (c *serverConn) dropsWhatIsLeft() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.waits
}

func (c *serverConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func (c *serverConn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}

type pipes struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (p pipes) Accept() (net.Conn, error) {
	select {
	case conn := <-p.conns:
		return conn, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}
func (p pipes) Close() error { close(p.closed); return nil }
func (pipes) Addr() net.Addr { return &net.TCPAddr{} }

type rig struct {
	answers *openanswer.Answers
	pipes   pipes
	logged  *bytes.Buffer
	stop    func()
}

func serve(ends *ends, work http.HandlerFunc) *rig {
	r := &rig{answers: openanswer.New(ends), pipes: pipes{conns: make(chan net.Conn), closed: make(chan struct{})}, logged: &bytes.Buffer{}}
	server := &http.Server{ErrorLog: log.New(r.logged, "", 0), Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx, done := r.answers.Begin(req.Context())
		defer done()
		if err := r.answers.Check(ctx, serviceends.Origin{Pod: req.Header.Get("Pod")}); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		work(w, req.WithContext(ctx))
	})}
	r.answers.Watch(server)
	running, stop := context.WithCancel(context.Background())
	var ending sync.WaitGroup
	ending.Go(func() { _ = server.Serve(r.pipes) })
	ending.Go(func() { r.answers.Run(running) })
	r.stop = func() {
		stop()
		_ = server.Close()
		ending.Wait()
	}
	return r
}

type client struct {
	conn   net.Conn
	reader *bufio.Reader
	server *serverConn
}

func (r *rig) connect() *client {
	near, far := net.Pipe()
	server := &serverConn{Conn: far, closed: make(chan struct{}), waits: true}
	r.pipes.conns <- server
	return &client{conn: near, reader: bufio.NewReader(near), server: server}
}

func requestOf(path, pod string) string {
	return "GET " + path + " HTTP/1.1\r\nHost: broker.test\r\nPod: " + pod + "\r\n\r\n"
}

func (c *client) send(t *testing.T, path, pod string) {
	t.Helper()
	_, err := io.WriteString(c.conn, requestOf(path, pod))
	require.NoError(t, err)
}

func (c *client) read() (string, error) {
	response, err := http.ReadResponse(c.reader, nil)
	if err != nil {
		return "", err
	}
	body, err := io.ReadAll(response.Body)
	return string(body), err
}

func (c *client) requireWhole(t *testing.T, want, what string) {
	t.Helper()
	got, err := c.read()
	require.NoError(t, err, what)
	require.Len(t, got, len(want), what)
	require.Equal(t, want, got, what)
}

var (
	small = strings.Repeat("s", 100)
	large = strings.Repeat("l", 1<<20)
)

func write(w http.ResponseWriter, body string) {
	_, _ = io.WriteString(w, body)
}

// TestAnEndedCallersAnswerClosesInTime ends the caller directly after a reading that misses the end, and each
// reading takes as long as it may.
func TestAnEndedCallersAnswerClosesInTime(t *testing.T) {
	for _, row := range []struct{ name, path, body string }{
		{"a_result_that_is_held", "/held", small},
		{"a_large_answer_that_nobody_reads", "/large", large},
		{"a_small_answer_whose_handler_has_returned", "/small", small},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ends := &ends{reading: func(context.Context, int) error { time.Sleep(openanswer.ReadLimit - time.Millisecond); return nil }}
				release := make(chan struct{})
				var mu sync.Mutex
				causes := map[string]error{}
				r := serve(ends, func(w http.ResponseWriter, req *http.Request) {
					if req.URL.Path == "/held" {
						select {
						case <-req.Context().Done():
						case <-release:
						}
						mu.Lock()
						causes[req.Header.Get("Pod")] = context.Cause(req.Context())
						mu.Unlock()
					}
					write(w, row.body)
				})
				defer r.stop()
				ended, other := r.connect(), r.connect()
				ended.send(t, row.path, endedPod)
				other.send(t, row.path, otherPod)
				time.Sleep(openanswer.Every + time.Millisecond)
				ends.end(endedPod)
				start := time.Now()
				select {
				case <-ended.server.closed:
				case <-time.After(time.Minute):
				}
				require.Less(t, time.Since(start), inTime, "the ended caller's answer closed too late")
				require.True(t, ended.server.dropsWhatIsLeft(), "the kernel would still give the ended caller what it holds for it")
				got, err := ended.read()
				require.Error(t, err)
				require.Less(t, len(got), len(row.body))
				synctest.Wait()
				require.False(t, other.server.isClosed(), "the end of one caller closed the answer of another")
				close(release)
				other.requireWhole(t, row.body, "the answer of a caller that has not ended")
				other.send(t, row.path, otherPod)
				other.requireWhole(t, row.body, "the next answer on the same connection")
				if row.path == "/held" {
					mu.Lock()
					require.ErrorIs(t, causes[endedPod], serviceends.ErrEnded)
					require.NoError(t, causes[otherPod])
					mu.Unlock()
				}
				require.Empty(t, r.logged.String(), "net/http complained about the close")
			})
		})
	}
}

func TestAConnectionIsClosedForTheAnswerItCarriesAlone(t *testing.T) {
	t.Run("an_answer_that_is_unfinished_when_the_next_request_comes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ends := &ends{}
			var mu sync.Mutex
			served := 0
			r := serve(ends, func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				served++
				mu.Unlock()
				write(w, large)
			})
			defer r.stop()
			c := r.connect()
			go func() { _, _ = io.WriteString(c.conn, requestOf("/", endedPod)+requestOf("/", otherPod)) }()
			time.Sleep(time.Second)
			ends.end(endedPod)
			start := time.Now()
			select {
			case <-c.server.closed:
			case <-time.After(time.Minute):
			}
			require.Less(t, time.Since(start), inTime)
			mu.Lock()
			require.Equal(t, 1, served)
			mu.Unlock()
		})
	})
	t.Run("the_answer_of_the_next_caller", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ends := &ends{reading: func(context.Context, int) error { time.Sleep(time.Second); return nil }}
			r := serve(ends, func(w http.ResponseWriter, req *http.Request) {
				if req.Header.Get("Pod") == endedPod {
					time.Sleep(openanswer.Every + 500*time.Millisecond)
				} else {
					time.Sleep(time.Minute)
				}
				write(w, small)
			})
			defer r.stop()
			c := r.connect()
			c.send(t, "/", endedPod)
			time.Sleep(time.Second)
			ends.end(endedPod)
			c.requireWhole(t, small, "the answer that was finished before the reading came back")
			c.send(t, "/", otherPod)
			c.requireWhole(t, small, "the answer that began while the reading was under way")
		})
	})
}

func TestAReadingThatFailsClosesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const failed, stalled, sound = 1, 2, 3
		ends := &ends{reading: func(ctx context.Context, reading int) error {
			switch reading {
			case failed:
				return errNoEnds
			case stalled:
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}}
		r := serve(ends, func(w http.ResponseWriter, req *http.Request) {
			wait, err := time.ParseDuration(req.URL.Query().Get("wait"))
			if err != nil {
				panic(err)
			}
			select {
			case <-time.After(wait):
			case <-req.Context().Done():
			}
			write(w, small)
		})
		defer r.stop()
		early, late, other := r.connect(), r.connect(), r.connect()
		early.send(t, "/?wait=8500ms", endedPod)
		late.send(t, "/?wait=1h", endedPod)
		other.send(t, "/?wait=1m", otherPod)
		synctest.Wait()
		start := time.Now()
		ends.end(endedPod)
		early.requireWhole(t, small, "the answer of an ended caller while nobody can read its end")
		require.Equal(t, 8500*time.Millisecond, time.Since(start), "a failed reading ended the work of the request")
		require.False(t, late.server.isClosed())
		<-late.server.closed
		require.Equal(t, sound*openanswer.Every, time.Since(start), "the first sound reading closes it")
		other.requireWhole(t, small, "the answer of a caller that has not ended")
	})
}

func TestTheJudgeAsksForEachOriginOfItsRequest(t *testing.T) {
	ends := &ends{}
	answers := openanswer.New(ends)
	ctx, done := answers.Begin(t.Context())
	defer done()
	require.NoError(t, serviceends.Judge(ctx))
	openanswer.State(ctx, serviceends.Origin{Issued: time.Now()})
	require.NoError(t, serviceends.Judge(ctx))
	require.Zero(t, ends.asked, "a caller without a pod and an account is nobody's end, so nothing is read for it")

	openanswer.State(ctx, serviceends.Origin{Pod: otherPod})
	require.NoError(t, serviceends.Judge(ctx))
	openanswer.State(ctx, serviceends.Origin{Pod: endedPod})
	ends.end(endedPod)
	require.ErrorIs(t, serviceends.Judge(ctx), serviceends.ErrEnded)
	require.NoError(t, serviceends.Judge(serviceends.WithJudge(ctx, nil)), "work that has to finish is not judged")

	stated, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	ends.reading = func(context.Context, int) error { return errNoEnds }
	err := serviceends.Judge(stated)
	require.ErrorIs(t, err, serviceends.ErrUnjudged)
	require.ErrorIs(t, err, errNoEnds)
	require.False(t, openanswer.Closed(ctx))
}

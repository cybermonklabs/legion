package pgrelay

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
)

// fakeServer speaks just enough of the server's side of the protocol for the relay's cuts: it
// takes a startup packet, answers AuthenticationOk, BackendKeyData with the next pid and
// ReadyForQuery, and then answers each simple Query: a COMMIT with CommandComplete COMMIT, any
// other with one DataRow and CommandComplete SELECT 1, each followed by ReadyForQuery. It records
// each query it was sent, so a test reads that a COMMIT whose answer was lost reached the server.
type fakeServer struct {
	listener net.Listener
	mu       sync.Mutex
	nextPID  uint32
	queries  []string
}

func startFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeServer{listener: listener, nextPID: 4100}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s
}

func message(kind byte, payload []byte) []byte {
	out := make([]byte, 5, 5+len(payload))
	out[0] = kind
	binary.BigEndian.PutUint32(out[1:], uint32(4+len(payload)))
	return append(out, payload...)
}

func (s *fakeServer) serve(conn net.Conn) {
	defer conn.Close()
	in := bufio.NewReader(conn)
	if _, _, err := readStartupPacket(in); err != nil {
		return
	}
	s.mu.Lock()
	s.nextPID++
	pid := s.nextPID
	s.mu.Unlock()
	key := make([]byte, 8)
	binary.BigEndian.PutUint32(key, pid)
	ready := message('Z', []byte{'I'})
	hello := append(append(message('R', []byte{0, 0, 0, 0}), message('K', key)...), ready...)
	if _, err := conn.Write(hello); err != nil {
		return
	}
	for {
		var header [5]byte
		if _, err := io.ReadFull(in, header[:]); err != nil {
			return
		}
		body := make([]byte, binary.BigEndian.Uint32(header[1:])-4)
		if _, err := io.ReadFull(in, body); err != nil {
			return
		}
		if header[0] != 'Q' {
			continue
		}
		query := strings.TrimRight(string(body), "\x00")
		s.mu.Lock()
		s.queries = append(s.queries, query)
		s.mu.Unlock()
		var answer []byte
		if query == "commit" {
			answer = message('C', []byte("COMMIT\x00"))
		} else {
			answer = append(message('D', []byte{0, 1, 0, 0, 0, 1, '1'}), message('C', []byte("SELECT 1\x00"))...)
		}
		if _, err := conn.Write(append(answer, ready...)); err != nil {
			return
		}
	}
}

func (s *fakeServer) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.queries...)
}

// fakeClient is a client's side: it asks for TLS first, as libpq's prefer does, then starts up and
// reads to its first ReadyForQuery, keeping the backend's pid.
type fakeClient struct {
	conn net.Conn
	in   *bufio.Reader
	pid  uint32
}

func dialRelay(t *testing.T, r *Relay) *fakeClient {
	t.Helper()
	conn, err := net.Dial("tcp", r.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	ssl := make([]byte, 8)
	binary.BigEndian.PutUint32(ssl, 8)
	binary.BigEndian.PutUint32(ssl[4:], sslRequestCode)
	if _, err := conn.Write(ssl); err != nil {
		t.Fatal(err)
	}
	c := &fakeClient{conn: conn, in: bufio.NewReader(conn)}
	if answer, err := c.in.ReadByte(); err != nil || answer != 'N' {
		t.Fatalf("the relay answered the SSLRequest %q, %v; want N", answer, err)
	}
	startup := []byte("\x00\x00\x00\x00\x00\x03\x00\x00user\x00test\x00\x00")
	binary.BigEndian.PutUint32(startup, uint32(len(startup)))
	if _, err := conn.Write(startup); err != nil {
		t.Fatal(err)
	}
	for _, m := range c.answer(t) {
		if m.kind == 'K' {
			c.pid = binary.BigEndian.Uint32(m.payload)
		}
	}
	if c.pid == 0 {
		t.Fatal("the startup's answer named no backend")
	}
	return c
}

type received struct {
	kind    byte
	payload []byte
}

// read reads messages to the next ReadyForQuery, and answers them with the error that ended the
// read early, nil when the answer came whole.
func (c *fakeClient) read() ([]received, error) {
	var got []received
	for {
		var header [5]byte
		if _, err := io.ReadFull(c.in, header[:]); err != nil {
			return got, err
		}
		payload := make([]byte, binary.BigEndian.Uint32(header[1:])-4)
		if _, err := io.ReadFull(c.in, payload); err != nil {
			return got, err
		}
		got = append(got, received{header[0], payload})
		if header[0] == 'Z' {
			return got, nil
		}
	}
}

func (c *fakeClient) answer(t *testing.T) []received {
	t.Helper()
	got, err := c.read()
	if err != nil {
		t.Fatalf("the answer through the relay ended early: %v (read %d messages)", err, len(got))
	}
	return got
}

func (c *fakeClient) query(t *testing.T, text string) {
	t.Helper()
	if _, err := c.conn.Write(message('Q', append([]byte(text), 0))); err != nil {
		t.Fatal(err)
	}
}

func awaitCut(t *testing.T, cut <-chan Cut) Cut {
	t.Helper()
	select {
	case c := <-cut:
		return c
	case <-time.After(30 * time.Second):
		t.Fatal("the armed cut was never reported")
		return Cut{}
	}
}

// TestTheRelayLosesTheAnswerItIsArmedFor drives the relay against a fake server: it answers an
// SSLRequest N itself, forwards a whole answer and records its DataRow's length, refuses to arm a
// backend no connection has, loses the answer to a COMMIT the server received while forwarding
// the answer to the query before it, and loses the next answer on another backend.
func TestTheRelayLosesTheAnswerItIsArmedFor(t *testing.T) {
	t.Parallel()
	server := startFakeServer(t)
	relay := Start(t, server.listener.Addr().String())

	committer := dialRelay(t, relay)
	committer.query(t, "select 1")
	if got := committer.answer(t); len(got) != 3 || got[0].kind != 'D' || got[1].kind != 'C' {
		t.Fatalf("a query's answer through the relay = %v, want DataRow, CommandComplete, ReadyForQuery", got)
	}
	if rows := relay.DataRows(); len(rows) != 1 || rows[0] != (DataRow{PID: committer.pid, Bytes: 12}) {
		t.Fatalf("the relay recorded the DataRows %v, want one of 12 bytes from backend %d", rows, committer.pid)
	}
	if _, err := relay.Arm(committer.pid+1000, CommitAnswer); err == nil {
		t.Fatal("the relay armed a cut on a backend no connection of it has")
	}

	cut, err := relay.Arm(committer.pid, CommitAnswer)
	if err != nil {
		t.Fatal(err)
	}
	committer.query(t, "select 2")
	committer.answer(t)
	committer.query(t, "commit")
	if got, err := committer.read(); err == nil || len(got) != 0 {
		t.Fatalf("the COMMIT's answer through an armed relay = %v, %v; want no message and a lost connection", got, err)
	}
	if got := awaitCut(t, cut); got.PID != committer.pid || got.Kind != CommitAnswer || got.Dropped != 18 {
		t.Fatalf("the relay reported the cut %+v, want backend %d's COMMIT answer, 18 bytes dropped", got, committer.pid)
	}
	if sent := server.sent(); len(sent) != 3 || sent[2] != "commit" {
		t.Fatalf("the server was sent %q, want the COMMIT whose answer was lost last", sent)
	}

	reader := dialRelay(t, relay)
	cut, err = relay.Arm(reader.pid, NextAnswer)
	if err != nil {
		t.Fatal(err)
	}
	reader.query(t, "select 3")
	if got, err := reader.read(); !errors.Is(err, io.EOF) || len(got) != 0 {
		t.Fatalf("the next answer through an armed relay = %v, %v; want no message and EOF", got, err)
	}
	if got := awaitCut(t, cut); got.PID != reader.pid || got.Kind != NextAnswer {
		t.Fatalf("the relay reported the cut %+v, want backend %d's next answer", got, reader.pid)
	}
}

func TestTheRelaySuppressesOnlyOneResponsesDataRowsAfterTheNamedCommits(t *testing.T) {
	t.Parallel()
	server := startFakeServer(t)
	relay := Start(t, server.listener.Addr().String())
	client := dialRelay(t, relay)
	cut, err := relay.ArmAfterCommits(client.pid, NextDataRows, 1)
	if err != nil {
		t.Fatal(err)
	}
	client.query(t, "select before commit")
	if got := client.answer(t); len(got) != 3 || got[0].kind != 'D' {
		t.Fatalf("pre-commit response changed: %v", got)
	}
	client.query(t, "commit")
	if got := client.answer(t); len(got) != 2 || got[0].kind != 'C' || got[1].kind != 'Z' {
		t.Fatalf("commit response changed: %v", got)
	}
	client.query(t, "select suppressed")
	if got := client.answer(t); len(got) != 2 || got[0].kind != 'C' || got[1].kind != 'Z' {
		t.Fatalf("suppressed response=%v; want CommandComplete and ReadyForQuery without a DataRow", got)
	}
	if got := awaitCut(t, cut); got.PID != client.pid || got.Kind != NextDataRows || got.Dropped != 12 {
		t.Fatalf("suppressed cut=%+v", got)
	}
	client.query(t, "select after suppression")
	if got := client.answer(t); len(got) != 3 || got[0].kind != 'D' {
		t.Fatalf("same-backend response after one-shot fault changed: %v", got)
	}
}

// Package vwstest is a stand-in vwsd for tests: it serves admin/admin.sock or record.sock in a run directory of
// the test's own, one request per connection, framed as lattice.vws.v1 frames it (a 4-byte
// big-endian length, then an Envelope). Its framing is its own, not vwsclient's, so a client that
// frames wrongly fails against it.
package vwstest

import (
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// Server is the stand-in vwsd. Run is its run directory, the one vwsclient.New takes.
type Server struct {
	Run string

	mu       sync.Mutex
	answer   func(*vwsv1.Request) *vwsv1.Envelope
	record   bool
	raw      func() []byte
	requests []*vwsv1.Request
}

// Serve starts a stand-in vwsd that answers each request with answer, until the test ends.
func Serve(t testing.TB, answer func(*vwsv1.Request) *vwsv1.Envelope) *Server {
	t.Helper()
	return start(t, &Server{answer: answer})
}

// ServeRecord serves only record.sock, so an admin call cannot pass a role's task-copy test.
func ServeRecord(t testing.TB, answer func(*vwsv1.Request) *vwsv1.Envelope) *Server {
	t.Helper()
	return start(t, &Server{answer: answer, record: true})
}

// ServeRaw starts a stand-in vwsd that writes the bytes raw returns in place of an answer, for a
// test of what a client does with a frame vwsd never sends.
func ServeRaw(t testing.TB, raw func() []byte) *Server {
	t.Helper()
	return start(t, &Server{raw: raw})
}

func start(t testing.TB, s *Server) *Server {
	t.Helper()
	s.Run = testtmp.Dir(t, "admin/admin.sock")
	if err := os.Mkdir(filepath.Join(s.Run, "admin"), 0o755); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(s.Run, "admin", "admin.sock")
	if s.record {
		socket = filepath.Join(s.Run, "record.sock")
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			s.serve(conn)
		}
	}()
	return s
}

// Requests is every request the stand-in has read, in order.
func (s *Server) Requests() []*vwsv1.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*vwsv1.Request(nil), s.requests...)
}

func (s *Server) serve(conn net.Conn) {
	defer conn.Close()
	var size [4]byte
	if _, err := io.ReadFull(conn, size[:]); err != nil {
		return
	}
	body := make([]byte, binary.BigEndian.Uint32(size[:]))
	if _, err := io.ReadFull(conn, body); err != nil {
		return
	}
	var request vwsv1.Envelope
	if err := proto.Unmarshal(body, &request); err != nil {
		return
	}
	s.mu.Lock()
	s.requests = append(s.requests, request.GetRequest())
	s.mu.Unlock()
	if s.raw != nil {
		_, _ = conn.Write(s.raw())
		return
	}
	answer, err := proto.Marshal(s.answer(request.GetRequest()))
	if err != nil {
		return
	}
	binary.BigEndian.PutUint32(size[:], uint32(len(answer)))
	_, _ = conn.Write(append(size[:], answer...))
}

// Response is the answer that carries r.
func Response(r *vwsv1.Response) *vwsv1.Envelope {
	return &vwsv1.Envelope{Body: &vwsv1.Envelope_Response{Response: r}}
}

// Failure is the answer that carries vwsd's Error.
func Failure(code vwsv1.Error_Code, message string) *vwsv1.Envelope {
	return &vwsv1.Envelope{Body: &vwsv1.Envelope_Error{Error: &vwsv1.Error{Code: code, Message: message}}}
}

// Status is the answer to a status request that reports state and reason.
func Status(state vwsv1.StatusResult_State, reason string) *vwsv1.Envelope {
	return Response(&vwsv1.Response{Member: &vwsv1.Response_Status{Status: &vwsv1.StatusResult{State: state, Reason: reason}}})
}

// Mounted is the answer to a mount request that names mountID.
func Mounted(mountID string) *vwsv1.Envelope {
	return Response(&vwsv1.Response{Member: &vwsv1.Response_Mount{Mount: &vwsv1.MountResult{MountId: []byte(mountID)}}})
}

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

type Server struct {
	Run string

	mu       sync.Mutex
	answer   func(*vwsv1.Request) *vwsv1.Envelope
	raw      func() []byte
	requests []*vwsv1.Request
}

func Serve(t testing.TB, answer func(*vwsv1.Request) *vwsv1.Envelope) *Server {
	t.Helper()
	return start(t, filepath.Join("admin", "admin.sock"), &Server{answer: answer})
}

func ServeRecord(t testing.TB, answer func(*vwsv1.Request) *vwsv1.Envelope) *Server {
	t.Helper()
	return start(t, "record.sock", &Server{answer: answer})
}

func ServeRaw(t testing.TB, raw func() []byte) *Server {
	t.Helper()
	return start(t, filepath.Join("admin", "admin.sock"), &Server{raw: raw})
}

func start(t testing.TB, socket string, s *Server) *Server {
	t.Helper()
	s.Run = testtmp.Dir(t, socket)
	socket = filepath.Join(s.Run, socket)
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		t.Fatal(err)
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

func Response(r *vwsv1.Response) *vwsv1.Envelope {
	return &vwsv1.Envelope{Body: &vwsv1.Envelope_Response{Response: r}}
}

func Failure(code vwsv1.Error_Code, message string) *vwsv1.Envelope {
	return &vwsv1.Envelope{Body: &vwsv1.Envelope_Error{Error: &vwsv1.Error{Code: code, Message: message}}}
}

func Status(state vwsv1.StatusResult_State, reason string) *vwsv1.Envelope {
	return Response(&vwsv1.Response{Member: &vwsv1.Response_Status{Status: &vwsv1.StatusResult{State: state, Reason: reason}}})
}

func Mounted(mountID string) *vwsv1.Envelope {
	return Response(&vwsv1.Response{Member: &vwsv1.Response_Mount{Mount: &vwsv1.MountResult{MountId: []byte(mountID)}}})
}

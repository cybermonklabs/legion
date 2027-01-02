package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/spf13/cobra"
)

func runMCPServe(cmd *cobra.Command, _ []string) error {
	slack, err := slackEnvironment()
	if err != nil {
		return opsFailure(err)
	}
	server, err := envoytools.NewServer(envoytools.Options{
		Config:  opsConfig(cmd),
		Slack:   slack,
		Version: cmd.Root().Version,
	})
	if err != nil {
		return opsFailure(err)
	}
	stream := newAnsweredStream(cmd.InOrStdin(), cmd.OutOrStdout())
	if err := server.Run(cmd.Context(), &mcp.IOTransport{Reader: stream, Writer: stream}); err != nil && !errors.Is(err, io.EOF) {
		return clikit.Failure(clikit.Problem{Code: "TRANSPORT", Detail: "The MCP connection on stdin and stdout failed: " + err.Error() + "."})
	}
	return nil
}

type answeredStream struct {
	in     io.Reader
	out    io.Writer
	unread []byte
	broken bool

	mu      sync.Mutex
	pending map[any]int
	changed chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func newAnsweredStream(in io.Reader, out io.Writer) *answeredStream {
	return &answeredStream{in: in, out: out, pending: map[any]int{}, changed: make(chan struct{}), closed: make(chan struct{})}
}

func (s *answeredStream) Read(p []byte) (int, error) {
	n, err := s.in.Read(p)
	s.scan(p[:n], err != nil)
	if err != nil {
		s.waitAnswered()
	}
	return n, err
}

func (s *answeredStream) scan(read []byte, ended bool) {
	if s.broken {
		return
	}
	s.unread = append(s.unread, read...)
	if !ended && !bytes.ContainsAny(read, "\n\r") {
		return
	}
	for {
		rest := bytes.TrimLeft(s.unread, " \t\r\n")
		if len(rest) == 0 {
			s.unread = s.unread[:0]
			return
		}
		decoder := json.NewDecoder(bytes.NewReader(rest))
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			s.unread, s.broken = rest, ended || !errors.Is(err, io.ErrUnexpectedEOF)
			return
		}
		s.unread = rest[decoder.InputOffset():]
		for _, message := range messages(value) {
			request, ok := message.(*jsonrpc.Request)
			switch {
			case !ok:
			case request.IsCall():
				s.update(func(pending map[any]int) { pending[request.ID.Raw()]++ })
			case request.Method == "notifications/cancelled":
				if id, ok := cancelledID(request.Params); ok {
					s.update(func(pending map[any]int) { delete(pending, id) })
				}
			}
		}
	}
}

func (s *answeredStream) Write(p []byte) (int, error) {
	n, err := s.out.Write(p)
	if err != nil {
		return n, err
	}
	decoder := json.NewDecoder(bytes.NewReader(p))
	for {
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return n, nil
		}
		for _, message := range messages(value) {
			if response, ok := message.(*jsonrpc.Response); ok {
				id := response.ID.Raw()
				s.update(func(pending map[any]int) {
					if pending[id] > 1 {
						pending[id]--
					} else {
						delete(pending, id)
					}
				})
			}
		}
	}
}

func (s *answeredStream) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *answeredStream) update(change func(map[any]int)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s.pending)
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *answeredStream) waitAnswered() {
	for {
		s.mu.Lock()
		waiting, changed := len(s.pending), s.changed
		s.mu.Unlock()
		if waiting == 0 {
			return
		}
		select {
		case <-changed:
		case <-s.closed:
			return
		}
	}
}

func messages(value json.RawMessage) []jsonrpc.Message {
	var batch []json.RawMessage
	if json.Unmarshal(value, &batch) != nil {
		batch = []json.RawMessage{value}
	}
	var decoded []jsonrpc.Message
	for _, raw := range batch {
		if message, err := jsonrpc.DecodeMessage(raw); err == nil {
			decoded = append(decoded, message)
		}
	}
	return decoded
}

func cancelledID(params json.RawMessage) (any, bool) {
	decoder := json.NewDecoder(bytes.NewReader(params))
	decoder.UseNumber()
	var cancelled struct {
		RequestID any `json:"requestId"`
	}
	if decoder.Decode(&cancelled) != nil || cancelled.RequestID == nil {
		return nil, false
	}
	id, err := jsonrpc.MakeID(cancelled.RequestID)
	if err != nil || !id.IsValid() {
		return nil, false
	}
	return id.Raw(), true
}

package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/sjawhar/envoy/agenthost/abi"
)

const listenerReadLimit = 1 << 20

type request struct {
	Op      string `json:"op"`
	SID     int64  `json:"sid,omitempty"`
	Subject string `json:"subject,omitempty"`
	Data    []byte `json:"data,omitempty"`
}

type response struct {
	Op      string              `json:"op"`
	SID     int64               `json:"sid"`
	Subject string              `json:"subject"`
	Reply   string              `json:"reply"`
	Headers map[string][]string `json:"headers"`
	Data    []byte              `json:"data"`
	Code    string              `json:"code"`
}

type pendingRequest struct {
	sid     int64
	subject string
	refusal atomic.Pointer[RefusalError]
}

type socket struct {
	conn     *websocket.Conn
	ctx      context.Context
	cancel   context.CancelCauseFunc
	liveView bool
	ready    atomic.Bool
	pending  atomic.Pointer[pendingRequest]
}

func newSocket(ctx context.Context, conn *websocket.Conn, liveView bool) *socket {
	ctx, cancel := context.WithCancelCause(ctx)
	conn.SetReadLimit(-1)
	return &socket{conn: conn, ctx: ctx, cancel: cancel, liveView: liveView}
}

func encode(frame request) ([]byte, error) {
	if len(frame.Data) > listenerReadLimit || len(frame.Subject) > listenerReadLimit {
		return nil, fmt.Errorf("the listener relay request exceeds %d bytes", listenerReadLimit)
	}
	data, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	if len(data) > listenerReadLimit {
		return nil, fmt.Errorf("the listener relay request exceeds %d bytes", listenerReadLimit)
	}
	return data, nil
}

func (s *socket) send(frame request) error {
	ctx, cancel := context.WithTimeout(s.ctx, operationLimit)
	defer cancel()
	return s.sendWithin(ctx, frame)
}

func (s *socket) sendWithin(ctx context.Context, frame request) error {
	data, err := encode(frame)
	if err != nil {
		return err
	}
	ctx, stop := s.bound(ctx)
	defer stop()
	pending := &pendingRequest{sid: frame.SID, subject: frame.Subject}
	s.pending.Store(pending)
	defer s.pending.Store(nil)
	if err := s.conn.Write(ctx, websocket.MessageText, data); err != nil {
		err = s.socketError(ctx, err)
		s.cancel(err)
		return err
	}
	err = s.ping(ctx)
	if err != nil {
		s.cancel(err)
	}
	if refusal := pending.refusal.Load(); refusal != nil {
		return refusal
	}
	return err
}

func (s *socket) closeWithin(code websocket.StatusCode, reason string, grace time.Duration) {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = s.conn.Close(code, reason)
	}()
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
		s.cancel(errors.New("the listener relay did not answer the close within its grace"))
		<-closed
	}
}

func (s *socket) ping(ctx context.Context) error {
	if cause := context.Cause(s.ctx); cause != nil {
		return cause
	}
	ctx, stop := s.bound(ctx)
	defer stop()
	if err := s.conn.Ping(ctx); err != nil {
		return s.socketError(ctx, err)
	}
	return nil
}

func (s *socket) bound(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	unwatch := context.AfterFunc(s.ctx, cancel)
	return ctx, func() {
		unwatch()
		cancel()
	}
}

func (s *socket) socketError(ctx context.Context, err error) error {
	if errors.Is(err, net.ErrClosed) {
		select {
		case <-s.ctx.Done():
		case <-ctx.Done():
		}
	}
	if cause := context.Cause(s.ctx); cause != nil {
		return cause
	}
	return err
}

func (s *socket) read(r *Relay) error {
	for {
		_, reader, err := s.conn.Reader(s.ctx)
		if err != nil {
			return closeError(err)
		}
		data, err := io.ReadAll(io.LimitReader(reader, maxFrameBytes+1))
		if err != nil {
			return closeError(err)
		}
		if len(data) > maxFrameBytes {
			if _, err := io.Copy(io.Discard, reader); err != nil {
				return closeError(err)
			}
			continue
		}
		var frame response
		if err := json.Unmarshal(data, &frame); err != nil {
			continue
		}
		switch frame.Op {
		case "err":
			if pending := s.pending.Load(); pending != nil && pending.sid == frame.SID && frame.Code != "" {
				pending.refusal.CompareAndSwap(nil, &RefusalError{Code: frame.Code, Subject: pending.subject})
			}
		case "msg":
			if !r.wanted.Load() || frame.SID != deliverySID || frame.Subject != r.delivery || frame.Data == nil || !validHeaders(frame.Headers) {
				continue
			}
			r.queue.push(abi.Frame{Subject: frame.Subject, Reply: frame.Reply, Header: frame.Headers, Data: frame.Data})
		}
	}
}

func validHeaders(headers map[string][]string) bool {
	if headers == nil {
		return false
	}
	for _, values := range headers {
		if values == nil {
			return false
		}
	}
	return true
}

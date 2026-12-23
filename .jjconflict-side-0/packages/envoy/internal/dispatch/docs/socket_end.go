package docs

import (
	"bytes"
	"context"
	"net"
	"sync"

	gws "github.com/gorilla/websocket"
)

type socketEnd struct {
	own, request    context.Context
	mu              sync.Mutex
	ended           bool
	upgraded        bool
	header          []byte
	left            int64
	passing         bool
	frames          int
	framesBeforeEnd int
	parts           [][]byte
}

func newSocketEnd(own, request context.Context) *socketEnd {
	return &socketEnd{own: own, request: request}
}

func (e *socketEnd) noteEnd() {
	if !e.ended && (e.own.Err() != nil || e.request.Err() != nil) {
		e.ended = true
		e.framesBeforeEnd = e.frames
	}
}

func (e *socketEnd) framesWrittenBeforeEnd() (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteEnd()
	return e.framesBeforeEnd, e.ended
}

func (e *socketEnd) refusesMessage() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteEnd()
	return e.ended
}

func (e *socketEnd) decide(p []byte) ([][]byte, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.upgraded {
		e.upgraded = true
		return nil, true
	}
	e.noteEnd()
	e.parts = e.parts[:0]
	whole := len(e.header) == 0
	headerAt := -1
	for i := 0; i < len(p); {
		if e.left > 0 {
			n := int(min(int64(len(p)-i), e.left))
			if e.passing {
				e.parts = append(e.parts, p[i:i+n])
			} else {
				whole = false
			}
			e.left -= int64(n)
			i += n
			continue
		}
		if len(e.header) == 0 {
			headerAt = i
		}
		n := min(frameHeaderLength(e.header)-len(e.header), len(p)-i)
		e.header = append(e.header, p[i:i+n]...)
		i += n
		if len(e.header) < frameHeaderLength(e.header) {
			continue
		}
		e.passing = e.admits(e.header[0])
		if !e.passing {
			whole = false
		} else {
			e.frames++
			if headerAt >= 0 {
				e.parts = append(e.parts, p[headerAt:i])
			} else {
				e.parts = append(e.parts, bytes.Clone(e.header))
			}
		}
		e.left = max(framePayloadLength(e.header), 0)
		e.header, headerAt = e.header[:0], -1
	}
	if len(e.header) > 0 {
		whole = false
	}
	return e.parts, whole
}

func (e *socketEnd) admits(first byte) bool {
	return !e.ended || first&0x0f == gws.CloseMessage
}

type socketEndConn struct {
	net.Conn
	end *socketEnd
}

func (c *socketEndConn) Write(p []byte) (int, error) {
	parts, whole := c.end.decide(p)
	defer clear(parts)
	if whole {
		return c.Conn.Write(p)
	}
	if len(parts) > 0 {
		buffers := net.Buffers(parts)
		if _, err := buffers.WriteTo(c.Conn); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

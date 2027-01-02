package agentloop

import (
	"bytes"
	"encoding/json"

	aisdk "github.com/grafana/ai-sdk"
)

const draftGrowth = 8

type argumentDraft struct {
	name   string
	text   []byte
	parsed int
	sent   json.RawMessage
	closed bool
	scan   draftScan
}

type draftState uint8

const (
	expectValue draftState = iota
	expectKey
	inKey
	expectColon
	inString
	inScalar
	expectEnd
)

type draftScan struct {
	stack     []byte
	state     draftState
	canClose  bool
	escape    int
	escapeAt  int
	safe      int
	safeDepth int
	broken    bool
}

func (c *caller) startToolInput(part aisdk.StreamToolInputStart) {
	if c.onToolInput == nil {
		return
	}
	if d, repeated := c.drafts[part.ID]; repeated {
		*d = argumentDraft{name: part.ToolName, sent: d.sent, closed: true}
		return
	}
	if c.drafts == nil {
		c.drafts = map[string]*argumentDraft{}
	}
	c.drafts[part.ID] = &argumentDraft{name: part.ToolName, closed: part.ProviderExecuted}
}

func (c *caller) addToolInput(id, delta string) {
	d := c.drafts[id]
	if d == nil || d.closed {
		return
	}
	d.write(delta)
	if snapshot, due := d.read(); due {
		c.sendToolInput(id, d, snapshot)
	}
}

func (c *caller) endToolInput(call aisdk.StreamToolCall) {
	if c.onToolInput == nil || call.ProviderExecuted {
		return
	}
	d := c.drafts[call.ToolCallID]
	if d == nil {
		if c.drafts == nil {
			c.drafts = map[string]*argumentDraft{}
		}
		d = &argumentDraft{}
		c.drafts[call.ToolCallID] = d
	}
	*d = argumentDraft{name: call.ToolName, sent: d.sent, closed: true}
	if json.Valid(call.Input) && !bytes.Equal(call.Input, d.sent) {
		c.sendToolInput(call.ToolCallID, d, call.Input)
	}
}

func (c *caller) sendToolInput(id string, d *argumentDraft, snapshot json.RawMessage) {
	d.sent = snapshot
	if c.failure() != nil {
		return
	}
	handed := bytes.Clone(snapshot)
	c.callback("OnToolInput", func() error { return c.onToolInput(id, d.name, handed) })
}

func (d *argumentDraft) write(delta string) {
	for i := range len(delta) {
		d.scan.step(delta[i], len(d.text)+i)
	}
	d.text = append(d.text, delta...)
}

func (d *argumentDraft) read() (json.RawMessage, bool) {
	n := len(d.text)
	if n-d.parsed < max(d.parsed/draftGrowth, 1) {
		return nil, false
	}
	d.parsed = n
	snapshot := d.snapshot()
	if snapshot == nil || bytes.Equal(snapshot, d.sent) {
		return nil, false
	}
	return snapshot, true
}

func (d *argumentDraft) snapshot() json.RawMessage {
	s := &d.scan
	if s.broken {
		return nil
	}
	end, depth, open := s.safe, s.safeDepth, s.state == inString
	if open {
		end, depth = len(d.text), len(s.stack)
		if s.escape != 0 {
			end = s.escapeAt
		}
	}
	if end == 0 {
		return nil
	}
	out := make([]byte, 0, end+depth+1)
	out = append(out, d.text[:end]...)
	if open {
		out = append(out, '"')
	}
	for i := depth - 1; i >= 0; i-- {
		if s.stack[i] == '{' {
			out = append(out, '}')
		} else {
			out = append(out, ']')
		}
	}
	if !json.Valid(out) {
		return nil
	}
	return out
}

func (s *draftScan) step(c byte, at int) {
	if s.broken {
		return
	}
	if s.state == inKey || s.state == inString {
		switch {
		case s.escape < 0:
			s.escape = 0
			if c == 'u' {
				s.escape = 4
			}
		case s.escape > 0:
			s.escape--
		case c == '\\':
			s.escape, s.escapeAt = -1, at
		case c == '"' && s.state == inKey:
			s.state = expectColon
		case c == '"':
			s.whole(at + 1)
		}
		return
	}
	if s.state == inScalar {
		if scalarByte(c) {
			return
		}
		s.whole(at)
	}
	switch c {
	case ' ', '\t', '\n', '\r':
	case '{', '[':
		if s.state != expectValue {
			s.broken = true
			return
		}
		s.stack = append(s.stack, c)
		s.state, s.canClose = expectValue, true
		if c == '{' {
			s.state = expectKey
		}
		s.safe, s.safeDepth = at+1, len(s.stack)
	case '}', ']':
		n := len(s.stack)
		open := byte('{')
		if c == ']' {
			open = '['
		}
		empty := s.canClose && (s.state == expectKey || s.state == expectValue)
		if n == 0 || s.stack[n-1] != open || s.state != expectEnd && !empty {
			s.broken = true
			return
		}
		s.stack = s.stack[:n-1]
		s.whole(at + 1)
	case ',':
		n := len(s.stack)
		if n == 0 || s.state != expectEnd {
			s.broken = true
			return
		}
		s.state, s.canClose = expectValue, false
		if s.stack[n-1] == '{' {
			s.state = expectKey
		}
	case ':':
		if s.state != expectColon {
			s.broken = true
			return
		}
		s.state, s.canClose = expectValue, false
	case '"':
		switch s.state {
		case expectKey:
			s.state = inKey
		case expectValue:
			s.state = inString
		default:
			s.broken = true
		}
	default:
		if s.state != expectValue || !scalarByte(c) {
			s.broken = true
			return
		}
		s.state = inScalar
	}
}

func (s *draftScan) whole(end int) {
	s.state = expectEnd
	s.safe, s.safeDepth = end, len(s.stack)
}

func scalarByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '+' || c == '-'
}

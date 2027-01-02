package agentloop

import (
	"bytes"
	"encoding/json"
	"strings"

	aisdk "github.com/grafana/ai-sdk"
	"github.com/grafana/ai-sdk/output"
)

var partialArguments = output.JSON()

const (
	draftGrowth   = 8
	draftMaxDepth = 64
)

type argumentDraft struct {
	name     string
	text     strings.Builder
	parsed   int
	sent     json.RawMessage
	depth    int
	inString bool
	escaped  bool
	closed   bool
}

func (c *caller) startToolInput(part aisdk.StreamToolInputStart) {
	if c.onToolInput == nil {
		return
	}
	if c.drafts == nil {
		c.drafts = map[string]*argumentDraft{}
	}
	_, repeated := c.drafts[part.ID]
	c.drafts[part.ID] = &argumentDraft{name: part.ToolName, closed: repeated || part.ProviderExecuted}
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
		d = &argumentDraft{name: call.ToolName}
		c.drafts[call.ToolCallID] = d
	}
	if d.closed {
		return
	}
	d.closed = true
	d.text.Reset()
	if json.Valid(call.Input) && !bytes.Equal(call.Input, d.sent) {
		c.sendToolInput(call.ToolCallID, d, call.Input)
	}
	d.sent = nil
}

func (c *caller) sendToolInput(id string, d *argumentDraft, snapshot json.RawMessage) {
	d.sent = snapshot
	if c.failure() != nil {
		return
	}
	c.callback("OnToolInput", func() error { return c.onToolInput(id, d.name, snapshot) })
}

func (d *argumentDraft) write(delta string) {
	d.text.WriteString(delta)
	for i := range len(delta) {
		ch := delta[i]
		switch {
		case d.escaped:
			d.escaped = false
		case d.inString:
			d.escaped, d.inString = ch == '\\', ch != '"'
		case ch == '"':
			d.inString = true
		case ch == '{' || ch == '[':
			d.depth++
		case ch == '}' || ch == ']':
			d.depth--
		}
	}
}

func (d *argumentDraft) read() (json.RawMessage, bool) {
	n := d.text.Len()
	if n-d.parsed < max(d.parsed/draftGrowth, 1) || d.depth > draftMaxDepth {
		return nil, false
	}
	d.parsed = n
	value, parsed := partialArguments.ParsePartial(d.text.String())
	raw, isRaw := value.(json.RawMessage)
	if !parsed || !isRaw || bytes.Equal(raw, d.sent) {
		return nil, false
	}
	return raw, true
}

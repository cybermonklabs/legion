package agentloop

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/grafana/ai-sdk/output"
)

// partialArguments reads a tool call's arguments as they stream: whole JSON as it is, a partial
// text closed where it stops, as the SDK reads a final reply's partial objects.
var partialArguments = output.JSON()

// toolInputGrowth is how much a call's arguments grow between reads: by an eighth of what the last
// read saw. So reading a call as it streams costs a fixed multiple of its length, and the snapshots
// of a long call add up to about nine times its bytes, where a read at each delta would be
// quadratic in both; a short call is still read at each of its first deltas.
const toolInputGrowth = 8

// toolInput is one tool call's arguments while they stream: the tool's name, the text so far,
// how much of it was last read, and the snapshot OnToolInput was last given.
type toolInput struct {
	name   string
	text   strings.Builder
	parsed int
	sent   json.RawMessage
}

func (c *caller) startToolInput(id, name string) {
	if c.onToolInput == nil {
		return
	}
	if c.toolInputs == nil {
		c.toolInputs = map[string]*toolInput{}
	}
	c.toolInputs[id] = &toolInput{name: name}
}

// addToolInput adds delta to the arguments of the call id and gives OnToolInput their snapshot
// when one is due; end reads the whole text, whatever its size, and forgets the call.
func (c *caller) addToolInput(id, delta string, end bool) {
	in := c.toolInputs[id]
	if in == nil {
		return
	}
	in.text.WriteString(delta)
	snapshot, due := in.snapshot(end)
	if end {
		delete(c.toolInputs, id)
	}
	if !due || c.failure() != nil {
		return
	}
	c.callback("OnToolInput", func() error { return c.onToolInput(id, in.name, snapshot) })
}

// snapshot reads the arguments so far as JSON when a read is due (grown by toolInputGrowth, or
// whole at the end) and answers it when it differs from the snapshot given last.
func (in *toolInput) snapshot(end bool) (json.RawMessage, bool) {
	text := in.text.String()
	if text == "" || len(text) == in.parsed || !end && len(text)-in.parsed < in.parsed/toolInputGrowth {
		return nil, false
	}
	in.parsed = len(text)
	value, parsed := partialArguments.ParsePartial(text)
	raw, isRaw := value.(json.RawMessage)
	if !parsed || !isRaw || bytes.Equal(raw, in.sent) {
		return nil, false
	}
	in.sent = raw
	return raw, true
}

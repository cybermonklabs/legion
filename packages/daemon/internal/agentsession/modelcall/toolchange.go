package modelcall

import (
	"slices"

	"github.com/sjawhar/envoy/agentloop"
)

// Converter tracks restrictions while it converts an append-only item sequence.
type Converter struct {
	pending *[]string
	changes []agentloop.ToolChange
}

// finishRun places the newest marker after the whole user or tool-result run. A marker that
// follows an assistant message must wait for a user-side message: the provider cannot put the
// change after the assistant.
func (c *Converter) finishRun(messages []agentloop.Message) {
	if c.pending == nil || len(messages) == 0 {
		return
	}
	after := len(messages) - 1
	if role := messages[after].Role; role != agentloop.User && role != agentloop.ToolRole {
		return
	}
	c.changes = append(c.changes, agentloop.ToolChange{After: after, Allowed: *c.pending})
	c.pending = nil
}

// Preview borrows the committed prefix without letting a preview append mutate it.
func (c Converter) Preview() Converter {
	c.changes = slices.Clip(c.changes)
	return c
}

func (c *Converter) Finish(messages []agentloop.Message) []agentloop.ToolChange {
	c.finishRun(messages)
	return c.changes
}

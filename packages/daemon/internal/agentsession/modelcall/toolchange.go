package modelcall

import "github.com/sjawhar/envoy/agentloop"

type toolChanges struct {
	pending *[]string
	changes []agentloop.ToolChange
}

// finishRun places the newest marker after the whole user or tool-result run. A marker that
// follows an assistant message must wait for a user-side message: the provider cannot put the
// change after the assistant.
func (c *toolChanges) finishRun(messages []agentloop.Message) {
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

package agentrun

import (
	"slices"
	"strconv"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const toolTitle = 80

// works tells the host what the agent does, in the words that the worker shim uses for an agent of its own.
func (r *runner) works(line string) {
	if r.settings.Work != nil {
		r.settings.Work(line)
	}
}

// worksWith tells the host of a tool call that is new. What a program says while it opens an old conversation is no
// work of now.
func (r *runner) worksWith(update acpclient.Update) {
	if r.session == nil || update.Typed == nil || update.Typed.Update.ToolCall == nil {
		return
	}
	called := update.Typed.Update.ToolCall
	if slices.ContainsFunc(r.calls, func(known call) bool { return known.id == called.ToolCallId }) {
		return
	}
	kind := called.Kind
	if kind == "" {
		kind = acp.ToolKindOther
	}
	r.works(shimwire.TypeToolExecutionStart + " " + string(kind) + " " + strconv.Quote(redact.Runes(called.Title, toolTitle)))
}

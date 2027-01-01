package agentrun

import (
	"slices"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var loggedStopReasons = []acp.StopReason{
	acp.StopReasonEndTurn, acp.StopReasonMaxTokens, acp.StopReasonMaxTurnRequests, acp.StopReasonRefusal,
	acp.StopReasonCancelled, legionacp.StopReasonFailed, legionacp.StopReasonInterrupted,
}

const otherStopReason = "_other"

func (r *runner) works(line string) {
	if r.settings.Work != nil {
		r.settings.Work(line)
	}
}

func (r *runner) worksNoMore(reason acp.StopReason) {
	if !slices.Contains(loggedStopReasons, reason) {
		reason = otherStopReason
	}
	r.works(shimwire.TypeAgentEnd + " " + string(reason))
}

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
	r.works(shimwire.TypeToolExecutionStart + " " + string(kind))
}

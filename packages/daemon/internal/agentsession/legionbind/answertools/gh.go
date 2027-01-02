package answertools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolargs"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/answercall"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
)

// GHDeps lets the binding resolve a started call from persisted session and claim state.
// Neither the claim nor authority to write comes from the model's arguments.
type GHDeps struct {
	Host        ghtool.Host
	Credentials ghtool.CredentialSource
	Resolve     func(context.Context, tools.Invocation) (GHCall, error)
}

// GHCall is the binding's trusted answer identity, journal and limits for a started tool call.
type GHCall struct {
	Agent         ghtool.Agent
	AnswerID      string
	Seq, N        int
	Bounds        ghtool.Bounds
	Calls         ghtool.Recorder
	WriteAssigned bool
}

type ghArgs struct {
	Args json.RawMessage `json:"args"`
}

func (a ghArgs) Missing() string {
	if len(a.Args) == 0 {
		return "args"
	}
	return ""
}

// NewGH adapts the existing GitHub tool without granting it to any role or session.
func NewGH(deps GHDeps) tools.Tool {
	return tools.Tool{
		Name: answercall.GH, Placement: event.PlacementDriver,
		Description: "Runs allowed GitHub CLI commands without a checkout. Name the repository explicitly. A message turn may read and search; writes require assigned work and are limited to its repository.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"args":{"type":"array","items":{"type":"string"}}},"required":["args"],"additionalProperties":false}`),
		Run:         deps.run,
	}
}

func (d GHDeps) run(ctx context.Context, raw json.RawMessage) (event.CallToolResult, error) {
	refuse := func(why string) (event.CallToolResult, error) {
		return event.TextResult(answercall.RefusedPrefix+why, true), nil
	}
	args, err := toolargs.Decode[ghArgs](raw)
	if err != nil {
		return refuse(err.Error())
	}
	in, ok := tools.InvocationFrom(ctx)
	if !ok || in.SessionID == uuid.Nil || in.Turn < 1 || in.CallID == "" || d.Resolve == nil {
		return refuse("the GitHub call has no trusted harness identity")
	}
	call, err := d.Resolve(ctx, in)
	if err != nil {
		return refuse(err.Error())
	}
	if call.Calls == nil || call.AnswerID == "" || call.Seq < 1 || call.N < 1 {
		return refuse("the GitHub call has no numbered answer record")
	}
	row, kept, err := call.Calls.AnswerToolCall(ctx, call.AnswerID, call.Seq)
	if err != nil {
		return refuse("the GitHub call record could not be read")
	}
	if kept && row.Result != nil {
		return event.TextResult(*row.Result, row.Exit == nil || *row.Exit != 0), nil
	}
	host := d.Host
	host.Calls = call.Calls
	answer, err := ghtool.OpenScoped(ctx, host, call.Agent, call.AnswerID, d.Credentials, !call.WriteAssigned)
	if err != nil {
		return refuse(err.Error())
	}
	defer func() {
		if err := answer.Close(); err != nil {
			host.Log.Error("gh answer state was not removed", "error", err)
		}
	}()
	if kept {
		found, err := ghtool.LookupBounded(ctx, answer, call.Seq, call.Bounds)
		if err != nil || !found.Exists {
			return refuse("the earlier GitHub call may have run; it was not repeated")
		}
		return event.TextResult(fmt.Sprintf("The earlier GitHub write was found: %s (id %d)", found.URL, found.ID), false), nil
	}
	result := ghtool.RunBounded(ctx, ghtool.BoundedCall{Answer: answer, Seq: call.Seq, N: call.N, Args: string(args.Args), Bounds: call.Bounds})
	return event.TextResult(result.Output, !result.Ran || result.Exit != 0), nil
}

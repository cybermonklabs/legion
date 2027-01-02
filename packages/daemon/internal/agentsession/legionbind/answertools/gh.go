package answertools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolargs"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/answercall"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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

// NewGH adapts the existing GitHub tool without granting it to any role or session. In a message
// turn it runs only reads of the claim's repository (ghtool.MessageTurnRefusal), with the read
// credential, and refuses anything else before it opens a credential.
func NewGH(deps GHDeps) tools.Tool {
	return tools.Tool{
		Name: answercall.GH, Placement: event.PlacementDriver,
		Description: "Runs allowed GitHub CLI commands without a checkout. Name the repository explicitly. A message turn may read and search; writes require assigned work and are limited to its repository.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"args":{"type":"array","items":{"type":"string"}}},"required":["args"],"additionalProperties":false}`),
		Run:         deps.run,
		MessageTurn: ghMessageTurn,
	}
}

// ghMessageTurn is whether raw is a gh read a message turn may run, before the claim is known.
func ghMessageTurn(raw json.RawMessage) bool {
	args, err := toolargs.Decode[ghArgs](raw)
	return err == nil && ghtool.MessageTurnRefusal(string(args.Args), ghrepo.Repository{}) == ""
}

// refused is a tool's refusal as the model reads it, beginning answercall.RefusedPrefix once.
func refused(why string) (event.CallToolResult, error) {
	return event.TextResult(answercall.RefusedPrefix+strings.TrimPrefix(why, answercall.RefusedPrefix), true), nil
}

// argvOf is a call's arguments as its journal keeps them: the strings, or the raw text that is none.
func argvOf(raw json.RawMessage) []string {
	var argv []string
	if json.Unmarshal(raw, &argv) != nil || argv == nil {
		return []string{string(raw)}
	}
	return argv
}

func (d GHDeps) run(ctx context.Context, raw json.RawMessage) (event.CallToolResult, error) {
	refuse := refused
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
	message := in.TurnKind == event.TurnMessage
	if message {
		why := ghtool.MessageTurnRefusal(string(args.Args), call.Agent.Repository)
		switch {
		case why != "" && !kept && d.Host.Log != nil && d.Host.Now != nil:
			record := answercall.Call{Question: call.AnswerID, Seq: call.Seq, Tool: answercall.GH, Args: argvOf(args.Args), StartedAt: d.Host.Now()}
			return refuse(ghtool.RecordRefusal(ctx, call.Calls, d.Host.Log, d.Host.Now, record, why, call.Bounds.GHOutputChars))
		case why != "":
			return refuse(why)
		case kept:
			return refuse("the earlier GitHub read did not finish in its record; it was not repeated")
		}
	}
	host := d.Host
	host.Calls = call.Calls
	var answer *ghtool.Answer
	if message {
		answer, err = ghtool.OpenMessageTurn(ctx, host, call.Agent, call.AnswerID, d.Credentials)
	} else {
		answer, err = ghtool.OpenScoped(ctx, host, call.Agent, call.AnswerID, d.Credentials, !call.WriteAssigned)
	}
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

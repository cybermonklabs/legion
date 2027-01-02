package answertools

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolargs"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/answercall"
	"github.com/sjawhar/legion/daemon/internal/dispatchtool"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
)

// DispatchDeps lets the binding resolve a started call from persisted session state. The session,
// its Dispatch credential and the call's number come from the binding, never from the model's
// arguments.
type DispatchDeps struct {
	// Host is the dispatch command's host; Resolve supplies its TokenFile and Calls per call.
	Host    dispatchtool.Host
	Resolve func(context.Context, tools.Invocation) (DispatchCall, error)
}

// DispatchCall is the binding's trusted identity, credential and journal for a started call.
type DispatchCall struct {
	// Session is the Dispatch session the call runs as: the harness session's own.
	Session string
	// TokenFile holds that session's own Dispatch credential, never a person's.
	TokenFile string
	AnswerID  string
	Seq, N    int
	Calls     ghtool.Recorder
}

type dispatchArgs struct {
	Args  json.RawMessage `json:"args"`
	Stdin string          `json:"stdin,omitempty"`
}

func (a dispatchArgs) Missing() string {
	if len(a.Args) == 0 {
		return "args"
	}
	return ""
}

// NewDispatch runs the dispatch command's reads and searches (dispatchtool.ReadOnlyCommands) as
// the session, with its own Dispatch credential, in every turn: it makes no Dispatch write. Every
// call it runs is one a message turn may run too.
func NewDispatch(deps DispatchDeps) tools.Tool {
	return tools.Tool{
		Name: answercall.Dispatch, Placement: event.PlacementDriver,
		Description: "Runs a Dispatch read or search with the dispatch command, as this session. " +
			"It takes the command's arguments without `dispatch`, for example [\"search\", \"--query\", \"message turn\"] or [\"read\", \"INFRA-1\"]. " +
			"It runs only these commands: " + strings.Join(dispatchtool.ReadOnlyCommands, ", ") + ". It makes no Dispatch write.",
		Schema: json.RawMessage(`{"type":"object","properties":{"args":{"type":"array","items":{"type":"string"}},` +
			`"stdin":{"type":"string"}},"required":["args"],"additionalProperties":false}`),
		Run:         deps.run,
		MessageTurn: dispatchMessageTurn,
	}
}

func dispatchMessageTurn(raw json.RawMessage) bool {
	args, err := toolargs.Decode[dispatchArgs](raw)
	return err == nil && dispatchtool.MessageTurnRefusal(string(args.Args)) == ""
}

func (d DispatchDeps) run(ctx context.Context, raw json.RawMessage) (event.CallToolResult, error) {
	args, err := toolargs.Decode[dispatchArgs](raw)
	if err != nil {
		return refused(err.Error())
	}
	in, ok := tools.InvocationFrom(ctx)
	if !ok || in.SessionID == uuid.Nil || in.Turn < 1 || in.CallID == "" || d.Resolve == nil {
		return refused("the Dispatch call has no trusted harness identity")
	}
	call, err := d.Resolve(ctx, in)
	if err != nil {
		return refused(err.Error())
	}
	if call.Calls == nil || call.AnswerID == "" || call.Seq < 1 || call.N < 1 || call.Session == "" || call.TokenFile == "" {
		return refused("the Dispatch call has no session, credential or numbered answer record")
	}
	row, kept, err := call.Calls.AnswerToolCall(ctx, call.AnswerID, call.Seq)
	switch {
	case err != nil:
		return refused("the Dispatch call record could not be read")
	case kept && row.Result != nil:
		return event.TextResult(*row.Result, row.Exit == nil || *row.Exit != 0), nil
	case kept:
		return event.TextResult(dispatchtool.UnknownOutcome, true), nil
	}
	host := d.Host
	host.TokenFile, host.Calls = call.TokenFile, call.Calls
	answer, err := dispatchtool.OpenReadOnly(host, call.Session, call.AnswerID)
	if err != nil {
		return refused(err.Error())
	}
	defer func() {
		if err := answer.Close(); err != nil && host.Log != nil {
			host.Log.Error("dispatch answer state was not removed", "error", err)
		}
	}()
	result := answer.Run(ctx, dispatchtool.Call{Seq: call.Seq, N: call.N, Args: string(args.Args), Stdin: args.Stdin})
	return event.TextResult(result.Output, !result.Ran || result.Exit != 0), nil
}

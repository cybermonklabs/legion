package answertools

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolargs"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/answercall"
	"github.com/sjawhar/legion/daemon/internal/ghtool"
	"github.com/sjawhar/legion/daemon/internal/websearch"
)

// WebSearchDeps lets the binding resolve a started call's journal and number from persisted
// session state, never from the model's arguments.
type WebSearchDeps struct {
	// Host is the Anthropic endpoint, model, price and bounds; Resolve supplies Calls per call.
	Host    websearch.Host
	Resolve func(context.Context, tools.Invocation) (WebSearchCall, error)
}

// WebSearchCall is the binding's trusted journal and number for a started search.
type WebSearchCall struct {
	AnswerID string
	Seq, N   int
	Calls    ghtool.Recorder
}

type webSearchArgs struct {
	Query string `json:"query"`
}

func (a webSearchArgs) Missing() string {
	if strings.TrimSpace(a.Query) == "" {
		return "query"
	}
	return ""
}

// NewWebSearch searches the web through Anthropic's server-side web_search tool, as the daemon's
// answers do (websearch). A session holds it only where its agent definition lists web_search
// (tools.Registry.Allowed); a search is a read, so a message turn may run it.
func NewWebSearch(deps WebSearchDeps) tools.Tool {
	return tools.Tool{
		Name: answercall.WebSearch, Placement: event.PlacementDriver,
		Description: "Searches the web and answers briefly from what the search finds, naming the address of each source. " +
			"It takes one query; an answer makes at most " + strconv.Itoa(websearch.MaxSearches) + " searches.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","minLength":1}},"required":["query"],"additionalProperties":false}`),
		Run:         deps.run,
		MessageTurn: webSearchMessageTurn,
	}
}

func webSearchMessageTurn(raw json.RawMessage) bool {
	_, err := toolargs.Decode[webSearchArgs](raw)
	return err == nil
}

func (d WebSearchDeps) run(ctx context.Context, raw json.RawMessage) (event.CallToolResult, error) {
	if _, err := toolargs.Decode[webSearchArgs](raw); err != nil {
		return refused(err.Error())
	}
	in, ok := tools.InvocationFrom(ctx)
	if !ok || in.SessionID == uuid.Nil || in.Turn < 1 || in.CallID == "" || d.Resolve == nil {
		return refused("the web search has no trusted harness identity")
	}
	call, err := d.Resolve(ctx, in)
	if err != nil {
		return refused(err.Error())
	}
	if call.Calls == nil || call.AnswerID == "" || call.Seq < 1 || call.N < 1 {
		return refused("the web search has no numbered answer record")
	}
	row, kept, err := call.Calls.AnswerToolCall(ctx, call.AnswerID, call.Seq)
	switch {
	case err != nil:
		return refused("the web search record could not be read")
	case kept && row.Result != nil:
		return event.TextResult(*row.Result, row.Exit == nil || *row.Exit != 0), nil
	case kept:
		return event.TextResult(websearch.UnknownOutcome, true), nil
	}
	host := d.Host
	host.Calls = call.Calls
	answer, err := websearch.Open(host, call.AnswerID)
	if err != nil {
		return refused(err.Error())
	}
	result := answer.Run(ctx, websearch.Call{Seq: call.Seq, N: call.N, Input: string(raw)})
	return event.TextResult(result.Output, result.IsError), nil
}

package compact

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

const handoffOutputTokens = 16_384

//go:embed prompts/handoff-document.md
var handoffDocument string

//go:embed prompts/handoff-summary-context.md
var handoffSummaryContext string

type handoff struct{}

func NewHandoff() Method { return handoff{} }

func (handoff) Name() Name { return Name(event.MethodHandoff) }

func (handoff) Available(in Input) (bool, string) {
	if limit := in.Model.Entry.ContextWindow; limit > 0 {
		input := reqctx.EstimateTokens(in.Window, in.Model.Model.Endpoint.Kind)
		if input > limit-handoffOutputTokens {
			return false, fmt.Sprintf("estimated input of %d tokens and %d output tokens exceed the model's %d-token context window", input, handoffOutputTokens, limit)
		}
	}
	return true, ""
}

func (m handoff) Run(ctx context.Context, in Input) (Result, error) {
	w := in.Window
	history := w.History
	if len(history) == 0 {
		history = w.Input
	} else if len(w.Input) != 0 {
		history = slices.Concat(history, w.Input)
	}
	reply, err := in.Models(ctx, agentloop.CallRequest{
		Model:        in.Model.Model,
		System:       w.System,
		History:      history,
		Input:        []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: handoffDocument}}}},
		Tools:        w.Tools,
		ToolChoice:   w.ToolChoice,
		ToolChanges:  []agentloop.ToolChange{{After: len(history), Allowed: []string{}}},
		OutputTokens: handoffOutputTokens,
		Time:         w.Time,
	})
	u := reply.Step.Usage
	res := Result{Usage: &event.Usage{
		Input: u.Input, Output: u.Output, CacheWrite: u.CacheWrite, CacheRead: u.CacheRead,
		Reasoning: u.Reasoning, CostUSD: u.CostUSD, Metered: u.Metered,
	}}
	switch {
	case err != nil:
		return res, err
	case reply.FinishRaw == "max_tokens", reply.FinishRaw == "length":
		return res, fmt.Errorf("handoff document was cut short: %s", reply.FinishRaw)
	case reply.Fault != "":
		return res, fmt.Errorf("handoff model call failed (%s): %s", reply.Fault, reply.Detail)
	}

	var doc strings.Builder
	first := true
	for _, block := range reply.Step.Blocks {
		if block.Kind != agentloop.TextBlock {
			continue
		}
		if !first {
			doc.WriteByte('\n')
		}
		first = false
		doc.WriteString(block.Text)
	}
	if strings.TrimSpace(doc.String()) == "" {
		return res, errors.New("handoff returned no document")
	}
	for line := range strings.Lines(doc.String()) {
		if strings.TrimRight(line, "\r\n") == "## Goal" {
			res.WindowItems = []event.Item{event.Text(event.RoleUser,
				strings.Replace(handoffSummaryContext, "{{summary}}", doc.String(), 1))}
			res.TokensAfter, err = in.Estimate(m.Name(), res)
			return res, err
		}
	}
	return res, errors.New("handoff document has no ## Goal heading")
}

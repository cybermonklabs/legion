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
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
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
	history := compactionHistory(w.History, w.Input)
	reply, err := in.Models(ctx, agentloop.CallRequest{
		Model:        in.Model.Model,
		System:       w.System,
		History:      history,
		Input:        []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{{Kind: agentloop.TextBlock, Text: handoffDocument}}}},
		Tools:        w.Tools,
		ToolChoice:   w.ToolChoice,
		ToolChanges:  append(slices.Clip(w.ToolChanges), agentloop.ToolChange{After: len(history), Allowed: []string{}}),
		OutputTokens: handoffOutputTokens,
		Time:         w.Time,
	})
	usage := modelcall.Usage(reply.AttemptUsage())
	res := Result{Usage: &usage}
	switch {
	case err != nil:
		return res, err
	case reply.FinishRaw == "max_tokens", reply.FinishRaw == "length":
		return res, fmt.Errorf("handoff document was cut short: %s", reply.FinishRaw)
	case reply.Fault != "":
		return res, fmt.Errorf("handoff model call failed (%s): %s", reply.Fault, reply.Detail)
	}

	doc := handoffText(reply.Step.Blocks)
	switch {
	case strings.TrimSpace(doc) == "":
		return res, errors.New("handoff returned no document")
	case !hasGoalLine(doc):
		return res, errors.New("handoff document has no ## Goal heading")
	}
	res.WindowItems = []event.Item{event.Text(event.RoleUser, strings.Replace(handoffSummaryContext, "{{summary}}", doc, 1))}
	res.TokensAfter, err = in.Estimate(m.Name(), res)
	return res, err
}

func compactionHistory(history, input []agentloop.Message) []agentloop.Message {
	if len(history) == 0 {
		return input
	}
	if len(input) == 0 {
		return history
	}
	return slices.Concat(history, input)
}

func handoffText(blocks []agentloop.Block) string {
	for i, block := range blocks {
		if block.Kind != agentloop.TextBlock {
			continue
		}
		var text strings.Builder
		for _, next := range blocks[i+1:] {
			if next.Kind != agentloop.TextBlock {
				continue
			}
			if text.Len() == 0 {
				text.WriteString(block.Text)
			}
			text.WriteByte('\n')
			text.WriteString(next.Text)
		}
		if text.Len() != 0 {
			return text.String()
		}
		return block.Text
	}
	return ""
}

// Match the upstream heading rule: https://github.com/can1357/oh-my-pi/blob/d2bc257862d32a378efb5d776714949235aa3153/packages/coding-agent/src/session/compaction/handoff.ts#L171.
func hasGoalLine(doc string) bool {
	for line := range strings.Lines(doc) {
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if strings.TrimRight(line, " \t") == "## Goal" {
			return true
		}
	}
	return false
}

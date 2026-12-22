package compact

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
)

type remote struct{}

func NewRemote() Method { return remote{} }

func (remote) Name() Name { return Name(event.MethodRemote) }

func (remote) Available(in Input) (bool, string) {
	if !in.Model.Entry.RemoteCompaction {
		return false, "remote compaction is not enabled for this model"
	}
	api := in.Model.Model.Endpoint.Kind
	switch api {
	case agentloop.OpenAIResponses:
		const minimum = agentloop.OpenAICompactionMinOutputTokens
		switch limit := in.Model.Entry.OutputLimit; {
		case limit > 0 && limit < minimum:
			return false, fmt.Sprintf("the model's output limit of %d is below the Responses compaction minimum of %d", limit, minimum)
		case limit == 0 && in.Window.OutputTokens < minimum:
			return false, fmt.Sprintf("the model's output limit is unknown and the configured limit of %d is below the Responses compaction minimum of %d", in.Window.OutputTokens, minimum)
		}
		if cp := in.Source.Checkpoint; cp != nil {
			target := reqctx.Target{Provider: in.Model.Provider, API: api, Model: in.Model.Model.ID}
			if native, _ := reqctx.Readable(*cp, target); native {
				// This route replays the provider item without counting its readable opening.
				// Copying that opening into successive checkpoints would grow it with session age.
				return false, "the window opens with this model's Responses compaction, whose readable items a second one would copy"
			}
		}
	case agentloop.AnthropicMessages, agentloop.AzureAnthropic:
	default:
		return false, fmt.Sprintf("remote compaction is not supported on API %q", api)
	}
	if window := in.Model.Entry.ContextWindow; window > 0 {
		if tokens := reqctx.EstimateTokens(in.Window, api); tokens > window {
			return false, fmt.Sprintf("about %d input tokens exceed the model's context window of %d", tokens, window)
		}
	}
	return true, ""
}

func (m remote) Run(ctx context.Context, in Input) (Result, error) {
	window, route := in.Window, in.Model
	api := route.Model.Endpoint.Kind
	output := window.OutputTokens
	if limit := route.Entry.OutputLimit; limit > 0 {
		if api == agentloop.OpenAIResponses {
			output = max(output, agentloop.OpenAICompactionMinOutputTokens)
		}
		output = min(output, limit)
	}
	history := window.History
	switch {
	case len(history) == 0:
		history = window.Input
	case len(window.Input) != 0:
		history = slices.Concat(history, window.Input)
	}
	reply, err := in.Models(ctx, agentloop.CallRequest{
		Model: route.Model, System: window.System, History: history, Tools: window.Tools,
		ToolChoice: window.ToolChoice, ToolChanges: window.ToolChanges,
		OutputTokens: output, Time: window.Time, Compact: &agentloop.CompactRequest{},
	})
	usage := event.Usage(reply.Step.Usage)
	res := Result{Usage: &usage}
	if err != nil {
		return res, err
	}
	if reply.Fault != "" {
		if reply.Status != 0 {
			return res, fmt.Errorf("%s (HTTP %d): %s", reply.Fault, reply.Status, reply.Detail)
		}
		return res, fmt.Errorf("%s: %s", reply.Fault, reply.Detail)
	}
	var block *agentloop.Block
	for i := range reply.Step.Blocks {
		if reply.Step.Blocks[i].Kind != agentloop.CompactionBlock {
			continue
		}
		if block != nil {
			return res, errors.New("the provider returned more than one compaction block")
		}
		block = &reply.Step.Blocks[i]
	}
	if block == nil {
		return res, errors.New("the provider returned no compaction block")
	}
	provider := event.ProviderRef{
		Provider: route.Provider, API: string(api), ModelID: route.Model.ID,
		ServedModel: reply.Step.Model, APIVersion: route.APIVersion,
	}
	if api == agentloop.OpenAIResponses {
		res.Raw = responsesCompactionItem(reply.Step.Native, block.ItemID)
		if len(res.Raw) == 0 {
			return res, errors.New("the Responses compaction block has no matching native item")
		}
		res.WindowItems = in.Readable
		if slices.ContainsFunc(res.WindowItems, remoteFrameReference) {
			res.Frames, err = in.Source.Frames()
			if err != nil {
				return res, err
			}
		}
	} else {
		if reply.FinishRaw != "compaction" {
			return res, fmt.Errorf("the Anthropic compaction stopped with %q instead of compaction", reply.FinishRaw)
		}
		if len(block.Raw) == 0 || strings.TrimSpace(block.Text) == "" {
			return res, errors.New("the Anthropic compaction block is missing its native block or readable summary")
		}
		res.Raw = block.Raw
		res.WindowItems = []event.Item{event.Text(event.RoleUser, strings.Replace(remoteSummaryContext, "{{summary}}", block.Text, 1))}
		provider.Betas = []string{agentloop.AnthropicCompactionBeta}
	}
	res.Provider = &provider
	res.TokensAfter, err = in.Estimate(m.Name(), res)
	return res, err
}

func responsesCompactionItem(native []json.RawMessage, id string) []byte {
	for _, raw := range native {
		var item struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Type == "compaction" && item.ID == id {
			return raw
		}
	}
	return nil
}

func remoteFrameReference(item event.Item) bool {
	for _, parts := range []event.Parts{item.Content, item.Output} {
		for _, p := range parts {
			if p.Type == "input_image" && strings.HasPrefix(p.ImageURL, "legion-frame:") {
				return true
			}
		}
	}
	return false
}

//go:embed prompts/handoff-summary-context.md
var summaryContext string

var remoteSummaryContext = strings.ReplaceAll(summaryContext, "handoff document", "compaction summary")

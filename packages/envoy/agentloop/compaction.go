package agentloop

import "encoding/json"

// CompactRequest asks for the provider's own compaction of the supplied conversation.
// On the Messages API, empty Instructions use the provider's prompt. The Responses API
// trigger has no instructions field.
type CompactRequest struct{ Instructions string }

// AnthropicCompactionBeta is needed on a Messages API request that asks for compaction
// or replays a compaction block.
const AnthropicCompactionBeta = "compact-2026-09-04"

// OpenAICompactionMinOutputTokens is the Responses API minimum when a request
// carries both a compaction trigger and an explicit output token limit.
const OpenAICompactionMinOutputTokens = 20_000

func isCompactionJSON(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var kind struct{ Type string }
	return json.Unmarshal(raw, &kind) == nil && kind.Type == "compaction"
}

// The Messages SDK already assembles each start and its indexed deltas for Step.Native.
// Use that same copy for replay rather than reconstructing signed fields from SDK text parts.
func anthropicCompactionBlocks(native []json.RawMessage) []json.RawMessage {
	var blocks []json.RawMessage
	for _, raw := range native {
		if isCompactionJSON(raw) {
			blocks = append(blocks, raw)
		}
	}
	return blocks
}

func attachAnthropicCompaction(step *Step) bool {
	var raw []json.RawMessage
	for i := range step.Blocks {
		block := &step.Blocks[i]
		if block.Kind != CompactionBlock {
			continue
		}
		if raw == nil {
			raw = anthropicCompactionBlocks(step.Native)
		}
		if len(raw) == 0 {
			return false
		}
		var summary struct{ Content string }
		if err := json.Unmarshal(raw[0], &summary); err != nil {
			return false
		}
		block.Raw, block.Text = raw[0], summary.Content
		raw = raw[1:]
	}
	return len(raw) == 0
}

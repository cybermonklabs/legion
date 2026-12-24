package modelcall

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// Anthropic's thinking blocks have no Open Responses core item, so they keep Anthropic's own
// slug-prefixed types, with the signature or the redacted payload in EncryptedContent.
const (
	ItemAnthropicThinking         event.ItemType = "anthropic:thinking"
	ItemAnthropicRedactedThinking event.ItemType = "anthropic:redacted_thinking"
)

// A function call's output has no error flag in Open Responses; an output the tool refused carries
// the status incomplete, one it answered completed.
const (
	outputCompleted  = "completed"
	outputIncomplete = "incomplete"
)

// Items is a reply's blocks as Open Responses items, in the order the model produced them. A
// rejected tool call's error result, which agentloop returns in the reply, is a function call
// output item.
func Items(blocks []agentloop.Block) []event.Item {
	items := make([]event.Item, 0, len(blocks))
	for _, b := range blocks {
		switch b.Kind {
		case agentloop.TextBlock:
			items = append(items, event.Item{Type: event.ItemMessage, Role: event.RoleAssistant, Phase: b.Phase,
				Content: event.Parts{{Type: "output_text", Text: b.Text}}})
		case agentloop.ThinkingBlock:
			if b.Redacted != "" {
				items = append(items, event.Item{Type: ItemAnthropicRedactedThinking, EncryptedContent: b.Redacted})
				continue
			}
			items = append(items, event.Item{Type: ItemAnthropicThinking, EncryptedContent: b.Signature,
				Content: event.Parts{{Type: "reasoning_text", Text: b.Text}}})
		case agentloop.ReasoningBlock:
			item := event.Item{Type: event.ItemReasoning, ID: b.ItemID, EncryptedContent: b.Encrypted}
			if b.Text != "" {
				item.Summary = event.Parts{{Type: "summary_text", Text: b.Text}}
			}
			items = append(items, item)
		case agentloop.ToolCallBlock:
			items = append(items, event.Item{Type: event.ItemFunctionCall, CallID: b.ToolCallID, Name: b.Name,
				Arguments: string(b.Input)})
		case agentloop.ToolResultBlock:
			items = append(items, outputItem(b))
		case agentloop.ImageBlock:
			items = append(items, event.Item{Type: event.ItemMessage, Role: event.RoleAssistant,
				Content: event.Parts{imagePart(b)}})
		}
	}
	return items
}

func outputItem(b agentloop.Block) event.Item {
	item := event.Item{Type: event.ItemFunctionCallOutput, CallID: b.ToolCallID, Status: outputCompleted}
	if b.IsError {
		item.Status = outputIncomplete
	}
	if len(b.Content) == 0 {
		item.Output = event.Parts{{Type: "input_text", Text: b.Text}}
		return item
	}
	for _, part := range b.Content {
		if part.Kind == agentloop.ImageBlock {
			item.Output = append(item.Output, imagePart(part))
			continue
		}
		item.Output = append(item.Output, event.Part{Type: "input_text", Text: part.Text})
	}
	return item
}

func imagePart(b agentloop.Block) event.Part {
	return event.Part{Type: "input_image", ImageURL: "data:" + b.MediaType + ";base64," + b.Data}
}

// ResultItem is a tool result as the function call output item the model reads.
func ResultItem(callID string, status event.ResultStatus, result event.CallToolResult) event.Item {
	item := event.Item{Type: event.ItemFunctionCallOutput, CallID: callID, Status: outputCompleted}
	if status != event.StatusOK || result.IsError {
		item.Status = outputIncomplete
	}
	for _, c := range result.Content {
		switch c.Type {
		case "image":
			item.Output = append(item.Output, event.Part{Type: "input_image", ImageURL: "data:" + c.MimeType + ";base64," + c.Data})
		case "text":
			item.Output = append(item.Output, event.Part{Type: "input_text", Text: c.Text})
		default:
			text, _ := json.Marshal(c)
			item.Output = append(item.Output, event.Part{Type: "input_text", Text: string(text)})
		}
	}
	if len(item.Output) == 0 {
		item.Output = event.Parts{{Type: "input_text", Text: ""}}
	}
	return item
}

// Messages is items as the messages of a request: each input message its own user message,
// consecutive model items one assistant message, and consecutive call outputs one tool message.
// Compaction items, which only the provider that wrote them reads, are left out.
func Messages(items []event.Item) ([]agentloop.Message, error) {
	return AppendMessages(nil, items)
}

// AppendMessages converts only the new items. Its first item can extend the last message in out.
func AppendMessages(out []agentloop.Message, items []event.Item) ([]agentloop.Message, error) {
	add := func(role agentloop.Role, b agentloop.Block, merge bool) {
		if merge && len(out) > 0 && out[len(out)-1].Role == role {
			last := &out[len(out)-1]
			last.Blocks = append(last.Blocks, b)
			return
		}
		out = append(out, agentloop.Message{Role: role, Blocks: []agentloop.Block{b}})
	}
	for i, item := range items {
		switch item.Type {
		case event.ItemMessage:
			if item.Role == event.RoleAssistant {
				for _, part := range item.Content {
					b, err := partBlock(part)
					if err != nil {
						return nil, fmt.Errorf("item %d: %w", i, err)
					}
					b.Phase = item.Phase
					if b.Kind == agentloop.TextBlock && strings.TrimSpace(b.Text) == "" {
						continue
					}
					add(agentloop.Assistant, b, true)
				}
				continue
			}
			msg := agentloop.Message{Role: agentloop.User}
			for _, part := range item.Content {
				// Keep blank text in the log, not on the wire: Anthropic rejects blank text blocks.
				// https://github.com/anthropics/claude-code/issues/23440
				if part.Type == "input_text" && strings.TrimSpace(part.Text) == "" {
					continue
				}
				b, err := partBlock(part)
				if err != nil {
					return nil, fmt.Errorf("item %d: %w", i, err)
				}
				msg.Blocks = append(msg.Blocks, b)
			}
			if len(msg.Blocks) > 0 {
				switch item.ID {
				case event.WorkspaceAttachedItem, event.WorkspaceDetachedItem:
					msg.Blocks[0].ItemID = item.ID
				}
				out = append(out, msg)
			}
		case event.ItemFunctionCall:
			input := json.RawMessage(item.Arguments)
			if !json.Valid(input) || !strings.HasPrefix(strings.TrimSpace(item.Arguments), "{") {
				input = json.RawMessage("{}")
			}
			add(agentloop.Assistant, agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: wireCallID(item.CallID), Name: wireToolName(item.Name), Input: input}, true)
		case event.ItemFunctionCallOutput:
			b := agentloop.Block{Kind: agentloop.ToolResultBlock, ToolCallID: wireCallID(item.CallID), IsError: item.Status == outputIncomplete}
			if len(item.Output) == 1 && item.Output[0].Type != "input_image" {
				b.Text = item.Output[0].Text
			} else {
				for _, part := range item.Output {
					pb, err := partBlock(part)
					if err != nil {
						return nil, fmt.Errorf("item %d: %w", i, err)
					}
					if pb.Kind == agentloop.TextBlock && strings.TrimSpace(pb.Text) == "" {
						continue
					}
					b.Content = append(b.Content, pb)
				}
			}
			add(agentloop.ToolRole, b, true)
		case event.ItemReasoning:
			b := agentloop.Block{Kind: agentloop.ReasoningBlock, ItemID: item.ID, Encrypted: item.EncryptedContent}
			for _, part := range item.Summary {
				b.Text += part.Text
			}
			add(agentloop.Assistant, b, true)
		case ItemAnthropicThinking:
			b := agentloop.Block{Kind: agentloop.ThinkingBlock, Signature: item.EncryptedContent}
			for _, part := range item.Content {
				b.Text += part.Text
			}
			add(agentloop.Assistant, b, true)
		case ItemAnthropicRedactedThinking:
			add(agentloop.Assistant, agentloop.Block{Kind: agentloop.ThinkingBlock, Redacted: item.EncryptedContent}, true)
		case event.ItemCompaction:
		default:
			return nil, fmt.Errorf("item %d: no request holds an item of type %q", i, item.Type)
		}
	}
	return out, nil
}

var invalidToolChar = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// A legacy event can predate the wire cap. Rewrite both sides of its pair without
// changing the executor's log identity or shortening the name the registry saw.
func wireCallID(id string) string {
	if len(id) > 0 && len(id) <= 64 && !invalidToolChar.MatchString(id) {
		return id
	}
	hash := sha256.Sum256([]byte(id))
	return "h_" + hex.EncodeToString(hash[:31])
}

// The registry does not execute a call with an invalid name. Its error still needs a
// legal tool call on the wire, and must not masquerade as a different registered tool.
func wireToolName(name string) string {
	if len(name) > 0 && len(name) <= 64 && !invalidToolChar.MatchString(name) {
		return name
	}
	hash := sha256.Sum256([]byte(name))
	return "invalid_tool_" + hex.EncodeToString(hash[:12])
}

func partBlock(p event.Part) (agentloop.Block, error) {
	switch p.Type {
	case "input_text", "output_text", "summary_text", "reasoning_text":
		return agentloop.Block{Kind: agentloop.TextBlock, Text: p.Text}, nil
	case "refusal":
		return agentloop.Block{Kind: agentloop.TextBlock, Text: p.Refusal}, nil
	case "input_image":
		rest, ok := strings.CutPrefix(p.ImageURL, "data:")
		mediaType, data, base64 := strings.Cut(rest, ";base64,")
		if !ok || !base64 {
			return agentloop.Block{}, fmt.Errorf("an image part that is no base64 data URL")
		}
		return agentloop.Block{Kind: agentloop.ImageBlock, MediaType: mediaType, Data: data}, nil
	}
	return agentloop.Block{}, fmt.Errorf("a %q part", p.Type)
}

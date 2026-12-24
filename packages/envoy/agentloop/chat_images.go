package agentloop

import (
	"slices"
	"strconv"
	"strings"

	"github.com/grafana/ai-sdk/provider"
)

// chatToolImages keeps a batch of tool messages adjacent, then adds one user message
// containing its images. Chat Completions does not accept image parts in tool messages;
// leaving them in the output would send a JSON string of base64 instead of an image.
// This is a wire-only adaptation, like pi's OpenAI Chat Completions conversion.
func chatToolImages(messages []provider.Message) []provider.Message {
	var out []provider.Message
	var attachments []provider.ContentPart
	for i, message := range messages {
		if message.Role != provider.RoleTool && len(attachments) != 0 {
			out = append(out, provider.NewUserMessage(attachments...))
			attachments = nil
		}
		if message.Role == provider.RoleTool {
			copied := false
			for j, result := range message.Content {
				if result.Type != provider.ContentPartTypeToolResult || result.Output == nil || result.Output.Type != provider.ToolOutputContent {
					continue
				}
				start := len(attachments)
				for _, entry := range result.Output.Content {
					if entry.Type != provider.ToolContentFile || entry.Data == nil || !strings.HasPrefix(entry.MediaType, "image/") {
						continue
					}
					if len(attachments) == start {
						attachments = append(attachments, provider.TextPart("Images from tool result "+strconv.Quote(result.ToolCallID)+" (from a tool, not a person):"))
					}
					attachments = append(attachments, provider.FilePart(entry.MediaType, *entry.Data))
				}
				if len(attachments) == start {
					continue
				}
				if !copied {
					message.Content = slices.Clone(message.Content)
					copied = true
				}
				var prose []string
				for _, entry := range result.Output.Content {
					if entry.Type == provider.ToolContentText {
						prose = append(prose, entry.Text)
					}
				}
				result.Output = &provider.ToolResultOutput{Type: provider.ToolOutputText, Text: strings.Join(prose, "\n")}
				message.Content[j] = result
			}
			if copied && out == nil {
				out = append(make([]provider.Message, 0, len(messages)+1), messages[:i]...)
			}
		}
		if out != nil {
			out = append(out, message)
		}
	}
	if out == nil {
		return messages
	}
	if len(attachments) != 0 {
		out = append(out, provider.NewUserMessage(attachments...))
	}
	return out
}

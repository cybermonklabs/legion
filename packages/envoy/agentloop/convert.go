package agentloop

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/grafana/ai-sdk/provider"
)

func toProvider(messages []Message, kind Kind, place bool, compaction *[]json.RawMessage) (out []provider.Message, at []int, err error) {
	out = make([]provider.Message, 0, len(messages))
	if place {
		at = make([]int, len(messages))
	}
	for i, m := range messages {
		msg, err := providerMessage(m, kind, nil, compaction)
		if err != nil {
			return nil, nil, fmt.Errorf("message %d: %w", i+1, err)
		}
		if place {
			at[i] = -1
		}
		if len(msg.Content) > 0 {
			if place {
				at[i] = len(out)
			}
			out = append(out, msg)
		}
	}
	return out, at, nil
}

// providerMessage is m as the SDK's provider message for kind. Where pieces is not nil, a user text
// given as valid pieces is left out of it, a token in its place (textOf). Anthropic compaction
// blocks contribute the SDK's placeholder and their original JSON in compaction.
func providerMessage(m Message, kind Kind, pieces map[string][]string, compaction *[]json.RawMessage) (provider.Message, error) {
	switch m.Role {
	case User:
		parts, err := userParts(m.Blocks, pieces)
		return provider.NewUserMessage(parts...), err
	case ToolRole:
		parts, err := toolParts(m.Blocks, anthropicKind(kind))
		return provider.NewToolMessage(parts...), err
	case Assistant:
		parts, err := assistantParts(m.Blocks, kind, compaction)
		return provider.NewAssistantMessage(parts...), err
	default:
		return provider.Message{}, fmt.Errorf("a %q message", m.Role)
	}
}

func userParts(blocks []Block, pieces map[string][]string) ([]provider.ContentPart, error) {
	parts := make([]provider.ContentPart, 0, len(blocks))
	for _, b := range blocks {
		switch b.Kind {
		case TextBlock:
			parts = append(parts, provider.TextPart(textOf(b, pieces)))
		case ImageBlock:
			parts = append(parts, provider.FilePart(b.MediaType, provider.Base64DataContent(b.Data)))
		default:
			return nil, fmt.Errorf("a %s block in a user message", b.Kind)
		}
	}
	return parts, nil
}

// wholeText is a TextBlock's text written out: Text, then its Pieces.
func (b Block) wholeText() string {
	if len(b.Pieces) == 0 {
		return b.Text
	}
	n := len(b.Text)
	for _, piece := range b.Pieces {
		n += len(piece)
	}
	var s strings.Builder
	s.Grow(n)
	s.WriteString(b.Text)
	for _, piece := range b.Pieces {
		s.WriteString(piece)
	}
	return s.String()
}

// textOf is the text the provider message holds for the TextBlock b. Where pieces is not nil and
// b's text is given as pieces that are each valid UTF-8, it is a token unique to the call, and
// pieces holds b's pieces under it: spliceNewest puts the pieces where the SDK writes the token,
// and DoStream writes them out whole in the token's place for a request it does not splice.
// Valid pieces encode, one after another, to the encoding of their concatenation; a piece that
// ends inside a character would not, so such a text is written out whole here.
func textOf(b Block, pieces map[string][]string) string {
	if len(b.Pieces) == 0 || pieces == nil || !utf8.ValidString(b.Text) ||
		slices.ContainsFunc(b.Pieces, func(piece string) bool { return !utf8.ValidString(piece) }) {
		return b.wholeText()
	}
	all := b.Pieces
	if b.Text != "" {
		all = append([]string{b.Text}, b.Pieces...)
	}
	// ASCII letters, digits and hyphens: the SDK writes it quoted and unescaped.
	token := fmt.Sprintf("agentloop-pieces-%016x%016x", rand.Uint64(), rand.Uint64())
	pieces[token] = all
	return token
}

func toolParts(blocks []Block, anthropic bool) ([]provider.ContentPart, error) {
	parts := make([]provider.ContentPart, 0, len(blocks))
	for _, b := range blocks {
		if b.Kind != ToolResultBlock {
			return nil, fmt.Errorf("a %s block in a tool message", b.Kind)
		}
		output, err := toolOutput(b, anthropic)
		if err != nil {
			return nil, err
		}
		parts = append(parts, provider.ToolResultPart(b.ToolCallID, b.Name, output))
	}
	return parts, nil
}

func toolOutput(b Block, anthropic bool) (*provider.ToolResultOutput, error) {
	content := b.Content
	if len(content) == 0 && b.Text != "" {
		content = []Block{{Kind: TextBlock, Text: b.Text}}
	}
	var texts []string
	images := false
	for _, part := range content {
		switch part.Kind {
		case TextBlock:
			text := part.wholeText()
			if anthropic && strings.TrimSpace(text) == "" {
				continue
			}
			texts = append(texts, text)
		case ImageBlock:
			images = true
		default:
			return nil, fmt.Errorf("a %s block in a tool result", part.Kind)
		}
	}
	if !images {
		if anthropic && len(texts) == 0 && !b.IsError {
			// The Messages API accepts an empty result array, but not an empty text block.
			return &provider.ToolResultOutput{Type: provider.ToolOutputContent, Content: []provider.ToolResultContentValue{}}, nil
		}
		kind := provider.ToolOutputText
		if b.IsError {
			kind = provider.ToolOutputErrorText
		}
		text := strings.Join(texts, "\n")
		if anthropic && b.IsError && text == "" {
			text = "The tool reported an error without output."
		}
		return &provider.ToolResultOutput{Type: kind, Text: text}, nil
	}
	output := &provider.ToolResultOutput{Type: provider.ToolOutputContent}
	for _, part := range content {
		if part.Kind == TextBlock {
			text := part.wholeText()
			if anthropic && strings.TrimSpace(text) == "" {
				continue
			}
			output.Content = append(output.Content, provider.ToolResultContentValue{Type: provider.ToolContentText, Text: text})
			continue
		}
		data := provider.Base64DataContent(part.Data)
		output.Content = append(output.Content, provider.ToolResultContentValue{Type: provider.ToolContentFile, Data: &data, MediaType: part.MediaType})
	}
	return output, nil
}

func assistantParts(blocks []Block, kind Kind, compaction *[]json.RawMessage) ([]provider.ContentPart, error) {
	switch {
	case anthropicKind(kind):
		return anthropicParts(blocks, compaction)
	case kind == OpenAIResponses:
		return openaiResponsesParts(blocks)
	case kind == OpenAIChat:
		return openaiChatParts(blocks)
	default:
		return nil, fmt.Errorf("a model turn for the %s protocol", kind)
	}
}

func anthropicParts(blocks []Block, compaction *[]json.RawMessage) ([]provider.ContentPart, error) {
	parts := make([]provider.ContentPart, 0, len(blocks))
	for _, b := range blocks {
		switch b.Kind {
		case ThinkingBlock:
			var part provider.ContentPart
			switch {
			case b.Redacted != "":
				part = provider.ReasoningPart("")
				part.ProviderOptions = anthropicRaw("redactedData", b.Redacted)
			default:
				part = provider.ReasoningPart(b.Text)
				if b.Signature != "" {
					part.ProviderOptions = anthropicRaw("signature", b.Signature)
				}
			}
			parts = append(parts, part)
		case CompactionBlock:
			if len(b.Raw) == 0 {
				continue
			}
			if !isCompactionJSON(b.Raw) {
				return nil, fmt.Errorf("a compaction block is not a Messages API block")
			}
			// The provider omits compaction parts with empty text. The transport replaces
			// this placeholder even when the stored block has no readable summary.
			part := provider.TextPart(b.Text)
			if part.Text == "" {
				part.Text = "compaction"
			}
			part.ProviderOptions = anthropicRaw("type", "compaction")
			parts = append(parts, part)
			*compaction = append(*compaction, b.Raw)
		case TextBlock:
			parts = append(parts, provider.TextPart(b.wholeText()))
		case ToolCallBlock:
			parts = append(parts, provider.ToolCallPart(b.ToolCallID, b.Name, b.Input))
		case ReasoningBlock:
		default:
			return nil, fmt.Errorf("a %s block in a model turn", b.Kind)
		}
	}
	return parts, nil
}

func anthropicRaw(key, value string) provider.ProviderOptions {
	raw, _ := json.Marshal(map[string]string{key: value})
	return provider.BuildProviderOptions(provider.RawProviderOption{Key: "anthropic", Raw: raw})
}

func openaiResponsesParts(blocks []Block) ([]provider.ContentPart, error) {
	sdk := responsesSDK()
	parts := make([]provider.ContentPart, 0, len(blocks))
	for _, b := range blocks {
		switch b.Kind {
		case ReasoningBlock:
			if b.ItemID == "" || b.Encrypted == "" {
				continue
			}
			part := provider.ReasoningPart(b.Text)
			part.ProviderOptions = sdk.ReasoningOptions(b.ItemID, b.Encrypted)
			parts = append(parts, part)
		case CompactionBlock:
			if len(b.Raw) == 0 && b.ItemID != "" && b.Encrypted != "" {
				parts = append(parts, sdk.CompactionPart(b.ItemID, b.Encrypted))
			}
		case TextBlock:
			part := provider.TextPart(b.wholeText())
			if b.Phase != "" {
				part.ProviderOptions = sdk.PhaseOptions(b.Phase)
			}
			parts = append(parts, part)
		case ToolCallBlock:
			parts = append(parts, provider.ToolCallPart(b.ToolCallID, b.Name, b.Input))
		case ThinkingBlock:
		default:
			return nil, fmt.Errorf("a %s block in a model turn", b.Kind)
		}
	}
	return parts, nil
}

func openaiChatParts(blocks []Block) ([]provider.ContentPart, error) {
	parts := make([]provider.ContentPart, 0, len(blocks))
	for _, b := range blocks {
		switch b.Kind {
		case TextBlock:
			parts = append(parts, provider.TextPart(b.wholeText()))
		case ToolCallBlock:
			parts = append(parts, provider.ToolCallPart(b.ToolCallID, b.Name, b.Input))
		case ThinkingBlock, ReasoningBlock, CompactionBlock:
		default:
			return nil, fmt.Errorf("a %s block in a model turn", b.Kind)
		}
	}
	return parts, nil
}

func withOption(options provider.ProviderOptions, option provider.ProviderOption) provider.ProviderOptions {
	marked := make(provider.ProviderOptions, len(options)+1)
	maps.Copy(marked, options)
	marked[option.ProviderKey()] = option
	return marked
}

const cacheableChars = 2048

func markAnthropicHistory(messages []provider.Message, history, most int) {
	end := markable(messages, history)
	if end < 0 || most < 1 {
		return
	}
	markCache(messages, end)
	question := lastQuestion(messages, end)
	if most < 2 || question < 0 || !cacheable(messages[:question+1]) {
		return
	}
	markCache(messages, question)
	before := markable(messages, question)
	if most < 3 || before < 0 || !cacheable(messages[:before+1]) {
		return
	}
	markCache(messages, before)
}

func markCache(messages []provider.Message, index int) {
	messages[index].ProviderOptions = withOption(messages[index].ProviderOptions, anthropicSDK().CacheMark())
}

func markable(messages []provider.Message, limit int) int {
	for i := limit - 1; i >= 0; i-- {
		if m := messages[i]; m.Content[len(m.Content)-1].Type != provider.ContentPartTypeReasoning {
			return i
		}
	}
	return -1
}

func lastQuestion(messages []provider.Message, limit int) int {
	for i := limit - 1; i >= 0; i-- {
		if messages[i].Role == provider.RoleUser {
			return i
		}
	}
	return -1
}

func cacheable(messages []provider.Message) bool {
	chars := 0
	for _, m := range messages {
		for _, p := range m.Content {
			if chars += partChars(p); chars >= cacheableChars {
				return true
			}
		}
	}
	return false
}

func partChars(p provider.ContentPart) int {
	chars := len(p.Text) + len(p.Input) + len(p.ToolName) + dataChars(p.Data)
	if p.Output == nil {
		return chars
	}
	chars += len(p.Output.Text) + len(p.Output.JSON)
	for _, value := range p.Output.Content {
		chars += len(value.Text) + dataChars(value.Data)
	}
	return chars
}

func dataChars(d *provider.DataContent) int {
	if d == nil {
		return 0
	}
	return len(d.Bytes) + len(d.Base64) + len(d.URL) + len(d.Reference) + len(d.Text)
}

func markOpenAIHistory(messages []provider.Message, history int, shared bool) {
	breakpoint := responsesSDK().Breakpoint()
	for i := history - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != provider.RoleUser && m.Role != provider.RoleTool {
			continue
		}
		part := &m.Content[len(m.Content)-1]
		if part.Type == provider.ContentPartTypeToolResult {
			out := part.Output
			switch out.Type {
			case provider.ToolOutputText, provider.ToolOutputErrorText:
				// A cache-marked scalar becomes an input_text block on Responses.
				// Empty tool output is valid as a string, not as that block.
				if strings.TrimSpace(out.Text) == "" {
					continue
				}
			case provider.ToolOutputContent:
				if len(out.Content) == 0 {
					continue
				}
			}
		}
		if shared {
			switch part.Type {
			case provider.ContentPartTypeText, provider.ContentPartTypeFile, provider.ContentPartTypeToolResult:
				content := slices.Clone(m.Content)
				messages[i].Content = content
				part = &content[len(content)-1]
				if part.Type == provider.ContentPartTypeToolResult && part.Output.Type == provider.ToolOutputContent {
					output := *part.Output
					output.Content = slices.Clone(output.Content)
					part.Output = &output
				}
			}
		}
		switch {
		case part.Type == provider.ContentPartTypeToolResult && part.Output.Type == provider.ToolOutputContent:
			value := &part.Output.Content[len(part.Output.Content)-1]
			value.ProviderOptions = withOption(value.ProviderOptions, breakpoint)
		case part.Type == provider.ContentPartTypeText, part.Type == provider.ContentPartTypeFile,
			part.Type == provider.ContentPartTypeToolResult:
			part.ProviderOptions = withOption(part.ProviderOptions, breakpoint)
		default:
			continue
		}
		return
	}
}

package going

import "github.com/sjawhar/envoy/agentloop"

// PromptChars is the characters a model call sends the model, which the quota's estimate counts a
// token for each four of (modelpace.Charge): its system prompt; the text, tool calls' arguments and
// tool results of its messages; and each tool's name, description and argument schema, the schema
// as the request carries it, without the whitespace between its tokens (compactLen). A call sends
// its tools even where it offers none, as a run's last call does with a tool choice of none, so
// they count on every call that sends them.
func PromptChars(system string, messages []agentloop.Message, tools []agentloop.Tool) int {
	chars := len(system)
	for _, message := range messages {
		for _, block := range message.Blocks {
			chars += len(block.Text) + len(block.Input)
			for _, part := range block.Content {
				chars += len(part.Text)
			}
		}
	}
	for _, tool := range tools {
		chars += len(tool.Name) + len(tool.Description) + compactLen(tool.Schema)
	}
	return chars
}

// compactLen is the length of the JSON value raw without the whitespace between its tokens, as a
// request carries it: encoding/json compacts a json.RawMessage it encodes.
func compactLen(raw []byte) int {
	n := 0
	inString, escaped := false, false
	for _, b := range raw {
		switch {
		case escaped:
			escaped = false
		case inString && b == '\\':
			escaped = true
		case b == '"':
			inString = !inString
		case !inString && (b == ' ' || b == '\t' || b == '\n' || b == '\r'):
			continue
		}
		n++
	}
	return n
}

// SpentTokens is the tokens a model call spent as its provider counts them: its prompt, what the
// provider's cache served and took among it, and its output, its reasoning among it
// (agentloop.Usage).
func SpentTokens(usage agentloop.Usage) int {
	return usage.Input + usage.CacheRead + usage.CacheWrite + usage.Output
}

package modelfake

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// parsed is what the stand-in reads of a model request's body: its model, whether it asks for a
// stream, its text, the names of its tools, whether it forces a tool choice on Anthropic, its prompt
// as the cache compares it, and what a Responses answer echoes of it.
type parsed struct {
	model        string
	stream       bool
	text         string
	tools        []string
	forcedChoice bool
	// prompt is the request's prompt in the order each provider caches it: on Anthropic its tools,
	// system and messages; on Responses its tools, text format, instructions and input; on Chat its
	// tools, response format and messages. head is how many of its bytes the tools and the format
	// take, which the cache reads only whole. mark is where Anthropic's last cache_control mark
	// ends in it, -1 for none.
	prompt []byte
	head   int
	mark   int
	echo   echo
}

// parse reads body as a request of api. A body that is no JSON object parses to nothing.
func parse(api API, body []byte) (parsed, bool) {
	var request map[string]json.RawMessage
	if json.Unmarshal(body, &request) != nil {
		return parsed{}, false
	}
	p := parsed{mark: -1}
	_ = json.Unmarshal(request["model"], &p.model)
	_ = json.Unmarshal(request["stream"], &p.stream)
	var texts []string
	switch api {
	case Anthropic:
		texts = append(texts, contentText(request["system"])...)
		var messages []struct {
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(request["messages"], &messages)
		for _, m := range messages {
			texts = append(texts, contentText(m.Content)...)
		}
		p.tools = toolNames(request["tools"], false)
		var choice struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(request["tool_choice"], &choice)
		p.forcedChoice = choice.Type == "any" || choice.Type == "tool"
		p.head = len(joinRaw(request["tools"]))
		p.prompt = joinRaw(request["tools"], request["system"], request["messages"])
		if i := bytes.LastIndex(p.prompt, []byte(`"cache_control"`)); i >= 0 {
			p.mark = i
		}
	case Responses:
		var instructions string
		if json.Unmarshal(request["instructions"], &instructions) == nil && instructions != "" {
			texts = append(texts, instructions)
			p.echo.instructions = request["instructions"]
		}
		texts = append(texts, contentText(request["input"])...)
		p.tools = toolNames(request["tools"], false)
		p.head = len(joinRaw(request["tools"], request["text"]))
		p.prompt = joinRaw(request["tools"], request["text"], request["instructions"], request["input"])
		p.echo.tools, p.echo.toolChoice, p.echo.text = request["tools"], request["tool_choice"], request["text"]
		var reasoning struct {
			Effort  string `json:"effort"`
			Summary string `json:"summary"`
		}
		_ = json.Unmarshal(request["reasoning"], &reasoning)
		p.echo.effort, p.echo.summary = reasoning.Effort, reasoning.Summary != ""
		p.echo.maxOutput = request["max_output_tokens"]
		_ = json.Unmarshal(request["store"], &p.echo.store)
	default:
		var messages []struct {
			Content json.RawMessage `json:"content"`
		}
		_ = json.Unmarshal(request["messages"], &messages)
		for _, m := range messages {
			texts = append(texts, contentText(m.Content)...)
		}
		p.tools = toolNames(request["tools"], true)
		p.head = len(joinRaw(request["tools"], request["response_format"]))
		p.prompt = joinRaw(request["tools"], request["response_format"], request["messages"])
	}
	p.text = strings.Join(texts, "\n")
	return p, true
}

// contentText is the text of a content member of any of the three APIs: a string, or the text of
// each of its parts, the content and the output of a tool result's parts among them.
func contentText(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []string{text}
	}
	var parts []struct {
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
		Output  json.RawMessage `json:"output"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	var texts []string
	for _, part := range parts {
		if part.Text != "" {
			texts = append(texts, part.Text)
		}
		texts = append(texts, contentText(part.Content)...)
		texts = append(texts, contentText(part.Output)...)
	}
	return texts
}

// toolNames are the names of the tools a request offers, in its order: each tool's name, or its
// function's name on Chat.
func toolNames(raw json.RawMessage, chat bool) []string {
	var tools []struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	_ = json.Unmarshal(raw, &tools)
	names := []string{}
	for _, tool := range tools {
		switch {
		case chat:
			names = append(names, tool.Function.Name)
		case tool.Name != "":
			names = append(names, tool.Name)
		default:
			names = append(names, tool.Type)
		}
	}
	return names
}

func joinRaw(parts ...json.RawMessage) []byte {
	var joined []byte
	for _, part := range parts {
		joined = append(joined, part...)
		joined = append(joined, '\n')
	}
	return joined
}

// cacheEntry is one prompt the cache keeps: whose it is, the prompt, and when it was sent.
type cacheEntry struct {
	key    string
	prompt []byte
	at     time.Time
}

// cached is the usage of a request of api's prompt against the cache: for each API, model and key,
// the prompts of the last ttl, which key names. A prompt's cached tokens are those of its longest
// common prefix with one of them, where that prefix holds the prompt's whole head, its tools and
// output format: a change there reads nothing from the cache, as each provider documents. On
// Anthropic it counts up to the last cache_control mark, as cache_read_input_tokens, with the rest
// up to that mark written to the cache (cache_creation_input_tokens) and the rest of the prompt
// plain input, and nothing cached without a mark; on the two OpenAI APIs, as their cached tokens,
// the rest plain input. With no cache (ttl not positive) the whole prompt is plain input.
func cached(entries []cacheEntry, api API, key string, p parsed, ttl time.Duration, now time.Time) Usage {
	total := tokens(string(p.prompt))
	if ttl <= 0 {
		return Usage{Input: total}
	}
	common := 0
	for _, e := range entries {
		if e.key != key || now.Sub(e.at) > ttl {
			continue
		}
		n := 0
		for n < len(e.prompt) && n < len(p.prompt) && e.prompt[n] == p.prompt[n] {
			n++
		}
		if n < p.head {
			n = 0
		}
		common = max(common, n)
	}
	if api != Anthropic {
		read := tokens(string(p.prompt[:common]))
		return Usage{Input: total - read, CacheRead: read}
	}
	if p.mark < 0 {
		return Usage{Input: total}
	}
	read := tokens(string(p.prompt[:min(common, p.mark)]))
	marked := tokens(string(p.prompt[:p.mark]))
	return Usage{Input: total - marked, CacheRead: read, CacheWrite: marked - read}
}

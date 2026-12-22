package modelfake

import (
	"bytes"
	"encoding/json"
	"regexp"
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
	// system and messages, without their cache_control members (unmarked); on Responses its tools,
	// text format, instructions and input; on Chat its tools, response format and messages. head is
	// how many of its bytes the OpenAI APIs' tools and format take, which their cache reads only
	// whole. marks are where each of Anthropic's marked blocks ends in it.
	prompt []byte
	head   int
	marks  []int
	echo   echo
}

// parse reads body as a request of api. A body that is no JSON object parses to nothing.
func parse(api API, body []byte) (parsed, bool) {
	var request map[string]json.RawMessage
	if json.Unmarshal(body, &request) != nil {
		return parsed{}, false
	}
	var p parsed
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
		p.prompt, p.marks = unmarked(joinRaw(request["tools"], request["system"], request["messages"]))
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

// cacheEntry is one prompt the cache keeps: whose it is, the prompt, where each marked block of an
// Anthropic prompt ends in it, and when it was sent.
type cacheEntry struct {
	key    string
	prompt []byte
	marks  []int
	at     time.Time
}

// cached is the usage of a request of api's prompt against the cache: for each API, model and key,
// the prompts of the last ttl, which key names. With no cache (ttl not positive) the whole prompt is
// plain input.
//
// Anthropic writes the cache and reads it only at a breakpoint: each earlier request wrote its
// prompt up to the end of each of its marked blocks, and a request reads the longest such segment
// its prompt starts with that ends at or before its own last mark, as cache_read_input_tokens; the
// rest up to that mark is written (cache_creation_input_tokens) and the rest of the prompt is plain
// input. Without a mark nothing is cached.
//
// On the two OpenAI APIs a prompt's cached tokens are those of its longest common prefix with an
// earlier one, where that prefix holds the prompt's whole head, its tools and output format: a
// change there reads nothing, as OpenAI documents. The rest is plain input.
func cached(entries []cacheEntry, api API, key string, p parsed, ttl time.Duration, now time.Time) Usage {
	total := tokens(string(p.prompt))
	if ttl <= 0 {
		return Usage{Input: total}
	}
	fresh := func(e cacheEntry) bool { return e.key == key && now.Sub(e.at) <= ttl }
	if api == Anthropic {
		if len(p.marks) == 0 {
			return Usage{Input: total}
		}
		last := p.marks[len(p.marks)-1]
		written := 0
		for _, e := range entries {
			if !fresh(e) {
				continue
			}
			for _, m := range e.marks {
				if m > written && m <= last && bytes.HasPrefix(p.prompt, e.prompt[:m]) {
					written = m
				}
			}
		}
		read, marked := tokens(string(p.prompt[:written])), tokens(string(p.prompt[:last]))
		return Usage{Input: total - marked, CacheRead: read, CacheWrite: marked - read}
	}
	common := 0
	for _, e := range entries {
		if !fresh(e) {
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
	read := tokens(string(p.prompt[:common]))
	return Usage{Input: total - read, CacheRead: read}
}

// cacheControl matches an Anthropic block's cache_control member, with the comma that joins it to
// the block's other members.
var cacheControl = regexp.MustCompile(`,\s*"cache_control"\s*:\s*\{[^{}]*\}|"cache_control"\s*:\s*\{[^{}]*\}\s*,?`)

// unmarked is an Anthropic prompt without its cache_control members, and where each block that held
// one ends in it, in order: the cache compares what a prompt says, so a mark that moves to a later
// block, as it does from turn to turn, changes none of it.
func unmarked(prompt []byte) ([]byte, []int) {
	var out []byte
	var marks []int
	last := 0
	for _, m := range cacheControl.FindAllIndex(prompt, -1) {
		out = append(out, prompt[last:m[0]]...)
		marks, last = append(marks, len(out)), m[1]
	}
	out = append(out, prompt[last:]...)
	for i, at := range marks {
		marks[i] = blockEnd(out, at)
	}
	return out, marks
}

// blockEnd is where the JSON object open at from ends in text: just past its closing brace.
func blockEnd(text []byte, from int) int {
	depth, inString := 0, false
	for i := from; i < len(text); i++ {
		switch c := text[i]; {
		case inString && c == '\\':
			i++
		case inString:
			inString = c != '"'
		case c == '"':
			inString = true
		case c == '{':
			depth++
		case c == '}':
			if depth == 0 {
				return i + 1
			}
			depth--
		}
	}
	return len(text)
}

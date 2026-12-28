package modelfake

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

type parsed struct {
	model        string
	stream       bool
	text         string
	tools        []string
	forcedChoice bool
	prompt       []byte
	head         int
	marks        []int
	echo         echo
}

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

type cacheEntry struct {
	key    string
	prompt []byte
	marks  []int
	at     time.Time
}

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

var cacheControl = regexp.MustCompile(`,\s*"cache_control"\s*:\s*\{[^{}]*\}|"cache_control"\s*:\s*\{[^{}]*\}\s*,?`)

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

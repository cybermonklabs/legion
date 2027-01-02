package agentloop

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"

	"github.com/grafana/ai-sdk/provider"
)

type attemptMeter struct {
	mu          sync.Mutex
	usage       provider.Usage
	outputFinal bool
	webSearch   int
}

func (m *attemptMeter) observe(data []byte) {
	if !bytes.Contains(data, []byte(`"usage"`)) {
		return
	}
	type counts struct {
		Input         *int `json:"input_tokens"`
		Output        *int `json:"output_tokens"`
		CacheWrite    *int `json:"cache_creation_input_tokens"`
		CacheRead     *int `json:"cache_read_input_tokens"`
		ServerToolUse struct {
			WebSearch *int `json:"web_search_requests"`
		} `json:"server_tool_use"`
		Prompt      *int `json:"prompt_tokens"`
		Completion  *int `json:"completion_tokens"`
		InputDetail struct {
			Cached  *int `json:"cached_tokens"`
			Written *int `json:"cache_write_tokens"`
		} `json:"input_tokens_details"`
		PromptDetail struct {
			Cached  *int `json:"cached_tokens"`
			Written *int `json:"cache_write_tokens"`
		} `json:"prompt_tokens_details"`
		OutputDetail struct {
			Reasoning *int `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
		CompletionDetail struct {
			Reasoning *int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	}
	var frame struct {
		Type    string          `json:"type"`
		Usage   json.RawMessage `json:"usage"`
		Message struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"message"`
		Response struct {
			Usage json.RawMessage `json:"usage"`
		} `json:"response"`
	}
	if json.Unmarshal(data, &frame) != nil {
		return
	}
	raw := frame.Usage
	switch frame.Type {
	case "message_start":
		raw = frame.Message.Usage
	case "response.completed", "response.incomplete", "response.failed":
		raw = frame.Response.Usage
	}
	var c counts
	if len(raw) == 0 || json.Unmarshal(raw, &c) != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u := &m.usage
	keep := func(dst **int, n *int) {
		if n != nil && *n >= 0 {
			*dst = n
		}
	}
	reportOutput := func(n *int, final bool) {
		if n != nil && *n >= 0 {
			u.OutputTokens.Total = n
			m.outputFinal = final
		}
	}
	switch frame.Type {
	case "message_start", "message_delta":
		keep(&u.InputTokens.NoCache, c.Input)
		keep(&u.InputTokens.CacheRead, c.CacheRead)
		keep(&u.InputTokens.CacheWrite, c.CacheWrite)
		if c.ServerToolUse.WebSearch != nil && *c.ServerToolUse.WebSearch >= 0 {
			m.webSearch = *c.ServerToolUse.WebSearch
		}
		reportOutput(c.Output, frame.Type == "message_delta")
	case "response.completed", "response.incomplete", "response.failed":
		keep(&u.InputTokens.Total, c.Input)
		keep(&u.InputTokens.CacheRead, c.InputDetail.Cached)
		keep(&u.InputTokens.CacheWrite, c.InputDetail.Written)
		reportOutput(c.Output, true)
		keep(&u.OutputTokens.Reasoning, c.OutputDetail.Reasoning)
	default:
		if c.Prompt == nil && c.Completion == nil {
			return
		}
		keep(&u.InputTokens.Total, c.Prompt)
		keep(&u.InputTokens.CacheRead, c.PromptDetail.Cached)
		keep(&u.InputTokens.CacheWrite, c.PromptDetail.Written)
		reportOutput(c.Completion, true)
		keep(&u.OutputTokens.Reasoning, c.CompletionDetail.Reasoning)
	}
	u.Raw = raw
}

type meterBody struct {
	io.ReadCloser
	meter      *attemptMeter
	line, data []byte
}

func (b *meterBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	left := p[:n]
	for len(left) > 0 {
		line, rest, complete := bytes.Cut(left, []byte{'\n'})
		if !complete {
			b.line = append(b.line, line...)
			break
		}
		if len(b.line) > 0 {
			line = append(b.line, line...)
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if len(line) == 0 {
			b.meter.observe(b.data)
			b.data = b.data[:0]
		} else if field, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if len(b.data) == 0 && (bytes.HasPrefix(rest, []byte{'\n'}) || bytes.HasPrefix(rest, []byte{'\r', '\n'})) {
				b.meter.observe(field)
				b.line, left = b.line[:0], rest
				continue
			}
			if len(b.data) > 0 {
				b.data = append(b.data, '\n')
			}
			b.data = append(b.data, field...)
		}
		b.line, left = b.line[:0], rest
	}
	return n, err
}

func estimatedTokens(n int) int { return n/4 + (n%4+3)/4 }

func (t *modelTransport) attemptUsage(price Price, generated int, complete Usage) Usage {
	t.meter.mu.Lock()
	raw, outputFinal, webSearch := t.meter.usage, t.meter.outputFinal, t.meter.webSearch
	t.meter.mu.Unlock()
	if !complete.Metered {
		complete = priced(raw, price)
		if n := int(t.replyBytes.Load()); n > 0 {
			if raw.InputTokens.NoCache == nil && raw.InputTokens.Total == nil {
				complete.Input = max(0, estimatedTokens(n)-complete.CacheRead-complete.CacheWrite)
				complete.Estimated = true
			}
			estimate := max(complete.Reasoning, estimatedTokens(generated))
			if raw.OutputTokens.Total == nil || !outputFinal && estimate > complete.Output {
				complete.Output = estimate
				complete.Estimated = true
			}
		}
	}
	if unconfirmed := int(t.sentTokens.Load()); unconfirmed > 0 {
		complete.Input += unconfirmed
		complete.Estimated = true
	}
	complete.WebSearch = webSearch
	complete.CostUSD = price.cost(complete)
	return complete
}

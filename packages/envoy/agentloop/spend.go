package agentloop

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"

	"github.com/grafana/ai-sdk/provider"
)

// attemptMeter reads usage before the SDK can discard a partial or cancelled reply. It keeps
// only the last reported value of each counter: Anthropic's message_delta values are cumulative
// and may omit counters already sent in message_start. OpenAI reports usage on the terminal
// Responses event or a Chat usage chunk.
type attemptMeter struct {
	mu          sync.Mutex
	usage       provider.Usage
	outputFinal bool
}

func (m *attemptMeter) observe(data []byte) {
	if !bytes.Contains(data, []byte(`"usage"`)) {
		return
	}
	type counts struct {
		Input       *int `json:"input_tokens"`
		Output      *int `json:"output_tokens"`
		CacheWrite  *int `json:"cache_creation_input_tokens"`
		CacheRead   *int `json:"cache_read_input_tokens"`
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

// meterBody observes complete SSE events without altering the bytes or finish status the SDK
// reads. It copies only data fields, never comments, and reuses the same frame and line buffers.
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
			// The common single-line event and its delimiter fit in this read. Use the
			// underlying slice directly instead of copying the whole provider frame.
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

// attemptUsage uses provider counts where available. A message_start output count is
// provisional: use the larger of it and the estimate until the provider reports its final
// output count. Estimate input only after acceptance or a POST written without a status.
func (t *modelTransport) attemptUsage(price Price, generated int, complete Usage) Usage {
	if !complete.Metered {
		t.meter.mu.Lock()
		raw, outputFinal := t.meter.usage, t.meter.outputFinal
		t.meter.mu.Unlock()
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
	complete.CostUSD = price.cost(complete)
	return complete
}

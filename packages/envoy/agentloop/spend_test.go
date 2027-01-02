package agentloop

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type spendTransport func(*http.Request) (*http.Response, error)

func (f spendTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type spendReader func([]byte) (int, error)

func (f spendReader) Read(p []byte) (int, error) { return f(p) }

func TestCallStreamIdleCountsKeepAlives(t *testing.T) {
	for _, keepAlive := range []bool{false, true} {
		t.Run(map[bool]string{false: "silent", true: "SSE comment"}[keepAlive], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const idle = 5 * time.Minute
				got := &memoryReply{}
				base := spendTransport(func(r *http.Request) (*http.Response, error) {
					res, err := got.RoundTrip(r)
					first := true
					res.Body = io.NopCloser(spendReader(func(p []byte) (int, error) {
						if keepAlive && first {
							first = false
							time.Sleep(idle - time.Second)
							return copy(p, ": keep-alive\n\n"), nil
						}
						<-r.Context().Done()
						return 0, r.Context().Err()
					}))
					return res, err
				})
				m := memoryRequest(OpenAIChat, base)
				start := time.Now()
				result, err := Call(t.Context(), CallRequest{Model: m.Model, Input: m.Input, OutputTokens: 5, Time: 12 * time.Minute, base: base})
				want := idle
				if keepAlive {
					want += idle - time.Second
				}
				if elapsed := time.Since(start); elapsed != want || err != nil || result.Fault != FaultTime || got.calls != 1 {
					t.Fatalf("elapsed %s (want %s), calls %d, result %+v, error %v", elapsed, want, got.calls, result, err)
				}
			})
		})
	}
}

func TestRetryHeaderOverridesStatus(t *testing.T) {
	for _, kind := range []Kind{AnthropicMessages, OpenAIResponses, OpenAIChat} {
		t.Run(string(kind), func(t *testing.T) {
			for _, row := range []struct {
				header        string
				status, calls int
				bound         time.Duration
			}{
				{"false", http.StatusServiceUnavailable, 1, time.Minute},
				{"true", http.StatusConflict, 2, time.Minute},
				{"true", http.StatusConflict, 1, 2 * time.Second},
			} {
				synctest.Test(t, func(t *testing.T) {
					base := &memoryReply{reply: reply{status: row.status, headers: map[string]string{
						"Retry-After": "3", "x-should-retry": row.header,
					}, body: []byte(`{"type":"error","error":{"type":"overloaded_error","message":"fixture"}}`)}}
					m := memoryRequest(kind, base)
					start := time.Now()
					result, err := Call(t.Context(), CallRequest{Model: m.Model, Input: m.Input, OutputTokens: 5, Time: row.bound, base: base})
					wantElapsed := time.Duration(row.calls-1) * 3 * time.Second
					if err != nil || base.calls != row.calls || time.Since(start) != wantElapsed ||
						result.Status != row.status || result.RetryAfter != 3*time.Second {
						t.Fatalf("status %d header %s: calls %d (want %d), elapsed %s, result %+v, error %v",
							row.status, row.header, base.calls, row.calls, time.Since(start), result, err)
					}
				})
			}
		})
	}
}

const billedStart = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_test\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"test\",\"content\":[],\"usage\":{\"input_tokens\":41,\"cache_read_input_tokens\":7,\"cache_creation_input_tokens\":3,\"output_tokens\":2}}}\n\n"
const billedDelta = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":9}}\n\n"

func TestPriceIncludesProviderSearchAndCacheUsage(t *testing.T) {
	withSearch := strings.Replace(billedDelta, `"output_tokens":9`, `"output_tokens":9,"server_tool_use":{"web_search_requests":2}`, 1)
	reader := bytes.NewBufferString(billedStart + withSearch)
	base := spendTransport(func(r *http.Request) (*http.Response, error) {
		res, err := new(memoryReply).RoundTrip(r)
		res.Body = io.NopCloser(reader)
		return res, err
	})
	m := memoryRequest(AnthropicMessages, base)
	m.Model.Price = Price{Input: 1000, Output: 2000, CacheRead: 3000, CacheWrite: 4000, WebSearch: 0.25}
	got, err := Call(t.Context(), CallRequest{Model: m.Model, Input: m.Input, OutputTokens: 10, Time: time.Minute, base: base})
	u := got.AttemptUsage()
	// 0.041 input + 0.018 output + 0.021 cached + 0.012 cache write + 0.50 searches.
	if err != nil || u.WebSearch != 2 || u.CostUSD < 0.591999 || u.CostUSD > 0.592001 {
		t.Fatalf("attempt usage %+v, error %v; want $0.592 including two searches", u, err)
	}
}

func TestBrokenOrCancelledCallKeepsReportedSpend(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(map[bool]string{false: "broken", true: "cancelled"}[cancelled], func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reader := bytes.NewBufferString(billedStart + billedDelta)
			base := spendTransport(func(r *http.Request) (*http.Response, error) {
				res, err := new(memoryReply).RoundTrip(r)
				res.Body = io.NopCloser(spendReader(func(p []byte) (int, error) {
					n, err := reader.Read(p)
					if cancelled && errors.Is(err, io.EOF) {
						cancel()
						return 0, context.Canceled
					}
					return n, err
				}))
				return res, err
			})
			m := memoryRequest(AnthropicMessages, base)
			m.Model.Price = Price{Input: 1e6, Output: 2e6, CacheRead: 3e6, CacheWrite: 4e6}
			out, err := Call(ctx, CallRequest{Model: m.Model, Input: m.Input, OutputTokens: 10, Time: time.Minute, base: base})
			if cancelled != errors.Is(err, context.Canceled) || !cancelled && out.Fault != FaultProviderError {
				t.Fatalf("result %+v, error %v, cancelled %v", out, err, cancelled)
			}
			u := out.AttemptUsage()
			if u.Input != 41 || u.Output != 9 || u.CacheRead != 7 || u.CacheWrite != 3 || u.CostUSD != 92 || !u.Metered || u.Estimated || len(out.Step.Blocks) != 0 {
				t.Fatalf("usage %+v, want 41/9/7/3 reported tokens, cost 92 and no reply", u)
			}
		})
	}
}

// A message_start output count is provisional. A stream cut after 2,000 bytes of text and
// before message_delta bills the larger of it and the streamed bytes / 4, marked estimated;
// a final message_delta count wins even when that estimate is larger.
func TestCutAnthropicStreamBillsStreamedOutputUntilFinalUsage(t *testing.T) {
	text := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"" +
		strings.Repeat("a", 2000) + "\"}}\n\n"
	for _, tt := range []struct {
		name, wire string
		output     int
		estimated  bool
	}{
		{"cut before message_delta", billedStart + text, 500, true},
		{"cut after message_delta", billedStart + text + billedDelta, 9, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := spendTransport(func(r *http.Request) (*http.Response, error) {
				res, err := new(memoryReply).RoundTrip(r)
				res.Body = io.NopCloser(io.MultiReader(bytes.NewBufferString(tt.wire),
					spendReader(func([]byte) (int, error) { return 0, io.ErrUnexpectedEOF })))
				return res, err
			})
			m := memoryRequest(AnthropicMessages, base)
			m.Model.Price = Price{Input: 1e6, Output: 2e6, CacheRead: 3e6, CacheWrite: 4e6}
			out, err := Call(t.Context(), CallRequest{Model: m.Model, Input: m.Input, OutputTokens: 1000, Time: time.Minute, base: base})
			u := out.AttemptUsage()
			cost := float64(41 + 2*tt.output + 3*7 + 4*3)
			if err != nil || out.Fault == "" || len(out.Step.Blocks) != 0 || u.Input != 41 || u.Output != tt.output ||
				u.CacheRead != 7 || u.CacheWrite != 3 || u.CostUSD != cost || !u.Metered || u.Estimated != tt.estimated {
				t.Fatalf("result %+v, usage %+v, error %v; want a fault, 41/%d/7/3 tokens, cost %v, estimated %v",
					out, u, err, tt.output, cost, tt.estimated)
			}
		})
	}
}

func TestAbortedOpenAIStreamKeepsReportedUsageDetails(t *testing.T) {
	for _, tt := range []struct {
		kind Kind
		data string
	}{
		{OpenAIResponses, `{"type":"response.incomplete","response":{"usage":{"input_tokens":50,"input_tokens_details":{"cached_tokens":7,"cache_write_tokens":3},"output_tokens":9,"output_tokens_details":{"reasoning_tokens":2}}}}`},
		{OpenAIChat, `{"choices":[],"usage":{"prompt_tokens":50,"prompt_tokens_details":{"cached_tokens":7,"cache_write_tokens":3},"completion_tokens":9,"completion_tokens_details":{"reasoning_tokens":2}}}`},
	} {
		t.Run(string(tt.kind), func(t *testing.T) {
			base := spendTransport(func(r *http.Request) (*http.Response, error) {
				res, err := new(memoryReply).RoundTrip(r)
				res.Body = io.NopCloser(io.MultiReader(bytes.NewBufferString("data: "+tt.data+"\r\n\r\n"),
					spendReader(func([]byte) (int, error) { return 0, io.ErrUnexpectedEOF })))
				return res, err
			})
			m := memoryRequest(tt.kind, base)
			m.Model.Price = Price{Input: 1e6, Output: 2e6, CacheRead: 3e6, CacheWrite: 4e6}
			out, err := Call(t.Context(), CallRequest{Model: m.Model, Input: m.Input, OutputTokens: 10, Time: time.Minute, base: base})
			u := out.AttemptUsage()
			if err != nil || out.Fault == "" || u.Input != 40 || u.Output != 9 || u.CacheRead != 7 || u.CacheWrite != 3 ||
				u.Reasoning != 2 || u.CostUSD != 91 || !u.Metered || u.Estimated {
				t.Fatalf("result %+v, usage %+v, error %v; want a fault and the exact reported usage", out, u, err)
			}
		})
	}
}

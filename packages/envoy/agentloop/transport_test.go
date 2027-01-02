package agentloop

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRetryableBoundsTheWaitTheEndpointNames(t *testing.T) {
	const rowsToDrive = 6
	now := fakeStart
	end := now.Add(2 * time.Minute)
	c := clocktest.New(now)
	exhausted := func(reset string) http.Header {
		return http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}
	}
	rows := []struct {
		name   string
		status int
		header http.Header
		want   time.Duration
		again  bool
	}{
		{"a 429 asking 9999999999 seconds", http.StatusTooManyRequests, http.Header{"Retry-After": {"9999999999"}}, time.Hour, false},
		{"a 429 whose X-RateLimit-Reset is math.MaxInt64 with no requests left", http.StatusTooManyRequests, exhausted(strconv.FormatInt(math.MaxInt64, 10)), time.Hour, false},
		{"a 429 asking a negative wait", http.StatusTooManyRequests, http.Header{"Retry-After": {"-30"}}, 0, true},
		{"a 429 asking 30 seconds", http.StatusTooManyRequests, http.Header{"Retry-After": {"30"}}, 30 * time.Second, true},
		{"a 503 whose X-RateLimit-Reset is 90 seconds out with no requests left", http.StatusServiceUnavailable, exhausted(strconv.FormatInt(now.Add(90*time.Second).Unix(), 10)), 90 * time.Second, true},
		{"a 503 naming no wait", http.StatusServiceUnavailable, http.Header{}, defaultRetryWait, true},
	}
	driven := 0
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			driven++
			wait, retry := retryable(&http.Response{StatusCode: row.status, Header: row.header}, nil, c)
			if !retry || wait != row.want {
				t.Errorf("retryable = %s (retry %t), want %s and a retry", wait, retry, row.want)
			}
			if again := waitable(t.Context(), wait, c, end); again != row.again {
				t.Errorf("a run with two minutes left makes the call again after %s: %t, want %t", wait, again, row.again)
			}
		})
	}
	if driven < rowsToDrive {
		t.Fatalf("the table drove %d rows, want %d", driven, rowsToDrive)
	}
}

func TestACallSendsNothingAfterItsGateRefuses(t *testing.T) {
	t.Parallel()
	closed := errors.New("the reader lost a source")
	for _, kind := range []Kind{AnthropicMessages, AzureAnthropic, OpenAIChat, OpenAIResponses} {
		for sent := range 3 {
			t.Run(fmt.Sprintf("%s, refused after %d", kind, sent), func(t *testing.T) {
				t.Parallel()
				s := newStandInAnsweringEvery(t, reply{status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "0"}, body: []byte(`{}`)})
				f := newFixture(t, s, kind, 1)
				asked := 0
				result, err := Run(WithGate(t.Context(), func(context.Context) error {
					if asked++; asked > sent {
						return closed
					}
					return nil
				}), f.req)
				if got := len(s.attempts()); got != min(sent, 2) || (err == nil && result.Fault == "") {
					t.Errorf("a call whose gate opens %d times sends %d requests and ends %+v, %v", sent, got, result, err)
				}
			})
		}
	}
}

func TestA429IsLoggedOnceForTheAttemptItAnswered(t *testing.T) {
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	limited := reply{
		status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "1"},
		body: []byte(`{"error":{"code":"429","message":"Requests to the deployment have exceeded its rate limit."}}`),
	}
	s := newStandIn(t, limited, chatStream("stop", chatUsage{Prompt: 2, Completion: 3}, "The note says plum."))
	f := newFixture(t, s, OpenAIChat, 1)
	f.req.Model.ID = "chat-deployment-standin"
	start := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	f.req.Clock = fake
	type told struct {
		until time.Time
		heard int
	}
	var mu sync.Mutex
	var tolds []told
	f.req.OnWait = func(until time.Time) {
		mu.Lock()
		defer mu.Unlock()
		tolds = append(tolds, told{until: until, heard: len(s.attempts())})
	}
	type ran struct {
		result Result
		err    error
	}
	done := make(chan ran, 1)
	go func() {
		result, err := Run(context.Background(), f.req)
		done <- ran{result, err}
	}()
	fake.AwaitArmedAt(t, "the retry's pause after the 429", start.Add(time.Second))
	fake.Advance(time.Second)
	got := testwait.Receive(t, "the run to return", done)
	if got.err != nil || got.result.Fault != "" || got.result.Text != "The note says plum." {
		t.Fatalf("after a 429: result %+v, %v; want the retry's answer", got.result, got.err)
	}
	if n := len(s.attempts()); n != 2 {
		t.Errorf("a 429 then an answer took %d requests, want 2", n)
	}
	var warned []map[string]any
	for _, record := range logs.Records() {
		if record.Level != slog.LevelWarn {
			continue
		}
		attrs := map[string]any{"msg": record.Message}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value.Any()
			return true
		})
		warned = append(warned, attrs)
	}
	want := []map[string]any{{
		"msg":        "agentloop: the model service answered 429, its rate limit",
		"deployment": "chat-deployment-standin", "attempt": int64(1), "wait": time.Second, "retry": true,
	}}
	if !reflect.DeepEqual(warned, want) {
		t.Errorf("the run logged the warnings %v, want the one line of its 429 %v", warned, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []told{{until: start.Add(time.Second), heard: 1}, {heard: 1}}; !reflect.DeepEqual(tolds, want) {
		t.Errorf("OnWait was told %+v, want the end of the 1 s wait as it began and the zero time once it ended, each before the retry: %+v", tolds, want)
	}
}

func callsAt(endpoint string) map[string]func(*testing.T) (Fault, string) {
	run := func(kind Kind) func(*testing.T) (Fault, string) {
		return func(t *testing.T) (Fault, string) {
			f := newFixture(t, newStandIn(t), kind, 1)
			f.req.Model.Endpoint.BaseURL = endpoint
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			return result.Fault, result.Detail
		}
	}
	return map[string]func(*testing.T) (Fault, string){
		"a run on " + string(AnthropicMessages): run(AnthropicMessages),
		"a run on " + string(OpenAIResponses):   run(OpenAIResponses),
		"a run on " + string(OpenAIChat):        run(OpenAIChat),
		"a decision": func(t *testing.T) (Fault, string) {
			req := newDecideFixture(t, newStandIn(t))
			req.Model.Endpoint.BaseURL = endpoint
			result, err := Decide(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			return result.Fault, result.Detail
		},
	}
}

func TestAModelCallPrintsNoTokenOfTheEndpointOnAFailedCall(t *testing.T) {
	t.Parallel()
	const token = "madeUpChatToken0123"
	for name, call := range callsAt("http://" + token + "@" + testport.Refused(t) + "/v1") {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fault, detail := call(t)
			if fault != FaultProviderError || detail != "connection refused" {
				t.Fatalf("fault %q with detail %q, want %q with the failed call's class alone", fault, detail, FaultProviderError)
			}
			if strings.Contains(detail, token[:10]) {
				t.Errorf("the detail %q holds part of the token", detail)
			}
		})
	}
	refusing := newStandIn(t)
	for name, call := range callsAt("http://" + token + "@" + strings.TrimPrefix(refusing.server.URL, "http://") + "/v1") {
		t.Run(name+", refused 400", func(t *testing.T) {
			t.Parallel()
			fault, detail := call(t)
			if fault != FaultProviderError || !strings.Contains(detail, "400") {
				t.Fatalf("fault %q with detail %q, want %q naming the status", fault, detail, FaultProviderError)
			}
			if strings.Contains(detail, token[:10]) {
				t.Errorf("the detail %q holds part of the token", detail)
			}
			if name == "a run on "+string(AnthropicMessages) && !strings.Contains(detail, redact.NotPrinted) {
				t.Errorf("the detail %q does not withhold the request URL Anthropic's SDK quotes", detail)
			}
		})
	}
}

func TestAModelCallPrintsTheFailureOfACleanEndpoint(t *testing.T) {
	t.Parallel()
	refused := testport.Refused(t)
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(tlsServer.Close)
	for _, row := range []struct{ name, endpoint, want string }{
		{"a refused dial", "http://" + refused + "/v1", "dial tcp " + refused + ": connect: connection refused"},
		{"a TLS failure", tlsServer.URL + "/v1", "tls: failed to verify certificate: x509: "},
	} {
		for name, call := range callsAt(row.endpoint) {
			t.Run(row.name+", "+name, func(t *testing.T) {
				t.Parallel()
				if fault, detail := call(t); fault != FaultProviderError || !strings.HasPrefix(detail, row.want) {
					t.Errorf("fault %q with detail %q at %s, want %q starting %q", fault, detail, row.endpoint, FaultProviderError, row.want)
				}
			})
		}
	}
}

type reportedDeadline struct {
	context.Context
	at time.Time
}

func (d reportedDeadline) Deadline() (time.Time, bool) { return d.at, true }

func TestARetryWaitsOnlyWhereTheCallersDeadlineAndTheRunsEndBothLeaveTheWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const wait = time.Hour
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		now := time.Now()
		reporting := func(d time.Duration) context.Context {
			return reportedDeadline{Context: t.Context(), at: now.Add(d)}
		}
		for _, row := range []struct {
			name string
			ctx  context.Context
			end  time.Duration
			want bool
		}{
			{name: "a context already done", ctx: ended, end: 2 * time.Hour, want: false},
			{name: "no deadline reported and the run's end two hours off", ctx: t.Context(), end: 2 * time.Hour, want: true},
			{name: "a deadline ten minutes off and the run's end two hours off", ctx: reporting(10 * time.Minute), end: 2 * time.Hour, want: false},
			{name: "a deadline two hours off and the run's end thirty minutes off", ctx: reporting(2 * time.Hour), end: 30 * time.Minute, want: false},
		} {
			if got := waitable(row.ctx, wait, clocktest.New(fakeStart), fakeStart.Add(row.end)); got != row.want {
				t.Errorf("%s: waitable for a wait of %s = %t, want %t", row.name, wait, got, row.want)
			}
		}
	})
}

func TestWaitableReadsTheRunsEndOnItsClock(t *testing.T) {
	fake := clocktest.New(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC))
	wait, retry := retryable(&http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"3"}}}, nil, fake)
	if !retry || wait != 3*time.Second {
		t.Fatalf("retryable = %s (retry %t), want the 3s the response names and a retry", wait, retry)
	}
	for _, row := range []struct {
		name  string
		left  time.Duration
		again bool
	}{
		{"a run whose end is a second away", time.Second, false},
		{"a run whose end is 5 seconds away", 5 * time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := fake.WithTimeout(t.Context(), row.left)
			defer cancel()
			if deadline, reported := ctx.Deadline(); reported {
				t.Fatalf("the run's context on the fake reports the deadline %s; want none, so the run's end is read on its clock alone", deadline)
			}
			if again := waitable(ctx, wait, fake, fake.Now().Add(row.left)); again != row.again {
				t.Errorf("a run %s from its end waits out the %s the response names: %t, want %t", row.left, wait, again, row.again)
			}
		})
	}
}

func TestARetryPastTheCallersDeadlineIsNotWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		base := &memoryReply{reply: reply{
			status: http.StatusServiceUnavailable, headers: map[string]string{"Retry-After": "3600"},
			body: []byte(`{"type":"error","error":{"type":"overloaded_error","message":"not now"}}`),
		}}
		req := memoryRequest(AnthropicMessages, base)
		fake := clocktest.New(fakeStart)
		req.Clock, req.Bounds.Time = fake, 2*time.Hour
		caller := reportedDeadline{Context: t.Context(), at: time.Now().Add(10 * time.Minute)}
		ctx, cancel := context.WithCancel(caller)
		defer cancel()
		done := runApart(ctx, req)
		synctest.Wait()
		select {
		case got := <-done:
			if got.err != nil || got.result.Fault != FaultProviderError || !strings.Contains(got.result.Detail, "503") {
				t.Errorf("result %+v, %v; want %q naming the 503", got.result, got.err, FaultProviderError)
			}
		default:
			t.Fatalf("Run waited for a retry past the caller's deadline: armed timers %v", fake.Armed())
		}
		if base.calls != 1 {
			t.Errorf("the endpoint got %d requests, want 1: a wait past the caller's deadline is no retry", base.calls)
		}
		if armed := fake.Armed(); len(armed) != 0 {
			t.Errorf("once the run returned its clock holds timers due at %v, want none: neither its bound nor a retry's wait", armed)
		}
	})
}

const (
	orderedFinal = `{"type":"object","properties":{` +
		`"kind":{"type":"string","enum":["answered","not_answered"]},` +
		`"text":{"type":"string"},` +
		`"seen":{"type":"object","properties":{"when":{"type":"string"},"by":{"type":"string"},"at":{"type":"string"}},` +
		`"required":["when","by","at"],"additionalProperties":false},` +
		`"needs":{"type":"string"}},` +
		`"required":["kind","text","seen","needs"],"additionalProperties":false}`
	orderedAnswer = `{"kind":"answered","text":"plum","seen":{"when":"today","by":"the reader","at":"noon"},"needs":""}`
)

func TestTheFinalSchemaReachesTheProviderInTheOrderItIsWritten(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		kind   Kind
		reply  reply
		schema []string
	}{
		{kind: AnthropicMessages, schema: []string{"output_config", "format", "schema"},
			reply: anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText(orderedAnswer))},
		{kind: AzureAnthropic, schema: []string{"output_config", "format", "schema"},
			reply: anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText(orderedAnswer))},
		{kind: OpenAIResponses, schema: []string{"text", "format", "schema"},
			reply: openaiStream(openaiUsage{Input: 1, Output: 1}, "", openaiMessage("msg_1", orderedAnswer))},
		{kind: OpenAIChat, schema: []string{"response_format", "json_schema", "schema"},
			reply: chatStream("stop", chatUsage{Prompt: 1, Completion: 1}, orderedAnswer)},
	} {
		t.Run(string(c.kind), func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, c.reply)
			f := newFixture(t, s, c.kind, 1)
			f.req.Final = json.RawMessage(orderedFinal)
			if result, err := Run(context.Background(), f.req); err != nil || result.Fault != "" {
				t.Fatalf("result %+v, %v; want the answer and no fault", result, err)
			}
			got := s.requests()
			if len(got) != 1 {
				t.Fatalf("%d model calls, want 1", len(got))
			}
			schema := json.RawMessage(got[0].body)
			for _, key := range c.schema {
				var object map[string]json.RawMessage
				if err := json.Unmarshal(schema, &object); err != nil {
					t.Fatalf("the request body at %q: %v", key, err)
				}
				if schema = object[key]; schema == nil {
					t.Fatalf("the request body holds no %q on the path %v", key, c.schema)
				}
			}
			holdsFinalsOrder(t, schema, json.RawMessage(orderedFinal), "the schema")
		})
	}
}

func TestTheMessagesAPISendsTheSchemaOnlyOnACallThatOffersNoTool(t *testing.T) {
	t.Parallel()
	anthropicReplies := func() []reply {
		return []reply{
			anthropicStream("tool_use", anthropicUsage{Input: 10, Output: 5}, anthropicToolUse("toolu_1", toolName, map[string]any{"path": "note.txt"})),
			anthropicStream("tool_use", anthropicUsage{Input: 20, Output: 5}, anthropicToolUse("toolu_2", toolName, map[string]any{"path": "other.txt"})),
			anthropicStream("end_turn", anthropicUsage{Input: 30, Output: 5}, anthropicText(orderedAnswer)),
		}
	}
	for _, c := range []struct {
		name    string
		kind    Kind
		noTools bool
		replies []reply
		schema  []bool
	}{
		{name: "anthropic-messages with tools", kind: AnthropicMessages, replies: anthropicReplies(), schema: []bool{false, false, true}},
		{name: "azure-anthropic with tools", kind: AzureAnthropic, replies: anthropicReplies(), schema: []bool{false, false, true}},
		{name: "openai-responses with tools", kind: OpenAIResponses, schema: []bool{true, true, true}, replies: []reply{
			openaiStream(openaiUsage{Input: 100, Output: 5}, "", openaiToolCall("fc_1", "call_1", toolName, map[string]any{"path": "note.txt"})),
			openaiStream(openaiUsage{Input: 120, Output: 5}, "", openaiToolCall("fc_2", "call_2", toolName, map[string]any{"path": "other.txt"})),
			openaiStream(openaiUsage{Input: 140, Output: 5}, "", openaiMessage("msg_3", orderedAnswer)),
		}},
		{name: "anthropic-messages with no tools", kind: AnthropicMessages, noTools: true, schema: []bool{true},
			replies: []reply{anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 5}, anthropicText(orderedAnswer))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, c.replies...)
			f := newFixture(t, s, c.kind, 3)
			f.req.Final = json.RawMessage(orderedFinal)
			if c.noTools {
				f.req.Tools = nil
			}
			logs := &logtest.Recorder{}
			f.req.Log = slog.New(logs)
			result, err := Run(context.Background(), f.req)
			if err != nil || result.Fault != "" || result.Value == nil || !sameJSON(t, result.Value, []byte(orderedAnswer)) {
				t.Fatalf("result %+v, %v; want the answer and no fault", result, err)
			}
			got := s.requests()
			if len(got) != len(c.schema) {
				t.Fatalf("%d model calls, want %d", len(got), len(c.schema))
			}
			for i, r := range got {
				schema, carried := valueAt(r.body, finalSchemaPath(c.kind))
				if carried != c.schema[i] {
					t.Errorf("call %d carries a schema at %v: %t, want %t", i+1, finalSchemaPath(c.kind), carried, c.schema[i])
				}
				if carried {
					holdsFinalsOrder(t, schema, json.RawMessage(orderedFinal), fmt.Sprintf("call %d's schema", i+1))
				}
				if effort, _ := valueAt(r.body, []string{"output_config", "effort"}); anthropicKind(c.kind) && string(effort) != strconv.Quote(f.req.Model.Effort) {
					t.Errorf("call %d carries the effort %s, want the model's %q", i+1, effort, f.req.Model.Effort)
				}
			}
			if records := logs.Records(); len(records) != 0 {
				t.Errorf("the run logged %d records, want none: %v", len(records), records)
			}
		})
	}
}

func valueAt(body []byte, path []string) (json.RawMessage, bool) {
	value := json.RawMessage(body)
	for _, key := range path {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(value, &object); err != nil {
			return nil, false
		}
		if value = object[key]; value == nil {
			return nil, false
		}
	}
	return value, true
}

// If this test fails because it is brittle, delete it.
func TestAMessagesBodyThatOffersAToolIsSentWithoutItsSchema(t *testing.T) {
	t.Parallel()
	const (
		final   = `{"type":"object","properties":{"kind":{"type":"string"},"text":{"type":"string"}}}`
		format  = `{"type":"json_schema","schema":{"properties":{"kind":{"type":"string"},"text":{"type":"string"}},"type":"object"}}`
		ordered = `{"type":"json_schema","schema":{"type":"object","properties":{"kind":{"type":"string"},"text":{"type":"string"}}}}`
		tools   = `"tools":[{"name":"read","input_schema":{"type":"object"}}]`
	)
	for _, c := range []struct {
		name       string
		kind       Kind
		body, sent string
	}{
		{name: "the effort after the format", kind: AnthropicMessages,
			body: `{"model":"m","output_config":{"format":` + format + `,"effort":"high"},"tool_choice":{"type":"auto"},` + tools + `}`,
			sent: `{"model":"m","output_config":{"effort":"high"},"tool_choice":{"type":"auto"},` + tools + `}`},
		{name: "the effort before the format", kind: AzureAnthropic,
			body: `{"model":"m","output_config":{"effort":"high","format":` + format + `},"tool_choice":{"type":"auto"},` + tools + `}`,
			sent: `{"model":"m","output_config":{"effort":"high"},"tool_choice":{"type":"auto"},` + tools + `}`},
		{name: "spaces between the members", kind: AnthropicMessages,
			body: `{"model": "m", "output_config": {"format": ` + format + `, "effort": "high"}, "tool_choice": {"type": "auto"}, ` + tools + `}`,
			sent: `{"model": "m", "output_config": { "effort": "high"}, "tool_choice": {"type": "auto"}, ` + tools + `}`},
		{name: "the format alone, first in the body", kind: AnthropicMessages,
			body: `{"output_config":{"format":` + format + `},"model":"m",` + tools + `,"tool_choice":{"type":"auto","disable_parallel_tool_use":true}}`,
			sent: `{"model":"m",` + tools + `,"tool_choice":{"type":"auto","disable_parallel_tool_use":true}}`},
		{name: "leading whitespace with the format alone, first in the body", kind: AnthropicMessages,
			body: " \n{\"output_config\":{\"format\":" + format + `},"model":"m",` + tools + `,"tool_choice":{"type":"auto"}}`,
			sent: " \n{\"model\":\"m\"," + tools + `,"tool_choice":{"type":"auto"}}`},
		{name: "the format alone, last in the body, with no tool choice", kind: AnthropicMessages,
			body: `{"model":"m",` + tools + `,"output_config":{"format":` + format + `}}`,
			sent: `{"model":"m",` + tools + `}`},
		{name: "the tool choice none", kind: AnthropicMessages,
			body: `{"model":"m","output_config":{"effort":"high","format":` + format + `},"tool_choice":{"type":"none"},` + tools + `}`,
			sent: `{"model":"m","output_config":{"effort":"high","format":` + ordered + `},"tool_choice":{"type":"none"},` + tools + `}`},
		{name: "no tools", kind: AnthropicMessages,
			body: `{"model":"m","output_config":{"format":` + format + `}}`,
			sent: `{"model":"m","output_config":{"format":` + ordered + `}}`},
		{name: "an empty tools array", kind: AnthropicMessages,
			body: `{"model":"m","output_config":{"format":` + format + `},"tool_choice":{"type":"auto"},"tools":[]}`,
			sent: `{"model":"m","output_config":{"format":` + ordered + `},"tool_choice":{"type":"auto"},"tools":[]}`},
		{name: "openai-responses offering a tool", kind: OpenAIResponses,
			body: `{"model":"m","text":{"format":` + format + `},"tool_choice":"auto","tools":[{"type":"function","name":"read"}]}`,
			sent: `{"model":"m","text":{"format":` + ordered + `},"tool_choice":"auto","tools":[{"type":"function","name":"read"}]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			logs := &logtest.Recorder{}
			base := &recordingBase{statuses: []int{http.StatusServiceUnavailable, http.StatusOK}}
			transport := newModelTransport(Endpoint{
				Kind:  c.kind,
				Token: func(context.Context) (string, error) { return "key", nil },
			}, json.RawMessage(final), slog.New(logs), clock.Real(), time.Time{})
			transport.base = base
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://model.example/v1/call", strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}
			if resp, err := transport.RoundTrip(req); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("the call: %v, %v; want the retry's 200", resp, err)
			}
			if len(base.bodies) != 2 {
				t.Fatalf("%d attempts, want the call and its one retry", len(base.bodies))
			}
			for attempt, got := range base.bodies {
				if !json.Valid(got) {
					t.Errorf("attempt %d sent invalid JSON:\n%s", attempt, got)
				}
				if string(got) != c.sent {
					t.Errorf("attempt %d sent\n%s\nwant\n%s", attempt, got, c.sent)
				}
			}
			if records := logs.Records(); len(records) != 0 {
				t.Errorf("the call logged %d records, want none: %v", len(records), records)
			}
		})
	}
}

func holdsFinalsOrder(t *testing.T, sent, final json.RawMessage, at string) {
	t.Helper()
	switch bytes.TrimSpace(final)[0] {
	case '{':
		sentKeys, sentValues := objectMembers(t, sent)
		finalKeys, finalValues := objectMembers(t, final)
		if len(sentKeys) < len(finalKeys) || !slices.Equal(sentKeys[:len(finalKeys)], finalKeys) {
			t.Errorf("%s reaches the provider with its keys in the order %v, want them to begin with %v, Final's order",
				at, sentKeys, finalKeys)
			return
		}
		for i, key := range finalKeys {
			holdsFinalsOrder(t, sentValues[i], finalValues[i], at+"."+key)
		}
	case '[':
		var sentElements, finalElements []json.RawMessage
		if err := json.Unmarshal(sent, &sentElements); err != nil {
			t.Fatalf("%s: %v", at, err)
		}
		if err := json.Unmarshal(final, &finalElements); err != nil {
			t.Fatalf("%s in Final: %v", at, err)
		}
		if len(sentElements) != len(finalElements) {
			t.Errorf("%s reaches the provider with %d elements, want Final's %d", at, len(sentElements), len(finalElements))
			return
		}
		for i := range finalElements {
			holdsFinalsOrder(t, sentElements[i], finalElements[i], fmt.Sprintf("%s[%d]", at, i))
		}
	}
}

func objectMembers(t *testing.T, value json.RawMessage) ([]string, []json.RawMessage) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(value))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		t.Fatalf("not an object: %s", value)
	}
	var keys []string
	var values []json.RawMessage
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		var v json.RawMessage
		if err := decoder.Decode(&v); err != nil {
			t.Fatal(err)
		}
		keys, values = append(keys, token.(string)), append(values, v)
	}
	return keys, values
}

type recordingBase struct {
	statuses []int
	bodies   [][]byte
	again    [][]byte
	lengths  []int64
}

func (b *recordingBase) RoundTrip(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	reread, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	again, err := io.ReadAll(reread)
	if err != nil {
		return nil, err
	}
	b.bodies, b.again, b.lengths = append(b.bodies, body), append(b.again, again), append(b.lengths, req.ContentLength)
	status := b.statuses[len(b.bodies)-1]
	return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {"-1"}}, Body: http.NoBody}, nil
}

// If this test fails because it is brittle, delete it.
func TestTheRetryAndTheRereadCarryTheSchemaInFinalsOrder(t *testing.T) {
	t.Parallel()
	const (
		final = `{"type":"object","properties":{"kind":{"type":"string"},"text":{"type":"string"},"needs":{"type":"string"}}}`
		sent  = `{"model": "m", "messages":[{"schema":{"b":1,"a":2}}],"output_config":{"format":{"schema":` +
			`{"description":"d","properties":{"kind":{"type":"string"},"needs":{"type":"string"},"text":{"type":"string"}},"type":"object"}` +
			`,"type":"json_schema"}},"stream":true}`
		want = `{"model": "m", "messages":[{"schema":{"b":1,"a":2}}],"output_config":{"format":{"schema":` +
			`{"type":"object","properties":{"kind":{"type":"string"},"text":{"type":"string"},"needs":{"type":"string"}},"description":"d"}` +
			`,"type":"json_schema"}},"stream":true}`
	)
	base := &recordingBase{statuses: []int{http.StatusServiceUnavailable, http.StatusOK}}
	transport := newModelTransport(Endpoint{
		Kind:  AnthropicMessages,
		Token: func(context.Context) (string, error) { return "key", nil },
	}, json.RawMessage(final), nil, clock.Real(), time.Time{})
	transport.base = base
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://model.example/v1/messages", strings.NewReader(sent))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := transport.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("the call: %v, %v; want the retry's 200", resp, err)
	}
	if len(base.bodies) != 2 {
		t.Fatalf("%d attempts, want the call and its one retry", len(base.bodies))
	}
	for attempt := range base.bodies {
		if got := string(base.bodies[attempt]); got != want {
			t.Errorf("attempt %d sent\n%s\nwant\n%s", attempt, got, want)
		}
		if got := string(base.again[attempt]); got != want {
			t.Errorf("attempt %d's GetBody gives\n%s\nwant the bytes it sent\n%s", attempt, got, want)
		}
		if base.lengths[attempt] != int64(len(want)) {
			t.Errorf("attempt %d's Content-Length is %d, want %d", attempt, base.lengths[attempt], len(want))
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASchemaNotPutBackIsSentAsItCameWithOneWarning(t *testing.T) {
	t.Parallel()
	const final = `{"type":"object","properties":{"kind":{"type":"string"},"text":{"type":"string"}}}`
	for _, c := range []struct {
		name   string
		kind   Kind
		body   string
		final  string
		sent   string
		reason string
	}{
		{name: "no schema at the path", kind: OpenAIChat,
			body:   `{"model":"m","response_format":{"type":"json_schema","json_schema":{"name":"reply","strict":true}}}`,
			reason: `no member "schema" on the path response_format.json_schema.schema`},
		{name: "a value on the path that is no object", kind: OpenAIResponses,
			body: `{"model":"m","text":{"format":"plain"}}`, reason: "text.format is no JSON object"},
		{name: "a schema that is an array where Final is an object", kind: OpenAIResponses,
			body:   `{"model":"m","text":{"format":{"type":"json_schema","schema":[{"type":"string"},{"type":"object"}]}}}`,
			reason: "the schema at text.format.schema is a JSON array where Final is a JSON object"},
		{name: "a Final that holds a key twice", kind: AnthropicMessages,
			final:  `{"type":"object","type":"object","properties":{"kind":{"type":"string"}}}`,
			body:   `{"model":"m","output_config":{"format":{"schema":{"properties":{"kind":{"type":"string"}},"type":"object"}}}}`,
			reason: "Final is no JSON the transport can read"},
		{name: "a body that is no JSON", kind: AzureAnthropic,
			body: `{"model":"m","output_config":{"format":`, reason: "the body is no JSON object"},
		{name: "a schema put back", kind: AnthropicMessages,
			body: `{"model":"m","output_config":{"format":{"schema":` +
				`{"properties":{"kind":{"type":"string"},"text":{"type":"string"}},"type":"object"}}}}`,
			sent: `{"model":"m","output_config":{"format":{"schema":` +
				`{"type":"object","properties":{"kind":{"type":"string"},"text":{"type":"string"}}}}}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			logs := &logtest.Recorder{}
			base := &recordingBase{statuses: []int{http.StatusServiceUnavailable, http.StatusOK}}
			transport := newModelTransport(Endpoint{
				Kind:  c.kind,
				Token: func(context.Context) (string, error) { return "key", nil },
			}, json.RawMessage(cmp.Or(c.final, final)), slog.New(logs), clock.Real(), time.Time{})
			transport.base = base
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://model.example/v1/call", strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}
			if resp, err := transport.RoundTrip(req); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("the call: %v, %v; want the retry's 200", resp, err)
			}
			if len(base.bodies) != 2 {
				t.Fatalf("%d attempts, want the call and its one retry", len(base.bodies))
			}
			want := cmp.Or(c.sent, c.body)
			for attempt, got := range base.bodies {
				if string(got) != want {
					t.Errorf("attempt %d sent\n%s\nwant\n%s", attempt, got, want)
				}
			}
			var logged []string
			for _, r := range logs.Records() {
				attrs := make(map[string]string)
				r.Attrs(func(a slog.Attr) bool {
					attrs[a.Key] = a.Value.String()
					return true
				})
				logged = append(logged, fmt.Sprintf("%s protocol=%q reason=%q, %d attributes",
					r.Level, attrs["protocol"], attrs["reason"], len(attrs)))
			}
			var wantLogged []string
			if c.reason != "" {
				wantLogged = []string{fmt.Sprintf("%s protocol=%q reason=%q, 2 attributes", slog.LevelWarn, c.kind, c.reason)}
			}
			if !slices.Equal(logged, wantLogged) {
				t.Errorf("the call logged %q, want %q", logged, wantLogged)
			}
		})
	}
}

func TestA401IsSentOnceMoreWithTheTokenReadAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		statuses []int
		rewrite  bool
		want     int
		sent     []string
	}{
		{name: "401-then-200", statuses: []int{http.StatusUnauthorized, http.StatusOK},
			want: http.StatusOK, sent: []string{"first-token", "first-token"}},
		{name: "token-file-rewritten", statuses: []int{http.StatusUnauthorized, http.StatusOK}, rewrite: true,
			want: http.StatusOK, sent: []string{"first-token", "second-token"}},
		{name: "two-401s", statuses: []int{http.StatusUnauthorized, http.StatusUnauthorized, http.StatusOK},
			want: http.StatusUnauthorized, sent: []string{"first-token", "first-token"}},
		{name: "403-not-retried", statuses: []int{http.StatusForbidden, http.StatusOK},
			want: http.StatusForbidden, sent: []string{"first-token"}},
	} {
		for _, kind := range []Kind{AnthropicMessages, AzureAnthropic, OpenAIResponses, OpenAIChat, SystemOne} {
			t.Run(row.name+"/"+string(kind), func(t *testing.T) {
				t.Parallel()
				path := filepath.Join(t.TempDir(), "token")
				writeToken(t, path, "first-token")
				var mu sync.Mutex
				var sent []string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					credential := r.Header.Get("X-Api-Key")
					if kind != AnthropicMessages {
						credential = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
					}
					sent = append(sent, credential)
					if row.rewrite && len(sent) == 1 {
						if err := os.WriteFile(path, []byte("second-token\n"), 0o600); err != nil {
							t.Errorf("rewriting the token file: %v", err)
						}
					}
					w.WriteHeader(row.statuses[min(len(sent), len(row.statuses))-1])
				}))
				t.Cleanup(server.Close)
				transport := newModelTransport(Endpoint{Kind: kind, BaseURL: server.URL, Token: fileToken(path)},
					nil, nil, clock.Real(), time.Time{})
				transport.base = fixtureBase(t)
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL, strings.NewReader(`{"model":"m"}`))
				if err != nil {
					t.Fatal(err)
				}
				if kind == AzureAnthropic {
					req.Header.Set("Authorization", "Bearer first-token")
				}
				resp, err := transport.RoundTrip(req)
				if err != nil {
					t.Fatalf("the call: %v", err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != row.want {
					t.Errorf("the call answered %d, want %d", resp.StatusCode, row.want)
				}
				mu.Lock()
				got := slices.Clone(sent)
				mu.Unlock()
				if !slices.Equal(got, row.sent) {
					t.Errorf("the sends carried %q, want %q", got, row.sent)
				}
			})
		}
	}
}

func TestUnchangedRequestDoesNotCopyItsBodyForARetry(t *testing.T) {
	payload := []byte(`{"text":"` + strings.Repeat("a", 800_000) + `"}`)
	base := &bodyReadingBase{want: int64(len(payload))}
	transport := &modelTransport{base: base, kind: AnthropicMessages, clock: clock.Real(), token: func(context.Context) (string, error) {
		return "test", nil
	}}
	measure := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			req, err := http.NewRequest(http.MethodPost, "http://example.test/messages", bytes.NewReader(payload))
			if err != nil {
				panic(err)
			}
			resp, err := transport.RoundTrip(req)
			if err != nil || resp.StatusCode != http.StatusOK {
				panic(fmt.Sprintf("send and retry: %v, %v", resp, err))
			}
			_ = resp.Body.Close()
		}
	})
	if got := measure.AllocedBytesPerOp(); got > 64<<10 {
		t.Fatalf("passing an unchanged 800 KB request through a retry allocated %d bytes; want at most 64 KiB", got)
	}
}

// A request the transport rewrites is read once, into a buffer of the length the SDK states.
func TestARewrittenRequestIsReadIntoOneBuffer(t *testing.T) {
	payload := []byte(`{"text":"` + strings.Repeat("a", 800_000) + `"}`)
	base := &bodyReadingBase{want: int64(len(payload))}
	transport := &modelTransport{base: base, kind: AnthropicMessages, final: json.RawMessage(`{"type":"object"}`), clock: clock.Real(),
		log: slog.New(slog.DiscardHandler), token: func(context.Context) (string, error) { return "test", nil }}
	measure := testing.Benchmark(func(b *testing.B) {
		for b.Loop() {
			req, err := http.NewRequest(http.MethodPost, "http://example.test/messages", bytes.NewReader(payload))
			if err != nil {
				panic(err)
			}
			resp, err := transport.RoundTrip(req)
			if err != nil || resp.StatusCode != http.StatusOK {
				panic(fmt.Sprintf("send and retry: %v, %v", resp, err))
			}
			_ = resp.Body.Close()
		}
	})
	if got, limit := measure.AllocedBytesPerOp(), int64(len(payload))*5/4; got > limit {
		t.Fatalf("rewriting an 800 KB request allocated %d bytes; want at most %d", got, limit)
	}
}

type bodyReadingBase struct {
	want  int64
	calls int
}

func (b *bodyReadingBase) RoundTrip(r *http.Request) (*http.Response, error) {
	n, err := io.Copy(io.Discard, r.Body)
	_ = r.Body.Close()
	if err != nil || n != b.want || r.ContentLength != b.want {
		return nil, fmt.Errorf("received %d bytes with declared length %d, want %d: %v", n, r.ContentLength, b.want, err)
	}
	b.calls++
	status := http.StatusOK
	if b.calls%2 == 1 {
		status = http.StatusUnauthorized
	}
	return &http.Response{StatusCode: status, Body: http.NoBody}, nil
}

type responseWithRequest struct{ request *http.Request }

func (b *responseWithRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	b.request = r
	_, err := io.Copy(io.Discard, r.Body)
	_ = r.Body.Close()
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, err
}

// A streamed reply can run for minutes while the HTTP transport keeps the request it sent, with
// its Body and GetBody. Neither may hold the request bytes then, whether the SDK's own reader went
// out or the transport rewrote the body. Not parallel: it reads the process's live heap.
func TestAStreamingReplyDoesNotHoldTheRequestBytes(t *testing.T) {
	const size = 16 << 20
	for _, final := range []json.RawMessage{nil, json.RawMessage(`{"type":"object"}`)} {
		base := &responseWithRequest{}
		tr := &modelTransport{base: base, kind: AnthropicMessages, final: final, clock: clock.Real(), log: slog.New(slog.DiscardHandler),
			token: func(context.Context) (string, error) { return "test", nil }}
		before := liveHeap()
		resp := sendBytes(t, tr, size)
		held := liveHeap() - before
		if resp.Request == nil || resp.Request.URL.String() != "http://example.test/messages" || base.request.GetBody == nil {
			t.Fatal("the stream lost its request origin, or the transport edited a request its sender owns")
		}
		_ = resp.Body.Close()
		if held > size/4 {
			t.Errorf("with final schema %s, the open response and the sent request held %d bytes of a %d-byte request", final, held, size)
		}
	}
}

// The newest role run's long texts reach the request through spliceNewest, so they are the
// request's bytes too: once the request is sent, nothing the call keeps holds them while its reply
// streams. Not parallel: it reads the process's live heap.
func TestAStreamingReplyDoesNotHoldTheSplicedTexts(t *testing.T) {
	const size = 16 << 20
	base := &streamingReply{
		body:    anthropicStream("end_turn", anthropicUsage{Input: 10, Output: 1}, anthropicText("OK")).body,
		reading: make(chan struct{}), release: make(chan struct{}),
	}
	var prefix RequestPrefix
	req := CallRequest{
		Model: memoryRequest(AnthropicMessages, base).Model, Prefix: &prefix,
		Input:        []Message{{Role: User, Blocks: []Block{{Kind: TextBlock, Text: strings.Repeat("a", size)}}}},
		OutputTokens: 100, Time: time.Minute, base: base,
	}
	before := liveHeap()
	called := make(chan error, 1)
	go func() {
		r, err := Call(context.Background(), req)
		if err == nil && r.Fault != "" {
			err = fmt.Errorf("the call ended on %s: %s", r.Fault, r.Detail)
		}
		called <- err
	}()
	testwait.Receive(t, "the reply to start streaming", base.reading)
	held := liveHeap() - before
	close(base.release)
	if err := testwait.Receive(t, "the call to end", called); err != nil {
		t.Fatal(err)
	}
	if prefix.spliced != 1 {
		t.Fatalf("%d texts were spliced in, want the one", prefix.spliced)
	}
	if held > size/4 {
		t.Errorf("while the reply streamed, the call held %d bytes of a %d-byte spliced text", held, size)
	}
}

type streamingReply struct {
	body             []byte
	reading, release chan struct{}
	once             sync.Once
}

func (s *streamingReply) RoundTrip(req *http.Request) (*http.Response, error) {
	_, err := io.Copy(io.Discard, req.Body)
	_ = req.Body.Close()
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(&waitingBody{s: s, rest: bytes.NewReader(s.body)}), Request: req}, err
}

type waitingBody struct {
	s    *streamingReply
	rest *bytes.Reader
}

func (b *waitingBody) Read(p []byte) (int, error) {
	b.s.once.Do(func() {
		close(b.s.reading)
		<-b.s.release
	})
	return b.rest.Read(p)
}

func sendBytes(t *testing.T, tr *modelTransport, size int) *http.Response {
	t.Helper()
	payload := slices.Concat([]byte(`{"text":"`), bytes.Repeat([]byte("a"), size), []byte(`"}`))
	req, err := http.NewRequest(http.MethodPost, "http://example.test/messages", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func liveHeap() int64 {
	runtime.GC()
	sample := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(sample)
	return int64(sample[0].Value.Uint64())
}

// Over HTTP/2 the client stops writing a request body once the server has answered, closing the
// body from its own goroutine while the body-writing goroutine may still read it. Run under -race.
func TestReviewHTTP2ClosesTheBodyWhileItIsRead(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 4096)
		_, _ = r.Body.Read(buf)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	payload := bytes.Repeat([]byte("a"), 8<<20)
	for range 30 {
		tr := &modelTransport{base: srv.Client().Transport, kind: AnthropicMessages, clock: clock.Real(), log: slog.New(slog.DiscardHandler),
			token: func(context.Context) (string, error) { return "test", nil }}
		req, err := http.NewRequest(http.MethodPost, srv.URL, bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := tr.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.ProtoMajor != 2 {
			t.Fatalf("protocol %s", resp.Proto)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

type slowReader struct{}

func (slowReader) Read(p []byte) (int, error) {
	time.Sleep(10 * time.Microsecond)
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = 'a'
	return 1, nil
}

// attemptBody and sentBody used from two goroutines at once, as the HTTP transport may.
func TestReviewLentBodiesAreSafeAcrossGoroutines(t *testing.T) {
	for range 50 {
		b := &attemptBody{rc: io.NopCloser(slowReader{})}
		var wg sync.WaitGroup
		wg.Go(func() {
			buf := make([]byte, 8)
			for {
				if _, err := b.Read(buf); err != nil {
					return
				}
			}
		})
		time.Sleep(time.Millisecond)
		_ = b.Close()
		wg.Wait()
		s := &sentBody{first: io.NopCloser(bytes.NewReader([]byte("x"))), reopen: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader([]byte("x"))), nil
		}}
		wg.Go(func() {
			for range 100 {
				if rc, err := s.open(); err == nil {
					_ = rc.Close()
				}
			}
		})
		s.release()
		wg.Wait()
	}
}

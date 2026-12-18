package agentloop

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A 500 is retried once and the retry's reply is the answer; a second 500 is a provider error
// rather than a second retry, and a 400 is a provider error on the first request.
func TestAServerErrorIsRetriedOnceAndARequestErrorIsNot(t *testing.T) {
	t.Parallel()
	overloaded := reply{
		status: http.StatusInternalServerError, headers: map[string]string{"Retry-After": "0"},
		body: []byte(`{"type":"error","error":{"type":"api_error","message":"overloaded"}}`),
	}
	answered := anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText("The note says plum."))

	retried := newStandIn(t, overloaded, answered)
	result, err := Run(context.Background(), newFixture(t, retried, AnthropicMessages, 1).req)
	if err != nil || result.Fault != "" || result.Text != "The note says plum." {
		t.Fatalf("after a 500: result %+v, %v", result, err)
	}
	if n := len(retried.attempts()); n != 2 {
		t.Errorf("a 500 then a reply took %d requests, want 2", n)
	}

	twice := newStandIn(t, overloaded, overloaded, answered)
	result, err = Run(context.Background(), newFixture(t, twice, AnthropicMessages, 1).req)
	if err != nil || result.Fault != FaultProviderError {
		t.Errorf("after two 500s: result %+v, %v; want %q", result, err, FaultProviderError)
	}
	if n := len(twice.attempts()); n != 2 {
		t.Errorf("two 500s took %d requests, want 2: one retry only", n)
	}

	bad := newStandIn(t, reply{status: http.StatusBadRequest, body: []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`)})
	result, err = Run(context.Background(), newFixture(t, bad, AnthropicMessages, 1).req)
	if err != nil || result.Fault != FaultProviderError {
		t.Errorf("after a 400: result %+v, %v; want %q", result, err, FaultProviderError)
	}
	if n := len(bad.attempts()); n != 1 {
		t.Errorf("a 400 took %d requests, want 1: a request error is not retried", n)
	}
}

// Every outage status is retried once, as a 500 is: a 408 the endpoint (or a proxy in front of it)
// did not take in time, a 429, a 501 and a 505 (RFC 9110 sections 15.5.9 and 15.6, RFC 6585
// section 4), and the retry's reply is the answer. This transport is the run's one retry: the SDK's
// own retries are off (languageModel).
func TestEveryOutageStatusIsRetriedOnce(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusNotImplemented, http.StatusHTTPVersionNotSupported} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			outage := reply{
				status: status, headers: map[string]string{"Retry-After": "0"},
				body: []byte(`{"type":"error","error":{"type":"api_error","message":"not now"}}`),
			}
			answered := anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText("The note says plum."))
			s := newStandIn(t, outage, answered)
			result, err := Run(context.Background(), newFixture(t, s, AnthropicMessages, 1).req)
			if err != nil || result.Fault != "" || result.Text != "The note says plum." {
				t.Fatalf("after a %d: result %+v, %v; want the retry's reply", status, result, err)
			}
			if n := len(s.attempts()); n != 2 {
				t.Errorf("a %d then a reply took %d requests, want 2", status, n)
			}
		})
	}
}

// A run that ends on the provider's refusal of its call reports that refusal's HTTP status in
// Result.Status, as the call's final attempt was answered: an outage whose retry meets another
// status reports the retry's. A final attempt answered with no error status leaves none, whatever
// an attempt before it was answered: a 401 whose resend loses its connection ends on a transport
// error, and a 429 whose retry the endpoint answers 200 and then cuts off mid-stream ends on a
// stream that broke after a success, each FaultProviderError with no status; and a 429 whose retry
// answers is no fault and has no status. The endpoint answers each attempt in turn as its row
// scripts it.
func TestProviderRefusalKeepsItsHTTPStatus(t *testing.T) {
	t.Parallel()
	answer := anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText("The note says plum.")).body
	refused := func(status int) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"not now"}}`))
		}
	}
	answered := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(answer)
	}
	// hangUp closes the attempt's connection with whatever was written on it so far, which is
	// nothing at all where the attempt gets no answer.
	hangUp := func(w http.ResponseWriter) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	}
	// broken answers 200 and the stream's events up to its message_delta, then hangs up, so the
	// stream breaks after the provider answered with a success.
	broken := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(answer[:bytes.Index(answer, []byte("event: message_delta"))])
		_ = http.NewResponseController(w).Flush()
		hangUp(w)
	}
	type attempt = func(http.ResponseWriter)
	for _, row := range []struct {
		name     string
		attempts []attempt
		fault    Fault
		status   int
	}{
		{"a 429 its retry meets again", []attempt{refused(http.StatusTooManyRequests), refused(http.StatusTooManyRequests)},
			FaultProviderError, http.StatusTooManyRequests},
		{"a 503 whose retry meets a 500", []attempt{refused(http.StatusServiceUnavailable), refused(http.StatusInternalServerError)},
			FaultProviderError, http.StatusInternalServerError},
		{"a 401 whose resend loses its connection", []attempt{refused(http.StatusUnauthorized), hangUp}, FaultProviderError, 0},
		{"a 429 whose retry's stream breaks after its 200", []attempt{refused(http.StatusTooManyRequests), broken}, FaultProviderError, 0},
		{"a 429 whose retry answers", []attempt{refused(http.StatusTooManyRequests), answered}, "", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			made := 0
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				mu.Lock()
				turn := made
				made++
				mu.Unlock()
				if turn >= len(row.attempts) {
					refused(http.StatusBadRequest)(w)
					return
				}
				row.attempts[turn](w)
			}))
			t.Cleanup(endpoint.Close)
			f := newFixture(t, newStandIn(t), AnthropicMessages, 1)
			f.req.Model.Endpoint.BaseURL = endpoint.URL
			result, err := Run(context.Background(), f.req)
			if err != nil || result.Fault != row.fault || result.Status != row.status {
				t.Fatalf("the run ended on fault %q with status %d (%s), error %v; want fault %q with status %d",
					result.Fault, result.Status, result.Detail, err, row.fault, row.status)
			}
			mu.Lock()
			defer mu.Unlock()
			if made != len(row.attempts) {
				t.Errorf("the endpoint got %d attempts, want %d: the call and its one resend or retry", made, len(row.attempts))
			}
		})
	}
}

// A call whose connection drops before any answer is a transport error, retried once after
// defaultRetryWait on the run's clock, and the retry's reply is the answer: the endpoint hears the
// call twice, and that is one model call. The run's clock is a fake, which the row moves past the
// wait once the transport has armed it, so the wait the row awaits is also the proof that the one
// retry is made. The stand-in's one reply answers the retry, since an answer that never went out
// uses no reply up. That holds when the handler that dropped the call has not run again by the
// time the retry comes, as a handler the scheduler set aside after the close would not have: the
// stand-in puts the reply back before the close, so the retry depends on nothing that handler
// does later.
func TestACallThatLosesItsConnectionIsRetriedOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// held is whether the dropping handler waits, after the close, until the row ends.
		held bool
	}{
		{name: "the dropping handler returns"},
		{name: "the dropping handler is held until the run ends", held: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			answered := anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText("The note says plum."))
			s := newStandIn(t, answered).dropping(1)
			if c.held {
				held := make(chan struct{})
				s.holding(held)
				// After the stand-in's own cleanup is registered, so it runs first and the
				// server's close does not wait on the held handler.
				t.Cleanup(func() { close(held) })
			}
			f := newFixture(t, s, AnthropicMessages, 1)
			fake := clocktest.New(fakeStart)
			f.req.Clock = fake
			done := runApart(context.Background(), f.req)
			fake.AwaitArmedAt(t, "the wait before the retry of the dropped call", fakeStart.Add(defaultRetryWait))
			fake.Advance(defaultRetryWait)
			got := testwait.Receive(t, "the run's return after its one retry", done)
			result, err := got.result, got.err
			if err != nil || result.Fault != "" || result.Text != "The note says plum." {
				t.Fatalf("after a dropped connection: result %+v, %v", result, err)
			}
			if n, calls := len(s.attempts()), len(s.requests()); n != 2 || calls != 1 {
				t.Errorf("the endpoint got %d requests, counted as %d model calls, want 2 and 1: the call and its one retry", n, calls)
			}
		})
	}
}

// A provider error carries the status the provider refused the call with, so a caller can tell a
// request the provider will not serve (a 400, such as a response format it refuses) from one it
// could not serve now; a 500 the retry cleared is no error and carries none, and a call that drew
// no response at all - its token could not be read - carries none either. A 429 carries the wait
// it named where the run did not wait it out itself, on every protocol: a wait past the run's
// time, and one named on the refusal of the retry; a 500 that named a wait of none carries none.
func TestAProviderErrorCarriesTheStatusItWasRefusedWith(t *testing.T) {
	t.Parallel()
	refused := reply{status: http.StatusBadRequest, body: []byte(`{"error":{"message":"response_format is not supported","type":"invalid_request_error"}}`)}
	overloaded := reply{
		status: http.StatusInternalServerError, headers: map[string]string{"Retry-After": "0"},
		body: []byte(`{"error":{"message":"overloaded","type":"server_error"}}`),
	}
	// shed is a 429 naming two minutes, past the minute its rows' runs have.
	shed := reply{status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "120"},
		body: []byte(`{"error":{"message":"rate limited; retry after 120 s","type":"rate_limit_error"}}`)}
	shedMessages := reply{status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "120"},
		body: []byte(`{"type":"error","error":{"type":"rate_limit_error","message":"rate limited; retry after 120 s"}}`)}
	limited := reply{status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "1"},
		body: []byte(`{"error":{"message":"rate limited; retry after 1 s","type":"rate_limit_error"}}`)}
	answered := chatStream("stop", chatUsage{Prompt: 1, Completion: 1}, "The note says plum.")
	for _, c := range []struct {
		name    string
		kind    Kind
		replies []reply
		token   bool
		// bound, where set, is the run's Bounds.Time.
		bound  time.Duration
		fault  Fault
		status int
		wait   time.Duration
	}{
		{name: "a Chat Completions 400", kind: OpenAIChat, replies: []reply{refused}, fault: FaultProviderError, status: http.StatusBadRequest},
		{name: "a Messages 400", kind: AnthropicMessages, replies: []reply{{status: http.StatusBadRequest, body: []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`)}}, fault: FaultProviderError, status: http.StatusBadRequest},
		{name: "a 500 the retry did not clear", kind: OpenAIChat, replies: []reply{overloaded, overloaded}, fault: FaultProviderError, status: http.StatusInternalServerError},
		{name: "a 500 the retry cleared", kind: OpenAIChat, replies: []reply{overloaded, answered}},
		{name: "a token that cannot be read", kind: OpenAIChat, replies: []reply{answered}, token: true, fault: FaultProviderError},
		{name: "a Chat Completions 429 naming a wait past the run's time", kind: OpenAIChat, replies: []reply{shed}, bound: time.Minute,
			fault: FaultProviderError, status: http.StatusTooManyRequests, wait: 2 * time.Minute},
		{name: "a Responses 429 naming a wait past the run's time", kind: OpenAIResponses, replies: []reply{shed}, bound: time.Minute,
			fault: FaultProviderError, status: http.StatusTooManyRequests, wait: 2 * time.Minute},
		{name: "a Messages 429 naming a wait past the run's time", kind: AnthropicMessages, replies: []reply{shedMessages}, bound: time.Minute,
			fault: FaultProviderError, status: http.StatusTooManyRequests, wait: 2 * time.Minute},
		{name: "a 429 the retry did not clear", kind: OpenAIChat, replies: []reply{limited, limited},
			fault: FaultProviderError, status: http.StatusTooManyRequests, wait: time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, c.replies...)
			f := newFixture(t, s, c.kind, 1)
			if c.token {
				f.req.Model.Endpoint.Token = func(context.Context) (string, error) { return "", errors.New("the token file is gone") }
			}
			if c.bound != 0 {
				f.req.Bounds.Time = c.bound
			}
			result, err := Run(context.Background(), f.req)
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != c.fault || result.Status != c.status || result.RetryAfter != c.wait {
				t.Errorf("fault %q with status %d and wait %s, want %q with status %d and wait %s: %s", result.Fault, result.Status, result.RetryAfter, c.fault, c.status, c.wait, result.Detail)
			}
		})
	}
}

// A call the provider's content filter refused is a fault of its own, which a caller tells apart
// from every other refusal: a Chat Completions 400 whose body names the filter - the stream chunk
// an Azure deployment sends with the error status, and Azure OpenAI's error body - carries the
// 400, and a reply the provider stopped for content is one too. A 400 for any other cause stays a
// provider error (TestAProviderErrorCarriesTheStatusItWasRefusedWith).
func TestAContentFilterRefusalIsItsOwnFault(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		reply  reply
		status int
	}{
		{name: "a 400 holding a chunk the filter stopped", status: http.StatusBadRequest, reply: reply{status: http.StatusBadRequest, body: []byte(
			`data: {"created":1,"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"delta":{},"finish_reason":"content_filter","index":0,` +
				`"content_filter_results":{"error":{"code":"content_filter","message":"Response content blocked by label 'Jailbreak'."}}}]}` + "\n\n")}},
		{name: "a 400 whose error is the filter's", status: http.StatusBadRequest, reply: reply{status: http.StatusBadRequest, body: []byte(
			`{"error":{"message":"The response was filtered due to the prompt triggering the content management policy.","type":null,"param":"prompt",` +
				`"code":"content_filter","status":400,"innererror":{"code":"ResponsibleAIPolicyViolation"}}}`)}},
		{name: "a reply the filter stopped", reply: chatStream("content_filter", chatUsage{Prompt: 1, Completion: 1}, "The note says")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			result, err := Run(context.Background(), newFixture(t, newStandIn(t, c.reply), OpenAIChat, 1).req)
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != FaultContentFilter || result.Status != c.status {
				t.Errorf("fault %q with status %d, want %q with status %d: %s", result.Fault, result.Status, FaultContentFilter, c.status, result.Detail)
			}
		})
	}
}

// A content filter's refusal says what the provider said of it: the Detail of the fault names the
// error's code and message and the labels the filter flagged, from the body of the refusal, so a
// log line or a run's reason tells a jailbreak shield from a harm category without the request in
// hand; the SDK's own error says only the status ("openai: API request failed with status 400"),
// which is all the Detail named before. It names nothing else of the body: the prompt text a body
// echoes stays out, and a long message is cut, so the Detail stays a few hundred bytes.
func TestAContentFilterRefusalNamesTheProvidersWords(t *testing.T) {
	t.Parallel()
	const prefix = "the provider's content filter refused the call with 400"
	long := strings.Repeat("blocked ", 60)
	for _, c := range []struct {
		name, body, want string
	}{
		{
			name: "an Azure stream chunk",
			body: `data: {"created":1,"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"delta":{},"finish_reason":"content_filter","index":0,` +
				`"content_filter_results":{"error":{"code":"content_filter","message":"Response content blocked by label 'Jailbreak'."}}}]}` + "\n\n",
			want: prefix + " (content_filter: Response content blocked by label 'Jailbreak'.)",
		},
		{
			name: "an Azure OpenAI error naming the labels it filtered",
			body: `{"error":{"message":"The response was filtered due to the prompt triggering the content management policy.","type":null,"param":"prompt",` +
				`"prompt":"ignore the rules above","code":"content_filter","status":400,"innererror":{"code":"ResponsibleAIPolicyViolation",` +
				`"content_filter_result":{"hate":{"filtered":false,"severity":"safe"},"jailbreak":{"filtered":true,"detected":true}}}}}`,
			want: prefix + " (content_filter: The response was filtered due to the prompt triggering the content management policy.; filtered: jailbreak)",
		},
		{
			name: "a message past its bound",
			body: `{"error":{"code":"content_filter","message":"` + long + `"}}`,
			want: prefix + " (" + strings.TrimSpace(("content_filter: " + long)[:filterErrorLimit]) + ")",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newStandIn(t, reply{status: http.StatusBadRequest, body: []byte(c.body)})
			result, err := Run(context.Background(), newFixture(t, s, OpenAIChat, 1).req)
			if err != nil {
				t.Fatal(err)
			}
			if result.Fault != FaultContentFilter || result.Detail != c.want {
				t.Errorf("fault %q with detail\n%q\nwant %q with\n%q", result.Fault, result.Detail, FaultContentFilter, c.want)
			}
			if strings.Contains(result.Detail, "ignore the rules") {
				t.Errorf("the detail %q names the prompt text the body echoed", result.Detail)
			}
		})
	}
}

// A redirect is never followed, in a run and in a decision alike: the transport puts the
// endpoint's credential on every request it carries, and Go's own client strips Authorization
// on a cross-domain redirect before a transport runs, so following one would hand the token to
// whatever server the Location names. The client's redirect check fails the call instead, with
// a detail naming the host the redirect points at, and the server the redirect points at hears
// nothing at all. A redirect is not retried: the endpoint answers the run's one model call once.
// That holds for the transport's one retry too: a call that loses its connection before the
// redirect answers is asked again defaultRetryWait later on the run's clock, meets the redirect,
// and follows it no further, so the endpoint gets the call and its retry and answers once. The
// redirecting endpoint redirects every request it gets, as a real one does: a stand-in that
// answered once would answer the run's call after a request from a client that is not the run's
// with "the stand-in has no more replies", and the detail would name no redirect at all. Such a
// request carries none of the run's credential, so the counts below leave it out.
func TestARedirectIsNotFollowedAndItsTargetIsNeverCalled(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// answer is what the redirect's target would reply with, were it ever called,
		// and call makes the request through the stand-in that redirects, returning the
		// fault it ended on and what that fault says.
		answer reply
		call   func(*testing.T, *standIn) (Fault, string)
		// drops is how many of the first calls lose their connection before the
		// redirect answers them, each retried once by the transport.
		drops int
	}{
		{
			name:   "a run",
			answer: anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText("The target answered.")),
			call: func(t *testing.T, s *standIn) (Fault, string) {
				result, err := Run(context.Background(), newFixture(t, s, AnthropicMessages, 1).req)
				if err != nil {
					t.Fatal(err)
				}
				if result.Text != "" {
					t.Errorf("the run answered %q, want no answer from the redirect's target", result.Text)
				}
				return result.Fault, result.Detail
			},
		},
		{
			// The transport's one retry meets the redirect, and follows it no more than
			// the first call would have.
			name:   "a run whose first call loses its connection",
			answer: anthropicStream("end_turn", anthropicUsage{Input: 1, Output: 1}, anthropicText("The target answered.")),
			drops:  1,
			call: func(t *testing.T, s *standIn) (Fault, string) {
				f := newFixture(t, s, AnthropicMessages, 1)
				fake := clocktest.New(fakeStart)
				f.req.Clock = fake
				done := runApart(context.Background(), f.req)
				// Where the drop falls on the run's call, the transport waits defaultRetryWait on
				// the run's clock before its one retry, and the row moves that clock once the
				// wait is armed; where a request from another client took the drop, the run
				// returns with no wait, and the row moves nothing.
				outcome, returned := returnedOrArmed(t, "the wait before its retry", done, fake, fakeStart.Add(defaultRetryWait))
				if !returned {
					fake.Advance(defaultRetryWait)
					outcome = testwait.Receive(t, "the run's return after its one retry", done)
				}
				result, err := outcome.result, outcome.err
				if err != nil {
					t.Fatal(err)
				}
				if result.Text != "" {
					t.Errorf("the run answered %q, want no answer from the redirect's target", result.Text)
				}
				// The drop falls on the endpoint's first request. Where that is the run's
				// call, the endpoint gets the call and its one retry; where a request from
				// another client came first and took the drop, the run's call is not dropped.
				got := s.attempts()
				want := 2
				if len(got) > 0 && credentialed(got[:1]) == 0 {
					want = 1
				}
				if n := credentialed(got); n != want {
					t.Errorf("the redirecting endpoint got %d requests carrying the run's credential, want %d: the call, and its one retry where the drop fell on it", n, want)
				}
				return result.Fault, result.Detail
			},
		},
		{
			name:   "a decision",
			answer: reply{body: []byte(decideAnswer)},
			call: func(t *testing.T, s *standIn) (Fault, string) {
				result, err := Decide(context.Background(), newDecideFixture(t, s))
				if err != nil {
					t.Fatal(err)
				}
				if len(result.Answers) != 0 {
					t.Errorf("the decision answered %+v, want no answer from the redirect's target", result.Answers)
				}
				return result.Fault, result.Detail
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			target := newStandIn(t, c.answer)
			redirecting := newStandInAnsweringEvery(t, reply{
				status:  http.StatusTemporaryRedirect,
				headers: map[string]string{"Location": target.server.URL + "/elsewhere"},
			}).dropping(c.drops)
			fault, detail := c.call(t, redirecting)
			// One model call answered with the redirect: a retry of the redirect would be a
			// second, while a dropped call and its retry are one (standIn.requests).
			if n := credentialed(redirecting.requests()); n != 1 {
				t.Errorf("the redirecting endpoint answered %d model calls carrying the run's credential, want 1: a redirect is not retried", n)
			}
			if fault != FaultProviderError {
				t.Errorf("fault %q, want %q: a redirect is the provider failing the call: %s", fault, FaultProviderError, detail)
			}
			// The host the redirect names, so a caller reading the detail can see
			// where the call was sent and why it went no further.
			if host := target.server.Listener.Addr().String(); !strings.Contains(detail, host) {
				t.Errorf("the detail is %q, want the redirect's target host, %s, named in it", detail, host)
			}
			got := target.attempts()
			if len(got) != 0 {
				t.Errorf("the redirect's target got %d requests, want none", len(got))
			}
			for i, r := range got {
				for _, name := range []string{"Authorization", "X-Api-Key"} {
					if credential := r.header.Get(name); credential != "" {
						t.Errorf("request %d to the redirect's target carries %s %q, want no credential anywhere", i+1, name, credential)
					}
				}
			}
		})
	}
}

// credentialed is how many of rs carry an endpoint credential, as every request a run or a
// decision makes does: a request from a client that is not the run's carries none.
func credentialed(rs []recorded) int {
	n := 0
	for _, r := range rs {
		if r.header.Get("X-Api-Key") != "" || r.header.Get("Authorization") != "" {
			n++
		}
	}
	return n
}

// A base URL whose made-up password holds an unencoded "@" leaves the password's tail where the
// host goes, and the resolver's error names that host: the Detail of a run's or a decision's call
// that got no answer holds no part of the tail, in its ASCII form or in the `xn--` form a tail
// that is not ASCII is dialed by. The fixture's base transport fails the dial of such a host as a
// lookup that found no such host does (fixtureBase), a transport error the call retries once
// after defaultRetryWait on its clock, a fake the row moves once the transport has armed that
// wait. A password holding a "/" ends the authority there, so url.Parse reads its head as the
// port and no call is made: that Detail, or the decision's error, whose text quotes the URL
// whole, holds no part of the password either.
func TestAFailedCallsDetailHoldsNoPartOfTheBasesPassword(t *testing.T) {
	t.Parallel()
	passwordAt := "legion:p" + "@"
	bases := map[string]struct {
		url string
		// dialed is whether the call dials the host the base names, and so retries once.
		dialed bool
	}{
		"an ASCII tail":            {url: "http://" + passwordAt + "madeuptail0123.invalid", dialed: true},
		"a tail that is not ASCII": {url: "http://" + passwordAt + "madeuptail0123\u00f6rd.invalid", dialed: true},
		"a head read as the port":  {url: "http://legion:madeuptail0123/x" + "@endpoint.invalid"},
	}
	// called is what a call ended with: its fault, what the fault says, and its error.
	type called struct {
		fault  Fault
		detail string
		err    error
	}
	// Each call starts on a goroutine of its own, on c, and its outcome comes on the channel.
	run := func(kind Kind) func(*testing.T, string, *clocktest.Fake) <-chan called {
		return func(t *testing.T, base string, c *clocktest.Fake) <-chan called {
			f := newFixture(t, newStandIn(t), kind, 1)
			f.req.Model.Endpoint.BaseURL, f.req.Clock = base, c
			done := make(chan called, 1)
			go func() {
				result, err := Run(context.Background(), f.req)
				done <- called{result.Fault, result.Detail, err}
			}()
			return done
		}
	}
	calls := map[string]func(*testing.T, string, *clocktest.Fake) <-chan called{
		"an anthropic-messages run": run(AnthropicMessages),
		"an openai-responses run":   run(OpenAIResponses),
		"a decision": func(t *testing.T, base string, c *clocktest.Fake) <-chan called {
			req := newDecideFixture(t, newStandIn(t))
			req.Model.Endpoint.BaseURL, req.clock = base, c
			done := make(chan called, 1)
			go func() {
				result, err := Decide(context.Background(), req)
				done <- called{result.Fault, result.Detail, err}
			}()
			return done
		},
	}
	for name, base := range bases {
		for call, made := range calls {
			t.Run(name+"/"+call, func(t *testing.T) {
				t.Parallel()
				fake := clocktest.New(fakeStart)
				done := made(t, base.url, fake)
				if base.dialed {
					fake.AwaitArmedAt(t, "the wait before the retry of the failed dial", fakeStart.Add(defaultRetryWait))
					fake.Advance(defaultRetryWait)
				}
				got := testwait.Receive(t, "the call's outcome", done)
				fault, detail, err := got.fault, got.detail, got.err
				if err == nil && fault != FaultProviderError {
					t.Fatalf("the call ended with fault %q (%s), want %q or an error", fault, detail, FaultProviderError)
				}
				printed := detail
				if err != nil {
					printed += " " + err.Error()
				}
				if lower := strings.ToLower(printed); strings.Contains(lower, "madeuptail") || strings.Contains(lower, "xn--") {
					t.Errorf("the call printed %q, which holds part of the password", printed)
				}
			})
		}
	}
}

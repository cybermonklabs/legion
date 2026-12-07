package agentloop

import (
	"context"
	"net/http"
	"strings"
	"testing"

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

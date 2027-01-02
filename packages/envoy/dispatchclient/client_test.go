package dispatchclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/tools"
)

const issueOperation = `{"patch":{"parameters":[{"name":"target","in":"query"}],"requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Change"}}}}}}`
const issueSchema = `"components":{"schemas":{"Change":{"type":"object","properties":{"text":{"type":"string"}}}}}`
const issuePath = "/api/v2/issues/{key}"

func issueDocument(invocations bool) string {
	return fmt.Sprintf(`{"openapi":"3.1.0","x-dispatch-invocations":%t,"paths":{%q:%s},%s}`, invocations, issuePath, issueOperation, issueSchema)
}

func issueRequest() Request {
	return Request{
		Route: tools.Route{Method: "PATCH", Path: issuePath, Document: tools.Public},
		Path:  map[string]string{"key": "OPS-1"},
		Body: struct {
			Text  string `json:"text"`
			Empty string `json:"empty,omitempty"`
		}{Text: "hello"},
		Key: "change-1",
	}
}

func TestSendDeclaredRequest(t *testing.T) {
	t.Parallel()
	var reads, writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/openapi" {
			reads.Add(1)
			fmt.Fprint(w, issueDocument(true))
			return
		}
		writes.Add(1)
		body, err := io.ReadAll(r.Body)
		if r.Method != "PATCH" || r.URL.EscapedPath() != "/api/v2/issues/ops%2F1%20%3F%23" || r.URL.RawQuery != "target=first&target=x+%2B+y" || err != nil || string(body) != `{"text":"hello"}` {
			t.Errorf("request: %s %s, body %q, error %v", r.Method, r.URL, body, err)
		}
		if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("User-Agent") != "dispatch/3.0 (issue update)" || r.Header.Get("Idempotency-Key") != `"change-1"` || r.Header.Get("Dispatch-Invocation-Id") != "call-1" || r.Header.Get("Dispatch-Invocation-Digest") != strings.Repeat("a", 64) {
			t.Errorf("request headers: %v", r.Header)
		}
		w.Header().Set("X-Reply", "seen")
		fmt.Fprint(w, "{\"key\":\"OPS-1\"}\n")
	}))
	defer server.Close()
	client := New(Options{BaseURL: server.URL, Doer: server.Client(), UserAgent: "dispatch/3.0 (issue update)"})
	request := issueRequest()
	request.Path["key"] = "ops/1 ?#"
	request.Query = url.Values{"target": {"first", "x + y"}, "not-sent": nil}
	request.Invocation = &Invocation{ID: "call-1", Digest: strings.Repeat("a", 64)}
	var decoded struct{ Key string }
	answer, err := client.Send(t.Context(), request, &decoded)
	if err != nil || decoded.Key != "OPS-1" || answer.Status != 200 || string(answer.Body) != "{\"key\":\"OPS-1\"}\n" || answer.Header.Get("X-Reply") != "seen" {
		t.Errorf("answer %+v, decoded %+v, error %v", answer, decoded, err)
	}
	if reads.Load() != 1 || writes.Load() != 1 {
		t.Errorf("document reads %d, writes %d, want one of each", reads.Load(), writes.Load())
	}
}

func TestSendAsksForRecipientsOnlyWhenTheStepDoes(t *testing.T) {
	t.Parallel()
	const recipients = `{"known":true,"items":[{"kind":"session","id":"s-1","state":"delivered"}],"event_ids":[7]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/openapi" {
			fmt.Fprint(w, issueDocument(false))
			return
		}
		if r.Header.Get("Prefer") != dispatchwire.RecipientPreference {
			fmt.Fprint(w, "[{\"key\":\"OPS-1\"}]\n")
			return
		}
		w.Header().Set("Preference-Applied", dispatchwire.RecipientPreference)
		fmt.Fprintf(w, "{\"value\":[{\"key\":\"OPS-1\"}],\"write_recipients\":%s}\n", recipients)
	}))
	defer server.Close()
	client := New(Options{BaseURL: server.URL, Doer: server.Client()})
	for _, asks := range []bool{true, false} {
		request := issueRequest()
		request.Recipients = asks
		var decoded []struct{ Key string }
		answer, err := client.Send(t.Context(), request, &decoded)
		if err != nil || len(decoded) != 1 || decoded[0].Key != "OPS-1" {
			t.Fatalf("recipients asked %t: decoded %+v, error %v, body %q", asks, decoded, err, answer.Body)
		}
		if named := strings.Contains(string(answer.Body), `"write_recipients":`+recipients); named != asks {
			t.Errorf("recipients asked %t: answer body %q names the recipients: %t", asks, answer.Body, named)
		}
	}
}

func TestSendUsesRetry(t *testing.T) {
	t.Parallel()
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/openapi" {
			fmt.Fprint(w, issueDocument(false))
			return
		}
		if writes.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	clock := &retryClock{now: time.Now()}
	ctx, cancel := context.WithDeadline(t.Context(), clock.now.Add(30*time.Second))
	defer cancel()
	client := New(Options{BaseURL: server.URL, Doer: server.Client(), Clock: clock})
	got, err := client.Send(ctx, issueRequest(), nil)
	if err != nil || got.Status != 204 || writes.Load() != 2 || len(clock.pauses) != 1 {
		t.Errorf("answer %d, error %v, writes %d, waits %v", got.Status, err, writes.Load(), clock.pauses)
	}
}

func TestSendProblemAndOutcome(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, body, code string
		status           int
		outcome          Outcome
	}{
		{"problem", `{"type":"https://example.test/problem","title":"Denied","detail":"the supplied flag is forbidden","status":403,"code":"ACCESS_DENIED","hint":"get access","applied":"no"}`, "ACCESS_DENIED", 403, NotApplied},
		{"committed", `{"code":"KEY_COMMITTED","detail":"the write already landed"}`, "KEY_COMMITTED", 409, AnswerLost},
		{"kept", `{"kept":true}`, "KEPT", 202, Applied},
		{"replay without answer", `{"type":"https://example.test/answer-not-kept","title":"Answer Not Kept","status":201,"code":"ANSWER_NOT_KEPT","detail":"the first write answered 201, but its body is gone"}`, "ANSWER_NOT_KEPT", 201, AnswerLost},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v2/openapi" {
					fmt.Fprint(w, issueDocument(false))
					return
				}
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			client := New(Options{BaseURL: server.URL, Doer: server.Client()})
			got, err := client.Send(t.Context(), issueRequest(), nil)
			problem := requireClientError(t, err, test.code, test.outcome, true)
			if got.Status != test.status || string(got.Body) != test.body || problem.Problem.Status != test.status {
				t.Errorf("response %+v, problem %+v", got, problem.Problem)
			}
			if test.name == "problem" && (problem.Problem.Detail != "the supplied flag is forbidden" || problem.Problem.Type != "https://example.test/problem" || problem.Problem.Title != "Denied" || problem.Problem.Hint != "get access") {
				t.Errorf("lost problem fields: %+v", problem.Problem)
			}
		})
	}
}

func TestSendKeepsRefusalBody(t *testing.T) {
	t.Parallel()
	const body = "{\n  \"code\": \"POSSIBLE_DUPLICATE\", \"candidates\": [{\"key\": \"OPS-2\"}]\n}\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	req := issueRequest()
	req.Route.Document = tools.Unlisted
	_, err := New(Options{BaseURL: server.URL, Doer: server.Client()}).Send(t.Context(), req, nil)
	refusal := requireClientError(t, err, "POSSIBLE_DUPLICATE", NotApplied, true)
	if got := string(refusal.Body); got != body {
		t.Errorf("refusal body = %q, want exact server body %q", got, body)
	}
}

func TestModeReadsOnceForEachClient(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/openapi" {
			t.Errorf("mode read used %s", r.URL.Path)
		}
		fmt.Fprint(w, issueDocument(reads.Add(1) == 1))
	}))
	defer server.Close()
	opts := Options{BaseURL: server.URL, Doer: server.Client(), Cache: t.TempDir()}
	first := New(opts)
	for _, test := range []struct {
		client Client
		want   Mode
	}{{first, Invocations}, {first, Invocations}, {New(opts), Keyed}} {
		mode, err := test.client.Mode(t.Context())
		if mode != test.want || err != nil {
			t.Errorf("mode %q, error %v, want %q", mode, err, test.want)
		}
	}
	if reads.Load() != 2 {
		t.Errorf("document reads %d, want two", reads.Load())
	}
}

func TestModeTakesTheDocumentTheRouteCheckReadInTheCall(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		fmt.Fprint(w, issueDocument(true))
	}))
	defer server.Close()
	opts := Options{BaseURL: server.URL, Doer: server.Client(), Cache: t.TempDir()}
	opts.Index = NewIndex(opts)
	c := New(opts)
	route := tools.Route{Method: http.MethodPatch, Path: issuePath, Document: tools.Public}
	if err := opts.Index.Check(t.Context(), route, []string{"target"}, []string{"text"}); err != nil {
		t.Fatal(err)
	}
	mode, err := c.Mode(t.Context())
	if mode != Invocations || err != nil || reads.Load() != 1 {
		t.Fatalf("mode %q, error %v, document reads %d, want invocations from the one read of the route check", mode, err, reads.Load())
	}
}

func TestRawRefreshesOnlyDefinitiveBrokerRefusal(t *testing.T) {
	t.Parallel()
	body := []byte{0, 1, 255, '\n'}
	for _, test := range []struct {
		name, code string
		status     int
		refresh    bool
	}{
		{"inactive token", "BROKER_TOKEN_NOT_ACTIVE", 401, true},
		{"another refusal", "AUTH_REQUIRED", 401, false},
		{"retryable status", "SERVICE_UNAVAILABLE", 503, false},
		{"command absent", "NO_ROUTE", 404, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var attempts, handled atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := attempts.Add(1)
				got, err := io.ReadAll(r.Body)
				if err != nil || !bytes.Equal(got, body) || r.URL.RequestURI() != "/api/v2/new?x=%2B" || r.Method != http.MethodPost {
					t.Errorf("raw request %s %s, body %v, error %v", r.Method, r.URL, got, err)
				}
				if r.Header.Get("Content-Type") != "application/octet-stream" || r.Header.Get("Idempotency-Key") != `"chosen"` || r.Header.Get("Dispatch-Invocation-Id") != "" || r.Header.Get("Dispatch-Invocation-Digest") != "" {
					t.Errorf("raw headers %v", r.Header)
				}
				if attempt == 1 {
					if r.Header.Get("Authorization") != "Bearer initial" {
						t.Error("first exchange used the wrong credential")
					}
					w.Header().Set("Content-Type", "application/problem+json")
					w.WriteHeader(test.status)
					fmt.Fprintf(w, `{"code":%q}`, test.code)
					return
				}
				if r.Header.Get("Authorization") != "Bearer renewed" {
					t.Error("second exchange did not refresh its credential")
				}
				handled.Add(1)
				fmt.Fprint(w, "raw result")
			}))
			defer server.Close()
			var refreshes int
			client := New(Options{BaseURL: server.URL, Doer: withBearer(server.Client(), "initial"), RefreshDoer: func(context.Context) (Doer, error) {
				refreshes++
				return withBearer(server.Client(), "renewed"), nil
			}})
			header := http.Header{"Content-Type": {"application/octet-stream"}, "Idempotency-Key": {`"chosen"`}, "Dispatch-Invocation-Id": {"ignored"}, "Dispatch-Invocation-Digest": {"ignored"}}
			answer, err := client.Raw(t.Context(), "POST", "/api/v2/new?x=%2B", header, body)
			if test.refresh {
				if err != nil || string(answer.Body) != "raw result" || attempts.Load() != 2 || handled.Load() != 1 || refreshes != 1 {
					t.Errorf("raw answer %q, error %v, attempts %d, handler calls %d, refreshes %d", answer.Body, err, attempts.Load(), handled.Load(), refreshes)
				}
			} else if err == nil || answer.Status != test.status || attempts.Load() != 1 || handled.Load() != 0 || refreshes != 0 {
				t.Errorf("raw status %d, error %v, attempts %d, handler calls %d, refreshes %d", answer.Status, err, attempts.Load(), handled.Load(), refreshes)
			}
		})
	}
}

func TestRawRejectsAnotherAuthority(t *testing.T) {
	t.Parallel()
	var exchanges atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
	}))
	defer server.Close()
	client := New(Options{BaseURL: server.URL, Doer: server.Client()})
	_, err := client.Raw(t.Context(), http.MethodPost, "//"+strings.TrimPrefix(server.URL, "http://")+"/elsewhere", nil, nil)
	requireClientError(t, err, "INVALID_REQUEST", NotApplied, false)
	if exchanges.Load() != 0 {
		t.Errorf("invalid path reached the server %d times", exchanges.Load())
	}
}

func TestInvocationBinding(t *testing.T) {
	t.Parallel()
	type writeKey struct{ invocation, stepKey string }
	var mu sync.Mutex
	digests := make(map[string]string)
	applied := make(map[writeKey]int)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/openapi" {
			fmt.Fprint(w, issueDocument(true))
			return
		}
		mu.Lock()
		defer mu.Unlock()
		id := r.Header.Get("Dispatch-Invocation-Id")
		digest := r.Header.Get("Dispatch-Invocation-Digest")
		if prior, exists := digests[id]; exists && prior != digest {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"code":"KEY_REUSED","detail":"changed invocation inputs"}`)
			return
		}
		digests[id] = digest
		applied[writeKey{id, r.Header.Get("Idempotency-Key")}]++
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client := New(Options{BaseURL: server.URL, Doer: server.Client()})
	send := func(id, step string, file []byte) error {
		t.Helper()
		req := issueRequest()
		digest, err := Digest("issue update", map[string]any{"file": file, "issue": "OPS-1"})
		if err != nil {
			t.Fatal(err)
		}
		req.Invocation = &Invocation{ID: id, Digest: digest}
		req.Key = StepKey(id, step)
		_, err = client.Send(t.Context(), req, nil)
		return err
	}
	for _, id := range []string{"first", "second"} {
		if err := send(id, "update", []byte{255}); err != nil {
			t.Fatal(err)
		}
	}
	err := send("first", "status", []byte{254})
	requireClientError(t, err, "KEY_REUSED", Conflict, true)
	mu.Lock()
	defer mu.Unlock()
	if len(applied) != 2 || len(digests) != 2 || digests["first"] != digests["second"] || len(digests["first"]) != 64 {
		t.Errorf("applied %v; invocation digests %v", applied, digests)
	}
	if StepKey("first", "update") == StepKey("first", "status") || StepKey("first", "update") == StepKey("second", "update") {
		t.Error("different invocation and step pairs received the same key")
	}
}

func requireClientError(t *testing.T, err error, code string, outcome Outcome, sent bool) *Error {
	t.Helper()
	var problem *Error
	if !errors.As(err, &problem) || problem.Problem.Code != code || problem.Outcome != outcome || problem.Sent != sent {
		t.Fatalf("error %#v, want code %s outcome %s sent %t", err, code, outcome, sent)
	}
	return problem
}

type doFunc func(*http.Request) (*http.Response, error)

func (f doFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func withBearer(doer Doer, token string) Doer {
	return doFunc(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("Authorization", "Bearer "+token)
		return doer.Do(r)
	})
}

func TestErrorMembersAreTheRefusalMembersBeyondTheProblem(t *testing.T) {
	t.Parallel()
	refusal := &Error{Body: []byte(`{"type":"urn:example","title":"Conflict","status":409,"detail":"possible duplicate of DSP-9",` +
		`"code":"POSSIBLE_DUPLICATE","error":"possible duplicate of DSP-9","hint":"Read it.","applied":"no","problems":["p"],` +
		`"steps":[],"candidates":[{"key":"DSP-9"},{"key":"DSP-12"}],"retryable":false}`)}
	got := map[string]string{}
	for name, value := range refusal.Members() {
		got[name] = string(value)
	}
	if want := map[string]string{"candidates": `[{"key":"DSP-9"},{"key":"DSP-12"}]`, "retryable": "false"}; !maps.Equal(got, want) {
		t.Errorf("refusal members = %v, want %v", got, want)
	}
	for _, body := range []string{"", "<html>busy</html>", `["candidates"]`, `{"code":"BUSY","error":"busy"}`} {
		if members := (&Error{Body: []byte(body)}).Members(); members != nil {
			t.Errorf("members of %q = %v, want none", body, members)
		}
	}
}

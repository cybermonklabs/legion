package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/clock"
)

func requireAgentCode(t *testing.T, err error, code string) {
	t.Helper()
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) || refusal.Code != code {
		t.Fatalf("agent call = %v, want %s", err, code)
	}
}

func TestAgentSocketHandsOffCreatedRun(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	const rawPath = "/people/fixture-only-identity"
	const rawBlock = "fixture-only-selection"
	created := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{
		Words: "What changed?", Context: &goingContextInput{Path: rawPath, Block: rawBlock},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create run with raw context = %d %s", created.Code, created.Body)
	}
	id := decodeBody[struct{ ID string }](t, created).ID
	ctx := t.Context()
	var path, block string
	if err := db.Pool.QueryRow(ctx, `select context->>'path', context->>'block' from going_runs where id = $1`, id).Scan(&path, &block); err != nil || path != rawPath || block != rawBlock {
		t.Fatalf("claim fixture did not persist both context markers: path=%q block=%q err=%v", path, block, err)
	}
	for _, secret := range [][]byte{nil, make([]byte, agentwire.SecretSize)} {
		stranger := agentwire.Client{Path: listener.Path(), Secret: secret}
		_, err := stranger.Claim(ctx, agentwire.ClaimRequest{Instance: "stranger"})
		requireAgentCode(t, err, agentwire.CodeUnauthorized)
	}
	if _, err := client.Hello(ctx, agentwire.HelloRequest{Instance: "s6-test"}); err != nil {
		t.Fatal(err)
	}
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-test"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
	}
	if len(claim.Run.Context) != 0 {
		t.Fatalf("claim exposed unresolved context: %s", claim.Run.Context)
	}
	req := agentwire.StepRequest{Run: id, LeaseToken: uuid.NewString(), Step: 1, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: "first step"}
	_, err = client.Step(ctx, req)
	requireAgentCode(t, err, agentwire.CodeStaleLease)
	req.LeaseToken = claim.Run.LeaseToken
	if _, err := client.Step(ctx, req); err != nil {
		t.Fatal(err)
	}
	var note string
	if err := db.Pool.QueryRow(ctx, `select note from going_run_steps where run_id = $1 and step = 1`, id).Scan(&note); err != nil || note != "first step" {
		t.Fatalf("read saved step = %q, %v", note, err)
	}
	res := dispatchRequest(t, mux, http.MethodPut, commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "alice")
	if res.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", res.Code, res.Body)
	}
	req.Step++
	_, err = client.Step(ctx, req)
	requireAgentCode(t, err, agentwire.CodeStaleLease)
}

func TestAgentDecisionRefusesInvalidGrantAndLease(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	id := startCommandBarRun(t, mux, "alice")
	foreign := startCommandBarRun(t, mux, "bob")
	var replace atomic.Bool
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer dispatch-test-key" {
			t.Errorf("provider request path or authorization is wrong")
		}
		if replace.Load() {
			if _, err := db.Pool.Exec(r.Context(), `update going_runs set lease_token = gen_random_uuid() where id = $1`, id); err != nil {
				t.Errorf("replace the live lease: %v", err)
			}
		}
		_, _ = w.Write([]byte(`{"model":"jev-test","answers":{"answer":{"type":"noul","noul":0.9}},"usage":{"input_tokens":12,"output_tokens":1}}`))
	}))
	t.Cleanup(provider.Close)
	served.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}}
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	ctx := t.Context()
	lease, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-test"})
	if err != nil || lease.Run == nil || lease.Run.ID != id {
		t.Fatalf("claim = %+v, %v", lease.Run, err)
	}
	req := agentwire.CallRequest{Run: id, LeaseToken: lease.Run.LeaseToken, Kind: agentwire.KindDecision,
		Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
			Questions: map[string]agentloop.Question{"answer": {Type: "noul", Instructions: "Does it match?"}}}}
	answer, err := client.Call(ctx, req)
	if err != nil || answer.Decision == nil || answer.Decision.Answers["answer"].Noul != 0.9 {
		t.Fatalf("valid call = %+v, %v", answer, err)
	}
	foreignReq := req
	foreignReq.Run = foreign
	_, err = client.Call(ctx, foreignReq)
	requireAgentCode(t, err, agentwire.CodeStaleLease)
	if _, err := db.Pool.Exec(ctx, `update going_run_grants set login = 'bob' where run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	_, err = client.Call(ctx, req)
	requireAgentCode(t, err, agentwire.CodeGrantEnded)
	if _, err := db.Pool.Exec(ctx, `delete from going_run_grants where run_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	_, err = client.Call(ctx, req)
	requireAgentCode(t, err, agentwire.CodeGrantEnded)
	if _, err := db.Pool.Exec(ctx, `insert into going_run_grants (run_id, kind, login) values ($1, 'header', 'alice')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	_, err = client.Call(ctx, req)
	requireAgentCode(t, err, agentwire.CodeStaleLease)
	if got := calls.Load(); got != 1 {
		t.Fatalf("provider received %d calls; only the valid call may reach it", got)
	}
	// The provider can answer while a different process takes the lease. This update sends
	// no wake, so only the post-provider check can prevent the answer from crossing the socket.
	if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() + interval '20 seconds' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	replace.Store(true)
	late, err := client.Call(ctx, req)
	requireAgentCode(t, err, agentwire.CodeStaleLease)
	if got := calls.Load(); got != 2 || late.Decision != nil {
		t.Fatalf("late decision = %+v; total provider calls = %d, want two requests and no late answer", late.Decision, got)
	}
}

func TestAgentDecisionStopsInFlight(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	entered, canceled := make(chan struct{}), make(chan struct{})
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("provider request: %v", err)
		}
		close(entered)
		<-r.Context().Done()
		close(canceled)
	}))
	t.Cleanup(provider.Close)
	served.deps.Decider = &Decider{timeout: 30 * time.Second, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}}
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	id := startCommandBarRun(t, mux, "alice")
	ctx, done := context.WithTimeout(t.Context(), 5*time.Second)
	defer done()
	lease, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-stop"})
	if err != nil || lease.Run == nil || lease.Run.ID != id {
		t.Fatalf("claim = %+v, %v", lease.Run, err)
	}
	answered := make(chan error, 1)
	go func() {
		_, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: lease.Run.LeaseToken, Kind: agentwire.KindDecision,
			Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
				Questions: map[string]agentloop.Question{"answer": {Type: "noul", Instructions: "Does it match?"}}}})
		answered <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("provider did not see the valid call")
	}
	res := dispatchRequest(t, mux, http.MethodPut, commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "alice")
	stopped, stopWait := context.WithTimeout(ctx, time.Second)
	defer stopWait()
	if res.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", res.Code, res.Body)
	}
	select {
	case err := <-answered:
		requireAgentCode(t, err, agentwire.CodeStaleLease)
	case <-stopped.Done():
		t.Fatal("the stopped decision did not answer")
	}
	select {
	case <-canceled:
	case <-stopped.Done():
		t.Fatal("the provider did not observe cancellation")
	}
	var steps int
	if err := db.Pool.QueryRow(ctx, `select count(*) from going_run_steps where run_id = $1`, id).Scan(&steps); err != nil || steps != 0 {
		t.Fatalf("stopped decision left %d steps: %v", steps, err)
	}
}

func TestAgentSocketRecoversRoutePanicAndLinksOnlyReadIssues(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	read := createTestIssue(t, mux, "LINK", "Inspect the ferry manifest")
	unread := createProjectIssue(t, mux, "LINK", "Rotate database credentials", "")
	under := served.agentReads
	served.agentReads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/limits" {
			panic("test route panic")
		}
		under.ServeHTTP(w, r)
	})
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	ctx := t.Context()
	id := startCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-links"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v", claim.Run, err)
	}
	call := agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: "dispatch_limits"}
	_, err = client.Call(ctx, call)
	requireAgentCode(t, err, agentwire.CodeCallPanicked)
	call.Tool = "dispatch_whoami"
	answer, err := client.Call(ctx, call)
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), "alice") {
		t.Fatalf("read after panic = %d %s, %v", answer.Status, answer.Body, err)
	}
	call.Tool, call.Arguments = "read_progress", json.RawMessage(`{"issue":"`+read+`"}`)
	answer, err = client.Call(ctx, call)
	if err != nil || answer.Status != http.StatusOK || !strings.Contains(string(answer.Body), read) {
		t.Fatalf("issue read = %d %s, %v", answer.Status, answer.Body, err)
	}
	toolResult, _ := json.Marshal(map[string]string{"result": string(answer.Body)})
	step := agentwire.StepRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Kind: agentwire.StepTool, Body: toolResult}
	if _, err := client.Step(ctx, step); err != nil {
		t.Fatal(err)
	}
	reply, _ := json.Marshal(map[string]string{"text": read + " was returned; " + unread + " was not; UTF-8 is not an issue."})
	step.Step, step.Kind, step.Body = 2, agentwire.StepModel, json.RawMessage(`{}`)
	step.Frames = []agentwire.Frame{{Name: "reply", Data: reply}}
	if _, err := client.Step(ctx, step); err != nil {
		t.Fatal(err)
	}
	var text string
	want := "[" + read + "](dispatch://" + read + ") was returned; " + unread + " was not; UTF-8 is not an issue."
	if err := db.Pool.QueryRow(ctx, `select data->>'text' from going_run_events where run_id = $1 and name = 'reply'`, id).Scan(&text); err != nil || text != want {
		t.Fatalf("stored reply = %q, %v; want %q", text, err, want)
	}
}

func TestAgentSocketFramesRenewEndAndBlock(t *testing.T) {
	t.Parallel()
	mux, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	ctx, done := context.WithTimeout(t.Context(), 8*time.Second)
	defer done()
	id := startCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-frames"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v", claim.Run, err)
	}
	token := claim.Run.LeaseToken
	frames, err := client.Frames(ctx, agentwire.FramesRequest{Run: id, LeaseToken: token,
		Frames: []agentwire.Frame{{Name: "call", Data: json.RawMessage(`{"step":1}`)}}})
	if err != nil || frames.Sequence != 1 {
		t.Fatalf("frames = %+v, %v", frames, err)
	}
	step, err := client.Step(ctx, agentwire.StepRequest{Run: id, LeaseToken: token, Kind: agentwire.StepTool, Step: 1,
		Body: json.RawMessage(`{"call":{"tool":"dispatch_priorities"},"result":"step 1, call 1: status 200\n[{\"priority\":1},{\"priority\":2}]"}`)})
	if err != nil || step.Sequence != 1 {
		t.Fatalf("step = %+v, %v", step, err)
	}
	block, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: token, Kind: agentwire.KindBlock,
		Block: json.RawMessage(`{"kind":"metric","title":"Issues","steps":[{"step":1,"call":1}],"chain":[{"op":"count"}],"field":"count"}`)})
	if err != nil || block.Status != http.StatusOK || !strings.Contains(string(block.Body), `"count":2`) {
		t.Fatalf("block = %d %s, %v", block.Status, block.Body, err)
	}
	for _, kind := range []string{agentwire.KindGitHub, agentwire.KindWeb, agentwire.KindPlan, agentwire.KindReview, agentwire.KindLine} {
		_, err := client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: token, Kind: kind})
		requireAgentCode(t, err, agentwire.CodeBadRequest)
	}
	stopped := startCommandBarRun(t, mux, "bob")
	other, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-frames"})
	if err != nil || other.Run == nil || other.Run.ID != stopped {
		t.Fatalf("claim run to stop = %+v, %v", other.Run, err)
	}
	res := dispatchRequest(t, mux, http.MethodPut, commandBarRuns+"/"+stopped+"/state", map[string]string{"state": "stopped"}, "bob")
	if res.Code != http.StatusOK {
		t.Fatalf("stop = %d %s", res.Code, res.Body)
	}
	renew, err := client.Renew(ctx, agentwire.RenewRequest{Instance: "s6-frames", Leases: []agentwire.Lease{
		{Run: id, LeaseToken: token}, {Run: stopped, LeaseToken: other.Run.LeaseToken},
	}})
	if err != nil || len(renew.Renewed) != 1 || renew.Renewed[0].Run != id ||
		len(renew.Stopped) != 1 || renew.Stopped[0] != stopped {
		t.Fatalf("renew = %+v, %v", renew, err)
	}
	if err := client.End(ctx, agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	res = dispatchRequest(t, mux, http.MethodGet, commandBarRuns+"/"+id, nil, "alice")
	if res.Code != http.StatusOK || decodeBody[struct{ State string }](t, res).State != "done" {
		t.Fatalf("finished run = %d %s", res.Code, res.Body)
	}
}

func TestAgentDecisionChargesOneCallPerBatch(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var batch struct {
			Questions map[string]agentloop.Question `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch.Questions) != 2 {
			t.Errorf("provider received %d questions: %v", len(batch.Questions), err)
		}
		calls.Add(1)
		_, _ = w.Write([]byte(`{"model":"jev-test","answers":{"a":{"type":"noul","noul":0.9},"b":{"type":"noul","noul":0.8}},"usage":{"input_tokens":12,"output_tokens":2}}`))
	}))
	t.Cleanup(provider.Close)
	served.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}}
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	created := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, map[string]string{"words": "What changed?", "level": "fast"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create Fast run = %d %s", created.Code, created.Body)
	}
	id := decodeBody[struct{ ID string }](t, created).ID
	ctx := t.Context()
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "s6-budget"})
	if err != nil || claim.Run == nil || claim.Run.ID != id || claim.Run.CallLimit != 6 || claim.Run.BudgetUsed.Calls != 0 {
		t.Fatalf("claim = %+v, %v; want a new Fast run with six calls", claim.Run, err)
	}
	token := claim.Run.LeaseToken
	req := agentwire.CallRequest{Run: id, LeaseToken: token, Kind: agentwire.KindDecision,
		Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
			Questions: map[string]agentloop.Question{"a": {Type: "noul"}, "b": {Type: "noul"}}}}
	for i := 1; i <= 6; i++ {
		answer, err := client.Call(ctx, req)
		if err != nil || answer.Decision == nil || len(answer.Decision.Answers) != 2 || answer.Decision.CallsUsed != i {
			t.Fatalf("call %d = %+v, %v", i, answer, err)
		}
	}
	_, err = client.Call(ctx, req)
	requireAgentCode(t, err, agentwire.CodeCallBudget)
	if got := calls.Load(); got != 6 {
		t.Fatalf("provider calls = %d, want six", got)
	}
	if err := client.End(ctx, agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	var spent int
	if err := db.Pool.QueryRow(ctx, `select (budget_used->>'calls')::int from going_runs where id = $1`, id).Scan(&spent); err != nil || spent != 6 {
		t.Fatalf("persisted calls = %d, %v; want six, not double counted at End", spent, err)
	}
}

func TestAgentSocketDiscardsBufferedReadAfterAuthorityLoss(t *testing.T) {
	for _, tc := range []struct{ kind, loss string }{
		{agentwire.KindRoute, "stop"}, {agentwire.KindRoute, "revoke"},
		{agentwire.KindBlock, "stop"}, {agentwire.KindBlock, "revoke"},
	} {
		t.Run(tc.kind+"/"+tc.loss, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			entered, released := make(chan struct{}), make(chan struct{})
			served.agentReads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				<-released
				_, _ = w.Write([]byte(`{"title":"undisclosed fixture"}`))
			})
			listener, err := served.listenAgentAtItsDirectory("")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			t.Cleanup(func() { close(released) })
			ctx, done := context.WithTimeout(t.Context(), 10*time.Second)
			defer done()
			id := startCommandBarRun(t, mux, "alice")
			client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
			claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "buffered-read"})
			if err != nil || claim.Run == nil {
				t.Fatalf("claim = %+v, %v", claim, err)
			}
			req := agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Kind: tc.kind, Tool: "dispatch_priorities"}
			if tc.kind == agentwire.KindBlock {
				if _, err := client.Step(ctx, agentwire.StepRequest{Run: id, LeaseToken: claim.Run.LeaseToken,
					Step: 1, Kind: agentwire.StepTool,
					Body: json.RawMessage(`{"call":{"tool":"dispatch_priorities"},"result":"step 1, call 1: status 200\n[]"}`),
				}); err != nil {
					t.Fatal(err)
				}
				req.Block = json.RawMessage(`{"kind":"metric","title":"Issues","steps":[{"step":1,"call":1}],"chain":[{"op":"count"}],"field":"count"}`)
			}
			result := make(chan error, 1)
			go func() {
				_, err := client.Call(ctx, req)
				result <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("route did not start")
			}
			code := agentwire.CodeStaleLease
			switch tc.loss {
			case "stop":
				if res := dispatchRequest(t, mux, http.MethodPut, commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "alice"); res.Code != http.StatusOK {
					t.Fatalf("stop = %d %s", res.Code, res.Body)
				}
			case "revoke":
				code = agentwire.CodeGrantEnded
				if _, err := db.Pool.Exec(ctx, `delete from going_run_grants where run_id = $1`, id); err != nil {
					t.Fatal(err)
				}
			}
			released <- struct{}{}
			requireAgentCode(t, <-result, code)
		})
	}
}

func TestAgentDecisionRechecksAuthorityOnEveryProviderAttempt(t *testing.T) {
	for _, revokeAt := range []string{"credential-read", "retry"} {
		t.Run(revokeAt, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			id := startCommandBarRun(t, mux, "alice")
			revoke := func(ctx context.Context) error {
				_, err := db.Pool.Exec(ctx, `delete from going_run_grants where run_id = $1`, id)
				return err
			}
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 && revokeAt == "retry" {
					if err := revoke(r.Context()); err != nil {
						t.Errorf("revoke during provider retry: %v", err)
					}
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				_, _ = w.Write([]byte(`{"model":"jev-test","answers":{"fixture":{"type":"noul","noul":0.9}},"usage":{"input_tokens":1,"output_tokens":1}}`))
			}))
			t.Cleanup(provider.Close)
			served.deps.Decider = &Decider{timeout: 5 * time.Second, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
				Kind: agentloop.SystemOne, BaseURL: provider.URL, Token: func(ctx context.Context) (string, error) {
					if revokeAt == "credential-read" {
						return "fixture", revoke(ctx)
					}
					return "fixture", nil
				},
			}}}
			listener, err := served.listenAgentAtItsDirectory("")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			ctx, done := context.WithTimeout(t.Context(), 10*time.Second)
			defer done()
			client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
			claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "provider-attempt"})
			if err != nil || claim.Run == nil {
				t.Fatalf("claim = %+v, %v", claim, err)
			}
			_, err = client.Call(ctx, agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindDecision,
				Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"fixture"`),
					Questions: map[string]agentloop.Question{"fixture": {Type: "noul"}}}})
			requireAgentCode(t, err, agentwire.CodeGrantEnded)
			var want int32
			if revokeAt == "retry" {
				want = 1
			}
			if got := calls.Load(); got != want {
				t.Fatalf("provider received %d attempts, want %d before authority ended", got, want)
			}
		})
	}
}

func TestAgentSocketRechecksSavedEvidenceAndBoundsInlineBodies(t *testing.T) {
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	var visible atomic.Bool
	visible.Store(true)
	served.agentReads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/projects/DEMO/issues" {
			http.NotFound(w, r)
			return
		}
		if !visible.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	ctx, done := context.WithTimeout(t.Context(), 15*time.Second)
	defer done()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	run := startCommandBarRun(t, mux, "alice")
	claim := func(instance string) (*agentwire.ClaimedRun, error) {
		got, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
		return got.Run, err
	}
	held, err := claim("first")
	if err != nil || held == nil || held.ID != run {
		t.Fatalf("claim = %+v, %v", held, err)
	}
	read, err := client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: held.LeaseToken, Kind: agentwire.KindRoute,
		Tool: "read_progress", Arguments: json.RawMessage(`{"project":"DEMO"}`)})
	if err != nil || read.Status != http.StatusOK || string(read.Body) != "[]" {
		t.Fatalf("read = %+v, %v", read, err)
	}
	save := func(number int, padding string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"call":   map[string]any{"tool": "read_progress", "arguments": map[string]string{"project": "DEMO"}},
			"result": "step 1, call 1: status 200\n" + string(read.Body), "padding": padding,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: held.LeaseToken,
			Step: number, Kind: agentwire.StepTool, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	save(1, "")
	block := func(steps string) (agentwire.CallAnswer, error) {
		return client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: held.LeaseToken, Kind: agentwire.KindBlock,
			Block: json.RawMessage(`{"kind":"metric","title":"Issues","steps":` + steps +
				`,"chain":[{"op":"count"}],"field":"count"}`)})
	}
	single := `[{"step":1,"call":1}]`
	answer, err := block(single)
	if err != nil || !strings.Contains(string(answer.Body), `"count":0`) {
		t.Fatalf("authorized zero-row block = %+v, %v", answer, err)
	}
	expire := func() {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	held, err = claim("authorized-takeover")
	if err != nil || held == nil || len(held.History) != 1 || len(held.History[0].Body) == 0 {
		t.Fatalf("authorized takeover failed to retain replay history: %+v %v", held, err)
	}
	visible.Store(false)
	_, err = block(single)
	requireAgentCode(t, err, agentwire.CodeCallRefused)
	expire()
	rejected, err := claim("inaccessible-takeover")
	requireAgentCode(t, err, agentwire.CodeCallRefused)
	if rejected != nil {
		t.Fatal("inaccessible takeover returned history")
	}
	visible.Store(true)
	expire()
	held, err = claim("restored-takeover")
	if err != nil || held == nil {
		t.Fatalf("restored takeover = %+v %v", held, err)
	}
	save(2, strings.Repeat("a", 600<<10))
	save(3, strings.Repeat("b", 600<<10))
	_, err = block(`[{"step":2,"call":1},{"step":3,"call":1}]`)
	requireAgentCode(t, err, agentwire.CodeBlockRefused)
	if !strings.Contains(err.Error(), "saved step bodies and whole answers use") {
		t.Fatalf("block did not refuse before reading oversized payloads: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from going_run_grants where run_id = $1`, run); err != nil {
		t.Fatal(err)
	}
	expire()
	rejected, err = claim("revoked-takeover")
	requireAgentCode(t, err, agentwire.CodeGrantEnded)
	if rejected != nil {
		t.Fatal("revoked takeover returned history")
	}
}

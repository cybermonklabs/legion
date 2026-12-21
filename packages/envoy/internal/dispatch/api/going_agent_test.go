package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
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
	if err != nil || answer.Decision == nil {
		t.Fatalf("valid call = %+v, %v", answer, err)
	}
	if got := answer.Decision.Answers["answer"].Noul; got == nil || *got != 0.9 {
		t.Fatalf("valid call must carry probability 0.9: %+v", answer.Decision)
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

func TestAgentDecisionPreservesExplicitZero(t *testing.T) {
	t.Parallel()
	mux, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var input struct {
			Model     string                        `json:"model"`
			State     string                        `json:"state"`
			Questions map[string]agentloop.Question `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Model != "jev-test" ||
			r.Method != http.MethodPost || r.URL.Path != "/v1/systemone" || r.Header.Get("Authorization") != "Bearer dispatch-test-key" {
			t.Errorf("unexpected decision provider request: method=%s path=%s model=%q decode=%v", r.Method, r.URL.Path, input.Model, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var answers string
		switch input.State {
		case "present":
			if len(input.Questions) != 3 || input.Questions["zero"].Type != "noul" ||
				input.Questions["positive"].Type != "noul" || input.Questions["choice"].Type != "choice" {
				t.Error("provider did not receive the three typed questions")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			answers = `{"zero":{"type":"noul","noul":0},"positive":{"type":"noul","noul":0.9},` +
				`"choice":{"type":"choice","choice":"first","confidence":0.8,"probabilities":{"first":0.8,"second":0.2}}}`
		case "missing", "null":
			if len(input.Questions) != 1 || input.Questions["answer"].Type != "noul" {
				t.Error("provider did not receive the malformed case's Noul question")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			answers = `{"answer":{"type":"noul"}}`
			if input.State == "null" {
				answers = `{"answer":{"type":"noul","noul":null}}`
			}
		default:
			t.Errorf("unexpected decision fixture %q", input.State)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"model":"jev-test","answers":%s,"usage":{"input_tokens":12,"output_tokens":3}}`, answers)
	}))
	t.Cleanup(provider.Close)
	served.deps.Decider = &Decider{timeout: 5 * time.Second, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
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
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "j1-decision-wire"})
	if err != nil || claim.Run == nil || claim.Run.ID != id || claim.Run.LeaseToken == "" || !claim.Run.Decider {
		t.Fatalf("claim = %+v, %v; want run %s with a decision lease", claim.Run, err, id)
	}
	req := agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindDecision,
		Decision: &agentwire.DecisionRequest{State: json.RawMessage(`"present"`), Questions: map[string]agentloop.Question{
			"zero":     {Type: "noul", Instructions: "Is the fixture empty?"},
			"positive": {Type: "noul", Instructions: "Does the fixture match?"},
			"choice":   {Type: "choice", Criteria: json.RawMessage(`{"first":"The first choice","second":"The second choice"}`)},
		}}}

	// Read the server's bytes directly, without relying on agentloop.Decision or Client.Call
	// to distinguish an omitted probability from an explicit zero.
	var raw struct {
		Status   int `json:"status"`
		Decision *struct {
			CallsUsed int    `json:"calls_used"`
			Fault     string `json:"fault"`
			Answers   map[string]struct {
				Type   string   `json:"type"`
				Choice string   `json:"choice"`
				Noul   *float64 `json:"noul"`
			} `json:"answers"`
		} `json:"decision"`
	}
	body := rawAgentDecision(t, ctx, client, req)
	if err := json.Unmarshal(body, &raw); err != nil || raw.Status != http.StatusOK || raw.Decision == nil ||
		raw.Decision.CallsUsed != 1 || raw.Decision.Fault != "" || len(raw.Decision.Answers) != 3 {
		t.Fatalf("raw decision = %s; decode = %v", body, err)
	}
	probabilities := []struct {
		name string
		want float64
	}{{"zero", 0}, {"positive", 0.9}}
	for _, p := range probabilities {
		t.Run("raw/"+p.name, func(t *testing.T) {
			got := raw.Decision.Answers[p.name]
			if got.Type != "noul" {
				t.Fatalf("raw decision type for %s = %q, want noul", p.name, got.Type)
			}
			if got.Noul == nil {
				t.Fatalf("raw decision omitted probability for %s", p.name)
			}
			if *got.Noul != p.want {
				t.Fatalf("raw decision probability for %s = %g, want %g", p.name, *got.Noul, p.want)
			}
		})
	}
	t.Run("raw/choice", func(t *testing.T) {
		if got := raw.Decision.Answers["choice"]; got.Type != "choice" || got.Choice != "first" || got.Noul != nil {
			t.Fatalf("raw choice = %+v, want first with no Noul probability", got)
		}
	})
	t.Run("client", func(t *testing.T) {
		answer, err := client.Call(ctx, req)
		if err != nil || answer.Status != http.StatusOK || answer.Decision == nil ||
			answer.Decision.CallsUsed != 2 || answer.Decision.Fault != "" || len(answer.Decision.Answers) != 3 {
			t.Fatalf("client decision = %+v, %v", answer, err)
		}
		for _, p := range probabilities {
			got := answer.Decision.Answers[p.name]
			if got.Type != "noul" || got.Noul == nil {
				t.Fatalf("client decision did not carry a Noul probability for %s: %+v", p.name, got)
			}
			if *got.Noul != p.want {
				t.Fatalf("client decision probability for %s = %g, want %g", p.name, *got.Noul, p.want)
			}
		}
		if got := answer.Decision.Answers["choice"]; got.Type != "choice" || got.Choice != "first" || got.Noul != nil {
			t.Fatalf("client choice = %+v, want first with no Noul probability", got)
		}
	})
	for i, state := range []string{"missing", "null"} {
		t.Run(state, func(t *testing.T) {
			malformed := req
			malformed.Decision = &agentwire.DecisionRequest{State: json.RawMessage(`"` + state + `"`),
				Questions: map[string]agentloop.Question{"answer": {Type: "noul", Instructions: "Does it match?"}}}
			answer, err := client.Call(ctx, malformed)
			if err != nil || answer.Status != http.StatusOK || answer.Decision == nil || answer.Decision.CallsUsed != i+3 {
				t.Fatalf("client decision = %+v, %v; want decision after call %d", answer, err, i+3)
			}
			if fault, count := answer.Decision.Fault, len(answer.Decision.Answers); fault != agentloop.FaultMalformed || count != 0 {
				t.Fatalf("%s provider probability: fault=%q answers=%d; want malformed and no answers", state, fault, count)
			}
		})
	}
	if got := calls.Load(); got != 4 {
		t.Fatalf("provider calls = %d, want one for each of four batches", got)
	}
}

func rawAgentDecision(t *testing.T, ctx context.Context, client agentwire.Client, req agentwire.CallRequest) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	const call = agentwire.CallCall
	frame, err := json.Marshal(agentwire.Request{Version: agentwire.Version, Secret: client.Secret, Call: call, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", client.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	if err := agentwire.WriteFrame(conn, frame, agentwire.RequestLimit(call)); err != nil {
		t.Fatal(err)
	}
	payload, err := agentwire.ReadFrame(conn, agentwire.AnswerLimit(call))
	if err != nil {
		t.Fatal(err)
	}
	var reply agentwire.Answer
	if err := json.Unmarshal(payload, &reply); err != nil || reply.Error != nil {
		t.Fatalf("decision socket envelope = %s; decode = %v", payload, err)
	}
	return reply.Body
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
	for _, tc := range []struct{ kind, loss, op string }{
		{agentwire.KindRoute, "stop", ""}, {agentwire.KindRoute, "revoke", ""},
		{agentwire.KindBlock, "stop", "count"}, {agentwire.KindBlock, "revoke", "count"},
		{agentwire.KindBlock, "revoke", "sum"}, {agentwire.KindBlock, "authorized", "sum"},
	} {
		name := tc.kind + "/" + tc.loss
		if tc.op == "sum" {
			name += "/refusal"
		}
		t.Run(name, func(t *testing.T) {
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
					Body: json.RawMessage(`{"call":{"tool":"dispatch_priorities"},"result":"step 1, call 1: status 200\n[{\"title\":\"undisclosed fixture\"}]"}`),
				}); err != nil {
					t.Fatal(err)
				}
				chain, field := `[{"op":"count"}]`, "count"
				if tc.op == "sum" {
					chain, field = `[{"op":"sum","field":"title"}]`, "sum"
				}
				req.Block = json.RawMessage(`{"kind":"metric","title":"Issues","steps":[{"step":1,"call":1}],"chain":` + chain + `,"field":"` + field + `"}`)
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
			case "authorized":
				code = agentwire.CodeBlockRefused
			}
			released <- struct{}{}
			err = <-result
			if err == nil || strings.Contains(err.Error(), "undisclosed fixture") != (tc.loss == "authorized") {
				t.Fatalf("socket refusal = %v; offending value must be visible only with authority", err)
			}
			requireAgentCode(t, err, code)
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
	var outage atomic.Bool
	var pauseRefusal atomic.Bool
	entered, released := make(chan struct{}), make(chan struct{})
	defer close(released)
	served.agentReads = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/projects/DEMO/issues" {
			http.NotFound(w, r)
			return
		}
		if pauseRefusal.Swap(false) {
			close(entered)
			<-released
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if outage.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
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
	visible.Store(true)
	expire()
	held, err = claim("restored-takeover")
	if err != nil || held == nil {
		t.Fatalf("restored takeover = %+v %v", held, err)
	}
	expire()
	pauseRefusal.Store(true)
	stale := make(chan error, 1)
	go func() {
		_, err := claim("overtaken-during-replay")
		stale <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("claim did not reach the saved source")
	}
	expire()
	held, err = claim("new-owner")
	if err != nil || held == nil || held.ID != run {
		t.Fatalf("new owner's takeover = %+v %v", held, err)
	}
	released <- struct{}{}
	err = <-stale
	t.Run("lost-token", func(t *testing.T) {
		requireAgentCode(t, err, agentwire.CodeStaleLease)
	})
	if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: held.LeaseToken,
		Step: 4, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`)}); err != nil {
		t.Fatalf("the refusing claim changed the new owner's run: %v", err)
	}
	save(2, strings.Repeat("a", 600<<10))
	save(3, strings.Repeat("b", 600<<10))
	_, err = block(`[{"step":2,"call":1},{"step":3,"call":1}]`)
	requireAgentCode(t, err, agentwire.CodeBlockRefused)
	if !strings.Contains(err.Error(), "saved step bodies and whole answers use") {
		t.Fatalf("block did not refuse before reading oversized payloads: %v", err)
	}
	visible.Store(false)
	expire()
	rejected, err := claim("inaccessible-takeover")
	requireAgentCode(t, err, agentwire.CodeCallRefused)
	if rejected != nil {
		t.Fatal("inaccessible takeover returned history")
	}
	assertAgentClaimEnded(t, listener, run, "inaccessible-takeover", agentwire.StateFailed)
	t.Run("transient-reread", func(t *testing.T) {
		visible.Store(true)
		run = startCommandBarRun(t, mux, "alice")
		held, err = claim("before-transient-takeover")
		if err != nil || held == nil || held.ID != run {
			t.Fatalf("claim before transient re-read = %+v, %v", held, err)
		}
		save(1, "")
		expire()
		outage.Store(true)
		const instance = "transient-takeover"
		rejected, err := claim(instance)
		outage.Store(false)
		if rejected != nil {
			t.Error("a failed re-read returned saved evidence")
		}
		var state string
		var unfinished, cleared bool
		var ends int
		if err := db.Pool.QueryRow(ctx, `
			select state, finished_at is null, lease_token is null and lease_owner is null and lease_ends_at is null,
			  (select count(*) from going_run_events where run_id = r.id and name = 'end')
			from going_runs r where id = $1`, run).Scan(&state, &unfinished, &cleared, &ends); err != nil {
			t.Fatal(err)
		}
		if state != "queued" || !unfinished || !cleared || ends != 0 {
			t.Errorf("after transient refusal: state=%q unfinished=%t cleared=%t end frames=%d; want queued, unfinished, no lease and no end frame",
				state, unfinished, cleared, ends)
		}
		requireAgentCode(t, err, agentwire.CodeCallFailed)
		// The same worker can claim the same run immediately, without expiring a lease.
		recovered, err := claim(instance)
		if err != nil || recovered == nil || recovered.ID != run || len(recovered.History) != 1 {
			t.Fatalf("claim after the source recovered = %+v %v; want the same run and history", recovered, err)
		}
	})
}

func TestAgentSocketEndsClaimWithRevokedGrantAndFreesSlot(t *testing.T) {
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	listener.SetRunSlots(1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	const instance = "claim-with-one-slot"
	run := startCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("first claim = %+v, %v", claim, err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from going_run_grants where run_id = $1`, run); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
		t.Fatal(err)
	}
	claim, err = client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
	requireAgentCode(t, err, agentwire.CodeGrantEnded)
	if claim.Run != nil {
		t.Fatal("revoked takeover returned the run")
	}
	assertAgentClaimEnded(t, listener, run, instance, agentwire.StateStopped)
	next := startCommandBarRun(t, mux, "alice")
	claim, err = client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
	if err != nil || claim.Run == nil || claim.Run.ID != next {
		t.Fatalf("claim after refusal = %+v, %v; want the next run in the freed slot", claim, err)
	}
}

func assertAgentClaimEnded(t *testing.T, listener *AgentListener, run, instance, state string) {
	t.Helper()
	ctx := t.Context()
	var persisted string
	var finished, released bool
	var frames int
	if err := listener.s.deps.Store.Pool.QueryRow(ctx, `
		select state, finished_at is not null, lease_token is null and lease_owner is null and lease_ends_at is null,
		  (select count(*) from going_run_events where run_id = r.id and name = 'end' and data->>'state' = $2)
		from going_runs r where id = $1`, run, state).Scan(&persisted, &finished, &released, &frames); err != nil {
		t.Fatal(err)
	}
	if persisted != state || !finished || !released || frames != 1 {
		t.Fatalf("refused claim persisted state=%q finished=%t released=%t end_frames=%d; want %q, finished, released, and one end frame",
			persisted, finished, released, frames, state)
	}
	if got, err := listener.claimOne(ctx, instance); err != nil || got != nil {
		t.Fatalf("terminal run was reclaimable: %+v %v", got, err)
	}
}

func TestAgentSocketReplaysRosterAcrossHeartbeatsButNotLostRows(t *testing.T) {
	var roster atomic.Value
	const first = `{"session_id":"ses-first","title":"First fixture","last_seen":100}`
	const second = `{"session_id":"ses-second","title":"Second fixture","last_seen":99}`
	roster.Store("[" + first + "," + second + "]")
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(roster.Load().(string)))
	}))
	t.Cleanup(envoy.Close)
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: envoy.URL})
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	issue := createInteractionIssue(t, mux, "RSTR", "Fixture claim", "Fixture spec").Key
	createReferenceAPIProject(t, mux, "ROST")
	createReferenceAPIProject(t, mux, "RSALT")
	if _, err := db.Pool.Exec(ctx, `
		insert into session_projects_filled default values on conflict do nothing;
		insert into session_projects (session_id, project_key) values
			('ses-first', 'ROST'), ('ses-second', 'ROST'), ('ses-second', 'RSALT')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `
		update issues set claimed_by = '{"kind":"session","id":"ses-first"}', claimed_at = now() where key = $1`, issue); err != nil {
		t.Fatal(err)
	}
	run := startCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "before-heartbeat"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("initial claim = %+v %v", claim, err)
	}
	token := claim.Run.LeaseToken
	read := func(t *testing.T) string {
		t.Helper()
		got, err := client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: token, Kind: agentwire.KindRoute, Tool: going.ReadRoster})
		if err != nil || got.Status != http.StatusOK || got.Cut {
			t.Fatalf("read roster = %+v, %v", got, err)
		}
		return string(got.Body)
	}
	original := read(t)
	if !strings.Contains(original, issue) || !strings.Contains(original, "Second fixture") {
		t.Fatalf("initial roster lacks the claim or the second session: %s", original)
	}
	body, err := json.Marshal(map[string]any{
		"call":   map[string]string{"tool": going.ReadRoster},
		"result": "step 1, call 1: status 200\n" + original,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: token, Step: 1,
		Kind: agentwire.StepTool, Body: body, Note: "read_roster {}: " + original}); err != nil {
		t.Fatal(err)
	}
	block := func() (agentwire.CallAnswer, error) {
		return client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: token, Kind: agentwire.KindBlock,
			Block: json.RawMessage(`{"kind":"metric","title":"Sessions","steps":[{"step":1,"call":1,"rows":"sessions"}],"chain":[{"op":"count"}],"field":"count"}`)})
	}
	wantCount := func(t *testing.T) {
		t.Helper()
		answer, err := block()
		if err != nil || !strings.Contains(string(answer.Body), `"count":2`) {
			t.Fatalf("roster block = %+v %v; want two sessions", answer, err)
		}
	}
	t.Run("unchanged", wantCount)

	// A heartbeat on the second session changes the roster order as well as last_seen.
	newSecond := strings.Replace(second, `"last_seen":99`, `"last_seen":101`, 1)
	roster.Store("[" + first + "," + newSecond + "]")
	expireStoredRoster(t, served)
	if current := read(t); !strings.Contains(current, `"last_seen":101`) || strings.Index(current, "Second fixture") > strings.Index(current, "First fixture") {
		t.Fatalf("listener heartbeat did not reorder the current roster: %s", current)
	}
	t.Run("heartbeat-only-block", wantCount)

	t.Run("removed-session", func(t *testing.T) {
		roster.Store("[" + first + "]")
		expireStoredRoster(t, served)
		if current := read(t); strings.Contains(current, "Second fixture") || !strings.Contains(current, issue) {
			t.Fatalf("current roster must omit the removed session but keep the claim: %s", current)
		}
		_, err := block()
		requireAgentCode(t, err, agentwire.CodeCallRefused)
	})
	roster.Store("[" + first + "," + newSecond + "]")
	expireStoredRoster(t, served)
	t.Run("removed-private-claim", func(t *testing.T) {
		if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'RSTR'`); err != nil {
			t.Fatal(err)
		}
		if current := read(t); strings.Contains(current, issue) || !strings.Contains(current, "First fixture") || !strings.Contains(current, "Second fixture") {
			t.Fatalf("current roster must omit the private claim but keep both sessions: %s", current)
		}
		_, err := block()
		requireAgentCode(t, err, agentwire.CodeCallRefused)
	})
	if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'public' where key = 'RSTR'`); err != nil {
		t.Fatal(err)
	}
	t.Run("removed-private-session", func(t *testing.T) {
		if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'RSALT'`); err != nil {
			t.Fatal(err)
		}
		if current := read(t); strings.Contains(current, "Second fixture") || !strings.Contains(current, issue) {
			t.Fatalf("current roster must omit the private session but keep the public claim: %s", current)
		}
		_, err := block()
		requireAgentCode(t, err, agentwire.CodeCallRefused)
	})
	t.Run("heartbeat-only-takeover", func(t *testing.T) {
		if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'public' where key = 'RSALT'`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
			t.Fatal(err)
		}
		claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "after-heartbeat"})
		if err != nil || claim.Run == nil || claim.Run.ID != run || len(claim.Run.History) != 1 {
			t.Fatalf("heartbeat-only takeover = %+v %v; want the same run and its saved roster", claim, err)
		}
		token = claim.Run.LeaseToken
	})

	t.Run("heartbeat-at-cap", func(t *testing.T) {
		// With 49 other visible sessions, only one of these two sessions can fit.
		// The public list should change order, but the command bar's selection should not.
		rows := []string{first, second}
		for i := range 49 {
			rows = append(rows, fmt.Sprintf(`{"session_id":"ses-filler-%02d","last_seen":200}`, i))
		}
		if _, err := db.Pool.Exec(ctx, `
			insert into session_projects (session_id, project_key)
			select 'ses-filler-' || lpad(n::text, 2, '0'), 'ROST' from generate_series(0, 48) as n`); err != nil {
			t.Fatal(err)
		}
		roster.Store("[" + strings.Join(rows, ",") + "]")
		expireStoredRoster(t, served)
		snapshot := read(t)
		var initial goingRoster
		if err := json.Unmarshal([]byte(snapshot), &initial); err != nil || initial.Total != 51 || len(initial.Sessions) != 50 || !strings.Contains(snapshot, issue) {
			t.Fatalf("initial capped roster: total=%d returned=%d contains claim=%t error=%v",
				initial.Total, len(initial.Sessions), strings.Contains(snapshot, issue), err)
		}
		saved, err := json.Marshal(map[string]any{
			"call":   map[string]string{"tool": going.ReadRoster},
			"result": "step 2, call 1: status 200\n" + snapshot,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: token, Step: 2,
			Kind: agentwire.StepTool, Body: saved}); err != nil {
			t.Fatal(err)
		}
		rows[1] = newSecond
		roster.Store("[" + strings.Join(rows, ",") + "]")
		expireStoredRoster(t, served)
		live := dispatchRequest(t, mux, http.MethodGet, "/api/v1/agents", nil, "alice")
		var public []agentResponse
		if err := json.Unmarshal(live.Body.Bytes(), &public); live.Code != http.StatusOK || err != nil ||
			len(public) != 51 || public[49].SessionID != "ses-second" || public[50].SessionID != "ses-first" {
			t.Fatalf("heartbeat did not cross the public roster's command-bar cap: status=%d rows=%d err=%v", live.Code, len(public), err)
		}
		draw := func() (agentwire.CallAnswer, error) {
			return client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: token, Kind: agentwire.KindBlock,
				Block: json.RawMessage(`{"kind":"metric","title":"Sessions","steps":[{"step":2,"call":1,"rows":"sessions"}],"chain":[{"op":"count"}],"field":"count"}`)})
		}
		answer, err := draw()
		if err != nil || !strings.Contains(string(answer.Body), `"count":50`) {
			t.Errorf("block after heartbeat crossed cap = %+v %v; want the same 50 sessions", answer, err)
		}
		if _, err := db.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'bob' where key = 'RSTR'`); err != nil {
			t.Fatal(err)
		}
		if current := read(t); strings.Contains(current, issue) {
			t.Fatal("live roster still exposes the newly private claim")
		}
		_, err = draw()
		requireAgentCode(t, err, agentwire.CodeCallRefused)
	})

	t.Run("projected-old-roster-is-note-only", func(t *testing.T) {
		// The first two roster steps are now older than the full-history window.
		for number := 3; number < 3+agentwire.WholeTurns; number++ {
			if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: token, Step: number,
				Kind: agentwire.StepModel, Body: json.RawMessage(`{}`)}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
			t.Fatal(err)
		}
		claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "after-roster-aged-out"})
		if err != nil || claim.Run == nil || claim.Run.ID != run || len(claim.Run.History) != 2+agentwire.WholeTurns {
			t.Fatalf("claim with note-only roster = %+v %v; want the same run and projected history", claim, err)
		}
		old := claim.Run.History[0]
		if strings.Contains(old.Note, issue) || old.Note != "Read the roster" || len(old.Body) != 0 {
			t.Fatalf("old roster must return only a fixed note, without the now-private claim %q: %+v", issue, old)
		}
	})
}

func TestAgentSocketDistinguishesEmptyAndPrivateCutRosterHistory(t *testing.T) {
	cutNote := fmt.Sprintf("\n[The server cut this answer at %d bytes: what it holds past them is not here.]", agentwire.CallBodyLimit)
	const privateNote = "read_roster {}: private empty-cut note fixture"
	const privateArgument = "private empty-cut call argument fixture"
	for _, tc := range []struct {
		name, result string
		safe         bool
	}{
		{"empty-cut", "step 1, call 1: status 200\n" + cutNote, true},
		{"nonempty-cut", "step 1, call 1: status 200\n" + `{"sessions":[{"title":"private fixture"` + cutNote, false},
		{"malformed", `private fixture not encoded as a call answer`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			listener, err := served.listenAgentAtItsDirectory("")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
			run := startCommandBarRun(t, mux, "alice")
			claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "before-roster-replay"})
			if err != nil || claim.Run == nil || claim.Run.ID != run {
				t.Fatalf("initial claim = %+v %v", claim, err)
			}
			call := map[string]any{"tool": going.ReadRoster}
			if tc.safe {
				call["arguments"] = map[string]string{"query": privateArgument}
			}
			body, err := json.Marshal(map[string]any{"call": call, "result": tc.result})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Step: 1,
				Kind: agentwire.StepTool, Body: body, Note: privateNote}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
				t.Fatal(err)
			}
			const instance = "after-roster-replay"
			claim, err = client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
			if tc.safe {
				if err != nil || claim.Run == nil || claim.Run.ID != run || len(claim.Run.History) != 1 {
					t.Fatalf("an empty cut returned no private evidence and must not end the run: %+v %v", claim, err)
				}
				if note := claim.Run.History[0].Note; note != "Read the roster" {
					t.Fatalf("empty-cut roster must return a fixed note, not the saved note: %q", note)
				}
				if body := claim.Run.History[0].Body; len(body) != 0 {
					t.Errorf("empty-cut roster claim replayed a body containing private call arguments: %s", body)
				}
				var unchanged bool
				if err := db.Pool.QueryRow(ctx, `select body = $2::jsonb from going_run_steps where run_id = $1 and step = 1`, run, body).Scan(&unchanged); err != nil || !unchanged {
					t.Errorf("stored empty-cut roster body unchanged = %t, want true: %v", unchanged, err)
				}
				return
			}
			requireAgentCode(t, err, agentwire.CodeCallRefused)
			if claim.Run != nil {
				t.Fatal("the claim returned an unverifiable private roster")
			}
			assertAgentClaimEnded(t, listener, run, instance, agentwire.StateFailed)
		})
	}
}

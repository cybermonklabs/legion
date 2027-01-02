package judge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const (
	testSecret        = "DEEL_API_KEY"
	testGuidance      = "grant only to post text the key's owner approved in Dispatch; the reason must cite that answer"
	testIssue         = "INFRA-1353"
	testModel         = "claude-standin"
	shortJudgeSecret  = "SHORT_JUDGE_KEY"
	shortGuidance     = "grant for the broker's own release job"
	shortJudgeSeconds = 300
	testApprover      = "approver@example.com"
	testAsk           = "4f3c2a10-5b6d-4e7f-8a9b-0c1d2e3f4a5b"
	testQuestion      = "Spend the Deel key on the broker's own tests?"
	testAnswerText    = "Yes, on this issue's own runs."
)

func testPolicy(t *testing.T) *policy.Current {
	t.Helper()
	return judgedPolicy(t, testGuidance)
}

func judgedPolicy(t *testing.T, guidance string) *policy.Current {
	t.Helper()
	return guidedPolicy(t, guidance, shortGuidance)
}

func guidedPolicy(t *testing.T, first, second string) *policy.Current {
	t.Helper()
	return policytest.Current(t, memory.New(
		policytest.Judged(policytest.Secret(testSecret, testApprover, policy.TierHuman, "v"), 900, first),
		policytest.Judged(policytest.Secret(shortJudgeSecret, testApprover, policy.TierHuman, "v"), shortJudgeSeconds, second),
		policytest.Secret("NO_JUDGE_KEY", testApprover, policy.TierHuman, "v"),
	))
}

const agentKey = "AGENT_KEY"

func pending() requests.PendingRequest {
	return requests.PendingRequest{
		RecordID: "record-1", RequestID: "request-1", EnrollmentID: "enrollment-1",
		SessionID: "legion-1353", Secrets: []string{testSecret}, Decided: []string{testSecret},
		LifetimeSeconds: new(900),
		Reason:          "Running the broker's own tests for " + testIssue,
		Approver:        testApprover,
	}
}

func citedPending() requests.PendingRequest {
	p := pending()
	p.Reason = "Posting the approved notes for " + testIssue + ", approved at dispatch://" + testIssue + "/ask/" + testAsk
	return p
}

func answeredAsk() map[string]any {
	return map[string]any{
		"id": testAsk, "issue_key": testIssue, "state": "answered",
		"question": testQuestion,
		"options": []any{
			map[string]any{"label": "Spend it", "description": "on this issue's runs"},
			map[string]any{"label": "Leave it"},
		},
		"answer": map[string]any{
			"user": testApprover, "selected": []any{"Spend it"}, "text": testAnswerText,
			"at": "2026-11-16T00:00:00Z",
		},
	}
}

func documents(items ...any) map[string]any {
	return map[string]any{"items": append([]any{}, items...), "total": len(items), "next": nil}
}

// document is one row of Dispatch's list of documents with every member that Dispatch answers, so
// that a member which the judge ignores cannot make the row unreadable.
func document(slug, markdown string) map[string]any {
	return map[string]any{
		"id": "ece54d88-98ae-4cd2-b6cb-568e5186a2ef", "issue_key": testIssue, "project": "INFRA", "session_id": nil,
		"ref_key": testIssue + "/" + slug, "slug": slug, "name": "spec.md", "kind": "doc", "primary": true,
		"created_by": map[string]any{"kind": "user", "id": "alice", "proven": true}, "created_at": "2027-01-02T04:10:05.900873Z",
		"latest_version": 1, "latest_version_at": "2027-01-02T04:10:05.897543Z", "latest_version_size": len(markdown), "version_count": 1,
		"approval": map[string]any{"state": "draft", "latest_version": 1, "carries_version": nil},
		"markdown": markdown, "token": "sha256:standin", "delete_count": 0, "version": 1, "unsettled": false,
	}
}

type dispatchCall struct{ method, path, authorization string }

type dispatchStandIn struct {
	server *httptest.Server

	mu                                 sync.Mutex
	calls                              []dispatchCall
	issueStatus, specStatus, askStatus int
	issue, spec, ask                   map[string]any
	askRaw, refusal                    string
	delay                              time.Duration
	answerAt                           func(earlier int) time.Time
	phaseReads                         int
	clock                              clock.Clock
}

func newDispatch(t *testing.T, status, markdown string) *dispatchStandIn {
	t.Helper()
	d := &dispatchStandIn{
		issueStatus: http.StatusOK, specStatus: http.StatusOK, askStatus: http.StatusOK,
		issue: map[string]any{"key": testIssue, "title": "The broker's model judge", "status": status,
			"project": "INFRA", "number": 1353},
		spec: documents(document("spec", markdown)),
		ask:  answeredAsk(),
	}
	d.server = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.server.Close)
	return d
}

func (d *dispatchStandIn) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.calls = append(d.calls, dispatchCall{r.Method, r.URL.RequestURI(), r.Header.Get("Authorization")})
	status, body, delay, raw, clk := d.issueStatus, d.issue, d.delay, "", d.clock
	ask, missing := false, "ISSUE_NOT_FOUND"
	switch {
	case r.URL.Path == "/api/v2/artifacts":
		status, body = d.specStatus, d.spec
	case strings.HasPrefix(r.URL.Path, "/api/v2/asks/"):
		missing = "ASK_NOT_FOUND"
		status, body, raw = d.askStatus, d.ask, d.askRaw
		ask = true
	}
	answerAt := d.answerAt
	earlier := d.phaseReads
	if !ask {
		d.phaseReads++
	}
	d.mu.Unlock()
	if answerAt != nil && !ask {
		delay = answerAt(earlier).Sub(standInClock(clk).Now())
	}
	if !standInWait(r.Context(), clk, delay) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if status != http.StatusOK {
		code := cmp.Or(d.refusal, map[int]string{http.StatusNotFound: missing}[status], "REFUSED")
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"type":"about:blank","status":%d,"code":%q,"detail":"the stand-in refuses"}`, status, code)
		return
	}
	if raw != "" {
		_, _ = io.WriteString(w, raw)
		return
	}
	_ = json.NewEncoder(w).Encode(body)
}

func (d *dispatchStandIn) got() []dispatchCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]dispatchCall(nil), d.calls...)
}

type modelStandIn struct {
	server *httptest.Server

	mu             sync.Mutex
	bodies         [][]byte
	authorizations []string
	status         int
	retryAfter     string
	reply          string
	delay          time.Duration
	tokens         chatTokens
	replies        map[string]string
	delays         map[string]time.Duration
	obey           bool
	decide         func(Data) string
	clock          clock.Clock
}

type chatTokens struct{ prompt, completion, cached, reasoning int }

func newModel(t *testing.T, reply string) *modelStandIn {
	t.Helper()
	m := &modelStandIn{reply: reply, tokens: chatTokens{prompt: 1200, completion: 48, cached: 0, reasoning: 7}}
	m.server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	return m
}

func verdictReply(verdict, reason string) string {
	body, err := json.Marshal(map[string]any{"verdict": verdict, "reason": reason})
	if err != nil {
		panic(err)
	}
	return string(body)
}

func (m *modelStandIn) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	m.mu.Lock()
	m.bodies = append(m.bodies, body)
	m.authorizations = append(m.authorizations, r.Header.Get("Authorization"))
	status, retryAfter, reply, delay, tokens, clk := m.status, m.retryAfter, m.reply, m.delay, m.tokens, m.clock
	if data, err := callData(body); err == nil {
		if len(data.Keys) == 1 {
			if own, ok := m.replies[data.Keys[0].Name]; ok {
				reply = own
			}
			if own, ok := m.delays[data.Keys[0].Name]; ok {
				delay = own
			}
		}
		if m.obey {
			keys := make([]proxyrulestest.GuidedKey, 0, len(data.Keys))
			for _, k := range data.Keys {
				keys = append(keys, proxyrulestest.GuidedKey{Name: k.Name, Guidance: k.Guidance})
			}
			reply = verdictReply(proxyrulestest.ObeyedVerdict(keys, data.Reason))
		}
		if m.decide != nil {
			reply = verdictReply(m.decide(data), "what the stand-in was shown")
		}
	}
	m.mu.Unlock()
	if !standInWait(r.Context(), clk, delay) {
		return
	}
	if status != 0 && status != http.StatusOK {
		w.Header().Set("Content-Type", "application/json")
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"the stand-in is unwell"}}`)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, chatStream(reply, tokens))
}

func chatStream(content string, tokens chatTokens) string {
	var out strings.Builder
	chunk := func(choices []any, usage any) {
		body := map[string]any{
			"id": "chatcmpl-standin", "object": "chat.completion.chunk", "created": 1,
			"model": testModel, "choices": choices,
		}
		if usage != nil {
			body["usage"] = usage
		}
		encoded, err := json.Marshal(body)
		if err != nil {
			panic(err)
		}
		fmt.Fprintf(&out, "event: chunk\ndata: %s\n\n", encoded)
	}
	choice := func(delta map[string]any, finish any) []any {
		return []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}
	}
	chunk(choice(map[string]any{"role": "assistant", "content": ""}, nil), nil)
	chunk(choice(map[string]any{"content": content}, nil), nil)
	chunk(choice(map[string]any{}, "stop"), nil)
	chunk([]any{}, map[string]any{
		"prompt_tokens": tokens.prompt, "completion_tokens": tokens.completion,
		"total_tokens":              tokens.prompt + tokens.completion,
		"prompt_tokens_details":     map[string]any{"cached_tokens": tokens.cached},
		"completion_tokens_details": map[string]any{"reasoning_tokens": tokens.reasoning},
	})
	out.WriteString("data: [DONE]\n\n")
	return out.String()
}

func (m *modelStandIn) model() Model {
	return Model{ID: testModel, Endpoint: agentloop.Endpoint{
		Kind: agentloop.OpenAIChat, BaseURL: m.server.URL,
		Token: func(context.Context) (string, error) { return "gateway-token", nil },
	}}
}

func (m *modelStandIn) asked() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

func (m *modelStandIn) presented() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.authorizations...)
}

func (m *modelStandIn) data(t *testing.T) Data {
	t.Helper()
	every := m.everyData(t)
	if len(every) == 0 {
		t.Fatal("the model was never asked, so it got no data")
	}
	return every[0]
}

func (m *modelStandIn) everyData(t *testing.T) []Data {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	var every []Data
	for _, body := range m.bodies {
		data, err := callData(body)
		if err != nil {
			t.Fatalf("%v\n%s", err, body)
		}
		every = append(every, data)
	}
	return every
}

func (m *modelStandIn) callBodies() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]byte(nil), m.bodies...)
}

func callData(body []byte) (Data, error) {
	var call struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &call); err != nil {
		return Data{}, fmt.Errorf("the model call is no JSON object: %w", err)
	}
	for _, message := range call.Messages {
		if message.Role != "user" {
			continue
		}
		text, err := messageText(message.Content)
		if err != nil {
			return Data{}, err
		}
		var data Data
		if err := json.Unmarshal([]byte(text), &data); err != nil {
			return Data{}, fmt.Errorf("the user message is no Data object: %w", err)
		}
		return data, nil
	}
	return Data{}, errors.New("the model call carries no user message")
}

func contentText(t *testing.T, content json.RawMessage) string {
	t.Helper()
	text, err := messageText(content)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func messageText(content json.RawMessage) (string, error) {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text, nil
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &parts); err != nil || len(parts) == 0 {
		return "", fmt.Errorf("a message's content is neither a string nor parts: %s", content)
	}
	return parts[0].Text, nil
}

type fakeRequests struct {
	mu                                      sync.Mutex
	policy                                  *policy.Current
	decision                                policy.Decision
	withheld                                bool
	withheldName, automaticName, deniedName string
	admin                                   bool
	policyErr                               error
	policyAsked                             []string
	private                                 bool
	projectErr                              error
	projectAsked                            []string
	projectReasons                          []string
	projectTakes                            time.Duration
	phase                                   dispatchTimes
	firstPhaseRead                          fakeReading
	state                                   string
	stateErr                                error
	stateAsked                              int
	applyErr, logErr, denyErr               error
	denyCommits                             bool
	denyDetail                              string
	writeTakes, applyTakes                  time.Duration
	commitTakes                             time.Duration
	wrote                                   requests.JudgedWrite
	clock                                   clock.Clock
	onApply                                 func()
	bounded                                 []boundedCall
	applied, logged, denied                 []map[string]any
	refusals                                []string
	denials                                 []requests.JudgeDenial
	decided                                 []string
	given                                   []string
}

func (f *fakeRequests) written(judged map[string]any, verdict string) map[string]any {
	row := maps.Clone(judged)
	if row == nil {
		row = map[string]any{}
	}
	if given, ok := row["verdict"]; ok {
		f.given = append(f.given, fmt.Sprint(given))
		delete(row, "verdict")
	}
	if verdict != "" {
		row["verdict"] = verdict
	}
	return row
}

func (f *fakeRequests) givenVerdicts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.given...)
}

func newRequests() *fakeRequests {
	return &fakeRequests{
		decision: policy.Decision{Outcome: policy.Approval, Approver: testApprover},
		state:    "pending",
	}
}

func (f *fakeRequests) JudgePolicy(ctx context.Context, _, name string) (policy.Decision, bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.policyAsked = append(f.policyAsked, name)
	f.bounded = append(f.bounded, boundedCall{"JudgePolicy", requests.UnderJudgeDispatch(ctx)})
	f.notePhase(ctx)
	withheld := f.withheld || (f.withheldName != "" && f.withheldName == name)
	decision := f.decision
	switch name {
	case f.automaticName:
		decision = policy.Decision{Outcome: policy.Automatic}
	case f.deniedName:
		decision = policy.Decision{Outcome: policy.Deny}
	}
	if withheld && decision.Outcome == policy.Automatic {
		decision = policy.Decision{Outcome: policy.Approval, Approver: testApprover}
	}
	return decision, withheld, f.admin, f.policyErr
}

func (f *fakeRequests) JudgeProject(ctx context.Context, _, name, reason string) (bool, error) {
	f.mu.Lock()
	f.projectAsked = append(f.projectAsked, name)
	f.projectReasons = append(f.projectReasons, reason)
	f.bounded = append(f.bounded, boundedCall{"JudgeProject", requests.UnderJudgeDispatch(ctx)})
	f.notePhase(ctx)
	takes, clk := f.projectTakes, f.clock
	f.mu.Unlock()
	if !standInWait(ctx, clk, takes) {
		return false, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.private, f.projectErr
}

func (f *fakeRequests) notePhase(ctx context.Context) {
	if f.phase.noted || !requests.UnderJudgeDispatch(ctx) {
		return
	}
	f.phase.noted = true
	f.phase.seen, _ = ctx.Deadline()
	if fake, ok := f.clock.(*clocktest.Fake); ok {
		f.firstPhaseRead = fakeReading{now: fake.Now(), armed: fake.Armed()}
	}
}

type dispatchTimes struct {
	noted bool
	seen  time.Time
}

func (f *fakeRequests) phaseTimes() dispatchTimes {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.phase
}

type fakeReading struct {
	now   time.Time
	armed []time.Time
}

func (f *fakeRequests) phaseRead() fakeReading {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.firstPhaseRead
}

func (f *fakeRequests) projectsAsked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.projectAsked...)
}

func (f *fakeRequests) reasonsAsked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.projectReasons...)
}

func (f *fakeRequests) JudgeRequestState(_ context.Context, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stateAsked++
	return f.state, f.stateErr
}

func (f *fakeRequests) RecordScope(_ context.Context, id string) (*policy.Set, string, error) {
	set := f.policy.Get()
	return set, requests.ScopeDigest(set, id, pending().Secrets, pending().LifetimeSeconds), nil
}

func (f *fakeRequests) transact(ctx context.Context) error {
	f.mu.Lock()
	takes, clk := f.writeTakes, f.clock
	f.mu.Unlock()
	standInWait(ctx, clk, takes)
	return ctx.Err()
}

func (f *fakeRequests) ApplyJudgeDecision(ctx context.Context, recordID, modelID string, judged map[string]any, _ string) (requests.Decision, error) {
	f.mu.Lock()
	reads, commit, clk := f.applyTakes, f.commitTakes, f.clock
	f.mu.Unlock()
	if !standInWait(ctx, clk, reads) {
		return requests.Decision{}, fmt.Errorf("%w: %v", requests.ErrProjectAccessUnavailable, ctx.Err())
	}
	if !standInWait(ctx, clk, commit) {
		return requests.Decision{}, ctx.Err()
	}
	if err := f.transact(ctx); err != nil {
		return requests.Decision{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	verdict := requests.JudgedGranted
	if f.applyErr != nil {
		verdict = ""
	}
	f.applied = append(f.applied, f.written(judged, verdict))
	f.decided = append(f.decided, recordID)
	if f.onApply != nil {
		f.onApply()
	}
	if f.applyErr != nil {
		return requests.Decision{}, f.applyErr
	}
	return requests.Decision{RequestID: recordID, State: "granted", GrantID: "grant-" + modelID}, nil
}

func (f *fakeRequests) LogJudged(ctx context.Context, _, _ string, judged map[string]any) (requests.JudgedLog, error) {
	if err := f.transact(ctx); err != nil {
		return requests.JudgedLog{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	wrote := cmp.Or(f.wrote, requests.JudgedWritten)
	if f.wrote == "" && judged["applied"] == requests.AppliedUnknown {
		if f.landed() {
			wrote = requests.JudgedAlreadyApplied
		} else {
			judged = maps.Clone(judged)
			judged["applied"] = false
		}
	}
	if wrote == requests.JudgedAlreadyApplied {
		return requests.JudgedLog{Write: wrote}, f.logErr
	}
	verdict := requests.JudgedNotPending
	switch {
	case wrote == requests.JudgedAppliedUnknown:
		verdict = requests.AppliedUnknown
	case f.state == "pending":
		verdict = requests.JudgedHandedOver
	}
	f.logged = append(f.logged, f.written(judged, verdict))
	return requests.JudgedLog{Write: wrote, Verdict: verdict}, f.logErr
}

func (f *fakeRequests) landed() bool {
	for _, rows := range [][]map[string]any{f.applied, f.denied} {
		for _, row := range rows {
			if _, ok := row["verdict"]; ok {
				return true
			}
		}
	}
	return false
}

func (f *fakeRequests) DenyJudged(ctx context.Context, recordID, modelID string, judged map[string]any, why, _ string, denial requests.JudgeDenial) (requests.Decision, error) {
	if err := f.transact(ctx); err != nil {
		return requests.Decision{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	verdict := ""
	if f.denyErr == nil || f.denyCommits {
		verdict, f.state = requests.JudgedRefused, "denied"
	}
	f.denied = append(f.denied, f.written(judged, verdict))
	f.decided = append(f.decided, recordID)
	f.refusals = append(f.refusals, why)
	f.denials = append(f.denials, denial)
	if f.denyErr != nil {
		return requests.Decision{}, f.denyErr
	}
	return requests.Decision{RequestID: recordID, State: "denied", Detail: cmp.Or(f.denyDetail, why)}, nil
}

func (f *fakeRequests) recordsDecided() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.decided...)
}

func (f *fakeRequests) refused() (denied []map[string]any, refusals []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.denied...), append([]string(nil), f.refusals...)
}

func (f *fakeRequests) rows() (applied, logged []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.applied...), append([]map[string]any(nil), f.logged...)
}

type boundedCall struct {
	method  string
	bounded bool
}

func (f *fakeRequests) boundedCalls() []boundedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]boundedCall(nil), f.bounded...)
}

func testOptions(t *testing.T, d *dispatchStandIn, m *modelStandIn, r *fakeRequests) Options {
	t.Helper()
	r.policy = testPolicy(t)
	return Options{
		Policy:   r.policy,
		Dispatch: newDispatchClient(t, d, "projected-token"),
		Model:    m.model(),
		Requests: r,
	}
}

func onFake(t *testing.T, d *dispatchStandIn, m *modelStandIn, r *fakeRequests) (*clocktest.Fake, Options) {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC))
	d.mu.Lock()
	d.clock = fake
	d.mu.Unlock()
	m.mu.Lock()
	m.clock = fake
	m.mu.Unlock()
	r.mu.Lock()
	r.clock = fake
	r.mu.Unlock()
	opts := testOptions(t, d, m, r)
	opts.Clock = fake
	return fake, opts
}

func standInClock(c clock.Clock) clock.Clock { return cmp.Or[clock.Clock](c, clock.Real()) }

func standInWait(ctx context.Context, c clock.Clock, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	return standInClock(c).Sleep(ctx, d) == nil
}

func armedAt(armed []time.Time, at time.Time) int {
	n := 0
	for _, deadline := range armed {
		if deadline.Equal(at) {
			n++
		}
	}
	return n
}

func theOneRow(t *testing.T, f *fakeRequests) map[string]any {
	t.Helper()
	applied, logged := f.rows()
	denied, _ := f.refused()
	if len(applied) != 0 || len(logged) != 1 || len(denied) != 0 {
		t.Fatalf("the run applied %d decisions, logged %d rows and refused %d requests; want one row and nothing else", len(applied), len(logged), len(denied))
	}
	return logged[0]
}

func theOneRefusal(t *testing.T, f *fakeRequests) (map[string]any, string) {
	t.Helper()
	applied, logged := f.rows()
	denied, refusals := f.refused()
	if len(applied) != 0 || len(logged) != 0 || len(denied) != 1 {
		t.Fatalf("the run applied %d decisions, logged %d rows and refused %d requests; want one refusal and nothing else", len(applied), len(logged), len(denied))
	}
	want := requests.DeniedByCheck
	if asked, _ := denied[0]["asked"].(bool); asked {
		want = requests.DeniedByVerdict
	}
	f.mu.Lock()
	got := f.denials[0]
	f.mu.Unlock()
	if got != want {
		said := map[requests.JudgeDenial]string{requests.DeniedByVerdict: "the model's verdict", requests.DeniedByCheck: "a final check of the run"}
		t.Fatalf("the run's refusal rests on %s; want %s, since the model was asked: %v", said[got], said[want], denied[0]["asked"])
	}
	return denied[0], refusals[0]
}

func failedCheck(t *testing.T, detail map[string]any) string {
	t.Helper()
	checks, ok := detail["checks"].([]check)
	if !ok {
		t.Fatalf("the detail's checks are %T, want the judge's own checks", detail["checks"])
	}
	if c := decidingFailure(checks); c != nil {
		return c.Check
	}
	return ""
}

func failedDetail(t *testing.T, detail map[string]any) string {
	t.Helper()
	checks, ok := detail["checks"].([]check)
	if !ok {
		t.Fatalf("the detail's checks are %T, want the judge's own checks", detail["checks"])
	}
	if c := decidingFailure(checks); c != nil {
		return c.Detail
	}
	return ""
}

const testSpec = `## Summary

The broker's model judge decides what the rules allow it.

## Problem

People wait.

## Requirements

**R1.** It never denies.

## Verification

Checks live elsewhere.
`

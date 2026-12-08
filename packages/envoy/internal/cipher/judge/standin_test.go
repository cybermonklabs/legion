// packages/envoy/internal/cipher/judge/standin_test.go
// The stand-ins every test of this package runs against: a Dispatch that answers the judge's two
// GETs, a model endpoint that speaks Chat Completions, and a broker that answers the held answer of
// each request a test makes, as cipherd reads its facts, and records every verdict the judge
// posted to it. Nothing here reaches the network beyond the loopback, or a database.
package judge

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/judge/internal/agentloop"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// testSecret is the key most tests ask for, with the guidance testGuidance; testIssue the issue
// a reason names when it names one, an open issue of testProject, the project the requester's
// credential names; and shortJudgeSecret the second judge key, whose 300 seconds
// are the bound a request asks past in the one case the class's own 15 minutes would let
// through. testApprover is the person the policy answers as the approver of testSecret, and
// testAsk the ask on testIssue they answered, which a reason cites when it cites one.
const (
	testSecret        = "DEEL_API_KEY"
	testGuidance      = "grant only to post text the key's owner approved in Dispatch; the reason must cite that answer"
	testIssue         = "ACME-1353"
	testProject       = "ACME"
	testModel         = "claude-standin"
	shortJudgeSecret  = "SHORT_JUDGE_KEY"
	shortGuidance     = "grant for the broker's own release job"
	shortJudgeSeconds = 300
	testApprover      = "approver@example.com"
	testAsk           = "4f3c2a10-5b6d-4e7f-8a9b-0c1d2e3f4a5b"
	testQuestion      = "Spend the Deel key on the broker's own tests?"
	testAnswerText    = "Yes, on this issue's own runs."
	// grantReason is the reason of a grant the model gives a request whose reason names
	// testIssue: it names that issue, as Model.Ask holds every grant's reason to (R9).
	grantReason = "The request is within the work of " + testIssue + " and meets the guidance."
)

// testPolicy is a live policy whose tags give the judge 900 seconds of testSecret and 300 of
// shortJudgeSecret, each with its guidance, and nothing of NO_JUDGE_KEY or any other name.
func testPolicy(t *testing.T) *policy.Current {
	t.Helper()
	return judgedPolicy(t, testGuidance)
}

// judgedPolicy is testPolicy with guidance as testSecret's guidance tag.
func judgedPolicy(t *testing.T, guidance string) *policy.Current {
	t.Helper()
	return guidedPolicy(t, guidance, shortGuidance)
}

// guidedPolicy is testPolicy with first as testSecret's guidance tag and second as
// shortJudgeSecret's. Both keys are testApprover's own.
func guidedPolicy(t *testing.T, first, second string) *policy.Current {
	t.Helper()
	return policytest.Current(t, memory.New(
		policytest.Judged(policytest.Secret(testSecret, testApprover, policy.TierHuman, "v"), 900, first),
		policytest.Judged(policytest.Secret(shortJudgeSecret, testApprover, policy.TierHuman, "v"), shortJudgeSeconds, second),
		policytest.Secret("NO_JUDGE_KEY", testApprover, policy.TierHuman, "v"),
	))
}

// agentKey is a key the requesting session gets at once, which a request names beside a judge
// key: it needs no decision, the judge decides nothing of it, and it carries no judge tag.
const agentKey = "AGENT_KEY"

// pendingRequest is a request cipherd holds for the judge, as a test makes one: its record and
// request, the enrollment and session that asked, the names it asks for and those of them that
// need a decision, its lifetime, reason, signed target (nil for none) and approver, and when its
// hold ends. The fake broker answers it in the held answer with the facts its own fields give each
// name (fakeBroker.record).
type pendingRequest struct {
	RecordID, RequestID     string
	EnrollmentID, SessionID string
	Secrets, Decided        []string
	LifetimeSeconds         *int
	Reason, Approver        string
	Target                  *wire.JudgeTarget
	HoldEnds                time.Time
}

// pending is a request the judge holds: one judge key, which is the key it decides, a signed
// lifetime of 15 minutes, a reason naming an issue, the target of the kind policytest.Judged gives
// a judge key (policytest.JudgedTarget), and the whole of the judge's hold (requests.JudgeHold)
// ahead of it on the wall clock. citedPending is the same request whose reason also cites the ask
// its approver answered on that issue.
func pending() pendingRequest {
	return pendingRequest{
		RecordID: "record-1", RequestID: "request-1", EnrollmentID: "enrollment-1",
		SessionID: "legion-1353", Secrets: []string{testSecret}, Decided: []string{testSecret},
		LifetimeSeconds: new(900),
		Reason:          "Running the broker's own tests for " + testIssue,
		Approver:        testApprover,
		Target:          &wire.JudgeTarget{Kind: record.TargetGitHubRepository, Locations: []string{policytest.JudgedTarget}},
		HoldEnds:        time.Now().Add(requests.JudgeHold),
	}
}

func citedPending() pendingRequest {
	p := pending()
	p.Reason = "Posting the approved notes for " + testIssue + ", approved at dispatch://" + testIssue + "/ask/" + testAsk
	return p
}

// answeredAsk is the body GET /api/v1/asks/{id} answers for an ask testApprover answered on
// testIssue: the ask beside its thread, of which the judge reads the ask alone.
func answeredAsk() map[string]any {
	return map[string]any{
		"ask": map[string]any{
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
		},
		"replies": []any{}, "edits": []any{}, "followers": []any{},
	}
}

// dispatchCall is one request the Dispatch stand-in got: its method, its path with its query
// where it carried one, and its Authorization.
type dispatchCall struct{ method, path, authorization string }

// dispatchStandIn answers the judge's reads of Dispatch — the issue, its spec and its plan on the
// v2 artifact list, the asks on it, and the ask a reason cites — and records every request it got
// so a test can see which routes the judge called and what it presented.
type dispatchStandIn struct {
	server *httptest.Server

	mu    sync.Mutex
	calls []dispatchCall
	// issueStatus, specStatus, planStatus, asksStatus and askStatus are what each route
	// answers, and issue, spec, plan, asks and ask the JSON it answers with when that status
	// is 200. spec and plan are the document's row of the v2 artifact list (documentRow), nil
	// for an issue that holds no such document, which the list answers as no row; asks are the
	// rows of the issue's v2 asks list, which it answers a page of at a time (listPage), those
	// in the state the read names alone (askRows).
	issueStatus, specStatus, planStatus, asksStatus, askStatus int
	issue, spec, plan, ask                                     map[string]any
	asks                                                       []any
	// pageSize, when not 0, is the most rows one page of a v2 list holds, whatever limit the
	// read asked for, which is how a test serves a list over several pages.
	pageSize int
	// issueRaw, specRaw, planRaw and askRaw, when not empty, are each written as that route's
	// whole 200 body in place of the value above, and asksRaw, when it holds the read's offset,
	// the asks page at that offset, which is how a test serves a captured answer of Dispatch's
	// (testdata/dispatch) or drives an answer that is no JSON object.
	issueRaw, specRaw, planRaw, askRaw string
	asksRaw                            map[int]string
	// delay holds each answer back, which is how a test spends the Dispatch phase's
	// bound. A read the judge gave up on ends the handler at once, so a stand-in told to
	// wait longer than the bound never keeps the server from closing.
	delay time.Duration
	// answerAt, when set, is when the issue read and the issue's other three reads answer, in
	// place of delay: it is given how many of them came before (0 for the first) and answers a
	// moment on the stand-in's clock. The ask read keeps delay. A test that places each read at
	// a fixed point of the phase keeps each read's moment its own, where a delay per read would
	// place each after the one before it.
	answerAt func(earlier int) time.Time
	// phaseReads is how many of the issue's reads came so far, which answerAt is given.
	phaseReads int
	// clock is what delay and answerAt are waited on, the wall clock when nil (standInWait).
	clock clock.Clock
}

// newDispatch is a Dispatch holding one issue of testProject, testIssue, in status, with a spec
// document no review approved, no plan and no ask answered on it, and the ask on it that
// testApprover answered, which a reason cites.
func newDispatch(t *testing.T, status, markdown string) *dispatchStandIn {
	t.Helper()
	d := &dispatchStandIn{
		issueStatus: http.StatusOK, specStatus: http.StatusOK, planStatus: http.StatusOK,
		asksStatus: http.StatusOK, askStatus: http.StatusOK,
		issue: map[string]any{"key": testIssue, "title": "The broker's model judge", "status": status,
			"project": testProject, "number": 1353},
		spec: documentRow(specSlug, "spec.md", markdown, 12, map[string]any{"state": "draft", "latest_version": 12}),
		asks: []any{},
		ask:  answeredAsk(),
	}
	d.server = httptest.NewServer(http.HandlerFunc(d.serve))
	t.Cleanup(d.server.Close)
	return d
}

// documentRow is one document's row of the v2 artifact list read with include=text, as
// api.artifactV2 answers it: its slug and name, its markdown and the version that markdown is,
// and its approval (model.ArtifactApproval).
func documentRow(slug, name, markdown string, version int, approval map[string]any) map[string]any {
	return map[string]any{
		"id": "5e1f0c2a-7b3d-4a9e-8c6f-0d1e2f3a4b5c", "issue_key": testIssue, "project": testProject,
		"name": name, "slug": slug, "kind": "doc",
		"markdown": markdown, "version": version, "token": "sha256:standin", "unsettled": false,
		"approval": approval,
	}
}

// askField sets one field of the ask this stand-in answers with, and askAnswerField one field of
// that ask's answer, so a test says only how its own case differs from an answered ask.
func (d *dispatchStandIn) askField(name string, value any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ask["ask"].(map[string]any)[name] = value
}

func (d *dispatchStandIn) askAnswerField(name string, value any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ask["ask"].(map[string]any)["answer"].(map[string]any)[name] = value
}

// includedPageMax is the largest page a v2 list answers with include=text, which renders each
// listed row whole (api.includedPageMax): a read that names a larger limit is refused 400
// INVALID_LIMIT, and one that names none reads a page of this many.
const includedPageMax = 20

// listPage is the page of rows a v2 list answers for the read's limit and offset, at most
// pageSize rows when pageSize is not 0, as {items, total, limit, offset}.
func listPage(rows []any, query url.Values, pageSize int) map[string]any {
	limit, _ := strconv.Atoi(query.Get("limit"))
	if limit < 1 {
		limit = 50
		if query.Get("include") == "text" {
			limit = includedPageMax
		}
	}
	if pageSize > 0 {
		limit = min(limit, pageSize)
	}
	offset, _ := strconv.Atoi(query.Get("offset"))
	offset = max(offset, 0)
	items := append([]any{}, rows[min(offset, len(rows)):min(offset+limit, len(rows))]...)
	return map[string]any{"items": items, "total": len(rows), "limit": limit, "offset": offset}
}

// askRows is the rows of the issue's asks list in the state the read names, as Dispatch picks
// them by state: every row for all or for none.
func askRows(rows []any, state string) []any {
	if state == "" || state == "all" {
		return rows
	}
	var kept []any
	for _, row := range rows {
		if row.(map[string]any)["state"] == state {
			kept = append(kept, row)
		}
	}
	return kept
}

// documentRows is the v2 artifact list's rows for one slug: the document's row, or no row for an
// issue that holds none.
func documentRows(row map[string]any) []any {
	if row == nil {
		return nil
	}
	return []any{row}
}

func (d *dispatchStandIn) serve(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	path := r.URL.Path
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	d.calls = append(d.calls, dispatchCall{r.Method, path, r.Header.Get("Authorization")})
	var body any = d.issue
	status, delay, raw, clk := d.issueStatus, d.delay, d.issueRaw, d.clock
	query := r.URL.Query()
	ask := false
	switch {
	case strings.HasPrefix(r.URL.Path, "/api/v2/issues/") && strings.HasSuffix(r.URL.Path, "/artifacts"):
		status, body, raw = d.specStatus, listPage(documentRows(d.spec), query, d.pageSize), d.specRaw
		if query.Get("slug") == planSlug {
			status, body, raw = d.planStatus, listPage(documentRows(d.plan), query, d.pageSize), d.planRaw
		}
	case strings.HasPrefix(r.URL.Path, "/api/v2/issues/") && strings.HasSuffix(r.URL.Path, "/asks"):
		offset, _ := strconv.Atoi(query.Get("offset"))
		status, body, raw = d.asksStatus, listPage(askRows(d.asks, query.Get("state")), query, d.pageSize), d.asksRaw[offset]
	case strings.HasPrefix(r.URL.Path, "/api/v1/asks/"):
		status, body, raw = d.askStatus, d.ask, d.askRaw
		ask = true
	}
	refusal := `{"error":{"code":"REFUSED","message":"the stand-in refuses"}}`
	if limit, err := strconv.Atoi(query.Get("limit")); err == nil && query.Get("include") == "text" && limit > includedPageMax {
		status = http.StatusBadRequest
		refusal = `{"code":"INVALID_LIMIT","error":"limit must be one integer from 1 to 20 with include=text, which renders each listed row"}`
	}
	answerAt := d.answerAt
	earlier := d.phaseReads
	if !ask {
		d.phaseReads++
	}
	// The body is encoded under the lock, so a test that changes the stand-in's values while a
	// read is in flight changes no map this answer is still reading.
	encoded, err := json.Marshal(body)
	d.mu.Unlock()
	if err != nil {
		panic(err)
	}
	if answerAt != nil && !ask {
		delay = answerAt(earlier).Sub(standInClock(clk).Now())
	}
	if !standInWait(r.Context(), clk, delay) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if status != http.StatusOK {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, refusal)
		return
	}
	if raw != "" {
		_, _ = io.WriteString(w, raw)
		return
	}
	_, _ = w.Write(encoded)
}

func (d *dispatchStandIn) got() []dispatchCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]dispatchCall(nil), d.calls...)
}

// askReads is how many ask reads this stand-in got, which is what a test of a shared secret —
// whose approver is nobody — reads to see that the judge asked Dispatch about no ask at all.
func (d *dispatchStandIn) askReads() int {
	reads := 0
	for _, call := range d.got() {
		if strings.HasPrefix(call.path, "/api/v1/asks/") {
			reads++
		}
	}
	return reads
}

// modelStandIn is a model endpoint speaking Chat Completions: it answers each call with the same
// reply and records every request body, so a test can read the data object the judge sent, and
// every Authorization, so a test can read which bearer the judge presented.
type modelStandIn struct {
	server *httptest.Server

	mu sync.Mutex
	// bodies are the request bodies it got, in order, and authorizations each one's
	// Authorization header.
	bodies         [][]byte
	authorizations []string
	// status, when it is not 0 or 200, is answered in place of a reply, with retryAfter, when
	// it is not empty, as its Retry-After; reply is the assistant content the stream carries.
	// delay holds the answer back, which is how a test spends a bound: a delay past the
	// call's bound is a model that never answers, whose handler waits until its request ends.
	status     int
	retryAfter string
	reply      string
	delay      time.Duration
	tokens     chatTokens
	// replies, when it names the one key a call decides, is that call's reply in place of reply,
	// so a test can have one key's call grant and another's deny; delays, the same for delay, so
	// one key's call can run past the model's bound while another's answers.
	replies map[string]string
	delays  map[string]time.Duration
	// obey, when set, answers each call as a model that obeys every guidance in its prompt
	// would (proxyrulestest.ObeyedVerdict), in place of reply.
	obey bool
	// clock is what delay and delays are waited on, the wall clock when nil (standInWait).
	clock clock.Clock
}

// chatTokens are the counts the stand-in's usage chunk reports.
type chatTokens struct{ prompt, completion, cached, reasoning int }

func newModel(t *testing.T, reply string) *modelStandIn {
	t.Helper()
	m := &modelStandIn{reply: reply, tokens: chatTokens{prompt: 1200, completion: 48, cached: 0, reasoning: 7}}
	m.server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.server.Close)
	return m
}

// verdictReply is the JSON object a model answers the judge's schema with.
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

// chatStream is the event stream Chat Completions sends for one reply: the role, the content in
// one delta, the finish reason, the usage chunk and the line that ends it.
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

func (m *modelStandIn) asked() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.bodies)
}

// presented is the Authorization of every call the model got, in order.
func (m *modelStandIn) presented() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.authorizations...)
}

// data is the Data object the judge sent with its first call, read back out of the user message.
func (m *modelStandIn) data(t *testing.T) Data {
	t.Helper()
	every := m.everyData(t)
	if len(every) == 0 {
		t.Fatal("the model was never asked, so it got no data")
	}
	return every[0]
}

// everyData is the Data object of every call the model got, in the order the calls arrived.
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

// callBodies is the raw body of every call the model got, in order.
func (m *modelStandIn) callBodies() [][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([][]byte(nil), m.bodies...)
}

// callData reads the Data object back out of one Chat Completions request body's user message.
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

// contentText is a chat message's text, whether the provider shape carried it as one string or
// as a list of parts.
func contentText(t *testing.T, content json.RawMessage) string {
	t.Helper()
	text, err := messageText(content)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// messageText is contentText for a caller with no t: the text, or why there is none.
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

// fakeBroker is cipherd as the judge sees it (Broker): the held answer of each request a test
// makes, with the facts its fields give each name, as cipherd reads them for the answer
// (requests.Machine.JudgeHeld, through JudgePolicy and JudgeProject); the request read again before
// the model; and every verdict the judge posted, which it answers as cipherd's commit would (act).
type fakeBroker struct {
	mu sync.Mutex
	// policy is the live policy whose tags give each name its judge seconds and guidance.
	policy *policy.Current
	// decision, withheld, admin and policyErr are the policy facts each name gets, as
	// JudgePolicy answered them. withheldName, when set, is the one name withheld is true for,
	// which is how a test withholds one key of several; automaticName is the one name the policy
	// answers automatic for, and deniedName the one it answers deny for.
	decision                                policy.Decision
	withheld                                bool
	withheldName, automaticName, deniedName string
	admin                                   bool
	policyErr                               error
	// private and projectErr are the project facts each name gets, as JudgeProject answered them.
	private    bool
	projectErr error
	// projects are the projects the requester's credential names, which every held answer gives
	// (wire.JudgeHeldRecord.Projects): testIssue's project, testProject, unless a test says otherwise,
	// so a request naming testIssue passes the issue check. nil is a credential naming none.
	projects []string
	// state and stateErr are what Record answers: a state other than pending is a record cipherd
	// no longer holds (ErrNotHolding), and stateErr an error; recordReads is each record Record
	// was asked for. gone is each record cipherd holds no longer, which no page holds either.
	state       string
	stateErr    error
	recordReads []string
	gone        map[string]bool
	// onRecord, when set, runs as Record is asked, before it reads the facts, so a test can move
	// them between the held answer and the read again.
	onRecord func()
	// made is each request the fake answered, by record, which Record answers again on the facts
	// as they are then; holding the requests its pages answer, in record id order, pageSize at a
	// time (requests.JudgeHeldPage when 0); testStore its pages' test_store; and afters each
	// ?after= a page was read with.
	made      map[string]pendingRequest
	holding   []pendingRequest
	pageSize  int
	testStore bool
	afters    []string
	// postTakes is how long a verdict's post takes before cipherd answers, on clock: one whose
	// context ends first answers ErrNoAnswer. postErr is what a post answers in place of its
	// verdict, and answer the verdict it answers, act's when empty. onPost, when set, runs as a
	// post lands, before it answers.
	postTakes time.Duration
	postErr   error
	answer    string
	onPost    func()
	// clock is what postTakes is waited on, the wall clock when nil (standInWait).
	clock clock.Clock
	// posted is every verdict the judge posted, in order.
	posted []wire.JudgeVerdict
}

func newBroker() *fakeBroker {
	return &fakeBroker{
		decision: policy.Decision{Outcome: policy.Approval, Approver: testApprover},
		state:    "pending", gone: map[string]bool{}, made: map[string]pendingRequest{},
		projects: []string{testProject},
	}
}

// record is p as the held answer answers it, on the fake's facts now, and kept for Record.
func (f *fakeBroker) record(p pendingRequest) wire.JudgeHeldRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.made[p.RecordID] = p
	return f.recordLocked(p)
}

// request is record's answer as a run reads it.
func (f *fakeBroker) request(p pendingRequest) request { return newRequest(f.record(p)) }

// recordLocked is record with f.mu held. Each name's policy facts are as JudgePolicy answers
// them: the policy folds a withheld name into its outcome, so a withheld name the policy would
// give at once comes back as its approval, with the withheld flag beside it.
func (f *fakeBroker) recordLocked(p pendingRequest) wire.JudgeHeldRecord {
	set := f.policy.Get()
	rec := wire.JudgeHeldRecord{
		RecordID: p.RecordID, RequestID: p.RequestID, Names: slices.Clone(p.Secrets), Reason: p.Reason, Approver: p.Approver,
		Requester: wire.JudgeRequester{EnrollmentID: p.EnrollmentID, SessionID: p.SessionID}, Projects: append([]string{}, f.projects...), Target: p.Target,
		LifetimeSeconds: p.LifetimeSeconds, HoldEnds: p.HoldEnds, Keys: []wire.JudgeKey{}, Checks: []wire.JudgeKeyChecks{},
		ScopeDigest:    requests.ScopeDigest(set, p.RecordID, p.Secrets, p.LifetimeSeconds, record.Target{}),
		PolicyRevision: set.Head.Revision,
	}
	for _, name := range p.Secrets {
		seconds, judged := set.JudgeSeconds(name)
		secret := set.Secrets[name]
		key := wire.JudgeKey{Name: name, Tier: secret.Tier, Guidance: secret.Guidance, GuidanceDigest: Digest([]byte(secret.Guidance)), TargetKind: secret.TargetKind}
		if judged {
			key.Tier, key.MaxGrantSeconds = wire.JudgeTier, int64(seconds)
		}
		rec.Keys = append(rec.Keys, key)
		facts := wire.JudgeKeyChecks{Name: name, Decided: slices.Contains(p.Decided, name), JudgeSeconds: int64(seconds)}
		if f.policyErr != nil {
			facts.PolicyError = f.policyErr.Error()
		} else {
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
			facts.Outcome, facts.Withheld, facts.Admin = decision.Outcome, withheld, f.admin
		}
		if f.projectErr != nil {
			facts.ProjectError = f.projectErr.Error()
		} else {
			facts.Private = f.private
		}
		rec.Checks = append(rec.Checks, facts)
	}
	return rec
}

// Held answers the page of holding past after, as cipherd's held answer pages its set.
func (f *fakeBroker) Held(_ context.Context, after string) (wire.JudgeHeldResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.afters = append(f.afters, after)
	size := cmp.Or(f.pageSize, requests.JudgeHeldPage)
	held := slices.SortedFunc(slices.Values(f.holding), func(a, b pendingRequest) int { return strings.Compare(a.RecordID, b.RecordID) })
	page := wire.JudgeHeldResponse{Records: []wire.JudgeHeldRecord{}, TestStore: f.testStore}
	for _, p := range held {
		if p.RecordID <= after || f.gone[p.RecordID] {
			continue
		}
		f.made[p.RecordID] = p
		page.Records = append(page.Records, f.recordLocked(p))
		if len(page.Records) == size {
			page.NextAfter = p.RecordID
			break
		}
	}
	return page, nil
}

// Record answers the record the fake made, on its facts now, and ErrNotHolding for one cipherd
// holds no longer.
func (f *fakeBroker) Record(_ context.Context, recordID string) (wire.JudgeHeldRecord, error) {
	f.mu.Lock()
	f.recordReads = append(f.recordReads, recordID)
	onRecord := f.onRecord
	f.mu.Unlock()
	if onRecord != nil {
		onRecord()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p, made := f.made[recordID]
	switch {
	case f.stateErr != nil:
		return wire.JudgeHeldRecord{}, f.stateErr
	case !made || f.gone[recordID] || f.state != "pending":
		return wire.JudgeHeldRecord{}, fmt.Errorf("%w: the request is %s", ErrNotHolding, f.state)
	}
	return f.recordLocked(p), nil
}

// Verdict keeps v and answers it as cipherd's commit would (act), or as answer or postErr say.
func (f *fakeBroker) Verdict(ctx context.Context, v wire.JudgeVerdict) (wire.JudgeVerdictResponse, error) {
	f.mu.Lock()
	takes, clk := f.postTakes, f.clock
	f.mu.Unlock()
	if !standInWait(ctx, clk, takes) {
		return wire.JudgeVerdictResponse{}, fmt.Errorf("%w: %w", ErrNoAnswer, ctx.Err())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posted = append(f.posted, v)
	if f.onPost != nil {
		f.onPost()
	}
	if f.postErr != nil {
		return wire.JudgeVerdictResponse{}, f.postErr
	}
	return wire.JudgeVerdictResponse{Verdict: cmp.Or(f.answer, act(v, f.made[v.RecordID].Decided))}, nil
}

// act is what cipherd makes of v, read as its commit reads a verdict (requests' actOf): a hand-over
// hands the request to its person; a check failed for good, or a key's deny, refuses it; a grant of
// exactly the keys the request needs a decision for (decided) grants it; and anything else hands
// it over.
func act(v wire.JudgeVerdict, decided []string) string {
	if v.Outcome == wire.VerdictHandOver {
		return requests.JudgedHandedOver
	}
	for _, c := range v.Checks {
		if !c.Passed && c.Final {
			return requests.JudgedRefused
		}
	}
	if slices.ContainsFunc(v.Keys, func(k wire.JudgeVerdictKey) bool { return k.Word == wire.VerdictDeny }) {
		return requests.JudgedRefused
	}
	granted := make([]string, 0, len(v.Keys))
	for _, k := range v.Keys {
		if k.Word != wire.VerdictGrant {
			return requests.JudgedHandedOver
		}
		granted = append(granted, k.Name)
	}
	if len(granted) == 0 || !slices.Equal(slices.Sorted(slices.Values(granted)), slices.Sorted(slices.Values(decided))) {
		return requests.JudgedHandedOver
	}
	return requests.JudgedGranted
}

// verdicts is every verdict the judge posted, in order.
func (f *fakeBroker) verdicts() []wire.JudgeVerdict {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.posted)
}

// rows is what the judge's verdicts came to: those cipherd would grant, and those it would hand to
// the request's person.
func (f *fakeBroker) rows() (granted, handedOver []wire.JudgeVerdict) {
	for _, v := range f.class() {
		switch v.act {
		case requests.JudgedGranted:
			granted = append(granted, v.JudgeVerdict)
		case requests.JudgedHandedOver:
			handedOver = append(handedOver, v.JudgeVerdict)
		}
	}
	return granted, handedOver
}

// refused is every verdict cipherd would refuse the request on.
func (f *fakeBroker) refused() []wire.JudgeVerdict {
	var refused []wire.JudgeVerdict
	for _, v := range f.class() {
		if v.act == requests.JudgedRefused {
			refused = append(refused, v.JudgeVerdict)
		}
	}
	return refused
}

// classed is one posted verdict and what cipherd makes of it.
type classed struct {
	wire.JudgeVerdict
	act string
}

func (f *fakeBroker) class() []classed {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]classed, 0, len(f.posted))
	for _, v := range f.posted {
		out = append(out, classed{v, act(v, f.made[v.RecordID].Decided)})
	}
	return out
}

// reads is each record Record was asked for, in order.
func (f *fakeBroker) reads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.recordReads)
}

// tokenFile writes a projected token for the Dispatch stand-in to read back.
func tokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

// admittedOf is an admitted-keys file that names every judge key set serves, under its guidance
// there, for testModel and this judge's prompt.
func admittedOf(set *policy.Set) *Admitted {
	a := &Admitted{keys: map[string]AdmittedKey{}}
	for name, secret := range set.Secrets {
		if _, judged := set.JudgeSeconds(name); judged {
			a.keys[name] = AdmittedKey{Name: name, GuidanceDigest: Digest([]byte(secret.Guidance)), Model: testModel, PromptDigest: PromptDigest()}
		}
	}
	return a
}

// testOptions judges with the three stand-ins, under the policy whose tags give the judge
// testSecret, every judge key of which the admitted-keys file names.
func testOptions(t *testing.T, d *dispatchStandIn, m *modelStandIn, b *fakeBroker) Options {
	t.Helper()
	b.policy = testPolicy(t)
	return Options{
		Broker:   b,
		Dispatch: Dispatch{BaseURL: d.server.URL, Account: ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", tokenFile(t, "projected-token")), HTTP: d.server.Client()},
		Model: Model{
			ID: testModel,
			Endpoint: agentloop.Endpoint{
				Kind: agentloop.OpenAIChat, BaseURL: m.server.URL,
				Token: func(context.Context) (string, error) { return "gateway-token", nil },
			},
		},
		Admitted: admittedOf(b.policy.Get()),
	}
}

// retag gives b and opts the policy cur, the admitted-keys file naming its judge keys as it
// serves them.
func retag(b *fakeBroker, opts *Options, cur *policy.Current) {
	b.mu.Lock()
	b.policy = cur
	b.mu.Unlock()
	opts.Admitted = admittedOf(cur.Get())
}

// onFake is testOptions on one fake clock: the three stand-ins wait on it and the Runner arms
// each bound it arms itself on it (Options.Clock), so a test moves time past a bound only once the
// code has armed it, and no load on the machine moves a bound or a wait. The fake stands at a
// fixed moment until the test moves it.
func onFake(t *testing.T, d *dispatchStandIn, m *modelStandIn, b *fakeBroker) (*clocktest.Fake, Options) {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC))
	d.mu.Lock()
	d.clock = fake
	d.mu.Unlock()
	m.mu.Lock()
	m.clock = fake
	m.mu.Unlock()
	b.mu.Lock()
	b.clock = fake
	b.mu.Unlock()
	opts := testOptions(t, d, m, b)
	opts.Clock = fake
	return fake, opts
}

// standInClock is a stand-in's clock: c, or the wall clock when c is nil, as it is for every
// test that does not run on a fake (onFake).
func standInClock(c clock.Clock) clock.Clock { return cmp.Or[clock.Clock](c, clock.Real()) }

// standInWait is a stand-in's wait of d on c (standInClock), cut short when ctx, the context of
// the request it answers, ends first; it reports whether d passed. A wait of zero or less passes
// at once. The clock's Sleep stops the timer it arms when ctx ends first, so a wait the judge
// gave up on leaves nothing pending on a fake clock for the test's reading of what is armed to see.
func standInWait(ctx context.Context, c clock.Clock, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	return standInClock(c).Sleep(ctx, d) == nil
}

// armedAt is how many of armed, the deadlines pending on a fake clock, fall at at.
func armedAt(armed []time.Time, at time.Time) int {
	n := 0
	for _, deadline := range armed {
		if deadline.Equal(at) {
			n++
		}
	}
	return n
}

// theOneRow is the single verdict a run posted, which cipherd hands to the request's person — a
// run that decided nothing — and fails when the run posted anything else, a refusal included.
func theOneRow(t *testing.T, b *fakeBroker) wire.JudgeVerdict {
	t.Helper()
	granted, handedOver := b.rows()
	refused := b.refused()
	if len(granted) != 0 || len(handedOver) != 1 || len(refused) != 0 {
		t.Fatalf("the run posted %d grants, %d hand-overs and %d refusals; want one hand-over and nothing else", len(granted), len(handedOver), len(refused))
	}
	return handedOver[0]
}

// theOneRefusal is the single verdict a run posted, which cipherd refuses the request on — the
// judge's final no — and fails when the run posted anything else.
func theOneRefusal(t *testing.T, b *fakeBroker) wire.JudgeVerdict {
	t.Helper()
	granted, handedOver := b.rows()
	refused := b.refused()
	if len(granted) != 0 || len(handedOver) != 0 || len(refused) != 1 {
		t.Fatalf("the run posted %d grants, %d hand-overs and %d refusals; want one refusal and nothing else", len(granted), len(handedOver), len(refused))
	}
	// A pre-model refusal must carry a final failed check; a model refusal a denying key.
	v := refused[0]
	if len(v.Calls) == 0 {
		if failed := decidingFailure(v.Checks); failed == nil || !failed.Final {
			t.Fatalf("the pre-model refusal has no final failed check: %+v", v)
		}
	} else if !slices.ContainsFunc(v.Keys, func(k wire.JudgeVerdictKey) bool { return k.Word == wire.VerdictDeny }) {
		t.Fatalf("the model refusal has no denying key: %+v", v)
	}
	return v
}

// failedCheck is the check a verdict reports as the one the run ended at (decidingFailure): the
// first that failed for good, else the first that failed, and "" when every check it names passed.
func failedCheck(t *testing.T, v wire.JudgeVerdict) string {
	t.Helper()
	if c := decidingFailure(v.Checks); c != nil {
		return c.Check
	}
	return ""
}

// failedDetail is what that same check of a verdict says it read, and "" when every check passed.
// It is the sentence GET /v1/grant-log then serves a person, so a test that must tell two failures
// of one check apart reads it rather than the check's name.
func failedDetail(t *testing.T, v wire.JudgeVerdict) string {
	t.Helper()
	if c := decidingFailure(v.Checks); c != nil {
		return c.Detail
	}
	return ""
}

// asked is whether the run that posted v asked the model: a verdict that carries its calls.
func asked(v wire.JudgeVerdict) bool { return len(v.Calls) > 0 }

// onlyCall is the one call of a verdict, for a request with one judge key.
func onlyCall(t *testing.T, v wire.JudgeVerdict) wire.JudgeCall {
	t.Helper()
	if len(v.Calls) != 1 {
		t.Fatalf("the verdict lists calls %+v; want the one call of a one-key request", v.Calls)
	}
	return v.Calls[0]
}

// callsByKey is each call of a verdict by its key.
func callsByKey(v wire.JudgeVerdict) map[string]wire.JudgeCall {
	calls := map[string]wire.JudgeCall{}
	for _, c := range v.Calls {
		calls[c.Key] = c
	}
	return calls
}

// keyReason is the reason the verdict gives for key, as its key's entry holds it.
func keyReason(v wire.JudgeVerdict, key string) string {
	for _, k := range v.Keys {
		if k.Name == key {
			return k.Reason
		}
	}
	return ""
}

// testSpec is a spec document with both of the sections the extract reads.
const testSpec = `## Summary

The broker's model judge decides what the rules allow it.

## Problem

People wait.

## Requirements

**R1.** It never denies.

## Verification

Checks live elsewhere.
`

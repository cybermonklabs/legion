package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The ask repeat check's tests (R1 and R2 on the server). Each case seeds answered asks with a
// person answering through the answer route and drives the four ask routes as an agent session
// (recorded Kind "session"), reading the refusal bar from askRepeatRefuseScore and wire shapes
// through HTTP.

const (
	askRepeatSession = "ses_askrepeat00001"
	askRepeatQ1      = "Should the astrolabe calibration offset be persisted across gnomon reseats during observatory runs?"
	askRepeatQ2      = "Should orchard weighbridge crates be buffered offline when the loading dock loses power?"
)

// askRepeatWords is 25 distinct nonsense words, one lexeme each (no digits, no stop words, no
// shared English stems), up to relatedTermLimit (25).
var askRepeatWords = []string{
	"zymurgy", "astrolabe", "gnomon", "weighbridge", "quorvex", "tanbrim", "velduct", "harnolo",
	"pelmaris", "corvanth", "dulrique", "mirabant", "sellowy", "framtoss", "glovence", "pardwell",
	"thrinbeck", "ulvarone", "wexlimb", "yarrowstan", "zepharine", "brantwick", "clovermast",
	"driftkell", "marneth",
}

// askRepeatCandidateWire is model.AskRepeatCandidate on the wire.
type askRepeatCandidateWire struct {
	Kind       string `json:"kind"`
	Ref        string `json:"ref"`
	Heading    string `json:"heading,omitempty"`
	Occurrence int    `json:"occurrence,omitempty"`
	Href       string `json:"href"`
	Question   string `json:"question"`
	Answer     string `json:"answer"`
	AnsweredAt string `json:"answered_at"`
	AnsweredBy string `json:"answered_by"`
}

// askRepeatRefusalWire is the 409 POSSIBLE_REPEAT body on /api/v1 and /api/v2.
type askRepeatRefusalWire struct {
	Candidates []askRepeatCandidateWire `json:"candidates"`
	Code       string                   `json:"code"`
	Error      string                   `json:"error"`
}

// forcedAskMatchWire is one entry of forced.past on ask.opened and on ask reads.
type forcedAskMatchWire struct {
	Kind       string `json:"kind"`
	Ref        string `json:"ref"`
	Heading    string `json:"heading,omitempty"`
	Occurrence int    `json:"occurrence,omitempty"`
}

// forcedAskWire is the forced object on ask.opened and on GET /api/v1/asks/{id} and /api/v2/asks/{id}.
type forcedAskWire struct {
	Past    []forcedAskMatchWire `json:"past"`
	NotMade bool                 `json:"not_made,omitempty"`
}

// askSuggestionsWire is advice.suggestions on an ask create answer.
type askSuggestionsWire struct {
	Outcome       string                   `json:"outcome"`
	NearCopyCheck string                   `json:"near_copy_check"`
	AskedPast     []askRepeatCandidateWire `json:"asked_past"`
}

// askCreateWire is the common fields of a 201 ask create answer.
type askCreateWire struct {
	ID     string `json:"id"`
	Advice *struct {
		Suggestions *askSuggestionsWire `json:"suggestions"`
	} `json:"advice"`
}

// askNearCopyCandidateWire is one candidate on a near_copy_checks row.
type askNearCopyCandidateWire struct {
	Key        string  `json:"key"`
	Title      string  `json:"title"`
	Score      float64 `json:"score"`
	Kind       string  `json:"kind"`
	Occurrence int     `json:"occurrence,omitempty"`
	Project    string  `json:"project,omitempty"`
}

// askNearCopyCheckWire is one row of GET /api/v1/near-copy-checks, /api/v1/near-copy-checks/{id},
// /api/v2/projects/{key}/near-copy-checks and /api/v2/near-copy-checks/{id}.
type askNearCopyCheckWire struct {
	ID                   string                     `json:"id"`
	Project              string                     `json:"project"`
	Kind                 string                     `json:"kind"`
	ActorKind            string                     `json:"actor_kind"`
	ActorID              string                     `json:"actor_id"`
	Outcome              string                     `json:"outcome"`
	Reason               *string                    `json:"reason"`
	Force                bool                       `json:"force"`
	Title                string                     `json:"title"`
	Spec                 *string                    `json:"spec"`
	Parent               *string                    `json:"parent"`
	Issue                *string                    `json:"issue"`
	Ask                  *string                    `json:"ask"`
	Artifact             *string                    `json:"artifact"`
	Candidates           []askNearCopyCandidateWire `json:"candidates"`
	RestrictedCandidates []askNearCopyCandidateWire `json:"restricted_candidates"`
	RefuseScore          float64                    `json:"refuse_score"`
	ReadMS               *int                       `json:"read_ms"`
	ReadStage            *string                    `json:"read_stage"`
}

// askNearCopyPageV1Wire is GET /api/v1/near-copy-checks.
type askNearCopyPageV1Wire struct {
	Project   string                 `json:"project"`
	Checks    []askNearCopyCheckWire `json:"checks"`
	NextAfter *string                `json:"next_after"`
}

// askNearCopyPageV2Wire is GET /api/v2/projects/{key}/near-copy-checks.
type askNearCopyPageV2Wire struct {
	Items []askNearCopyCheckWire `json:"items"`
	Total int                    `json:"total"`
}

// askRepeatRig drives a test server configured with nearCopyVerdictOptions and a stub secrets
// broker on a controllable verifier clock.
type askRepeatRig struct {
	*brokerTokenRig
	caller        *brokerCaller
	verifierClock *clocktest.Fake
}

func newAskRepeatRig(t *testing.T) *askRepeatRig {
	t.Helper()
	return newAskRepeatRigWith(t, nearCopyVerdictOptions(t))
}

func newAskRepeatRigWith(t *testing.T, opts testServerOptions) *askRepeatRig {
	t.Helper()
	vClock := clocktest.New(time.Now())
	rig := newBrokerTokenRigOn(t, opts, func(o *ciphertoken.Options) {
		o.Now = vClock.Now
	})
	return &askRepeatRig{
		brokerTokenRig: rig,
		caller:         newBrokerCaller(t),
		verifierClock:  vClock,
	}
}

// brokerAnswer is what the stub broker says of a token that acts as person for session and lists
// projects: the dev box session's shape (project scope person), whose list carries the private
// projects it reads. A named token names one project at most, and the verifier refuses one
// naming two. The list is sorted and holds each key once, as the broker writes it.
func (r *askRepeatRig) brokerAnswer(session, person string, projects []string) ciphertoken.Introspection {
	answer := personScopedTokenAnswer(r.caller.jkt)
	answer.Session = session
	answer.Person = person
	answer.Projects = slices.Compact(slices.Sorted(slices.Values(projects)))
	return answer
}

// brokerToken registers a broker token that acts as person for session and lists projects, and
// returns the token string.
func (r *askRepeatRig) brokerToken(session, person string, projects ...string) string {
	token := "ask-repeat-broker-" + uuid.NewString()
	r.broker.Says(token, r.brokerAnswer(session, person, projects))
	return token
}

// updateBrokerProjects changes the list the stub broker says token holds and advances the
// verifier's cache clock past AffirmativeCacheTTL, so the next request asks the broker afresh.
func (r *askRepeatRig) updateBrokerProjects(token, session, person string, projects ...string) {
	r.broker.Says(token, r.brokerAnswer(session, person, projects))
	r.verifierClock.Set(r.verifierClock.Now().Add(ciphertoken.AffirmativeCacheTTL + time.Second))
}

func (r *askRepeatRig) asBroker(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return r.serve(r.caller.presenting(t, method, path, token, body))
}

func (r *askRepeatRig) asBrokerKeyed(t *testing.T, token, key, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	req := r.caller.presenting(t, method, path, token, body)
	if key != "" {
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return r.serve(req)
}

func (r *askRepeatRig) makeProjectPrivate(t *testing.T, project, owner string) {
	t.Helper()
	ctx := context.Background()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin visibility write for %s: %v", project, err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: owner}
	if _, _, err := access.SetOwner(ctx, tx, r.deps.Events, project, owner, by); err != nil {
		t.Fatalf("set owner of %s to %s: %v", project, owner, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, r.deps.Events, project, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit visibility write for %s: %v", project, err)
	}
}

func askSessionRequest(t *testing.T, handler http.Handler, method, path string, body any, token, key string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode request body: %v", err)
		}
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token == "" {
		token = "agent-token"
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if key != "" {
		req.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func startAskSessionRequest(t *testing.T, ctx context.Context, handler http.Handler, method, path string, body any, token string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode request body: %v", err)
	}
	req := httptest.NewRequest(method, path, bytes.NewReader(data)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	if token == "" {
		token = "agent-token"
	}
	req.Header.Set("Authorization", "Bearer "+token)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		done <- rec
	}()
	return done
}

func askBody(question string, extra map[string]any) map[string]any {
	body := map[string]any{
		"question": question,
		"actor":    map[string]any{"kind": "session", "id": askRepeatSession},
	}
	maps.Copy(body, extra)
	return body
}

func seedAskProjectAndIssue(t *testing.T, handler http.Handler, project, title, spec string) model.Issue {
	t.Helper()
	createDuplicateTestProject(t, handler, project)
	body := map[string]any{"project": project, "title": title, "force": true}
	if spec != "" {
		body["spec"] = spec
	}
	return requireCreatedIssue(t, createIssueRequest(t, handler, body))
}

func seedAskIssue(t *testing.T, handler http.Handler, project, title, parent string) model.Issue {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	return requireCreatedIssue(t, createIssueRequest(t, handler, body))
}

func seedAnsweredAskOn(t *testing.T, handler http.Handler, path, question, answerText string, extraAsk map[string]any) (askID, ref string, answered model.Ask) {
	t.Helper()
	body := map[string]any{"question": question}
	maps.Copy(body, extraAsk)
	// Seed asks as a person so seeding never triggers the session-only repeat check or adds
	// unrelated ask rows to near_copy_checks.
	created := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("seed ask at %s: status=%d body=%s", path, created.Code, created.Body.String())
	}
	askID = decodeBody[askCreateWire](t, created).ID
	ansBody := map[string]any{"text": answerText}
	answered = answerAskAsPerson(t, handler, askID, "alice", ansBody)
	ref = askRefV2(t, handler, askID)
	return askID, ref, answered
}

func answerAskAsPerson(t *testing.T, handler http.Handler, askID, login string, body map[string]any) model.Ask {
	t.Helper()
	resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", body, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("answer ask %s as %s: status=%d body=%s", askID, login, resp.Code, resp.Body.String())
	}
	return decodeBody[model.Ask](t, resp)
}

func askRefV2(t *testing.T, handler http.Handler, askID string) string {
	t.Helper()
	resp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID, nil, "alice")
	if resp.Code != http.StatusOK {
		t.Fatalf("read v2 ask %s for ref: status=%d body=%s", askID, resp.Code, resp.Body.String())
	}
	return decodeBody[struct {
		Ref string `json:"ref"`
	}](t, resp).Ref
}

func requireAskRepeatRefusal(t *testing.T, resp *httptest.ResponseRecorder) askRepeatRefusalWire {
	t.Helper()
	if resp.Code != http.StatusConflict {
		t.Fatalf("ask repeat refusal: status=%d body=%s, want 409 POSSIBLE_REPEAT", resp.Code, resp.Body.String())
	}
	if ct := resp.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("refusal Content-Type = %q, want application/json", ct)
	}
	body := decodeBody[askRepeatRefusalWire](t, resp)
	if body.Code != "POSSIBLE_REPEAT" {
		t.Fatalf("refusal code = %q, want POSSIBLE_REPEAT (body=%s)", body.Code, resp.Body.String())
	}
	if !strings.Contains(body.Error, "dispatch ask --force") {
		t.Fatalf("refusal error = %q, want it to name %q", body.Error, "dispatch ask --force")
	}
	return body
}

func requireCreatedAsk(t *testing.T, resp *httptest.ResponseRecorder) askCreateWire {
	t.Helper()
	if resp.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s, want 201", resp.Code, resp.Body.String())
	}
	return decodeBody[askCreateWire](t, resp)
}

func requireAnsweredAskCreate(t *testing.T, resp *httptest.ResponseRecorder) askCreateWire {
	t.Helper()
	created := requireCreatedAsk(t, resp)
	if created.Advice != nil && created.Advice.Suggestions != nil && created.Advice.Suggestions.NearCopyCheck != "" {
		t.Fatalf("ask %s went in unchecked: near_copy_check=%q", created.ID, created.Advice.Suggestions.NearCopyCheck)
	}
	return created
}

func askCandidateRefs(candidates []askRepeatCandidateWire) []string {
	refs := make([]string, len(candidates))
	for i, c := range candidates {
		refs[i] = c.Ref
	}
	return refs
}

type rawEventWire struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func readIssueEventsRaw(t *testing.T, handler http.Handler, issueKey, login string) []rawEventWire {
	t.Helper()
	resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events?after=0&limit=200", nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("read events of %s: status=%d body=%s", issueKey, resp.Code, resp.Body.String())
	}
	return decodeBody[[]rawEventWire](t, resp)
}

func readArtifactEventsRaw(t *testing.T, handler http.Handler, artifactID, login string) []rawEventWire {
	t.Helper()
	resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/events?after=0&limit=200", nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("read events of artifact %s: status=%d body=%s", artifactID, resp.Code, resp.Body.String())
	}
	return decodeBody[[]rawEventWire](t, resp)
}

func askOpenedPayloadFor(t *testing.T, handler http.Handler, issueKey, askID string) (map[string]any, *forcedAskWire) {
	t.Helper()
	for _, ev := range readIssueEventsRaw(t, handler, issueKey, "alice") {
		if ev.Type != "ask.opened" {
			continue
		}
		var raw map[string]any
		if err := json.Unmarshal(ev.Payload, &raw); err != nil {
			t.Fatalf("decode ask.opened payload: %v", err)
		}
		if raw["id"] != askID {
			continue
		}
		var typed struct {
			Forced *forcedAskWire `json:"forced"`
		}
		if err := json.Unmarshal(ev.Payload, &typed); err != nil {
			t.Fatalf("decode ask.opened forced: %v", err)
		}
		return raw, typed.Forced
	}
	t.Fatalf("issue %s has no ask.opened event for ask %s", issueKey, askID)
	return nil, nil
}

func countAskOpenedEvents(t *testing.T, handler http.Handler, issueKey string) int {
	t.Helper()
	n := 0
	for _, ev := range readIssueEventsRaw(t, handler, issueKey, "alice") {
		if ev.Type == "ask.opened" {
			n++
		}
	}
	return n
}

// Both versions put forced at the top level and omit it when the ask was not forced.
func readAskForcedV1(t *testing.T, resp *httptest.ResponseRecorder) (bool, *forcedAskWire) {
	t.Helper()
	return readAskForced(t, resp, "v1")
}

func readAskForcedV2(t *testing.T, resp *httptest.ResponseRecorder) (bool, *forcedAskWire) {
	t.Helper()
	return readAskForced(t, resp, "v2")
}

func readAskForced(t *testing.T, resp *httptest.ResponseRecorder, version string) (bool, *forcedAskWire) {
	t.Helper()
	if resp.Code != http.StatusOK {
		t.Fatalf("GET %s ask: status=%d body=%s", version, resp.Code, resp.Body.String())
	}
	root := decodeBody[struct {
		Forced json.RawMessage `json:"forced"`
		Ask    struct {
			Forced json.RawMessage `json:"forced"`
		} `json:"ask"`
	}](t, resp)
	if root.Ask.Forced != nil {
		t.Fatalf("GET %s ask: nested ask.forced=%s, want forced only at the top level", version, root.Ask.Forced)
	}
	if root.Forced == nil {
		return false, nil
	}
	var forced *forcedAskWire
	if err := json.Unmarshal(root.Forced, &forced); err != nil || forced == nil {
		t.Fatalf("GET %s ask: forced=%s, want an object when present (decode error: %v)", version, root.Forced, err)
	}
	return true, forced
}

// askOwnerSnapshot holds every consumer-visible artifact of an ask create so refusal tests prove
// nothing was written: asks, ask.opened events, asker follows, person's Inbox, and anchored
// document versions.
type askOwnerSnapshot struct {
	askIDs      []string
	openedIDs   []int64
	follows     int
	inboxAskIDs []string
	docVersions int
	docMarkdown string
}

func snapshotIssueAskOwner(t *testing.T, handler http.Handler, database *store.Store, issueKey, docID, askerSession, personLogin string) askOwnerSnapshot {
	t.Helper()
	var s askOwnerSnapshot
	asksResp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/asks?state=all", nil, "alice")
	if asksResp.Code != http.StatusOK {
		t.Fatalf("list asks of %s: status=%d body=%s", issueKey, asksResp.Code, asksResp.Body.String())
	}
	for _, a := range decodeBody[[]model.Ask](t, asksResp) {
		s.askIDs = append(s.askIDs, a.ID)
	}
	for _, ev := range readIssueEventsRaw(t, handler, issueKey, "alice") {
		if ev.Type == "ask.opened" {
			s.openedIDs = append(s.openedIDs, ev.ID)
		}
	}
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from ask_followers where session_id = $1`, askerSession).Scan(&s.follows); err != nil {
		t.Fatalf("count follows for %s: %v", askerSession, err)
	}
	inboxResp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, personLogin)
	if inboxResp.Code != http.StatusOK {
		t.Fatalf("read inbox of %s: status=%d body=%s", personLogin, inboxResp.Code, inboxResp.Body.String())
	}
	for _, a := range decodeBody[[]model.Ask](t, inboxResp) {
		s.inboxAskIDs = append(s.inboxAskIDs, a.ID)
	}
	if docID != "" {
		s.docVersions = len(documentVersions(t, handler, docID))
		s.docMarkdown = documentMarkdown(t, handler, docID)
	}
	return s
}

func snapshotArtifactAskOwner(t *testing.T, handler http.Handler, database *store.Store, artifactID, askerSession, personLogin string) askOwnerSnapshot {
	t.Helper()
	var s askOwnerSnapshot
	asksResp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/asks?state=all", nil, "alice")
	if asksResp.Code != http.StatusOK {
		t.Fatalf("list asks of artifact %s: status=%d body=%s", artifactID, asksResp.Code, asksResp.Body.String())
	}
	for _, a := range decodeBody[[]model.Ask](t, asksResp) {
		s.askIDs = append(s.askIDs, a.ID)
	}
	for _, ev := range readArtifactEventsRaw(t, handler, artifactID, "alice") {
		if ev.Type == "ask.opened" {
			s.openedIDs = append(s.openedIDs, ev.ID)
		}
	}
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from ask_followers where session_id = $1`, askerSession).Scan(&s.follows); err != nil {
		t.Fatalf("count follows for %s: %v", askerSession, err)
	}
	inboxResp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, personLogin)
	if inboxResp.Code != http.StatusOK {
		t.Fatalf("read inbox of %s: status=%d body=%s", personLogin, inboxResp.Code, inboxResp.Body.String())
	}
	for _, a := range decodeBody[[]model.Ask](t, inboxResp) {
		s.inboxAskIDs = append(s.inboxAskIDs, a.ID)
	}
	s.docVersions = len(documentVersions(t, handler, artifactID))
	s.docMarkdown = documentMarkdown(t, handler, artifactID)
	return s
}

func assertAskOwnerUnchanged(t *testing.T, label string, before, after askOwnerSnapshot) {
	t.Helper()
	if !slices.Equal(before.askIDs, after.askIDs) {
		t.Errorf("%s changed asks: before=%v after=%v", label, before.askIDs, after.askIDs)
	}
	if !slices.Equal(before.openedIDs, after.openedIDs) {
		t.Errorf("%s changed ask.opened events: before=%v after=%v", label, before.openedIDs, after.openedIDs)
	}
	if before.follows != after.follows {
		t.Errorf("%s changed asker follows: before=%d after=%d", label, before.follows, after.follows)
	}
	if !slices.Equal(before.inboxAskIDs, after.inboxAskIDs) {
		t.Errorf("%s changed person's inbox: before=%v after=%v", label, before.inboxAskIDs, after.inboxAskIDs)
	}
	if before.docVersions != after.docVersions || before.docMarkdown != after.docMarkdown {
		t.Errorf("%s changed anchored document: versions %d->%d", label, before.docVersions, after.docVersions)
	}
}

func askNearCopyChecksV1(t *testing.T, handler http.Handler, project, login string) askNearCopyPageV1Wire {
	t.Helper()
	resp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/near-copy-checks?project="+url.QueryEscape(project), nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET v1 near-copy-checks %s: status=%d body=%s", project, resp.Code, resp.Body.String())
	}
	return decodeBody[askNearCopyPageV1Wire](t, resp)
}

func askNearCopyChecksV2(t *testing.T, handler http.Handler, project, login string) askNearCopyPageV2Wire {
	t.Helper()
	resp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+project+"/near-copy-checks", nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET v2 near-copy-checks %s: status=%d body=%s", project, resp.Code, resp.Body.String())
	}
	return decodeBody[askNearCopyPageV2Wire](t, resp)
}

func askNearCopyRowsOfKind(rows []askNearCopyCheckWire, kind string) []askNearCopyCheckWire {
	var out []askNearCopyCheckWire
	for _, r := range rows {
		if r.Kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// barBracket picks (n, below, atOrAbove) within len(askRepeatWords) so below/n < askRepeatRefuseScore
// and atOrAbove/n >= askRepeatRefuseScore, with at least a 0.001 margin on both sides so float64
// summation never flips a verdict across any bar in (0, 1).
func barBracket(t *testing.T) (n, below, atOrAbove int) {
	t.Helper()
	bar := askRepeatRefuseScore
	if bar <= 0 || bar >= 1 {
		t.Fatalf("askRepeatRefuseScore = %v, want a fraction in (0, 1)", bar)
	}
	for candN := len(askRepeatWords); candN >= duplicateMinTerms+2; candN-- {
		k := int(math.Ceil(bar * float64(candN)))
		if k <= duplicateMinTerms || k > candN {
			continue
		}
		hi := float64(k) / float64(candN)
		lo := float64(k-1) / float64(candN)
		if hi >= bar+1e-4 && lo <= bar-1e-4 {
			return candN, k - 1, k
		}
		if k+1 <= candN && float64(k+1)/float64(candN) >= bar+1e-4 && lo <= bar-1e-4 {
			return candN, k - 1, k + 1
		}
	}
	t.Fatalf("could not bracket askRepeatRefuseScore = %v inside %d words", bar, len(askRepeatWords))
	return 0, 0, 0
}

// ---------------------------------------------------------------------------
// R1: checked before the write, on each of the four routes, nothing written
// ---------------------------------------------------------------------------

func TestCreateAskRepeatRefusesTheSameQuestionOnTheSameIssue(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "ASKS", "Observatory calibration notes",
		"Calibration notes for the astrolabe.\n\nAnchor quote target.\n")
	_, firstRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	before := snapshotIssueAskOwner(t, handler, database, issue.Key, issue.PrimaryArtifactID, askRepeatSession, "alice")
	refused := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, map[string]any{
		"anchor": map[string]any{"artifact": "spec", "quote": "Anchor quote target."},
	}), "agent-token", "")
	body := requireAskRepeatRefusal(t, refused)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != firstRef {
		t.Fatalf("candidates = %v, want [%s]", refs, firstRef)
	}
	after := snapshotIssueAskOwner(t, handler, database, issue.Key, issue.PrimaryArtifactID, askRepeatSession, "alice")
	assertAskOwnerUnchanged(t, "v1 issue ask refusal", before, after)
}

func TestCreateAskRepeatRefusesOnAProjectDocument(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "PDOC", "Observatory notes", "Observatory notes.\n")
	doc := createProjectDocument(t, handler, "PDOC", "handbook.md", "# Handbook\n\nAnchor quote target.\n")

	// Answered ask on the project document itself -> refused when repeated on the document.
	_, docAskRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/artifacts/"+doc.ID+"/asks",
		askRepeatQ1, "Keep the offset in the handbook table.", nil)
	before := snapshotArtifactAskOwner(t, handler, database, doc.ID, askRepeatSession, "alice")
	refused := askSessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/asks", askBody(askRepeatQ1, map[string]any{
		"anchor": map[string]any{"artifact": doc.Slug, "quote": "Anchor quote target."},
	}), "agent-token", "")
	body := requireAskRepeatRefusal(t, refused)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != docAskRef {
		t.Fatalf("project document repeat candidates = %v, want [%s]", refs, docAskRef)
	}
	after := snapshotArtifactAskOwner(t, handler, database, doc.ID, askRepeatSession, "alice")
	assertAskOwnerUnchanged(t, "v1 project document ask refusal", before, after)

	// Reverse direction: an answered ask on an issue of the project refuses a repeat on the project document.
	_, issueAskRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ2, "Buffer weighbridge crates locally until dock power returns.", nil)
	before2 := snapshotArtifactAskOwner(t, handler, database, doc.ID, askRepeatSession, "alice")
	refused2 := askSessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/asks", askBody(askRepeatQ2, nil), "agent-token", "")
	body2 := requireAskRepeatRefusal(t, refused2)
	if refs := askCandidateRefs(body2.Candidates); len(refs) != 1 || refs[0] != issueAskRef {
		t.Fatalf("document ask repeating issue answer: candidates = %v, want [%s]", refs, issueAskRef)
	}
	after2 := snapshotArtifactAskOwner(t, handler, database, doc.ID, askRepeatSession, "alice")
	assertAskOwnerUnchanged(t, "v1 project document ask refusal against issue answer", before2, after2)
}

func TestCreateAskRepeatRefusesOnBothV2Routes(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "V2ASK", "Observatory v2", "Anchor quote target.\n")
	doc := createProjectDocument(t, handler, "V2ASK", "guide.md", "# Guide\n\nAnchor quote target.\n")
	_, firstRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	t.Run("v2 issue route", func(t *testing.T) {
		beforeIssue := snapshotIssueAskOwner(t, handler, database, issue.Key, issue.PrimaryArtifactID, askRepeatSession, "alice")
		v2Issue := askSessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, map[string]any{
			"anchor": map[string]any{"artifact": "spec", "quote": "Anchor quote target."},
		}), "agent-token", "")
		bodyIssue := requireAskRepeatRefusal(t, v2Issue)
		if refs := askCandidateRefs(bodyIssue.Candidates); len(refs) != 1 || refs[0] != firstRef {
			t.Fatalf("v2 issue ask refusal candidates = %v, want [%s]", refs, firstRef)
		}
		assertAskOwnerUnchanged(t, "v2 issue ask refusal", beforeIssue,
			snapshotIssueAskOwner(t, handler, database, issue.Key, issue.PrimaryArtifactID, askRepeatSession, "alice"))
	})

	t.Run("v2 document route", func(t *testing.T) {
		beforeDoc := snapshotArtifactAskOwner(t, handler, database, doc.ID, askRepeatSession, "alice")
		v2Doc := askSessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+doc.ID+"/asks", askBody(askRepeatQ1, map[string]any{
			"anchor": map[string]any{"artifact": doc.Slug, "quote": "Anchor quote target."},
		}), "agent-token", "")
		bodyDoc := requireAskRepeatRefusal(t, v2Doc)
		if refs := askCandidateRefs(bodyDoc.Candidates); len(refs) != 1 || refs[0] != firstRef {
			t.Fatalf("v2 artifact ask refusal candidates = %v, want [%s]", refs, firstRef)
		}
		assertAskOwnerUnchanged(t, "v2 artifact ask refusal", beforeDoc,
			snapshotArtifactAskOwner(t, handler, database, doc.ID, askRepeatSession, "alice"))
	})

	// Both v2 operations declare POSSIBLE_REPEAT (409) and the candidate-carrying 409 body in the
	// emitted /api/v2 OpenAPI document (driven by Shape.Refusals and Refusals).
	t.Run("declared in the v2 OpenAPI document", func(t *testing.T) {
		raw, _ := readOpenAPI(t, apiV2)
		var docSpec struct {
			Paths map[string]map[string]struct {
				RefusalCodes map[string]any `json:"x-refusal-codes"`
				Responses    map[string]struct {
					Content map[string]struct {
						Schema struct {
							Ref   string `json:"$ref"`
							AnyOf []struct {
								Ref string `json:"$ref"`
							} `json:"anyOf"`
						} `json:"schema"`
					} `json:"content"`
				} `json:"responses"`
			} `json:"paths"`
			Components struct {
				Schemas map[string]struct {
					Properties map[string]struct {
						Items *struct {
							Ref string `json:"$ref"`
						} `json:"items"`
					} `json:"properties"`
				} `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(raw, &docSpec); err != nil {
			t.Fatalf("decode v2 OpenAPI: %v", err)
		}
		for _, pattern := range []string{"/api/v2/issues/{key}/asks", "/api/v2/artifacts/{id}/asks"} {
			op, ok := docSpec.Paths[pattern]["post"]
			if !ok {
				t.Fatalf("v2 OpenAPI missing POST %s", pattern)
			}
			if status, declared := op.RefusalCodes["POSSIBLE_REPEAT"]; !declared || status != float64(http.StatusConflict) {
				t.Errorf("POST %s x-refusal-codes[POSSIBLE_REPEAT] = %v (declared=%t), want 409", pattern, status, declared)
			}
			r409, ok := op.Responses["409"]
			if !ok {
				t.Errorf("POST %s declares no 409 response", pattern)
				continue
			}
			media := r409.Content["application/json"]
			var refs []string
			if media.Schema.Ref != "" {
				refs = append(refs, media.Schema.Ref)
			}
			for _, arm := range media.Schema.AnyOf {
				if arm.Ref != "" {
					refs = append(refs, arm.Ref)
				}
			}
			foundCandidateBody := false
			for _, ref := range refs {
				name := strings.TrimPrefix(ref, "#/components/schemas/")
				schema, exists := docSpec.Components.Schemas[name]
				if !exists {
					continue
				}
				candProp, hasCands := schema.Properties["candidates"]
				_, hasCode := schema.Properties["code"]
				_, hasErr := schema.Properties["error"]
				if !hasCands || !hasCode || !hasErr || candProp.Items == nil {
					continue
				}
				itemName := strings.TrimPrefix(candProp.Items.Ref, "#/components/schemas/")
				itemSchema, exists := docSpec.Components.Schemas[itemName]
				if !exists {
					continue
				}
				if _, ok := itemSchema.Properties["answered_at"]; ok {
					if _, ok := itemSchema.Properties["ref"]; ok {
						foundCandidateBody = true
						break
					}
				}
			}
			if !foundCandidateBody {
				t.Errorf("POST %s 409 application/json schema %v declares no askRepeatError body with candidates", pattern, refs)
			}
		}
	})
}

func TestCreateAskRepeatRefusesOnEveryAskRoute(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))

	var found []string
	for _, route := range routeRegistry {
		if !route.TestHook && route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/asks") {
			found = append(found, route.Method+" "+route.Pattern)
		}
	}
	for _, row := range served.routeRows() {
		if row.Method != http.MethodPost || !strings.HasSuffix(row.Pattern, "/asks") {
			continue
		}
		if row.Versions != onlyV2 {
			found = append(found, row.Method+" /api/v1"+row.Pattern)
		}
		found = append(found, row.Method+" /api/v2"+row.Pattern)
	}
	slices.Sort(found)
	want := []string{
		"POST /api/v1/artifacts/{id}/asks",
		"POST /api/v1/issues/{key}/asks",
		"POST /api/v2/artifacts/{id}/asks",
		"POST /api/v2/issues/{key}/asks",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("POST .../asks routes = %v, want exactly %v", found, want)
	}

	issue := seedAskProjectAndIssue(t, handler, "ALLR", "Every ask route", "Spec.\n")
	doc := createProjectDocument(t, handler, "ALLR", "notes.md", "# Notes\n")
	_, firstRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	for _, route := range found {
		t.Run(route, func(t *testing.T) {
			pattern := strings.TrimPrefix(route, "POST ")
			target := strings.ReplaceAll(pattern, "{key}", issue.Key)
			target = strings.ReplaceAll(target, "{id}", doc.ID)
			if strings.Contains(target, "{") {
				t.Fatalf("unhandled placeholder in %s -> %s", route, target)
			}
			resp := askSessionRequest(t, handler, http.MethodPost, target, askBody(askRepeatQ1, nil), "agent-token", "")
			body := requireAskRepeatRefusal(t, resp)
			if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != firstRef {
				t.Errorf("%s refusal candidates = %v, want [%s]", route, refs, firstRef)
			}
		})
	}
}

func TestCreateAskRepeatChecksOnlyASessionsAsk(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	issue := seedAskProjectAndIssue(t, rig.handler, "WHO", "Who is checked", "Spec.\n")
	doc := createProjectDocument(t, rig.handler, "WHO", "doc.md", "# Doc\n")
	_, firstRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	personal := mintPersonalToken(t, rig.handler, "alice", "architect", nil)
	brokerTok := rig.brokerToken("ses_broker_who", "alice", "WHO")

	routes := []struct {
		name string
		path string
	}{
		{"v1 issue", "/api/v1/issues/" + issue.Key + "/asks"},
		{"v1 artifact", "/api/v1/artifacts/" + doc.ID + "/asks"},
		{"v2 issue", "/api/v2/issues/" + issue.Key + "/asks"},
		{"v2 artifact", "/api/v2/artifacts/" + doc.ID + "/asks"},
	}

	// A person signed in at a browser (recorded Kind "user") is not checked on any of the four
	// routes: created, with no near_copy_check note and no near_copy_checks row.
	var personAskIDs []string
	for _, rt := range routes {
		resp := dispatchRequest(t, rig.handler, http.MethodPost, rt.path, map[string]any{"question": askRepeatQ1}, "alice")
		created := requireAnsweredAskCreate(t, resp)
		personAskIDs = append(personAskIDs, created.ID)
	}
	askRows := askNearCopyRowsOfKind(askNearCopyChecksV1(t, rig.handler, "WHO", "alice").Checks, "ask")
	if len(askRows) != 0 {
		t.Fatalf("person asks wrote near_copy_checks rows = %+v, want none (person asks: %v)", askRows, personAskIDs)
	}

	// Every session credential — shared agent token, broker-issued token, and alice's personal
	// token — is recorded Kind "session" and refused on each of the four routes.
	for _, rt := range routes {
		t.Run("shared token "+rt.name, func(t *testing.T) {
			resp := askSessionRequest(t, rig.handler, http.MethodPost, rt.path, askBody(askRepeatQ1, nil), "agent-token", "")
			body := requireAskRepeatRefusal(t, resp)
			if !slices.Contains(askCandidateRefs(body.Candidates), firstRef) {
				t.Errorf("candidates = %v, want %s", askCandidateRefs(body.Candidates), firstRef)
			}
		})
		t.Run("broker token "+rt.name, func(t *testing.T) {
			resp := rig.asBroker(t, brokerTok, http.MethodPost, rt.path, map[string]any{"question": askRepeatQ1})
			body := requireAskRepeatRefusal(t, resp)
			if !slices.Contains(askCandidateRefs(body.Candidates), firstRef) {
				t.Errorf("candidates = %v, want %s", askCandidateRefs(body.Candidates), firstRef)
			}
		})
		t.Run("personal token "+rt.name, func(t *testing.T) {
			resp := askSessionRequest(t, rig.handler, http.MethodPost, rt.path, askBody(askRepeatQ1, nil), personal.Token, "")
			body := requireAskRepeatRefusal(t, resp)
			if !slices.Contains(askCandidateRefs(body.Candidates), firstRef) {
				t.Errorf("candidates = %v, want %s", askCandidateRefs(body.Candidates), firstRef)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// R1: an answered ask is scored on the answer the ask read returns
// ---------------------------------------------------------------------------

func TestCreateAskRepeatScoresTheAnswerOnTheAsksNode(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "NODE", "Node answer scoring", "Spec.\n")
	// The matching words appear ONLY in the answer, not in the question.
	askID, firstRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		"Which storage policy applies to nightly logs?",
		"Persist the astrolabe calibration offset across gnomon reseats during observatory runs.", nil)

	// Reopen the row alone, leaving the node answered (as TestTheAnsweredQuestionsOfOtherProjectsAreReadOffTheirNodes seeds it).
	if tag, err := database.Pool.Exec(context.Background(),
		`update asks set state = 'open', answer = null where id = $1`, askID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("reopen ask %s row alone: %v", askID, err)
	}

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody("Should we persist the astrolabe calibration offset across gnomon reseats during observatory runs?", nil), "agent-token", "")
	body := requireAskRepeatRefusal(t, resp)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != firstRef {
		t.Fatalf("candidates = %v, want [%s] read off the ask's node", refs, firstRef)
	}
}

func TestCreateAskRepeatIgnoresTheWordsOfASupersededRowAnswer(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "SUPS", "Superseded row answer", "Spec.\n")
	// Answer through the route with unrelated words so the node holds them.
	askID, _, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		"Which orchard weighbridge crate policy applies when the loading dock loses power?",
		"Buffer orchard weighbridge crates locally until dock power returns.", nil)

	// Overwrite ONLY the row's answer with the question's words so the row and node differ.
	staleAnswer, err := json.Marshal(model.AskAnswer{
		User:     "alice",
		Selected: []string{},
		Text:     new("Persist the astrolabe calibration offset across gnomon reseats during observatory runs."),
		At:       time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("marshal stale answer: %v", err)
	}
	if tag, err := database.Pool.Exec(context.Background(),
		`update asks set answer = $2 where id = $1`, askID, staleAnswer); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write superseded row answer on ask %s: %v", askID, err)
	}

	// Asking words that appear ONLY in the superseded row answer must be created, not refused.
	created := requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))
	if created.ID == "" {
		t.Fatal("expected a created ask id")
	}

	// Negative control: asking words from the node's current answer IS refused.
	refused := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody("Should orchard weighbridge crates be buffered locally until dock power returns?", nil), "agent-token", "")
	requireAskRepeatRefusal(t, refused)
}

// ---------------------------------------------------------------------------
// R1: items and owners (project, issue, parent, cross-project parent, visibility)
// ---------------------------------------------------------------------------

func TestCreateAskRepeatRefusesAnAnswerOnAnotherIssueOfTheProject(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	firstIssue := seedAskProjectAndIssue(t, handler, "PROJ", "First issue", "Spec.\n")
	secondIssue := seedAskIssue(t, handler, "PROJ", "Second issue", "")
	_, firstRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+firstIssue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+secondIssue.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	body := requireAskRepeatRefusal(t, resp)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != firstRef {
		t.Fatalf("candidates = %v, want [%s]", refs, firstRef)
	}
}

func TestCreateAskRepeatOnAnIssueMatchesAnAnswerOnAProjectDocument(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "DOCI", "Issue asking", "Spec.\n")
	doc := createProjectDocument(t, handler, "DOCI", "ops.md", "# Operations\n")
	_, docAskRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/artifacts/"+doc.ID+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	body := requireAskRepeatRefusal(t, resp)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != docAskRef {
		t.Fatalf("candidates = %v, want [%s]", refs, docAskRef)
	}
}

func TestCreateAskRepeatRefusesAnAnswerOnTheParent(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	parent := seedAskProjectAndIssue(t, handler, "PARS", "Parent issue", "Spec.\n")
	child := seedAskIssue(t, handler, "PARS", "Child issue", parent.Key)
	_, parentAskRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+parent.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	body := requireAskRepeatRefusal(t, resp)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != parentAskRef {
		t.Fatalf("candidates = %v, want [%s]", refs, parentAskRef)
	}
}

func TestCreateAskRepeatRefusesAnAnswerOnAParentInAnotherProject(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	parent := seedAskProjectAndIssue(t, rig.handler, "PPRIV", "Private parent", "Spec.\n")
	siblingInOther := seedAskIssue(t, rig.handler, "PPRIV", "Unrelated issue in private project", "")
	child := seedAskProjectAndIssue(t, rig.handler, "CPUB", "Public child root", "Spec.\n")
	childWithParent := seedAskIssue(t, rig.handler, "CPUB", "Public child under private parent", parent.Key)
	_ = child

	const parentAnswerText = "Secret calibration offset rule for observatory runs."
	parentAskID, parentAskRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+parent.Key+"/asks",
		askRepeatQ1, parentAnswerText, nil)
	_, _, _ = seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+siblingInOther.Key+"/asks",
		askRepeatQ2, "Buffer orchard weighbridge crates locally until dock power returns.", nil)

	rig.makeProjectPrivate(t, "PPRIV", "alice")

	// Writer who sees both CPUB and PPRIV: refused by the parent's answer.
	seeingTok := rig.brokerToken("ses_sees_both", "alice", "CPUB", "PPRIV")
	refused := rig.asBroker(t, seeingTok, http.MethodPost, "/api/v1/issues/"+childWithParent.Key+"/asks",
		map[string]any{"question": askRepeatQ1})
	body := requireAskRepeatRefusal(t, refused)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != parentAskRef {
		t.Fatalf("writer seeing parent project: candidates = %v, want [%s]", refs, parentAskRef)
	}

	// An equal answer on another issue of PPRIV (not the parent) refuses nothing even for the writer
	// who sees PPRIV.
	requireAnsweredAskCreate(t, rig.asBroker(t, seeingTok, http.MethodPost,
		"/api/v1/issues/"+childWithParent.Key+"/asks", map[string]any{"question": askRepeatQ2}))

	// Writer who cannot read PPRIV asks the same question as the parent's answer: created, and its
	// answer, event and near_copy_checks row name nothing of PPRIV.
	blindTok := rig.brokerToken("ses_blind_ppriv", "alice", "CPUB")
	blindResp := rig.asBroker(t, blindTok, http.MethodPost, "/api/v1/issues/"+childWithParent.Key+"/asks",
		map[string]any{"question": askRepeatQ1})
	created := requireAnsweredAskCreate(t, blindResp)
	for _, secret := range []string{parentAskID, parentAskRef, parentAnswerText} {
		if strings.Contains(blindResp.Body.String(), secret) {
			t.Errorf("blind writer's create answer leaked %q: %s", secret, blindResp.Body.String())
		}
	}
	evRaw, forced := askOpenedPayloadFor(t, rig.handler, childWithParent.Key, created.ID)
	if forced != nil {
		t.Errorf("blind writer's ask.opened carries forced = %+v, want nil", forced)
	}
	evBytes, _ := json.Marshal(evRaw)
	for _, secret := range []string{parentAskID, parentAskRef, parentAnswerText} {
		if strings.Contains(string(evBytes), secret) {
			t.Errorf("blind writer's ask.opened leaked %q: %s", secret, evBytes)
		}
	}
	for _, row := range askNearCopyRowsOfKind(askNearCopyChecksV1(t, rig.handler, "CPUB", "alice").Checks, "ask") {
		if deref(row.Ask) != created.ID {
			continue
		}
		if len(row.Candidates) != 0 || len(row.RestrictedCandidates) != 0 || row.Parent != nil {
			t.Errorf("blind writer's near_copy_checks row leaked parent info: %+v", row)
		}
	}
}

func TestCreateAskRepeatScoresNoItemReservedToAnotherReader(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "RESV", "Author reserved ask", "Spec.\n")
	// Alice opens and answers the ask, then its node is reserved to alice (its author).
	askID, reservedRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)
	reserveAskForItsAuthor(t, database, askID, model.Actor{Kind: "user", ID: "alice"})

	aliceToken := mintPersonalToken(t, handler, "alice", "alice-agent", nil)
	bobToken := mintPersonalToken(t, handler, "bob", "bob-agent", nil)

	// No-match control for bob on an unrelated question.
	controlResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ2, nil), bobToken.Token, "")
	control := requireAnsweredAskCreate(t, controlResp)

	// Bob (another session that sees the project) asks the reserved question: created, with the
	// no-match answer (no near_copy_check note, no asked_past).
	bobResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, nil), bobToken.Token, "")
	bobCreated := requireAnsweredAskCreate(t, bobResp)
	if bobCreated.Advice != nil && bobCreated.Advice.Suggestions != nil {
		if len(bobCreated.Advice.Suggestions.AskedPast) != 0 {
			t.Errorf("bob's create carried asked_past = %+v, want none", bobCreated.Advice.Suggestions.AskedPast)
		}
		if control.Advice != nil && control.Advice.Suggestions != nil &&
			bobCreated.Advice.Suggestions.NearCopyCheck != control.Advice.Suggestions.NearCopyCheck {
			t.Errorf("bob's near_copy_check = %q, control = %q",
				bobCreated.Advice.Suggestions.NearCopyCheck, control.Advice.Suggestions.NearCopyCheck)
		}
	}
	if strings.Contains(bobResp.Body.String(), reservedRef) || strings.Contains(bobResp.Body.String(), askID) {
		t.Errorf("bob's create answer leaked reserved ask %s: %s", askID, bobResp.Body.String())
	}

	// Alice (its author, through her personal token) asks the same question: refused naming it.
	aliceResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, nil), aliceToken.Token, "")
	body := requireAskRepeatRefusal(t, aliceResp)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != reservedRef {
		t.Fatalf("author's repeat refusal candidates = %v, want [%s]", refs, reservedRef)
	}
}

func TestCreateAskRepeatScoresNoItemTheWriterCannotRead(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	parent := seedAskProjectAndIssue(t, rig.handler, "HIDE", "Private parent", "Spec.\n")
	child := seedAskProjectAndIssue(t, rig.handler, "OPEN", "Public project root", "Spec.\n")
	_ = child
	childUnder := seedAskIssue(t, rig.handler, "OPEN", "Child under private parent", parent.Key)

	const secretAnswer = "Secret calibration offset answer in HIDE."
	parentAskID, parentAskRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+parent.Key+"/asks",
		askRepeatQ1, secretAnswer, nil)
	rig.makeProjectPrivate(t, "HIDE", "alice")

	blindTok := rig.brokerToken("ses_blind_hide", "alice", "OPEN")
	seeingTok := rig.brokerToken("ses_sees_hide", "alice", "OPEN", "HIDE")

	// No-match control for the blind writer.
	controlResp := rig.asBroker(t, blindTok, http.MethodPost, "/api/v1/issues/"+childUnder.Key+"/asks",
		map[string]any{"question": askRepeatQ2})
	control := requireAnsweredAskCreate(t, controlResp)

	// Blind writer asks the exact question answered on the hidden parent: created, with the same
	// advice shape as the no-match control and nothing of HIDE.
	blindResp := rig.asBroker(t, blindTok, http.MethodPost, "/api/v1/issues/"+childUnder.Key+"/asks",
		map[string]any{"question": askRepeatQ1})
	blind := requireAnsweredAskCreate(t, blindResp)
	if blind.Advice != nil && blind.Advice.Suggestions != nil && control.Advice != nil && control.Advice.Suggestions != nil {
		if blind.Advice.Suggestions.NearCopyCheck != control.Advice.Suggestions.NearCopyCheck ||
			len(blind.Advice.Suggestions.AskedPast) != len(control.Advice.Suggestions.AskedPast) {
			t.Errorf("blind advice = %+v, control advice = %+v", blind.Advice.Suggestions, control.Advice.Suggestions)
		}
	}
	for _, secret := range []string{parentAskID, parentAskRef, secretAnswer} {
		if strings.Contains(blindResp.Body.String(), secret) {
			t.Errorf("blind response leaked %q: %s", secret, blindResp.Body.String())
		}
	}

	// Negative control: a writer who sees HIDE asks the same question and is refused naming that answer.
	refused := rig.asBroker(t, seeingTok, http.MethodPost, "/api/v1/issues/"+childUnder.Key+"/asks",
		map[string]any{"question": askRepeatQ1})
	body := requireAskRepeatRefusal(t, refused)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != parentAskRef {
		t.Fatalf("seeing writer candidates = %v, want [%s]", refs, parentAskRef)
	}
}

// ---------------------------------------------------------------------------
// R1: up to five matches, best first; link, answer's first line, options, time, error text
// ---------------------------------------------------------------------------

// pickedShare is the share of the weight the term picker gives the words of text, in project,
// that the words of held carry: the score a candidate holding exactly those words reaches. A
// fixture reads it to hold itself to the score it means to reach, so a mistake in its arithmetic
// fails as the fixture's and not as the check's.
func pickedShare(t *testing.T, served *server, project, text string, held []string) float64 {
	t.Helper()
	picked := pickTerms(t, served, project, text, relatedExclusion{})
	weights := map[string]float64{}
	total := 0.0
	for _, term := range picked.Terms {
		weights[term.Surface] = term.IDF
		total += term.IDF
	}
	if total == 0 {
		t.Fatalf("fixture: the picker chose no word of %q in %s", text, project)
	}
	carried := 0.0
	for _, word := range held {
		weight, chosen := weights[word]
		if !chosen {
			t.Fatalf("fixture: the picker did not choose %q of %q in %s, it chose %v", word, text, project, termLexemes(picked))
		}
		carried += weight
	}
	return carried / total
}

func TestCreateAskRepeatNamesAtMostFiveMatchesBestFirst(t *testing.T) {
	t.Parallel()
	if askRepeatRefuseScore > 0.95 {
		t.Fatalf("askRepeatRefuseScore = %v exceeds 0.95; fixture needs 6 candidates above the bar", askRepeatRefuseScore)
	}
	handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	issue := seedAskProjectAndIssue(t, handler, "FIVE", "Ranking owner", "Spec.\n")

	// Build 6 answered asks over all 25 askRepeatWords. Ask j (0..5) omits word j and holds the
	// other 24 words. Adding j filler issues that each hold word j gives word j document frequency
	// 5+j (within relatedCommonFloor=10), so word j's IDF decreases strictly with j. Hence ask j's
	// score (1 - idf(word_j)/total) increases strictly with j: ask 5 scores highest, ask 0 lowest,
	// and all 6 score >= 0.955 > 0.95 >= askRepeatRefuseScore.
	askRefs := make([]string, 6)
	for j := range 6 {
		words := make([]string, 0, len(askRepeatWords)-1)
		for i, w := range askRepeatWords {
			if i != j {
				words = append(words, w)
			}
		}
		_, ref, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
			strings.Join(words, " ")+"?", "Settled.", nil)
		askRefs[j] = ref
	}
	var fillerTitles []string
	for j := 1; j < 6; j++ {
		for k := range j {
			fillerTitles = append(fillerTitles, fmt.Sprintf("Filler %s %d", askRepeatWords[j], k))
		}
	}
	seedRelatedTitles(t, database, "FIVE", fillerTitles)
	awaitBackgroundWrites(t, served)
	refreshTermStats(t, database, "FIVE")

	query := strings.Join(askRepeatWords, " ") + "?"
	// The fixture's own check: ask j holds every word but word j, so its share is one less
	// word j's weight over the whole, which rises with j (a word held by more items weighs less)
	// and keeps every ask above the bar.
	shares := make([]float64, len(askRefs))
	for j := range shares {
		shares[j] = pickedShare(t, served, "FIVE", query, slices.Concat(askRepeatWords[:j], askRepeatWords[j+1:]))
	}
	for j, share := range shares {
		if share < askRepeatRefuseScore+1e-3 || (j > 0 && share-shares[j-1] < 1e-6) {
			t.Fatalf("fixture: the picker's shares of the six asks = %v, want each above the bar %v and rising with the ask's number",
				shares, askRepeatRefuseScore)
		}
	}
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(query, nil), "agent-token", "")
	body := requireAskRepeatRefusal(t, resp)
	wantOrder := []string{askRefs[5], askRefs[4], askRefs[3], askRefs[2], askRefs[1]}
	gotOrder := askCandidateRefs(body.Candidates)
	if !slices.Equal(gotOrder, wantOrder) {
		t.Fatalf("top five candidates = %v, want %v (ask 0 = %s must be left out)", gotOrder, wantOrder, askRefs[0])
	}
}

func TestCreateAskRepeatNamesEachMatchWithItsLinkAnswerAndTime(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	i1 := seedAskProjectAndIssue(t, handler, "FORM", "Multiline answer", "Spec.\n")
	i2 := seedAskIssue(t, handler, "FORM", "Long first line", "")
	i3 := seedAskIssue(t, handler, "FORM", "Choice only", "")
	i4 := seedAskIssue(t, handler, "FORM", "Replaced answer", "")

	// 1. Multiline answer: candidate carries only the first non-blank line.
	const multilineFirst = "Keep the astrolabe offset in the nightly log."
	id1, ref1, ans1 := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+i1.Key+"/asks",
		askRepeatQ1, "\n\n"+multilineFirst+"\nSecond line details that must not appear in answer.", nil)

	// 2. First line of 300 runes whose decisive words stand after rune 160: kept whole, never cut.
	const decisiveTail = "DECISIVE_AFTER_160_RUNES_USE_GNOMON_TABLE_V2"
	longFirst := strings.Repeat("a", 180) + " " + decisiveTail + " " + strings.Repeat("b", 300-182-len(decisiveTail))
	if utf8.RuneCountInString(longFirst) != 300 {
		t.Fatalf("longFirst rune count = %d, want 300", utf8.RuneCountInString(longFirst))
	}
	id2, ref2, ans2 := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+i2.Key+"/asks",
		askRepeatQ1, longFirst+"\nSecond line ignored.", nil)

	// 3. Choice-only answer (no text): chosen option labels joined with ", ".
	c3Resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+i3.Key+"/asks", map[string]any{
		"question": askRepeatQ1,
		"multiple": true,
		"options":  []map[string]string{{"label": "Persist locally"}, {"label": "Sync nightly"}, {"label": "Discard"}},
	}, "alice")
	if c3Resp.Code != http.StatusCreated {
		t.Fatalf("seed choice-only ask: status=%d body=%s", c3Resp.Code, c3Resp.Body.String())
	}
	id3 := decodeBody[askCreateWire](t, c3Resp).ID
	ans3 := answerAskAsPerson(t, handler, id3, "alice", map[string]any{
		"selected": []string{"Persist locally", "Sync nightly"},
	})
	ref3 := askRefV2(t, handler, id3)

	// 4. Replaced answer: candidate carries the current text and time, not the superseded one.
	const replacedFirst = "Old superseded guidance never shown."
	const replacedCurrent = "Current calibration rule after replacement."
	id4, ref4, firstAns4 := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+i4.Key+"/asks",
		askRepeatQ1, replacedFirst, nil)
	firstAt4 := timestampValue(firstAns4.Answer.At)
	ans4 := answerAskAsPerson(t, handler, id4, "alice", map[string]any{
		"text":               replacedCurrent,
		"expected_answer_at": firstAt4,
	})

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+i1.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	body := requireAskRepeatRefusal(t, resp)
	byRef := make(map[string]askRepeatCandidateWire, len(body.Candidates))
	for _, c := range body.Candidates {
		byRef[c.Ref] = c
	}

	type wantMatch struct {
		id         string
		ref        string
		answer     string
		answeredAt time.Time
	}
	wants := []wantMatch{
		{id1, ref1, multilineFirst, ans1.Answer.At},
		{id2, ref2, longFirst, ans2.Answer.At},
		{id3, ref3, "Persist locally, Sync nightly", ans3.Answer.At},
		{id4, ref4, replacedCurrent, ans4.Answer.At},
	}
	for _, w := range wants {
		c, ok := byRef[w.ref]
		if !ok {
			t.Errorf("refusal omitted candidate %s (got %v)", w.ref, askCandidateRefs(body.Candidates))
			continue
		}
		if c.Kind != "ask" {
			t.Errorf("%s kind = %q, want ask", w.ref, c.Kind)
		}
		if !strings.HasPrefix(c.Href, "/") {
			t.Errorf("%s href = %q, want a web path", w.ref, c.Href)
		}
		if c.Question != askRepeatQ1 {
			t.Errorf("%s question = %q, want %q", w.ref, c.Question, askRepeatQ1)
		}
		if c.Answer != w.answer {
			t.Errorf("%s answer = %q, want %q", w.ref, c.Answer, w.answer)
		}
		if c.AnsweredBy != "alice" {
			t.Errorf("%s answered_by = %q, want alice", w.ref, c.AnsweredBy)
		}
		parsedAt, err := time.Parse(time.RFC3339Nano, c.AnsweredAt)
		if err != nil {
			t.Errorf("%s answered_at = %q: %v", w.ref, c.AnsweredAt, err)
		} else if !parsedAt.UTC().Truncate(time.Second).Equal(w.answeredAt.UTC().Truncate(time.Second)) {
			t.Errorf("%s answered_at = %s, want %s", w.ref, parsedAt.UTC(), w.answeredAt.UTC())
		}
		// Each ref reads back through GET /api/v1/asks/{id}.
		readBack := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+w.id, nil, "alice")
		if readBack.Code != http.StatusOK {
			t.Errorf("read back ask %s (%s): status=%d", w.id, w.ref, readBack.Code)
		}
		// The raw error text names each candidate's reference, time and first line, and --force.
		if !strings.Contains(body.Error, w.ref) {
			t.Errorf("error text omits ref %s: %q", w.ref, body.Error)
		}
		if !strings.Contains(body.Error, w.answer) {
			t.Errorf("error text omits answer %q: %q", w.answer, body.Error)
		}
		answeredDate := w.answeredAt.UTC().Format("2006-01-02")
		if !strings.Contains(body.Error, answeredDate) {
			t.Errorf("error text omits the date %s of the answer's time: %q", answeredDate, body.Error)
		}
		if !strings.Contains(body.Error, "answered") || !strings.Contains(body.Error, "by alice") {
			t.Errorf("error text omits who answered and when (answered <time> by <login>): %q", body.Error)
		}
	}
	if strings.Contains(body.Error, replacedFirst) {
		t.Errorf("error text named superseded answer %q: %q", replacedFirst, body.Error)
	}
}

// ---------------------------------------------------------------------------
// R1: bar boundary (below vs at/above askRepeatRefuseScore)
// ---------------------------------------------------------------------------

func TestCreateAskRepeatCreatesAQuestionBelowTheBar(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	issue := seedAskProjectAndIssue(t, handler, "BELO", "Score below bar", "Spec.\n")
	n, below, _ := barBracket(t)

	// The candidate holds `below` of the n vocabulary words and an open issue holds the rest, so
	// every word is one the project holds (the picker keeps no other), each with df 1, and the
	// candidate's score is below/n < askRepeatRefuseScore.
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		strings.Join(askRepeatWords[:below], " ")+"?", "Settled.", nil)
	seedRelatedTitles(t, database, "BELO", []string{"Filler " + strings.Join(askRepeatWords[below:n], " ")})
	awaitBackgroundWrites(t, served)
	refreshTermStats(t, database, "BELO")

	query := strings.Join(askRepeatWords[:n], " ") + "?"
	if share := pickedShare(t, served, "BELO", query, askRepeatWords[:below]); share >= askRepeatRefuseScore-1e-3 {
		t.Fatalf("fixture: the candidate's share %v is not below the bar %v", share, askRepeatRefuseScore)
	}
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(query, nil), "agent-token", ""))
}

func TestCreateAskRepeatRefusesAQuestionAtTheBar(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, nearCopyVerdictOptions(t))
	issue := seedAskProjectAndIssue(t, handler, "ATBR", "Score at bar", "Spec.\n")
	n, _, atOrAbove := barBracket(t)

	// The candidate holds `atOrAbove` of the n vocabulary words and an open issue holds the rest,
	// each word with df 1, so the candidate's score is atOrAbove/n >= askRepeatRefuseScore.
	_, ref, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		strings.Join(askRepeatWords[:atOrAbove], " ")+"?", "Settled.", nil)
	seedRelatedTitles(t, database, "ATBR", []string{"Filler " + strings.Join(askRepeatWords[atOrAbove:n], " ")})
	awaitBackgroundWrites(t, served)
	refreshTermStats(t, database, "ATBR")

	query := strings.Join(askRepeatWords[:n], " ") + "?"
	// The production bar need not be exactly representable by the fixture's weights. Read
	// the score from PostgreSQL, then pass it back unchanged as the cutoff in the same read.
	ctx := t.Context()
	caller := model.Actor{Kind: "user", ID: "alice"}
	if _, err := served.runNearCopyRead(ctx, "ATBR", query, query, nearCopyVerdictBound(t), func(read nearCopyReadTx) error {
		if read.Terms.Short {
			t.Fatal("the fixture uses the short-question rule, which does not compare scores")
		}
		atFloor := func(floor float64) ([]scoredAskRepeat, error) {
			return readAskRepeatCandidatesInTx(ctx, read, "ATBR", query, []string{issue.Key}, []string{"ATBR"}, caller, floor)
		}
		matches, err := atFloor(0)
		if err != nil {
			return err
		}
		if len(matches) != 1 || matches[0].Candidate.Ref != ref || matches[0].Score < askRepeatRefuseScore {
			t.Fatalf("fixture matches = %+v, want just %s at or above %v", matches, ref, askRepeatRefuseScore)
		}
		score := matches[0].Score
		matches, err = atFloor(score)
		if err != nil {
			return err
		}
		if len(matches) != 1 || matches[0].Candidate.Ref != ref || matches[0].Score != score {
			t.Fatalf("matches at the exact floor %v = %+v, want %s at %v", score, matches, ref, score)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(query, nil), "agent-token", "")
	body := requireAskRepeatRefusal(t, resp)
	if refs := askCandidateRefs(body.Candidates); len(refs) != 1 || refs[0] != ref {
		t.Fatalf("candidates = %v, want [%s]", refs, ref)
	}
}

// ---------------------------------------------------------------------------
// R1: what is not an item (negative controls, each with positive control)
// ---------------------------------------------------------------------------

func TestCreateAskRepeatCreatesAQuestionNothingAnswers(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "NONE", "Unmatched question", "Spec.\n")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ2, nil), "agent-token", ""))

	// Positive control: repeating the answered question is refused.
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))
}

func TestCreateAskRepeatIgnoresAnOpenAsk(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "OPENA", "Open ask ignored", "Spec.\n")
	// Open (unanswered) ask with the same question.
	openResp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": askRepeatQ1}, "alice")
	if openResp.Code != http.StatusCreated {
		t.Fatalf("seed open ask: status=%d body=%s", openResp.Code, openResp.Body.String())
	}
	openID := decodeBody[askCreateWire](t, openResp).ID

	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))

	// Positive control: once answered, the same question is refused.
	answerAskAsPerson(t, handler, openID, "alice", map[string]any{"text": "Persist the offset."})
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))
}

func TestCreateAskRepeatIgnoresAResolvedOrDeclinedAsk(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "RESD", "Resolved and declined", "Spec.\n")

	// Resolved ask.
	rResp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": askRepeatQ1}, "alice")
	if rResp.Code != http.StatusCreated {
		t.Fatalf("seed ask to resolve: status=%d body=%s", rResp.Code, rResp.Body.String())
	}
	resolvedID := decodeBody[askCreateWire](t, rResp).ID
	if res := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+resolvedID+"/resolve", map[string]any{
		"kind": "resolved", "reason": "No longer needed.", "actor": sessionActor(),
	}); res.Code != http.StatusOK {
		t.Fatalf("resolve ask: status=%d body=%s", res.Code, res.Body.String())
	}
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))

	// Declined ask.
	dResp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": askRepeatQ2}, "alice")
	if dResp.Code != http.StatusCreated {
		t.Fatalf("seed ask to decline: status=%d body=%s", dResp.Code, dResp.Body.String())
	}
	declinedID := decodeBody[askCreateWire](t, dResp).ID
	if dec := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+declinedID+"/decline",
		map[string]any{"note": "Decide yourself."}, "alice"); dec.Code != http.StatusOK {
		t.Fatalf("decline ask: status=%d body=%s", dec.Code, dec.Body.String())
	}
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ2, nil), "agent-token", ""))

	// Positive control: an answered ask with the same words refuses the repeat.
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks", askRepeatQ1, "Persist it.", nil)
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))
}

func TestCreateAskRepeatIgnoresAnApprovalRequest(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "APPR", "Observatory approval spec", "Spec for approval.\n")

	approvalID := openApprovalAsk(t, handler, issue.PrimaryArtifactID)
	approvalAsk := readBlockAsk(t, handler, approvalID)
	answerAskAsPerson(t, handler, approvalID, "alice", map[string]any{
		"selected": []string{docs.ApprovalOptionApprove},
		"text":     "Approved the astrolabe calibration offset across gnomon reseats.",
	})

	// Repeating the approval request's question (and its answer words) is not refused.
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(approvalAsk.Question, nil), "agent-token", ""))
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks",
		askBody("Approved the astrolabe calibration offset across gnomon reseats?", nil), "agent-token", ""))

	// Positive control: a question ask with the same text IS refused once answered.
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks", approvalAsk.Question, "Yes, approved.", nil)
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(approvalAsk.Question, nil), "agent-token", ""))
}

func TestCreateAskRepeatIgnoresAnAnswerInAnotherProject(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issueA := seedAskProjectAndIssue(t, handler, "PRJA", "Project A", "Spec.\n")
	issueB := seedAskProjectAndIssue(t, handler, "PRJB", "Project B", "Spec.\n")

	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issueA.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	// Unrelated project B is unaffected.
	requireAnsweredAskCreate(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issueB.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))

	// Positive control: the same question in project A IS refused.
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issueA.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))
}

// ---------------------------------------------------------------------------
// R1: other refusals keep their answers; other writes stay unchecked
// ---------------------------------------------------------------------------

func TestCreateAskRepeatLeavesTheOwnersRefusalsFirst(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, nearCopyVerdictOptions(t))
	openIssue := seedAskProjectAndIssue(t, handler, "ORDR", "Open issue", "Spec.\n")
	closedIssue := seedAskIssue(t, handler, "ORDR", "Issue to close", "")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+openIssue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	if closedIssue.PrimaryArtifactID != "" {
		settleDocumentNow(t, deps.Docs.(*docs.Service), database, closedIssue.PrimaryArtifactID)
	}
	if closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closedIssue.Key,
		map[string]string{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue %s: status=%d body=%s", closedIssue.Key, closed.Code, closed.Body.String())
	}

	// Repeat on a closed issue -> 409 ISSUE_CLOSED, not POSSIBLE_REPEAT.
	closedResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+closedIssue.Key+"/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	if code, _ := refusalOf(t, closedResp); closedResp.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Fatalf("repeat on closed issue: status=%d code=%q body=%s, want 409 ISSUE_CLOSED",
			closedResp.Code, code, closedResp.Body.String())
	}

	// Repeat on a missing issue -> 404, the owner's own answer.
	missingResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/ORDR-9999/asks",
		askBody(askRepeatQ1, nil), "agent-token", "")
	if code, _ := refusalOf(t, missingResp); missingResp.Code != http.StatusNotFound || code == "POSSIBLE_REPEAT" {
		t.Fatalf("repeat on missing issue: status=%d code=%q body=%s, want 404 and no POSSIBLE_REPEAT",
			missingResp.Code, code, missingResp.Body.String())
	}

	// Invalid question / invalid options -> 400 INVALID_ASK.
	invalidResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+openIssue.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{
			"options": []map[string]string{{"label": "Same"}, {"label": "Same"}},
		}), "agent-token", "")
	if code, _ := refusalOf(t, invalidResp); invalidResp.Code != http.StatusBadRequest || code != "INVALID_ASK" {
		t.Fatalf("repeat with invalid ask: status=%d code=%q body=%s, want 400 INVALID_ASK",
			invalidResp.Code, code, invalidResp.Body.String())
	}
	blankResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+openIssue.Key+"/asks",
		askBody("   ", nil), "agent-token", "")
	if code, _ := refusalOf(t, blankResp); blankResp.Code != http.StatusBadRequest || code != "INVALID_ASK" {
		t.Fatalf("blank question: status=%d code=%q body=%s, want 400 INVALID_ASK",
			blankResp.Code, code, blankResp.Body.String())
	}

	// Positive control: the same repeat on the open issue with valid input IS refused POSSIBLE_REPEAT.
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+openIssue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))
}

func TestCreateAskRepeatWithAMissingQuoteAnswersTheAnchorRefusal(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "ANCH", "Anchored repeat", "The quick brown fox.\n")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	before := snapshotIssueAskOwner(t, handler, database, issue.Key, issue.PrimaryArtifactID, askRepeatSession, "alice")
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{
			"anchor": map[string]any{"artifact": "spec", "quote": "purple unicorn not in document"},
		}), "agent-token", "")
	if code, _ := refusalOf(t, resp); resp.Code != http.StatusNotFound || code != "TARGET_NOT_FOUND" {
		t.Fatalf("repeat with missing quote: status=%d code=%q body=%s, want 404 TARGET_NOT_FOUND",
			resp.Code, code, resp.Body.String())
	}
	after := snapshotIssueAskOwner(t, handler, database, issue.Key, issue.PrimaryArtifactID, askRepeatSession, "alice")
	assertAskOwnerUnchanged(t, "missing quote refusal", before, after)

	// Positive control: with a present quote, the same repeat is refused POSSIBLE_REPEAT.
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{
			"anchor": map[string]any{"artifact": "spec", "quote": "quick brown fox"},
		}), "agent-token", ""))
}

func TestAnAskBlockAddedByADocumentWriteIsNotChecked(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{
		clock: clocktest.Held(), duplicateBound: nearCopyVerdictBound(t), settle: 20 * time.Millisecond,
	})
	issue := seedAskProjectAndIssue(t, handler, "BLCK", "Block ask unchecked", "Context.\n")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	markdown := ":::ask{#repeat-block urgency=\"med\" multiple=\"false\"}\n" + askRepeatQ1 + "\n:::\n"
	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("insert :::ask block matching answered ask: status=%d body=%s, want 200", edited.Code, edited.Body.String())
	}
	awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "repeat-block", askRepeatQ1)
	blockAsk := blockAskID(t, handler, issue.Key, "repeat-block")
	if raw, forced := askOpenedPayloadFor(t, handler, issue.Key, blockAsk); forced != nil {
		t.Errorf("block ask opened with forced = %+v (%v), want none", forced, raw)
	}
	if rows := askNearCopyRowsOfKind(askNearCopyChecksV1(t, handler, "BLCK", "alice").Checks, "ask"); len(rows) != 0 {
		t.Errorf("block ask wrote near_copy_checks rows = %+v, want none", rows)
	}

	// Positive control: the same question through POST /asks IS refused.
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))
}

// ---------------------------------------------------------------------------
// R2: force creates the ask and records what its check found
// ---------------------------------------------------------------------------

func TestCreateAskForcedPastARepeatIsCreated(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "FRCD", "Forced create", "Spec.\n")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	// Unforced is refused first.
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))

	beforeOpened := countAskOpenedEvents(t, handler, issue.Key)
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{"force": true}), "agent-token", "")
	created := requireAnsweredAskCreate(t, resp)
	if created.ID == "" {
		t.Fatal("forced create returned empty id")
	}
	if afterOpened := countAskOpenedEvents(t, handler, issue.Key); afterOpened != beforeOpened+1 {
		t.Fatalf("ask.opened count = %d, want %d", afterOpened, beforeOpened+1)
	}
	if created.Advice == nil || created.Advice.Suggestions == nil || created.Advice.Suggestions.Outcome == "" {
		t.Fatalf("forced create missing related-item advice.suggestions.outcome: body=%s", resp.Body.String())
	}
}

func TestCreateAskForcedPastARepeatRecordsWhatItsCheckFound(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "FREC", "Forced record", "Spec.\n")
	_, firstRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{"force": true}), "agent-token", "")
	created := requireAnsweredAskCreate(t, resp)

	// 1. advice.suggestions.asked_past lists the match.
	var askedPast []string
	if created.Advice != nil && created.Advice.Suggestions != nil {
		askedPast = askCandidateRefs(created.Advice.Suggestions.AskedPast)
	}
	if !slices.Equal(askedPast, []string{firstRef}) {
		t.Errorf("advice.suggestions.asked_past = %v, want [%s]", askedPast, firstRef)
	}

	// 2. ask.opened payload carries forced.past.
	_, evForced := askOpenedPayloadFor(t, handler, issue.Key, created.ID)
	if evForced == nil || evForced.NotMade || len(evForced.Past) != 1 ||
		evForced.Past[0].Kind != "ask" || evForced.Past[0].Ref != firstRef {
		t.Errorf("ask.opened forced = %+v, want [{ask %s}]", evForced, firstRef)
	}

	// 3. GET /api/v1/asks/{id} and GET /api/v2/asks/{id} answer forced.past.
	v1Present, v1Forced := readAskForcedV1(t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+created.ID, nil, "alice"))
	if !v1Present || v1Forced == nil || v1Forced.NotMade || len(v1Forced.Past) != 1 ||
		v1Forced.Past[0].Kind != "ask" || v1Forced.Past[0].Ref != firstRef {
		t.Errorf("v1 ask read forced = (present=%t, %+v), want [{ask %s}]", v1Present, v1Forced, firstRef)
	}
	v2Present, v2Forced := readAskForcedV2(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+created.ID, nil, "alice"))
	if !v2Present || v2Forced == nil || v2Forced.NotMade || len(v2Forced.Past) != 1 ||
		v2Forced.Past[0].Kind != "ask" || v2Forced.Past[0].Ref != firstRef {
		t.Errorf("v2 ask read forced = (present=%t, %+v), want [{ask %s}]", v2Present, v2Forced, firstRef)
	}
}

func TestCreateAskForcedRecordsTheMatchesAtItsOwnCheck(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "OWNR", "Matches at own check", "Spec.\n")
	_, firstRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	// Refusal names only the first answer.
	refused := requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))
	if refs := askCandidateRefs(refused.Candidates); !slices.Equal(refs, []string{firstRef}) {
		t.Fatalf("initial refusal = %v, want [%s]", refs, firstRef)
	}

	// A second matching answer lands between the refusal and the forced create.
	_, secondRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Also keep the offset in the observatory database.", nil)

	forcedResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{"force": true}), "agent-token", "")
	created := requireAnsweredAskCreate(t, forcedResp)

	_, evForced := askOpenedPayloadFor(t, handler, issue.Key, created.ID)
	if evForced == nil {
		t.Fatal("forced ask.opened carries no forced record")
	}
	gotRefs := make([]string, len(evForced.Past))
	for i, m := range evForced.Past {
		gotRefs[i] = m.Ref
	}
	if !slices.Contains(gotRefs, firstRef) || !slices.Contains(gotRefs, secondRef) {
		t.Fatalf("forced.past = %v, want both %s and %s", gotRefs, firstRef, secondRef)
	}
}

func TestCreateAskForcedPastNothingRecordsNothing(t *testing.T) {
	t.Parallel()
	handler, _ := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "FNIL", "Forced past nothing", "Spec.\n")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	// Positive control: a repeat without force is refused.
	requireAskRepeatRefusal(t, askSessionRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/asks", askBody(askRepeatQ1, nil), "agent-token", ""))

	// Force on a question nothing matches: no forced field on the event or ask reads, no asked_past.
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ2, map[string]any{"force": true}), "agent-token", "")
	created := requireAnsweredAskCreate(t, resp)
	if created.Advice != nil && created.Advice.Suggestions != nil && len(created.Advice.Suggestions.AskedPast) != 0 {
		t.Errorf("forced past nothing carried asked_past = %+v", created.Advice.Suggestions.AskedPast)
	}
	rawEv, _ := askOpenedPayloadFor(t, handler, issue.Key, created.ID)
	if v, present := rawEv["forced"]; present {
		t.Errorf("ask.opened carries forced = %#v, want absent", v)
	}
	if present, f := readAskForcedV1(t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+created.ID, nil, "alice")); present {
		t.Errorf("v1 ask read carries forced = %+v, want absent", f)
	}
	if present, f := readAskForcedV2(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+created.ID, nil, "alice")); present {
		t.Errorf("v2 ask read carries forced = %+v, want absent", f)
	}
}

func TestCreateAskForcedWithNoAnswerRecordsNotMade(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := seedAskProjectAndIssue(t, handler, "FNMD", "Forced check not made", "Spec.\n")
	seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, "Persist the calibration offset after every reseat.", nil)

	served.duplicateBound = spentGateBound
	resp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{"force": true}), "agent-token", "")
	created := requireCreatedAsk(t, resp)

	rawEv, evForced := askOpenedPayloadFor(t, handler, issue.Key, created.ID)
	if evForced == nil || !evForced.NotMade || len(evForced.Past) != 0 {
		t.Fatalf("ask.opened forced = %+v (raw=%v), want {past: [], not_made: true}", evForced, rawEv["forced"])
	}
	forcedMap, ok := rawEv["forced"].(map[string]any)
	if !ok {
		t.Fatalf("ask.opened forced raw = %#v, want object", rawEv["forced"])
	}
	if past, ok := forcedMap["past"].([]any); !ok || len(past) != 0 {
		t.Fatalf("ask.opened forced.past raw = %#v, want []", forcedMap["past"])
	}

	v1Present, v1Forced := readAskForcedV1(t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+created.ID, nil, "alice"))
	if !v1Present || v1Forced == nil || !v1Forced.NotMade || len(v1Forced.Past) != 0 {
		t.Fatalf("v1 ask read forced = (present=%t, %+v), want {past: [], not_made: true}", v1Present, v1Forced)
	}
	v2Present, v2Forced := readAskForcedV2(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+created.ID, nil, "alice"))
	if !v2Present || v2Forced == nil || !v2Forced.NotMade || len(v2Forced.Past) != 0 {
		t.Fatalf("v2 ask read forced = (present=%t, %+v), want {past: [], not_made: true}", v2Present, v2Forced)
	}
}

func TestCreateAskForcedPastAForeignMatchAloneRecordsAnEmptyListAndNoNotMade(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	parent := seedAskProjectAndIssue(t, rig.handler, "FPAR", "Foreign parent", "Spec.\n")
	_ = seedAskProjectAndIssue(t, rig.handler, "FCHD", "Child project", "Spec.\n")
	child := seedAskIssue(t, rig.handler, "FCHD", "Child under foreign parent", parent.Key)

	const parentAnswer = "Foreign parent calibration policy."
	parentAskID, parentAskRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+parent.Key+"/asks",
		askRepeatQ1, parentAnswer, nil)
	rig.makeProjectPrivate(t, "FPAR", "alice")

	seeingTok := rig.brokerToken("ses_foreign_force", "alice", "FCHD", "FPAR")
	resp := rig.asBroker(t, seeingTok, http.MethodPost, "/api/v1/issues/"+child.Key+"/asks",
		map[string]any{"question": askRepeatQ1, "force": true})
	created := requireAnsweredAskCreate(t, resp)

	// Stored 201 answer carries no foreign repeat-check match (asked_past is empty/absent).
	if created.Advice != nil && created.Advice.Suggestions != nil && len(created.Advice.Suggestions.AskedPast) != 0 {
		t.Errorf("forced create answer carried foreign asked_past = %+v", created.Advice.Suggestions.AskedPast)
	}
	for _, secret := range []string{parentAskID, parentAskRef, parentAnswer} {
		if strings.Contains(resp.Body.String(), secret) {
			t.Errorf("forced create answer leaked foreign match %q: %s", secret, resp.Body.String())
		}
	}

	// ask.opened payload holds forced: {past: []} and no not_made.
	rawEv, evForced := askOpenedPayloadFor(t, rig.handler, child.Key, created.ID)
	if evForced == nil || evForced.NotMade || len(evForced.Past) != 0 {
		t.Fatalf("ask.opened forced = %+v (raw=%v), want {past: []} with not_made absent", evForced, rawEv["forced"])
	}
	forcedMap, ok := rawEv["forced"].(map[string]any)
	if !ok {
		t.Fatalf("ask.opened forced raw = %#v, want object", rawEv["forced"])
	}
	if past, ok := forcedMap["past"].([]any); !ok || len(past) != 0 {
		t.Fatalf("ask.opened forced.past raw = %#v, want []", forcedMap["past"])
	}
	if _, hasNotMade := forcedMap["not_made"]; hasNotMade {
		t.Fatalf("ask.opened forced carries not_made = %#v, want absent", forcedMap["not_made"])
	}
}

func TestTheForcedRecordShowsAnAuthorReservedMatchToItsAuthorAlone(t *testing.T) {
	t.Parallel()
	handler, database := newDuplicateTestHandler(t)
	issue := seedAskProjectAndIssue(t, handler, "FRSV", "Author reserved forced", "Spec.\n")

	const reservedAnswer = "Author-only calibration offset secret."
	reservedID, reservedRef, _ := seedAnsweredAskOn(t, handler, "/api/v1/issues/"+issue.Key+"/asks",
		askRepeatQ1, reservedAnswer, nil)
	reserveAskForItsAuthor(t, database, reservedID, model.Actor{Kind: "user", ID: "alice"})

	aliceToken := mintPersonalToken(t, handler, "alice", "alice-force", nil)
	bobToken := mintPersonalToken(t, handler, "bob", "bob-reader", nil)

	// Alice forces past her own reserved ask.
	forcedResp := askSessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		askBody(askRepeatQ1, map[string]any{"force": true}), aliceToken.Token, "")
	created := requireAnsweredAskCreate(t, forcedResp)

	// Stored create answer and ask.opened event must not name the reserved match.
	if strings.Contains(forcedResp.Body.String(), reservedRef) || strings.Contains(forcedResp.Body.String(), reservedID) {
		t.Errorf("forced create answer leaked author-reserved match: %s", forcedResp.Body.String())
	}
	rawEv, evForced := askOpenedPayloadFor(t, handler, issue.Key, created.ID)
	if evForced == nil || evForced.NotMade || len(evForced.Past) != 0 {
		t.Fatalf("ask.opened forced = %+v (raw=%v), want {past: []} without reserved match", evForced, rawEv["forced"])
	}

	// Author (alice's session) reads the match on v1 and v2 ask reads.
	for _, ver := range []struct {
		name string
		path string
		read func(*testing.T, *httptest.ResponseRecorder) (bool, *forcedAskWire)
	}{
		{"v1", "/api/v1/asks/" + created.ID, readAskForcedV1},
		{"v2", "/api/v2/asks/" + created.ID, readAskForcedV2},
	} {
		aPres, aForced := ver.read(t, askSessionRequest(t, handler, http.MethodGet, ver.path, nil, aliceToken.Token, ""))
		if !aPres || aForced == nil || len(aForced.Past) != 1 || aForced.Past[0].Ref != reservedRef {
			t.Errorf("author %s ask read forced = (present=%t, %+v), want [%s]", ver.name, aPres, aForced, reservedRef)
		}
		bResp := askSessionRequest(t, handler, http.MethodGet, ver.path, nil, bobToken.Token, "")
		bPres, bForced := ver.read(t, bResp)
		if bPres && bForced != nil && len(bForced.Past) != 0 {
			t.Errorf("other session %s ask read saw reserved match: %+v", ver.name, bForced)
		}
		if strings.Contains(bResp.Body.String(), reservedRef) || strings.Contains(bResp.Body.String(), reservedID) {
			t.Errorf("other session %s ask read body leaked reserved match: %s", ver.name, bResp.Body.String())
		}
	}

	// Near-copy-check reads: author sees the reserved match in restricted_candidates; bob sees none.
	alicePage := askNearCopyChecksV1(t, handler, "FRSV", "alice")
	var rowID string
	for _, r := range askNearCopyRowsOfKind(alicePage.Checks, "ask") {
		if deref(r.Ask) == created.ID {
			rowID = r.ID
			if len(r.Candidates) != 0 {
				t.Errorf("reserved match placed in candidates = %+v, want restricted_candidates alone", r.Candidates)
			}
			if len(r.RestrictedCandidates) != 1 || r.RestrictedCandidates[0].Key != reservedRef {
				t.Errorf("author restricted_candidates = %+v, want [%s]", r.RestrictedCandidates, reservedRef)
			}
		}
	}
	if rowID == "" {
		t.Fatalf("no near_copy_checks ask row found for forced ask %s", created.ID)
	}
	for _, route := range []string{
		"/api/v1/near-copy-checks?project=FRSV",
		"/api/v1/near-copy-checks/" + rowID,
		"/api/v2/projects/FRSV/near-copy-checks",
		"/api/v2/near-copy-checks/" + rowID,
	} {
		aResp := askSessionRequest(t, handler, http.MethodGet, route, nil, aliceToken.Token, "")
		if aResp.Code != http.StatusOK || !strings.Contains(aResp.Body.String(), reservedRef) {
			t.Errorf("author GET %s: status=%d, want %s in body=%s", route, aResp.Code, reservedRef, aResp.Body.String())
		}
		bResp := askSessionRequest(t, handler, http.MethodGet, route, nil, bobToken.Token, "")
		if bResp.Code != http.StatusOK {
			t.Fatalf("bob GET %s: status=%d body=%s", route, bResp.Code, bResp.Body.String())
		}
		if strings.Contains(bResp.Body.String(), reservedRef) || strings.Contains(bResp.Body.String(), reservedID) ||
			strings.Contains(bResp.Body.String(), reservedAnswer) {
			t.Errorf("bob GET %s leaked reserved match: %s", route, bResp.Body.String())
		}
	}
}

func TestTheForcedRecordShowsOnlyWhatTheReaderSees(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	parent := seedAskProjectAndIssue(t, rig.handler, "PRIVR", "Private parent", "Spec.\n")
	_ = seedAskProjectAndIssue(t, rig.handler, "PUBC", "Public child project", "Spec.\n")
	child := seedAskIssue(t, rig.handler, "PUBC", "Public child", parent.Key)

	const parentAnswer = "Classified observatory calibration answer."
	parentAskID, parentAskRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+parent.Key+"/asks",
		askRepeatQ1, parentAnswer, nil)
	rig.makeProjectPrivate(t, "PRIVR", "alice")

	// Writer sees both PUBC and PRIVR; forces past the parent's answer.
	writerTok := rig.brokerToken("ses_writer_vis", "alice", "PUBC", "PRIVR")
	forcedResp := rig.asBroker(t, writerTok, http.MethodPost, "/api/v1/issues/"+child.Key+"/asks",
		map[string]any{"question": askRepeatQ1, "force": true})
	created := requireAnsweredAskCreate(t, forcedResp)

	// Find the forced ask's near_copy_checks row id as the writer.
	writerChecksResp := rig.asBroker(t, writerTok, http.MethodGet, "/api/v1/near-copy-checks?project=PUBC", nil)
	if writerChecksResp.Code != http.StatusOK {
		t.Fatalf("writer GET near-copy-checks: status=%d body=%s", writerChecksResp.Code, writerChecksResp.Body.String())
	}
	var rowID string
	for _, r := range askNearCopyRowsOfKind(decodeBody[askNearCopyPageV1Wire](t, writerChecksResp).Checks, "ask") {
		if deref(r.Ask) == created.ID {
			rowID = r.ID
			if len(r.Candidates) != 0 {
				t.Errorf("foreign match in candidates = %+v, want restricted_candidates alone", r.Candidates)
			}
			if len(r.RestrictedCandidates) != 1 || r.RestrictedCandidates[0].Key != parentAskRef ||
				r.RestrictedCandidates[0].Project != "PRIVR" {
				t.Errorf("writer restricted_candidates = %+v, want [%s in PRIVR]", r.RestrictedCandidates, parentAskRef)
			}
			if r.Parent != nil {
				t.Errorf("row parent = %q, want null for cross-project parent", *r.Parent)
			}
		}
	}
	if rowID == "" {
		t.Fatalf("no near_copy_checks ask row found for %s", created.ID)
	}

	// Reader (bob, who sees only PUBC) reads every surface: no reference, first line, project or
	// score of the parent's ask in any of them.
	readerRoutes := []string{
		"/api/v1/asks/" + created.ID,
		"/api/v2/asks/" + created.ID,
		"/api/v1/issues/" + child.Key + "/events?after=0&limit=200",
		"/api/v2/issues/" + child.Key + "/events",
		"/api/v1/near-copy-checks?project=PUBC",
		"/api/v1/near-copy-checks/" + rowID,
		"/api/v2/projects/PUBC/near-copy-checks",
		"/api/v2/near-copy-checks/" + rowID,
	}
	for _, route := range readerRoutes {
		resp := dispatchRequest(t, rig.handler, http.MethodGet, route, nil, "bob")
		if resp.Code != http.StatusOK {
			t.Fatalf("bob GET %s: status=%d body=%s", route, resp.Code, resp.Body.String())
		}
		for _, secret := range []string{parentAskID, parentAskRef, parentAnswer} {
			if strings.Contains(resp.Body.String(), secret) {
				t.Errorf("bob GET %s leaked %q: %s", route, secret, resp.Body.String())
			}
		}
	}
	// Specifically assert bob's near-copy-check single read carries no candidates or restricted scores.
	bobRow := decodeBody[askNearCopyCheckWire](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/near-copy-checks/"+rowID, nil, "bob"))
	if len(bobRow.Candidates) != 0 || len(bobRow.RestrictedCandidates) != 0 {
		t.Errorf("bob row candidates=%+v restricted=%+v, want both empty", bobRow.Candidates, bobRow.RestrictedCandidates)
	}

	// Writer reads the parent's match on v1 and v2 ask reads and on all four near-copy-check reads,
	// and on NO event (events hold own-project matches alone for every reader).
	wV1Pres, wV1Forced := readAskForcedV1(t, rig.asBroker(t, writerTok, http.MethodGet, "/api/v1/asks/"+created.ID, nil))
	if !wV1Pres || wV1Forced == nil || len(wV1Forced.Past) != 1 || wV1Forced.Past[0].Ref != parentAskRef {
		t.Errorf("writer v1 ask read forced = (present=%t, %+v), want [%s]", wV1Pres, wV1Forced, parentAskRef)
	}
	wV2Pres, wV2Forced := readAskForcedV2(t, rig.asBroker(t, writerTok, http.MethodGet, "/api/v2/asks/"+created.ID, nil))
	if !wV2Pres || wV2Forced == nil || len(wV2Forced.Past) != 1 || wV2Forced.Past[0].Ref != parentAskRef {
		t.Errorf("writer v2 ask read forced = (present=%t, %+v), want [%s]", wV2Pres, wV2Forced, parentAskRef)
	}
	for _, route := range []string{
		"/api/v1/near-copy-checks?project=PUBC",
		"/api/v1/near-copy-checks/" + rowID,
		"/api/v2/projects/PUBC/near-copy-checks",
		"/api/v2/near-copy-checks/" + rowID,
	} {
		resp := rig.asBroker(t, writerTok, http.MethodGet, route, nil)
		if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), parentAskRef) {
			t.Errorf("writer GET %s: status=%d, want %s in body=%s", route, resp.Code, parentAskRef, resp.Body.String())
		}
	}
	for _, route := range []string{
		"/api/v1/issues/" + child.Key + "/events?after=0&limit=200",
		"/api/v2/issues/" + child.Key + "/events",
	} {
		resp := rig.asBroker(t, writerTok, http.MethodGet, route, nil)
		if resp.Code != http.StatusOK {
			t.Fatalf("writer GET %s: status=%d body=%s", route, resp.Code, resp.Body.String())
		}
		if strings.Contains(resp.Body.String(), parentAskRef) || strings.Contains(resp.Body.String(), parentAskID) {
			t.Errorf("writer GET %s carried foreign match on an event: %s", route, resp.Body.String())
		}
	}
}

func TestCreateAskForcedPastAForeignMatchCommitsItsRecordWithTheAsk(t *testing.T) {
	t.Parallel()
	rig := newAskRepeatRig(t)
	parent := seedAskProjectAndIssue(t, rig.handler, "ATOM", "Parent project", "Spec.\n")
	_ = seedAskProjectAndIssue(t, rig.handler, "ATMC", "Child project", "Spec.\n")
	child := seedAskIssue(t, rig.handler, "ATMC", "Child issue", parent.Key)

	_, parentAskRef, _ := seedAnsweredAskOn(t, rig.handler, "/api/v1/issues/"+parent.Key+"/asks",
		askRepeatQ1, "Parent calibration rule.", nil)
	rig.makeProjectPrivate(t, "ATOM", "alice")
	writerTok := rig.brokerToken("ses_atomic_force", "alice", "ATMC", "ATOM")

	// Make the forced ask's near_copy_checks insert fail.
	for _, stmt := range []string{
		`create function ask_repeat_fail_forced_row() returns trigger language plpgsql as $$
		begin raise exception 'forced near_copy_checks row refused'; end $$`,
		`create trigger ask_repeat_fail_forced_row before insert on near_copy_checks
		  for each row when (new.outcome = 'forced') execute function ask_repeat_fail_forced_row()`,
	} {
		if _, err := rig.database.Pool.Exec(context.Background(), stmt); err != nil {
			t.Fatalf("install forced-row failure trigger: %v", err)
		}
	}

	before := snapshotIssueAskOwner(t, rig.handler, rig.database, child.Key, "", "ses_atomic_force", "alice")
	failed := rig.asBroker(t, writerTok, http.MethodPost, "/api/v1/issues/"+child.Key+"/asks",
		map[string]any{"question": askRepeatQ1, "force": true})
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("forced ask with failing row write: status=%d body=%s, want 500", failed.Code, failed.Body.String())
	}
	afterFail := snapshotIssueAskOwner(t, rig.handler, rig.database, child.Key, "", "ses_atomic_force", "alice")
	assertAskOwnerUnchanged(t, "failed forced row commit", before, afterFail)

	// Drop the trigger so the row write succeeds: the ask and its row with the restricted match
	// both commit and read back.
	if _, err := rig.database.Pool.Exec(context.Background(),
		`drop trigger ask_repeat_fail_forced_row on near_copy_checks; drop function ask_repeat_fail_forced_row()`); err != nil {
		t.Fatalf("drop forced-row failure trigger: %v", err)
	}
	succeeded := rig.asBroker(t, writerTok, http.MethodPost, "/api/v1/issues/"+child.Key+"/asks",
		map[string]any{"question": askRepeatQ1, "force": true})
	created := requireAnsweredAskCreate(t, succeeded)

	wPres, wForced := readAskForcedV1(t, rig.asBroker(t, writerTok, http.MethodGet, "/api/v1/asks/"+created.ID, nil))
	if !wPres || wForced == nil || len(wForced.Past) != 1 || wForced.Past[0].Ref != parentAskRef {
		t.Fatalf("after commit, writer ask read forced = (present=%t, %+v), want [%s]", wPres, wForced, parentAskRef)
	}
	rowsResp := rig.asBroker(t, writerTok, http.MethodGet, "/api/v1/near-copy-checks?project=ATMC", nil)
	if rowsResp.Code != http.StatusOK {
		t.Fatalf("read ATMC near-copy-checks: status=%d body=%s", rowsResp.Code, rowsResp.Body.String())
	}
	found := false
	for _, r := range askNearCopyRowsOfKind(decodeBody[askNearCopyPageV1Wire](t, rowsResp).Checks, "ask") {
		if deref(r.Ask) == created.ID {
			found = true
			if r.Outcome != nearCopyForced || len(r.RestrictedCandidates) != 1 || r.RestrictedCandidates[0].Key != parentAskRef {
				t.Fatalf("committed forced row = %+v, want forced with restricted [%s]", r, parentAskRef)
			}
		}
	}
	if !found {
		t.Fatalf("no near_copy_checks row read back for committed forced ask %s", created.ID)
	}
}

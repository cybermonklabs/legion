// packages/envoy/internal/cipher/api/judge_routes_test.go
// The routes cipher-judge calls as the caller judge, over real HTTP against a real Postgres: GET
// /v1/judge/held, the requests the judge holds with the facts its checks read; POST
// /v1/judge/verdicts, one verdict committed in the decision's own transaction at the scope the
// judge read, or handed to the request's person; and GET /v1/judge/scopes, one key's facts. Who
// reaches them is the judgesRequests power, which the caller judge alone holds and which reaches
// nothing else; the access review also reads GET /v1/judge/scopes (readsJudgeScopes), for replay.
//
// The request machine holds a request for the judge only on a broker beside which the judge runs
// (requests.Machine.JudgeRemote, which a judge entry of BROKER_API_ACCOUNTS sets in cipherd), so
// each rig sets that switch (withJudge).
package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const (
	// judgeAccount is the ServiceAccount BROKER_API_ACCOUNTS names as the caller judge, which
	// holds judgesRequests and nothing else.
	judgeAccount = "system:serviceaccount:example-ns:example-judge"
	judgeCaller  = "judge"
	// judgedIssue is the Dispatch issue every held request's signed reason names, and
	// judgedReason that reason.
	judgedIssue  = "ACME-7"
	judgedReason = judgedIssue + ": export the payroll for the quarter's close"
	// verdictModel is the model every verdict here names.
	verdictModel = "stand-in-model"
	// deelGuidance is the guidance withJudge tags DEEL_API_KEY with.
	deelGuidance = "grant for the payroll export job"
)

// promptDigest is a prompt digest of the form a verdict carries.
var promptDigest = requests.GuidanceDigest("the judge's prompt")

// judgeRig is the test server with the judge's tags and switch (withJudge) and four listed callers:
// Dispatch's server, the judge, the access review and the Envoy listener, each with its own
// projected token.
type judgeRig struct {
	*testServer
	judgeToken, reviewToken, listenerToken string
}

func newJudgeRig(t *testing.T, adjust func(*api.Deps)) *judgeRig {
	t.Helper()
	return newProfiledJudgeRig(t, "", adjust)
}

func newProfiledJudgeRig(t *testing.T, file string, adjust func(*api.Deps)) *judgeRig {
	t.Helper()
	ts := newProfiledTestServer(t, file, func(d *api.Deps) {
		withJudge(t)(d)
		d.APIAccounts[inCluster(judgeAccount)] = ciphertest.Caller(t, judgeCaller)
		d.APIAccounts[inCluster(reviewAccount)] = ciphertest.Caller(t, reviewCaller)
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
		if adjust != nil {
			adjust(d)
		}
	})
	return &judgeRig{
		testServer: ts, judgeToken: ts.accountToken(t, judgeAccount, "", time.Hour),
		reviewToken: ts.accountToken(t, reviewAccount, "", time.Hour), listenerToken: ts.accountToken(t, listenerAccount, "", time.Hour),
	}
}

// heldRequest is one request the rig's judge holds, and the session that asked.
type heldRequest struct {
	recordID, requestID, enrollmentID string
	key                               *ecdsa.PrivateKey
}

// hold makes one request for names from a session of testApprover's own, which the judge holds.
func (r *judgeRig) hold(t *testing.T, reason string, lifetime int, names ...string) heldRequest {
	t.Helper()
	enrollmentID, key := r.newSessionEnrollment(t, "judged-"+uuid.NewString(), testApprover)
	status, created, body := r.createFor(t, key, enrollmentID, reason, lifetime, names...)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil || created.JudgeDeciding == nil || !*created.JudgeDeciding {
		t.Fatalf("POST /v1/requests for %v = %d %s; want a pending request the judge holds", names, status, body)
	}
	return heldRequest{recordID: *created.RecordID, requestID: created.RequestID, enrollmentID: enrollmentID, key: key}
}

// retag puts secret into the rig's store and has the policy read it again.
func (r *judgeRig) retag(t *testing.T, secret memory.Secret) {
	t.Helper()
	r.Secrets.Put(secret)
	if err := r.machine.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh: %v", err)
	}
}

// as calls method path as the caller whose token is bearer.
func (r *judgeRig) as(t *testing.T, bearer, method, path string, body any) (int, []byte) {
	t.Helper()
	return r.req(t, method, path, map[string]string{"Authorization": "Bearer " + bearer}, body)
}

// held reads GET /v1/judge/held with query as the judge, which must answer 200.
func (r *judgeRig) held(t *testing.T, query string) wire.JudgeHeldResponse {
	t.Helper()
	status, body := r.as(t, r.judgeToken, http.MethodGet, "/v1/judge/held"+query, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/judge/held%s = %d %s; want 200", query, status, body)
	}
	return decode[wire.JudgeHeldResponse](t, body)
}

// heldRecord is the held answer's one record recordID, read as the judge reads it before the model.
func (r *judgeRig) heldRecord(t *testing.T, recordID string) wire.JudgeHeldRecord {
	t.Helper()
	answer := r.held(t, "?record="+recordID)
	if len(answer.Records) != 1 || answer.Records[0].RecordID != recordID {
		t.Fatalf("GET /v1/judge/held?record=%s holds %+v; want that record alone", recordID, answer.Records)
	}
	return answer.Records[0]
}

// post posts v as the judge.
func (r *judgeRig) post(t *testing.T, v wire.JudgeVerdict) (int, []byte) {
	t.Helper()
	return r.as(t, r.judgeToken, http.MethodPost, "/v1/judge/verdicts", v)
}

// passedChecks is the six checks a run makes before the model, each passed.
func passedChecks() []wire.JudgeCheck {
	var checks []wire.JudgeCheck
	for _, name := range []string{"judge-tag", "lifetime", "policy", "admin", "withheld", "project"} {
		checks = append(checks, wire.JudgeCheck{Check: name, Passed: true})
	}
	return checks
}

// callVerdict is what a key's call did for its word, as a request.judged row's calls name it.
func callVerdict(word string) string {
	switch word {
	case wire.VerdictGrant:
		return "granted"
	case wire.VerdictDeny:
		return "denied"
	case wire.VerdictPerson:
		return "person"
	}
	return "failed"
}

// verdictOn is the verdict of a run that asked the model about rec: the scope digest and the policy
// revision the judge read, six passed checks, and word with reason for each key the request needs
// a decision for, each in a call of its own.
func verdictOn(rec wire.JudgeHeldRecord, word, reason string) wire.JudgeVerdict {
	v := wire.JudgeVerdict{
		RecordID: rec.RecordID, ScopeDigest: rec.ScopeDigest, PolicyRevision: rec.PolicyRevision,
		Model: verdictModel, PromptDigest: promptDigest, Outcome: wire.VerdictDecide, Checks: passedChecks(),
		Usage: &wire.JudgeUsage{Input: 1200, Output: 40, Metered: true},
	}
	for _, c := range rec.Checks {
		if c.Decided {
			v.Keys = append(v.Keys, wire.JudgeVerdictKey{Name: c.Name, Word: word, Reason: reason})
			v.Calls = append(v.Calls, wire.JudgeCall{Key: c.Name, Verdict: callVerdict(word), Reason: reason})
		}
	}
	return v
}

// handOverOn is the verdict of a run of rec that ended before the model, with checks.
func handOverOn(rec wire.JudgeHeldRecord, checks ...wire.JudgeCheck) wire.JudgeVerdict {
	return wire.JudgeVerdict{
		RecordID: rec.RecordID, ScopeDigest: rec.ScopeDigest, PolicyRevision: rec.PolicyRevision,
		Model: verdictModel, PromptDigest: promptDigest, Outcome: wire.VerdictHandOver, Checks: checks,
	}
}

// judgedRowOf is one request.judged audit row as this file reads it: its checks and calls, read
// whole, and what its transaction wrote of the request (verdict, applied, not_applied).
type judgedRowOf struct {
	Checks     []wire.JudgeCheck `json:"checks"`
	Calls      []wire.JudgeCall  `json:"calls"`
	Verdict    string            `json:"verdict"`
	Applied    any               `json:"applied"`
	NotApplied string            `json:"not_applied"`
	Model      string            `json:"model"`
}

// judgedRows is every request.judged row of requestID, in the order they were written.
func (r *judgeRig) judgedRows(t *testing.T, requestID string) []judgedRowOf {
	t.Helper()
	rows, err := r.Store.Pool.Query(t.Context(), `select detail from audit where kind = 'request.judged' and request_id = $1 order by id`, requestID)
	if err != nil {
		t.Fatalf("read the request.judged rows of %s: %v", requestID, err)
	}
	details, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the request.judged rows of %s: %v", requestID, err)
	}
	judged := make([]judgedRowOf, len(details))
	for i, raw := range details {
		if err := json.Unmarshal(raw, &judged[i]); err != nil {
			t.Fatalf("decode the request.judged row %s: %v", raw, err)
		}
	}
	return judged
}

// written is what the store holds of requestID: its audit kinds in order, its grants, its state
// and whether the judge's hold is ahead.
type written struct {
	kinds  []string
	grants int
	state  string
	held   bool
}

func (r *judgeRig) written(t *testing.T, requestID string) written {
	t.Helper()
	var w written
	rows, err := r.Store.Pool.Query(t.Context(), `select kind from audit where request_id = $1 order by id`, requestID)
	if err != nil {
		t.Fatalf("read the audit rows of %s: %v", requestID, err)
	}
	if w.kinds, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		t.Fatalf("read the audit rows of %s: %v", requestID, err)
	}
	if err := r.Store.Pool.QueryRow(t.Context(), `select (select count(*) from grants where request_id = $1), state, coalesce(judge_until > now(), false) from requests where id = $1`, requestID).
		Scan(&w.grants, &w.state, &w.held); err != nil {
		t.Fatalf("read request %s: %v", requestID, err)
	}
	return w
}

// count is how many of kinds are kind.
func count(kinds []string, kind string) int {
	n := 0
	for _, k := range kinds {
		if k == kind {
			n++
		}
	}
	return n
}

// onPersonsList reports whether testApprover's pending list, as Dispatch's server reads it, holds
// recordID.
func (r *judgeRig) onPersonsList(t *testing.T, recordID string) bool {
	t.Helper()
	status, body := r.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/pending = %d %s", status, body)
	}
	return strings.Contains(string(body), recordID)
}

// requireConflict fails t unless status and body are 409 code, which must be the wire's spelling.
func requireConflict(t *testing.T, what string, status int, body []byte, code string) {
	t.Helper()
	if got := decode[wireError](t, body); status != http.StatusConflict || got.Code != code {
		t.Fatalf("%s = %d %s; want 409 %s", what, status, body, code)
	}
}

// requireHandedOver fails t unless the request rec names went to its person: pending, no grant,
// no decision row, its hold ended, on its person's list, and one request.judged row, handed to the
// person, which answers.
func (r *judgeRig) requireHandedOver(t *testing.T, h heldRequest) judgedRowOf {
	t.Helper()
	w := r.written(t, h.requestID)
	if w.state != "pending" || w.grants != 0 || w.held || count(w.kinds, "request.granted")+count(w.kinds, "request.denied") != 0 {
		t.Fatalf("request %s is %s with %d grants, held %v, rows %v; want it pending, with no grant and no decision row, its hold ended", h.requestID, w.state, w.grants, w.held, w.kinds)
	}
	judged := r.judgedRows(t, h.requestID)
	if len(judged) != 1 || judged[0].Verdict != requests.JudgedHandedOver || judged[0].Model != verdictModel {
		t.Fatalf("request %s's request.judged rows = %+v; want one, handed to the person, naming the model", h.requestID, judged)
	}
	if !r.onPersonsList(t, h.recordID) {
		t.Fatalf("record %s is not on its person's list after its hand-over", h.recordID)
	}
	return judged[0]
}

// TestOnlyTheJudgeCallerReachesTheJudgeRoutes: each of the three judge routes answers the caller
// judge, and refuses Dispatch's server, the Envoy listener and the access review 403
// ACCOUNT_LACKS_POWER, and a call with no token 401; the scopes route answers 404 for a name that
// is no key of tier judge and no candidate.
func TestOnlyTheJudgeCallerReachesTheJudgeRoutes(t *testing.T) {
	t.Parallel()
	r := newJudgeRig(t, nil)
	h := r.hold(t, judgedReason, 600, "DEEL_API_KEY")
	rec := r.heldRecord(t, h.recordID)
	routes := []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/v1/judge/held", nil},
		{http.MethodGet, "/v1/judge/scopes?name=DEEL_API_KEY", nil},
		{http.MethodPost, "/v1/judge/verdicts", handOverOn(rec, wire.JudgeCheck{Check: "dispatch", Detail: "issue ACME-7 could not be read"})},
	}
	for _, route := range routes {
		what := route.method + " " + route.path
		for caller, bearer := range map[string]string{"dispatch": r.uiToken, "listener": r.listenerToken, "access-review": r.reviewToken} {
			if caller == "access-review" && route.path == "/v1/judge/scopes?name=DEEL_API_KEY" {
				// The access review reads scopes (readsJudgeScopes), for cipher-judge replay.
				continue
			}
			status, body := r.as(t, bearer, route.method, route.path, route.body)
			if got := decode[wireError](t, body); status != http.StatusForbidden || got.Code != "ACCOUNT_LACKS_POWER" {
				t.Errorf("%s as %s = %d %s; want 403 ACCOUNT_LACKS_POWER", what, caller, status, body)
			}
		}
		if status, body := r.req(t, route.method, route.path, nil, route.body); status != http.StatusUnauthorized {
			t.Errorf("%s with no token = %d %s; want 401", what, status, body)
		}
	}
	// The judge's own calls, last, since its verdict hands the request over.
	for _, route := range routes {
		if status, body := r.as(t, r.judgeToken, route.method, route.path, route.body); status != http.StatusOK {
			t.Errorf("%s as judge = %d %s; want 200", route.method+" "+route.path, status, body)
		}
	}
	if status, body := r.as(t, r.judgeToken, http.MethodGet, "/v1/judge/scopes?name=WORKER_TOKEN", nil); status != http.StatusNotFound || decode[wireError](t, body).Code != "NO_JUDGE_SCOPE" {
		t.Errorf("GET /v1/judge/scopes?name=WORKER_TOKEN as judge = %d %s; want 404 NO_JUDGE_SCOPE for an agent-tier key", status, body)
	}
}

// TestOnlyTheJudgeRowHoldsJudgesRequests walks every caller name the broker knows (accountPowers,
// through api.KnownCallers), each listed for an account of its own: only the caller judge reaches
// GET /v1/judge/held, and every other name is refused 403 ACCOUNT_LACKS_POWER, so judgesRequests is
// no other row's.
func TestOnlyTheJudgeRowHoldsJudgesRequests(t *testing.T) {
	t.Parallel()
	account := func(name string) string { return "system:serviceaccount:example-ns:caller-" + name }
	ts := newTestServerWith(t, func(d *api.Deps) {
		for _, name := range api.KnownCallers() {
			d.APIAccounts[inCluster(account(name))] = ciphertest.Caller(t, name)
		}
	})
	if !slices.Contains(api.KnownCallers(), judgeCaller) {
		t.Fatalf("the broker's callers %v name no judge", api.KnownCallers())
	}
	for _, name := range api.KnownCallers() {
		status, body := ts.req(t, http.MethodGet, "/v1/judge/held", map[string]string{"Authorization": "Bearer " + ts.accountToken(t, account(name), "", time.Hour)}, nil)
		switch {
		case name == judgeCaller && status != http.StatusOK:
			t.Errorf("GET /v1/judge/held as %s = %d %s; want 200", name, status, body)
		case name != judgeCaller && (status != http.StatusForbidden || decode[wireError](t, body).Code != "ACCOUNT_LACKS_POWER"):
			t.Errorf("GET /v1/judge/held as %s = %d %s; want 403 ACCOUNT_LACKS_POWER, judgesRequests being the judge's alone", name, status, body)
		}
	}
}

// TestTheJudgeCallerReachesNoOtherRoute walks every route a listed caller's token authenticates
// (api.KeySetRoutes' account rows): the caller judge is refused 403 ACCOUNT_LACKS_POWER on each but
// the three judge routes, before any of them reads its path or its body.
func TestTheJudgeCallerReachesNoOtherRoute(t *testing.T) {
	t.Parallel()
	r := newJudgeRig(t, nil)
	var own []string
	for _, route := range api.KeySetRoutes() {
		if route.Class != api.KeySetAccount {
			continue
		}
		if strings.HasPrefix(route.Pattern, "/v1/judge/") {
			own = append(own, route.Method+" "+route.Pattern)
			continue
		}
		path := concretePath(route.Pattern)
		status, body := r.as(t, r.judgeToken, route.Method, path, nil)
		if got := decode[wireError](t, body); status != http.StatusForbidden || got.Code != "ACCOUNT_LACKS_POWER" {
			t.Errorf("%s %s as judge = %d %s; want 403 ACCOUNT_LACKS_POWER", route.Method, path, status, body)
		}
	}
	slices.Sort(own)
	if want := []string{"GET /v1/judge/held", "GET /v1/judge/scopes", "POST /v1/judge/verdicts"}; !slices.Equal(own, want) {
		t.Fatalf("the judge's own account routes are %v; want %v", own, want)
	}
}

// TestTheHeldAnswerNamesEachHeldRequestAndItsFacts: GET /v1/judge/held names each request the judge
// holds, in record id order, and no other (a request its person decides, a grant made at once),
// each with its names, reason, approver, requester, the projects its credential names, lifetime,
// hold, each key's tier, guidance, guidance digest and judge seconds, each name's check facts, and
// the record's scope digest and policy revision as the machine reads them. Each poll answers the
// whole set, a page of requests.JudgeHeldPage at a time: a full page names its last record id as
// next_after, ?after= that id answers the records past it, and the set's last page names none.
// ?record= answers that record, and 404 JUDGE_NOT_HOLDING once it went to its person. test_store
// says whether the store is a development store.
func TestTheHeldAnswerNamesEachHeldRequestAndItsFacts(t *testing.T) {
	t.Parallel()
	r := newJudgeRig(t, nil)
	r.retag(t, policytest.Secret("PERSON_KEY", testApprover, policy.TierHuman, "person-v1"))

	owned := r.hold(t, judgedReason, 600, "DEEL_API_KEY")
	if _, err := r.Store.Pool.Exec(t.Context(), `update enrollments set projects = $2 where id = $1`, owned.enrollmentID, []string{"ACME"}); err != nil {
		t.Fatalf("name the session's projects: %v", err)
	}
	shared := r.hold(t, judgedIssue+": read the shared key", 300, "SHARED_KEY")
	if status, card, body := r.createFor(t, owned.key, owned.enrollmentID, judgedReason, 600, "PERSON_KEY"); status != http.StatusOK || card.State != "pending" || card.JudgeDeciding != nil {
		t.Fatalf("a request for PERSON_KEY = %d %s; want a card its person decides", status, body)
	}
	if status, granted, body := r.createFor(t, owned.key, owned.enrollmentID, judgedReason, 600, "WORKER_TOKEN"); status != http.StatusOK || granted.State != "granted" {
		t.Fatalf("a request for WORKER_TOKEN = %d %s; want it granted at once", status, body)
	}

	answer := r.held(t, "")
	if answer.TestStore {
		t.Errorf("test_store = true on a broker of the AWS store; want false")
	}
	if got := recordIDs(answer.Records); !slices.Equal(got, sortedIDs(owned.recordID, shared.recordID)) || answer.NextAfter != "" {
		t.Fatalf("GET /v1/judge/held holds %v and names next_after %q; want the two held requests in record id order, no other, and no page after", got, answer.NextAfter)
	}
	byRecord := map[string]wire.JudgeHeldRecord{}
	for _, rec := range answer.Records {
		byRecord[rec.RecordID] = rec
	}
	set := r.machine.Policy.Get()
	for i, want := range []struct {
		held                heldRequest
		name, approver      string
		projects            []string
		lifetime, seconds   int
		guidance, reasonFor string
	}{
		{owned, "DEEL_API_KEY", testApprover, []string{"ACME"}, 600, 900, deelGuidance, judgedReason},
		{shared, "SHARED_KEY", record.AnyoneApprover, []string{}, 300, 300, policytest.JudgedGuidance, judgedIssue + ": read the shared key"},
	} {
		got := byRecord[want.held.recordID]
		_, digest, err := r.machine.RecordScope(t.Context(), want.held.recordID)
		if err != nil {
			t.Fatalf("RecordScope(%s): %v", want.held.recordID, err)
		}
		if got.RequestID != want.held.requestID || !slices.Equal(got.Names, []string{want.name}) || got.Reason != want.reasonFor || got.Approver != want.approver ||
			got.Requester != (wire.JudgeRequester{EnrollmentID: want.held.enrollmentID}) || !slices.Equal(got.Projects, want.projects) ||
			got.LifetimeSeconds == nil || *got.LifetimeSeconds != want.lifetime || got.ScopeDigest != digest || got.PolicyRevision != set.Head.Revision || got.PolicyRevision == 0 {
			t.Errorf("record %d = %+v; want request %s for %s, reason %q, approver %s, requester %s, projects %v, lifetime %d, scope digest %s at revision %d",
				i, got, want.held.requestID, want.name, want.reasonFor, want.approver, want.held.enrollmentID, want.projects, want.lifetime, digest, set.Head.Revision)
		}
		if !got.HoldEnds.After(time.Now()) || got.HoldEnds.After(time.Now().Add(requests.JudgeHold+time.Minute)) {
			t.Errorf("record %d's hold ends %s; want within the judge's hold of now", i, got.HoldEnds)
		}
		wantKey := wire.JudgeKey{Name: want.name, Tier: wire.JudgeTier, Guidance: want.guidance, GuidanceDigest: requests.GuidanceDigest(want.guidance), MaxGrantSeconds: int64(want.seconds), TargetKind: record.TargetGitHubRepository}
		if len(got.Keys) != 1 || got.Keys[0] != wantKey {
			t.Errorf("record %d's keys = %+v; want %+v", i, got.Keys, wantKey)
		}
		wantFacts := wire.JudgeKeyChecks{Name: want.name, Decided: true, JudgeSeconds: int64(want.seconds), Outcome: policy.Approval}
		if len(got.Checks) != 1 || got.Checks[0] != wantFacts {
			t.Errorf("record %d's check facts = %+v; want %+v", i, got.Checks, wantFacts)
		}
	}

	// The whole set, page by page: with fifteen more held, the first page holds the sixteen lowest
	// record ids and names the last of them, and the page after it holds the seventeenth and names
	// none.
	ids := []string{owned.recordID, shared.recordID}
	for range requests.JudgeHeldPage - 1 {
		ids = append(ids, r.hold(t, judgedReason, 600, "DEEL_API_KEY").recordID)
	}
	ids = sortedIDs(ids...)
	first := r.held(t, "")
	if got := recordIDs(first.Records); !slices.Equal(got, ids[:requests.JudgeHeldPage]) || first.NextAfter != ids[requests.JudgeHeldPage-1] {
		t.Fatalf("GET /v1/judge/held of %d held requests = %v next_after %q; want the first %d record ids and the last of them", len(ids), got, first.NextAfter, requests.JudgeHeldPage)
	}
	if last := r.held(t, "?after="+first.NextAfter); !slices.Equal(recordIDs(last.Records), ids[requests.JudgeHeldPage:]) || last.NextAfter != "" {
		t.Fatalf("GET /v1/judge/held?after=%s = %v next_after %q; want the record past it alone and no page after", first.NextAfter, recordIDs(last.Records), last.NextAfter)
	}
	if status, body := r.as(t, r.judgeToken, http.MethodGet, "/v1/judge/held?after=not-a-record-id", nil); status != http.StatusBadRequest || decode[wireError](t, body).Code != "RECORD_ID_INPUT" {
		t.Errorf("GET /v1/judge/held?after=not-a-record-id = %d %s; want 400 RECORD_ID_INPUT", status, body)
	}

	if one := r.heldRecord(t, shared.recordID); !slices.Equal(one.Names, []string{"SHARED_KEY"}) {
		t.Fatalf("GET /v1/judge/held?record=%s = %+v; want the shared request", shared.recordID, one)
	}
	if status, body := r.post(t, handOverOn(byRecord[shared.recordID], wire.JudgeCheck{Check: "dispatch", Detail: "issue ACME-7 could not be read"})); status != http.StatusOK {
		t.Fatalf("the hand-over of %s = %d %s; want 200", shared.recordID, status, body)
	}
	status, body := r.as(t, r.judgeToken, http.MethodGet, "/v1/judge/held?record="+shared.recordID, nil)
	if got := decode[wireError](t, body); status != http.StatusNotFound || got.Code != wire.CodeJudgeNotHolding {
		t.Fatalf("GET /v1/judge/held?record= of a handed-over record = %d %s; want 404 %s", status, body, wire.CodeJudgeNotHolding)
	}
	if all := r.heldSet(t); slices.Contains(recordIDs(all), shared.recordID) || len(all) != len(ids)-1 {
		t.Fatalf("GET /v1/judge/held after the hand-over holds %v; want every held record but %s", recordIDs(all), shared.recordID)
	}

	development := newJudgeRig(t, func(d *api.Deps) { d.Machine.DevelopmentStore = true })
	if !development.held(t, "").TestStore {
		t.Errorf("test_store = false on a broker of a development store; want true")
	}
}

// heldSet is the whole set GET /v1/judge/held answers, read as the judge reads it each poll: page
// by page, each after the record id the page before named, until a page names none.
func (r *judgeRig) heldSet(t *testing.T) []wire.JudgeHeldRecord {
	t.Helper()
	var all []wire.JudgeHeldRecord
	for after := ""; ; {
		query := ""
		if after != "" {
			query = "?after=" + after
		}
		page := r.held(t, query)
		all = append(all, page.Records...)
		if page.NextAfter == "" {
			return all
		}
		after = page.NextAfter
	}
}

// recordIDs is each record's id, in order.
func recordIDs(records []wire.JudgeHeldRecord) []string {
	ids := make([]string, 0, len(records))
	for _, rec := range records {
		ids = append(ids, rec.RecordID)
	}
	return ids
}

// sortedIDs is ids in the byte order the held answer orders record ids in.
func sortedIDs(ids ...string) []string {
	return slices.Sorted(slices.Values(ids))
}

// TestTheHeldAnswerHoldsNoSecretValue: a held request's answer, read whole, by record, and as its
// key's scope, names the request and its key and never the key's stored value.
func TestTheHeldAnswerHoldsNoSecretValue(t *testing.T) {
	t.Parallel()
	r := newJudgeRig(t, nil)
	sentinel := "sentinel-value-" + uuid.NewString()
	r.retag(t, policytest.Judged(policytest.Secret("SENTINEL_KEY", testApprover, policy.TierHuman, sentinel), 900, "grant reads of the sentinel's report"))
	h := r.hold(t, judgedReason, 600, "SENTINEL_KEY")
	for _, path := range []string{"/v1/judge/held", "/v1/judge/held?record=" + h.recordID, "/v1/judge/scopes?name=SENTINEL_KEY"} {
		status, body := r.as(t, r.judgeToken, http.MethodGet, path, nil)
		if status != http.StatusOK || !strings.Contains(string(body), "SENTINEL_KEY") {
			t.Fatalf("GET %s = %d %s; want 200 naming SENTINEL_KEY", path, status, body)
		}
		if strings.Contains(string(body), sentinel) {
			t.Fatalf("GET %s answered the key's stored value: %s", path, body)
		}
	}
}

// TestTheScopesAnswerHoldsAJudgeOrCandidateNameAlone: GET /v1/judge/scopes answers a key of tier
// judge with the facts the held answer gives it, a profile with the stored secret it is made from as
// the broker resolves it, and 404 NO_JUDGE_SCOPE for a human-tier name with no guidance, an
// administrator's key (whose judge tag gives the judge nothing) and a name the broker does not serve.
// A candidate's row comes with the loader that serves a profile's own guidance.
func TestTheScopesAnswerHoldsAJudgeOrCandidateNameAlone(t *testing.T) {
	t.Parallel()
	r := newJudgeRig(t, nil)
	admin := policytest.ListedSecret("ADMIN_KEY", testApprover, policy.TierHuman, testApprover, "admin-v1")
	admin.Tags[policy.TagAdmin] = policy.AdminTrue
	admin.Tags[policy.TagMaxGrant] = "1h"
	r.retag(t, policytest.Judged(admin, 900, "never the judge's"))
	if _, served := r.machine.Policy.Get().Secrets["ADMIN_KEY"]; !served {
		t.Fatalf("the fixture ADMIN_KEY is not served: %+v", r.machine.Policy.Get().Refused)
	}
	scope := func(t *testing.T, ts *testServer, bearer, name string) (int, []byte) {
		t.Helper()
		return ts.req(t, http.MethodGet, "/v1/judge/scopes?name="+name, map[string]string{"Authorization": "Bearer " + bearer}, nil)
	}
	status, body := scope(t, r.testServer, r.judgeToken, "DEEL_API_KEY")
	want := wire.JudgeKey{Name: "DEEL_API_KEY", Tier: wire.JudgeTier, Guidance: deelGuidance, GuidanceDigest: requests.GuidanceDigest(deelGuidance), MaxGrantSeconds: 900, TargetKind: record.TargetGitHubRepository}
	if got := decode[wire.JudgeKey](t, body); status != http.StatusOK || got != want {
		t.Errorf("the scope of DEEL_API_KEY = %d %s; want %+v", status, body, want)
	}
	// The access review reads the same answer (readsJudgeScopes), so cipher-judge replay needs no
	// judge credential; it reaches neither held requests nor verdicts
	// (TestOnlyTheJudgeCallerReachesTheJudgeRoutes).
	if status, body := scope(t, r.testServer, r.reviewToken, "DEEL_API_KEY"); status != http.StatusOK || decode[wire.JudgeKey](t, body) != want {
		t.Errorf("the scope of DEEL_API_KEY as access-review = %d %s; want %+v", status, body, want)
	}
	for _, name := range []string{"PERSON_KEY", "ADMIN_KEY", "NO_SUCH_KEY"} {
		if name == "PERSON_KEY" {
			r.retag(t, policytest.Secret("PERSON_KEY", testApprover, policy.TierHuman, "person-v1"))
		}
		status, body := scope(t, r.testServer, r.judgeToken, name)
		if got := decode[wireError](t, body); status != http.StatusNotFound || got.Code != "NO_JUDGE_SCOPE" {
			t.Errorf("the scope of %s = %d %s; want 404 NO_JUDGE_SCOPE", name, status, body)
		}
	}

	profiled := newProfiledTestServer(t, policytest.KindsFile(`{"name": "DEEL_READ", "source": "DEEL_API_KEY", "proxy": "example", "target":"github-repository"}`), func(d *api.Deps) {
		d.Machine.Secrets.(*memory.Store).Put(policytest.Judged(policytest.Secret("DEEL_API_KEY", testApprover, policy.TierHuman, "deel-v1"), 900, deelGuidance))
		if err := d.Policy.Refresh(t.Context()); err != nil {
			t.Fatalf("policy refresh: %v", err)
		}
		d.APIAccounts[inCluster(judgeAccount)] = ciphertest.Caller(t, judgeCaller)
	})
	status, body = scope(t, profiled, profiled.accountToken(t, judgeAccount, "", time.Hour), "DEEL_READ")
	want = wire.JudgeKey{Name: "DEEL_READ", Tier: wire.JudgeTier, Guidance: deelGuidance, GuidanceDigest: requests.GuidanceDigest(deelGuidance), MaxGrantSeconds: 900, Source: "DEEL_API_KEY", TargetKind: record.TargetGitHubRepository}
	if got := decode[wire.JudgeKey](t, body); status != http.StatusOK || got != want {
		t.Errorf("the scope of the profile DEEL_READ = %d %s; want %+v, naming its source", status, body, want)
	}

	t.Run("candidate", func(t *testing.T) {
		const guidance = "grant a status write named by the plan"
		candidate := newProfiledJudgeRig(t, policytest.KindsFile(`{"name":"CANDIDATE","source":"PERSON_SOURCE","maxGrant":"10m","guidance":"`+guidance+`","target":"github-repository","allow":[{"method":"POST","pathPrefix":"/repos/"}]}`), func(d *api.Deps) {
			source := policytest.Proxied(policytest.Secret("PERSON_SOURCE", testApprover, policy.TierHuman, "candidate-value"), "example")
			source.Tags[policy.TagProxyNarrowed] = policy.ProxyNarrowedTrue
			source.Tags[policy.TagMaxGrant] = "15m"
			d.Machine.Secrets.(*memory.Store).Put(source)
			if err := d.Policy.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
		status, body := scope(t, candidate.testServer, candidate.judgeToken, "CANDIDATE")
		want := wire.JudgeKey{Name: "CANDIDATE", Source: "PERSON_SOURCE", Tier: policy.TierHuman, Guidance: guidance, GuidanceDigest: requests.GuidanceDigest(guidance), TargetKind: record.TargetGitHubRepository, MaxGrantSeconds: 600}
		if got := decode[wire.JudgeKey](t, body); status != http.StatusOK || got != want {
			t.Fatalf("candidate scope = %d %s; want %+v", status, body, want)
		}
		enrollment, key := candidate.newSessionEnrollment(t, "candidate-"+uuid.NewString(), testApprover)
		status, _, body = candidate.createFor(t, key, enrollment, "ACME-1: review the candidate", 600, "CANDIDATE")
		if status != http.StatusBadRequest || decode[wireError](t, body).Code != "TARGET_REQUIRED" {
			t.Fatalf("targetless candidate = %d %s; want TARGET_REQUIRED", status, body)
		}
	})
}

// TestAVerdictOfAChangedScopeGoesToThePerson: a grant and a refusal each commit at the record's
// current scope digest and the latest committed policy revision, and at no other: one whose
// digest is of a scope that changed since the judge read it — a profile fingerprint (the Google
// service account's scopes tag), the grant's lifetime — or whose revision is not the latest
// committed one is 409 SCOPE_CHANGED, with no grant and no decision row, and the request goes to
// its person in the verdict's own transaction, with one request.judged row. The unchanged verdict
// commits.
func TestAVerdictOfAChangedScopeGoesToThePerson(t *testing.T) {
	t.Parallel()
	// google is GOOGLE_TOKEN, a judged Google service account, tagged with scopes: its profile
	// fingerprint is that tag's (policy.Secret.ProfileDigest).
	google := func(scopes string) memory.Secret {
		secret := policytest.Judged(policytest.TypeSecret("GOOGLE_TOKEN", testApprover, policy.TierHuman, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount)), 900, "grant reads of the reporting project")
		secret.Tags[policy.TagScopes] = scopes
		return secret
	}
	type change func(t *testing.T, r *judgeRig, h heldRequest, read wire.JudgeHeldRecord) wire.JudgeHeldRecord
	for _, row := range []struct {
		name string
		key  string
		// change moves what the row moves after the judge read the record, and answers the
		// record as the verdict names it: the digest and the revision the judge read.
		change  change
		changed bool
	}{
		{"profile fingerprint changed", "GOOGLE_TOKEN", func(t *testing.T, r *judgeRig, h heldRequest, read wire.JudgeHeldRecord) wire.JudgeHeldRecord {
			r.retag(t, google("cloud-platform"))
			now := r.heldRecord(t, h.recordID)
			if now.ScopeDigest == read.ScopeDigest {
				t.Fatalf("the scopes tag's change left the record's scope digest %s", read.ScopeDigest)
			}
			// The revision the verdict names is the latest, so the digest alone differs.
			read.PolicyRevision = now.PolicyRevision
			return read
		}, true},
		{"lifetime changed", "DEEL_API_KEY", func(t *testing.T, r *judgeRig, h heldRequest, read wire.JudgeHeldRecord) wire.JudgeHeldRecord {
			var target record.Target
			if read.Target != nil {
				var err error
				target, err = record.ParseTarget(read.Target.Locations)
				if err != nil {
					t.Fatal(err)
				}
			}
			read.ScopeDigest = requests.ScopeDigest(r.machine.Policy.Get(), h.recordID, read.Names, new(300), target)
			return read
		}, true},
		{"policy revision moved", "DEEL_API_KEY", func(t *testing.T, r *judgeRig, h heldRequest, read wire.JudgeHeldRecord) wire.JudgeHeldRecord {
			r.retag(t, policytest.Secret("UNRELATED_KEY", testApprover, policy.TierHuman, "unrelated-v1"))
			now := r.heldRecord(t, h.recordID)
			if now.PolicyRevision == read.PolicyRevision || now.ScopeDigest != read.ScopeDigest {
				t.Fatalf("an unrelated key's tag moved the revision %d to %d and the digest %s to %s; want the revision moved alone", read.PolicyRevision, now.PolicyRevision, read.ScopeDigest, now.ScopeDigest)
			}
			return read
		}, true},
		{"unchanged", "DEEL_API_KEY", func(_ *testing.T, _ *judgeRig, _ heldRequest, read wire.JudgeHeldRecord) wire.JudgeHeldRecord {
			return read
		}, false},
	} {
		for _, word := range []string{wire.VerdictGrant, wire.VerdictDeny} {
			t.Run(row.name+"/"+word, func(t *testing.T) {
				t.Parallel()
				r := newJudgeRig(t, nil)
				r.retag(t, google("cloud-platform.read-only"))
				h := r.hold(t, judgedReason, 600, row.key)
				read := row.change(t, r, h, r.heldRecord(t, h.recordID))
				status, body := r.post(t, verdictOn(read, word, judgedIssue+" plans the export"))
				if row.changed {
					requireConflict(t, "the "+word+" of a changed scope", status, body, wire.CodeScopeChanged)
					judged := r.requireHandedOver(t, h)
					if judged.Applied != false || !strings.Contains(judged.NotApplied, "scope") {
						t.Fatalf("the hand-over row = %+v; want applied false and why: the scope changed", judged)
					}
					return
				}
				want, state := requests.JudgedGranted, "granted"
				if word == wire.VerdictDeny {
					want, state = requests.JudgedRefused, "denied"
				}
				if got := decode[wire.JudgeVerdictResponse](t, body); status != http.StatusOK || got.Verdict != want {
					t.Fatalf("the %s of the unchanged scope = %d %s; want 200 %s", word, status, body, want)
				}
				w := r.written(t, h.requestID)
				judged := r.judgedRows(t, h.requestID)
				if w.state != state || count(w.kinds, "request."+state) != 1 || len(judged) != 1 || judged[0].Verdict != want || (word == wire.VerdictGrant) != (w.grants == 1) {
					t.Fatalf("after the %s the request is %s with %d grants and rows %v, judged %+v; want %s with its one decision row and one request.judged row", word, w.state, w.grants, w.kinds, judged, state)
				}
			})
		}
	}
}

// TestAGrantWhoseVerdictReasonNamesAnotherIssueCommitsNothing: the judge's grant is taken only
// where its reason names the issue of the request's signed reason. A grant naming another issue,
// or none, is 409 VERDICT_ISSUE_MISMATCH with no grant, and the whole request goes to its person
// with one request.judged row naming the failed check issue; the grant naming the request's issue
// commits.
func TestAGrantWhoseVerdictReasonNamesAnotherIssueCommitsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, reason string
		taken        bool
	}{
		{"another issue", "ACME-8 plans the export", false},
		{"no issue", "the plan shows the export", false},
		{"the request's issue", judgedIssue + " plans the export", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newJudgeRig(t, nil)
			h := r.hold(t, judgedReason, 600, "DEEL_API_KEY")
			status, body := r.post(t, verdictOn(r.heldRecord(t, h.recordID), wire.VerdictGrant, row.reason))
			if row.taken {
				if got := decode[wire.JudgeVerdictResponse](t, body); status != http.StatusOK || got.Verdict != requests.JudgedGranted || r.written(t, h.requestID).grants != 1 {
					t.Fatalf("a grant naming %s = %d %s; want 200 granted with one grant", judgedIssue, status, body)
				}
				return
			}
			requireConflict(t, "a grant whose reason names "+row.name, status, body, wire.CodeVerdictIssueMismatch)
			judged := r.requireHandedOver(t, h)
			last := judged.Checks[len(judged.Checks)-1]
			if last.Check != wire.CheckIssue || last.Passed || last.Detail == "" || judged.Applied != false {
				t.Fatalf("the hand-over row's checks = %+v, applied %v; want the failed check issue last, saying why, and applied false", judged.Checks, judged.Applied)
			}
		})
	}
}

// TestAGrantRecordsTheIssueOfItsVerdictReason checks the evidence written by the grant's own
// transaction, including both repositories of its target and automatic names beside a judge key.
// A verdict naming another issue, or none, hands over with one issue check and no grant.
func TestAGrantRecordsTheIssueOfItsVerdictReason(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, reason string
		profile      bool
		probe        bool
		probeAirlock bool
		taken        bool
	}{
		{name: "the request's issue", reason: judgedIssue + " permits these repository reads", profile: true, taken: true},
		{name: "another open issue", reason: "ACME-8 permits these repository reads", profile: true},
		{name: "no issue", reason: "the plan permits these repository reads", profile: true},
		{name: "a released judged name", reason: judgedIssue + " permits the export", taken: true},
		{name: "AIRLOCK_JUDGE_PROBE behind the airlock", reason: judgedIssue + " permits the probe", probe: true, probeAirlock: true, taken: true},
		{name: "AIRLOCK_JUDGE_PROBE released beside an automatic airlock name", reason: judgedIssue + " permits the probe", probe: true, taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			file := policytest.KindsFile()
			if row.profile {
				file = policytest.KindsFile(`{"name":"DEEL_API_KEY","proxy":"github","target":"github-repository"}`)
			}
			r := newProfiledJudgeRig(t, file, nil)
			names := []string{"DEEL_API_KEY"}
			locations := []string{"https://github.com/acme/Widgets", "https://github.com/acme/Library"}
			if row.probe {
				probe := policytest.Judged(policytest.Secret("AIRLOCK_JUDGE_PROBE", testApprover, policy.TierHuman, "probe-v1"), 900, "grant the probe")
				delete(probe.Tags, policy.TagTarget)
				if row.probeAirlock {
					probe = policytest.Proxied(probe, "github")
				} else {
					r.retag(t, policytest.Proxied(policytest.Secret("WORKER_TOKEN", policy.OwnerShared, policy.TierAgent, "worker-v1"), "github"))
				}
				r.retag(t, probe)
				names, locations = []string{"AIRLOCK_JUDGE_PROBE", "WORKER_TOKEN"}, nil
			}
			enrollmentID, key := r.newSessionEnrollment(t, "evidence-"+uuid.NewString(), testApprover)
			details := make([]record.AuthorizationDetail, len(names))
			for i, name := range names {
				details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations}
			}
			signed, err := record.Sign(key, r.URL, details, judgedReason, "", new(600), time.Now())
			if err != nil {
				t.Fatal(err)
			}
			status, body := r.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": signed})
			created := decode[wireCreateRequestResponse](t, body)
			if status != http.StatusOK || created.State != "pending" || created.RecordID == nil || created.JudgeDeciding == nil || !*created.JudgeDeciding {
				t.Fatalf("create the judged request: %d %s", status, body)
			}
			h := heldRequest{recordID: *created.RecordID, requestID: created.RequestID, enrollmentID: enrollmentID, key: key}
			read := r.heldRecord(t, h.recordID)
			set := r.machine.Policy.Get()
			verdict := verdictOn(read, wire.VerdictGrant, row.reason)
			verdict.Checks = append(verdict.Checks, wire.JudgeCheck{Check: wire.CheckIssue, Passed: true})
			status, body = r.post(t, verdict)
			if !row.taken {
				requireConflict(t, "a grant naming "+row.name, status, body, wire.CodeVerdictIssueMismatch)
				judged := r.requireHandedOver(t, h)
				last := judged.Checks[len(judged.Checks)-1]
				if last.Check != wire.CheckIssue || last.Passed || last.Detail == "" || judged.Applied != false {
					t.Fatalf("the hand-over row = %+v; want one failed issue check and applied false", judged)
				}
				return
			}
			if got := decode[wire.JudgeVerdictResponse](t, body); status != http.StatusOK || got.Verdict != requests.JudgedGranted {
				t.Fatalf("commit the judged grant: %d %s; want 200 granted", status, body)
			}
			written := r.written(t, h.requestID)
			if written.grants != 1 || count(written.kinds, "request.granted") != 1 {
				t.Fatalf("committed %d grants and rows %v; want one grant and one request.granted row", written.grants, written.kinds)
			}
			var grantID string
			var raw []byte
			if err := r.Store.Pool.QueryRow(t.Context(), `select grant_id::text, detail from audit where kind='request.granted' and request_id=$1`, h.requestID).Scan(&grantID, &raw); err != nil {
				t.Fatal(err)
			}
			var detail audit.GrantedEvidence
			if err := json.Unmarshal(raw, &detail); err != nil {
				t.Fatal(err)
			}
			head := policy.NewHeadIdentity(set.Head)
			want := &audit.GrantEvidence{
				Version: audit.EvidenceVersion, GrantID: grantID, RequestID: h.requestID,
				Policy: audit.PolicyIdentity{Revision: head.Revision, SnapshotDigest: head.SnapshotDigest,
					ProfileGeneration: head.ProfileGeneration, ProfileFileDigest: head.ProfileFileDigest,
					ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion},
				ScopeDigest: read.ScopeDigest, IssueKey: judgedIssue, Model: verdictModel, PromptDigest: promptDigest,
			}
			target, err := record.ParseTarget(locations)
			if err != nil {
				t.Fatal(err)
			}
			if got := requests.ScopeDigest(set, h.recordID, names, new(600), target); got != read.ScopeDigest {
				t.Fatalf("held scope digest %s; broker state computes %s", read.ScopeDigest, got)
			}
			slices.Sort(names)
			for _, name := range names {
				entry := audit.NameEvidence{Name: name, DecidedBy: audit.DecidedByJudge, Delivery: audit.DeliveryReleased, Fingerprint: set.Secrets[name].ProfileDigest}
				if name == "WORKER_TOKEN" {
					entry.DecidedBy = audit.DecidedByAutomatic
				}
				if set.ProxyRules().Lookup(name) != nil {
					entry.Delivery = audit.DeliveryAirlock
				}
				if len(locations) > 0 {
					entry.TargetKind, entry.TargetResources = record.TargetGitHubRepository, audit.TargetResources{"acme/library", "acme/widgets"}
				}
				want.Names = append(want.Names, entry)
			}
			if head.Revision == "0" || head.ProfileFileDigest == "" || row.profile && want.Names[0].Fingerprint == "" {
				t.Fatalf("fixture has no committed revision, profile file digest or profile fingerprint: %+v", want)
			}
			if detail.PolicyRevision != head.Revision || !reflect.DeepEqual(detail.Evidence, want) {
				t.Fatalf("request.granted evidence = %+v; want %+v (detail %s)", detail.Evidence, want, raw)
			}
			projected, err := audit.ProjectDetail(audit.KindRequestGranted, raw)
			if err != nil {
				t.Fatal(err)
			}
			var after audit.GrantedEvidence
			if err := json.Unmarshal(projected, &after); err != nil || !reflect.DeepEqual(after, detail) {
				t.Fatalf("projection changed the grant evidence: %s, %v", projected, err)
			}
			if row.probe {
				var fields struct {
					Evidence struct {
						Names []map[string]json.RawMessage `json:"names"`
					} `json:"judge_evidence"`
				}
				if err := json.Unmarshal(raw, &fields); err != nil {
					t.Fatal(err)
				}
				for _, name := range fields.Evidence.Names {
					if name["target_kind"] != nil || name["target_resources"] != nil {
						t.Fatalf("a name with no target holds target fields: %s", raw)
					}
				}
			}
		})
	}
}

// TestAVerdictForARequestTheJudgeNoLongerHoldsChangesNothing: once the judge no longer holds a
// request — handed over, its hold run out, cancelled by its session, expired, decided by its person
// — a grant, a refusal and a hand-over are each 409 JUDGE_NOT_HOLDING and write nothing, and the
// held answer for the record is 404.
func TestAVerdictForARequestTheJudgeNoLongerHoldsChangesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, r *judgeRig, h heldRequest, read wire.JudgeHeldRecord)
	}{
		{"handed over", func(t *testing.T, r *judgeRig, _ heldRequest, read wire.JudgeHeldRecord) {
			if status, body := r.post(t, handOverOn(read, wire.JudgeCheck{Check: "dispatch", Detail: "issue ACME-7 could not be read"})); status != http.StatusOK {
				t.Fatalf("the hand-over = %d %s; want 200", status, body)
			}
		}},
		{"hold ran out", func(t *testing.T, r *judgeRig, h heldRequest, _ wire.JudgeHeldRecord) {
			if _, err := r.Store.Pool.Exec(t.Context(), `update requests set judge_until = now() - interval '1 second' where id = $1`, h.requestID); err != nil {
				t.Fatal(err)
			}
		}},
		{"cancelled", func(t *testing.T, r *judgeRig, h heldRequest, _ wire.JudgeHeldRecord) {
			if status, body := r.session(t, h.key, h.enrollmentID, http.MethodPost, "/v1/requests/"+h.requestID+"/cancel", nil); status != http.StatusOK {
				t.Fatalf("the session's cancel = %d %s; want 200", status, body)
			}
		}},
		{"expired", func(t *testing.T, r *judgeRig, h heldRequest, _ wire.JudgeHeldRecord) {
			if _, err := r.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at = now() - interval '1 second' where id = $1`, h.requestID); err != nil {
				t.Fatal(err)
			}
		}},
		{"decided by its person", func(t *testing.T, r *judgeRig, h heldRequest, read wire.JudgeHeldRecord) {
			if status, body := r.post(t, verdictOn(read, wire.VerdictPerson, "the owner should decide")); status != http.StatusOK {
				t.Fatalf("the person's hand-over = %d %s; want 200", status, body)
			}
			r.decide(t, testApprover, h.recordID, true)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newJudgeRig(t, nil)
			h := r.hold(t, judgedReason, 600, "DEEL_API_KEY")
			read := r.heldRecord(t, h.recordID)
			row.end(t, r, h, read)
			before := r.written(t, h.requestID)
			for name, v := range map[string]wire.JudgeVerdict{
				"grant":     verdictOn(read, wire.VerdictGrant, judgedIssue+" plans the export"),
				"refusal":   verdictOn(read, wire.VerdictDeny, "the plan does not name the export"),
				"hand-over": handOverOn(read, wire.JudgeCheck{Check: "dispatch", Detail: "issue ACME-7 could not be read"}),
			} {
				status, body := r.post(t, v)
				requireConflict(t, "a "+name+" of a request the judge no longer holds", status, body, wire.CodeJudgeNotHolding)
			}
			if after := r.written(t, h.requestID); !slices.Equal(after.kinds, before.kinds) || after.grants != before.grants || after.state != before.state {
				t.Fatalf("the refused verdicts left %+v, where %+v was; want nothing written", after, before)
			}
			status, body := r.as(t, r.judgeToken, http.MethodGet, "/v1/judge/held?record="+h.recordID, nil)
			if got := decode[wireError](t, body); status != http.StatusNotFound || got.Code != wire.CodeJudgeNotHolding {
				t.Fatalf("GET /v1/judge/held?record= = %d %s; want 404 %s", status, body, wire.CodeJudgeNotHolding)
			}
		})
	}
}

// TestAResentVerdictChangesNothing: a verdict sent again after it landed — a grant, a refusal, a
// hand-over — is 409 JUDGE_NOT_HOLDING, and the request keeps the one decision, grant and
// request.judged row the first wrote.
func TestAResentVerdictChangesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		verdict func(read wire.JudgeHeldRecord) wire.JudgeVerdict
		answer  string
	}{
		{"grant", func(read wire.JudgeHeldRecord) wire.JudgeVerdict {
			return verdictOn(read, wire.VerdictGrant, judgedIssue+" plans the export")
		}, requests.JudgedGranted},
		{"refusal", func(read wire.JudgeHeldRecord) wire.JudgeVerdict {
			return verdictOn(read, wire.VerdictDeny, "the plan does not name the export")
		}, requests.JudgedRefused},
		{"hand-over", func(read wire.JudgeHeldRecord) wire.JudgeVerdict {
			return handOverOn(read, wire.JudgeCheck{Check: "dispatch", Detail: "issue ACME-7 could not be read"})
		}, requests.JudgedHandedOver},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newJudgeRig(t, nil)
			h := r.hold(t, judgedReason, 600, "DEEL_API_KEY")
			v := row.verdict(r.heldRecord(t, h.recordID))
			status, body := r.post(t, v)
			if got := decode[wire.JudgeVerdictResponse](t, body); status != http.StatusOK || got.Verdict != row.answer {
				t.Fatalf("the first %s = %d %s; want 200 %s", row.name, status, body, row.answer)
			}
			first := r.written(t, h.requestID)
			status, body = r.post(t, v)
			requireConflict(t, "the "+row.name+" sent again", status, body, wire.CodeJudgeNotHolding)
			if again := r.written(t, h.requestID); !slices.Equal(again.kinds, first.kinds) || again.grants != first.grants || count(again.kinds, "request.judged") != 1 {
				t.Fatalf("the %s sent again left %+v, where the first left %+v; want one request.judged row and nothing more", row.name, again, first)
			}
		})
	}
}

// TestEachHandOverWritesItsJudgedRow: each verdict that hands the request to its person writes one
// request.judged row naming its word or its check, and the request is on its person's list: the
// word person, a word outside the three, each bound of the judge process (keys, queue,
// requester-queue, hold), which the row names as its one check, bound, a failed read of
// Dispatch, check dispatch, and each failure of the judge's issue check (R10), check issue with
// what failed (no-key, not-found, done, project) starting its detail.
func TestEachHandOverWritesItsJudgedRow(t *testing.T) {
	t.Parallel()
	type rowCheck func(t *testing.T, judged judgedRowOf)
	callSaid := func(verdict string) rowCheck {
		return func(t *testing.T, judged judgedRowOf) {
			if len(judged.Calls) != 1 || judged.Calls[0].Verdict != verdict || judged.Calls[0].Key != "DEEL_API_KEY" {
				t.Fatalf("the row's calls = %+v; want DEEL_API_KEY's one call, %s", judged.Calls, verdict)
			}
		}
	}
	rows := []struct {
		name    string
		verdict func(read wire.JudgeHeldRecord) wire.JudgeVerdict
		check   rowCheck
	}{
		{"the word person", func(read wire.JudgeHeldRecord) wire.JudgeVerdict {
			return verdictOn(read, wire.VerdictPerson, "the owner should decide this export")
		}, callSaid("person")},
		{"a word outside the three", func(read wire.JudgeHeldRecord) wire.JudgeVerdict {
			return verdictOn(read, "maybe", "")
		}, callSaid("failed")},
		{"dispatch", func(read wire.JudgeHeldRecord) wire.JudgeVerdict {
			return handOverOn(read, append(passedChecks(), wire.JudgeCheck{Check: "dispatch", Detail: "issue ACME-7 could not be read: 503"})...)
		}, func(t *testing.T, judged judgedRowOf) {
			if last := judged.Checks[len(judged.Checks)-1]; len(judged.Checks) != 7 || last.Check != "dispatch" || last.Passed || last.Detail == "" || len(judged.Calls) != 0 {
				t.Fatalf("the row's checks = %+v, calls %+v; want the six passed and dispatch failed last, and no call", judged.Checks, judged.Calls)
			}
		}},
	}
	for _, bound := range []string{wire.BoundKeys, wire.BoundQueue, wire.BoundRequesterQueue, wire.BoundHold} {
		rows = append(rows, struct {
			name    string
			verdict func(read wire.JudgeHeldRecord) wire.JudgeVerdict
			check   rowCheck
		}{"the bound " + bound, func(read wire.JudgeHeldRecord) wire.JudgeVerdict {
			v := handOverOn(read)
			v.Bound = bound
			return v
		}, func(t *testing.T, judged judgedRowOf) {
			if want := []wire.JudgeCheck{{Check: wire.CheckBound, Detail: bound}}; !slices.Equal(judged.Checks, want) || len(judged.Calls) != 0 {
				t.Fatalf("the row's checks = %+v, calls %+v; want %+v alone and no call", judged.Checks, judged.Calls, want)
			}
		}})
	}
	for _, failed := range []string{wire.IssueNoKey, wire.IssueNotFound, wire.IssueDone, wire.IssueProject} {
		detail := failed + ": the issue check's " + failed + " failure"
		rows = append(rows, struct {
			name    string
			verdict func(read wire.JudgeHeldRecord) wire.JudgeVerdict
			check   rowCheck
		}{"the issue check, " + failed, func(read wire.JudgeHeldRecord) wire.JudgeVerdict {
			return handOverOn(read, append(passedChecks(), wire.JudgeCheck{Check: wire.CheckIssue, Detail: detail})...)
		}, func(t *testing.T, judged judgedRowOf) {
			if last := judged.Checks[len(judged.Checks)-1]; len(judged.Checks) != 7 || last.Check != wire.CheckIssue || last.Passed || last.Final || last.Detail != detail || len(judged.Calls) != 0 {
				t.Fatalf("the row's checks = %+v, calls %+v; want the six passed and issue failed last, saying %q, and no call", judged.Checks, judged.Calls, detail)
			}
		}})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newJudgeRig(t, nil)
			h := r.hold(t, judgedReason, 600, "DEEL_API_KEY")
			status, body := r.post(t, row.verdict(r.heldRecord(t, h.recordID)))
			if got := decode[wire.JudgeVerdictResponse](t, body); status != http.StatusOK || got.Verdict != requests.JudgedHandedOver {
				t.Fatalf("the verdict = %d %s; want 200 %s", status, body, requests.JudgedHandedOver)
			}
			row.check(t, r.requireHandedOver(t, h))
		})
	}
}

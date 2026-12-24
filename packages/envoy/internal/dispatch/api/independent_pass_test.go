package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const independentTestRepo = "example/project"

func independentTestHead(t *testing.T, rig *brokerTokenRig, key string, number int, head string) {
	t.Helper()
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.deps.Events, delivery.PullRequestHead{
		Repo: independentTestRepo, Number: number, HeadSHA: head, HeadRef: "legion/" + key, BaseRef: "main", State: "open",
		IssueKey: &key, AttributionSource: "title", AttributionComplete: true, CheckedAt: &now,
	}); err != nil {
		t.Fatal(err)
	}
}

func independentTestCheck(t *testing.T, rig *brokerTokenRig, key string, number int, head, answer, reason string) string {
	t.Helper()
	var id string
	for _, path := range []string{"/api/v2/issues/" + key + "/checks", "/api/v1/issues/" + key + "/results"} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		requireWorkEngineStatus(t, response, http.StatusOK)
		var checks []displaymodel.CheckBlock
		if strings.HasSuffix(path, "/checks") {
			for _, check := range decodeBody[issueChecksV2](t, response).Items {
				checks = append(checks, check.CheckBlock)
			}
		} else {
			checks = decodeBody[issueCheckResults](t, response).Checks
		}
		var found []displaymodel.CheckBlock
		for _, check := range checks {
			if strings.HasPrefix(check.BlockID, "independent_pass:") && strings.HasSuffix(check.BlockID, "#"+strconv.Itoa(number)) {
				found = append(found, check)
			}
		}
		if answer == "" {
			if len(found) != 0 {
				t.Errorf("%s published independent pass for a non-engine pull request: %+v", path, found)
			}
			continue
		}
		if len(found) != 1 {
			t.Errorf("%s did not publish one independent pass check for #%d: %s", path, number, response.Body)
			continue
		}
		check := found[0]
		if check.When != "before_merge" || check.PassStands.Answer != answer || check.PassStands.Reason != reason || len(check.Results) != 0 ||
			len(check.ComparedWith) != 1 || check.ComparedWith[0].Repo != independentTestRepo || check.ComparedWith[0].Commit != head {
			t.Errorf("%s independent pass: want %s/%s at %s with no fabricated result, got %+v", path, answer, reason, head, check)
		}
		if id != "" && id != check.BlockID {
			t.Errorf("check identity changed between GET routes: %q vs %q", id, check.BlockID)
		}
		id = check.BlockID
	}
	return id
}

func independentTestGate(t *testing.T, rig *brokerTokenRig, key, head string, number int, wantFailure bool) {
	t.Helper()
	gate := NewGateReader(rig.deps, nil)
	result, err := gate.ResultsAt(t.Context(), key, head, independentTestRepo, "main", number, mergebot.SnapshotChecks{})
	id := fmt.Sprintf("independent_pass:%s#%d", independentTestRepo, number)
	if err != nil || !result.Read || slices.Contains(result.Failing, id) != wantFailure || slices.Contains(result.NoBranchNoResult, id) {
		t.Errorf("gate for %s#%d holds=%t, want failing=%t and not an optional result: %+v (%v)", independentTestRepo, number, !wantFailure, wantFailure, result, err)
	}
}

func (r workReportRig) independentTestReport(t *testing.T, task, role, session, agent, head string, number int, attests ...string) string {
	t.Helper()
	r.sessionRequest, r.attempt = uuid.NewString(), uuid.NewString()
	if _, err := r.database.Pool.Exec(t.Context(), `insert into work_session_requests(request_id,issue_key,task_id,role)
		values ($1,$2,$3,$4)`, r.sessionRequest, r.issueKey, task, role); err != nil {
		t.Fatal(err)
	}
	fact := r.fact("running", session)
	fact["role"], fact["agent_key"] = role, agent
	requireWorkEngineStatus(t, r.postFact(t, r.credential(t, legionDaemonToken), fact), http.StatusOK)
	report := r.report()
	if len(attests) != 0 {
		report["attests"] = attests
	}
	report["evidence"] = map[string]any{"start_commit": nil, "end_commit": nil, "link": nil, "pull_requests": []map[string]any{
		{"repo": independentTestRepo, "number": number, "head": head},
	}}
	caller := newBrokerCaller(t)
	token := liveNamedToken(caller.jkt)
	token.Session = session
	r.broker.Says(session, token)
	ask := caller.presenting(t, http.MethodPost, "/api/v2/issues/"+r.issueKey+"/work-record/reports", session, report)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	requireWorkEngineStatus(t, r.serve(ask.WithContext(ctx)), http.StatusOK)
	return r.sessionRequest
}

func independentTestSettle(t *testing.T, rig *brokerTokenRig, key string) {
	t.Helper()
	settler := newCheckStatesSettler(&server{deps: rig.deps}, nil, checkStatesTestSchedule, checkStatesHooks{})
	if _, err := settler.settleRound(t.Context(), key); err != nil {
		t.Fatal(err)
	}
}

func TestIndependentPassRejectsTheImplementersOtherSessionAndAcceptsAFreshAgent(t *testing.T) {
	t.Parallel()
	r := newWorkReportRig(t)
	key, head := r.issueKey, strings.Repeat("a", 40)
	const number = 31
	independentTestHead(t, r.brokerTokenRig, key, number, head)
	independentTestCheck(t, r.brokerTokenRig, key, number, head, "no", "no_result")
	independentTestGate(t, r.brokerTokenRig, key, head, number, true)
	if _, err := r.database.Pool.Exec(t.Context(), `insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue)
		values ($1,$2,$3,'implementation',$3)`, independentTestRepo, number, key); err != nil {
		t.Fatal(err)
	}
	r.independentTestReport(t, "implementation", "implementer", "implementer", "same-author", head, number)
	var missing bool
	if err := r.database.Pool.QueryRow(t.Context(), `select exists (select 1 from work_obligations
		where addressed_issue=$1 and kind='attester_missing' and source_id=$2)`,
		key, key+":implementation:"+head).Scan(&missing); err != nil || !missing {
		t.Errorf("an exact-head implementing pass must owe an independent attester before another session reports: %t (%v)", missing, err)
	}
	r.independentTestReport(t, "implementation", "tester", "second-session", "same-author", head, number, "implementation")
	resp := dispatchRequest(t, r.handler, http.MethodGet, "/api/v2/issues/"+key+"/work-record", nil, "alice")
	requireWorkEngineStatus(t, resp, http.StatusOK)
	if checks := decodeBody[engineevent.EngineWorkRecord](t, resp).Checks; len(checks) != 0 {
		t.Errorf("the work record credited the implementer's own evidence: %+v", checks)
	}
	id := independentTestCheck(t, r.brokerTokenRig, key, number, head, "no", "no_result")
	independentTestGate(t, r.brokerTokenRig, key, head, number, true)
	var obligations, changes int
	if err := r.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from work_obligations where addressed_issue=$1 and kind='attester_missing' and source_id=$2),
		(select count(*) from events where issue_key=$1 and type='pull_request.independent_pass_changed' and payload->'payload'->>'state'='failed')`,
		key, key+":implementation:"+head).Scan(&obligations, &changes); err != nil || obligations != 1 || changes != 1 {
		t.Errorf("only the implementer passed: want one obligation and one failed event, got %d and %d (%v)", obligations, changes, err)
	}
	r.independentTestReport(t, "implementation", "tester", "fresh-tester", "fresh-key", head, number)
	if same := independentTestCheck(t, r.brokerTokenRig, key, number, head, "yes", ""); same != id {
		t.Errorf("check identity changed on pass: %q to %q", id, same)
	}
	independentTestGate(t, r.brokerTokenRig, key, head, number, false)
	moved := strings.Repeat("b", 40)
	independentTestHead(t, r.brokerTokenRig, key, number, moved)
	if same := independentTestCheck(t, r.brokerTokenRig, key, number, moved, "no", "no_result"); same != id {
		t.Errorf("check identity changed on push: %q to %q", id, same)
	}
	independentTestGate(t, r.brokerTokenRig, key, moved, number, true)
}

func TestAPullRequestOfAnIssueWithNoWorkRecordOpensNothing(t *testing.T) {
	t.Parallel()
	rig, _, key, _ := newWorkLedgerRig(t)
	head := strings.Repeat("c", 40)
	independentTestHead(t, rig, key, 33, head)
	independentTestSettle(t, rig, key)
	independentTestCheck(t, rig, key, 33, head, "", "")
	independentTestGate(t, rig, key, head, 33, false)
	var obligations int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from work_obligations where addressed_issue=$1 and kind='pull_request_unbound'`, key).Scan(&obligations); err != nil || obligations != 0 {
		t.Fatalf("a pull request without a work record opened %d unbound obligations (%v)", obligations, err)
	}
}

func TestAnUnboundOpenPullRequestOfAnEngineRunIssueOpensOneObligationAndADeliverySetBindingCancelsIt(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `with record as (insert into work_records(issue_key,record_revision) values ($1,1)),
		task as (insert into work_tasks(issue_key,task_id) values ($1,'implementation'))
		insert into work_session_requests(request_id,issue_key,task_id,role) values (gen_random_uuid(),$1,'implementation','implementer')`, key); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{"c", "d"} {
		independentTestHead(t, rig, key, 34, strings.Repeat(ch, 40))
	}
	independentTestSettle(t, rig, key)
	assert := func(state, reason string) {
		t.Helper()
		var n int
		var got, why string
		err := rig.database.Pool.QueryRow(t.Context(), `select count(*), coalesce(max(state),''), coalesce(max(cancel_reason),'') from work_obligations
			where addressed_issue=$1 and kind='pull_request_unbound' and source_id=$2`, key, key+":"+independentTestRepo+"#34").Scan(&n, &got, &why)
		if err != nil || n != 1 || got != state || why != reason {
			t.Errorf("want one %s %q unbound obligation, got %d %s %q (%v)", state, reason, n, got, why, err)
		}
	}
	assert("open", "")
	body := map[string]any{"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": revision,
		"expected_record_revision": 1, "authority_epoch": 1, "verification_version": 1, "delivers": "repository",
		"pull_requests": []map[string]any{{"repo": independentTestRepo, "number": 34, "task_id": "implementation", "carrier_issue": key}},
	}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/issues/"+key+"/work-record/delivery-set", "architect", body)), http.StatusOK)
	assert("cancelled", "premise_stale")
}

func TestIndependentPassNeedsEveryExplicitContributor(t *testing.T) {
	t.Parallel()
	r := newWorkReportRig(t)
	key, head := r.issueKey, strings.Repeat("d", 40)
	const number = 35
	independentTestHead(t, r.brokerTokenRig, key, number, head)
	if _, err := r.database.Pool.Exec(t.Context(), `with claim as (
		update issues set claimed_by='{"kind":"session","id":"engine-report-worker"}', claimed_at=now()
		where key=$1) insert into work_tasks(issue_key,task_id) values ($1,'second')`, key); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": 1,
		"expected_record_revision": 1, "authority_epoch": 1, "verification_version": 1, "delivers": "repository",
		"pull_requests": []map[string]any{{"repo": independentTestRepo, "number": number, "task_id": "implementation", "carrier_issue": key,
			"contributing_tasks": []map[string]any{{"issue_key": nil, "task_id": "second"}}}},
	}
	set := r.worker.send(t, http.MethodPut, "/api/v2/issues/"+key+"/work-record/delivery-set", body)
	requireWorkEngineStatus(t, set, http.StatusOK)
	r.independentTestReport(t, "implementation", "implementer", "writer-a", "writer-a", head, number)
	r.independentTestReport(t, "second", "implementer", "writer-b", "writer-b", head, number)
	r.independentTestReport(t, "implementation", "tester", "writer-b-reviewing", "writer-b", head, number, "implementation", "second")
	independentTestGate(t, r.brokerTokenRig, key, head, number, true)
	independentTestCheck(t, r.brokerTokenRig, key, number, head, "no", "no_result")
	r.independentTestReport(t, "second", "tester", "third-author", "third-author", head, number, "second")
	independentTestGate(t, r.brokerTokenRig, key, head, number, false)
	independentTestCheck(t, r.brokerTokenRig, key, number, head, "yes", "")
}

func TestIndependentPassReadsQualifiedContributorBeforeTheDeliveryOwnerSettles(t *testing.T) {
	t.Parallel()
	r := newWorkReportRig(t)
	owner, head := r.issueKey, strings.Repeat("e", 40)
	source := r.issue(t, nil, owner, "")
	const number = 36
	if _, err := r.database.Pool.Exec(t.Context(), `with claim as (
		update issues set claimed_by='{"kind":"session","id":"engine-report-worker"}', claimed_at=now() where key=$1
	), engine as (
		update issues set mode='a2',status='in_progress' where key=$2
	), record as (insert into work_records(issue_key,record_revision) values ($2,1))
	insert into work_tasks(issue_key,task_id) values ($2,'implementation')`, owner, source); err != nil {
		t.Fatal(err)
	}
	independentTestHead(t, r.brokerTokenRig, owner, number, head)
	body := map[string]any{"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": 1,
		"expected_record_revision": 1, "authority_epoch": 1, "verification_version": 1, "delivers": "repository",
		"pull_requests": []map[string]any{{"repo": independentTestRepo, "number": number, "task_id": "implementation", "carrier_issue": owner,
			"contributing_tasks": []map[string]any{{"issue_key": source, "task_id": "implementation"}}}},
	}
	requireWorkEngineStatus(t, r.worker.send(t, http.MethodPut, "/api/v2/issues/"+owner+"/work-record/delivery-set", body), http.StatusOK)
	r.independentTestReport(t, "implementation", "tester", "delivery-tester", "delivery-tester", head, number, "implementation")
	independentTestGate(t, r.brokerTokenRig, owner, head, number, true)
	response := dispatchRequest(t, r.handler, http.MethodGet, "/api/v2/issues/"+owner+"/work-record", nil, "alice")
	requireWorkEngineStatus(t, response, http.StatusOK)
	record := decodeBody[engineevent.EngineWorkRecord](t, response)
	if record.IndependentPasses == nil || !slices.ContainsFunc(*record.IndependentPasses, func(p engineevent.EngineIndependentPass) bool {
		return p.Number == number && p.Head == head && p.State == "unknown" && p.Contributor != nil &&
			p.Contributor.IssueKey != nil && *p.Contributor.IssueKey == source && p.Contributor.TaskID == "implementation"
	}) {
		t.Errorf("work record did not name the qualified contributor missing its pass: %s", response.Body)
	}
	independentTestSettle(t, r.brokerTokenRig, owner)
	ownerTx, err := r.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer ownerTx.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), ownerTx, store.IssueOwner(owner)); err != nil {
		t.Fatal(err)
	}
	r.issueKey = source
	r.independentTestReport(t, "implementation", "tester", "source-tester", "source-tester", head, number, "implementation")
	independentTestGate(t, r.brokerTokenRig, owner, head, number, false)
	var owed, published int
	read := func() {
		t.Helper()
		if err := r.database.Pool.QueryRow(t.Context(), `select
			(select count(*) from check_states_owed where issue_key=$1),
			(select count(*) from events where issue_key=$1 and type='pull_request.independent_pass_changed'
				and payload->'payload'->>'task_id'='implementation' and payload->'payload'->>'state'='holds')`, owner).Scan(&owed, &published); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if owed == 0 || published != 1 {
		t.Errorf("source report must durably owe the owner, not publish in its lock: owed=%d, published=%d", owed, published)
	}
	if err := ownerTx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	independentTestSettle(t, r.brokerTokenRig, owner)
	independentTestSettle(t, r.brokerTokenRig, owner)
	read()
	if owed != 0 || published != 2 {
		t.Errorf("a new settler must publish exactly once: owed=%d, published=%d", owed, published)
	}
}

func TestDocumentOnlyDeliveryNamesACheckOfItsApprovedVerification(t *testing.T) {
	t.Parallel()
	rig, caller, key, _ := newWorkLedgerRig(t)
	artifact := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md",
		":::check{#delivery when=\"default_branch\"}\nThe new document is available.\n:::\n")
	approveVersion(t, rig.handler, artifact.Artifact.ID, "alice", artifact.Version.Number)
	var revision int64
	if err := rig.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key=$1`, key).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	set := func(check string) {
		t.Helper()
		body := map[string]any{"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": revision,
			"expected_record_revision": 0, "authority_epoch": 1, "verification_version": artifact.Version.Number,
			"delivers": "no_repository_change", "pull_requests": []any{},
		}
		if check != "" {
			body["delivery_check"] = check
		}
		response := rig.serve(caller.presenting(t, http.MethodPut, "/api/v2/issues/"+key+"/work-record/delivery-set", "architect", body))
		want := http.StatusConflict
		if check == "delivery" {
			want = http.StatusOK
		}
		if response.Code != want {
			t.Errorf("delivery check %q: HTTP %d, want %d: %s", check, response.Code, want, response.Body)
		} else if want == http.StatusConflict {
			answer := decodeBody[map[string]any](t, response)
			detail, _ := answer["result"].(map[string]any)
			if answer["reason"] != "plan_cannot_run" || detail["detail"] != "delivery_check_not_in_verification" {
				t.Errorf("delivery check %q refused for the wrong reason: %s", check, response.Body)
			}
		}
	}
	set("not-a-check")
	set("")
	set("delivery")
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+key+"/work-record", nil, "alice")
	requireWorkEngineStatus(t, response, http.StatusOK)
	record := decodeBody[map[string]any](t, response)
	if got, ok := record["delivery_set"].(map[string]any); !ok || got["delivery_check"] != "delivery" {
		t.Errorf("work record lost the approved delivery check: %s", response.Body)
	}
}

func TestBeforeMergeStateEventsAndResultsKeepPartAndWholeHeadsSeparate(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("p", ciCheckOrdinary+` branches="`+settlerPartBranch+`"`, "The part passes.")+"\n"+
		checkStatesBlock("w", ciCheckOrdinary, "The rest passes."))
	now := time.Now().UTC()
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, now)
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, now)
	recordStored(t, rig.handler, rig.issue, "p", formerA)
	recordStored(t, rig.handler, rig.issue, "w", formerB)
	events := settleOwed(t, rig)
	for _, want := range []stateWant{{"p", formerA, "yes", ""}, {"w", formerB, "yes", ""}} {
		if !slices.ContainsFunc(events, func(event checkStatesEvent) bool { return wantOf(event) == want }) {
			t.Errorf("missing %v in the first settle: %v", want, events)
		}
	}
	requireNoSettlerState(t, rig, formerA, "w")
	requireNoSettlerState(t, rig, formerB, "p")
	checks := readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "both open", checkOf(t, checks, "p"), []string{formerA}, []string{formerA}, "yes", "")
	requireBranchCheck(t, "both open", checkOf(t, checks, "w"), []string{formerB}, []string{formerB}, "yes", "")
	merge := func(number int, branch, head string, at time.Time) {
		t.Helper()
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
			Repo: ciJobRepository, Number: number, HeadRef: branch, HeadSHA: head, BaseRef: "main",
			IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true, State: "merged", MergedAt: &at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	merge(1, settlerPartBranch, formerA, now)
	merge(2, settlerWholeBranch, formerC, now.Add(time.Second))
	checks = readResults(t, rig.handler, rig.issue)
	requireBranchCheck(t, "both merged", checkOf(t, checks, "p"), []string{formerA}, []string{formerA}, "yes", "")
	whole := checkOf(t, checks, "w")
	if len(whole.ComparedWith) != 1 || whole.ComparedWith[0].Commit != formerC || !whole.ComparedWith[0].Merged ||
		whole.PassStands.Answer == "yes" || len(whole.PassStands.Subjects) != 1 ||
		whole.PassStands.Subjects[0].Basis.Commit != formerC || whole.PassStands.Subjects[0].Answer != "no" ||
		whole.PassStands.Subjects[0].Reason != "no_result" {
		t.Errorf("whole check must read missing at final head %s: %+v", formerC, whole)
	}
}

func TestGateRefusalsNameTheRequestsThatProducedTheDecidingEvidence(t *testing.T) {
	t.Parallel()
	r := newWorkReportRig(t)
	issue, head := r.issueKey, strings.Repeat("e", 40)
	const number = 39
	const check = "ordinary"
	setDefaultRepository(t, r.handler, legionProjectOf(issue), independentTestRepo)
	uploadDocument(t, r.handler, "/api/v1/issues/"+issue, "verification.md", ciCheckBlock(check, ""))
	independentTestHead(t, r.brokerTokenRig, issue, number, head)
	if _, err := r.database.Pool.Exec(t.Context(), `insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue)
		values ($1,$2,$3,'implementation',$3)`, independentTestRepo, number, issue); err != nil {
		t.Fatal(err)
	}
	r.independentTestReport(t, "implementation", "implementer", "implementation-owner", "one-author", head, number)
	selfRequest := r.independentTestReport(t, "implementation", "tester", "second-session", "one-author", head, number, "implementation")
	const tester = reportWorkerSession
	if _, err := r.database.Pool.Exec(t.Context(), `update work_session_requests set role='tester' where request_id=$1`, r.sessionRequest); err != nil {
		t.Fatal(err)
	}
	ordinaryFact := r.fact("running", tester)
	ordinaryFact["role"] = "tester"
	requireWorkEngineStatus(t, r.postFact(t, r.credential(t, legionDaemonToken), ordinaryFact), http.StatusOK)
	body := resultBody(check, "fail", head, map[string]any{"failed": 1})
	delete(body, "role")
	requireWorkEngineStatus(t, r.worker.send(t, http.MethodPost, "/api/v2/issues/"+issue+"/results", body), http.StatusCreated)
	gate := NewGateReader(r.deps, nil)
	refusals := func() reflect.Value {
		t.Helper()
		got, err := gate.ResultsAt(t.Context(), issue, head, independentTestRepo, "main", number, mergebot.SnapshotChecks{})
		if err != nil {
			t.Fatal(err)
		}
		field := reflect.ValueOf(got).FieldByName("Refusals")
		if !field.IsValid() {
			t.Fatalf("the gate has no private refusal attribution: %+v", got)
		}
		return field
	}
	want := func(read reflect.Value, checkID, reason, requestID, taskID, session string) {
		t.Helper()
		for index := range read.Len() {
			row := read.Index(index)
			if row.FieldByName("CheckID").String() != checkID {
				continue
			}
			if row.FieldByName("Reason").String() == reason && row.FieldByName("RequestID").String() == requestID &&
				row.FieldByName("TaskID").String() == taskID && row.FieldByName("SessionID").String() == session {
				return
			}
		}
		t.Errorf("want %q refusal %q from request %q, task %q, session %q; got %v", checkID, reason, requestID, taskID, session, read.Interface())
	}
	got := refusals()
	want(got, check, "fail", r.sessionRequest, "implementation", tester)
	want(got, "independent_pass:"+independentTestRepo+"#39", "attester_missing", selfRequest, "implementation", "second-session")
	r.independentTestReport(t, "implementation", "tester", tester, "two-requests", head, number)
	want(refusals(), check, "fail", "", "", "")
}

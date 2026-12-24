package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestEngineAcceptancesFollowTheBoundPullRequestHead(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	path := "/api/v2/issues/" + key
	const repo = "example/project"
	first := strings.Repeat("a", 40)
	second := strings.Repeat("b", 40)
	push := func(number int, commit string, read *time.Time) {
		t.Helper()
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: commit, HeadRef: "work", BaseRef: "main", State: "open",
			IssueKey: &key, AttributionSource: "title", AttributionComplete: true, CheckedAt: read,
		}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	push(11, first, &now)
	push(12, second, &now)
	set := engineevent.EngineDeliverySetRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: 1, VerificationVersion: 1,
		Delivers: "repository", PullRequests: []engineevent.EngineDeliveryPullRequest{
			{Repo: repo, Number: 11, TaskID: "backend", CarrierIssue: key},
			{Repo: repo, Number: 12, TaskID: "frontend", CarrierIssue: key},
		},
	}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut, path+"/work-record/delivery-set", "architect", set)), http.StatusOK)
	request := engineevent.EngineAcceptanceRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		AuthorityEpoch: new(int64(1)), TaskID: "backend", WorkRound: 1, AcceptedCommit: first}
	post := func(actor string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, path+"/acceptances", actor, request))
	}
	unauthorized := post("worker")
	requireWorkEngineStatus(t, unauthorized, http.StatusForbidden)
	if answer := decodeBody[engineevent.EngineHTTPAnswer](t, unauthorized); answer.Reason == nil || *answer.Reason != "not_custodian" {
		t.Fatalf("fresh architect-form request bypassed custody: %s", unauthorized.Body)
	}
	var refusedCount, receiptCount, eventCount int
	if err := rig.database.Pool.QueryRow(t.Context(), `select
		(select count(*) from engine_requests where request_id=$1 and reason='not_custodian'),
		(select count(*) from work_acceptance_receipts where issue_key=$2),
		(select count(*) from events where issue_key=$2 and type='evidence.standing_changed')`, request.RequestID, key).
		Scan(&refusedCount, &receiptCount, &eventCount); err != nil || refusedCount != 1 || receiptCount != 0 || eventCount != 0 {
		t.Fatalf("wrong custodian: want one durable refusal and no acceptance effects, got %d refusals, %d receipts, %d events (%v)",
			refusedCount, receiptCount, eventCount, err)
	}
	requireSameWorkAnswer(t, unauthorized, post("worker"))
	request.RequestID = uuid.NewString()
	accepted := post("architect")
	requireWorkEngineStatus(t, accepted, http.StatusOK)
	requireSameWorkAnswer(t, accepted, post("architect"))
	requireWorkWriterRefused(t, post("worker"))
	request.RequestID, request.TaskID, request.AcceptedCommit = uuid.NewString(), "frontend", second
	requireWorkEngineStatus(t, post("architect"), http.StatusOK)
	sessionRequest, currentAttempt := uuid.NewString(), uuid.NewString()
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into work_session_requests(request_id,issue_key,task_id,role,current_attempt,session_id)
		values ($1,$2,'backend','acceptance',$3,'worker')`, sessionRequest, key, currentAttempt); err != nil {
		t.Fatal(err)
	}
	request.AuthorityEpoch = nil
	for _, row := range []struct {
		name, task, commit, attempt string
		status                      int
	}{
		{"replaced attempt", "backend", first, uuid.NewString(), http.StatusForbidden},
		{"another task", "frontend", second, currentAttempt, http.StatusForbidden},
		{"assigned acceptor", "backend", first, currentAttempt, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			request.RequestID, request.TaskID, request.AcceptedCommit = uuid.NewString(), row.task, row.commit
			request.SessionRequestID, request.SessionAttempt = &sessionRequest, &row.attempt
			got := post("worker")
			requireWorkEngineStatus(t, got, row.status)
			if row.status == http.StatusForbidden {
				if answer := decodeBody[engineevent.EngineHTTPAnswer](t, got); answer.Reason == nil || *answer.Reason != "writer_not_permitted" {
					t.Fatalf("wrong acceptance-session refusal: %s", got.Body)
				}
			}
		})
	}
	get := func(wantBackend, wantFrontend string) {
		t.Helper()
		resp := rig.serve(caller.presenting(t, http.MethodGet, path+"/acceptance-standing", "architect", nil))
		requireWorkEngineStatus(t, resp, http.StatusOK)
		list := decodeBody[[]engineevent.EngineAcceptanceStanding](t, resp)
		if len(list) != 2 || list[0].TaskID != "backend" || list[0].Standing != wantBackend ||
			list[1].TaskID != "frontend" || list[1].Standing != wantFrontend {
			t.Fatalf("standing should be backend %s, frontend %s: %s", wantBackend, wantFrontend, resp.Body)
		}
	}
	get("holds", "holds")
	gate := NewGateReader(Deps{Store: rig.database}, nil)
	if ok, err := gate.acceptanceAt(t.Context(), key, first, repo, "main", 11, "work"); err != nil || !ok {
		t.Fatalf("the merge gate ignored the exact current acceptance: %t (%v)", ok, err)
	}
	receiptRows, err := rig.database.Pool.Query(t.Context(), `select evidence_id::text from work_acceptance_receipts
		where issue_key=$1 and task_id='backend' order by receipt_revision`, key)
	if err != nil {
		t.Fatal(err)
	}
	receiptIDs := make(map[string]bool)
	for receiptRows.Next() {
		var id string
		if err := receiptRows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		receiptIDs[id] = true
	}
	if err := receiptRows.Err(); err != nil || len(receiptIDs) != 2 {
		t.Fatalf("want the architect and the assigned acceptor's receipts, got %v (%v)", receiptIDs, err)
	}
	third := strings.Repeat("c", 40)
	pushHead(t, rig.database, repo, 11, first, third, key, now.Add(time.Second))
	get("unread", "holds")
	if ok, err := gate.acceptanceAt(t.Context(), key, third, repo, "main", 11, "work"); err == nil || ok {
		t.Fatalf("the merge gate passed a moved head without a carry read: %t (%v)", ok, err)
	}
	if ok, err := gate.acceptanceAt(t.Context(), key, first, repo, "main", 11, "work"); err == nil || ok {
		t.Fatalf("the merge gate passed the former head: %t (%v)", ok, err)
	}
	if ok, err := gate.acceptanceAt(t.Context(), key, second, repo, "main", 12, "work"); err != nil || !ok {
		t.Fatalf("the unchanged pull request lost its acceptance: %t (%v)", ok, err)
	}
	settler := newCheckStatesSettler(&server{deps: Deps{Store: rig.database, Events: events.NewBroker()}}, nil, checkStatesSchedule{}, checkStatesHooks{})
	var computed checkStatesComputed
	if err := settler.prepareEngineCheckStateHooks(t.Context(), key, &computed); err != nil {
		t.Fatal(err)
	}
	published, err := settler.publish(t.Context(), key, nil, 0, computed)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range published {
		if event.Type == "pull_request.independent_pass_changed" {
			continue
		}
		change, ok := event.Engine.(engineevent.EvidenceStandingChangedEngine)
		if !ok || event.Type != "evidence.standing_changed" || change.Payload.Standing != "unread" || !receiptIDs[change.Payload.EvidenceID] {
			t.Fatalf("unexpected receipt standing change: %+v", event)
		}
		delete(receiptIDs, change.Payload.EvidenceID)
	}
	if len(receiptIDs) != 0 {
		t.Errorf("no standing change for receipts %v", receiptIDs)
	}
	get("unread", "holds")
	request.RequestID, request.AcceptedCommit = uuid.NewString(), first
	stale := post("worker")
	requireWorkEngineStatus(t, stale, http.StatusOK)
	reply := decodeBody[engineevent.EngineHTTPAnswer](t, stale)
	var noCredit engineevent.EngineRequestAcceptanceResult
	if err := json.Unmarshal(reply.Result, &noCredit); err != nil || noCredit.Standing != "unread" {
		t.Fatalf("a mismatched head must not earn credit: %s (%v)", stale.Body, err)
	}
	var receipt bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists(select 1 from work_acceptance_receipts
		where issue_key=$1 and number=11 and accepted_commit=$2 and evidence_id::text=$3::jsonb->>'evidence_id')`,
		key, first, reply.Result).Scan(&receipt); err != nil || !receipt {
		t.Fatalf("the former head acceptance has no receipt: %s (%v)", reply.Result, err)
	}
	request.RequestID, request.AcceptedCommit = uuid.NewString(), strings.Repeat("f", 40)
	unknown := post("worker")
	requireWorkEngineStatus(t, unknown, http.StatusOK)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(decodeBody[engineevent.EngineHTTPAnswer](t, unknown).Result, &fields); err != nil || string(fields["evidence_id"]) != "null" {
		t.Fatalf("unknown head must not name phantom evidence: %s (%v)", unknown.Body, err)
	}
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists(select 1 from work_acceptance_receipts
		where issue_key=$1 and accepted_commit=$2 and evidence_id is null and repo is null and number is null)`,
		key, request.AcceptedCommit).Scan(&receipt); err != nil || !receipt {
		t.Fatalf("unknown head acceptance was not retained: %t (%v)", receipt, err)
	}
	get("unread", "holds")
}

func TestFormerHeadAcceptanceDoesNotDisplaceAcceptedWork(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"ordinary", "repeated head", "out of order"} {
		t.Run(order, func(t *testing.T) { testFormerHeadAcceptance(t, order) })
	}
}

func testFormerHeadAcceptance(t *testing.T, order string) {
	t.Helper()
	rig, caller, key, revision := newWorkLedgerRig(t)
	path := "/api/v2/issues/" + key
	const repo = "example/project"
	const number = 11
	first, second, third, base := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	now := time.Now()
	switch order {
	case "ordinary":
		pushHead(t, rig.database, repo, number, "", first, key, now)
		pushHead(t, rig.database, repo, number, first, second, key, now.Add(time.Second))
	case "repeated head", "out of order":
		pushHead(t, rig.database, repo, number, "", second, key, now)
		if order == "repeated head" {
			pushHead(t, rig.database, repo, number, second, first, key, now.Add(time.Second))
		}
		pushHead(t, rig.database, repo, number, first, second, key, now.Add(2*time.Second))
		if order == "out of order" {
			pushHead(t, rig.database, repo, number, second, first, key, now.Add(time.Second))
		}
	}
	set := engineevent.EngineDeliverySetRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: 1, VerificationVersion: 1,
		Delivers: "repository", PullRequests: []engineevent.EngineDeliveryPullRequest{{Repo: repo, Number: number, TaskID: "build", CarrierIssue: key}},
	}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut, path+"/work-record/delivery-set", "architect", set)), http.StatusOK)
	accept := func(commit, want string) string {
		t.Helper()
		request := engineevent.EngineAcceptanceRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
			AuthorityEpoch: new(int64(1)), TaskID: "build", WorkRound: 1, AcceptedCommit: commit}
		resp := rig.serve(caller.presenting(t, http.MethodPost, path+"/acceptances", "architect", request))
		requireWorkEngineStatus(t, resp, http.StatusOK)
		var result engineevent.EngineRequestAcceptanceResult
		if err := json.Unmarshal(decodeBody[engineevent.EngineHTTPAnswer](t, resp).Result, &result); err != nil || result.EvidenceID == nil || result.Standing != want {
			t.Fatalf("acceptance of %s: want evidence ID and %s, got %s (%v)", commit, want, resp.Body, err)
		}
		return *result.EvidenceID
	}
	currentID := accept(second, "holds")
	lateID := accept(first, "unread")

	standing := func(want string) {
		t.Helper()
		resp := rig.serve(caller.presenting(t, http.MethodGet, path+"/acceptance-standing", "architect", nil))
		requireWorkEngineStatus(t, resp, http.StatusOK)
		got := decodeBody[[]engineevent.EngineAcceptanceStanding](t, resp)
		if len(got) != 1 || got[0].EvidenceID == nil || *got[0].EvidenceID != currentID || got[0].AcceptedCommit == nil || *got[0].AcceptedCommit != second || got[0].Standing != want {
			t.Errorf("standing must be %s for the accepted work: %s", want, resp.Body)
		}
	}
	checkGate := func(gate *GateReader, head string) {
		t.Helper()
		if ok, err := gate.acceptanceAt(t.Context(), key, head, repo, base, number, "work"); err != nil || !ok {
			t.Errorf("merge gate rejected accepted work at %s: %t (%v)", head, ok, err)
		}
	}
	standing("holds")
	checkGate(NewGateReader(Deps{Store: rig.database}, nil), second)

	pushHead(t, rig.database, repo, number, second, third, key, now.Add(3*time.Second))
	if _, err := rig.database.Pool.Exec(t.Context(), `update pull_request_heads set base_ref=$1 where repo=$2 and number=$3`, base, repo, number); err != nil {
		t.Fatal(err)
	}
	settle := func(settler *checkStatesSettler) map[string]string {
		t.Helper()
		var computed checkStatesComputed
		if err := settler.prepareEngineCheckStateHooks(t.Context(), key, &computed); err != nil {
			t.Fatal(err)
		}
		written, err := settler.publish(t.Context(), key, nil, 0, computed)
		if err != nil {
			t.Fatal(err)
		}
		states := make(map[string]string)
		for _, event := range written {
			if evidence, ok := event.Engine.(engineevent.EvidenceStandingChangedEngine); ok {
				states[evidence.Payload.EvidenceID] = evidence.Payload.Standing
			}
		}
		return states
	}
	deps := Deps{Store: rig.database, Events: events.NewBroker()}
	withoutWorker := newCheckStatesSettler(&server{deps: deps}, nil, checkStatesSchedule{}, checkStatesHooks{})
	settle(withoutWorker)
	if ok, err := withoutWorker.standing.acceptanceAt(t.Context(), key, third, repo, base, number, "work"); err == nil || ok {
		t.Errorf("merge gate accepted an unclassified head: %t (%v)", ok, err)
	}
	standing("unread")

	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Repo != repo || in.Base != base ||
			len(in.Pairs) == 0 {
			t.Errorf("unexpected carry request: %+v (%v)", in, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var answers []conflicts.ForwardMergeAnswer
		for _, pair := range in.Pairs {
			if pair.To != third || (pair.From != first && pair.From != second) {
				t.Errorf("unexpected carry pair: %+v", pair)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			answers = append(answers, conflicts.ForwardMergeAnswer{Pair: pair, BaseMergesOnly: pair.From == second, ConflictMerges: []string{}})
		}
		_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: answers})
	}))
	t.Cleanup(worker.Close)
	deps.ConflictWorker = conflicts.NewClient(worker.URL, nil)
	settler := newCheckStatesSettler(&server{deps: deps}, nil, checkStatesSchedule{}, checkStatesHooks{})
	settler.standing.contents = map[string]gateContentsToken{repo: {value: "test-only-fixture", expires: now.Add(time.Hour)}}
	checkGate(settler.standing, third)
	settled := settle(settler)
	for id, want := range map[string]string{currentID: "holds", lateID: "stale"} {
		var stored string
		err := rig.database.Pool.QueryRow(t.Context(), `select standing from work_acceptance_receipts where evidence_id=$1`, id).Scan(&stored)
		if err != nil || stored != want || settled[id] != want {
			t.Errorf("receipt %s: want persisted and published %s, got row=%q event=%q (%v)", id, want, stored, settled[id], err)
		}
	}
	standing("holds")
	checkGate(settler.standing, third)
	finalized := now.Add(4 * time.Second)
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, deps.Events, delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: third, HeadRef: "legion/work", BaseRef: base, State: "merged",
		IssueKey: &key, AttributionSource: "title", AttributionComplete: true, MergeCommitSHA: strings.Repeat("e", 40),
		EventAt: &finalized, MergedAt: &finalized, FromEvent: true,
	}); err != nil {
		t.Fatal(err)
	}
	var head, state string
	var former int
	if err := rig.database.Pool.QueryRow(t.Context(), `select head_sha,state,
		(select count(*) from pull_request_former_heads f where f.repo=h.repo and f.number=h.number)
		from pull_request_heads h where h.repo=$1 and h.number=$2`, repo, number).Scan(&head, &state, &former); err != nil ||
		head != third || state != "merged" || former != 0 {
		t.Fatalf("finalization did not keep H3 and remove former heads: %s %s %d (%v)", head, state, former, err)
	}
	standing("holds")
	settle(settler)
	standing("holds")
	checkGate(settler.standing, third)
	checkGate(withoutWorker.standing, third)
}

func TestEngineAcceptanceGateRevalidatesCarryAgainstDestination(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	ctx := t.Context()
	pool := rig.database.Pool
	path := "/api/v2/issues/" + key
	const repo, number = mergewindowtest.Repo, 11
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	y := o.SHA("main")
	x := o.Commit(t, work, y, "advance X", map[string]string{"x-only.txt": "X's change\n"})
	yWithX := o.Commit(t, work, x, "advance Y with X", map[string]string{"y.txt": "Y's change\n"})
	h1 := o.Git(t, work, "rev-parse", o.SHA("p11")+"^")
	h2 := o.SHA("p11")
	o.Git(t, work, "checkout", "--quiet", "--detach", h2)
	o.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", x)
	h3 := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, h3)

	now := time.Now()
	pushHead(t, rig.database, repo, number, "", h1, key, now)
	pushHead(t, rig.database, repo, number, h1, h2, key, now.Add(time.Second))
	set := engineevent.EngineDeliverySetRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: 1, VerificationVersion: 1,
		Delivers: "repository", PullRequests: []engineevent.EngineDeliveryPullRequest{{Repo: repo, Number: number, TaskID: "build", CarrierIssue: key}},
	}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut, path+"/work-record/delivery-set", "architect", set)), http.StatusOK)
	accept := func(commit, want string) string {
		t.Helper()
		in := engineevent.EngineAcceptanceRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
			AuthorityEpoch: new(int64(1)), TaskID: "build", WorkRound: 1, AcceptedCommit: commit}
		resp := rig.serve(caller.presenting(t, http.MethodPost, path+"/acceptances", "architect", in))
		requireWorkEngineStatus(t, resp, http.StatusOK)
		var result engineevent.EngineRequestAcceptanceResult
		if err := json.Unmarshal(decodeBody[engineevent.EngineHTTPAnswer](t, resp).Result, &result); err != nil || result.EvidenceID == nil || result.Standing != want {
			t.Fatalf("acceptance of %s: want evidence ID and %s, got %s (%v)", commit, want, resp.Body, err)
		}
		return *result.EvidenceID
	}
	firstID := accept(h2, "holds")
	secondID := accept(h2, "holds")
	lateID := accept(h1, "unread")
	pushHead(t, rig.database, repo, number, h2, h3, key, now.Add(2*time.Second))
	storeBase := func(base string) {
		t.Helper()
		tag, err := pool.Exec(ctx, `update pull_request_heads set base_ref=$1 where repo=$2 and number=$3 and head_sha=$4`, base, repo, number, h3)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set the stored base at H3: rows=%d (%v)", tag.RowsAffected(), err)
		}
	}
	storeBase(x)

	reads := make(chan conflicts.ForwardMergeRequest, 16)
	handler := conflicts.NewHandler(t.TempDir(), o.URL(), 4)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var in conflicts.ForwardMergeRequest
		if err != nil || json.Unmarshal(body, &in) != nil {
			t.Error("could not record the worker request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reads <- in
		r.Body = io.NopCloser(bytes.NewReader(body))
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(worker.Close)
	deps := rig.deps
	deps.ConflictWorker = conflicts.NewClient(worker.URL, nil)
	settler := newCheckStatesSettler(&server{deps: deps}, nil, checkStatesSchedule{}, checkStatesHooks{})
	gate := settler.standing
	gate.contents = map[string]gateContentsToken{repo: {value: "test-only-fixture", expires: now.Add(time.Hour)}}
	checkBatch := func(t *testing.T, base string) {
		t.Helper()
		if n := len(reads); n != 1 {
			t.Errorf("base %s: worker requests=%d, want one batch", base, n)
		}
		for len(reads) > 0 {
			in := <-reads
			pairs := make(map[conflicts.ForwardMergePair]bool)
			for _, pair := range in.Pairs {
				pairs[pair] = true
			}
			if in.Repo != repo || in.Base != base || len(in.Pairs) != 2 ||
				!pairs[conflicts.ForwardMergePair{From: h1, To: h3}] || !pairs[conflicts.ForwardMergePair{From: h2, To: h3}] {
				t.Errorf("want one pair per source commit against destination %s: %+v", base, in.Pairs)
			}
		}
	}
	settle := func(t *testing.T, marks []int64, wantRetry bool) map[string]string {
		t.Helper()
		var computed checkStatesComputed
		if err := settler.prepareEngineCheckStateHooks(ctx, key, &computed); err != nil {
			t.Fatal(err)
		}
		if computed.retry != wantRetry {
			t.Errorf("settlement retry=%t, want %t", computed.retry, wantRetry)
		}
		written, err := settler.publish(ctx, key, marks, 0, computed)
		if err != nil {
			t.Fatal(err)
		}
		changed := make(map[string]string)
		for _, event := range written {
			if item, ok := event.Engine.(engineevent.EvidenceStandingChangedEngine); ok {
				changed[item.Payload.EvidenceID] = item.Payload.Standing
			}
		}
		return changed
	}
	settled := settle(t, nil, false)
	checkBatch(t, x)
	if len(settled) != 1 || settled[lateID] != "stale" {
		t.Fatalf("settlement on X must publish the late receipt as stale: %v", settled)
	}
	for _, id := range []string{firstID, secondID} {
		var standing, head string
		if err := pool.QueryRow(ctx, `select standing,standing_head from work_acceptance_receipts where evidence_id=$1`, id).
			Scan(&standing, &head); err != nil || standing != "holds" || head != h3 {
			t.Fatalf("receipt %s must already hold at H3 against X: %q at %q (%v)", id, standing, head, err)
		}
	}
	for _, row := range []struct {
		name                    string
		storedBase, destination string
		want                    bool
	}{
		{"retarget before webhook", x, y, false},
		{"retarget after webhook", y, y, false},
		{"retarget to a base containing X", y, yWithX, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			storeBase(row.storedBase)
			got, err := gate.ResultsAt(ctx, key, h3, repo, row.destination, number, mergebot.SnapshotChecks{})
			if err != nil || !got.AcceptanceRequired || got.AcceptancePassed != row.want {
				t.Errorf("gate acceptance=%t required=%t (%v), want required and pass=%t (worker requests=%d)",
					got.AcceptancePassed, got.AcceptanceRequired, err, row.want, len(reads))
			}
			checkBatch(t, row.destination)
		})
	}
	exactID := accept(h3, "holds")
	t.Run("exact acceptance needs no worker", func(t *testing.T) {
		withoutWorker := NewGateReader(deps, nil)
		got, err := withoutWorker.ResultsAt(ctx, key, h3, repo, y, number, mergebot.SnapshotChecks{})
		if err != nil || !got.AcceptanceRequired || !got.AcceptancePassed {
			t.Fatalf("exact acceptance did not pass after retarget: %+v (%v)", got, err)
		}
	})
	t.Run("closed without a merge does not retry", func(t *testing.T) {
		closed := now.Add(3 * time.Second)
		if err := delivery.UpsertPullRequestHead(ctx, pool, deps.Events, delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: h3, HeadRef: "legion/work", BaseRef: y, State: "closed",
			IssueKey: &key, AttributionSource: "title", AttributionComplete: true, EventAt: &closed, FromEvent: true,
		}); err != nil {
			t.Fatal(err)
		}
		var marks []int64
		if err := pool.QueryRow(ctx, `select coalesce(array_agg(id), '{}') from check_states_owed where issue_key=$1`, key).
			Scan(&marks); err != nil || len(marks) == 0 {
			t.Fatalf("expected settlement work for %s: %v (%v)", key, marks, err)
		}
		changed := settle(t, marks, false)
		var owed int
		if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key=$1`, key).Scan(&owed); err != nil || owed != 0 {
			t.Errorf("closed pull request left %d settlement marks (%v)", owed, err)
		}
		if len(reads) != 0 {
			t.Errorf("closed pull request reached the worker %d times", len(reads))
		}
		if len(changed) != 4 {
			t.Errorf("expected a disposition on each of four receipt IDs, got %v", changed)
		}
		for _, id := range []string{firstID, secondID, lateID, exactID} {
			var standing string
			if err := pool.QueryRow(ctx, `select standing from work_acceptance_receipts where evidence_id=$1`, id).
				Scan(&standing); err != nil || standing != "unread" || changed[id] != "unread" {
				t.Errorf("receipt %s: want persisted and published unread, got row=%q event=%q (%v)", id, standing, changed[id], err)
			}
		}
	})
}

func TestAcceptanceCarryDistinguishesBaseMergesOwnChangesAndUnread(t *testing.T) {
	t.Parallel()
	const repo = "example/project"
	accepted, target, base := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	for _, row := range []struct {
		name, standing           string
		baseOnly, legacy, unread bool
	}{{"base merges", "holds", true, false, false}, {"legacy worker", "holds", false, true, false},
		{"own changes", "stale", false, false, false}, {"worker unavailable", "unread", false, false, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			handler := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if row.unread {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				var in conflicts.ForwardMergeRequest
				pair := conflicts.ForwardMergePair{From: accepted, To: target}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Repo != repo || in.Base != base ||
					len(in.Pairs) != 1 || in.Pairs[0] != pair {
					t.Errorf("unexpected carry request: %+v, %v", in, err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
					Pair: pair, BaseMergesOnly: row.baseOnly, ForwardMergeOnly: row.legacy, ConflictMerges: []string{},
				}}})
			}))
			t.Cleanup(handler.Close)
			gate := NewGateReader(Deps{}, conflicts.NewClient(handler.URL, nil))
			gate.contents = map[string]gateContentsToken{repo: {value: "test-only-fixture", expires: time.Now().Add(time.Hour)}}
			if got := gate.acceptanceStandingOf(t.Context(), "WORK-1", repo, &target, &base, &accepted); got != row.standing {
				t.Fatalf("standing=%s, want %s", got, row.standing)
			}
		})
	}
}

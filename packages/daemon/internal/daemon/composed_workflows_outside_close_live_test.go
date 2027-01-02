//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestComposedOutsideGrantDeliversVerifiedClose(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	composedOutsideGrantDeliversVerifiedClose(t)
}

func composedOutsideGrantDeliversVerifiedClose(t *testing.T) {
	f := newComposedOutside(t, "outside-verified-close")
	f.sourceApp(f.home, f.other)
	f.home.boot()
	f.other.boot()
	incoming := f.team(f.other, "Outside team delivering the source task")
	contender := f.team(f.home, "Second team contesting the source task")
	source := composedOutsideRaceSource(t, f, incoming, contender)
	parent := f.issue(f.home, "Parent waiting for the original issue", "backlog", "")
	parentTeam := composedTeam{rig: f.home, issue: parent.Key}
	const enclosingCheck = "enclosing-workflow"
	enclosingVerification := ":::check{#" + enclosingCheck + " when=\"default_branch\"}\nVerify the enclosing workflow on the delivered default-branch revision.\n:::\n"
	f.home.approve(f.home.uploadDocument(parent.Key, "verification.md", enclosingVerification))
	hasOpenChild := func(blocker composedCloseBlocker) bool { return blocker.Rule == "CLOSE_CHILD_OPEN" }
	if before := f.readClose("parent-before-binding", parent.Key); before.State != "open" || slices.ContainsFunc(before.Blockers, hasOpenChild) {
		t.Fatalf("the unbound parent already has an open child: %+v", before)
	}
	status, response := dispatchAnswerAs(t, f.board.base, http.MethodPatch, "/api/v2/issues/"+source.Key,
		map[string]any{"parent": parent.Key}, asPerson)
	if status != http.StatusOK {
		t.Fatalf("attach the original issue to the parent: HTTP %d %s", status, response)
	}
	source = f.home.issue(source.Key)
	if source.Parent == nil || *source.Parent != parent.Key || source.Status != "backlog" {
		t.Fatalf("the parent link must precede the Take on the unchanged backlogged issue: %+v", source)
	}
	parentPlan := uuid.NewString()
	boundChild := map[string]any{"id": "delegated", "role": "implementer", "child_issue": source.Key, "merges": false}
	f.selectAs("parent-plan-with-original-child", parentTeam, parent.Key, parentPlan,
		composedPlanBody("default", "", 0, boundChild), http.StatusOK)
	if view := f.workflow("parent-delegates-original-issue", parent.Key); view.Plan == nil || view.Plan.ID != parentPlan ||
		len(view.Plan.Tasks) != 1 || view.Plan.Tasks[0].ChildIssue != source.Key {
		t.Fatalf("parent did not select the original child: %+v", view.Plan)
	}
	f.home.approve(source.PrimaryArtifactID)
	const check = "delivery-proof"
	verification := f.home.uploadDocument(source.Key, "verification.md",
		":::check{#"+check+" when=\"after_merge\"}\nVerify the reported change on the protected merge.\n:::\n")
	f.home.approve(verification)
	listener := f.deliveryListener()
	pull := f.openDeliveryPull(listener, source.Key, claim.IssueBranch(source.Key), "main")
	const work = "work"
	task := composedOutsideTask(work)
	task["repository"], task["pull_request"], task["merges"] = composedSourceRepo, pull.number, true
	planID := f.ownerPlan("source-plan", source.Key, f.document(source.Key, work), 1, task)

	ready := f.workflow("source-ready", source.Key).slot(t, work)
	if !ready.Ready || ready.Attempt != "" {
		t.Fatalf("the source task was not open to either team: %+v", ready)
	}
	grant := raceComposedOutsideCloseTakes(t, f, source.Key, ready, incoming, contender)
	worker := f.worker(f.other, source.Key, claim.RoleImplementer)
	view := f.workflow("source-launch", source.Key)
	held := view.slot(t, work)
	f.assertStart(worker, source.Key, held)
	if held.TeamRun != incoming.run || held.Attempt != grant.Attempt || worker.start.TeamIssue != incoming.issue {
		t.Fatalf("the granted task ran outside its winning team: slot %+v, grant %+v, worker %+v", held, grant, worker.start)
	}
	assertComposedOutsideCloseCustody(t, f, view, incoming, worker, planID)

	wrong := f.registerRole(f.home, contender.architectSession, contender.rig.architects[contender.issue].launch.Generation)
	facts := report.Facts{Summary: "Deliver the original work", Commit: pull.head, Body: `{}`, PullRequest: pull.result()}
	receipt := f.submitWorkerReport(worker, composedWorkerReportInput{
		Facts: facts, Replay: true,
		OtherSession: wrong.session, OtherSubject: wrong.subject, OtherKeyDir: wrong.keyDir,
	})
	if !receipt.Facts.SameAs(facts) {
		t.Fatalf("the worker report did not preserve source pull %s#%d at %s: %+v", composedSourceRepo, pull.number, pull.head, receipt)
	}
	f.completed("original-report-before-merge", source.Key, worker, receipt)
	f.sourceUnchanged(source)
	if state := f.readClose("before-external-merge", source.Key); state.State != "open" || state.Disposition != nil {
		t.Fatalf("reporting the source pull closed the issue before its merge: %+v", state)
	}
	f.refuseOpenChild(parentTeam, source.Key)
	if held := f.workflow("parent-after-original-report", parent.Key).slot(t, "delegated"); held.Attempt != "" {
		t.Fatalf("parent replaced its delegated child with a new attempt after the report: %+v", held)
	}

	landed := f.landDeliveryPull(listener, "outside-protected-merge", pull, true)
	var pending composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "verified close to wait for the original required check after the protected merge", func() bool {
		pending = f.readClose("withheld-check", source.Key)
		if pending.State != "open" || pending.Disposition != nil {
			t.Fatalf("the external merge closed the source before its required check: %+v", pending)
		}
		return len(pending.Blockers) == 1 && pending.Blockers[0].Rule == "CLOSE_CHECK_PENDING" &&
			pending.Blockers[0].Count == 1 && slices.Equal(pending.Blockers[0].Keys, []string{check})
	})
	refused := f.callWith(f.clients[f.other], "outside-close-refused", http.MethodPost, "/api/v2/issues/"+source.Key+"/close", map[string]any{
		"request_id": uuid.NewString(), "expected_revision": *pending.Revision,
	}, http.StatusForbidden)
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(refused, &refusal); err != nil || refusal.Code != "CLOSE_CALLER_FORBIDDEN" {
		t.Fatalf("the executing daemon's source close was refused for the wrong reason: %s (%v)", refused, err)
	}
	recordCheck := func(label, issue, checkID, commit, observed string) {
		t.Helper()
		status, answer := dispatchAnswerAs(t, f.board.base, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
			"check": checkID, "verdict": "pass", "commit": commit, "observed": observed,
			"negative_control": "Record the pass on the pull head instead of the protected merge. The issue must stay open.",
		}, asPerson)
		if status != http.StatusCreated || !json.Valid(answer) {
			t.Fatalf("record %s's check on %s: HTTP %d %s", issue, commit, status, answer)
		}
		composedCapture(t, f.name+"-"+label+".json", json.RawMessage(answer))
	}
	recordCheck("pull-head-check-result", source.Key, check, pull.head, "The check passes on the pull head before it joins main.")
	wrongHead := f.readClose("wrong-head-check-still-pending", source.Key)
	if wrongHead.State != "open" || wrongHead.Disposition != nil || len(wrongHead.Blockers) != 1 ||
		wrongHead.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(wrongHead.Blockers[0].Keys, []string{check}) {
		t.Fatalf("a check on the pull head changed the required protected merge check: %+v", wrongHead)
	}
	var snapshot dispatch.WorkflowSnapshot
	snapshotBody := f.callWith(f.clients[f.home], "owner-workflow-before-required-check", http.MethodGet,
		"/api/v2/issues/"+source.Key+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(snapshotBody, &snapshot); err != nil || snapshot.Issue != source.Key || snapshot.Project != f.home.cfg.Project {
		t.Fatalf("read the owner's workflow for %s: %s (%v)", source.Key, snapshotBody, err)
	}
	retroIndex := slices.IndexFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Role == "retro" && slot.Serves != nil && *slot.Serves == held.Key && slot.MergeOccurrence != nil
	})
	if retroIndex < 0 || !snapshot.Tasks[retroIndex].Ready || snapshot.Tasks[retroIndex].Attempt != "" {
		t.Fatalf("the delivered task %s has no pending generated retro: %+v", held.Key, snapshot.Tasks)
	}
	retro := snapshot.Tasks[retroIndex]
	closeMark := f.proxy.count()
	recordCheck("source-check-result", source.Key, check, landed.Merge, "The recorded main merge has the exact reported change as its second parent.")
	var closed composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the running owner daemon to close the original issue after its required check", func() bool {
		closed = f.readClose("required-check-passed", source.Key)
		return closed.State == "closed"
	})
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil ||
		closed.Request.Outcome != "closed" || closed.Request.Actor != actor || closed.Request.Code != nil {
		t.Fatalf("the running owner daemon did not verify the original issue: %+v", closed)
	}
	request := *closed.Request
	if request.Issue != source.Key || request.RequestID == "" || request.ExpectedRevision == nil ||
		request.Revision == nil || request.AnsweredAt.IsZero() {
		t.Fatalf("the automatic close did not retain its exact request: %+v", request)
	}
	if !slices.ContainsFunc(f.proxy.landedSince(closeMark), func(write proxyRecord) bool {
		return write.Method == http.MethodPost && write.Route == "/api/v2/issues/"+source.Key+"/close" &&
			write.Scheme == "DPoP" && write.Status == http.StatusOK
	}) {
		t.Fatalf("the running owner daemon did not send a signed close for %s", source.Key)
	}
	evidence := f.verifiedCloseEvent(source.Key, request.RequestID, actor)
	closed.Revision = request.ExpectedRevision
	replay := f.closeRequest("verified-close-replay", composedTeam{rig: f.home, issue: source.Key}, closed, request.RequestID, http.StatusOK)
	if replay.Outcome != request.Outcome || replay.Code != nil || *replay.Revision != *request.Revision ||
		!replay.AnsweredAt.Equal(request.AnsweredAt) {
		t.Fatalf("replaying the daemon's original close changed its response: first %+v, replay %+v", request, replay)
	}
	f.captureRetroAfterCloseReplay(source.Key, retro)
	var closeEvents []scratchEvent
	for _, event := range scratchEventsOf(t, f.board.base, source.Key) {
		if event.Type == "issue.closed" {
			closeEvents = append(closeEvents, event)
		}
	}
	if len(closeEvents) != 1 {
		t.Fatalf("the original issue should have one close event after the exact replay: %+v", closeEvents)
	}
	f.completed("original-report-after-close", source.Key, worker, receipt)
	assertComposedOutsideCloseCustody(t, f, f.workflow("closed-source-workflow", source.Key), incoming, worker, planID)
	if closed := f.home.issue(source.Key); closed.Status != "done" || !sameComposedParent(closed.Parent, source.Parent) {
		t.Fatalf("verified close changed the wrong issue or reparented it: %+v", closed)
	}
	unrelated := f.issue(f.home, "Unrelated issue with the enclosing check's name", "backlog", "")
	f.home.approve(f.home.uploadDocument(unrelated.Key, "verification.md", enclosingVerification))
	recordCheck("unrelated-check-result", unrelated.Key, enclosingCheck, landed.Merge, "The check passed on a different issue at the delivered revision.")
	outerPending := f.readClose("enclosing-check-still-pending", parent.Key)
	if outerPending.State != "open" || outerPending.Disposition != nil || len(outerPending.Blockers) != 1 ||
		outerPending.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(outerPending.Blockers[0].Keys, []string{enclosingCheck}) {
		t.Fatalf("the enclosing issue did not remain open with exactly its own check pending: %+v", outerPending)
	}
	if composedProductionControl("unrelated-check-pass") {
		result := f.closeRequest("wrong-issue-close", parentTeam, outerPending, uuid.NewString(), http.StatusConflict)
		if result.Code != nil && *result.Code == "CLOSE_CHECK_PENDING" {
			t.Fatal("unrelated-check-pass: the enclosing issue has no verified close at the delivered revision")
		}
		t.Fatalf("the wrong-issue check control failed at a different close gate: %+v", result)
	}
	if f.gitHome.Head(t, "main") != landed.Merge {
		t.Fatal("the enclosing check did not use the actual delivered default-branch revision")
	}
	recordCheck("enclosing-check-result", parent.Key, enclosingCheck, landed.Merge, "The original work and its verified close are observable through the parent on this delivery.")
	enclosingClose := f.verifyClose(parentTeam)
	if visible := f.readSubsetChild("enclosing-verified-close", parent.Key, source.Key, parentPlan); visible.Plan == nil || visible.Plan.ID != planID {
		t.Fatal("closing the enclosing issue changed the visible original child plan")
	}
	for _, team := range []composedTeam{incoming, contender} {
		if current := f.readClose("team-remains-open-"+team.issue, team.issue); current.State != "open" || current.Disposition != nil {
			t.Fatalf("closing the source also closed team %s: %+v", team.issue, current)
		}
	}
	composedCapture(t, f.name+"-source-delivery.json", map[string]any{
		"parent": parent.Key, "source": source.Key, "worker_team": incoming.issue, "plan": planID, "attempt": grant.Attempt,
		"receipt": receipt.ID, "repository": composedSourceRepo, "pull_request": pull.number, "head": pull.head,
		"merge": landed.Merge, "finalization_event": landed.Evidence, "verified_close_event": evidence,
		"enclosing_close_event": enclosingClose,
	})
	f.finish([]composedWorkerStart{worker.start}, []report.Receipt{receipt})
}

func (f *composedOutside) captureRetroAfterCloseReplay(issue string, retro dispatch.WorkflowTaskSlot) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var row struct {
		Issue                 string  `json:"issue"`
		TaskKey               string  `json:"task_key"`
		TaskID                string  `json:"task_id"`
		SignedMergeOccurrence string  `json:"signed_merge_occurrence"`
		CurrentAttempt        *string `json:"current_attempt"`
		ResultAttempt         *string `json:"result_attempt"`
		Cancelled             bool    `json:"cancelled"`
		AttemptCount          int     `json:"attempt_count"`
	}
	err = pool.QueryRow(ctx, `
		select s.issue_key, s.task_key, s.task_id, s.attempt::text, s.result_attempt::text, s.cancelled,
		       (select count(*) from workflow_task_attempts a where a.issue_key = s.issue_key and a.task_key = s.task_key)
		from workflow_task_slots s where s.issue_key = $1 and s.task_key = $2`, issue, retro.Key).
		Scan(&row.Issue, &row.TaskKey, &row.TaskID, &row.CurrentAttempt, &row.ResultAttempt, &row.Cancelled, &row.AttemptCount)
	if err != nil {
		t.Fatalf("read the generated retro for %s after close and replay: %v", issue, err)
	}
	row.SignedMergeOccurrence = *retro.MergeOccurrence
	composedCapture(t, f.name+"-retro-after-close-replay.json", row)
	if row.Issue != issue || row.TaskKey != retro.Key || row.TaskID != retro.ID ||
		row.CurrentAttempt != nil || row.ResultAttempt != nil || row.Cancelled || row.AttemptCount != 0 {
		t.Fatalf("verified close and replay did not preserve %s with no attempts: %+v", retro.Key, row)
	}
}

func composedOutsideRaceSource(t *testing.T, f *composedOutside, first, second composedTeam) scratchIssue {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var teamHash int32
	if err := pool.QueryRow(ctx, `select greatest(hashtext($1), hashtext($2))`,
		"issue:"+first.issue, "issue:"+second.issue).Scan(&teamHash); err != nil {
		t.Fatal(err)
	}
	// Dispatch locks owners in hash order. A take waiting at the source must already hold
	// its own team's lock so each blocked transaction can be attributed to its team.
	for range 32 {
		issue := f.issue(f.home, "Original issue with one planned delivery", "backlog", "")
		var sourceHash int32
		if err := pool.QueryRow(ctx, `select hashtext($1)`, "issue:"+issue.Key).Scan(&sourceHash); err != nil {
			t.Fatal(err)
		}
		if sourceHash > teamHash {
			return issue
		}
	}
	t.Fatalf("no source lock sorted after both teams' locks (%s and %s)", first.issue, second.issue)
	return scratchIssue{}
}

func raceComposedOutsideCloseTakes(t *testing.T, f *composedOutside, issue string, task composedOutsideSlot, first, second composedTeam) api.TaskTakeResponse {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	owner := "issue:" + issue
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(x'4F574E52'::int, hashtext($1))`, owner); err != nil {
		t.Fatal(err)
	}
	mark := f.proxy.count()
	var replies [2]chan composedPlanResponse
	var waiters [2]int32
	for i, team := range []composedTeam{first, second} {
		architect := team.rig.architects[team.issue]
		body := map[string]string{
			"grantId": sessionGrants(t, team.rig.d, architect.session, architect.secret, team.issue)(),
			"issue":   issue,
			"task":    task.Key,
		}
		reply := make(chan composedPlanResponse, 1)
		replies[i] = reply
		go func() {
			status, data := team.rig.d.requestUnder(ctx, http.MethodPost, "/legion/v1/tasks/take", body, false)
			reply <- composedPlanResponse{status: status, body: data}
		}()
		testwait.Eventually(t, team.issue+" to hold its team lock and queue at "+owner, func() bool {
			select {
			case early := <-reply:
				t.Fatalf("%s took before the owner lock opened: HTTP %d %s", team.issue, early.status, early.body)
			default:
			}
			var waiting int
			if err := pool.QueryRow(ctx, `select coalesce(min(source.pid), 0), count(*)
				from pg_locks source join pg_locks team on team.pid = source.pid and team.locktype = source.locktype
					and team.database = source.database and team.classid = source.classid and team.objsubid = source.objsubid
				where source.locktype = 'advisory' and source.objsubid = 2 and not source.granted
					and source.database = (select oid from pg_database where datname = current_database())
					and source.classid = x'4F574E52'::int::oid and source.objid = hashtext($1)::oid
					and team.objid = hashtext($2)::oid and team.granted and team.mode = 'ExclusiveLock'`,
				owner, "issue:"+team.issue).Scan(&waiters[i], &waiting); err != nil {
				t.Fatal(err)
			}
			return waiting == 1 && waiters[i] > 0
		})
	}
	var blocked int
	if err := pool.QueryRow(ctx, `select count(*) from pg_locks
		where pid = any($1::int[]) and locktype = 'advisory' and objsubid = 2 and not granted
		  and database = (select oid from pg_database where datname = current_database())
		  and classid = x'4F574E52'::int::oid and objid = hashtext($2)::oid`, waiters[:], owner).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if waiters[0] == waiters[1] || blocked != 2 {
		t.Fatalf("source %s has %d blocked takes with backends %v, want two distinct waiting backends", issue, blocked, waiters)
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	won := testwait.Receive(t, "the executing daemon's take", replies[0])
	lost := testwait.Receive(t, "the competing daemon's take", replies[1])
	composedCapture(t, f.name+"-concurrent-takes.json", map[string]any{
		"issue": issue, "task": task.Key,
		"executing_backend_pid": waiters[0], "competing_backend_pid": waiters[1],
		"executing_team": first.issue, "executing_status": won.status, "executing_body": string(won.body),
		"competing_team": second.issue, "competing_status": lost.status, "competing_body": string(lost.body),
	})
	var grant api.TaskTakeResponse
	if won.status != http.StatusOK || json.Unmarshal(won.body, &grant) != nil || grant.Issue != issue ||
		grant.Task != task.Key || grant.Attempt == "" {
		t.Fatalf("one outside grant and one conflict required, got HTTP %d %s and HTTP %d %s", won.status, won.body, lost.status, lost.body)
	}
	var denial api.Failure
	want := fmt.Sprintf("%s: Dispatch refused the take of %s task %q", api.ErrTaskTakeRefused, issue, task.Key)
	if lost.status != http.StatusConflict || json.Unmarshal(lost.body, &denial) != nil ||
		denial.Code != "TASK_TAKE_REFUSED" || denial.Error != want {
		t.Fatalf("the losing daemon did not report the original task's Dispatch conflict: HTTP %d %s, want %s", lost.status, lost.body, want)
	}
	path := "/api/v2/issues/" + issue + "/tasks/" + url.PathEscape(task.Key) + "/take"
	var grants, conflicts int
	for _, reply := range f.proxy.since(t, mark) {
		if reply.Method != http.MethodPost || reply.Route != path || reply.Scheme != "DPoP" {
			continue
		}
		switch {
		case reply.Status == http.StatusOK:
			grants++
		case reply.Status == http.StatusConflict && reply.Code == "RUN_REPORT_CONFLICT":
			conflicts++
		}
	}
	if grants != 1 || conflicts != 1 {
		t.Fatalf("the named task got %d signed grants and %d signed RUN_REPORT_CONFLICT replies, want one each", grants, conflicts)
	}
	return grant
}

func assertComposedOutsideCloseCustody(t *testing.T, f *composedOutside, view composedOutsideWorkflow, team composedTeam, worker composedWorker, plan string) {
	t.Helper()
	if view.Plan == nil || view.Plan.ID != plan || len(view.Plan.Tasks) != 1 || view.Plan.Tasks[0].ID != "work" {
		t.Fatalf("the selected source plan changed during outside delivery: %+v", view.Plan)
	}
	var original []dispatch.WorkflowAttempt
	for _, raw := range view.Attempts {
		var attempt dispatch.WorkflowAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.TaskKey == worker.start.Task {
			original = append(original, attempt)
		}
	}
	if len(original) != 1 || original[0].ID != worker.start.Attempt || original[0].TeamRun != team.run ||
		original[0].TeamIssue != team.issue || original[0].TeamProject != team.rig.cfg.Project {
		t.Fatalf("Dispatch did not preserve one original task attempt in the winning team: %+v", original)
	}
	var launches []composedLaunch
	for _, rig := range []*personHandoverRig{f.home, f.other} {
		for _, launch := range f.workerRuntimes[rig].launchesFor(view.Issue) {
			switch launch.spec.Role {
			case claim.RoleImplementer:
				launches = append(launches, launch)
				if rig != f.other {
					t.Fatalf("the source daemon launched the held outside task: %+v", launch)
				}
			case claim.RoleReviewer:
				t.Fatalf("outside delivery started a reviewer absent from the selected plan: %+v", launch)
			}
		}
	}
	if len(launches) != 1 || launches[0].attempt != worker.start.Attempt || launches[0].teamRun != team.run ||
		launches[0].spec.Claim != worker.start.Claim || launches[0].spec.Generation != worker.start.Generation ||
		launches[0].spec.Repository.String() != composedSourceRepo {
		t.Fatalf("the original task did not have exactly one launch in the source repository: %+v", launches)
	}
}

package api

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const protectedDeliveryRepo = "acme/widgets"

func writeMergeWindowRepository(t *testing.T, database *store.Store, defaultBranch string) {
	t.Helper()
	seedExec(t, database, "the merge window's read of "+protectedDeliveryRepo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, $2, $3, '{}', now())`, protectedDeliveryRepo, defaultBranch, strings.Repeat("0", 40))
}

func setDeliveryHeadState(t *testing.T, database *store.Store, number int, baseRef, state string) {
	t.Helper()
	merge := ""
	if state == "merged" {
		merge = fmt.Sprintf("%040d", 900000+number)
	}
	seedExec(t, database, fmt.Sprintf("move %s#%d to %s", protectedDeliveryRepo, number, state), `
		update pull_request_heads set base_ref = $3, state = $4, merge_commit_sha = $5
		where repo = $1 and number = $2`, protectedDeliveryRepo, number, baseRef, state, merge)
}

func deliveryHeadSHA(number int) string {
	return fmt.Sprintf("%040d", number)
}

// newDeliveryRig is a task workflow rig whose project's default repository is the merge window's
// repository, so a launch is placed on it and a task can report a pull request there, and the
// worker every task of the rig reports through.
func newDeliveryRig(t *testing.T) (taskWorkflowRig, tourCaller) {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	enablePlannedBlockerDelivery(t, rig.database)
	rig.serveRepositoryRead(protectedDeliveryRepo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), protectedDeliveryRepo)
	writeMergeWindowRepository(t, rig.database, "main")
	return rig, rig.worker(t, "session-delivery")
}

func enablePlannedBlockerDelivery(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "enable planned blocker delivery after cutover", `
		create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$`)
}

// reportTaskPull takes task for team and has the worker report pull request number at its head as
// the task's result, which binds that pull request to the task's slot.
func reportTaskPull(t *testing.T, rig taskWorkflowRig, task, team string, worker tourCaller, number int) string {
	t.Helper()
	rig.serveTaskPullIdentity(protectedDeliveryRepo, number)
	attempt := rig.take(t, task, team)
	binding := rig.confirm(t, attempt, team, worker)
	wantStatus(t, "report "+task+"'s pull request", rig.submit(t, attempt, binding, worker, report.Facts{
		Summary: "Finished " + task, Commit: deliveryHeadSHA(number), Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: protectedDeliveryRepo, Number: number},
	}), http.StatusOK)
	return attempt
}

// storeDeliveryHead stores pull request number, attributed to issue, through the head write
// delivery runs, as an attribution read leaves it. A merge leaves the pull_request.finalized event
// that write appends, protected when base is the merge window's default branch.
func storeDeliveryHead(t *testing.T, rig taskWorkflowRig, issue string, number int, base, state string) {
	t.Helper()
	now := time.Now().UTC()
	head := delivery.PullRequestHead{
		Repo: protectedDeliveryRepo, Number: number, HeadSHA: deliveryHeadSHA(number), HeadRef: fmt.Sprintf("legion/work-%d", number),
		BaseRef: base, State: state, IssueKey: &issue, AttributionComplete: true, AttributionSource: "title",
		VerifiedHeadRepository: protectedDeliveryRepo, EventAt: &now, CheckedAt: &now,
	}
	if state == "merged" {
		head.MergeCommitSHA, head.MergedAt = fmt.Sprintf("%040d", 900000+number), &now
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.Events, withTestPullIDs(head)); err != nil {
		t.Fatalf("store %s#%d %s into %s: %v", protectedDeliveryRepo, number, state, base, err)
	}
}

func TestAProtectedTaskMergeIsRecordedWhileItsIssueIsStopped(t *testing.T) {
	t.Parallel()
	const number = 84
	const base = "main"
	headSHA, mergeSHA := deliveryHeadSHA(number), strings.Repeat("a", 40)
	rig := newTaskWorkflowRig(t)
	issue := rig.issue.Key
	rig.serveTaskPullIdentity(protectedDeliveryRepo, number)
	setDefaultRepository(t, rig.handler, legionProjectOf(issue), protectedDeliveryRepo)
	writeMergeWindowRepository(t, rig.database, base)
	setIssueStatus(t, rig.handler, issue, "todo")
	f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
	wantStatus(t, "register a task with production verification",
		f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": "tester",
			"tasks": []map[string]any{{"id": "work", "role": "implementer", "merges": true}},
		}), http.StatusOK)

	openedAt := time.Now().UTC().Add(-time.Minute)
	pull := withTestPullIDs(delivery.PullRequestHead{
		Repo: protectedDeliveryRepo, Number: number, HeadSHA: headSHA, HeadRef: "legion/" + issue,
		BaseRef: base, State: "open", IssueKey: &issue, AttributionComplete: true, AttributionSource: "branch",
		VerifiedHeadRepository: protectedDeliveryRepo, EventAt: &openedAt, CheckedAt: &openedAt,
	})
	recordPull := func(pull delivery.PullRequestHead) {
		t.Helper()
		if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.served.deps.Events, pull); err != nil {
			t.Fatalf("record %s pull request #%d: %v", pull.State, pull.Number, err)
		}
	}
	recordPull(pull)
	sourceID := reportTaskPull(t, rig, "work", f.team, f.worker(t, "session-stopped-merge-author"), number)
	before := f.workflow(t)
	source := taskAttemptIn(t, before, sourceID)
	checkKey := workflowstore.GeneratedProductionTaskKey(1, source.TaskKey)
	if got := before.Pull(protectedDeliveryRepo, number); got == nil || got.State != "open" ||
		got.Head != headSHA || got.Merge != "" || got.Protected || source.Delivered {
		t.Fatalf("before the stop: pull %+v, delivered %t, want the exact open head without delivery", got, source.Delivered)
	}
	if slices.ContainsFunc(before.Tasks, func(slot workflowstore.TaskSlot) bool { return slot.Key == checkKey && slot.Ready }) {
		t.Fatal("the open pull already permits its production check")
	}

	lifecycle := func(wantStopped bool) int64 {
		t.Helper()
		var id int64
		var stopped bool
		err := f.database.Pool.QueryRow(t.Context(), `select id, stops_work from workflow_task_issue_lifecycle
			where issue_key = $1 order by seq desc limit 1`, issue).Scan(&id, &stopped)
		if err != nil || stopped != wantStopped {
			t.Fatalf("last lifecycle event for %s = %d, stops_work %t (%v), want stops_work %t", issue, id, stopped, err, wantStopped)
		}
		return id
	}
	setIssueStatus(t, f.handler, issue, "backlog")
	stopID := lifecycle(true)

	mergedAt := time.Now().UTC()
	pull.State, pull.MergeCommitSHA = "merged", mergeSHA
	pull.MergedAt, pull.EventAt, pull.CheckedAt = &mergedAt, &mergedAt, &mergedAt
	recordPull(pull)

	requireProtectedMerge := func(w workflowstore.TaskWorkflow) {
		t.Helper()
		got := w.Pull(protectedDeliveryRepo, number)
		if got == nil || got.State != "merged" || got.Head != headSHA || got.Merge != mergeSHA || !got.Protected ||
			!taskAttemptIn(t, w, sourceID).Delivered {
			t.Fatalf("the task must retain protected merge %s of %s, got %+v", mergeSHA, headSHA, got)
		}
		var count int
		var matches bool
		err := f.database.Pool.QueryRow(t.Context(), `select count(*),
			coalesce(bool_and(payload @> jsonb_build_object('repository', $4::text, 'number', $5::int, 'head', $6::text,
				'merge', $7::text, 'base', $8::text, 'state', 'merged', 'protected', true)), false)
			from events where issue_key = $1 and id > $2 and type = $3`,
			issue, stopID, delivery.FinalizedEventType, protectedDeliveryRepo, number, headSHA, mergeSHA, base).Scan(&count, &matches)
		if err != nil || count != 1 || !matches {
			t.Fatalf("finalizations for %s after stop = %d, expected payload %t (%v), want one for %s#%d at %s",
				issue, count, matches, err, protectedDeliveryRepo, number, mergeSHA)
		}
	}
	stopped := f.workflow(t)
	requireProtectedMerge(stopped)
	if status := readTestIssue(t, f.handler, issue).Status; status != "backlog" {
		t.Fatalf("issue status after the merge = %q, want backlog", status)
	}
	if current := lifecycle(true); current != stopID {
		t.Fatalf("the merge changed the issue's latest lifecycle event from %d to %d", stopID, current)
	}
	check := taskSlotIn(t, stopped, checkKey)
	if !check.Ready || check.ReadinessRevision < 1 {
		t.Fatalf("the protected merge did not supply ready work for its production check: %+v", check)
	}
	take := "/tasks/" + url.PathEscape(checkKey) + "/take"
	requireRefused(t, f.call(t, http.MethodPost, take, f.daemon,
		takeTaskBody(f.team, uuid.NewString(), check.ReadinessRevision)), http.StatusForbidden, apicode.RunReportForbidden.Name())
	refused := f.workflow(t)
	if len(refused.Attempts) != 1 || len(taskAttemptIn(t, refused, sourceID).Launches) != 1 {
		t.Fatalf("stopped issue acquired an attempt or a launch: %+v", refused.Attempts)
	}

	setIssueStatus(t, f.handler, issue, "todo")
	if resumeID := lifecycle(false); resumeID <= stopID {
		t.Fatalf("resume event %d does not follow stop event %d", resumeID, stopID)
	}
	resumed := f.workflow(t)
	requireProtectedMerge(resumed)
	attempt := takeGeneratedRolesTask(t, f, taskSlotIn(t, resumed, checkKey))
	worker := f.worker(t, "session-stopped-merge-tester")
	launch := "/runs/" + attempt + "/launches/1"
	confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm production work after resume",
		f.call(t, http.MethodPut, launch, f.daemon, map[string]any{
			"team_run": f.team, "session": worker.Token, "binding_id": uuid.NewString(),
			"repository": protectedDeliveryRepo, "pull_request": number, "revision": mergeSHA,
			"readiness_revision": f.launchRevision(t, attempt),
		}), http.StatusOK))
	if pin := confirmed.Placement; pin == nil || pin.Repository != protectedDeliveryRepo || pin.PullRequest != number || pin.Revision != mergeSHA {
		t.Fatalf("resumed production launch placement %+v, want the retained merge %s of pull #%d", pin, mergeSHA, number)
	}
	wantStatus(t, "let the bound worker receive production work after resume",
		f.call(t, http.MethodGet, launch+"?task="+url.QueryEscape(checkKey), worker, nil), http.StatusOK)
}

// newDeliveryWaiter is an issue Legion would admit but for its one blocker.
func newDeliveryWaiter(t *testing.T, rig taskWorkflowRig, blocker string) string {
	t.Helper()
	dependent := newRule7Issue(t, rig, "Dependent of "+blocker)
	writeRule7Issue(t, rig, dependent, map[string]any{"status": "todo", "labels": []string{"legion"}})
	writeRule7Issue(t, rig, dependent, map[string]any{"blocked_by": []string{blocker}})
	return dependent
}

// requireSlotMerges reads the merge obligation the selected plan stamped on the live slot of each
// task of want, so a case fails here, not at its verdict, when its plan is not the one it claims.
// The merger and retro slots the engine generates beside them are no task of the plan.
func requireSlotMerges(t *testing.T, database *store.Store, issue string, want map[string]bool) {
	t.Helper()
	tasks := make([]string, 0, len(want))
	for task := range want {
		tasks = append(tasks, task)
	}
	got := map[string]bool{}
	rows, err := database.Pool.Query(t.Context(), `
		select task_id, merges from workflow_task_slots
		where issue_key = $1 and not cancelled and task_id = any($2::text[])`, issue, tasks)
	if err != nil {
		t.Fatalf("read the slots of %s: %v", issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var task string
		var merges bool
		if err := rows.Scan(&task, &merges); err != nil {
			t.Fatalf("read a slot of %s: %v", issue, err)
		}
		got[task] = merges
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the slots of %s: %v", issue, err)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the selected plan of %s stamped its slots %v, want %v", issue, got, want)
	}
}

// recordCloseDisposition stamps the close mark on the issue's newest issue.closed event, where
// the fact reads it at the issue's current close sequence. Dispatch's close writes that mark
// itself — verified for a close whose checks it ran, cancelled for a reasoned close short of
// delivery, and ordinary for a status change that no close request made — and this tree closes an
// issue without it, so the test writes the mark the close leaves.
func recordCloseDisposition(t *testing.T, database *store.Store, issue, disposition string) {
	t.Helper()
	seedExec(t, database, "the close of "+issue+" recorded "+disposition, `
		update events set payload = jsonb_set(payload, '{close}', jsonb_build_object('disposition', $2::text))
		where issue_key = $1 and type = 'issue.closed'
		  and seq = (select max(e.seq) from events e where e.issue_key = $1 and e.type = 'issue.closed')`,
		issue, disposition)
}

// closeTestIssue closes the issue through the status write every caller uses.
func closeTestIssue(t *testing.T, handler http.Handler, issue string) {
	t.Helper()
	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close %s: status=%d body=%s", issue, closed.Code, closed.Body.String())
	}
}

// protectedDeliveryCounts answers the three delivery members of the fact issue_unmet_blockers
// judges the issue by, read through the join the product writes (store.IssueBlockerDeliveryJoin).
func protectedDeliveryCounts(t *testing.T, database *store.Store, issue string) (integrations, qualified, owed int64) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select t_delivery.integrations, t_delivery.qualified, t_delivery.owed
		from issues t`+store.IssueBlockerDeliveryJoin("t")+` where t.key = $1`, issue).
		Scan(&integrations, &qualified, &owed); err != nil {
		t.Fatalf("read the delivery counts of %s: %v", issue, err)
	}
	return integrations, qualified, owed
}

func requireDeliveryCounts(t *testing.T, database *store.Store, what, issue string, integrations, qualified, owed int64) {
	t.Helper()
	gotIntegrations, gotQualified, gotOwed := protectedDeliveryCounts(t, database, issue)
	t.Logf("%s: %s reads integrations=%d qualified=%d owed=%d", what, issue, gotIntegrations, gotQualified, gotOwed)
	if gotIntegrations != integrations || gotQualified != qualified || gotOwed != owed {
		t.Errorf("%s: %s reads integrations=%d qualified=%d owed=%d, want %d, %d and %d",
			what, issue, gotIntegrations, gotQualified, gotOwed, integrations, qualified, owed)
	}
}

func requireListedEligibility(t *testing.T, handler http.Handler, what, dependent string, eligible bool, unmet []string) {
	t.Helper()
	path := "/api/v2/issues/" + dependent + "/workflow"
	got := decodeBody[rule7Snapshot](t, wantStatus(t, "read "+path,
		dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)).Admission
	if got == nil || got.Eligible != eligible || !slices.Equal(got.BlockedBy, unmet) {
		t.Errorf("%s: workflow admission of %s is %+v, want eligible %t and blocked_by %#v", what, dependent, got, eligible, unmet)
	}
	for read, got := range map[string]model.IssueEligibility{
		"issue": readTestIssue(t, handler, dependent).IssueEligibility,
		"list":  listedIssue(t, handler, "/api/v1/issues?project="+legionProjectOf(dependent), dependent).IssueEligibility,
	} {
		if got.Eligible == nil || *got.Eligible != eligible || got.UnmetBlockers == nil || !slices.Equal(got.UnmetBlockers, unmet) {
			t.Errorf("%s: %s eligibility of %s is %+v, want eligible %t and unmet_blockers %#v", what, read, dependent, got, eligible, unmet)
		}
	}
}

func createBlockerAndWaiter(t *testing.T, handler http.Handler) (string, string) {
	t.Helper()
	keys := createListedIssues(t, handler, "CORE", 2)
	wantStatus(t, "make the waiter eligible before linking its blocker",
		dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1],
			map[string]any{"status": "todo", "labels": []string{"legion"}}, "alice"), http.StatusOK)
	return keys[0], keys[1]
}

// R40: a whole-issue wait ends after all planned merges reach their protected bases, with the
// blocker's issue still open. The blocker here is AdmissionFlow's shape: a plan of two tasks that
// both merge separately, each with its pull request merged into the repository's protected base,
// an attributed intermediate merge beside them, and the generated merger and retro slots a run
// leaves behind, which are no task of the selected plan. Native admission must allow the
// dependent while both merges stand and hold it when one delivery goes away.
func TestABlockerIsMetByItsPlannedProtectedIntegrationsWhileItsIssueIsOpen(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer"},
		map[string]any{"id": "second", "role": "implementer"})
	team := uuid.NewString()
	reportTaskPull(t, rig, "first", team, worker, 70)
	reportTaskPull(t, rig, "second", team, worker, 71)
	for _, generated := range []string{
		"generated/merger/2/" + blocker + "/spec#first@1",
		"generated/merger/2/" + blocker + "/spec#second@1",
		"generated/retro/2/" + blocker + "/spec#first@1",
		"generated/retro/2/" + blocker + "/spec#second@1",
	} {
		seedExec(t, rig.database, "the generated slot "+generated, `
			insert into workflow_task_slots (issue_key, task_key, task_id, merges) values ($1, $2, $2, false)`,
			blocker, generated)
	}
	storeDeliveryHead(t, rig, blocker, 70, "main", "merged")
	storeDeliveryHead(t, rig, blocker, 71, "main", "merged")
	storeDeliveryHead(t, rig, blocker, 72, "integration", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)

	dependent := newRule7Issue(t, rig, "Dependent of the delivered blocker")
	writeRule7Issue(t, rig, dependent, map[string]any{"status": "todo", "labels": []string{"legion"}})
	writeRule7Issue(t, rig, dependent, map[string]any{"blocked_by": []string{blocker}})

	requireEligibility := func(what string, eligible bool, unmet []string) {
		t.Helper()
		requireListedEligibility(t, rig.handler, what, dependent, eligible, unmet)
	}
	requireDeliveryCounts(t, rig.database, "with both planned merges on main and an intermediate merge beside them", blocker, 2, 2, 0)
	requireEligibility("with both planned merges on main and "+blocker+" still open", true, []string{})

	setDeliveryHeadState(t, rig.database, 71, "main", "open")
	requireDeliveryCounts(t, rig.database, "with the second integration open again", blocker, 2, 1, 1)
	requireEligibility("with the second planned merge open again", false, []string{blocker})

	setDeliveryHeadState(t, rig.database, 71, "main", "merged")
	requireEligibility("with the second planned merge landed again", true, []string{})
}

// R51: an intermediate merge is not delivery. A blocker whose one planned merge merged into a base
// that is not its repository's protected base has delivered nothing: Dispatch finalizes that merge
// as unprotected, so the planned merge stays owed and the waiter waits.
func TestAnIntermediateMergeSuppliesNoDelivery(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	reportTaskPull(t, rig, "work", uuid.NewString(), worker, 80)
	storeDeliveryHead(t, rig, blocker, 80, "integration", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)

	requireDeliveryCounts(t, rig.database, "with its one planned merge on an intermediate base", blocker, 1, 0, 1)
	requireListedEligibility(t, rig.handler, "with "+blocker+" merged into an intermediate base", dependent, false, []string{blocker})
}

// A child cancelled without delivery supplies none: its planned merge never landed, so its blocker
// stands until the child is done. An open pull request is no delivery either (R51), which is the
// same row in another state.
func TestACancelledChildSuppliesNoDelivery(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	reportTaskPull(t, rig, "work", uuid.NewString(), worker, 81)
	storeDeliveryHead(t, rig, blocker, 81, "main", "open")
	dependent := newDeliveryWaiter(t, rig, blocker)
	requireListedEligibility(t, rig.handler, "with the child's pull request still open", dependent, false, []string{blocker})

	setDeliveryHeadState(t, rig.database, 81, "main", "closed")
	seedExec(t, rig.database, "cancel "+blocker+" short of done", `update issues set closed_at = now() where key = $1`, blocker)
	requireDeliveryCounts(t, rig.database, "with the cancelled child's pull request closed unmerged", blocker, 1, 0, 1)
	requireListedEligibility(t, rig.handler, "with "+blocker+" cancelled and its pull request closed unmerged", dependent, false, []string{blocker})

	seedExec(t, rig.database, "mark "+blocker+" done", `update issues set status = 'done' where key = $1`, blocker)
	requireListedEligibility(t, rig.handler, "with "+blocker+" done", dependent, true, []string{})
}

// A delegated result waits for the actual child close: where the blocker is the dependent's own
// child, its protected merges do not meet the wait, and only its done does.
//
// No sequence of writes reaches that shape through the API. Dispatch refuses a blocked_by link
// that makes a parent wait on its descendant (TestIssueBlockedByRefusesDependencyCycles), and it
// refuses the reparent in the other order too, which this test measures: the walk of
// assertParentLeavesNoDependencyCycle reaches the child's start from the parent's start through
// the parent's own blocked_by link. So the state is written into the store here, and the rule's
// delegated branch is proven against a row the API will not produce.
func TestADelegatedResultWaitsForTheChildClose(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer"},
		map[string]any{"id": "second", "role": "implementer"})
	team := uuid.NewString()
	reportTaskPull(t, rig, "first", team, worker, 90)
	reportTaskPull(t, rig, "second", team, worker, 91)
	storeDeliveryHead(t, rig, blocker, 90, "main", "merged")
	storeDeliveryHead(t, rig, blocker, 91, "main", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)
	requireListedEligibility(t, rig.handler, "with "+blocker+" delivered and not yet a child", dependent, true, []string{})

	refusedParent := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+blocker, map[string]any{"parent": dependent}, "alice")
	if code, text := refusalOf(t, refusedParent); refusedParent.Code != http.StatusConflict || code != "ISSUE_CYCLE" {
		t.Fatalf("the reparent of %s under %s, which waits on it: status=%d code=%s error=%q, want 409 ISSUE_CYCLE",
			blocker, dependent, refusedParent.Code, code, text)
	}
	seedExec(t, rig.database, "delegate "+blocker+" to "+dependent, `update issues set parent_key = $2 where key = $1`, blocker, dependent)
	requireDeliveryCounts(t, rig.database, "with both planned merges on the protected base", blocker, 2, 2, 0)
	requireListedEligibility(t, rig.handler, "with "+blocker+" delegated to "+dependent, dependent, false, []string{blocker})

	seedExec(t, rig.database, "mark "+blocker+" done", `update issues set status = 'done' where key = $1`, blocker)
	requireListedEligibility(t, rig.handler, "with the delegated child done", dependent, true, []string{})
}

// R22: a manual close creates neither delivery nor a pass, and R40 ends a wait on an issue that
// merges nothing only at verified close. A blocker with no pull request at all closes to done
// through Dispatch's own close, which runs no Verification check where there is no merged pull
// request ("An issue with no merged pull request or no Verification document closes as before",
// api/close_checks.go:29) and records that close ordinary, so nothing of it is verified and its
// waiter must stay ineligible.
func TestABlockerDoneWithNoMergeAndNoVerifiedCloseStillBlocks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	enablePlannedBlockerDelivery(t, database)
	blocker, dependent := createBlockerAndWaiter(t, handler)
	setBlockerLinks(t, handler, dependent, blocker)
	writeMergeWindowRepository(t, database, "main")
	requireListedEligibility(t, handler, "with "+blocker+" open and merging nothing", dependent, false, []string{blocker})

	closeTestIssue(t, handler, blocker)
	integrations, qualified, owed := protectedDeliveryCounts(t, database, blocker)
	t.Logf("with no pull request and a close that checked nothing: %s reads integrations=%d qualified=%d owed=%d",
		blocker, integrations, qualified, owed)
	requireListedEligibility(t, handler, "with "+blocker+" done by a close that verified nothing", dependent, false, []string{blocker})
}

// R40 ends a wait on an issue that merges nothing at its verified close, and the close that counts
// is the one at the issue's current close sequence: a reopen puts the issue back to work and no
// earlier close ends the next wait, which the next close Dispatch records does.
func TestAVerifiedCloseMeetsAWaiterUntilTheIssueReopens(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	enablePlannedBlockerDelivery(t, database)
	blocker, dependent := createBlockerAndWaiter(t, handler)
	setBlockerLinks(t, handler, dependent, blocker)
	writeMergeWindowRepository(t, database, "main")

	closeTestIssue(t, handler, blocker)
	recordCloseDisposition(t, database, blocker, "verified")
	requireListedEligibility(t, handler, "with the close of "+blocker+" recorded verified", dependent, true, []string{})

	reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+blocker,
		map[string]any{"status": "in_progress"}, "alice")
	if reopened.Code != http.StatusOK {
		t.Fatalf("reopen %s after its verified close: status=%d body=%s", blocker, reopened.Code, reopened.Body.String())
	}
	requireListedEligibility(t, handler, "with "+blocker+" reopened after its verified close", dependent, false, []string{blocker})

	closeTestIssue(t, handler, blocker)
	requireListedEligibility(t, handler, "with the second close of "+blocker+" recorded ordinary", dependent, false, []string{blocker})
}

// R22: cancellation creates neither delivery nor a pass, so a blocker whose close Dispatch
// recorded cancelled meets no waiter, however its issue reads.
func TestACloseRecordedCancelledMeetsNoWaiter(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	enablePlannedBlockerDelivery(t, database)
	blocker, dependent := createBlockerAndWaiter(t, handler)
	setBlockerLinks(t, handler, dependent, blocker)
	writeMergeWindowRepository(t, database, "main")

	closeTestIssue(t, handler, blocker)
	recordCloseDisposition(t, database, blocker, "cancelled")
	requireListedEligibility(t, handler, "with the close of "+blocker+" recorded cancelled", dependent, false, []string{blocker})
}

// R40 ends a whole-issue wait only after **all** planned merges reach their protected bases. A
// plan of two separately merging tasks, one merged into the protected base and the other active
// with no pull request of its own yet, still owes a planned merge, so its waiter must stay
// ineligible.
func TestAPlannedMergeWithNoPullRequestYetKeepsTheWait(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer"},
		map[string]any{"id": "second", "role": "implementer"})
	team := uuid.NewString()
	reportTaskPull(t, rig, "first", team, worker, 73)
	rig.take(t, "second", team)
	storeDeliveryHead(t, rig, blocker, 73, "main", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)

	requireDeliveryCounts(t, rig.database, "with one planned merge landed and the other still to open its pull request", blocker, 2, 1, 1)
	requireListedEligibility(t, rig.handler, "with the second planned merge still to open its pull request", dependent, false, []string{blocker})
}

// R40, AdmissionFlow's case, and the open-issue release on the combined tree: once the plan's
// generation 2 is selected only its first task merges separately, though the second task's attempt
// was taken under generation 1, whose task merged. The first task's pull request merged into main,
// the second's is open against main and bound to a slot that no longer merges, and an intermediate
// merge stands beside them. The plan's one planned merge has landed, so the waiter is eligible
// while the blocker's issue is open, and the finalization that delivered it wakes the waiter.
func TestAPlanThatStopsMergingATaskReleasesItsWaiterOnTheMergeItKeeps(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer", "merges": true},
		map[string]any{"id": "second", "role": "implementer", "merges": true})
	team := uuid.NewString()
	reportTaskPull(t, rig, "first", team, worker, 1)
	reportTaskPull(t, rig, "second", team, worker, 2)
	wantStatus(t, "select the plan's generation 2", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{
			{"id": "first", "role": "implementer", "merges": true},
			{"id": "second", "role": "implementer", "merges": false},
		},
	}), http.StatusOK)
	requireSlotMerges(t, rig.database, blocker, map[string]bool{"first": true, "second": false})
	var attemptMerges *bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select (a.task->>'merges')::boolean from workflow_task_slots s
		join workflow_task_attempts a on a.issue_key = s.issue_key and a.id = s.attempt
		where s.issue_key = $1 and s.task_id = 'second'`, blocker).Scan(&attemptMerges); err != nil {
		t.Fatalf("read the task the second slot's attempt was taken under: %v", err)
	}
	if attemptMerges == nil || !*attemptMerges {
		t.Fatalf("the second slot's attempt was taken under a task with merges %v, want true", attemptMerges)
	}
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)
	client := runTaskDependencyOutbox(t, rig.routeTour)

	storeDeliveryHead(t, rig, blocker, 2, "main", "open")
	storeDeliveryHead(t, rig, blocker, 3, "integration", "merged")
	requireListedEligibility(t, rig.handler, "with the plan's one planned merge not yet landed", dependent, false, []string{blocker})
	before := eventHead(t, rig.database)
	storeDeliveryHead(t, rig, blocker, 1, "main", "merged")
	requireEligibilityNotice(t, rig, dependent, before)

	requireDeliveryCounts(t, rig.database, "with generation 2's one planned merge on main", blocker, 1, 1, 0)
	requireListedEligibility(t, rig.handler, "with the plan's one planned merge on main and "+blocker+" still open", dependent, true, []string{})
	var finalized int64
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select id from events where issue_key = $1 and type = 'pull_request.finalized'
		  and payload @> '{"number": 1, "protected": true}'`, blocker).Scan(&finalized); err != nil {
		t.Fatalf("read the protected finalization of %s#1: %v", protectedDeliveryRepo, err)
	}
	assertTaskDependencyReceipts(t, rig.routeTour, client.JS(), finalized, map[string]string{dependent: legionProjectOf(dependent)})
}

// R40: a missing planned delivery holds the waiter, and a merge no merging task of the selected
// plan owns cannot fill it. A plan of two merging tasks, the first merged into main and the second
// with no pull request yet, still owes the second, though a task of the plan that does not merge
// merged its own pull request into main beside it.
func TestAMergeNoPlannedTaskOwnsDoesNotStandInForAPlannedOne(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer", "merges": true},
		map[string]any{"id": "second", "role": "implementer", "merges": true},
		map[string]any{"id": "notes", "role": "implementer", "merges": false})
	team := uuid.NewString()
	reportTaskPull(t, rig, "first", team, worker, 1)
	rig.take(t, "second", team)
	reportTaskPull(t, rig, "notes", team, worker, 3)
	requireSlotMerges(t, rig.database, blocker, map[string]bool{"first": true, "second": true, "notes": false})
	storeDeliveryHead(t, rig, blocker, 1, "main", "merged")
	storeDeliveryHead(t, rig, blocker, 3, "main", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)

	requireDeliveryCounts(t, rig.database, "with the first planned merge and a merge of a task that does not merge on main", blocker, 2, 1, 1)
	requireListedEligibility(t, rig.handler, "with the second planned merge not yet open", dependent, false, []string{blocker})
}

// R51: a pull request attributed to the issue and bound to no task has unresolved ownership. While
// it is open it holds the wait, even beside a plan whose every planned merge landed.
func TestAnOpenPullRequestBoundToNoTaskHoldsADeliveredPlan(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	reportTaskPull(t, rig, "work", uuid.NewString(), worker, 1)
	storeDeliveryHead(t, rig, blocker, 1, "main", "merged")
	storeDeliveryHead(t, rig, blocker, 5, "main", "open")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)

	requireDeliveryCounts(t, rig.database, "with the planned merge on main and an unbound pull request open", blocker, 1, 1, 1)
	requireListedEligibility(t, rig.handler, "with an unbound pull request of "+blocker+" open", dependent, false, []string{blocker})
}

// R51: a merged pull request attributed to the issue and bound to no task fills no planned merge,
// so a planned merge whose task has no merge of its own still holds the waiter.
func TestAMergeBoundToNoTaskFillsNoPlannedMerge(t *testing.T) {
	rig, _ := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	rig.take(t, "work", uuid.NewString())
	storeDeliveryHead(t, rig, blocker, 6, "main", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)

	requireDeliveryCounts(t, rig.database, "with an unbound merge on main and the planned merge not landed", blocker, 1, 0, 1)
	requireListedEligibility(t, rig.handler, "with only an unbound merge of "+blocker+" on main", dependent, false, []string{blocker})
}

// A pull request bound to another issue's task is proved unrelated to this one, so it does not
// hold a wait that this issue's planned merges have otherwise met, though an older attribution
// still credits it here. The binding moves the attribution in the same write (task binding is the
// strongest attribution source), so the stale credit is written into the store here.
func TestAPullRequestBoundToAnotherIssueDoesNotHoldADeliveredPlan(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	reportTaskPull(t, rig, "work", uuid.NewString(), worker, 1)
	storeDeliveryHead(t, rig, blocker, 1, "main", "merged")
	storeDeliveryHead(t, rig, blocker, 4, "main", "open")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)
	requireListedEligibility(t, rig.handler, "with "+blocker+"'s pull request #4 open and bound to no task", dependent, false, []string{blocker})

	other := newRule7Issue(t, rig, "The issue whose task owns pull request #4")
	seedExec(t, rig.database, "bind #4 to "+other+"'s task", `
		insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ($1, 4, $2, 'default/elsewhere')`,
		protectedDeliveryRepo, other)
	requireDeliveryCounts(t, rig.database, "with #4 bound to "+other, blocker, 1, 1, 0)
	requireListedEligibility(t, rig.handler, "with "+blocker+"'s planned merge on main and #4 proved "+other+"'s", dependent, true, []string{})
}

// Before the cutover a close carries no disposition, and done meets its waiter as it always did:
// the legacy condition holds for a close from before Dispatch recorded the mark, where a close it
// recorded ordinary does not meet.
func TestALegacyCloseWithNoMarkStillMeetsItsWaiter(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	blocker, dependent := createBlockerAndWaiter(t, handler)
	setBlockerLinks(t, handler, dependent, blocker)
	closeTestIssue(t, handler, blocker)
	requireListedEligibility(t, handler, "before cutover, done is enough", dependent, true, []string{})
	enablePlannedBlockerDelivery(t, database)
	requireListedEligibility(t, handler, "with "+blocker+"'s close recorded ordinary", dependent, false, []string{blocker})

	seedExec(t, database, "the close of "+blocker+" as a release before the mark wrote it", `
		update events set payload = payload - 'close' where issue_key = $1 and type = 'issue.closed'`, blocker)
	requireListedEligibility(t, handler, "with "+blocker+" done by a close that carries no mark", dependent, true, []string{})
}

// countPlanTaskSlotsUnstamped answers how many live slots of the issue's plan tasks carry merges
// null, and how many plan-task slots it has: a plan task's slot is the one whose task_id is the
// task's id, never its key, which the generated merger and retro slots and the custody slot carry.
func countPlanTaskSlotsUnstamped(t *testing.T, database *store.Store, issue string) (unstamped, planTasks int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where merges is null), count(*) from workflow_task_slots
		where issue_key = $1 and not cancelled and task_id <> task_key`, issue).Scan(&unstamped, &planTasks); err != nil {
		t.Fatalf("read the plan-task slots of %s: %v", issue, err)
	}
	return unstamped, planTasks
}

// A slot whose merges no plan write has stamped — one that stood before the column was added, on
// a database that ran the unreleased draft of 20261224235001 — may be a planned merge, so it holds
// the waiter beside a delivered planned merge, and the issue's next plan write stamps it through
// SyncTaskPlan, which releases the waiter.
func TestAnUnstampedPlanTaskHoldsItsWaiterUntilThePlanIsWrittenAgain(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	tasks := []map[string]any{
		{"id": "first", "role": "implementer", "merges": true},
		{"id": "notes", "role": "implementer", "merges": false},
	}
	rig.setPlan(t, tasks...)
	team := uuid.NewString()
	reportTaskPull(t, rig, "first", team, worker, 1)
	rig.take(t, "notes", team)
	storeDeliveryHead(t, rig, blocker, 1, "main", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)
	requireListedEligibility(t, rig.handler, "with the planned merge on main and every slot stamped", dependent, true, []string{})

	seedExec(t, rig.database, "unstamp the notes slot as the draft migration left it", `
		update workflow_task_slots set merges = null where issue_key = $1 and task_id = 'notes'`, blocker)
	requireDeliveryCounts(t, rig.database, "with the notes slot unstamped", blocker, 1, 1, 1)
	requireListedEligibility(t, rig.handler, "with the notes slot unstamped", dependent, false, []string{blocker})

	before := eventHead(t, rig.database)
	wantStatus(t, "write the plan again", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": tasks,
	}), http.StatusOK)
	requireEligibilityNotice(t, rig, dependent, before)
	requireSlotMerges(t, rig.database, blocker, map[string]bool{"first": true, "notes": false})
	requireDeliveryCounts(t, rig.database, "with the plan written again", blocker, 1, 1, 0)
	requireListedEligibility(t, rig.handler, "with the notes slot stamped by the plan write", dependent, true, []string{})
}

func requireEligibilityNotice(t *testing.T, rig taskWorkflowRig, dependent string, after int64) {
	t.Helper()
	id := dependencyEventAfter(t, rig.routeTour, dependent, model.IssueEligibilityChangedEventType, after)
	var correct bool
	err := rig.database.Pool.QueryRow(t.Context(), `
		select not notify and payload @> jsonb_build_object('key', $2::text, 'eligible', true)
		       and payload->'unmet_blockers' = '[]'::jsonb
		from events where id = $1`, id, dependent).Scan(&correct)
	if err != nil || !correct {
		t.Fatalf("eligibility notice on %s: correct=%t err=%v", dependent, correct, err)
	}
}

// The merger and retro slots the engine generates, and the plan's custody slot, are no plan task,
// so an unstamped one holds nothing: a delivered plan releases its waiter whatever their stamp.
func TestAnUnstampedGeneratedSlotHoldsNothing(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	reportTaskPull(t, rig, "work", uuid.NewString(), worker, 1)
	storeDeliveryHead(t, rig, blocker, 1, "main", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)

	var generated int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		with unstamped as (
			update workflow_task_slots set merges = null where issue_key = $1 and task_id = task_key returning 1
		) select count(*) from unstamped`, blocker).Scan(&generated); err != nil {
		t.Fatalf("unstamp the generated slots of %s: %v", blocker, err)
	}
	if generated == 0 {
		t.Fatalf("%s has no generated slot to unstamp, so the case proves nothing", blocker)
	}
	requireDeliveryCounts(t, rig.database, fmt.Sprintf("with %d generated slots unstamped", generated), blocker, 1, 1, 0)
	requireListedEligibility(t, rig.handler, "with "+blocker+"'s generated slots unstamped", dependent, true, []string{})
}

// Production never holds an unstamped plan-task slot: every plan write stamps each slot of the
// selected plan's tasks, those it creates and those it rewrites.
func TestAPlanWriteStampsEveryPlanTaskSlot(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer"},
		map[string]any{"id": "second", "role": "implementer", "needs": []string{"first"}},
		map[string]any{"id": "notes", "role": "implementer", "merges": false})
	if unstamped, planTasks := countPlanTaskSlotsUnstamped(t, rig.database, blocker); unstamped != 0 || planTasks != 3 {
		t.Fatalf("after the first plan write %s has %d of %d plan-task slots unstamped, want 0 of 3", blocker, unstamped, planTasks)
	}
	wantStatus(t, "write a plan that adds a task", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{
			{"id": "first", "role": "implementer"},
			{"id": "second", "role": "implementer", "needs": []string{"first"}},
			{"id": "notes", "role": "implementer", "merges": false},
			{"id": "docs", "role": "implementer"},
		},
	}), http.StatusOK)
	if unstamped, planTasks := countPlanTaskSlotsUnstamped(t, rig.database, blocker); unstamped != 0 || planTasks != 4 {
		t.Fatalf("after the second plan write %s has %d of %d plan-task slots unstamped, want 0 of 4", blocker, unstamped, planTasks)
	}
}

// A planned merge is delivered only by its own issue's protected finalization of that exact merge,
// as the dependency reader takes it (workflowstore's protectedTaskFinalization): a finalization of
// the same repository and number that another issue owns delivers nothing, and neither does this
// issue's own finalization once the head's merge commit is not the one it finalized.
func TestAFinalizationOwnedElsewhereDoesNotDeliverAPlannedMerge(t *testing.T) {
	rig, worker := newDeliveryRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	reportTaskPull(t, rig, "work", uuid.NewString(), worker, 1)
	other := newRule7Issue(t, rig, "The issue an attribution credits with pull request #1")
	storeDeliveryHead(t, rig, other, 1, "main", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	dependent := newDeliveryWaiter(t, rig, blocker)
	var owners []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(issue_key order by issue_key), '{}') from events
		where type = 'pull_request.finalized' and payload @> '{"number": 1, "protected": true}'`).Scan(&owners); err != nil {
		t.Fatalf("read the finalizations of %s#1: %v", protectedDeliveryRepo, err)
	}
	if len(owners) != 1 || owners[0] != other {
		t.Fatalf("the protected finalizations of %s#1 are owned by %v, want %s alone", protectedDeliveryRepo, owners, other)
	}
	requireDeliveryCounts(t, rig.database, "with #1's protected finalization owned by "+other, blocker, 1, 0, 1)
	requireListedEligibility(t, rig.handler, "with #1's protected finalization owned by "+other, dependent, false, []string{blocker})

	storeDeliveryHead(t, rig, blocker, 1, "main", "merged")
	requireDeliveryCounts(t, rig.database, "with #1 credited to "+blocker+" and finalized there", blocker, 1, 1, 0)
	requireListedEligibility(t, rig.handler, "with "+blocker+"'s own protected finalization of #1", dependent, true, []string{})

	seedExec(t, rig.database, "move #1's merge commit off the one finalized", `
		update pull_request_heads set merge_commit_sha = $2 where repo = $1 and number = 1`,
		protectedDeliveryRepo, strings.Repeat("e", 40))
	requireDeliveryCounts(t, rig.database, "with #1's merge commit not the one finalized", blocker, 1, 0, 1)
	requireListedEligibility(t, rig.handler, "with #1's merge commit not the one finalized", dependent, false, []string{blocker})
}

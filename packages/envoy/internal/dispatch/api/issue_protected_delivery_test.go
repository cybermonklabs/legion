package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const protectedDeliveryRepo = "acme/widgets"

func writeMergeWindowRepository(t *testing.T, database *store.Store, defaultBranch string) {
	t.Helper()
	seedExec(t, database, "the merge window's read of "+protectedDeliveryRepo, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, $2, $3, '{}', now())`, protectedDeliveryRepo, defaultBranch, strings.Repeat("0", 40))
}

// writeDeliveryHead stores one pull request Dispatch attributes to issue, as a complete
// attribution read leaves it: its base branch, its state and, where it merged, the commit of its
// merge. A merged row with no merge commit is no merge (20261125125702_after_merge_states).
func writeDeliveryHead(t *testing.T, database *store.Store, issue string, number int, baseRef, state string) {
	t.Helper()
	merge := ""
	if state == "merged" {
		merge = fmt.Sprintf("%040d", 900000+number)
	}
	seedExec(t, database, fmt.Sprintf("the head of %s#%d", protectedDeliveryRepo, number), `
		insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_complete, merge_commit_sha, event_at)
		values ($1, $2, $3, 'legion/work', $4, $5, $6, true, $7, now())`,
		protectedDeliveryRepo, number, fmt.Sprintf("%040d", number), baseRef, state, issue, merge)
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

// requireListedEligibility reads the eligibility of dependent from the issue read and from its row
// of the project's issue list, which are two statements of the rule (store.IssueUnmetBlockersOf
// and api.pageBlockersOf).
func requireListedEligibility(t *testing.T, handler http.Handler, what, dependent string, eligible bool, unmet []string) {
	t.Helper()
	for read, got := range map[string]model.IssueEligibility{
		"the read":             readTestIssue(t, handler, dependent).IssueEligibility,
		"the issue list's row": listedIssue(t, handler, "/api/v1/issues?project="+legionProjectOf(dependent), dependent).IssueEligibility,
	} {
		if got.Eligible == nil || *got.Eligible != eligible || got.UnmetBlockers == nil || !slices.Equal(got.UnmetBlockers, unmet) {
			t.Errorf("%s, %s of %s says eligible %v and unmet_blockers %#v, want %t and %#v",
				what, read, dependent, got.Eligible, got.UnmetBlockers, eligible, unmet)
		}
	}
}

// R40: a whole-issue wait ends after all planned merges reach their protected bases, with the
// blocker's issue still open. The blocker here is AdmissionFlow's shape: a plan of two tasks that
// both merge separately, each with its pull request merged into the repository's protected base,
// an attributed intermediate merge beside them, and the generated merger and retro slots a run
// leaves behind, which are no task of the selected plan. The dependent's read, its row of the
// issue list, its row of a priority's list and the workflow read's admission must all say it is
// eligible, and the wait must come back when a qualifying integration goes away.
func TestABlockerIsMetByItsPlannedProtectedIntegrationsWhileItsIssueIsOpen(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer"},
		map[string]any{"id": "second", "role": "implementer"})
	team := uuid.NewString()
	rig.take(t, "first", team)
	rig.take(t, "second", team)
	for _, generated := range []struct{ key, id string }{
		{"generated/merger/2/" + blocker + "/spec#first@1", "merger"},
		{"generated/merger/2/" + blocker + "/spec#second@1", "merger"},
		{"generated/retro/2/" + blocker + "/spec#first@1", "retro"},
		{"generated/retro/2/" + blocker + "/spec#second@1", "retro"},
	} {
		seedExec(t, rig.database, "the generated slot "+generated.key, `
			insert into workflow_task_slots (issue_key, task_key, task_id) values ($1, $2, $3)`,
			blocker, generated.key, generated.id)
	}
	writeMergeWindowRepository(t, rig.database, "main")
	writeDeliveryHead(t, rig.database, blocker, 70, "main", "merged")
	writeDeliveryHead(t, rig.database, blocker, 71, "main", "merged")
	writeDeliveryHead(t, rig.database, blocker, 72, "integration", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)

	dependent := newRule7Issue(t, rig, "Dependent of the delivered blocker")
	writeRule7Issue(t, rig, dependent, map[string]any{"status": "todo", "labels": []string{"legion"}})
	writeRule7Issue(t, rig, dependent, map[string]any{"blocked_by": []string{blocker}})
	priority := createTestPriority(t, rig.handler, map[string]any{
		"id": "ship-the-dependent", "title": "Ship the dependent", "owner": "alice",
	}, "alice").ID
	writeRule7Issue(t, rig, dependent, map[string]any{"advances": []string{priority}})

	requireEligibility := func(what string, eligible bool, unmet []string) {
		t.Helper()
		requireListedEligibility(t, rig.handler, what, dependent, eligible, unmet)
		got := listedIssue(t, rig.handler, "/api/v1/issues?advances="+priority, dependent).IssueEligibility
		if got.Eligible == nil || *got.Eligible != eligible || !slices.Equal(got.UnmetBlockers, unmet) {
			t.Errorf("%s, the priority list's row of %s says eligible %v and unmet_blockers %#v, want %t and %#v",
				what, dependent, got.Eligible, got.UnmetBlockers, eligible, unmet)
		}
		admission := readRule7As(t, rig, dependent, "alice").Admission
		if admission == nil || admission.Eligible != eligible || !slices.Equal(admission.BlockedBy, unmet) {
			t.Errorf("%s, the workflow read's admission of %s is %+v, want eligible %t blocked by %#v",
				what, dependent, admission, eligible, unmet)
		}
	}
	requireDeliveryCounts(t, rig.database, "with both planned merges on main and an intermediate merge beside them", blocker, 2, 2, 0)
	requireEligibility("with both planned merges on main and "+blocker+" still open", true, []string{})

	setDeliveryHeadState(t, rig.database, 71, "main", "open")
	requireDeliveryCounts(t, rig.database, "with the second integration open again", blocker, 2, 1, 1)
	requireEligibility("with the second planned merge open again", false, []string{blocker})

	setDeliveryHeadState(t, rig.database, 71, "main", "merged")
	requireEligibility("with the second planned merge landed again", true, []string{})
}

// R51: an intermediate merge is not delivery. A blocker whose only attributed pull request merged
// into a base that is not its repository's protected base has delivered nothing, so it takes a
// verified close; the same pull request merged into the protected base meets it while it is open.
func TestAnIntermediateMergeSuppliesNoDelivery(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := createListedIssues(t, handler, "CORE", 2)
	blocker, dependent := keys[0], keys[1]
	setBlockerLinks(t, handler, dependent, blocker)
	writeMergeWindowRepository(t, database, "main")
	writeDeliveryHead(t, database, blocker, 80, "integration", "merged")
	seedExec(t, database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)

	requireDeliveryCounts(t, database, "with its one merge on an intermediate base", blocker, 0, 0, 0)
	requireListedEligibility(t, handler, "with "+blocker+" merged into an intermediate base", dependent, false, []string{blocker})

	setDeliveryHeadState(t, database, 80, "main", "merged")
	requireDeliveryCounts(t, database, "with that merge on the protected base", blocker, 1, 1, 0)
	requireListedEligibility(t, handler, "with "+blocker+" merged into its protected base", dependent, true, []string{})
}

// A child cancelled without delivery supplies none: its pull request never merged, so its blocker
// stands until the child is done. An open pull request is no delivery either (R51), which is the
// same row in another state.
func TestACancelledChildSuppliesNoDelivery(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := createListedIssues(t, handler, "CORE", 2)
	blocker, dependent := keys[0], keys[1]
	setBlockerLinks(t, handler, dependent, blocker)
	writeMergeWindowRepository(t, database, "main")
	writeDeliveryHead(t, database, blocker, 81, "main", "open")
	requireListedEligibility(t, handler, "with the child's pull request still open", dependent, false, []string{blocker})

	setDeliveryHeadState(t, database, 81, "main", "closed")
	seedExec(t, database, "cancel "+blocker+" short of done", `update issues set closed_at = now() where key = $1`, blocker)
	requireDeliveryCounts(t, database, "with the cancelled child's pull request closed unmerged", blocker, 1, 0, 0)
	requireListedEligibility(t, handler, "with "+blocker+" cancelled and its pull request closed unmerged", dependent, false, []string{blocker})

	seedExec(t, database, "mark "+blocker+" done", `update issues set status = 'done' where key = $1`, blocker)
	requireListedEligibility(t, handler, "with "+blocker+" done", dependent, true, []string{})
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
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := createListedIssues(t, handler, "CORE", 2)
	blocker, dependent := keys[0], keys[1]
	setBlockerLinks(t, handler, dependent, blocker)
	writeMergeWindowRepository(t, database, "main")
	writeDeliveryHead(t, database, blocker, 90, "main", "merged")
	writeDeliveryHead(t, database, blocker, 91, "main", "merged")
	seedExec(t, database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)
	requireListedEligibility(t, handler, "with "+blocker+" delivered and not yet a child", dependent, true, []string{})

	refusedParent := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+blocker, map[string]any{"parent": dependent}, "alice")
	if code, text := refusalOf(t, refusedParent); refusedParent.Code != http.StatusConflict || code != "ISSUE_CYCLE" {
		t.Fatalf("the reparent of %s under %s, which waits on it: status=%d code=%s error=%q, want 409 ISSUE_CYCLE",
			blocker, dependent, refusedParent.Code, code, text)
	}
	seedExec(t, database, "delegate "+blocker+" to "+dependent, `update issues set parent_key = $2 where key = $1`, blocker, dependent)
	requireDeliveryCounts(t, database, "with both merges on the protected base", blocker, 2, 2, 0)
	requireListedEligibility(t, handler, "with "+blocker+" delegated to "+dependent, dependent, false, []string{blocker})

	seedExec(t, database, "mark "+blocker+" done", `update issues set status = 'done' where key = $1`, blocker)
	requireListedEligibility(t, handler, "with the delegated child done", dependent, true, []string{})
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
	keys := createListedIssues(t, handler, "CORE", 2)
	blocker, dependent := keys[0], keys[1]
	setBlockerLinks(t, handler, dependent, blocker)
	writeMergeWindowRepository(t, database, "main")
	requireListedEligibility(t, handler, "with "+blocker+" open and merging nothing", dependent, false, []string{blocker})

	closeTestIssue(t, handler, blocker)
	recordCloseDisposition(t, database, blocker, "ordinary")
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
	keys := createListedIssues(t, handler, "CORE", 2)
	blocker, dependent := keys[0], keys[1]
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
	recordCloseDisposition(t, database, blocker, "ordinary")
	requireListedEligibility(t, handler, "with the second close of "+blocker+" recorded ordinary", dependent, false, []string{blocker})
}

// R22: cancellation creates neither delivery nor a pass, so a blocker whose close Dispatch
// recorded cancelled meets no waiter, however its issue reads.
func TestACloseRecordedCancelledMeetsNoWaiter(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	keys := createListedIssues(t, handler, "CORE", 2)
	blocker, dependent := keys[0], keys[1]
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
	rig := newTaskWorkflowRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer"},
		map[string]any{"id": "second", "role": "implementer"})
	team := uuid.NewString()
	rig.take(t, "first", team)
	rig.take(t, "second", team)
	writeMergeWindowRepository(t, rig.database, "main")
	writeDeliveryHead(t, rig.database, blocker, 73, "main", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)

	dependent := newRule7Issue(t, rig, "Dependent of the half-delivered blocker")
	writeRule7Issue(t, rig, dependent, map[string]any{"status": "todo", "labels": []string{"legion"}})
	writeRule7Issue(t, rig, dependent, map[string]any{"blocked_by": []string{blocker}})
	integrations, qualified, owed := protectedDeliveryCounts(t, rig.database, blocker)
	t.Logf("with one planned merge landed and the other still to open its pull request: %s reads integrations=%d qualified=%d owed=%d",
		blocker, integrations, qualified, owed)
	requireListedEligibility(t, rig.handler, "with the second planned merge still to open its pull request", dependent, false, []string{blocker})
}

// requireSlotMerges reads the merge obligation the selected plan stamped on each live slot of the
// issue, so a case fails here, not at its verdict, when its plan is not the one it claims.
func requireSlotMerges(t *testing.T, database *store.Store, issue string, want map[string]bool) {
	t.Helper()
	got := map[string]bool{}
	rows, err := database.Pool.Query(t.Context(), `
		select task_id, merges from workflow_task_slots where issue_key = $1 and not cancelled`, issue)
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

// R40: the wait ends once all of the planned merges are on the protected base. A merge that no
// merging task of the selected plan owns is no planned merge, so it cannot stand in for one: a
// plan of two merging tasks, the first merged into main, the second with no pull request yet,
// still owes the second, whatever else of the issue merged into main beside it.
func TestAMergeNoPlannedTaskOwnsDoesNotStandInForAPlannedOne(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer"},
		map[string]any{"id": "second", "role": "implementer"})
	team := uuid.NewString()
	rig.take(t, "first", team)
	rig.take(t, "second", team)
	requireSlotMerges(t, rig.database, blocker, map[string]bool{"first": true, "second": true})
	writeMergeWindowRepository(t, rig.database, "main")
	writeDeliveryHead(t, rig.database, blocker, 1, "main", "merged")
	writeDeliveryHead(t, rig.database, blocker, 3, "main", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)

	dependent := newRule7Issue(t, rig, "Dependent of the blocker whose second planned merge is not open")
	writeRule7Issue(t, rig, dependent, map[string]any{"status": "todo", "labels": []string{"legion"}})
	writeRule7Issue(t, rig, dependent, map[string]any{"blocked_by": []string{blocker}})
	integrations, qualified, owed := protectedDeliveryCounts(t, rig.database, blocker)
	t.Logf("with the first planned merge and a merge no planned task owns on main, and the second planned merge not open: %s reads integrations=%d qualified=%d owed=%d",
		blocker, integrations, qualified, owed)
	requireListedEligibility(t, rig.handler, "with the second planned merge not yet open", dependent, false, []string{blocker})
}

// R40, AdmissionFlow's case: once the plan's generation 2 is selected, only its first task merges
// separately. That task's pull request merged into main, the second task's is open against main,
// and an intermediate merge stands beside them. The plan's one planned merge has landed, so the
// waiter is eligible while the blocker's issue is open.
func TestAPlanThatStopsMergingATaskReleasesItsWaiterOnTheMergeItKeeps(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	blocker := rig.issue.Key
	rig.setPlan(t,
		map[string]any{"id": "first", "role": "implementer"},
		map[string]any{"id": "second", "role": "implementer"})
	team := uuid.NewString()
	rig.take(t, "first", team)
	rig.take(t, "second", team)
	wantStatus(t, "select the plan's generation 2", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{
			{"id": "first", "role": "implementer"},
			{"id": "second", "role": "implementer", "merges": false},
		},
	}), http.StatusOK)
	requireSlotMerges(t, rig.database, blocker, map[string]bool{"first": true, "second": false})
	writeMergeWindowRepository(t, rig.database, "main")
	writeDeliveryHead(t, rig.database, blocker, 1, "main", "merged")
	writeDeliveryHead(t, rig.database, blocker, 2, "main", "open")
	writeDeliveryHead(t, rig.database, blocker, 3, "integration", "merged")
	seedExec(t, rig.database, "leave "+blocker+" open", `update issues set status = 'in_progress' where key = $1`, blocker)

	dependent := newRule7Issue(t, rig, "Dependent of the blocker whose plan merges one task")
	writeRule7Issue(t, rig, dependent, map[string]any{"status": "todo", "labels": []string{"legion"}})
	writeRule7Issue(t, rig, dependent, map[string]any{"blocked_by": []string{blocker}})
	integrations, qualified, owed := protectedDeliveryCounts(t, rig.database, blocker)
	t.Logf("with generation 2 merging only its first task, that merge on main, the second task's pull request open and an intermediate merge: %s reads integrations=%d qualified=%d owed=%d",
		blocker, integrations, qualified, owed)
	requireListedEligibility(t, rig.handler, "with the plan's one planned merge on main", dependent, true, []string{})
}

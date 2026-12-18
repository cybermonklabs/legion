package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each door that writes done, one case for each row of the plan's table of doors (D16), by the
// names there: an issue whose pull request merged closes only by its checks or by a person. Door 7,
// the owning architect's done on a child, is Dispatch's: it refuses that write (R35). Door 9,
// admission's release of an unslotted root, is admission's (internal/admit), and doors 11 and 12
// write nothing new.
func TestEachDoorToDone(t *testing.T) {
	t.Parallel()
	for _, door := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"1/TestAMergeInMergingDoesNotCloseWhileACheckHasNoPass", TestAMergeInMergingDoesNotCloseWhileACheckHasNoPass},
		{"2/TestAMergeInRetroWaitsWhenTheIssueReachesMerging", TestAMergeInRetroWaitsWhenTheIssueReachesMerging},
		{"3/the last child leaves, and the root closes", TestTheLastChildsLeaveQueuesARead},
		{"4/TestARestartBetweenTheMergeAndTheFirstReadLosesNothing", TestARestartBetweenTheMergeAndTheFirstReadLosesNothing},
		{"4/TestTheFirstBootMovesAMergedIssueInMergingIntoVerifying", TestTheFirstBootMovesAMergedIssueInMergingIntoVerifying},
		{"5/TestAMergeInAParkedTreeWaitsForItsChecks", TestAMergeInAParkedTreeWaitsForItsChecks},
		{"5/TestAMemberOfAClosedTreeClosesOnItsChecks", TestAMemberOfAClosedTreeClosesOnItsChecks},
		{"6/TestAPersonsDoneClosesAndSaysWhatWaited", TestAPersonsDoneClosesAndSaysWhatWaited},
		{"8/TestCloseRootRefusesARootWhosePullRequestMerged", TestCloseRootRefusesARootWhosePullRequestMerged},
		{"10/TestTheStatusRepairWritesTestingForVerifying", TestTheStatusRepairWritesTestingForVerifying},
	} {
		t.Run(door.name, door.run)
	}
}

// A restart between the merge and the first read loses nothing: the boot keeps the read the merge
// queued and queues no second one, the issue stays in verifying, and the read closes it when it
// comes.
func TestARestartBetweenTheMergeAndTheFirstReadLosesNothing(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.fact(intake.DaemonBooted{Boot: 2})
	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.rows(waitRoot, "close_read"); got != 1 {
		t.Fatalf("close_read rows after the boot = %d, want the one the merge queued", got)
	}
	if got := rig.statusWrites(waitRoot, "done"); got != 0 {
		t.Fatalf("done status writes after the boot = %d, want none", got)
	}
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

// A merge in a tree a person parked stands its member in verifying: the member has not closed, so
// nobody is told child-closed, and its checks are read as in a running tree.
func TestAMergeInAParkedTreeWaitsForItsChecks(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U"})
	if !rig.issue(waitRoot).Left() {
		t.Fatalf("the parked root has not left the workflow")
	}
	rig.mergeChild()
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := noticesOfKind(t, rig.pool, waitChild, "child-closed"); len(got) != 0 {
		t.Fatalf("child-closed notices = %+v, want none: the member waits for its checks", got)
	}
	if got := rig.rows(waitChild, "close_read"); got != 1 {
		t.Fatalf("close_read rows of the member = %d, want one", got)
	}
}

// A person's done closes an issue that waits in verifying, as a person's close does. The close's
// one message names what waited, each open defect is marked closed by the person, and an open
// production check goes on as for any closed issue.
func TestAPersonsDoneClosesAndSaysWhatWaited(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, "")
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	defect := rig.seedDefect(waitRoot, "the retro found the cache key unchecked")

	rig.fact(intake.DispatchIssue{Key: waitRoot, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
	// The record's status is admission's to write (its recordObservation), which this rig stubs.
	if got := issueAt(t, rig.pool, waitRoot); got != phase.Done {
		t.Fatalf("%s stands at %s after a person's done, want done", waitRoot, got)
	}
	messages := messageBodies(t, rig.pool)
	if len(messages) != 1 || !strings.Contains(messages[0], "c-after") || !strings.Contains(messages[0], "production check") {
		t.Fatalf("messages = %q, want one naming the check and the production check the close waited for", messages)
	}
	var reason string
	if err := rig.pool.QueryRow(t.Context(), "select withdraw_reason from defects where id = $1", defect).Scan(&reason); err != nil || reason != "closed_by_person" {
		t.Fatalf("the defect's withdrawal = %q, %v; want closed_by_person", reason, err)
	}
	if check := productionCheck(t, rig.pool, waitRoot); check == nil || !check.Open() {
		t.Fatalf("the production check = %+v, want it open still", check)
	}
	if rig.issue(waitRoot).ClosedOnChecksAt != nil {
		t.Fatalf("a person's close is marked as a close on the checks")
	}
}

// A person's done on a merged child that waits in verifying suspends the child's pod once. Where
// its production check closed there, that close deleted nothing of the pod, and no check runs on
// after the leave, so the leave queues the one IssueSuspend. Where the check is still open, the
// leave queues none, and the check's close after it queues the one.
func TestAPersonsDoneOnAMergedChildSuspendsItsPodOnce(t *testing.T) {
	t.Parallel()
	personsDone := func(rig *waitRig) {
		rig.t.Helper()
		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V"})
		if got := issueAt(rig.t, rig.pool, waitChild); got != phase.Done {
			rig.t.Fatalf("%s stands at %s after a person's done, want done", waitChild, got)
		}
	}
	merged := func(t *testing.T) *waitRig {
		t.Helper()
		rig := newWaitRig(t, claim.RoleTester)
		rig.seedRoot(phase.Implementing, "in_progress")
		rig.seedChild(waitChild, phase.Merging, "retro")
		rig.mergeChild()
		rig.read(waitChild, answerOf(waitChild, nil, noResult("c-after", waitChildMerge)))
		return rig
	}
	t.Run("its check closed in verifying", func(t *testing.T) {
		rig := merged(t)
		rig.report(waitChild, 1, "pass", "the check passed in production", nil)
		if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
			t.Fatalf("suspensions at the check's close in verifying = %+v, want none", got)
		}
		personsDone(rig)
		if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
			t.Fatalf("suspensions after the person's done = %+v, want one", got)
		}
	})
	t.Run("its check still open", func(t *testing.T) {
		rig := merged(t)
		personsDone(rig)
		if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 0 {
			t.Fatalf("suspensions after the person's done = %+v, want none while the check runs", got)
		}
		rig.report(waitChild, 1, "pass", "the check passed in production", nil)
		if got := issueSuspensions(t, rig.pool, waitChild); len(got) != 1 {
			t.Fatalf("suspensions after the check's close = %+v, want one", got)
		}
	})
}

// The merge GitHub reports for an issue's current pull request is the issue's newest merge: every
// clear deletes the rows of the generation it leaves, so only the current generation's pull request
// has a row to merge. Its snapshot replaces one of an earlier merge even where the report names no
// merged_at. Refused there by the rule that an unknown time never replaces a known one, and the
// refusal ignored, the issue kept the earlier merge's snapshot and its close judged the checks at
// the earlier merge commit.
func TestTheCurrentPullRequestsMergeReplacesAnEarlierSnapshotWithNoMergedAt(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, waitRoot, record.Merge{Number: 41, Head: headTwo, SHA: waitLaterMerge,
			Base: "main", Repo: waitRepo, MergedAt: waitMergedAt.Add(-24 * time.Hour)})
		return err
	})
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, HeadSHA: headOne})
	if merge := rig.issue(waitRoot).Merge; merge.Number != waitRootNumber || merge.SHA != waitRootMerge {
		t.Fatalf("the root's merge snapshot after its pull request merged = %+v, want #%d at %s: the current pull request's merge is the newest",
			merge, waitRootNumber, waitRootMerge)
	}
	rig.stands(waitRoot, phase.Verifying, "testing")
}

// close_root refuses a root whose pull request merged, CLOSE_AFTER_MERGE: such a root closes by
// its checks or a person. Here its next change waits at admitted: the change is of the root's own
// generation (record.OnNextChange), which is what makes its merge this generation's. A root re-run
// after an earlier merge holds the same snapshot and no such change, and closes
// (TestCloseRootReadsThisGenerationsMergeAndAChildInVerifying).
func TestCloseRootRefusesARootWhosePullRequestMerged(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Admitted, "todo")
	if _, err := rig.pool.Exec(t.Context(), `update issues set next_change = generation, next_changes = 1 where key = $1`, waitRoot); err != nil {
		t.Fatalf("open %s's next change: %v", waitRoot, err)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, waitRoot, record.Merge{Number: waitRootNumber, Head: headOne, SHA: waitRootMerge,
			Base: "main", Repo: waitRepo, MergedAt: waitMergedAt})
		return err
	})
	result := rig.fact(intake.CloseRoot{Issue: waitRoot, Reason: "moot", Generation: waitGeneration})
	if code := refusalCode(result); code != "CLOSE_AFTER_MERGE" {
		t.Fatalf("close_root's answer = %q, want CLOSE_AFTER_MERGE", code)
	}
	rig.stands(waitRoot, phase.Admitted, "todo")
}

// The status repair writes testing for an issue in verifying whose status write was lost, and
// never done.
func TestTheStatusRepairWritesTestingForVerifying(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	rig.ranOut(waitRoot, "dispatch_status")
	rig.fact(intake.ControllerTick{})
	if got := rig.statusWrites(waitRoot, "testing"); got != 1 || rig.firstID(waitRoot, "dispatch_status", "observedStatus", "retro") == 0 {
		t.Fatalf("the repair's testing writes = %d, want one over retro", got)
	}
	if got := rig.statusWrites(waitRoot, "done"); got != 0 {
		t.Fatalf("the repair's done writes = %d, want none", got)
	}
}

func TestUnrecordedChildAcceptsPersonAndControllerTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, session, person string }{
		{"person", "", "person-1"},
		{"controller", "session-controller", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, "")
			rig.engine.cfg.Repositories = testRepositories
			rig.seedRoot(phase.Implementing, "in_progress")
			if tc.session != "" {
				if _, err := rig.pool.Exec(t.Context(), `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at) values ('legion', 'x', 1, $1, 'x', now())`, tc.session); err != nil {
					t.Fatal(err)
				}
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: "todo", StatusChanged: true, Title: waitChild, Parent: waitRoot, Rank: "V", ActorSession: tc.session, PersonActor: tc.person, StatusBefore: "triage"})
			if got := issueRecord(t, rig.pool, waitChild); got == nil || got.Tree != waitRoot {
				t.Fatalf("child = %+v, want it recorded in %s", got, waitRoot)
			}
			if got := rig.statusWrites(waitChild, "backlog"); got != 0 {
				t.Fatalf("backlog set-backs = %d, want none", got)
			}
		})
	}
}

// The managing architect sets its own child todo in Dispatch, which Dispatch takes only from
// triage, before the child starts and while no person or controller parked it (R35, design row
// 14). The daemon takes that todo on a child it holds no record of as it takes a person's: the
// child enters the root's tree, and nothing is set back.
func TestTheManagingArchitectsTodoOnItsTriageChildEntersTheTree(t *testing.T) {
	t.Parallel()
	entered := func(session, person string) record.Issue {
		t.Helper()
		rig := newWaitRig(t, "")
		rig.engine.cfg.Repositories = testRepositories
		rig.seedRoot(phase.Implementing, "in_progress")
		// The root's architect claim: session-architect, on the root's tree and issue.
		seedArchitectClaim(t, rig.pool, waitRoot)
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: waitChild, Project: "LEGION", Seq: 1,
				Status: record.Carry("triage"), Parent: record.Carry(waitRoot)})
		})
		rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: "todo",
			StatusChanged: true, Title: waitChild, Parent: waitRoot, Rank: "V", ActorSession: session, PersonActor: person, StatusBefore: "triage"})
		var setBacks int
		if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = 'reassert'`,
			waitChild).Scan(&setBacks); err != nil {
			t.Fatal(err)
		}
		if setBacks != 0 {
			t.Errorf("the daemon queued %d set-backs of %s after the todo of session %q, person %q; want none", setBacks, waitChild, session, person)
		}
		got := issueRecord(t, rig.pool, waitChild)
		if got == nil || got.Tree != waitRoot {
			t.Fatalf("%s after the todo of session %q, person %q = %+v, want it recorded in %s's tree", waitChild, session, person, got, waitRoot)
		}
		return *got
	}
	person := entered("", "person-1")
	if person.Phase != phase.Admitted || person.Status != "todo" {
		t.Fatalf("%s after a person's todo stands at %s with status %s, want admitted at todo", waitChild, person.Phase, person.Status)
	}
	if architect := entered("session-architect", ""); architect.Phase != person.Phase || architect.Generation != person.Generation ||
		architect.Status != person.Status {
		t.Fatalf("%s after its architect's todo stands at %s, generation %d, status %s; want it where a person's todo puts it: %s, generation %d, status %s",
			waitChild, architect.Phase, architect.Generation, architect.Status, person.Phase, person.Generation, person.Status)
	}
}

// Dispatch judges a status write on a child only where the parent-status rule holds, so the daemon
// takes a session's todo on a child it holds no record of only from the sessions Dispatch would
// let write it: the project controller and an architect of the child's tree. A todo by another
// session of the tree (its implementer here), which a Dispatch with the rule off takes, records
// nothing and queues nothing.
func TestAnotherSessionsTodoOnAnUnrecordedChildRecordsNothing(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.engine.cfg.Repositories = testRepositories
	rig.seedRoot(phase.Implementing, "in_progress")
	seedArchitectClaim(t, rig.pool, waitRoot)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, waitRoot, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $2, 'implementer', 1, 'session-implementer', '', 'working', 0, 0, 0, 0)`, string(implementer), waitRoot); err != nil {
		t.Fatal(err)
	}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: waitChild, Project: "LEGION", Seq: 1,
			Status: record.Carry("triage"), Parent: record.Carry(waitRoot)})
	})
	rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: "todo",
		StatusChanged: true, Title: waitChild, Parent: waitRoot, Rank: "V", ActorSession: "session-implementer", StatusBefore: "triage"})
	if got := issueRecord(t, rig.pool, waitChild); got != nil {
		t.Fatalf("%s after its tree's implementer's todo = %+v, want no record", waitChild, got)
	}
	var rows int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1`, waitChild).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("the daemon queued %d rows for %s after its tree's implementer's todo, want none", rows, waitChild)
	}
	notices := noticesOfKind(t, rig.pool, waitRoot, "child-not-recorded")
	if len(notices) != 1 || !strings.Contains(notices[0].Reason, "session-implementer") || !strings.Contains(notices[0].Reason, waitChild) {
		t.Fatalf("the child-not-recorded notices on %s = %+v, want one naming the session and %s, saying its todo was not taken", waitRoot, notices, waitChild)
	}
}

// A todo on a child whose Dispatch parent the daemon holds no record of, under a live tree the
// daemon's copy of Dispatch reaches through that parent, cannot start: the child waits for its
// parent. The daemon records nothing, and tells the tree's architect why, naming the parent to set
// todo first (R35: the reason where work cannot start).
func TestATodoUnderAnUnrecordedParentTellsTheTreesArchitectWhy(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.engine.cfg.Repositories = testRepositories
	rig.seedRoot(phase.Implementing, "in_progress")
	const parent, child = "LEGION-210", "LEGION-211"
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: parent, Project: "LEGION", Seq: 1,
			Status: record.Carry("triage"), Parent: record.Carry(waitRoot)})
	})
	rig.fact(intake.DispatchIssue{Key: child, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: "todo",
		StatusChanged: true, Title: child, Parent: parent, Rank: "V", PersonActor: "person-1"})
	if got := issueRecord(t, rig.pool, child); got != nil {
		t.Fatalf("%s under the unrecorded %s = %+v, want no record", child, parent, got)
	}
	notices := noticesOfKind(t, rig.pool, waitRoot, "child-not-recorded")
	if len(notices) != 1 || !strings.Contains(notices[0].Reason, child) || !strings.Contains(notices[0].Reason, parent) ||
		!strings.Contains(notices[0].Reason, "and "+child+" with it") {
		t.Fatalf("the child-not-recorded notices on %s = %+v, want one naming %s and its parent %s, and saying %s is recorded with its parent", waitRoot, notices, child, parent, child)
	}
	other := "OTHER-5"
	rig.fact(intake.DispatchIssue{Key: "LEGION-299", ResolvedRepo: waitRepo, Seq: 3, Type: "issue.updated", Status: "todo",
		StatusChanged: true, Title: "LEGION-299", Parent: other, Rank: "W", PersonActor: "person-1"})
	if got := noticesOfKind(t, rig.pool, waitRoot, "child-not-recorded"); len(got) != 1 {
		t.Fatalf("a todo under %s, which reaches no live tree, gave %d notices; want the one before", other, len(got))
	}
}

// Dispatch takes a child's todo from a proven architect of any issue above the child
// (provenArchitectOver), so the daemon takes it from the architect of any recorded issue on the
// child's chain up to its root as well: here the architect of LEGION-212, the grandparent of
// LEGION-214, whose parent LEGION-213 has no architect.
func TestAnArchitectAboveTheParentSetsAChildTodoThatEntersTheTree(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.engine.cfg.Repositories = testRepositories
	rig.seedRoot(phase.Implementing, "in_progress")
	const middle, parent, child = "LEGION-212", "LEGION-213", "LEGION-214"
	for _, member := range []struct{ key, parent string }{{middle, waitRoot}, {parent, middle}} {
		up := member.parent
		seedIssue(t, rig.pool, record.Issue{Key: member.key, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
			Title: member.key, Parent: &up, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1})
	}
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, middle, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $3, 'architect', 1, 'session-middle-architect', '', 'working', 0, 0, 0, 0)`, string(architect), waitRoot, middle); err != nil {
		t.Fatal(err)
	}
	rig.fact(intake.DispatchIssue{Key: child, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: "todo",
		StatusChanged: true, Title: child, Parent: parent, Rank: "W", ActorSession: "session-middle-architect", StatusBefore: "triage"})
	if got := issueRecord(t, rig.pool, child); got == nil || got.Tree != waitRoot {
		t.Fatalf("%s after the todo of %s's architect = %+v, want it recorded in %s's tree", child, middle, got, waitRoot)
	}
}

// childWriteRig is the root running in implementing with its child waitChild recorded in
// implementing, the child's implementer claim held by session-implementer, and the project
// controller session-controller.
func childWriteRig(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.engine.cfg.Repositories = testRepositories
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Implementing, "in_progress")
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, waitChild, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $3, 'implementer', 3, 'session-implementer', '', 'working', 0, 0, 0, 0)`, string(implementer), waitRoot, waitChild); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
		values ('legion', 'x', 1, 'session-controller', 'x', now())`); err != nil {
		t.Fatal(err)
	}
	return rig
}

// reassertsOf is the number of set-backs queued for issue.
func reassertsOf(t *testing.T, rig *waitRig, issue string) int {
	t.Helper()
	var setBacks int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = 'reassert'`,
		issue).Scan(&setBacks); err != nil {
		t.Fatal(err)
	}
	return setBacks
}

// With the parent-status rule off for its project, Dispatch judges no status write on a child, so
// an agent's done or backlog on a child the daemon records reaches the daemon with no word that
// Dispatch judged it. The daemon sets it back as it sets back an agent's write on a root: the
// record keeps its status and the daemon queues the set-back. The project controller's write of the
// same status, which Dispatch takes where it judges, is taken: the child leaves the workflow and
// nothing is set back, and so is a write whose event says Dispatch judged its writer
// (intake.DispatchIssue.StatusRights), whoever the daemon reads it from.
func TestAnAgentsWriteOnARecordedChildDispatchDidNotJudgeIsSetBack(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"done", "backlog"} {
		t.Run("the implementer's "+status, func(t *testing.T) {
			rig := childWriteRig(t)
			rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: status,
				StatusChanged: true, Title: waitChild, Parent: waitRoot, Rank: "V", ActorSession: "session-implementer"})
			if got := issueRecord(t, rig.pool, waitChild); got == nil || got.Status != "in_progress" || got.Phase != phase.Implementing {
				t.Fatalf("%s after its implementer's %s = %+v, want it kept in implementing at in_progress", waitChild, status, got)
			}
			if got := reassertsOf(t, rig, waitChild); got != 1 {
				t.Fatalf("set-backs of %s after its implementer's %s = %d, want 1", waitChild, status, got)
			}
		})
		t.Run("the controller's "+status, func(t *testing.T) {
			rig := childWriteRig(t)
			rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: status,
				StatusChanged: true, Title: waitChild, Parent: waitRoot, Rank: "V", ActorSession: "session-controller"})
			if got := issueRecord(t, rig.pool, waitChild); got == nil || got.Phase != phase.Done {
				t.Fatalf("%s after the controller's %s = %+v, want the %s taken: the child left the workflow", waitChild, status, got, status)
			}
			if got := reassertsOf(t, rig, waitChild); got != 0 {
				t.Fatalf("set-backs of %s after the controller's %s = %d, want none", waitChild, status, got)
			}
		})
		t.Run("the implementer's "+status+" Dispatch judged", func(t *testing.T) {
			rig := childWriteRig(t)
			rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: status,
				StatusChanged: true, Title: waitChild, Parent: waitRoot, Rank: "V", ActorSession: "session-implementer", StatusRights: true})
			if got := issueRecord(t, rig.pool, waitChild); got == nil || got.Phase != phase.Done {
				t.Fatalf("%s after a %s Dispatch judged = %+v, want the %s taken: the child left the workflow", waitChild, status, got, status)
			}
			if got := reassertsOf(t, rig, waitChild); got != 0 {
				t.Fatalf("set-backs of %s after a %s Dispatch judged = %d, want none", waitChild, status, got)
			}
		})
	}
}

// A todo child set todo while its parent had no record waits for its parent, and its todo makes no
// event again, so the parent's entry into its tree asks, on its commit, for a read of each todo
// child the daemon's copy of Dispatch shows under it with no record of its own
// (Config.ReadWaitingChildren). A child of another status, and a child the daemon records, are not
// read.
func TestAParentsEntryAsksForTheTodoChildrenThatWaitOnIt(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.engine.cfg.Repositories = testRepositories
	var asked [][]string
	rig.engine.cfg.ReadWaitingChildren = func(keys []string) { asked = append(asked, keys) }
	rig.seedRoot(phase.Implementing, "in_progress")
	const parent, waiting, triaged, recorded = "LEGION-220", "LEGION-221", "LEGION-222", "LEGION-223"
	up := parent
	seedIssue(t, rig.pool, record.Issue{Key: recorded, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: recorded, Parent: &up, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "X", LastDispatchSeq: 1})
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		for _, row := range []struct{ key, status string }{{waiting, "todo"}, {triaged, "triage"}, {recorded, "todo"}} {
			if err := record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: row.key, Project: "LEGION", Seq: 1,
				Status: record.Carry(row.status), Parent: record.Carry(parent)}); err != nil {
				return err
			}
		}
		return nil
	})
	rig.fact(intake.DispatchIssue{Key: parent, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.updated", Status: "todo",
		StatusChanged: true, Title: parent, Parent: waitRoot, Rank: "W", PersonActor: "person-1"})
	if got := issueRecord(t, rig.pool, parent); got == nil || got.Tree != waitRoot {
		t.Fatalf("%s after a person's todo = %+v, want it recorded in %s's tree", parent, got, waitRoot)
	}
	if len(asked) != 1 || len(asked[0]) != 1 || asked[0][0] != waiting {
		t.Fatalf("the reads asked on %s's entry = %v, want one read of %s alone", parent, asked, waiting)
	}
}

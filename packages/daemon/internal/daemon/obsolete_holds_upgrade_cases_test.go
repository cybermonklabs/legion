package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A held run whose entry a later entry of the same step superseded: an open step obligation of
// the release before owes the step's role a later entry than the held run holds. The migration
// resends no start of the stale entry and raises no obligation for it; the later obligation, its
// table entry, its detail, its points and the subject's counter stay as they were. The controls
// hold the same fixture with the other obligation at an earlier entry of the same step, or at a
// later entry of another step. Neither supersedes the run's entry, so the migration resends it.
func TestAHeldEntryALaterEntrySupersededIsNotResentThroughMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		other  obsoleteHoldOwe
		resend bool
	}{
		{name: "later_entry_of_the_step",
			other: obsoleteHoldOwe{place: 2, role: claim.RoleTester, phase: phase.Testing, entry: 8}},
		{name: "earlier_entry_of_the_step",
			other: obsoleteHoldOwe{place: 2, role: claim.RoleTester, phase: phase.Testing, entry: 6}, resend: true},
		{name: "later_entry_of_another_step",
			other: obsoleteHoldOwe{place: 1, role: claim.RoleImplementer, phase: phase.Implementing, entry: 8}, resend: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			supersededHeldEntry(t, tc.other, tc.resend)
		})
	}
}

// supersededHeldEntry seeds the failed-claim hold seedHeldEntryForUpgrade leaves (task verify,
// tester at step 2, open run at entry 7), beside one open step obligation of other at episode 17
// under the same claim, then migrates once and reads the rows before any daemon boots.
func supersededHeldEntry(t *testing.T, other obsoleteHoldOwe, resend bool) {
	t.Helper()
	const episode = 17
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool := st.Pool()
	held := seedHeldEntryForUpgrade(t, st)
	key, generation, task, entry := held.Ref.Issue(), held.Ref.Generation(), held.Ref.Task().String(), held.Entry.Entry
	other.task, other.claim = task, held.Claim
	stale := obsoleteHoldOwe{task: task, place: int(held.Ref.Position()), role: held.Role, phase: phase.Testing,
		entry: entry, claim: held.Claim}.subject(key)
	seedObsoleteHoldDebt(t, pool, key, generation, other, episode, held.StartedAt)
	assertHeldUpgradeEpisode(t, pool, key, generation, other.subject(key), episode)
	if got := obsoleteHoldLiveSubjects(t, pool, key); !slices.Equal(got, []string{other.subject(key)}) {
		t.Fatalf("the predecessor's open step obligations of %s are %v; want only %s", key, got, other.subject(key))
	}
	debt, runs := obsoleteHoldDebt(t, pool), obsoleteHoldRuns(t, pool, key)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var taskState string
	if err := pool.QueryRow(ctx, `select state from plan_tasks where issue=$1 and generation=$2 and task=$3`,
		key, int64(generation), task).Scan(&taskState); err != nil {
		t.Fatalf("read task %s after the migration: %v", task, err)
	}
	if issue := readIssue(t, pool, key); taskState != "running" || issue == nil || issue.Phase != phase.Testing {
		t.Fatalf("after the migration, task %s is %s and the issue is %+v; want the task running and the issue testing", task, taskState, issue)
	}
	if got := obsoleteHoldRuns(t, pool, key); got != runs {
		t.Fatalf("the migration changed the runs of %s: before %s; after %s", key, runs, got)
	}
	assertHeldUpgradeEpisode(t, pool, key, generation, other.subject(key), episode)
	starts := entryStartRows(t, pool, key)
	if !resend {
		if len(starts) != 0 {
			t.Fatalf("after the migration, %s has %d ordinary queued starts, the first %+v; want none: entry %d of step %d stands superseded by entry %d",
				key, len(starts), starts[0].request, entry, other.place, other.entry)
		}
		if got := obsoleteHoldLiveSubjects(t, pool, key); !slices.Equal(got, []string{other.subject(key)}) {
			t.Fatalf("after the migration, the open step obligations of %s are %v; want only the later %s, none of stale %s",
				key, got, other.subject(key), stale)
		}
		if got := obsoleteHoldDebt(t, pool); got != debt {
			t.Fatalf("the migration changed the obligations, their details, counters or points: before %s; after %s", debt, got)
		}
		return
	}
	if len(starts) != 1 {
		t.Fatalf("after the migration, %s has %d ordinary queued starts; want one resend of entry %d (other obligation %s)",
			key, len(starts), entry, other.subject(key))
	}
	start := starts[0].request
	if start.Tree != key || start.Generation != generation || start.PlanTask != task || start.Role != held.Role ||
		start.Entry != entry || start.Claim != held.Claim || start.Phase != phase.Testing ||
		start.Task != held.Entry.Task || !start.ResendEntry || start.ResumeTask {
		t.Fatalf("after the migration, queued start = %+v; want a resend of testing work for task %s, generation %d, role %s, entry %d, claim %s",
			start, task, generation, held.Role, entry, held.Claim)
	}
	if start.OwedEffect <= 0 || start.OwedEffect == episode || start.ObligationGeneration != generation || start.Obligation == nil ||
		*start.Obligation != (record.ObligationRef{Kind: "step", Subject: stale, Episode: start.OwedEffect}) {
		t.Fatalf("after the migration, queued start has obligation %+v, generation %d, effect %d; want %s at a new episode, not %d",
			start.Obligation, start.ObligationGeneration, start.OwedEffect, stale, episode)
	}
	assertHeldUpgradeEpisode(t, pool, key, generation, stale, start.OwedEffect)
}

const (
	joinedKey                 = "LEGION-520"
	joinedTask                = "default"
	joinedGeneration          = 1
	joinedTesterEntry   int64 = 3
	joinedReviewerEntry int64 = 5
	joinedTesterWork          = "Test the joined change."
	joinedReviewerWork        = "Review the joined change."
)

// A held task stands at a joined step: the tester leads at step 2 and the reviewer runs together
// with it at step 3 (plan_steps.together), each on its own open run and claim. The owner's
// acceptance at step 4 runs on its own, past the group's end, with no run and no report taken: the
// group ends before it (v_group_end, 3). The workflow core of this release walks a task's steps one
// place at a time: its first settle ends each run at a place the task does not stand at and
// withdraws what that run is owed (core/workflow's endOverRuns), so a member past the lead whose
// report the join has not taken (plan_tasks.join_reported) could never report to the join. The
// migration stops at such a member on its open run, naming the issue, the task and the member's
// place and role, whatever the members' claims, and writes nothing:
//   - tester_lead_failed_with_the_reviewer_unreported, reviewer_member_failed,
//     reviewer_member_released_below_its_entry, reviewer_member_released_at_its_entry_in_another_tree,
//     every_member_live, reviewer_member_released_at_its_entry,
//     reviewer_member_released_above_its_entry and reviewer_member_suspended, and
//     reviewer_member_failed_under_plan_sinks beneath the issue's hold for its plan's unrecorded
//     needs.
//
// Where the join took the reviewer's report, the migration reads the lead alone, and takes work
// from it only where the hold stopped its claim: a failed claim, or one the idle rule released
// (suspended_by released) given an entry below its run's, or its run's entry in another tree, as
// admit's entry rule reads it (entryCovered). Where the hold stopped no claim, it releases the task
// with no start, and the architect decides.
//   - tester_lead_failed and tester_lead_released_below_its_entry: the tester's saved entry 3 is
//     resent with its task, under a new obligation, and the reported reviewer stays as it was.
//   - tester_lead_released_at_its_entry, reported_member_not_live and lead_suspended: the tester
//     lead holds its run under a live claim, a claim the idle rule released given its run's entry in
//     its own tree, or a claim the daemon suspended, so the migration writes no start and no
//     obligation.
//   - held_before_its_start: the task is held while the tester's step waits for its agent, with no
//     run of the issue's, no claim and no report taken (seedHeldJoinedWait). The lead's step gets
//     the core's held start (agent_wait_effect, the open start obligation
//     <issue>/<task>/2/tester/agent-wait and its three points) and no queued start; the reviewer
//     member, past the lead, gets no wait of its own.
//
// Beneath the issue's hold for its plan's unrecorded needs (hold reason plan-sinks), the issue keeps
// that hold and its copy, and no start, obligation or point is written, whatever the lead's claim
// (tester_lead_failed_under_plan_sinks and lead_suspended_under_plan_sinks): an open run under a
// failed claim is the ordinary failed claim, which `legion claims retry` starts again once the
// version that records the plan's needs ends the hold.
//
// In each case the migration passes over, the task is released to running, the issue's copy stands
// at testing, or stays held from testing for the plan's needs beneath that hold, and the runs, the
// claims and the join's reports stay as they were. Before, the migration took no stop at a member
// past the lead: it resent the reviewer's saved entry 5 where the hold stopped the reviewer's claim,
// a run and an obligation the first settle ends at once.
func TestAHeldJoinedGroupThroughMigration(t *testing.T) {
	t.Parallel()
	working, failed := joinedClaim{state: supervise.StateWorking}, joinedClaim{state: supervise.StateFailed}
	suspended := joinedClaim{state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByDaemon}
	reported := []int32{3}
	for _, tc := range []struct {
		name             string
		tester, reviewer joinedClaim
		reported         []int32
		recovered        claim.Role
		// strands says the migration stops at the reviewer, a member past the lead whose report the
		// join has not taken.
		strands bool
		// sinks holds the issue for its plan's unrecorded needs (hold reason plan-sinks).
		sinks bool
		// waiting seeds the group held before its start (seedHeldJoinedWait) in place of its runs.
		waiting bool
	}{
		{name: "tester_lead_failed", tester: failed, reviewer: working, reported: reported, recovered: claim.RoleTester},
		{name: "tester_lead_failed_with_the_reviewer_unreported", tester: failed, reviewer: working, strands: true},
		{name: "tester_lead_released_below_its_entry", tester: releasedJoinedClaim(-1, ""), reviewer: working, reported: reported,
			recovered: claim.RoleTester},
		{name: "reviewer_member_failed", tester: working, reviewer: failed, strands: true},
		{name: "reviewer_member_released_below_its_entry", tester: working, reviewer: releasedJoinedClaim(-1, ""), strands: true},
		{name: "reviewer_member_released_at_its_entry_in_another_tree", tester: working, reviewer: releasedJoinedClaim(0, "LEGION-500"),
			strands: true},
		{name: "every_member_live", tester: working, reviewer: working, strands: true},
		{name: "tester_lead_released_at_its_entry", tester: releasedJoinedClaim(0, ""), reviewer: working, reported: reported},
		{name: "reviewer_member_released_at_its_entry", tester: working, reviewer: releasedJoinedClaim(0, ""), strands: true},
		{name: "reviewer_member_released_above_its_entry", tester: working, reviewer: releasedJoinedClaim(1, ""), strands: true},
		{name: "reported_member_not_live", tester: working, reviewer: suspended, reported: reported},
		{name: "reviewer_member_suspended", tester: working, reviewer: suspended, strands: true},
		{name: "lead_suspended", tester: suspended, reviewer: working, reported: reported},
		{name: "held_before_its_start", waiting: true},
		{name: "tester_lead_failed_under_plan_sinks", tester: failed, reviewer: working, reported: reported, sinks: true},
		{name: "reviewer_member_failed_under_plan_sinks", tester: working, reviewer: failed, sinks: true, strands: true},
		{name: "lead_suspended_under_plan_sinks", tester: suspended, reviewer: working, reported: reported, sinks: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			heldJoinedGroup(t, tc.tester, tc.reviewer, tc.reported, tc.recovered, tc.strands, tc.sinks, tc.waiting)
		})
	}
}

// heldJoinedGroup seeds the held joined group (seedHeldJoinedGroup) with the tester's and the
// reviewer's claims as named and the join's reports, beneath the issue's hold for its plan's
// unrecorded needs where sinks says so, or the group held before its start (seedHeldJoinedWait)
// where waiting says so. It migrates once and reads the rows before any daemon boots. recovered is
// the tester where the migration owes the lead its saved entry, "" for none; strands says the
// migration stops at the reviewer, whose report the join has not taken.
func heldJoinedGroup(t *testing.T, testerClaim, reviewerClaim joinedClaim, reported []int32, recovered claim.Role, strands, sinks, waiting bool) {
	t.Helper()
	ctx := t.Context()
	st := openHeldUpgradePredecessor(t)
	pool := st.Pool()
	var tester record.Run
	if waiting {
		seedHeldJoinedWait(t, st)
	} else {
		tester, _ = seedHeldJoinedGroup(t, st, testerClaim, reviewerClaim, reported, sinks)
	}
	testerOwe := obsoleteHoldOwe{task: joinedTask, place: 2, role: claim.RoleTester, phase: phase.Testing,
		entry: joinedTesterEntry, claim: tester.Claim}
	runs, claims := obsoleteHoldRuns(t, pool, joinedKey), obsoleteHoldClaims(t, pool, joinedKey)

	if strands {
		const stop = "obsolete hold strands a joined member past its lead: issue " + joinedKey +
			", generation 1, task " + joinedTask + ", place 3, role reviewer, lead place 2"
		if n, err := st.Migrate(ctx); err == nil || n != 0 || !strings.Contains(err.Error(), stop) {
			t.Fatalf("migrate the held joined group whose reviewer's report the join has not taken = %d, %v; want it stopped: %q", n, err, stop)
		}
		var taskState string
		var joined []int32
		if err := pool.QueryRow(ctx, `select state, join_reported from plan_tasks where issue=$1 and generation=$2 and task=$3`,
			joinedKey, joinedGeneration, joinedTask).Scan(&taskState, &joined); err != nil {
			t.Fatalf("read task %s after the stop: %v", joinedTask, err)
		}
		if taskState != "held" || len(joined) != 0 || obsoleteHoldRuns(t, pool, joinedKey) != runs ||
			obsoleteHoldClaims(t, pool, joinedKey) != claims || len(obsoleteHoldLiveSubjects(t, pool, joinedKey)) != 0 ||
			len(entryStartRows(t, pool, joinedKey)) != 0 {
			t.Fatalf("after the stop, task %s is %s with reports %v, and the runs, claims, obligations or starts of %s changed; want the predecessor's rows as they were",
				joinedTask, taskState, joined, joinedKey)
		}
		return
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the held joined group: %v", err)
	}
	var taskState, reason, wait string
	var joined []int32
	var effect int64
	if err := pool.QueryRow(ctx, `select state, hold_reason, join_reported, step_wait, agent_wait_effect from plan_tasks
		where issue=$1 and generation=$2 and task=$3`, joinedKey, joinedGeneration, joinedTask).Scan(&taskState, &reason, &joined, &wait, &effect); err != nil {
		t.Fatalf("read task %s after the migration: %v", joinedTask, err)
	}
	if want := append([]int32{}, reported...); taskState != "running" || reason != "" || !slices.Equal(joined, want) {
		t.Fatalf("after the migration, task %s is %s for %q with reports %v; want running with no hold and reports %v",
			joinedTask, taskState, reason, joined, want)
	}
	issue := readIssue(t, pool, joinedKey)
	switch {
	case issue == nil || issue.Generation != joinedGeneration:
		t.Fatalf("after the migration, issue = %+v; want %s at generation %d", issue, joinedKey, joinedGeneration)
	case sinks && (!record.HeldFor(*issue, record.HoldPlanSinks) || issue.Hold.From != phase.Testing):
		t.Fatalf("after the migration, issue = %+v; want %s still held from testing for its plan's unrecorded needs", issue, joinedKey)
	case !sinks && issue.Phase != phase.Testing:
		t.Fatalf("after the migration, issue = %+v; want %s testing at generation %d, the phase of the group's lead", issue, joinedKey, joinedGeneration)
	}
	if got := obsoleteHoldRuns(t, pool, joinedKey); got != runs {
		t.Fatalf("the migration changed the group's runs: before %s; after %s", runs, got)
	}
	if got := obsoleteHoldClaims(t, pool, joinedKey); got != claims {
		t.Fatalf("the migration changed the group's claims: before %s; after %s", claims, got)
	}
	subjects, starts := obsoleteHoldLiveSubjects(t, pool, joinedKey), entryStartRows(t, pool, joinedKey)
	if waiting {
		subject := fmt.Sprintf("%s/%s/2/%s/agent-wait", joinedKey, joinedTask, claim.RoleTester)
		var episode int64
		var points int
		if err := pool.QueryRow(ctx, `select coalesce(min(l.episode), 0),
			(select count(*) from outbox o where o.kind='core_point' and o.issue=$1
				and o.payload->'obligation' @> jsonb_build_object('kind','start','subject',$2::text))
			from core_live_obligations l where l.core='workflow' and l.issue=$1 and l.kind='start' and l.subject=$2`,
			joinedKey, subject).Scan(&episode, &points); err != nil {
			t.Fatalf("read the held start %s: %v", subject, err)
		}
		if !slices.Equal(subjects, []string{subject}) || len(starts) != 0 || wait != "agent" || effect <= 0 || effect != episode || points != 3 {
			t.Fatalf("after the migration, %s has obligations %v, %d starts, and task %s waits for %q with mark %d (held start at episode %d, %d of its points); want only the lead's held start %s, its three points and no queued start",
				joinedKey, subjects, len(starts), joinedTask, wait, effect, episode, points, subject)
		}
		return
	}
	if wait != "" || effect != 0 {
		t.Fatalf("after the migration, task %s waits for %q with mark %d; want no wait: the group's members hold their runs", joinedTask, wait, effect)
	}
	switch recovered {
	case "":
		var points int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind='core_point' and issue=$1`, joinedKey).Scan(&points); err != nil {
			t.Fatalf("read the points of %s: %v", joinedKey, err)
		}
		if len(subjects) != 0 || len(starts) != 0 || points != 0 {
			t.Fatalf("after the migration, %s has obligations %v, %d starts and %d points; want none: the lead's claim needs no run back",
				joinedKey, subjects, len(starts), points)
		}
	case claim.RoleTester:
		if !slices.Equal(subjects, []string{testerOwe.subject(joinedKey)}) || len(starts) != 1 {
			t.Fatalf("after the migration, %s has obligations %v and %d starts; want only the tester's %s and its one start",
				joinedKey, subjects, len(starts), testerOwe.subject(joinedKey))
		}
		episode := obsoleteHoldOwedEpisode(t, pool, joinedKey, testerOwe)
		assertHeldUpgradeEpisode(t, pool, joinedKey, joinedGeneration, testerOwe.subject(joinedKey), episode)
		start := starts[0].request
		got, err := start.ClaimOf("legion", joinedKey)
		if err != nil || got != testerOwe.claim || start.Tree != joinedKey || start.Generation != joinedGeneration ||
			start.PlanTask != joinedTask || start.Role != recovered || start.Entry != testerOwe.entry ||
			start.Phase != testerOwe.phase || start.Task != joinedTesterWork || !start.ResendEntry || start.ResumeTask ||
			start.OwedEffect != episode || start.ObligationGeneration != joinedGeneration || start.Obligation == nil ||
			*start.Obligation != (record.ObligationRef{Kind: "step", Subject: testerOwe.subject(joinedKey), Episode: episode}) {
			t.Fatalf("after the migration, queued start = %+v for %s (%v); want the tester's resend of entry %d at episode %d",
				start, got, err, testerOwe.entry, episode)
		}
	default:
		t.Fatalf("no case recovers %s", recovered)
	}
}

// joinedClaim is the claim seedHeldJoinedGroup records for one member of the group: its state, the
// source of a suspended claim's suspension, the entry it was given and served as an offset from its
// run's entry (0 for the run's entry), and its tree, the issue's own where empty.
type joinedClaim struct {
	state       supervise.ClaimState
	suspendedBy supervise.SuspendSource
	givenOffset int64
	tree        string
}

// releasedJoinedClaim is a member's claim the idle rule released (suspended_by released), given the
// entry givenOffset from its run's, in tree, the issue's own where empty.
func releasedJoinedClaim(givenOffset int64, tree string) joinedClaim {
	return joinedClaim{state: supervise.StateSuspended, suspendedBy: supervise.SuspendedByReleased, givenOffset: givenOffset, tree: tree}
}

// joinedHoldReason is the hold reason of the joined group's issue copy as seedHeldJoinedGroup
// writes it: its plan's unrecorded needs where sinks says so, and the failed claim's ("") else.
func joinedHoldReason(sinks bool) string {
	if sinks {
		return string(record.HoldPlanSinks)
	}
	return ""
}

// heldJoinedPlan is the plan of the held joined group, given now: task default of implementer,
// tester and a reviewer together with the tester (plan_steps.together), then the owner's acceptance
// on its own at step 4, past the group's end, as an owner's version 1.
func heldJoinedPlan(t *testing.T, now time.Time) (record.PlanVersion, []record.PlanTask, []record.PlanStep) {
	t.Helper()
	version := record.PlanVersion{Issue: joinedKey, Generation: joinedGeneration, Version: 1, Source: record.PlanSourceOwner,
		ArtifactID: "joined-plan", GivenBy: mustClaimToken(t, joinedKey, claim.RoleArchitect), GivenAt: now}
	tasks := []record.PlanTask{{Issue: joinedKey, Generation: joinedGeneration, Task: joinedTask, PlanVersion: 1,
		BlockText: "Test and review the change together.", State: record.TaskWaiting}}
	steps := []record.PlanStep{
		{Issue: joinedKey, Generation: joinedGeneration, Task: joinedTask, Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: joinedKey, Generation: joinedGeneration, Task: joinedTask, Position: 2, Role: "tester", Type: "testing"},
		{Issue: joinedKey, Generation: joinedGeneration, Task: joinedTask, Position: 3, Role: "reviewer", Type: "review", Together: true},
		{Issue: joinedKey, Generation: joinedGeneration, Task: joinedTask, Position: 4, Role: "acceptance", Type: "review", AgentKey: "owner"},
	}
	return version, tasks, steps
}

// seedHeldJoinedWait seeds the joined plan (heldJoinedPlan) held before its start: task default
// held for a failed claim at the tester's step 2 while that step waits for its agent
// (plan_tasks.step_wait 'agent'), with no held start of the core's behind the wait, no run of the
// issue's anywhere, no claim and no report taken by the join, and the issue's copy held from
// testing with its hold time. It reads the rows back.
func seedHeldJoinedWait(t *testing.T, st *store.Store) {
	t.Helper()
	ctx, pool, records := t.Context(), st.Pool(), record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	version, tasks, steps := heldJoinedPlan(t, now)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: joinedKey, Project: "LEGION", Tree: joinedKey, Title: "a joined review",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: joinedGeneration,
			Status: "in_progress", HandedOver: true}, phase.Admitted); err != nil {
			return err
		}
		if err := seedRunningPlan(ctx, tx, records, version, tasks, steps, nil, nil); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, records, joinedKey, joinedGeneration, joinedTask)
		if err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		if _, err := records.AssignTaskBranch(ctx, tx, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason='', step_wait='agent', step_wait_since=$4,
			join_reported='{}'::integer[] where issue=$1 and generation=$2 and task=$3`, joinedKey, joinedGeneration, joinedTask, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='testing', hold_reason=null
			where key=$1 and generation=$2`, joinedKey, joinedGeneration); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, joinedKey, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's joined group held before its start: %v", err)
	}
	var taskState, reason, kind, wait, issuePhase, from string
	var position, runs, claims int
	var effect int64
	if err := pool.QueryRow(ctx, `select t.state, t.hold_reason, t.running_kind, t.position, t.step_wait, t.agent_wait_effect,
		i.phase, coalesce(i.held_from, ''),
		(select count(*) from step_starts s where s.issue=t.issue), (select count(*) from claims c where c.issue=t.issue)
		from plan_tasks t join issues i on (i.key,i.generation)=(t.issue,t.generation)
		where t.issue=$1 and t.task=$2`, joinedKey, joinedTask).
		Scan(&taskState, &reason, &kind, &position, &wait, &effect, &issuePhase, &from, &runs, &claims); err != nil {
		t.Fatalf("read the predecessor's joined group held before its start: %v", err)
	}
	if taskState != "held" || reason != "" || kind != "step" || position != 2 || wait != "agent" || effect != 0 ||
		issuePhase != "held" || from != "testing" || runs != 0 || claims != 0 {
		t.Fatalf("predecessor task %s for %q at %s %d waiting for %q (held start %d), issue %s from %s, %d runs, %d claims; want a failed-claim hold at the tester's step 2 waiting for its agent with no held start, the copy held from testing, no run and no claim",
			taskState, reason, kind, position, wait, effect, issuePhase, from, runs, claims)
	}
}

// seedHeldJoinedGroup seeds the shape an earlier release left at a joined step: the joined plan
// (heldJoinedPlan); the task held for a failed claim at the tester's step 2 with the join's reports
// reported; the tester's open run at step 2 with entry 3 and its task, the reviewer's open run at
// step 3 with entry 5 and its task; the issue's copy held from testing with its hold time, for its
// plan's unrecorded needs where sinks says so (joinedHoldReason); and each member's claim as named
// (joinedClaim). It reads the rows back and answers the tester's and the reviewer's runs.
func seedHeldJoinedGroup(t *testing.T, st *store.Store, testerClaim, reviewerClaim joinedClaim, reported []int32, sinks bool) (tester, reviewer record.Run) {
	t.Helper()
	ctx, pool, records := t.Context(), st.Pool(), record.NewStore()
	testerToken, reviewerToken := mustClaimToken(t, joinedKey, claim.RoleTester), mustClaimToken(t, joinedKey, claim.RoleReviewer)
	now := time.Now().UTC().Truncate(time.Microsecond)
	version, tasks, steps := heldJoinedPlan(t, now)
	if reported == nil {
		// join_reported is not null: an empty list is a join that took no report.
		reported = []int32{}
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: joinedKey, Project: "LEGION", Tree: joinedKey, Title: "a joined review",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: joinedGeneration,
			Status: "in_progress", HandedOver: true}, phase.Testing); err != nil {
			return err
		}
		runs, err := records.OpenRuns(ctx, tx, []string{joinedKey})
		if err != nil {
			return err
		}
		at := slices.IndexFunc(runs, func(run record.Run) bool {
			return run.Role == claim.RoleTester && run.Ref.Generation() == joinedGeneration
		})
		if at < 0 {
			return errors.New("the seed has no open testing run")
		}
		if tester, err = restartRun(ctx, tx, records, runs[at], testerToken, record.RunEntry{Entry: joinedTesterEntry,
			Task: joinedTesterWork, Given: joinedTesterWork, From: phase.Implementing}, now); err != nil {
			return err
		}
		id, err := recordtest.TaskOf(ctx, tx, records, joinedKey, joinedGeneration, joinedTask)
		if err != nil {
			return err
		}
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 3}
		if latest, found, err := records.LatestRun(ctx, tx, joinedKey, place.StepPlace(joinedTask)); err != nil {
			return err
		} else if found && latest.Mark == record.RunOpen {
			if _, _, err := records.EndRun(ctx, tx, latest.Ref, ""); err != nil {
				return err
			}
		}
		if reviewer, err = records.StartRun(ctx, tx, id, place, record.RunStart{Claim: reviewerToken, StartedAt: now,
			Entry: record.RunEntry{Entry: joinedReviewerEntry, Task: joinedReviewerWork, Given: joinedReviewerWork, From: phase.Implementing},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(joinedKey, joinedGeneration, ref.Place(), ref.Starts()), Task: joinedTask,
					Step: 3, Kind: record.PlaceStep, Role: string(claim.RoleReviewer), Type: "review", Agent: string(reviewerToken),
					Generation: joinedGeneration, StartedAt: &now}
			}}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_tasks set state='held', hold_reason='', join_reported=$4::integer[]
			where issue=$1 and generation=$2 and task=$3`, joinedKey, joinedGeneration, joinedTask, reported); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update issues set phase='held', held_from='testing', hold_reason=nullif($3, '')
			where key=$1 and generation=$2`, joinedKey, joinedGeneration, joinedHoldReason(sinks)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into issue_holds(issue,held_at) values ($1,$2)`, joinedKey, now)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's held joined group: %v", err)
	}
	members := []struct {
		token claim.Token
		role  claim.Role
		claim joinedClaim
		entry int64
	}{
		{testerToken, claim.RoleTester, testerClaim, joinedTesterEntry},
		{reviewerToken, claim.RoleReviewer, reviewerClaim, joinedReviewerEntry},
	}
	for _, member := range members {
		given := member.entry + member.claim.givenOffset
		c := supervise.Claim{Token: member.token, Project: "legion", Issue: joinedKey, Tree: cmp.Or(member.claim.tree, joinedKey), TreeEpoch: 1,
			Role: member.role, Generation: 1, ServingGeneration: joinedGeneration, GivenEntry: given, ServedEntry: given,
			State: member.claim.state, SuspendedBy: member.claim.suspendedBy, Session: "ses-joined-" + string(member.role)}
		if member.claim.state == supervise.StateFailed {
			c.Failure, c.FailureCause, c.FailedAt = "the launch budget ran out", supervise.CauseLaunchRefused, now
			c.Budgets = supervise.Budgets{LaunchFailures: 3}
		}
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatalf("record the %s %s claim: %v", member.claim.state, member.role, err)
		}
	}

	var taskState, reason, kind, issuePhase, from, hold string
	var position, open int
	var joined []int32
	if err := pool.QueryRow(ctx, `select t.state, t.hold_reason, t.running_kind, t.position, t.join_reported, i.phase, coalesce(i.held_from, ''),
		coalesce(i.hold_reason, ''),
		(select count(*) from step_starts s where (s.issue,s.generation,s.task,s.kind,s.run)=(t.issue,t.generation,t.task,'step','open')
			and ((s.place,s.entry,s.claim,s.role)=(2,$3::bigint,$4::text,'tester') or (s.place,s.entry,s.claim,s.role)=(3,$5::bigint,$6::text,'reviewer')))
		from plan_tasks t join issues i on (i.key,i.generation)=(t.issue,t.generation)
		where t.issue=$1 and t.task=$2`, joinedKey, joinedTask, joinedTesterEntry, string(testerToken), joinedReviewerEntry, string(reviewerToken)).
		Scan(&taskState, &reason, &kind, &position, &joined, &issuePhase, &from, &hold, &open); err != nil {
		t.Fatalf("read the predecessor's held joined group: %v", err)
	}
	if taskState != "held" || reason != "" || kind != "step" || position != 2 || !slices.Equal(joined, reported) ||
		issuePhase != "held" || from != "testing" || hold != joinedHoldReason(sinks) || open != 2 {
		t.Fatalf("predecessor task %s for %q at %s %d with reports %v, issue %s from %s for %q, %d matching open member runs; want a failed-claim hold at the tester's step 2 with reports %v, the copy held from testing for %q, and both members' open runs",
			taskState, reason, kind, position, joined, issuePhase, from, hold, open, reported, joinedHoldReason(sinks))
	}
	for _, member := range members {
		var state, by, tree string
		var given int64
		if err := pool.QueryRow(ctx, `select state, suspended_by, given_entry, tree from claims where token=$1`, string(member.token)).
			Scan(&state, &by, &given, &tree); err != nil || state != string(member.claim.state) || by != string(member.claim.suspendedBy) ||
			given != member.entry+member.claim.givenOffset || tree != cmp.Or(member.claim.tree, joinedKey) {
			t.Fatalf("predecessor claim %s is %q by %q, given entry %d, in tree %s (%v); want %+v at run entry %d",
				member.token, state, by, given, tree, err, member.claim, member.entry)
		}
	}
	if rows := entryStartRows(t, pool, joinedKey); len(rows) != 0 {
		t.Fatalf("the predecessor queued %d starts for %s; want none", len(rows), joinedKey)
	}
	if subjects := obsoleteHoldLiveSubjects(t, pool, joinedKey); len(subjects) != 0 {
		t.Fatalf("the predecessor holds obligations %v for %s; want none", subjects, joinedKey)
	}
	return tester, reviewer
}

// obsoleteHoldOwe is the entry an open step obligation owes (core_effects' owe_entry detail).
type obsoleteHoldOwe struct {
	task  string
	place int
	role  claim.Role
	phase phase.Phase
	entry int64
	claim claim.Token
}

// subject is the obligation subject of the owed entry of issue key, as the workflow names it.
func (o obsoleteHoldOwe) subject(key string) string {
	return fmt.Sprintf("%s/%s/%d/%s/%d", key, o.task, o.place, o.role, o.entry)
}

// seedObsoleteHoldDebt loads the open step obligation of owe at episode, as the workflow saves one:
// the project's table with its entry and highest episode, the subject's counter, the owe_entry
// detail, the live projection and the three points, with no start row (seedHeldUpgradeDebt's shape
// for any owed entry).
func seedObsoleteHoldDebt(t *testing.T, pool *store.Pool, key string, generation uint64, owe obsoleteHoldOwe, episode int64, startedAt time.Time) {
	t.Helper()
	subject, at := owe.subject(key), startedAt.UnixMilli()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables(core,project,now,state)
			select 'workflow','LEGION',$3,jsonb_build_object('Issues',null,'Table',jsonb_build_object(
				'Entries',jsonb_build_array(jsonb_build_object('ID',ref,'Created',$3::bigint,'WorkPoint',$3+120000,
					'AlertPoint',$3+2000000,'OutagePoint',$3+2010000,'Deadline',$3+2020000)),
				'Highest',jsonb_build_array(ref),'LastEffect',3))
			from (select jsonb_build_object('Kind','step','Subject',$1::text,'Episode',$2::bigint) as ref) id`,
			subject, episode, at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_subjects(core,subject,now,minted) values ('workflow',$1,$2,$3)`,
			key, at, episode+1); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_effects(core,subject,id,kind,effect)
			values ('workflow',$1,$2,'owe_entry',jsonb_build_object('Part','workflow','Issue',$1::text,
				'Workflow',jsonb_build_object('ID',$2::bigint,'Kind','owe_entry','Owe',jsonb_build_object(
					'Task',$3::text,'Claim',$4::text,'Place',$5::integer,'Role',$6::text,'Phase',$7::text,'Entry',$8::bigint))))`,
			key, episode, owe.task, string(owe.claim), owe.place, string(owe.role), string(owe.phase), owe.entry); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations(core,project,issue,generation,kind,subject,episode)
			values ('workflow','LEGION',$1,$2,'step',$3,$4)`, key, int64(generation), subject, episode); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into outbox(kind,issue,payload,attempts,next_at,last_error)
			select 'core_point',$1,jsonb_build_object('core','workflow','project','LEGION','id',p.id,
				'due',$4::bigint+p.delay,'point',p.name,
				'obligation',jsonb_build_object('kind','step','subject',$2::text,'episode',$3::bigint)),
				0,to_timestamp(($4+p.delay)/1000.0),''
			from (values (1,120000,'work'),(2,2000000,'alert'),(3,2010000,'outage')) p(id,delay,name)`,
			key, subject, episode, at)
		return err
	}); err != nil {
		t.Fatalf("load the predecessor's open step obligation %s/%d: %v", subject, episode, err)
	}
}

// obsoleteHoldOwedEpisode is the one live episode of owe's open step obligation for key whose
// owe_entry detail names owe's claim, task, place, role, phase and entry, with its three points.
func obsoleteHoldOwedEpisode(t *testing.T, pool *store.Pool, key string, owe obsoleteHoldOwe) int64 {
	t.Helper()
	ctx, subject := t.Context(), owe.subject(key)
	var found, points int
	var episode int64
	if err := pool.QueryRow(ctx, `select count(*), coalesce(min(l.episode),0)
		from core_live_obligations l join core_effects e on (e.core,e.subject,e.id)=(l.core,l.issue,l.episode)
		where l.core='workflow' and l.project='LEGION' and l.issue=$1 and l.kind='step' and l.subject=$2 and e.kind='owe_entry'
			and e.effect->'Workflow'->'Owe' @> jsonb_build_object('Claim',$3::text,'Task',$4::text,'Place',$5::integer,
				'Role',$6::text,'Phase',$7::text,'Entry',$8::bigint)`,
		key, subject, string(owe.claim), owe.task, owe.place, string(owe.role), string(owe.phase), owe.entry).Scan(&found, &episode); err != nil {
		t.Fatalf("read the owed entry %s: %v", subject, err)
	}
	if found != 1 || episode <= 0 {
		t.Fatalf("%s has %d live obligations whose detail owes %+v (episode %d); want one", subject, found, owe, episode)
	}
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind='core_point' and issue=$1
		and payload->'obligation' @> jsonb_build_object('kind','step','subject',$2::text,'episode',$3::bigint)`,
		key, subject, episode).Scan(&points); err != nil {
		t.Fatalf("read the points of %s/%d: %v", subject, episode, err)
	}
	if points != 3 {
		t.Fatalf("%s/%d has %d points; want its work, alert and outage points", subject, episode, points)
	}
	return episode
}

// obsoleteHoldLiveSubjects is the subject of each live workflow obligation of key, in order.
func obsoleteHoldLiveSubjects(t *testing.T, pool *store.Pool, key string) []string {
	t.Helper()
	var subjects []string
	if err := pool.QueryRow(t.Context(), `select coalesce(array_agg(subject order by subject, episode), '{}'::text[])
		from core_live_obligations where core='workflow' and issue=$1`, key).Scan(&subjects); err != nil {
		t.Fatalf("read the live obligations of %s: %v", key, err)
	}
	return subjects
}

// obsoleteHoldDebt is every workflow obligation row as text: the tables, the live projections, the
// details, the subjects' counters and the points.
func obsoleteHoldDebt(t *testing.T, pool *store.Pool) string {
	t.Helper()
	var debt string
	if err := pool.QueryRow(t.Context(), `select jsonb_build_object(
		'tables', (select coalesce(jsonb_agg(to_jsonb(x) order by x.project), '[]'::jsonb) from core_obligation_tables x where x.core='workflow'),
		'live', (select coalesce(jsonb_agg(to_jsonb(x) order by x.subject, x.episode), '[]'::jsonb) from core_live_obligations x where x.core='workflow'),
		'effects', (select coalesce(jsonb_agg(to_jsonb(x) order by x.subject, x.id), '[]'::jsonb) from core_effects x where x.core='workflow'),
		'subjects', (select coalesce(jsonb_agg(to_jsonb(x) order by x.subject), '[]'::jsonb) from core_subjects x where x.core='workflow'),
		'points', (select coalesce(jsonb_agg(to_jsonb(x) order by x.id), '[]'::jsonb) from outbox x where x.kind='core_point'))::text`).Scan(&debt); err != nil {
		t.Fatalf("read the workflow obligations: %v", err)
	}
	return debt
}

// obsoleteHoldRuns is every run of key as text, in place and start order.
func obsoleteHoldRuns(t *testing.T, pool *store.Pool, key string) string {
	t.Helper()
	var runs string
	if err := pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(s) order by s.generation, s.task, s.kind, s.place, s.starts), '[]'::jsonb)::text
		from step_starts s where s.issue=$1`, key).Scan(&runs); err != nil {
		t.Fatalf("read the runs of %s: %v", key, err)
	}
	return runs
}

// obsoleteHoldClaims is every claim of key as text, in token order.
func obsoleteHoldClaims(t *testing.T, pool *store.Pool, key string) string {
	t.Helper()
	var claims string
	if err := pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(c) order by c.token), '[]'::jsonb)::text
		from claims c where c.issue=$1`, key).Scan(&claims); err != nil {
		t.Fatalf("read the claims of %s: %v", key, err)
	}
	return claims
}

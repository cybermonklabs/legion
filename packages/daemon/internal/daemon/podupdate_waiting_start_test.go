package daemon

// A role the deployment adds is no drift of a live issue pod built before it, and neither is a
// recorded contract below the working-copy-command entry: the pod keeps working until its release.
// Only a start that waits on the pod, of that role (the outbox's roleWaitsForItsPod) or of a role
// that runs `legion working-copy` (workingCopyWaitsForItsPod), whose retry records the wait in the row's
// awaits_pod_since, opens the pod's update round, at once, over a reason of runtime.DriftRoles,
// which drains (waitingStartDrift). That round's reasons carry no runtime.BreakingDrift, so its
// read of the workspace keeps a pod that holds work origin does not hold (roundKeeps), and the walk
// opens it again only once that keep has ended (podKeepStands). A start's wait is dated by its
// row's awaits_pod_since alone.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// checkerRole is a role the deployment defined after the rig's issue pod was built.
const checkerRole = claim.Role("checker")

// checkerWaits is the last error of a start of the checker that waits for the rig's pod, as the
// outbox's roleWaitsForItsPod writes it: the text people read, which the walk decides nothing on.
var checkerWaits = pods.StartWaitsForPodPrefix + "checker of " + podUpdateIssue + ": the pod " + podUpdatePod +
	" was built before the deployment defined checker; its update round or its release replaces it"

// implementerWaits is the last error of a start of the implementer that waits for the rig's pod,
// built from pods.StartWaitsForPodPrefix as checkerWaits is.
var implementerWaits = pods.StartWaitsForPodPrefix + "implementer of " + podUpdateIssue

// podBuiltBeforeChecker is the pod-update rig over roles whose issue pod, podUpdatePod, the runtime
// says was built without the checker (runtime.IssuePodRoles).
func podBuiltBeforeChecker(t *testing.T, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	return newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}}}, roles...)
}

// startWaits queues a start of role on the rig's issue, naming no claim and no branch, and ends its
// first try (startTried), as the outbox leaves a start on its backoff, and answers its row. It is
// startWaitsOn with an empty claim and branch, so the row waits on the role's own slot. Its
// created_at is the rig's clock at the queueing, as the store's now() dates a row it queues, so a
// row's age reads on the clock the walk reads a decline by.
func (r *podUpdateRig) startWaits(role claim.Role, lastError string, waits bool) int64 {
	r.t.Helper()
	return r.startWaitsOn(role, "", "", false, lastError, waits)
}

// startWaitsClaim is startWaits for a start that names the claim it acts on
// (record.SuperviseRequest.Claim), so its row waits on the slot of that claim rather than on the
// role of its step: a second agent of one role, `…-implementer-2`, names its own token.
func (r *podUpdateRig) startWaitsClaim(role claim.Role, named claim.Token, lastError string, waits bool) int64 {
	r.t.Helper()
	return r.startWaitsOn(role, named, "", false, lastError, waits)
}

// startWaitsOnBranch is startWaits for a start that also carries branch in its payload
// (record.SuperviseRequest.Branch), as a start of a step of a task on its own branch does.
func (r *podUpdateRig) startWaitsOnBranch(role claim.Role, branch, lastError string, waits bool) int64 {
	r.t.Helper()
	return r.startWaitsOn(role, "", branch, false, lastError, waits)
}

// startWaitsAtBranch is startWaits for a start that names a start at the issue's branch
// (record.SuperviseRequest.StartAt), as a next change's task written before that start was sent
// does.
func (r *podUpdateRig) startWaitsAtBranch(role claim.Role, lastError string, waits bool) int64 {
	r.t.Helper()
	return r.startWaitsOn(role, "", "", true, lastError, waits)
}

// startWaitsOn is the one writer of the rows of startWaits, startWaitsClaim, startWaitsOnBranch
// and startWaitsAtBranch: a start of role, of the phase implementing as a phase worker's start is,
// that names the claim named, carries branch and, where startAt is set, names a start at the
// issue's branch. An empty claim or branch and an unset startAt write no key (nullif,
// jsonb_strip_nulls), as the daemon does.
func (r *podUpdateRig) startWaitsOn(role claim.Role, named claim.Token, branch string, startAt bool, lastError string, waits bool) int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at)
		values ('supervise', $1, jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', $1::text, 'role', $2::text, 'claim', nullif($3::text, ''), 'branch', nullif($4::text, ''), 'generation', 1, 'phase', 'implementing',
			'startAt', case when $6::boolean then jsonb_build_object('bookmark', 'legion/' || $1::text, 'base', 'main', 'mergedHead', repeat('d', 40)) end)), 0,
		now() + interval '1 day', '', $5) returning id`, podUpdateIssue, string(role), string(named), branch, r.clock.Now(), startAt).Scan(&id); err != nil {
		r.t.Fatalf("queue the start of %s (claim %q, branch %q, start at the branch %t): %v", role, named, branch, startAt, err)
	}
	r.startTried(id, lastError, waits)
	return id
}

// startTried ends a try of the start row id as the outbox's retry ends one
// (record.Store.RetryOutbox), due a day from now so no lane runs it meanwhile. lastError is the
// text the try leaves for people to read, and waits whether the try ended in a wait for the pod,
// which the retry records in the row's awaits_pod_since at the rig's clock, as the outbox's
// retryAt hands it the daemon's, and keeps from an earlier wait of the row. A try that ended
// another way clears it, and its row waits for nothing whatever its text says. That column is all
// the walk reads a start's wait and its date by (startsWaitingForPod, waitBegan).
func (r *podUpdateRig) startTried(id int64, lastError string, waits bool) {
	r.t.Helper()
	var awaitsPodAt *time.Time
	if waits {
		at := r.clock.Now()
		awaitsPodAt = &at
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update outbox set lease_token = 'tried', lease_until = now() + interval '1 minute' where id = $1`, id); err != nil {
			return err
		}
		return r.records.RetryOutbox(ctx, tx, id, "tried", time.Now().Add(24*time.Hour), lastError, awaitsPodAt)
	}); err != nil {
		r.t.Fatalf("end a try of the start row %d: %v", id, err)
	}
}

// A pod built before the deployment defined the checker opens no round while the issue runs no
// start of the checker that waits on it: with no start of it, with a start whose try ended another
// way, with a start whose last error reads as the wait but whose try recorded none, with a start
// whose pod the runtime says is another than the one the claims record, and with a start of a role
// the pod was built with. Each such pod keeps working until its release.
func TestARoleTheIssueRunsNoStartOfOpensNoRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
		start func(*podUpdateRig)
	}{
		{name: "no start of the role", lacks: map[claim.Role]string{checkerRole: podUpdatePod}, start: func(*podUpdateRig) {}},
		{name: "a start that waits on something else", lacks: map[claim.Role]string{checkerRole: podUpdatePod},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, "Dispatch is down", false) }},
		{name: "a start whose text reads as the wait but whose try recorded none", lacks: map[claim.Role]string{checkerRole: podUpdatePod},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, false) }},
		{name: "a start that waits on another pod", lacks: map[claim.Role]string{checkerRole: "another-pod"},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) }},
		{name: "a start of a role the pod holds", lacks: map[claim.Role]string{"critic": podUpdatePod},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: tc.lacks}}, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			tc.start(rig)
			rig.sweepsSettled(3)
			rig.wantNoRound("three sweeps over a pod built before the checker, " + tc.name)
		})
	}
}

// A start of the checker that waits on the pod opens the pod's update round at the first sweep,
// over a reason of runtime.DriftRoles that names the role and the pod, and so does a claim whose
// pod the runtime reads as built without its role. Neither reason carries runtime.BreakingDrift:
// every role the pod was built with keeps working in it, so the round's read keeps a pod that holds
// work (roundKeeps). The line that opens the round names the kind.
func TestAStartThatWaitsOnThePodOpensARoundAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drift func(*podUpdateRig)
		want  string
	}{
		{name: "a start that waits", drift: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) },
			want: "start of checker waits for pod " + podUpdatePod + ", built without checker"},
		{name: "a claim of a role the pod lacks", drift: func(r *podUpdateRig) {
			r.driftsBy(runtime.DriftReason{Kind: runtime.DriftRoles, Text: "roles implementer, tester, without checker"})
		}, want: "roles implementer, tester, without checker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			tc.drift(rig)
			rig.tick()
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				c := rig.awaitRound(role, podUpdateRound)
				if c.UpdateReasons != tc.want {
					t.Errorf("the %s's round records reasons %q, want %q", role, c.UpdateReasons, tc.want)
				}
				if strings.Contains(c.UpdateReasons, runtime.BreakingDrift) || runtime.Breaks(c.UpdateReasons) {
					t.Errorf("the %s's round records reasons %q, want no mark of a drift that breaks", role, c.UpdateReasons)
				}
			}
			opened := loggedMessages(t, rig.logs.String(), roundOpensLine)
			if len(opened) != 1 || !strings.Contains(fmt.Sprint(opened[0]["kinds"]), string(runtime.DriftRoles)) {
				t.Errorf("the sweep wrote the lines %v that open a round, want one naming the kind %s", opened, runtime.DriftRoles)
			}
		})
	}
}

// The round a waiting start opens over a pod whose workspace holds a commit that origin does not
// hold keeps the pod: the round ends with no replacement and records its keep. The sweeps after it
// open no round over the kept pod, though the start still waits, until a claim of the issue runs a
// turn after the keep's read (pods.IdleDecline.Stands). The round then opens again, and with the
// commit pushed in that turn, its read is clean and the round replaces the pod.
func TestARoundForAWaitingStartKeepsAPodThatHoldsWorkUntilAClaimTurns(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)

	rig.tick()
	rig.answerAskedRound(claim.RoleImplementer)
	rig.roundEndsKept("over a workspace that holds an unpushed commit", claim.RoleImplementer)
	if reason, pod := rig.keptReason(); reason != pods.DeclineUnpushedWork || pod != podUpdatePod {
		t.Fatalf("the decline row reads %q of pod %q, want unpushed_work of the round's pod %s", reason, pod, podUpdatePod)
	}
	rig.noRoundOver("while the round's keep of the pod stands and the checker's start still waits", claim.RoleImplementer)
	if reads := rig.workspaceReads(); reads != 1 {
		t.Fatalf("the workspace was read %d times while the keep stands, want once, before the round's replacement", reads)
	}

	rig.turn(claim.RoleImplementer, func() { rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean) })
	rig.answerAskedRound(claim.RoleImplementer)
	rig.awaitReplacement(1, "once a turn of the implementer pushed the commit and the round opened again")
}

// A round found open at the boot over drift that only drains goes on where a start waits on its
// pod: the start needs the pod replaced, so the round is not ended as one over drift that drains,
// and its reasons are written again from the first reading, the waiting start's among them, with no
// mark of a drift that breaks. The control is TestARoundOpenAtBootOverDrainingDriftEnds, which
// ends the same round with no start waiting.
func TestARoundOpenAtBootThatAStartWaitsOnGoesOn(t *testing.T) {
	t.Parallel()
	member := readyWorker(claim.RoleImplementer)
	member.round, member.reasons = podUpdateRound, "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"
	rig := podBuiltBeforeChecker(t, member)
	image := driftOf(runtime.DriftImage)
	rig.driftsBy(image)
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.sweepsSettled(2)

	want := runtime.DriftReasons{image, {Kind: runtime.DriftRoles, Text: waitingStartReason(claim.Agent(checkerRole), checkerRole, checkerRole, runtime.PodLack{Role: true}, podUpdatePod)}}.String()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
		t.Errorf("the implementer records round %q for %q, want the open round %q kept, its reasons written again as %q, with no mark of a drift that breaks",
			c.UpdateRound, c.UpdateReasons, podUpdateRound, want)
	}
	if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) > 0 {
		t.Errorf("the sweep ended the round as one over drift that drains: %v", ended)
	}
}

// The two other places a round found open at the boot is first read, by the issue where no claim
// records a pod (podlessBootReading) and at a launch into the round's pod before the first sweep
// (bootReadingAtLaunch), keep the round going where a start waits on the pod, as the place by claim
// does (TestARoundOpenAtBootThatAStartWaitsOnGoesOn): the round's drift only drains, but the start
// needs the pod replaced, so neither place ends the round as one over drift that drains nor keeps
// the pod for that drift, and each writes the round's reasons again, the waiting start's among
// them, with no mark of a drift that breaks. The control is each place read on Breaks rather than
// OpensRound, which ends the round by the issue and keeps the pod at the launch.
func TestARoundOpenAtBootThatAStartWaitsOnGoesOnByIssueAndAtALaunch(t *testing.T) {
	t.Parallel()
	const olderReasons = "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"
	image := driftOf(runtime.DriftImage)
	want := runtime.DriftReasons{image, {Kind: runtime.DriftRoles, Text: waitingStartReason(claim.Agent(checkerRole), checkerRole, checkerRole, runtime.PodLack{Role: true}, podUpdatePod)}}.String()
	for _, tc := range []struct {
		name   string
		member podUpdateRole
		read   func(*podUpdateRig)
	}{
		// The implementer is suspended and records no pod, so the boot's reading is the issue's
		// (podlessBootReading).
		{name: "by the issue", member: suspendedRole(claim.RoleImplementer, supervise.SuspendedByDaemon),
			read: func(r *podUpdateRig) { r.tick() }},
		{name: "at a launch", member: releasedUnasked(claim.RoleImplementer), read: func(r *podUpdateRig) {
			if _, err := r.s.roundPodEndsAtLaunch(r.ctx, r.tokens[claim.RoleImplementer], podUpdatePod); err != nil {
				r.t.Fatalf("the launch's reading of the round: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			member := tc.member
			member.round, member.reasons = podUpdateRound, olderReasons
			rig := podBuiltBeforeChecker(t, member)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.rt.ScriptIssuePodDrift(podUpdateIssue, image)
			rig.startWaits(checkerRole, checkerWaits, true)
			tc.read(rig)
			rig.awaitPosted(claim.RoleImplementer)

			if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) > 0 {
				t.Errorf("the reading ended the round as one over drift that drains: %v", ended)
			}
			for _, kept := range rig.launchKeptBecause(claim.RoleImplementer) {
				if strings.Contains(kept, "keep working under") {
					t.Errorf("the launch kept the pod %q, want no keep for drift that drains: a start waits on the pod", kept)
				}
			}
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
				t.Errorf("the implementer records round %q for %q, want its reasons written again as %q, with no mark of a drift that breaks",
					c.UpdateRound, c.UpdateReasons, want)
			}
		})
	}
}

// A start's wait is dated by its row's awaits_pod_since, the moment its first try that waits
// ended, and not by when its row was queued: a start of the checker whose row was queued before a
// decline of the pod was read, but which began to wait only after that read — its row took the
// place of another role's, which keeps that row's created_at (record's EnqueueStart), or its last
// try failed for another cause — opens the round over that decline, since no wait on the pod came
// before the read. The control is the walk dating the wait by the row's created_at in place of its
// awaits_pod_since, before the decline's read, which holds the round back.
func TestAStartThatBeganToWaitAfterADeclineOpensTheRoundWhateverItsRowsAge(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	row := rig.startWaits(checkerRole, "the lane could not read the issue", false)
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	rig.tick()
	rig.noRoundOver("while no start waits on the pod", claim.RoleImplementer)

	rig.clock.advance(time.Minute)
	rig.startTried(row, checkerWaits, true)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.wantPodWaitToldNothing("the round opened")
}

// A start's wait keeps its date across a restart of the daemon: the date is its row's
// awaits_pod_since, which the store keeps, so the restarted walk reads the wait as begun when the
// first daemon's try ended in it. A decline of the pod read after that wait began holds the round
// back before the restart, and after it, whichever writer's row stands, as
// TestAStartThatBeganToWaitAfterADeclineOpensTheRoundWhateverItsRowsAge reads the rule. The control
// is the walk's own dating as it stood, a date in the walk's memory set at the first sweep that
// reads the start waiting: the restarted walk dates the wait at its first sweep, after the
// decline's read, and opens the round while the decline stands.
func TestAStartsWaitKeepsItsDateAcrossARestart(t *testing.T) {
	t.Parallel()
	for _, writer := range declineWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
			rig.startWaits(checkerRole, checkerWaits, true)
			rig.clock.advance(time.Minute)
			writer.write(rig, rig.clock.Now())
			rig.noRoundOver("while "+writer.name+" read after the start began to wait stands", claim.RoleImplementer)

			next := rig.restart()
			for _, token := range next.tokens {
				next.rt.ScriptPodDrift(token)
				next.rt.ScriptPodRepository(token, podUpdateRepo)
			}
			next.clock.advance(time.Minute)
			next.noRoundOver("after the restart, while "+writer.name+" read after the start began to wait stands", claim.RoleImplementer)
		})
	}
}

// A start whose role runs `legion working-copy` — a step of a task on its own branch, or a next
// change's task that names a start at the issue's branch — that waits on a pod that has the
// start's role but whose `legion` lacks that command (runtime.IssuePodWorkingCopy.PodLacksWorkingCopy)
// opens the pod's update round at once over a draining reason of runtime.DriftRoles
// (waitingStartDrift, waitBegan). The round keeps a pod holding unpushed work until a claim turns,
// dates the wait from the start's awaits_pod_since against declines, and opens no round when no
// start waits on that pod. Every start's role runs the command, in a working copy of its session's
// own, so a step on the issue's own branch opens the round as a step on a task's branch does.
func TestAStartThatRunsTheWorkingCopyCommandOpensItsPodsUpdateRound(t *testing.T) {
	t.Parallel()
	const taskBranch = "legion/" + podUpdateIssue + ".b"
	branchWaits := pods.StartWaitsForPodPrefix + "implementer of " + podUpdateIssue + " on " + taskBranch + ", in the pod " + podUpdatePod + ": " + runtime.ErrAwaitsPodUpdate.Error()
	startAtWaits := pods.StartWaitsForPodPrefix + "implementer of " + podUpdateIssue + ", in the pod " + podUpdatePod + ": " + runtime.ErrAwaitsPodUpdate.Error()

	for _, tc := range []struct {
		name   string
		branch string
		start  func(*podUpdateRig)
	}{
		{name: "a step of a task on its own branch", branch: taskBranch,
			start: func(r *podUpdateRig) { r.startWaitsOnBranch(claim.RoleImplementer, taskBranch, branchWaits, true) }},
		{name: "a next change's task that names a start at the issue's branch",
			start: func(r *podUpdateRig) { r.startWaitsAtBranch(claim.RoleImplementer, startAtWaits, true) }},
		{name: "a step on the issue's own branch that names no start at it",
			start: func(r *podUpdateRig) { r.startWaitsOnBranch(claim.RoleImplementer, "", startAtWaits, true) }},
	} {
		t.Run("opens a round over a pod that has the role but lacks the command, for "+tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacksWorkingCopy: podUpdatePod}},
				readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			tc.start(rig)
			rig.tick()
			want := waitingWorkingCopyReason(claim.RoleImplementer, tc.branch, podUpdatePod)
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				c := rig.awaitRound(role, podUpdateRound)
				if c.UpdateReasons != want {
					t.Errorf("the %s's round records reasons %q, want %q", role, c.UpdateReasons, want)
				}
				if strings.Contains(c.UpdateReasons, runtime.BreakingDrift) || runtime.Breaks(c.UpdateReasons) {
					t.Errorf("the %s's round records reasons %q, want no mark of a drift that breaks", role, c.UpdateReasons)
				}
			}
			opened := loggedMessages(t, rig.logs.String(), roundOpensLine)
			if len(opened) != 1 || !strings.Contains(fmt.Sprint(opened[0]["kinds"]), string(runtime.DriftRoles)) {
				t.Errorf("the sweep wrote the lines %v that open a round, want one naming the kind %s", opened, runtime.DriftRoles)
			}
		})
	}

	t.Run("keeps a pod with unpushed work until a turn and dates the wait from awaits_pod_since", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacksWorkingCopy: podUpdatePod}}, readyWorker(claim.RoleImplementer))
		rig.startWaitsOnBranch(claim.RoleImplementer, taskBranch, branchWaits, true)
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)

		rig.tick()
		rig.answerAskedRound(claim.RoleImplementer)
		rig.roundEndsKept("over a workspace that holds an unpushed commit", claim.RoleImplementer)
		rig.noRoundOver("while the round's keep stands and the task-branch start still waits", claim.RoleImplementer)

		rig.turn(claim.RoleImplementer, func() { rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean) })
		rig.answerAskedRound(claim.RoleImplementer)
		rig.awaitReplacement(1, "once a turn pushed the commit and the round opened again")
	})

	t.Run("a task-branch wait begun after a decline opens the round over that decline", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacksWorkingCopy: podUpdatePod}}, readyWorker(claim.RoleImplementer))
		row := rig.startWaitsOnBranch(claim.RoleImplementer, taskBranch, "transient error", false)
		rig.clock.advance(time.Minute)
		declineWriters[0].write(rig, rig.clock.Now())
		rig.tick()
		rig.noRoundOver("while no task-branch start waits on the pod", claim.RoleImplementer)

		rig.clock.advance(time.Minute)
		rig.startTried(row, branchWaits, true)
		rig.tick()
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	})

	t.Run("no round when no start that runs the command waits on this pod", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name             string
			lacksWorkingCopy string
			start            func(*podUpdateRig)
		}{
			{name: "no waiting start", lacksWorkingCopy: podUpdatePod, start: func(*podUpdateRig) {}},
			{name: "waiting start on another pod", lacksWorkingCopy: "another-pod",
				start: func(r *podUpdateRig) { r.startWaitsOnBranch(claim.RoleImplementer, taskBranch, branchWaits, true) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacksWorkingCopy: tc.lacksWorkingCopy}},
					readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
				tc.start(rig)
				rig.sweepsSettled(3)
				rig.wantNoRound("three sweeps over a pod lacking `legion working-copy`, " + tc.name)
			})
		}
	})
}

// A persisted slot wait outdates a standing decline though the pod holds the start's step role: a
// start of a second agent `…-implementer-2` waits on the slot the pod lacks, and waitBegan dates
// its wait by that slot (waitReasons over the start's slot, not its role), so a decline read
// before the wait began does not hold the round back and the round opens. The round's reason
// (waitingStartDrift) and its date (waitBegan) read the slot alike. The control is waitBegan
// reading the step's role in place of the start's slot: the pod holds implementer, so waitBegan
// finds no wait, dates it zero, and the decline older than the wait holds the round back.
func TestASlotWaitOutdatesAStandingDecline(t *testing.T) {
	t.Parallel()
	second := agentClaimToken(t, podUpdateIssue, "implementer-2")
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: map[claim.Role]string{"implementer-2": podUpdatePod}}}, readyWorker(claim.RoleImplementer))
	declineWriters[0].write(rig, rig.clock.Now())
	rig.clock.advance(time.Minute)
	rig.startWaitsClaim(claim.RoleImplementer, second, implementerWaits, true)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
}

// Every wait on the pod that dates its round (waitBegan, through waitReasons) is a wait a notice
// names (waitingRoles), with what the pod lacks of it, since both read one rule of what a pod lacks
// of a start (startPodLack): a start whose role the pod lacks, one whose slot it lacks, one whose
// role runs `legion working-copy` (on a task's own branch, or naming a start at the issue's branch)
// where the pod's `legion` lacks it, and one that waits on both its role and that command are each
// dated and named; a start of a role and slot the pod holds, one on a branch where the pod has the
// command, and one whose command another pod than the issue's lacks are neither. The control is
// waitingRoles reading what the pod lacks of a start without its branch, as it did, so a wait on a
// branch that waitBegan dates is named without its branch, or not at all.
func TestEveryWaitThatDatesAPodsRoundIsNamedWithWhatThePodLacks(t *testing.T) {
	t.Parallel()
	const taskBranch = "legion/" + podUpdateIssue + ".b"
	since := time.Date(2026, 12, 5, 3, 0, 0, 0, time.UTC)
	implementer := claim.Agent(claim.RoleImplementer)
	for _, tc := range []struct {
		name  string
		pod   podFacts
		start record.WaitingStart
		// want is what the pod lacks of the start: zero where the start waits on nothing of it.
		want startLack
	}{
		{name: "a role the pod lacks", pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}},
			start: record.WaitingStart{Role: checkerRole, Slot: claim.Agent(checkerRole)},
			want:  startLack{PodLack: runtime.PodLack{Role: true}}},
		{name: "a slot the pod lacks", pod: podFacts{lacks: map[claim.Role]string{"implementer-2": podUpdatePod}},
			start: record.WaitingStart{Role: claim.RoleImplementer, Slot: "implementer-2"},
			want:  startLack{PodLack: runtime.PodLack{Slot: true}}},
		{name: "a task branch, whose command the pod lacks", pod: podFacts{lacksWorkingCopy: podUpdatePod},
			start: record.WaitingStart{Role: claim.RoleImplementer, Slot: implementer, Branch: taskBranch, Phase: true},
			want:  startLack{WorkingCopy: true}},
		{name: "a start at the issue's branch, whose command the pod lacks", pod: podFacts{lacksWorkingCopy: podUpdatePod},
			start: record.WaitingStart{Role: claim.RoleImplementer, Slot: implementer, StartAt: true, Phase: true},
			want:  startLack{WorkingCopy: true}},
		{name: "a role and the command the pod lacks", pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}, lacksWorkingCopy: podUpdatePod},
			start: record.WaitingStart{Role: checkerRole, Slot: claim.Agent(checkerRole), Branch: taskBranch, Phase: true},
			want:  startLack{PodLack: runtime.PodLack{Role: true}, WorkingCopy: true}},
		{name: "a start of no phase, which runs no command, in a pod that lacks it", pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}, lacksWorkingCopy: podUpdatePod},
			start: record.WaitingStart{Role: checkerRole, Slot: claim.Agent(checkerRole)},
			want:  startLack{PodLack: runtime.PodLack{Role: true}}},
		{name: "a role and a slot the pod holds", pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}},
			start: record.WaitingStart{Role: claim.RoleImplementer, Slot: implementer}},
		{name: "a task branch in a pod that has the command", pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}},
			start: record.WaitingStart{Role: claim.RoleImplementer, Slot: implementer, Branch: taskBranch}},
		{name: "a task branch whose command another pod lacks", pod: podFacts{lacksWorkingCopy: "another-pod"},
			start: record.WaitingStart{Role: claim.RoleImplementer, Slot: implementer, Branch: taskBranch}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := tc.pod.over(fake.NewRuntime())
			s := &supervision{runtime: rt, log: quietLogger()}
			start := tc.start
			start.Since = since
			waiting := []record.WaitingStart{start}
			dated := waitBegan(rt, podUpdateIssue, podUpdatePod, nil, waiting, podPlanRoles{})
			named := s.waitingRoles(podUpdateIssue, podUpdatePod, nil, waiting, podPlanRoles{})
			if !tc.want.Any() {
				if !dated.IsZero() || len(named) != 0 {
					t.Errorf("waitBegan = %s and waitingRoles = %+v, want neither to read a wait: the pod lacks nothing of %+v", dated, named, start)
				}
				return
			}
			if !dated.Equal(since) {
				t.Errorf("waitBegan = %s, want the start's own %s: the pod lacks %+v of it", dated, since, tc.want)
			}
			want := []podWaiter{{role: start.Role, slot: start.Slot, branch: start.Branch, startAt: start.StartAt, lack: tc.want}}
			if !slices.Equal(named, want) {
				t.Errorf("waitingRoles = %+v, want %+v: the wait waitBegan dates, with what the pod lacks of it", named, want)
			}
		})
	}
}

// bootIssuePodDrift, the boot reading by the issue where no claim records a pod (podlessBootReading),
// reads the plan's slot drift (planSlotsDrift) and a persisted slot wait (startsWaitingForPod,
// waitingStartDrift) over the pod of a round found open, so a slot-only round resumes across a
// restart rather than ending. The implementer is suspended and records no pod, and the rig's
// seeded breaking drift is cleared before the
// tick so the slot drift and the slot wait, which only drain, keep the round alone (no Breaks). The
// control is bootIssuePodDrift dropping its planSlotsDrift call, which loses the plan's slot reason.
func TestABootReadingByIssueReadsThePlansSlotDriftAndAPersistedSlotWait(t *testing.T) {
	t.Parallel()
	member := suspendedRole(claim.RoleImplementer, supervise.SuspendedByDaemon)
	member.round, member.reasons = podUpdateRound, "slots architect, now architect"
	second := agentClaimToken(t, podUpdateIssue, "implementer-2")
	slot := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "slots architect, now architect, implementer-2"}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{
		lacks:      map[claim.Role]string{"implementer-2": podUpdatePod},
		slotsDrift: func(string, string) (runtime.DriftReasons, error) { return runtime.DriftReasons{slot}, nil },
	}}, member)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.startWaitsClaim(claim.RoleImplementer, second, implementerWaits, true)
	rig.rt.ScriptIssuePodDrift(podUpdateIssue)
	rig.tick()
	rig.awaitPosted(claim.RoleImplementer)
	c := rig.claimOf(claim.RoleImplementer)
	waitReason := waitingStartReason("implementer-2", claim.RoleImplementer, claim.RoleImplementer, runtime.PodLack{Slot: true}, podUpdatePod)
	for _, want := range []string{slot.Text, waitReason} {
		if !strings.Contains(c.UpdateReasons, want) {
			t.Errorf("the boot reading records reasons %q, want it to name %q", c.UpdateReasons, want)
		}
	}
	if c.UpdateRound != podUpdateRound || runtime.Breaks(c.UpdateReasons) {
		t.Errorf("the round after the boot reading = %q reasons %q, want it kept open %q over drift that only drains", c.UpdateRound, c.UpdateReasons, podUpdateRound)
	}
}

// launchKeptLine is what the launch hook logs where it keeps the pod of a round for a launch
// (keepAtLaunch), with the reason it keeps it.
const launchKeptLine = "supervise: a launch goes into the pod of an update round that keeps its pod"

// launchKeptBecause is each reason the launch hook logged for keeping the round's pod for role's
// launch (launchKeptLine), oldest first.
func (r *podUpdateRig) launchKeptBecause(role claim.Role) []string {
	r.t.Helper()
	var reasons []string
	for _, line := range loggedLines(r.t, r.logs.String(), launchKeptLine) {
		if line["claim"] == string(r.tokens[role]) {
			reasons = append(reasons, fmt.Sprint(line["reason"]))
		}
	}
	return reasons
}

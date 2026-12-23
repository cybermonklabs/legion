package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	passedOverHead   = "3f9a0c4e1b7d52a8c6e0f1d2b3a4c5d6e7f80912"
	passedOverCommit = "8c2e4a6b0d1f3e5a7c9b1d3f5a7c9e1b3d5f7a9c"
)

var errPassedOverRead = errors.New("the shim refused workspace-work: jj log: the working copy is stale")

var (
	passedOverWorkers   = []claim.Role{claim.RoleImplementer, claim.RoleTester}
	passedOverSuspended = []claim.Role{claim.RolePlanner, claim.RoleReviewer}
)

func suspendedRole(role claim.Role, by supervise.SuspendSource) podUpdateRole {
	return podUpdateRole{role: role, state: supervise.StateSuspended, session: true, contract: api.DaemonAPIVersion(), suspendedBy: by}
}

func replacedOverPassedOverClaims(t *testing.T, drift string, script func(*podUpdateRig)) (*podUpdateRig, map[string]any) {
	t.Helper()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester),
		suspendedRole(claim.RolePlanner, supervise.SuspendedByDaemon),
		suspendedRole(claim.RoleReviewer, supervise.SuspendedByReleased),
	)
	script(rig)
	clocks := rig.replacementClocks()
	rig.drifts(drift)

	rig.tick()
	for _, role := range passedOverWorkers {
		rig.awaitAsked(role, podUpdateRound)
	}
	for _, role := range passedOverSuspended {
		rig.awaitRound(role, podUpdateRound)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before either worker answered", len(calls))
	}
	for _, role := range passedOverWorkers {
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()
	replaced := rig.awaitReplacement(1, "once both workers answered")

	at := clocks()
	if len(at) == 0 {
		t.Fatal("the runtime was never asked to replace the pod")
	}
	for _, when := range at {
		if !when.Equal(podUpdateStart) {
			t.Fatalf("the replacement was asked at %s, want %s, when the round opened: the bound %s holds nothing", when, podUpdateStart, podUpdateBound)
		}
	}
	var order []string
	for _, call := range rig.rt.Calls() {
		switch call.Method {
		case "WorkspaceWork", "ReplacePod", "ReplacePodNotDue", "ReplacePodNoPod":
			order = append(order, call.Method)
		}
	}
	if !slices.Equal(order, []string{"WorkspaceWork", "ReplacePod"}) {
		t.Fatalf("the runtime was asked %v, want one read of the workspace and then the replacement it stood in front of", order)
	}
	if replaced[0].Pod.Locator == nil || podOf(replaced[0].Pod.Locator) != podUpdatePod {
		t.Fatalf("the pod was replaced through %+v, want a process in pod %s", replaced[0].Pod, podUpdatePod)
	}
	slot, _ := replaced[0].Pod.Claim.Slot()
	through := claim.Role(slot)
	reads := rig.rt.CallsOf("WorkspaceWork")
	if reads[0].Issue != podUpdateIssue || reads[0].Token != replaced[0].Pod.Claim || !slices.Contains(passedOverWorkers, through) {
		t.Fatalf("the workspace was read as %+v, want the issue %s read through the %s, whose process the pod is replaced through",
			reads[0], podUpdateIssue, through)
	}

	for _, role := range append(slices.Clone(passedOverWorkers), passedOverSuspended...) {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	for _, role := range passedOverSuspended {
		if n := rig.askedOf(role); n != 0 {
			t.Errorf("the round wrote %d update-ask rows for the %s, want none: the daemon suspended it", n, role)
		}
		if n := rig.deliveredTo(role); n != 0 {
			t.Errorf("the %s's topic was published %d asks, want none: a publish to a role no session holds wakes it", role, n)
		}
		if c := rig.claimOf(role); c.State != supervise.StateSuspended {
			t.Errorf("the %s is %s after the round, want it still suspended", role, c.State)
		}
	}
	if resumes := rig.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Errorf("the round resumed %d processes, want none", len(resumes))
	}
	var declines int
	if err := rig.pool.QueryRow(rig.ctx, "select count(*) from idle_release_declines").Scan(&declines); err != nil {
		t.Fatalf("read the idle release declines: %v", err)
	}
	if declines != 0 {
		t.Errorf("the round recorded %d idle release declines, want none: it replaced the pod and kept none", declines)
	}

	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %d times, want once: %+v", len(lines), lines)
	}
	line := lines[0]
	if line["atTheBound"] != false {
		t.Errorf("the replacement's line says atTheBound=%v, want false: both workers answered long before the bound", line["atTheBound"])
	}
	wantField(t, line, "notWaitedFor", passedOverSuspended...)
	if line["workspaceReadBy"] != string(through) {
		t.Errorf("the replacement's line names the read made by %v, want the %s", line["workspaceReadBy"], through)
	}
	return rig, line
}

// R3's first round: a claim suspended by the daemon's own rule and one an idle release
// suspended, beside two ready workers, over a workspace whose read finds no work. The pod is
// replaced once both workers answered and no turn ran, long before the bound, and neither
// suspended claim is asked, woken or resumed (replacedOverPassedOverClaims). The replacement's
// line names both suspended roles as the claims it did not wait for, and a read that found no
// work. Nobody is told: nothing the read found went with the pod.
//
// The negative control is main at fd1f52f1, BET-1182's pod on 2026-11-16: the round waited for
// every claim with a session, asked only a ready one, and held the pod to its bound.
func TestAnUpdateRoundDoesNotWaitForAClaimTheDaemonSuspended(t *testing.T) {
	t.Parallel()
	rig, line := replacedOverPassedOverClaims(t, podUpdateDrift, func(rig *podUpdateRig) {
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead})
	})

	if line["workspaceRead"] != "found no work" || line["workspaceHead"] != passedOverHead || line["workspaceCommitCount"] != float64(0) {
		t.Errorf("the replacement's line names the read %+v, want one that found no work at the working copy %s", line, passedOverHead)
	}
	if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
		t.Fatalf("the issue was written %q and the architect told %+v, want nothing: the read found no work", messages, told)
	}
}

// R3's second and third rounds, over a drift that breaks the pod (roundBreakingDrift, R7 of
// #5285): the same claims over a read that finds an unpushed commit, and over a
// read that fails. Such a round replaces its pod whatever the read found, at the same point as
// over a read that finds no work (replacedOverPassedOverClaims). Its line names both suspended
// roles and the commit or the error, and one workspace-taken notice to the issue's architect names
// both roles, each with its state, and the commit or the error. The sweeps after the round's end
// tell nobody again.
//
// Where the work is, as the line and the notice say it, is roundKeptVolume's answer (#4550). On
// a kept volume made before the round opened, which the issue's next pod mounts, the notice says
// the work is still on that volume rather than lost, and the line says the volume is kept: nothing
// went with the pod. Over any other disk — an ephemeral one, or a kept volume made after the round
// opened — the line names no kept volume, and the notice says the pod and its disk are gone and
// the work is lost, whatever the read found. A notice that calls lost work safe tells a role not
// to do that work again.
func TestAnUpdateRoundNamesTheWorkItsSuspendedClaimsLeft(t *testing.T) {
	t.Parallel()
	commitRead := func(rig *podUpdateRig) {
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
	}
	foundCommit := func(t *testing.T, line map[string]any) {
		commits, _ := line["workspaceCommits"].([]any)
		if line["workspaceRead"] != "found work" || len(commits) != 1 || commits[0] != passedOverCommit || line["workspaceCommitCount"] != float64(1) {
			t.Errorf("the replacement's line names the read %+v, want one that found the commit %s", line, passedOverCommit)
		}
	}
	madeBefore, madeAfter := podUpdateStart.Add(-time.Hour), podUpdateStart.Add(time.Minute)
	for _, tc := range []struct {
		name         string
		script       func(*podUpdateRig)
		line         func(t *testing.T, line map[string]any)
		says         string
		keptVolumeAt *time.Time
	}{
		{name: "an unpushed commit", script: commitRead, line: foundCommit, says: passedOverCommit},
		{name: "an unpushed commit on a kept volume", script: commitRead, line: foundCommit, says: passedOverCommit, keptVolumeAt: &madeBefore},
		{name: "an unpushed commit on a kept volume made after the round opened", script: commitRead, line: foundCommit, says: passedOverCommit, keptVolumeAt: &madeAfter},
		{
			name:   "a read that fails",
			script: func(rig *podUpdateRig) { rig.rt.FailWorkspaceWork(podUpdateIssue, errPassedOverRead) },
			line: func(t *testing.T, line map[string]any) {
				if line["workspaceRead"] != "failed" || line["workspaceReadError"] != errPassedOverRead.Error() {
					t.Errorf("the replacement's line names the read %+v, want one that failed with %q", line, errPassedOverRead)
				}
			},
			says: errPassedOverRead.Error(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, line := replacedOverPassedOverClaims(t, roundBreakingDrift, func(rig *podUpdateRig) {
				tc.script(rig)
				if tc.keptVolumeAt != nil {
					rig.rt.ScriptKeptVolume(podUpdateIssue, *tc.keptVolumeAt)
				}
			})
			tc.line(t, line)

			var messages []string
			for _, notice := range rig.architectNotices(record.WorkspaceTakenNotice) {
				messages = append(messages, notice.Reason)
			}
			if len(messages) != 1 {
				t.Fatalf("the architect was told %d times, want once: %q", len(messages), messages)
			}
			for _, want := range []string{holdName(t, claim.RolePlanner) + " (suspended)", holdName(t, claim.RoleReviewer) + " (suspended)", tc.says} {
				if !strings.Contains(messages[0], want) {
					t.Errorf("the message does not name %q:\n%s", want, messages[0])
				}
			}
			kept := tc.keptVolumeAt != nil && tc.keptVolumeAt.Before(podUpdateStart)
			if kept {
				if line["keptVolume"] != true {
					t.Errorf("the replacement's line says keptVolume=%v, want true: the disk is a kept volume that the issue's next pod mounts", line["keptVolume"])
				}
				for _, want := range []string{"Its disk is a kept volume, and the volume is still there.", "Work that is not on a branch at origin is on that volume."} {
					if !strings.Contains(messages[0], want) {
						t.Errorf("the message does not say %q:\n%s", want, messages[0])
					}
				}
				if strings.Contains(messages[0], "is lost") {
					t.Errorf("the message calls work lost on a kept volume that the issue's next pod mounts:\n%s", messages[0])
				}
			} else {
				if value, named := line["keptVolume"]; named {
					t.Errorf("the replacement's line says keptVolume=%v, want no kept volume: the disk went with the pod", value)
				}
				for _, want := range []string{"The pod and its disk are gone.", "Work that is not on a branch at origin is lost."} {
					if !strings.Contains(messages[0], want) {
						t.Errorf("the message does not say %q:\n%s", want, messages[0])
					}
				}
				if strings.Contains(messages[0], "kept volume") {
					t.Errorf("the message names a kept volume over a disk that went with the pod:\n%s", messages[0])
				}
			}

			rig.tick()
			rig.tick()
			if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 1 {
				t.Fatalf("the architect was told %d times after two more sweeps, want the once: %+v", len(told), told)
			}
		})
	}
}

// The round passed over the implementer, a claim the daemon suspended, and the implementer answers
// the round while the sweep decides the replacement: its machine decides the answer and waits on
// the store's write of it, which the test holds with a lock on the claim's row. A machine
// publishes a decision's claim only once that decision's write has answered (supervise's
// publishAnswered), so the view the sweep reads holds no answer yet, and the claim reads as one the
// round passed over that had not answered. The round waits for no answer of a claim it passed over,
// but before the round's bound the replacement names no claim whose machine is deciding something,
// since that decision may be its answer (replaceForRound): that sweep replaces nothing and reads
// nothing, as a masked claim costs a sweep (masked). Once the write lands, the next sweep makes the
// replacement. The read of the workspace is made before every replacement (readPodWorkspace, R7 of
// #5285), through the tester, and it finds work; the round is over a drift that breaks the pod, so
// the replacement takes the pod all the same. The keep, the line and the architect's notice read
// the claim as it holds its answer (noticeGroup): the implementer answered the round, so it pushed
// its work, and no claim is left that the round did not wait for and that had not answered. So the
// line names no claim under notWaitedFor, the architect's workspace-taken notice names no role, and
// the issue is written nothing.
func TestPodUpdateNamesNoPassedOverClaimThatAnsweredWhileItsMachineDecides(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByDaemon), readyWorker(claim.RoleTester))
	token := rig.tokens[claim.RoleImplementer]
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
	rig.drifts(roundBreakingDrift)

	rig.tick()
	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleTester, "c0ffee")
	rig.settleAll()
	if n := len(rig.replacements()); n != 0 {
		t.Fatalf("the pod was replaced %d times before the sweep the test holds the implementer's answer at, want none", n)
	}

	lock, err := rig.pool.BeginTx(context.Background(), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the locking transaction: %v", err)
	}
	unlock := func() { _ = lock.Rollback(context.Background()) }
	t.Cleanup(unlock)
	if _, err := lock.Exec(context.Background(), "select 1 from claims where token = $1 for update", string(token)); err != nil {
		t.Fatalf("lock the implementer's claim row: %v", err)
	}
	answering := rig.claimOf(claim.RoleImplementer)
	rig.sup.post(token, supervise.PodUpdateSignalled{Claim: token, Generation: answering.Generation, Session: answering.Session,
		Round: answering.UpdateRound, Head: "c0ffee"})
	m, _ := rig.sup.Machine(token)
	testwait.Eventually(t, "the implementer's machine to decide its answer and wait on the store's write of it", func() bool {
		_, deciding := m.Deciding().(supervise.PodUpdateSignalled)
		return deciding && waitingOnARowLock(t, rig.pool)
	})
	rig.tick()
	if n := len(rig.replacements()); n != 0 {
		t.Fatalf("the pod was replaced %d times at the sweep that read the implementer's machine deciding its answer, want none before the round's bound: "+
			"the replacement would name the implementer as a claim that had not answered", n)
	}
	unlock()

	rig.awaitClaim(claim.RoleImplementer, "its answer written", func(c supervise.Claim) bool {
		return c.UpdateSignalledAt != nil
	})
	rig.settleAll()
	rig.tick()
	if n := len(rig.replacements()); n != 1 {
		t.Fatalf("the pod was replaced %d times at the sweep after the answer's write, want once: the tester answered and the round passed over the implementer", n)
	}
	rig.awaitClaim(claim.RoleImplementer, "the round's end taken", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %+v, want one line", lines)
	}
	wantReadThroughTheTester(t, rig, lines[0], "found work")
	wantField(t, lines[0], "notWaitedFor")
	wantToldTaken(t, rig)
}

// R3's last round: a claim an operator suspended, restored as a boot restores it, beside a worker
// that answered. A person's hold is not the daemon's, so the round still asks for it and waits
// for it whatever its bound (dispatch://INFRA-2981 R5): the pod is not replaced before the bound
// or an hour past it, and the operator's side is told once, at the bound, naming the suspension.
// Once the operator resumes the claim and it answers, the pod is replaced, and nobody is told
// again.
func TestAnUpdateRoundStillWaitsPastItsBoundForAnOperatorSuspension(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), suspendedRole(claim.RoleTester, supervise.SuspendedByOperator))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")

	for _, at := range []time.Time{podUpdateStart, podUpdateBound.Add(-time.Minute), podUpdateBound, podUpdateBound.Add(time.Hour)} {
		rig.clockAt(at)
		rig.tick()
		rig.tick()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("at %s the pod was replaced %d times under the operator's suspension of the tester (bound %s)", at, len(calls), podUpdateBound)
		}
		if notices := rig.notices(); at.Before(podUpdateBound) && len(notices) != 0 {
			t.Fatalf("at %s, before the bound, the controller was told %+v", at, notices)
		}
	}
	notices := rig.notices()
	if len(notices) != 1 || !strings.Contains(notices[0].Reason, "An operator suspended") {
		t.Fatalf("the controller was told %+v, want one notice naming the operator's suspension", notices)
	}
	wantWaiting(t, notices[0], map[claim.Role]bool{claim.RoleImplementer: true, claim.RoleTester: false})

	rig.resumeInPod(claim.RoleTester)
	rig.signal(claim.RoleTester, "e4f5a6b")
	rig.awaitReplacement(1, "once the operator resumed the tester and it answered")
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %d times, want the one notice: %+v", len(notices), notices)
	}
}

// The read of the workspace is made before every replacement the round asks for (R7 of
// #5285), afresh each time, through the role whose process the pod is replaced
// through: a turn after a read voids it, so no read is kept for a later sweep.
func TestAnUpdateRoundReadsTheWorkspaceBeforeEachReplacement(t *testing.T) {
	t.Parallel()
	t.Run("no claim passed over", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester),
			podUpdateRole{role: claim.RolePlanner, state: supervise.StateFailed, session: true, contract: api.DaemonAPIVersion()})
		rig.drifts(podUpdateDrift)

		rig.tick()
		for _, role := range passedOverWorkers {
			rig.awaitAsked(role, podUpdateRound)
			rig.signal(role, "a1b2c3d")
		}
		rig.awaitReplacement(1, "once both workers answered")

		if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 1 {
			t.Fatalf("the workspace was read %+v, want one read before the replacement", reads)
		}
		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 || lines[0]["workspaceRead"] != "found no work" {
			t.Fatalf("the replacement was logged %+v, want one line that names the read that found no work", lines)
		}
		wantField(t, lines[0], "notWaitedFor", claim.RolePlanner)
	})

	t.Run("before each of the sweeps that replace nothing", func(t *testing.T) {
		rig := newPodUpdateRig(t, suspendedRole(claim.RoleArchitect, supervise.SuspendedByDaemon), readyWorker(claim.RoleImplementer))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead})
		rig.drifts(podUpdateDrift)

		rig.tick()
		rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
		rig.awaitRound(claim.RoleArchitect, podUpdateRound)
		for range 3 {
			rig.tick()
		}
		if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 0 {
			t.Fatalf("the workspace was read %+v while the implementer had not answered, want no read", reads)
		}

		token := rig.tokens[claim.RoleImplementer]
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		for refused := 1; refused <= 3; refused++ {
			rig.rt.HoldReplacePod(func() {
				rig.rt.HoldReplacePod(nil)
				rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
			})
			testwait.Eventually(t, fmt.Sprintf("the last word to refuse the replacement %d times", refused), func() bool {
				if len(rig.notDue()) < refused {
					rig.tick()
				}
				return len(rig.notDue()) >= refused
			})
			rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: token})
		}
		rig.rt.FailReplacePod(errors.New("the Sandbox API refused the suspension"))
		rig.awaitReplacement(1, "that the runtime fails")

		rig.rt.FailReplacePod(nil)
		rig.awaitReplacement(2, "once the runtime replaces it")
		reads := rig.rt.CallsOf("WorkspaceWork")
		if asks := len(rig.notDue()) + len(rig.replacements()); len(reads) != asks {
			t.Fatalf("the workspace was read %d times over %d asks for the replacement, want one read before each", len(reads), asks)
		}
		for _, read := range reads {
			if read.Token != mustClaimToken(t, podUpdateIssue, claim.RoleImplementer) {
				t.Fatalf("the workspace was read %+v, want every read through the implementer, the one role whose process is in the pod", reads)
			}
		}
		if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
			t.Fatalf("the issue was written %q and the architect told %+v, want nothing: each read found nothing", messages, told)
		}
		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 || lines[0]["workspaceRead"] != "found no work" {
			t.Fatalf("the replacement was logged %+v, want one line naming the read that found nothing", lines)
		}
		wantField(t, lines[0], "notWaitedFor", claim.RoleArchitect)
	})

	t.Run("at the bound over a claim that has not answered", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester),
			suspendedRole(claim.RolePlanner, supervise.SuspendedByDaemon))
		rig.drifts(podUpdateDrift)

		rig.tick()
		for _, role := range passedOverWorkers {
			rig.awaitAsked(role, podUpdateRound)
		}
		rig.awaitRound(claim.RolePlanner, podUpdateRound)
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		rig.tick()
		rig.tick()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("the pod was replaced %d times before the bound with the tester unanswered", len(calls))
		}

		rig.clockAt(podUpdateBound)
		rig.awaitReplacement(1, "at the bound, with the tester unanswered")
		if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 1 {
			t.Fatalf("the workspace was read %+v, want one read past the bound before the replacement", reads)
		}
		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 || lines[0]["atTheBound"] != true || lines[0]["workspaceRead"] != "found no work" {
			t.Fatalf("the replacement was logged %+v, want one line of a bounded end that names the read that found nothing", lines)
		}
		wantField(t, lines[0], "notWaitedFor", claim.RolePlanner)
		if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
			t.Fatalf("the issue was written %q and the architect told %+v, want nothing: the read found nothing", messages, told)
		}
	})
}

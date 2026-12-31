package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

var (
	passedOverWorkers   = []claim.Role{claim.RoleImplementer, claim.RoleTester}
	passedOverSuspended = []claim.Role{claim.RolePlanner, claim.RoleReviewer}
)

func queuedRole(role claim.Role) podUpdateRole {
	return podUpdateRole{role: role, state: supervise.StateQueued, session: true, contract: api.DaemonAPIVersion()}
}

func replacedOverPassedOverClaims(t *testing.T, drift string, volumeAt time.Time) (*podUpdateRig, map[string]any) {
	t.Helper()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester),
		queuedRole(claim.RolePlanner),
		queuedRole(claim.RoleReviewer),
	)
	if !volumeAt.IsZero() {
		rig.rt.ScriptKeptVolume(podUpdateIssue, volumeAt)
	}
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
		case "ReplacePod", "ReplacePodNotDue", "ReplacePodNoPod":
			order = append(order, call.Method)
		}
	}
	if !slices.Equal(order, []string{"ReplacePod"}) {
		t.Fatalf("the runtime was asked %v, want only one successful replacement", order)
	}
	if replaced[0].Pod.Locator == nil || podOf(replaced[0].Pod.Locator) != podUpdatePod {
		t.Fatalf("the pod was replaced through %+v, want a process in pod %s", replaced[0].Pod, podUpdatePod)
	}
	slot, _ := replaced[0].Pod.Claim.Slot()
	through := claim.Role(slot)
	if !slices.Contains(passedOverWorkers, through) {
		t.Fatalf("pod replaced through %s, want a live worker", through)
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
		if c := rig.claimOf(role); c.State != supervise.StateQueued {
			t.Errorf("the %s is %s after the round, want it still suspended", role, c.State)
		}
	}
	if resumes := rig.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Errorf("the round resumed %d processes, want none", len(resumes))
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
	return rig, line
}

func TestAnUpdateRoundDoesNotWaitForAClaimTheDaemonSuspended(t *testing.T) {
	t.Parallel()
	rig, _ := replacedOverPassedOverClaims(t, podUpdateDrift, time.Time{})
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue received an unexpected message after replacement: %q", messages)
	}
}

func TestAnUpdateRoundReportsOnlyTheVolumeThatExistedWhenItOpened(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		created time.Time
		kept    bool
	}{
		{name: "ephemeral disk"},
		{name: "retained volume", created: podUpdateStart.Add(-time.Hour), kept: true},
		{name: "volume created after the round opened", created: podUpdateStart.Add(time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig, line := replacedOverPassedOverClaims(t, roundBreakingDrift, tc.created)
			wantRetainedVolume(t, line, tc.kept)
			rig.tick()
			rig.tick()
			if got := rig.endsLogged(podUpdateRound); got != 1 {
				t.Fatalf("round ends after two more sweeps = %d, want one", got)
			}
		})
	}
}

func TestPodUpdateNamesNoPassedOverClaimThatAnsweredWhileItsMachineDecides(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, queuedRole(claim.RoleImplementer), readyWorker(claim.RoleTester))
	token := rig.tokens[claim.RoleImplementer]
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
	wantField(t, lines[0], "notWaitedFor")
}

func TestAnUpdateRoundRechecksClaimsBeforeEachReplacement(t *testing.T) {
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

		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 {
			t.Fatalf("the replacement was logged %+v, want one line", lines)
		}
		wantField(t, lines[0], "notWaitedFor", claim.RolePlanner)
	})

	t.Run("before each of the sweeps that replace nothing", func(t *testing.T) {
		rig := newPodUpdateRig(t, queuedRole(claim.RoleArchitect), readyWorker(claim.RoleImplementer))
		rig.drifts(podUpdateDrift)

		rig.tick()
		rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
		rig.awaitRound(claim.RoleArchitect, podUpdateRound)
		for range 3 {
			rig.tick()
		}
		if got := rig.replaceAsks(); got != 0 {
			t.Fatalf("the daemon attempted replacement %d times before the implementer answered", got)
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
		for _, call := range append(rig.notDue(), rig.replacements()...) {
			if call.Pod.Claim != token || podOf(call.Pod.Locator) != podUpdatePod {
				t.Fatalf("replacement target = %+v, want the implementer's process in pod %s", call.Pod, podUpdatePod)
			}
		}
		if messages := rig.messages(); len(messages) != 0 {
			t.Fatalf("the issue received an unexpected message after replacement: %q", messages)
		}
		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 || len(rig.notDue()) != 3 {
			t.Fatalf("settled replacements = %+v and refused callbacks = %v, want one and three", lines, rig.notDue())
		}
		wantField(t, lines[0], "notWaitedFor", claim.RoleArchitect)
	})

	t.Run("at the bound over a claim that has not answered", func(t *testing.T) {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester),
			queuedRole(claim.RolePlanner))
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
		lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
		if len(lines) != 1 || lines[0]["atTheBound"] != true {
			t.Fatalf("the replacement was logged %+v, want one bounded end", lines)
		}
		wantField(t, lines[0], "notWaitedFor", claim.RolePlanner)
		if messages := rig.messages(); len(messages) != 0 {
			t.Fatalf("the issue received an unexpected message after replacement: %q", messages)
		}
	})
}

package daemon

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	podUpdateBoundLine     = "supervise pod update replaced at the bound"
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	podUpdateRefusedNotice = "supervise: tell the issue's architect that an update round is held past its bound; telling again at the next sweep"
=======
	podUpdateRefusedNotice = "supervise: queue an architect notice for an update round held past its bound"
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
)

var podUpdateBound = podUpdateStart.Add(podUpdateGrace)

func (r *podUpdateRig) clockAt(at time.Time) {
	r.t.Helper()
	d := at.Sub(r.clock.Now())
	if d < 0 {
		r.t.Fatalf("the rig's clock is at %s, already past %s", r.clock.Now(), at)
	}
	r.clock.advance(d)
}

func (r *podUpdateRig) replacementClocks() func() []time.Time {
	var at []time.Time
	r.rt.HoldReplacePod(func() { at = append(at, r.clock.Now()) })
	return func() []time.Time { return at }
}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
=======
func wantWaiting(t *testing.T, notice record.Notice, want map[claim.Role]bool) {
	t.Helper()
	if notice.Update == nil || len(notice.Update.Waiting) != len(want) {
		t.Fatalf("the notice lists %+v, want %v", notice.Update, want)
	}
	for _, w := range notice.Update.Waiting {
		if answered, ok := want[w.Role]; !ok || w.Answered != answered {
			t.Errorf("the notice lists %+v, want the %s marked answered=%t", w, w.Role, answered)
		}
	}
}

func wantNoRefusedNotice(t *testing.T, rig *podUpdateRig) {
	t.Helper()
	if refused := loggedLines(t, rig.logs.String(), podUpdateRefusedNotice); len(refused) != 0 {
		t.Fatalf("the store refused %d notices: %+v", len(refused), refused)
	}
}

>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
func wantField(t *testing.T, line map[string]any, field string, want ...claim.Role) {
	t.Helper()
	got, _ := line[field].([]any)
	names := make([]string, len(got))
	for i, v := range got {
		names[i] = fmt.Sprint(v)
	}
	wantNames := make([]string, len(want))
	issue, _ := line["issue"].(string)
	if issue == "" {
		issue = podUpdateIssue
	}
	for i, role := range want {
		wantNames[i] = string(role) + " " + string(mustClaimToken(t, issue, role))
	}
	if strings.Join(names, ",") != strings.Join(wantNames, ",") {
		t.Errorf("the line's %s = %v, want %v: %+v", field, line[field], wantNames, line)
	}
}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
=======
func TestPodUpdateBoundEveryAnswerEndsTheRoundBeforeTheBound(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	clocks := rig.replacementClocks()
	rig.drifts(podUpdateDrift)

	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "a1b2c3d")
	}

	rig.awaitReplacement(1, "once every claim answered")
	for _, at := range clocks() {
		if !at.Before(podUpdateBound) {
			t.Fatalf("the replacement was made at %s, want it before the bound %s: every claim had answered", at, podUpdateBound)
		}
	}
	replaced := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(replaced) != 1 || replaced[0]["atTheBound"] != false || replaced[0]["round"] != podUpdateRound || replaced[0]["pod"] != podUpdatePod {
		t.Fatalf("the replacement was logged %+v, want one line of round %s of pod %s that no bound made", replaced, podUpdateRound, podUpdatePod)
	}
	if lines := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(lines) != 0 {
		t.Fatalf("the sweep logged a bounded end %+v for a round its answers ended", lines)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round that ended by its answers", notices)
	}
}

func TestPodUpdateBoundReplacesThePodOfAClaimThatNeverAnswers(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true, contract: readyWorker(claim.RoleImplementer).contract},
		readyWorker(claim.RoleTester),
	)
	clocks := rig.replacementClocks()
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")

	for _, at := range []time.Duration{0, 10 * time.Minute, 20 * time.Minute, podUpdateGrace - time.Minute} {
		rig.clockAt(podUpdateStart.Add(at))
		rig.tick()
		rig.tick()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("at %s, before the bound %s, the pod was replaced %d times with the implementer in a turn", rig.clock.Now(), podUpdateBound, len(calls))
		}
		if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateWorking {
			t.Fatalf("at %s the implementer is %s, want its turn still running", rig.clock.Now(), c.State)
		}
	}

	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound")
	for _, at := range clocks() {
		if at.Before(podUpdateBound) {
			t.Fatalf("a replacement was made at %s, before the bound %s", at, podUpdateBound)
		}
	}
	bounded := loggedLines(t, rig.logs.String(), podUpdateBoundLine)
	if len(bounded) != 1 {
		t.Fatalf("the bounded end was logged %d times, want once: %+v", len(bounded), bounded)
	}
	line := bounded[0]
	if line["msg"] != podUpdateBoundLine || line["round"] != podUpdateRound || line["pod"] != podUpdatePod || line["issue"] != podUpdateIssue {
		t.Errorf("the bounded end's line is %+v, want the exact words with round %s, pod %s and issue %s", line, podUpdateRound, podUpdatePod, podUpdateIssue)
	}
	wantField(t, line, "answered", claim.RoleTester)
	wantField(t, line, "unanswered", claim.RoleImplementer)
	wantField(t, line, "working", claim.RoleImplementer)
	if replaced := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(replaced) != 1 || replaced[0]["atTheBound"] != true {
		t.Errorf("the replacement was logged %+v, want one line that says the bound made it", replaced)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round its bound ended", notices)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
}

func TestPodUpdateBoundCutsTheTurnOfAnAnsweredClaim(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true, contract: readyWorker(claim.RoleImplementer).contract},
		readyWorker(claim.RoleTester),
	)
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.signal(claim.RoleImplementer, "e4f5a6b")

	rig.clockAt(podUpdateBound.Add(-time.Minute))
	rig.tick()
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at %s, a minute before the bound, the pod was replaced %d times with the implementer's turn running", rig.clock.Now(), len(calls))
	}

	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound, over the turn still running")
	bounded := loggedLines(t, rig.logs.String(), podUpdateBoundLine)
	if len(bounded) != 1 {
		t.Fatalf("the bounded end was logged %d times, want once: %+v", len(bounded), bounded)
	}
	wantField(t, bounded[0], "answered", claim.RoleImplementer, claim.RoleTester)
	wantField(t, bounded[0], "unanswered")
	wantField(t, bounded[0], "working", claim.RoleImplementer)
}

func TestPodUpdateBoundIsReadByTheLastWordBeforeTheReplacement(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.clockAt(podUpdateBound)
	rig.settleAll()

	held := false
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		held = true
		rig.handle(claim.RoleTester, supervise.StreamTurnStart{Claim: rig.tokens[claim.RoleTester]})
	})

	testwait.Eventually(t, "the replacement to wait for the pod's launch turn", func() bool {
		if !held {
			rig.tick()
		}
		return held
	})
	if refused := rig.notDue(); len(refused) != 0 {
		t.Fatalf("at %s, the bound, the last word refused the replacement %d times, want none: %+v", rig.clock.Now(), len(refused),
			loggedLines(t, rig.logs.String(), "was no longer due when its pod's launch turn came"))
	}
	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("at %s, the bound, the pod was replaced %d times through the last word, want once", rig.clock.Now(), len(calls))
	}
	bounded := loggedLines(t, rig.logs.String(), podUpdateBoundLine)
	if len(bounded) != 1 {
		t.Fatalf("the bounded end was logged %d times, want once: %+v", len(bounded), bounded)
	}
	wantField(t, bounded[0], "unanswered", claim.RoleTester)
	wantField(t, bounded[0], "working", claim.RoleTester)
}

func TestPodUpdateBoundLineIsNotWrittenWhenTheAnswersEndARoundPastItsBound(t *testing.T) {
	t.Parallel()
	rig := answeredBeforeTheBound(t)
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.awaitReplacement(1, "every member answered before the late decision")
	if ended := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(ended) != 1 || ended[0]["atTheBound"] != false {
		t.Fatalf("the round's end was logged %+v, want one line that no bound made", ended)
	}
	if bounded := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(bounded) != 0 {
		t.Fatalf("the sweep logged a bounded end %+v for a round its answers ended", bounded)
	}
}

func TestPodUpdateBoundTellsNobodyOfARoundWhoseClaimsNeverAnswer(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	for _, at := range []time.Duration{0, 10 * time.Minute, 20 * time.Minute, podUpdateGrace - time.Minute} {
		rig.clockAt(podUpdateStart.Add(at))
		rig.tick()
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("at %s the controller was told %+v of a round waiting on its roles", rig.clock.Now(), notices)
		}
	}

	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound")
	rig.drifts()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	rig.clockAt(podUpdateBound.Add(time.Hour))
	rig.tick()

	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("at %s the controller had been told %+v of a round its bound ended", rig.clock.Now(), notices)
	}
	wantNoRefusedNotice(t, rig)
}

func endedAfterTheSnapshot(t *testing.T) (*podUpdateRig, []supervise.Claim) {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()
	group := rig.snapshot()
	rig.endSession(claim.RoleImplementer)
	return rig, group
}

func TestPodUpdateBoundToldOnceOfARoundWithNoProcessInItsPod(t *testing.T) {
	t.Parallel()
	t.Run("replaced by issue and told nothing", func(t *testing.T) {
		rig, group := endedAfterTheSnapshot(t)
		rig.clockAt(podUpdateBound.Add(-time.Minute))
		rig.s.reconcilePodUpdates(rig.ctx, group)

		replaced := rig.issueReplacements()
		if len(replaced) != 1 || replaced[0].Issue != podUpdateIssue || replaced[0].PodUID != podUpdatePod {
			t.Fatalf("the pod was replaced by issue as %+v, want once, of issue %s and the round's pod %s", replaced, podUpdateIssue, podUpdatePod)
		}
		if calls, refused := rig.replacements(), rig.notDue(); len(calls)+len(refused) != 0 {
			t.Fatalf("ReplacePod was called %d times (%d of them refused) with no process recorded in the pod", len(calls)+len(refused), len(refused))
		}
		rig.awaitClaim(claim.RoleImplementer, "its round to end with the replacement by issue",
			func(c supervise.Claim) bool { return c.UpdateRound == "" })
		wantPodlessEnd(t, rig, false, []claim.Role{claim.RoleImplementer})
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("the controller was told %+v of a round its replacement by issue ended", notices)
		}

		rig.clockAt(podUpdateBound)
		rig.tick()
		rig.tick()
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("at the bound %s the controller was told %+v of a round that is over", rig.clock.Now(), notices)
		}
		if messages := rig.messages(); len(messages) != 0 {
			t.Fatalf("the issue was written %q after two more sweeps, want nothing after the replacement by issue", messages)
		}
	})

	t.Run("a refused replacement by issue is told once at the bound", func(t *testing.T) {
		rig, group := endedAfterTheSnapshot(t)
		refused := errors.New("the API server refused the Sandbox's suspension")
		rig.rt.FailReplaceIssuePod(refused)

		rig.clockAt(podUpdateBound.Add(-time.Minute))
		rig.s.reconcilePodUpdates(rig.ctx, group)
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("at %s, a minute before the bound, the controller was told %+v", rig.clock.Now(), notices)
		}

		rig.clockAt(podUpdateBound)
		rig.s.reconcilePodUpdates(rig.ctx, group)

		if calls := rig.issueReplacements(); len(calls) != 2 {
			t.Fatalf("the replacement by issue was tried %d times over two sweeps, want once a sweep", len(calls))
		}
		if calls, notDue := rig.replacements(), rig.notDue(); len(calls)+len(notDue) != 0 {
			t.Fatalf("ReplacePod was called %d times with no process recorded in the pod", len(calls)+len(notDue))
		}
		notices := rig.notices()
		if len(notices) != 1 {
			t.Fatalf("at the bound %s the controller was told %d times, want once", rig.clock.Now(), len(notices))
		}
		for _, want := range []string{"The pod replacement failed.", "The runtime can fail after it suspended the pod.", refused.Error()} {
			if !strings.Contains(notices[0].Reason, want) {
				t.Errorf("the notice says %q, want it to say %q", notices[0].Reason, want)
			}
		}
		if notices[0].Update == nil || notices[0].Update.Pod != podUpdatePod {
			t.Errorf("the notice carries %+v, want the round's pod %s", notices[0].Update, podUpdatePod)
		}
		wantWaiting(t, notices[0], map[claim.Role]bool{claim.RoleImplementer: false})
		wantNoRefusedNotice(t, rig)
		if messages := rig.messages(); len(messages) != 0 {
			t.Fatalf("the issue was written %q, want nothing: no replacement was made", messages)
		}
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
			t.Fatalf("the implementer is in round %q, want the round open while its replacement is refused", c.UpdateRound)
		}

		rig.tick()
		rig.tick()
		if notices := rig.notices(); len(notices) != 1 {
			t.Fatalf("the controller had been told %d times, want once per round", len(notices))
		}
	})
}

func TestAnUnreadablePodIsToldOncePastItsBound(t *testing.T) {
	t.Parallel()
	unread := errors.New("the API server did not answer the read of the Sandbox")
	const unreadWords = "The bound of the update round is past. The daemon cannot read the pod of the round from the runtime. The round waits until the daemon can read the pod."

	toldOnce := func(t *testing.T, rig *podUpdateRig, role claim.Role, sweep func()) record.Notice {
		t.Helper()
		rig.clockAt(podUpdateBound.Add(-time.Minute))
		sweep()
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("at %s, a minute before the bound %s, the controller was told %+v", rig.clock.Now(), podUpdateBound, notices)
		}
		rig.clockAt(podUpdateBound)
		for range 3 {
			sweep()
		}
		notices := rig.notices()
		if len(notices) != 1 {
			t.Fatalf("over three sweeps from the bound %s the controller was told %d times, want once: %+v", podUpdateBound, len(notices), notices)
		}
		if u := notices[0].Update; u == nil || u.Round != podUpdateRound || u.Pod != podUpdatePod {
			t.Errorf("the notice carries %+v, want round %s over pod %s", u, podUpdateRound, podUpdatePod)
		}
		if calls, byIssue := len(rig.replacements())+len(rig.notDue()), len(rig.byIssueAsks()); calls+byIssue != 0 {
			t.Fatalf("the runtime was asked to replace the pod %d times through a process and %d times by issue, want never: it cannot read the pod", calls, byIssue)
		}
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
			t.Fatalf("the %s is in round %q, want the round open while its pod cannot be read", role, c.UpdateRound)
		}
		if c := rig.claimOf(role); c.UpdateToldAt != nil {
			t.Errorf("the %s was marked told before any architect received the queued notice: %v", role, c.UpdateToldAt)
		}
		wantNoRefusedNotice(t, rig)
		return notices[0]
	}
	opened := func(t *testing.T) *podUpdateRig {
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		rig.awaitRound(claim.RoleTester, podUpdateRound)
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		rig.settleAll()
		return rig
	}
	withNoProcess := func(t *testing.T) (*podUpdateRig, func()) {
		rig, group := endedAfterTheSnapshot(t)
		return rig, func() {
			rig.s.runtime = &podUnreadAfterTheDriftRead{Runtime: rig.rt, err: unread}
			rig.s.reconcilePodUpdates(rig.ctx, group)
		}
	}
	t.Run("alone", func(t *testing.T) {
		rig := opened(t)
		rig.rt.FailPodDrift(unread)

		notice := toldOnce(t, rig, claim.RoleImplementer, rig.tick)
		if notice.Reason != unreadWords {
			t.Errorf("the notice says %q, want %q", notice.Reason, unreadWords)
		}
		wantWaiting(t, notice, map[claim.Role]bool{claim.RoleImplementer: true, claim.RoleTester: false})
	})

	t.Run("alone, with no process in the pod", func(t *testing.T) {
		rig, sweep := withNoProcess(t)

		notice := toldOnce(t, rig, claim.RoleImplementer, sweep)
		if notice.Reason != unreadWords {
			t.Errorf("the notice says %q, want %q", notice.Reason, unreadWords)
		}
		wantWaiting(t, notice, map[claim.Role]bool{claim.RoleImplementer: false})
	})
}

type podUnreadAfterTheDriftRead struct {
	runtime.Runtime
	err   error
	reads atomic.Int64
}

func (r *podUnreadAfterTheDriftRead) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if r.reads.Add(1) == 1 {
		return r.Runtime.PodDrift(ctx, k)
	}
	return nil, r.err
}

const podUpdateDeployReset = `update claims
	set update_opened_at = $1, update_tasked_at = null, update_told_at = null
	where update_round like 'pod:%'`

func afterTheDeploy(t *testing.T, deploy time.Time, reset bool, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, roles...)
	rig.clockAt(deploy)
	if reset {
		if _, err := rig.pool.Exec(rig.ctx, podUpdateDeployReset, deploy); err != nil {
			t.Fatalf("reset the open pod round as the migration does: %v", err)
		}
	}
	return rig.restart()
}

>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
func leftByTheEarlierRelease(role claim.Role, answered bool) podUpdateRole {
	r := readyWorker(role)
	r.round, r.reasons, r.signalled = podUpdateRound, podUpdateDrift, answered
	return r
}

const podUpdateRereadWaitsLine = "supervise: the pod of this update round is held now the sweep has reached its replacement; nothing was replaced and the round stays open"

func answeredBeforeTheBound(t *testing.T, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, append([]podUpdateRole{readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)}, roles...)...)
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.settleAll()
	return rig
}

func TestPodUpdateWalkWaitsWhileAnAnsweredRolesMachineDecides(t *testing.T) {
	t.Parallel()
	rig := answeredBeforeTheBound(t)
	release := rig.holdInDecision(claim.RoleTester)
	rig.tick()
	release()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the tester's machine was deciding, want none", len(calls))
	}
	lines := loggedLines(t, rig.logs.String(), backgroundWaitLine)
	if len(lines) != 1 {
		t.Fatalf("the walk logged its hold %d times, want once: the deciding tester's machine holds the pod", len(lines))
	}
	wantField(t, lines[0], "deciding", claim.RoleTester)
	rig.awaitReplacement(1, "once the tester's machine has decided")
}

func TestPodUpdateLastWordRefusesWhileAnAnsweredRolesMachineDecides(t *testing.T) {
	t.Parallel()
	rig := answeredBeforeTheBound(t)
	var release func()
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		release = rig.holdInDecision(claim.RoleTester)
	})
	rig.tick()
	if release == nil {
		t.Fatal("the sweep did not reach the replacement: the walk did not hand it on")
	}
	release()
	if refused, made := len(rig.rt.CallsOf("ReplacePodNotDue")), len(rig.replacements()); refused != 1 || made != 0 {
		t.Fatalf("the last word refused %d and the runtime replaced %d, want 1 and 0: the deciding tester has not answered for a deletion", refused, made)
	}
	rig.wantRefusedUnderTurn(backgroundNotDueLine, fmt.Sprintf("the machine of %s is in a decision", holdName(t, claim.RoleTester)))
	rig.awaitReplacement(1, "once the tester's machine has decided")
}

func TestPodUpdateReplacementReadsAgainOverAnAnsweredRoleWhoseMachineDecides(t *testing.T) {
	t.Parallel()
	const first, second = "LEGION-1", "LEGION-2"
	rig := newLimitRig(t, first, second)
	logs := &syncBuffer{}
	rig.s.log = jsonLogger(logs)
	rig.tick()
	rig.awaitRounds("the first sweep", first, second)
	rig.answer(first)
	rig.answer(second)
	var release func()
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		release = rig.holdInDecision(second, claim.RoleArchitect)
	})
	rig.tick()
	if release == nil {
		t.Fatal("the sweep made no replacement: the walk handed neither issue on")
	}
	release()
	if n := len(rig.replacementsOf(rig.pods[first])); n != 1 {
		t.Fatalf("the pod of %s was replaced %d times, want once", first, n)
	}
	if refused, made := len(rig.rt.CallsOf("ReplacePodNotDue")), len(rig.replacementsOf(rig.pods[second])); refused != 0 || made != 0 {
		t.Fatalf("the runtime refused %d replacements and replaced the pod of %s %d times, want neither: its read again must not ask the runtime while its architect's machine decides", refused, second, made)
	}
	lines := loggedLines(t, logs.String(), podUpdateRereadWaitsLine)
	if len(lines) != 1 || lines[0]["issue"] != second {
		t.Fatalf("the read-again lines are %+v, want one of %s naming its architect alone, whose machine was deciding", lines, second)
	}
	wantField(t, lines[0], "deciding", claim.RoleArchitect)
	rig.sweepUntilReplaced(second)
}

func (r *podUpdateRig) deliveredInATurn(role claim.Role, id, task string) {
	r.t.Helper()
	token, conn := r.tokens[role], r.workers[role]
	before := len(conn.Prompts())
	r.handle(role, supervise.RequestDeliver{Claim: token, ID: id, Task: task})
	testwait.Eventually(r.t, "the "+string(role)+"'s task to reach its connection", func() bool { return len(conn.Prompts()) == before+1 })
	r.awaitClaim(role, "the task to be acknowledged", func(c supervise.Claim) bool {
		return c.Pending != nil && c.Pending.ID == id && !c.Pending.DeliveredAt.IsZero()
	})
	r.handle(role, supervise.StreamTurnStart{Claim: token})
	if c := r.claimOf(role); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ID != id || c.Pending.ConfirmedAt.IsZero() {
		r.t.Fatalf("the %s is %s holding %+v, want it in a turn of %s", role, c.State, c.Pending, id)
	}
}

func (r *podUpdateRig) dyingTurnEnds(role claim.Role, id string) {
	r.t.Helper()
	token := r.tokens[role]
	r.handle(role, supervise.StreamTurnEnd{Claim: token})
	r.handle(role, supervise.StreamPromptResult{Claim: token, DeliveryID: id, AgentInvoked: true, Status: "aborted"})
}

func (r *podUpdateRig) wantHeld(role claim.Role, id string, dying *fake.Conn) {
	r.t.Helper()
	if p := r.claimOf(role).Pending; p == nil || p.ID != id || p.ConfirmedAt.IsZero() {
		r.t.Fatalf("the %s holds %+v after its dying turn ended, want %s held confirmed for the relaunch", role, p, id)
	}
	if sent := dying.Prompts(); len(sent) != 1 {
		r.t.Fatalf("the %s's dying process was sent %+v, want the one prompt of its task", role, sent)
	}
}

func TestPodUpdateRefusesABusyMemberWhoseTaskArrivedAfterTheRead(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitRound(role, podUpdateRound)
	}
	rig.settleAll()
	group := []supervise.Claim{rig.claimOf(claim.RoleImplementer), rig.claimOf(claim.RoleTester)}
	if group[1].Pending != nil {
		t.Fatalf("the earlier read already holds a tester task: %+v", group[1].Pending)
	}

	rig.deliveredInATurn(claim.RoleTester, "outbox:43", "test work 2")
	release := rig.holdInDecision(claim.RoleTester)
	err := rig.s.holdRoundMembers(rig.ctx, podUpdateRound, "replacement-after-read", group)
	release()
	if !errors.Is(err, errReplacementNotDue) || !errors.Is(err, supervise.ErrMachineBusy) {
		t.Fatalf("the replacement using the earlier empty read returned %v, want a busy-member refusal", err)
	}

	rig.deliveredInATurn(claim.RoleImplementer, "outbox:42", "implement work 2")
}

<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
=======
// TestPodUpdateStallNoticeFollowsItsRoutingRow holds a round past its bound for three causes and
// counts the update-stalled notices each queues for the issue's architect. The routing table of
// INFRA-9487 makes two of them READ: the claims recording two pods while a replacement is in
// flight (row I32), whether the walk reads the two pods or the replacement reads them after the
// walk decided to replace, and a role's machine that is busy when the replacement tries to hold
// its process (row I36). The daemon logs each and tries again at the next sweep; no notice is
// queued. No process to replace the pod through (row I33) needs an act, so it still queues one
// notice.
func TestPodUpdateStallNoticeFollowsItsRoutingRow(t *testing.T) {
	t.Parallel()
	stalled := func(t *testing.T, rig *podUpdateRig) []record.Notice {
		t.Helper()
		var of []record.Notice
		for _, notice := range rig.notices() {
			if string(notice.Kind) == "update-stalled" {
				of = append(of, notice)
			}
		}
		return of
	}

	t.Run("I32 two pods past the bound queue no notice", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
		rig.reportsNothingRunning(claim.RoleImplementer)
		rig.reportsNothingRunning(claim.RoleTester)
		rig.settleAll()
		group := rig.snapshot()
		rig.displacedInto(claim.RoleTester, podUpdateReplacementPod)
		rig.settleAll()

		rig.clockAt(podUpdateBound)
		rig.s.reconcilePodUpdates(rig.ctx, group)
		rig.s.reconcilePodUpdates(rig.ctx, group)

		twoPods := loggedMessages(t, rig.logs.String(), backgroundTwoPodsLine)
		if len(twoPods) != 2 {
			t.Fatalf("two sweeps at the bound logged the two pods %d times, want 2: %+v", len(twoPods), twoPods)
		}
		for _, line := range twoPods {
			if line["round"] != podUpdateRound {
				t.Errorf("the two-pod line names round %v, want %s: %+v", line["round"], podUpdateRound, line)
			}
		}
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("the pod was replaced %d times with the issue's claims in two pods, want 0", len(calls))
		}
		if notices := stalled(t, rig); len(notices) != 0 {
			t.Fatalf("two sweeps past the bound queued %d update-stalled notices over two pods, want 0 (row I32 is READ): %+v", len(notices), notices)
		}
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("two sweeps past the bound queued %d architect notices over two pods, want 0: %+v", len(notices), notices)
		}
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
			t.Fatalf("the implementer is in round %q, want the round %s still open for the replacement in flight", c.UpdateRound, podUpdateRound)
		}
	})

	t.Run("I32 two pods read by the replacement after the walk queue no notice", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
		rig.reportsNothingRunning(claim.RoleImplementer)
		rig.reportsNothingRunning(claim.RoleTester)
		rig.settleAll()
		group := rig.snapshot()

		// reconcilePodUpdates walks the issues, then runs each replacement the walk decided. The
		// tester's process moves to the replacement pod between the two, so only the replacement's
		// own read of the claims finds two pods.
		rig.clockAt(podUpdateBound)
		decided := rig.s.walkPodUpdates(rig.ctx, group)
		if len(decided) != 1 || decided[0].round != podUpdateRound || decided[0].by != viaProcess {
			t.Fatalf("the walk at the bound decided %+v, want one replacement of round %s through a process", decided, podUpdateRound)
		}
		if lines := loggedMessages(t, rig.logs.String(), backgroundTwoPodsLine); len(lines) != 0 {
			t.Fatalf("the walk logged the two pods %d times, want 0: the claims were in one pod when it read them: %+v", len(lines), lines)
		}
		rig.displacedInto(claim.RoleTester, podUpdateReplacementPod)
		rig.settleAll()
		rig.s.replacePodForRound(rig.ctx, decided[0])

		const reachedLine = "supervise: the claims of this issue run in two pods now the sweep has reached this update round's replacement; nothing was replaced and the round stays open"
		reached := loggedMessages(t, rig.logs.String(), reachedLine)
		if len(reached) != 1 {
			t.Fatalf("the replacement logged the two pods %d times, want 1: %+v", len(reached), reached)
		}
		if reached[0]["round"] != podUpdateRound {
			t.Errorf("the two-pod line names round %v, want %s: %+v", reached[0]["round"], podUpdateRound, reached[0])
		}
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("the pod was replaced %d times with the issue's claims in two pods, want 0", len(calls))
		}
		if notices := stalled(t, rig); len(notices) != 0 {
			t.Fatalf("the replacement past the bound queued %d update-stalled notices over two pods, want 0 (row I32 is READ): %+v", len(notices), notices)
		}
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("the replacement past the bound queued %d architect notices over two pods, want 0: %+v", len(notices), notices)
		}
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
			t.Fatalf("the implementer is in round %q, want the round %s still open for the replacement in flight", c.UpdateRound, podUpdateRound)
		}
	})

	t.Run("I36 a busy machine past the bound queues no notice", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		rig.settleAll()

		rig.clockAt(podUpdateBound)
		release := rig.holdInDecision(claim.RoleImplementer)
		rig.tick()
		if refused, made := len(rig.notDue()), len(rig.replacements()); refused != 1 || made != 0 {
			t.Fatalf("at the bound the last word refused %d and the runtime replaced %d, want 1 and 0", refused, made)
		}

		rig.clockAt(podUpdateBound.Add(orphanSweepInterval))
		claims, err := snapshotClaims(rig.ctx, rig.st, rig.sup.project)
		if err != nil {
			t.Fatalf("read the claims for the sweep: %v", err)
		}
		swept := make(chan struct{})
		go func() {
			defer close(swept)
			rig.s.reconcilePodUpdates(rig.worker(), claims)
		}()
		testwait.Eventually(t, "the sweep a sweep interval past the bound to refuse the busy machine again or to end", func() bool {
			select {
			case <-swept:
				return true
			default:
				return len(rig.notDue()) >= 2
			}
		})
		release()
		testwait.Receive(t, "the sweep a sweep interval past the bound to end", swept)

		if refused, made := len(rig.notDue()), len(rig.replacements()); refused != 2 || made != 0 {
			t.Fatalf("the last word refused %d and the runtime replaced %d, want 2 and 0", refused, made)
		}
		busy := 0
		for _, line := range loggedMessages(t, rig.logs.String(), "supervise: this update round's replacement was no longer due when its pod's launch turn came; nothing was replaced and the round stays open") {
			if strings.Contains(fmt.Sprint(line["reason"]), "the claim's machine is busy") && line["round"] == podUpdateRound {
				busy++
			}
		}
		if busy != 2 {
			t.Fatalf("the daemon logged %d refusals of round %s naming the busy machine, want 2: the log keeps the evidence row I36 reads", busy, podUpdateRound)
		}
		if notices := stalled(t, rig); len(notices) != 0 {
			t.Fatalf("a sweep interval past the bound, the implementer's machine busy, %d update-stalled notices were queued, want 0 (row I36 is READ): %+v", len(notices), notices)
		}

		rig.awaitReplacement(1, "once the implementer's machine is free")
		if notices := stalled(t, rig); len(notices) != 0 {
			t.Fatalf("after the replacement %d update-stalled notices had been queued, want 0: %+v", len(notices), notices)
		}
	})

	t.Run("I33 no process to replace through still queues one notice", func(t *testing.T) {
		t.Parallel()
		rig, group := endedAfterTheSnapshot(t)
		rig.s.runtime = podWithoutIssueReplacer{Runtime: rig.rt}

		rig.clockAt(podUpdateBound.Add(-time.Minute))
		rig.s.reconcilePodUpdates(rig.ctx, group)
		if notices := stalled(t, rig); len(notices) != 0 {
			t.Fatalf("a minute before the bound %d update-stalled notices were queued, want 0: %+v", len(notices), notices)
		}

		rig.clockAt(podUpdateBound)
		for range 3 {
			rig.s.reconcilePodUpdates(rig.ctx, group)
		}
		notices := stalled(t, rig)
		if len(notices) != 1 {
			t.Fatalf("three sweeps from the bound queued %d update-stalled notices with no process in the pod, want 1 (row I33 is MOVE): %+v", len(notices), notices)
		}
		const want = "The bound of the update round is past. No claim of the issue records a process in the pod of the round. The daemon has no process to replace the pod through."
		if notices[0].Reason != want {
			t.Errorf("the notice says %q, want %q", notices[0].Reason, want)
		}
		if u := notices[0].Update; u == nil || u.Round != podUpdateRound || u.Pod != podUpdatePod {
			t.Errorf("the notice carries %+v, want round %s over pod %s", u, podUpdateRound, podUpdatePod)
		}
		wantWaiting(t, notices[0], map[claim.Role]bool{claim.RoleImplementer: false})
		if calls, byIssue := len(rig.replacements())+len(rig.notDue()), len(rig.byIssueAsks()); calls+byIssue != 0 {
			t.Fatalf("the runtime was asked to replace the pod %d times through a process and %d times by issue, want never", calls, byIssue)
		}
	})
}

// podWithoutIssueReplacer is the rig's runtime without runtime.IssuePodReplacer: it cannot replace
// a pod by issue, so a round with no process in its pod has no way to replace it.
type podWithoutIssueReplacer struct {
	runtime.Runtime
}

>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
func (r *podUpdateRig) wantRefusedUnderTurn(line, reason string) {
	r.t.Helper()
	refusals := loggedMessages(r.t, r.logs.String(), line)
	if len(refusals) != 1 {
		r.t.Fatalf("the refusal under the pod's launch turn was logged %d times, want once: %+v", len(refusals), refusals)
	}
	if got := fmt.Sprint(refusals[0]["reason"]); !strings.Contains(got, reason) {
		r.t.Errorf("the refusal's reason is %q, want it to hold %q", got, reason)
	}
}

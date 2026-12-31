package daemon

import (
	"context"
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
	podUpdateRefusedNotice = "supervise: tell the controller that an update round is held past its bound; telling again at the next sweep"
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

func wantNoRefusedNotice(t *testing.T, rig *podUpdateRig) {
	t.Helper()
	if refused := loggedLines(t, rig.logs.String(), podUpdateRefusedNotice); len(refused) != 0 {
		t.Fatalf("the store refused %d notices: %+v", len(refused), refused)
	}
}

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

func leftByTheEarlierRelease(role claim.Role, answered bool) podUpdateRole {
	r := readyWorker(role)
	r.round, r.reasons, r.signalled = podUpdateRound, podUpdateDrift, answered
	return r
}

const podUpdateWalkWaitsLine = "supervise: every worker of this update round had answered in the sweep's snapshot, and the fresh read finds one that has not answered or whose machine was deciding something; the replacement waits for the next sweep or for the round's bound"

const podUpdateRereadWaitsLine = "supervise: a worker of this update round has not answered, or its machine was deciding something, now the sweep has reached its replacement, and the round's bound has not come; nothing was replaced and the round stays open"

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
	lines := loggedLines(t, rig.logs.String(), podUpdateWalkWaitsLine)
	if len(lines) != 1 {
		t.Fatalf("the walk logged its wait %d times, want once: the walk must read the deciding tester as not having answered", len(lines))
	}
	if waiting := fmt.Sprint(lines[0]["waiting"]); waiting != fmt.Sprintf("[%s]", holdName(t, claim.RoleTester)) {
		t.Fatalf("the walk's wait names %s, want the tester alone, whose machine was deciding", waiting)
	}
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
	rig.wantRefusedUnderTurn(backgroundNotDueLine, fmt.Sprintf("%s has not answered it, or its machine was deciding something", holdName(t, claim.RoleTester)))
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
	wantField(t, lines[0], "waiting", claim.RoleArchitect)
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

func (r *podUpdateRig) wantRelaunchedWith(role claim.Role, task string) {
	r.t.Helper()
	r.displacedInto(role, podUpdateReplacementPod)
	relaunched := r.workers[role]
	testwait.Eventually(r.t, "the relaunched "+string(role)+" to be sent its task", func() bool { return len(relaunched.Prompts()) > 0 })
	file := "/sessions/" + string(role) + ".jsonl"
	resumed := false
	for _, call := range r.rt.CallsOf("Resume") {
		resumed = resumed || (call.Spec.Claim == r.tokens[role] && call.Spec.ResumeSessionFile == file)
	}
	if !resumed {
		r.t.Fatalf("the %s was relaunched by %+v, want a resume of its own session %s", role, r.rt.CallsOf("Resume"), file)
	}
	if pending := r.claimOf(role).Pending; pending == nil || !pending.Interrupted {
		r.t.Fatalf("the relaunched %s holds %+v, want its interrupted task", role, pending)
	}
	if sent := relaunched.Prompts(); len(sent) != 1 || !strings.HasSuffix(sent[0].Message, "\n\n"+task) {
		r.t.Fatalf("the relaunched %s was sent %+v, want its task %q once", role, sent, task)
	}
}

func TestPodUpdateHoldOfAFailedReplacementFollowsWhatItsActTook(t *testing.T) {
	t.Parallel()
	const task = "push work 2 and verify"
	worker := claim.RoleImplementer
	failedOver := func(t *testing.T, fail func(*podUpdateRig)) (*podUpdateRig, *fake.Conn) {
		t.Helper()
		rig := newPodUpdateRig(t, readyWorker(worker))
		conn := rig.workers[worker]
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(worker, podUpdateRound)
		rig.deliveredInATurn(worker, "outbox:42", task)
		fail(rig)
		rig.clockAt(podUpdateBound)
		rig.awaitReplacement(1, "for the one call, which failed")
		return rig, conn
	}

	t.Run("the suspension never landed", func(t *testing.T) {
		t.Parallel()
		rig, conn := failedOver(t, func(rig *podUpdateRig) { rig.rt.FailReplacePod(errors.New("the api server refused the suspension")) })
		token := rig.tokens[worker]
		rig.handle(worker, supervise.StreamTurnEnd{Claim: token})
		rig.handle(worker, supervise.StreamPromptResult{Claim: token, DeliveryID: "outbox:42", AgentInvoked: true, Status: "completed"})
		rig.wantHeld(worker, "outbox:42", conn)

		rig.rt.FailReplacePod(nil)
		if _, err := rig.s.finishReplacements(rig.ctx, rig.snapshot()); err != nil {
			t.Fatalf("read the act of the failed replacement: %v", err)
		}
		rig.awaitClaim(worker, "the released hold to retire the task of the turn that ended under it", func(c supervise.Claim) bool { return c.Pending == nil })
		rig.settleAll()
		if sent := conn.Prompts(); len(sent) != 1 {
			t.Fatalf("the implementer was sent %+v, want its task once: the turn that ended ran it", sent)
		}
	})

	t.Run("the suspension landed", func(t *testing.T) {
		t.Parallel()
		rig, dying := failedOver(t, func(rig *podUpdateRig) {
			rig.rt.FailReplacePodAfterItsSuspension(fmt.Errorf("wait for the pod of the suspended sandbox to go: %w", context.DeadlineExceeded))
		})
		rig.dyingTurnEnds(worker, "outbox:42")
		if _, err := rig.s.finishReplacements(rig.ctx, rig.snapshot()); err != nil {
			t.Fatalf("read the act of the replacement whose suspension landed: %v", err)
		}
		rig.awaitClaim(worker, "its round to end as the replacement whose suspension landed", func(c supervise.Claim) bool { return c.UpdateRound == "" })

		rig.wantHeld(worker, "outbox:42", dying)
		rig.wantRelaunchedWith(worker, task)
	})
}

func TestPodUpdateBoundHoldsEveryMemberOfThePodOrNone(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	tasks := map[claim.Role][2]string{
		claim.RoleImplementer: {"outbox:42", "implement work 2"},
		claim.RoleTester:      {"outbox:43", "test work 2"},
	}
	dying := map[claim.Role]*fake.Conn{}
	rig.drifts(podUpdateDrift)
	rig.tick()
	for role, task := range tasks {
		rig.awaitRound(role, podUpdateRound)
		dying[role] = rig.workers[role]
		rig.deliveredInATurn(role, task[0], task[1])
	}

	rig.clockAt(podUpdateBound)
	release := rig.holdInDecision(claim.RoleTester)
	rig.tick()
	release()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the tester's machine decided over its task's turn, want none", len(calls))
	}
	if refused := rig.notDue(); len(refused) == 0 {
		t.Fatalf("the last word refused nothing while the tester's machine decided, want the replacement refused")
	}

	rig.awaitReplacement(1, "once the tester's machine has decided")
	for role, task := range tasks {
		rig.dyingTurnEnds(role, task[0])
	}
	rig.settleAll()
	for role, task := range tasks {
		rig.wantHeld(role, task[0], dying[role])
		rig.wantRelaunchedWith(role, task[1])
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

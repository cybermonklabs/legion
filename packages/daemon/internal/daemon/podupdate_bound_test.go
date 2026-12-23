package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	podUpdateReplacedLine  = "supervise: the pod of this update round is replaced and the round is over"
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

func wantWaiting(t *testing.T, notice record.ControllerNotice, want map[claim.Role]bool) {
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

func TestPodUpdateSuspensionHoldsThePodPastTheBoundUntilTheOperatorResumes(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.suspendByOperator(claim.RoleTester)

	for _, at := range []time.Duration{0, time.Minute, time.Hour} {
		rig.clockAt(podUpdateBound.Add(at))
		rig.tick()
		rig.tick()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("at %s, past the bound %s, the pod was replaced %d times under the operator's suspension of the tester",
				rig.clock.Now(), podUpdateBound, len(calls))
		}
		if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || podOf(c.Locator) != podUpdatePod {
			t.Fatalf("at %s the implementer = round %q in pod %q, want the round open over the pod it runs in", rig.clock.Now(), c.UpdateRound, podOf(c.Locator))
		}
	}
	if notices := rig.notices(); len(notices) != 1 || !strings.Contains(notices[0].Reason, "An operator suspended") {
		t.Fatalf("the controller was told %+v, want one notice naming the operator's suspension", notices)
	}

	rig.resumeInPod(claim.RoleTester)

	rig.awaitReplacement(1, "once the operator resumed the tester, past the bound")
	bounded := loggedLines(t, rig.logs.String(), podUpdateBoundLine)
	if len(bounded) != 1 {
		t.Fatalf("the bounded end was logged %d times, want once: %+v", len(bounded), bounded)
	}
	wantField(t, bounded[0], "answered", claim.RoleImplementer)
	wantField(t, bounded[0], "unanswered", claim.RoleTester)
}

func TestPodUpdateBoundLineIsNotWrittenWhenTheAnswersEndARoundPastItsBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.suspendByOperator(claim.RoleTester)

	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.tick()
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at %s, past the bound, the pod was replaced %d times under the operator's suspension of the tester", rig.clock.Now(), len(calls))
	}

	rig.resumeInPod(claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.awaitReplacement(1, "once the operator resumed the tester, past the bound, with every claim answered")

	replaced := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(replaced) != 1 {
		t.Fatalf("the replacement was logged %d times, want once: %+v", len(replaced), replaced)
	}
	if at := replaced[0]["atTheBound"]; at != false {
		t.Fatalf("the replacement line says atTheBound=%v, want false: every claim had answered and no turn ran", at)
	}
	if bounded := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(bounded) != 0 {
		t.Fatalf("the sweep logged a bounded end %+v for a round its answers ended", bounded)
	}
}

func TestPodUpdateSuspensionOfTheOnlyClaimHoldsThePodPastTheBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()
	rig.clockAt(podUpdateBound.Add(time.Hour))

	group := rig.snapshot()
	rig.suspendByOperator(claim.RoleImplementer)
	rig.s.walkNow(rig.ctx, group)
	rig.tick()
	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at %s, an hour past the bound, the pod was replaced %d times under the operator's suspension of its only claim", rig.clock.Now(), len(calls))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the suspended claim's round = %q, want it still open: only the operator's resume ends this wait", c.UpdateRound)
	}
	notices := rig.notices()
	if len(notices) != 1 || !strings.Contains(notices[0].Reason, "An operator suspended") {
		t.Fatalf("the controller was told %+v, want one notice naming the operator's suspension", notices)
	}
	wantWaiting(t, notices[0], map[claim.Role]bool{claim.RoleImplementer: false})
	wantNoRefusedNotice(t, rig)
}

func TestPodUpdateEndsTheRoundOfAnOperatorsSuspensionWhenItsPodIsGone(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()
	rig.clockAt(podUpdateBound.Add(time.Hour))

	group := rig.snapshot()
	rig.suspendByOperator(claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleImplementer); !c.RuleHolds() {
		t.Fatalf("the suspended implementer = %s held by %q, want an operator's hold", c.State, c.SuspensionHeldBy)
	}
	rig.s.runtime = &podGoneAfterTheDriftRead{Runtime: rig.rt}
	rig.s.walkNow(rig.ctx, group)

	rig.awaitClaim(claim.RoleImplementer, "its round to end with the pod that is not there",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	messages := rig.messages()
	if len(messages) != 1 || !strings.Contains(messages[0], "The pod that ran this issue's roles is gone") ||
		!strings.Contains(messages[0], string(claim.RoleImplementer)) {
		t.Fatalf("the issue was written %q, want one message that its pod went and its implementer lost what it had not pushed", messages)
	}

	rig.tick()
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times for a pod that is not there", len(calls))
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round that ended with its pod", notices)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" || c.State != supervise.StateSuspended {
		t.Fatalf("the implementer after the sweeps = %s in round %q, want it suspended in no round", c.State, c.UpdateRound)
	}
}

func TestPodUpdateEndsTheRoundOfAnOperatorsSuspensionWhenAnotherPodIsInItsPlace(t *testing.T) {
	t.Parallel()
	const overAGonePod = "supervise: the pod this issue's update round was opened over is gone; the round is over"
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()
	rig.suspendByOperator(claim.RoleImplementer)
	rig.displacedInto(claim.RoleTester, podUpdateReplacementPod)
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); !c.RuleHolds() || c.LeftPodRound(podUpdateRound) {
		t.Fatalf("the suspended implementer = %s held by %q, left the round %t; want an operator's hold on a member of the round",
			c.State, c.SuspensionHeldBy, c.LeftPodRound(podUpdateRound))
	}
	rig.clockAt(podUpdateBound.Add(time.Hour))

	rig.tick()

	if lines := loggedLines(t, rig.logs.String(), overAGonePod); len(lines) != 1 {
		t.Fatalf("the sweep ended the round over a gone pod %d times, want once: %+v", len(lines), lines)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round whose pod another one has replaced", notices)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q; every worker of the round had answered before its pod went", messages)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times for a pod that is already gone", len(calls))
	}
	for _, role := range roles {
		rig.awaitClaim(role, "its round to end over the pod that is gone",
			func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
}

func TestPodUpdateTellsAPodlessRoundAnOperatorHoldsOncePastItsBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()
	rig.suspendByOperator(claim.RoleImplementer)

	rig.clockAt(podUpdateBound.Add(-time.Minute))
	rig.tick()
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("at %s, before the bound %s, the controller was told %+v of a podless round", rig.clock.Now(), podUpdateBound, notices)
	}

	rig.clockAt(podUpdateBound)
	rig.tick()
	notices := rig.notices()
	if len(notices) != 1 {
		t.Fatalf("at the bound %s the controller was told %d times of a podless round an operator holds, want once: %+v", podUpdateBound, len(notices), notices)
	}
	for _, want := range []string{"No claim of this issue records a process in a pod", "An operator suspended", string(claim.RoleImplementer)} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, want it to say %q", notices[0].Reason, want)
		}
	}
	wantWaiting(t, notices[0], map[claim.Role]bool{claim.RoleImplementer: false})

	rig.clockAt(podUpdateBound.Add(time.Hour))
	rig.tick()
	if after := rig.notices(); len(after) != 1 {
		t.Fatalf("an hour past the bound the controller has been told %d times of the round, want the one notice at the bound: %+v", len(after), after)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the suspended claim's round = %q, want it still open: only the operator's resume ends this wait", c.UpdateRound)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times with no claim recording it", len(calls))
	}
	wantNoRefusedNotice(t, rig)
}

func TestPodUpdateSuspensionInTheLaunchTurnRefusesTheReplacement(t *testing.T) {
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
		rig.handle(claim.RoleTester, supervise.RequestSuspend{Claim: rig.tokens[claim.RoleTester], By: supervise.SuspendedByOperator})
		rig.awaitClaim(claim.RoleTester, "the operator's suspension to land", func(c supervise.Claim) bool {
			return c.State == supervise.StateSuspended && c.RuleHolds()
		})
	})
	testwait.Eventually(t, "the replacement to wait for the pod's launch turn", func() bool {
		if !held {
			rig.tick()
		}
		return held
	})

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at %s, the bound, the pod was replaced %d times under an operator's suspension", rig.clock.Now(), len(calls))
	}
	if refused := rig.notDue(); len(refused) != 1 {
		t.Fatalf("the last word refused the replacement %d times, want once: it reads the operator's hold", len(refused))
	}
	refusals := loggedMessages(t, rig.logs.String(), backgroundNotDueLine)
	naming := 0
	for _, refusal := range refusals {
		if strings.Contains(fmt.Sprint(refusal["reason"]), "an operator's suspension holds tester") {
			naming++
		}
	}
	if naming != 1 {
		t.Errorf("the refusal was logged %+v, want one line whose reason names the operator's suspension of the tester", refusals)
	}
	completions := loggedMessages(t, rig.logs.String(), "supervise: pod update replacement operation completed")
	refusedOperations := 0
	for _, completion := range completions {
		if completion["outcome"] == "refused" {
			refusedOperations++
		}
	}
	if refusedOperations != 1 {
		t.Errorf("the replacement operation's completion was logged %+v, want one line whose outcome is refused, for the refusal", completions)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the implementer's round = %q, want it left open", c.UpdateRound)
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

func suspendedAfterTheSnapshot(t *testing.T, by supervise.SuspendSource) (*podUpdateRig, []supervise.Claim) {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()
	group := rig.snapshot()
	rig.suspendBy(claim.RoleImplementer, by)
	return rig, group
}

func TestPodUpdateBoundToldOnceOfARoundWithNoProcessInItsPod(t *testing.T) {
	t.Parallel()
	t.Run("replaced by issue and told nothing", func(t *testing.T) {
		rig, group := suspendedAfterTheSnapshot(t, supervise.SuspendedByDaemon)
		rig.clockAt(podUpdateBound.Add(-time.Minute))
		rig.s.walkNow(rig.ctx, group)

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
			t.Fatalf("the issue was written %q after two more sweeps, want nothing: the pod's launcher read the workspace before the replacement and found nothing", messages)
		}
	})

	t.Run("a refused replacement by issue is told once at the bound", func(t *testing.T) {
		rig, group := suspendedAfterTheSnapshot(t, supervise.SuspendedByDaemon)
		refused := errors.New("the API server refused the Sandbox's suspension")
		rig.rt.FailReplaceIssuePod(refused)

		rig.clockAt(podUpdateBound.Add(-time.Minute))
		rig.s.walkNow(rig.ctx, group)
		if notices := rig.notices(); len(notices) != 0 {
			t.Fatalf("at %s, a minute before the bound, the controller was told %+v", rig.clock.Now(), notices)
		}

		rig.clockAt(podUpdateBound)
		rig.s.walkNow(rig.ctx, group)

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

	toldOnce := func(t *testing.T, rig *podUpdateRig, role claim.Role, sweep func()) record.ControllerNotice {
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
	withNoProcess := func(t *testing.T, by supervise.SuspendSource) (*podUpdateRig, func()) {
		rig, group := suspendedAfterTheSnapshot(t, by)
		return rig, func() {
			rig.s.runtime = &podUnreadAfterTheDriftRead{Runtime: rig.rt, err: unread}
			rig.s.walkNow(rig.ctx, group)
		}
	}
	heldInstead := func(t *testing.T, notice record.ControllerNotice, role claim.Role) {
		t.Helper()
		for _, want := range []string{"An operator suspended", string(role)} {
			if !strings.Contains(notice.Reason, want) {
				t.Errorf("the notice says %q, want it to say %q: the operator's hold is told in the unread pod's place", notice.Reason, want)
			}
		}
	}

	t.Run("alone", func(t *testing.T) {
		rig := opened(t)
		rig.rt.FailPodDrift(unread)

		notice := toldOnce(t, rig, claim.RoleImplementer, rig.tick)
		if want := unreadPodReason(); notice.Reason != want {
			t.Errorf("the notice says %q, want %q", notice.Reason, want)
		}
		wantWaiting(t, notice, map[claim.Role]bool{claim.RoleImplementer: true, claim.RoleTester: false})
	})

	t.Run("beside an operator's hold", func(t *testing.T) {
		rig := opened(t)
		rig.suspendByOperator(claim.RoleTester)
		rig.rt.FailPodDrift(unread)

		notice := toldOnce(t, rig, claim.RoleImplementer, rig.tick)
		heldInstead(t, notice, claim.RoleTester)
		wantWaiting(t, notice, map[claim.Role]bool{claim.RoleImplementer: true, claim.RoleTester: false})
	})

	t.Run("alone, with no process in the pod", func(t *testing.T) {
		rig, sweep := withNoProcess(t, supervise.SuspendedByDaemon)

		notice := toldOnce(t, rig, claim.RoleImplementer, sweep)
		if want := unreadPodReason(); notice.Reason != want {
			t.Errorf("the notice says %q, want %q", notice.Reason, want)
		}
		wantWaiting(t, notice, map[claim.Role]bool{claim.RoleImplementer: false})
	})

	t.Run("beside an operator's hold, with no process in the pod", func(t *testing.T) {
		rig, sweep := withNoProcess(t, supervise.SuspendedByOperator)

		notice := toldOnce(t, rig, claim.RoleImplementer, sweep)
		heldInstead(t, notice, claim.RoleImplementer)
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

func leftByTheEarlierRelease(role claim.Role, answered bool) podUpdateRole {
	r := readyWorker(role)
	r.round, r.reasons, r.signalled = podUpdateRound, podUpdateDrift, answered
	return r
}

func (r *podUpdateRig) wantAsked(deploy time.Time, want map[claim.Role]int) {
	r.t.Helper()
	asked := map[claim.Role]int{}
	for _, ask := range r.asks() {
		asked[ask.Role]++
		if text := supervise.UpdateTask(podUpdateRound, recordedReasons(podUpdateDrift), deploy.Add(podUpdateGrace)); ask.Text != text {
			r.t.Errorf("the ask to the %s says:\n%s\nwant the end at the deploy plus the grace:\n%s", ask.Role, ask.Text, text)
		}
	}
	for role, n := range want {
		if asked[role] != n {
			r.t.Errorf("the %s was asked %d times after the deploy, want %d", role, asked[role], n)
		}
	}
}

func TestPodUpdateRoundOpenAtTheDeployStartsItsBoundAndItsAskAgain(t *testing.T) {
	t.Parallel()
	deploy := podUpdateStart.Add(3 * time.Hour)
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, tc := range []struct {
		name  string
		reset bool
	}{
		{name: "the migration resets the round", reset: true},
		{name: "the round keeps the clock the earlier release left", reset: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := afterTheDeploy(t, deploy, tc.reset,
				leftByTheEarlierRelease(claim.RoleImplementer, false), leftByTheEarlierRelease(claim.RoleTester, false))
			for _, role := range roles {
				c := next.claimOf(role)
				if c.UpdateRound != podUpdateRound || c.UpdateOpenedAt == nil {
					t.Fatalf("the %s after the deploy = %+v, want the open round read back from the store", role, c)
				}
				if tc.reset && (!c.UpdateOpenedAt.Equal(deploy) || c.UpdateTaskedAt != nil) {
					t.Fatalf("the %s after the reset opened at %v and asked at %v, want opened at the deploy %s and not asked", role, c.UpdateOpenedAt, c.UpdateTaskedAt, deploy)
				}
			}
			next.drifts(podUpdateDrift)

			if !tc.reset {
				next.awaitReplacement(1, "at the first sweep, over the clock the earlier release left")
				if asks := next.asks(); len(asks) != 0 {
					t.Fatalf("the sweep asked %+v, want no ask: each claim holds the earlier release's task mark", asks)
				}
				return
			}
			next.tick()
			for _, role := range roles {
				next.awaitAsked(role, podUpdateRound)
			}
			for range 3 {
				next.tick()
			}
			next.wantAsked(deploy, map[claim.Role]int{claim.RoleImplementer: 1, claim.RoleTester: 1})
			if calls := next.replacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times after the deploy, want none before the new bound %s", len(calls), deploy.Add(podUpdateGrace))
			}
		})
	}
}

func TestPodUpdateRoundOpenAtTheDeployKeepsItsAnswerAndAsksOnlyTheUnanswered(t *testing.T) {
	t.Parallel()
	deploy := podUpdateStart.Add(3 * time.Hour)
	failed := podUpdateRole{role: claim.RolePlanner, state: supervise.StateFailed, session: true,
		contract: readyWorker(claim.RolePlanner).contract, round: podUpdateRound, reasons: podUpdateDrift}
	next := afterTheDeploy(t, deploy, true,
		leftByTheEarlierRelease(claim.RoleImplementer, false), leftByTheEarlierRelease(claim.RoleTester, true), failed)
	if c := next.claimOf(claim.RoleTester); c.UpdateRound != podUpdateRound || c.UpdateSignalledAt == nil {
		t.Errorf("the tester after the deploy is in round %q with answer %v, want round %s and the answer it gave the earlier release", c.UpdateRound, c.UpdateSignalledAt, podUpdateRound)
	}
	if c := next.claimOf(claim.RolePlanner); c.State != supervise.StateFailed || c.UpdateRound != podUpdateRound {
		t.Fatalf("the planner after the deploy = %s in round %q, want it failed in the open round", c.State, c.UpdateRound)
	}
	clocks := next.replacementClocks()
	next.drifts(podUpdateDrift)

	next.tick()
	next.awaitAsked(claim.RoleImplementer, podUpdateRound)
	for range 3 {
		next.tick()
	}
	next.wantAsked(deploy, map[claim.Role]int{claim.RoleImplementer: 1, claim.RoleTester: 0, claim.RolePlanner: 0})
	if calls := next.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the implementer had not answered, want none before the new bound %s", len(calls), deploy.Add(podUpdateGrace))
	}

	next.signal(claim.RoleImplementer, "a1b2c3d")
	next.awaitReplacement(1, "once the one role the deploy asked has answered")
	for _, at := range clocks() {
		if !at.Before(deploy.Add(podUpdateGrace)) {
			t.Fatalf("the pod was replaced at %s, want before the new bound %s: the tester's answer stands and the planner is failed", at, deploy.Add(podUpdateGrace))
		}
	}
}

func TestPodUpdateRoundOpenAtTheDeployAsksNoRoleThatAnsweredWhileItsMachineDecides(t *testing.T) {
	t.Parallel()
	deploy := podUpdateStart.Add(3 * time.Hour)
	next := afterTheDeploy(t, deploy, true,
		leftByTheEarlierRelease(claim.RoleImplementer, false), leftByTheEarlierRelease(claim.RoleTester, true))
	if c := next.claimOf(claim.RoleTester); c.UpdateSignalledAt == nil || c.UpdateTaskedAt != nil {
		t.Fatalf("the tester after the deploy answered at %v and was asked at %v, want the earlier release's answer and no ask mark", c.UpdateSignalledAt, c.UpdateTaskedAt)
	}
	next.drifts(podUpdateDrift)

	next.tick()
	next.awaitAsked(claim.RoleImplementer, podUpdateRound)
	next.settleAll()
	release := next.holdInDecision(claim.RoleTester)
	next.tick()
	release()
	for range 2 {
		next.tick()
	}
	next.wantAsked(deploy, map[claim.Role]int{claim.RoleImplementer: 1, claim.RoleTester: 0})
}

func TestPodUpdateBoundLineIsNotWrittenWhenTheRuntimeFindsNoPodToReplace(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.clockAt(podUpdateBound)
	rig.rt.FindNoPodToReplace(true)

	testwait.Eventually(t, "the replacement to reach a runtime that finds no pod", func() bool {
		if len(rig.rt.CallsOf("ReplacePodNoPod")) > 0 {
			return true
		}
		rig.tick()
		return len(rig.rt.CallsOf("ReplacePodNoPod")) > 0
	})
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times by a runtime that found no pod, want none", len(calls))
	}
	if lines := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(lines) != 0 {
		t.Fatalf("the sweep logged a bounded end %+v, want none: the runtime found no pod and replaced nothing", lines)
	}
	if ended := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(ended) != 1 || ended[0]["atTheBound"] != false {
		t.Fatalf("the round's end was logged %+v, want one line that no bound made", ended)
	}
}

func TestPodUpdateBoundLineIsNotWrittenForAnAnswerReadWhileItsMachineDecides(t *testing.T) {
	t.Parallel()
	rig := answeredBeforeTheBound(t)
	rig.clockAt(podUpdateBound)

	release := rig.holdInDecision(claim.RoleTester)
	rig.tick()
	release()
	rig.awaitReplacement(1, "once the tester's machine can be held")

	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("the pod was replaced %d times by the sweep at the bound, want once", len(calls))
	}
	if lines := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(lines) != 0 {
		t.Fatalf("the sweep logged a bounded end %+v, want none: every role had answered", lines)
	}
	if ended := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(ended) != 1 || ended[0]["atTheBound"] != false {
		t.Fatalf("the round's end was logged %+v, want one line that no bound made", ended)
	}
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

func TestPodUpdateReadsTheWorkspaceOverAnAnswerReadWhileItsMachineDecides(t *testing.T) {
	t.Parallel()
	rig := answeredBeforeTheBound(t, suspendedRole(claim.RolePlanner, supervise.SuspendedByDaemon))
	rig.clockAt(podUpdateBound)
	release := rig.holdInDecision(claim.RoleTester)
	rig.tick()
	if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) == 0 {
		t.Fatal("the sweep skipped the workspace read while the tester's machine was busy")
	}
	release()
	rig.awaitReplacement(1, "once the tester's machine can be held")
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %d times, want once: %+v", len(lines), lines)
	}
	if lines[0]["atTheBound"] != false || lines[0]["workspaceRead"] != "found no work" {
		t.Fatalf("the replacement's line is %+v, want atTheBound=false and a read that found no work: every role the round asks had answered", lines[0])
	}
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

func TestPodUpdateAsksAClaimOnceItsAgentIsReady(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleTester, state: supervise.StateSuspended, session: true,
			contract: readyWorker(claim.RoleTester).contract, suspendedBy: supervise.SuspendedByOperator},
	)
	rig.drifts(podUpdateDrift)
	asksOf := func() map[claim.Role]int {
		asked := map[claim.Role]int{}
		for _, ask := range rig.asks() {
			asked[ask.Role]++
		}
		return asked
	}

	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	for range 3 {
		rig.tick()
	}
	if n := asksOf()[claim.RoleTester]; n != 0 {
		t.Fatalf("the suspended tester was asked %d times, want never while it has no live session", n)
	}
	if c := rig.claimOf(claim.RoleTester); c.UpdateTaskedAt != nil {
		t.Fatalf("the suspended tester records an ask at %v, want no mark: a mark here is an ask it never gets", c.UpdateTaskedAt)
	}

	rig.resumeInPod(claim.RoleTester)
	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	for range 3 {
		rig.tick()
	}
	asked := asksOf()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if asked[role] != 1 {
			t.Errorf("the %s was asked %d times, want once", role, asked[role])
		}
	}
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

func TestPodUpdateBoundKeepsTheTaskOfTheTurnItCutsOffForTheRelaunch(t *testing.T) {
	t.Parallel()
	const task = "push work 2 and verify"
	worker := claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	dying := rig.workers[worker]
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.deliveredInATurn(worker, "outbox:42", task)

	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound, over the implementer's turn")
	rig.dyingTurnEnds(worker, "outbox:42")
	rig.awaitClaim(worker, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })

	rig.wantHeld(worker, "outbox:42", dying)
	rig.wantRelaunchedWith(worker, task)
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
		if _, err := rig.s.finishNow(rig.ctx, rig.snapshot()); err != nil {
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
		if _, err := rig.s.finishNow(rig.ctx, rig.snapshot()); err != nil {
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

func TestPodUpdateTellsTheControllerWhenABusyMachineHoldsTheRoundPastItsBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()

	rig.clockAt(podUpdateBound)
	release := rig.holdInDecision(claim.RoleImplementer)
	rig.tick()
	if refused, made, told := len(rig.notDue()), len(rig.replacements()), len(rig.notices()); refused != 1 || made != 0 || told != 0 {
		t.Fatalf("at the bound the last word refused %d, the runtime replaced %d and the controller was told %d times, want 1, 0 and 0: the sweep waits one sweep for a busy member", refused, made, told)
	}

	rig.clockAt(podUpdateBound.Add(orphanSweepInterval))
	claims, err := snapshotClaims(rig.ctx, rig.st, rig.sup.project)
	if err != nil {
		t.Fatalf("read the claims for the sweep: %v", err)
	}
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		rig.s.walkNow(rig.worker(), claims)
	}()
	testwait.Eventually(t, "the sweep a sweep interval past the bound to tell the controller or to end", func() bool {
		select {
		case <-swept:
			return true
		default:
			return len(rig.notices()) > 0
		}
	})
	release()
	testwait.Receive(t, "the sweep a sweep interval past the bound to end", swept)

	notices := rig.notices()
	if len(notices) != 1 {
		t.Fatalf("a sweep interval past the bound, the implementer's machine still deciding, the controller was told %d times, want once", len(notices))
	}
	if refused, made := len(rig.notDue()), len(rig.replacements()); refused != 2 || made != 0 {
		t.Fatalf("the last word refused %d and the runtime replaced %d, want 2 and 0", refused, made)
	}
	for _, want := range []string{boundPastReason, "deciding", "the claim's machine is busy"} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, want it to say %q", notices[0].Reason, want)
		}
	}

	rig.awaitReplacement(1, "once the implementer's machine is free")
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("after the replacement the controller had been told %d times, want once per round", len(notices))
	}
}

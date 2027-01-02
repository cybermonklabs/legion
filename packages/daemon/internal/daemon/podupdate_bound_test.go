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

func leftByTheEarlierRelease(role claim.Role) podUpdateRole {
	r := readyWorker(role)
	r.round, r.reasons = podUpdateRound, podUpdateDrift
	return r
}

const podUpdateRereadWaitsLine = "supervise: the pod of this update round is held now the sweep has reached its replacement; nothing was replaced and the round stays open"

func roundOpenOnReadyWorkers(t *testing.T, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, append([]podUpdateRole{readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)}, roles...)...)
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.settleAll()
	return rig
}

func TestPodUpdateWalkWaitsWhileARolesMachineDecides(t *testing.T) {
	t.Parallel()
	rig := roundOpenOnReadyWorkers(t)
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

func TestPodUpdateLastWordRefusesWhileARolesMachineDecides(t *testing.T) {
	t.Parallel()
	rig := roundOpenOnReadyWorkers(t)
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
		t.Fatalf("the last word refused %d and the runtime replaced %d, want 1 and 0: the tester decides", refused, made)
	}
	rig.wantRefusedUnderTurn(backgroundNotDueLine, fmt.Sprintf("the machine of %s is in a decision", holdName(t, claim.RoleTester)))
	rig.awaitReplacement(1, "once the tester's machine has decided")
}

func TestPodUpdateReplacementReadsAgainOverARoleWhoseMachineDecides(t *testing.T) {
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

func TestPodUpdateRefusesABusyMemberWhoseTurnStartedAfterTheRead(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitRound(role, podUpdateRound)
	}
	rig.settleAll()
	group := []supervise.Claim{rig.claimOf(claim.RoleImplementer), rig.claimOf(claim.RoleTester)}

	rig.envoyTurn(claim.RoleTester)
	release := rig.holdInDecision(claim.RoleTester)
	err := rig.s.holdRoundMembers(rig.ctx, podUpdateRound, "replacement-after-read", group)
	release()
	if !errors.Is(err, errReplacementNotDue) || !errors.Is(err, supervise.ErrMachineBusy) {
		t.Fatalf("the replacement using the earlier idle read returned %v, want a busy-member refusal", err)
	}

	rig.envoyTurn(claim.RoleImplementer)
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

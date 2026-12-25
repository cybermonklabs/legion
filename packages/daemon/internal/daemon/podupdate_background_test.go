package daemon

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	backgroundWaitLine    = "supervise: every worker of this update round has answered and no turn runs; the replacement waits for the background work its roles report, or for the round's bound"
	backgroundTwoPodsLine = "supervise: the claims of this issue run in two pods now; this round's replacement waits for the one in flight"
	backgroundNotDueLine  = "supervise: this update round's replacement was no longer due when its pod's launch turn came; nothing was replaced and the round stays open"
)

func (r *podUpdateRig) answersWithoutReport(role claim.Role, head string) {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	testwait.Returns(r.t, "the "+string(role)+"'s machine's decisions in flight to end", m.Wait)
	c := r.claimOf(role)
	if err := m.Handle(r.ctx, supervise.PodUpdateSignalled{
		Claim: c.Token, Generation: c.Generation, Session: c.Session, Round: c.UpdateRound, Head: head,
	}); err != nil {
		r.t.Fatalf("%s answered the update round: %v", role, err)
	}
}

func (r *podUpdateRig) openRoundAnsweredBy(roles ...claim.Role) {
	r.t.Helper()
	r.drifts(podUpdateDrift)
	r.tick()
	for _, role := range roles {
		r.awaitRound(role, podUpdateRound)
	}
	for _, role := range roles {
		r.answersWithoutReport(role, "a1b2c3d")
	}
}

func (r *podUpdateRig) sweepSettled() {
	r.t.Helper()
	r.settleAll()
	r.tick()
}

func heldLines(t *testing.T, rig *podUpdateRig) []map[string]any {
	t.Helper()
	lines := loggedMessages(t, rig.logs.String(), backgroundWaitLine)
	for _, line := range lines {
		if line["issue"] != podUpdateIssue || line["round"] != podUpdateRound {
			t.Errorf("the hold's line is %+v, want it of issue %s and round %s", line, podUpdateIssue, podUpdateRound)
		}
		for _, field := range []string{"working", "unanswered"} {
			if _, present := line[field]; present {
				t.Errorf("the hold's line carries %s, want no list but the hold's own: %+v", field, line)
			}
		}
	}
	return lines
}

func backgroundOf(line map[string]any) map[string][]string {
	field, _ := line["background"].(map[string]any)
	named := make(map[string][]string, len(field))
	for role, kinds := range field {
		listed, _ := kinds.([]any)
		named[role] = make([]string, len(listed))
		for i, kind := range listed {
			named[role][i] = fmt.Sprint(kind)
		}
	}
	return named
}

func unreportedOf(line map[string]any) []string {
	listed, _ := line["unreported"].([]any)
	names := make([]string, len(listed))
	for i, role := range listed {
		names[i] = fmt.Sprint(role)
	}
	return names
}

func wantHold(t *testing.T, line map[string]any, background map[claim.Role][]string, unreported ...claim.Role) {
	t.Helper()
	if _, present := line["background"]; present != (len(background) > 0) {
		t.Errorf("the line carries background=%t, want it only where it names a role (%v): %+v", present, background, line)
	}
	if _, present := line["unreported"]; present != (len(unreported) > 0) {
		t.Errorf("the line carries unreported=%t, want it only where it names a role (%v): %+v", present, unreported, line)
	}
	want := make(map[string][]string, len(background))
	for role, kinds := range background {
		want[holdName(t, role)] = kinds
	}
	if got := backgroundOf(line); !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Errorf("the line's background = %v, want %v: %+v", got, want, line)
	}
	wantUnreported := make([]string, len(unreported))
	for i, role := range unreported {
		wantUnreported[i] = holdName(t, role)
	}
	if got := unreportedOf(line); !slices.Equal(got, wantUnreported) {
		t.Errorf("the line's unreported = %v, want %v: %+v", got, wantUnreported, line)
	}
}

func holdLinesNaming(t *testing.T, rig *podUpdateRig, role claim.Role) []map[string]any {
	t.Helper()
	var naming []map[string]any
	for _, line := range loggedLines(t, rig.logs.String(), holdName(t, role)) {
		_, background := backgroundOf(line)[holdName(t, role)]
		if background || slices.Contains(unreportedOf(line), holdName(t, role)) {
			naming = append(naming, line)
		}
	}
	return naming
}

func TestPodUpdateBackgroundSubagentHoldsTheRoundBeforeItsBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsBackgroundWork(claim.RoleImplementer, "subagent")
	rig.reportsNothingRunning(claim.RoleTester)

	for _, at := range []time.Duration{0, podUpdateGrace / 2, podUpdateGrace - time.Minute} {
		rig.clockAt(podUpdateStart.Add(at))
		rig.sweepSettled()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("at %s, before the bound %s, the pod was replaced %d times while the implementer's report named a subagent that runs",
				rig.clock.Now(), podUpdateBound, len(calls))
		}
	}

	lines := heldLines(t, rig)
	if len(lines) == 0 {
		t.Fatal("the sweep logged no line of the hold, want each sweep to name the implementer and its subagent")
	}
	for _, line := range lines {
		wantHold(t, line, map[claim.Role][]string{claim.RoleImplementer: {"subagent"}})
	}
}

func TestPodUpdateBackgroundReportOfNothingRunningEndsTheRoundAtTheNextSweep(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	clocks := rig.replacementClocks()
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsBackgroundWork(claim.RoleImplementer, "subagent")
	rig.reportsNothingRunning(claim.RoleTester)

	rig.sweepSettled()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the implementer's report named a subagent that runs", len(calls))
	}

	rig.clockAt(podUpdateStart.Add(10 * time.Minute))
	rig.reportsNothingRunning(claim.RoleImplementer)
	reported := rig.clock.Now()
	rig.sweepSettled()

	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("the pod was replaced %d times at the first sweep after the implementer reported that nothing runs, want once", len(calls))
	}
	if at := clocks(); len(at) != 1 || !at[0].Equal(reported) || !at[0].Before(podUpdateBound) {
		t.Fatalf("the replacements were made at %v, want one at %s, the sweep of the report, before the bound %s", at, reported, podUpdateBound)
	}
	if replaced := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(replaced) != 1 || replaced[0]["atTheBound"] != false {
		t.Fatalf("the replacement was logged %+v, want one line that no bound made", replaced)
	}
	if lines := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(lines) != 0 {
		t.Fatalf("the sweep logged a bounded end %+v for a round that ended before its bound", lines)
	}
}

func TestPodUpdateBackgroundNoneLetsTheAnswersEndTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)

	rig.sweepSettled()

	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("the pod was replaced %d times at the sweep after every role answered and reported that nothing runs, want once", len(calls))
	}
	if lines := heldLines(t, rig); len(lines) != 0 {
		t.Fatalf("the sweep logged the hold %+v for a round in which no role reported background work", lines)
	}
	if replaced := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(replaced) != 1 || replaced[0]["atTheBound"] != false {
		t.Fatalf("the replacement was logged %+v, want one line that no bound made", replaced)
	}
	if lines := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(lines) != 0 {
		t.Fatalf("the sweep logged a bounded end %+v for a round that its answers ended", lines)
	}
}

func TestPodUpdateBackgroundThatOutlivesTheBoundEndsAtTheBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	clocks := rig.replacementClocks()
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsBackgroundWork(claim.RoleImplementer, "subagent")
	rig.reportsNothingRunning(claim.RoleTester)

	for _, at := range []time.Duration{0, podUpdateGrace - time.Minute} {
		rig.clockAt(podUpdateStart.Add(at))
		rig.sweepSettled()
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("at %s, before the bound %s, the pod was replaced %d times while the implementer's report named a subagent that runs",
				rig.clock.Now(), podUpdateBound, len(calls))
		}
	}

	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound, with the implementer's subagent still running")
	for _, at := range clocks() {
		if at.Before(podUpdateBound) {
			t.Fatalf("a replacement was made at %s, before the bound %s", at, podUpdateBound)
		}
	}
	if replaced := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(replaced) != 1 || replaced[0]["atTheBound"] != true {
		t.Fatalf("the replacement was logged %+v, want one line that says the bound made it", replaced)
	}
	bounded := loggedLines(t, rig.logs.String(), podUpdateBoundLine)
	if len(bounded) != 1 {
		t.Fatalf("the bounded end was logged %d times, want once: %+v", len(bounded), bounded)
	}
	line := bounded[0]
	if line["round"] != podUpdateRound || line["pod"] != podUpdatePod || line["issue"] != podUpdateIssue {
		t.Errorf("the bounded end's line is %+v, want it of round %s, pod %s and issue %s", line, podUpdateRound, podUpdatePod, podUpdateIssue)
	}
	wantHold(t, line, map[claim.Role][]string{claim.RoleImplementer: {"subagent"}})
	wantField(t, line, "unanswered")
	wantField(t, line, "working")
	wantField(t, line, "answered", claim.RoleImplementer, claim.RoleTester)
}

func TestPodUpdateBackgroundReportOlderThanTheLastTurnHoldsTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)

	rig.clock.advance(time.Minute)
	rig.envoyTurn(claim.RoleTester)
	rig.clock.advance(time.Minute)
	rig.handle(claim.RoleTester, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleTester]})
	if c := rig.claimOf(claim.RoleTester); c.State == supervise.StateWorking || c.UpdateSignalledAt == nil {
		t.Fatalf("the tester after its turn is %s answered=%t, want its turn over and its answer standing", c.State, c.UpdateSignalledAt != nil)
	}

	rig.sweepSettled()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times after the tester's turn ended, with no report from the tester since that turn started", len(calls))
	}
	lines := heldLines(t, rig)
	if len(lines) == 0 {
		t.Fatal("the sweep logged no line of the hold, want it to name the tester as unreported")
	}
	for _, line := range lines {
		wantHold(t, line, nil, claim.RoleTester)
	}

	rig.reportsNothingRunning(claim.RoleTester)
	rig.sweepSettled()

	rig.awaitReplacement(1, "once the tester reported after its turn that nothing runs")
}

func TestPodUpdateBackgroundOfAFailedOrSuspendedClaimHoldsNothing(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		readyWorker(claim.RoleTester),
		podUpdateRole{role: claim.RolePlanner, state: supervise.StateFailed, session: true, inPod: true, contract: api.DaemonAPIVersion()},
	)
	if c := rig.claimOf(claim.RolePlanner); c.State != supervise.StateFailed || podOf(c.Locator) != podUpdatePod {
		t.Fatalf("the planner is %s at %+v, want it failed with a process recorded in pod %s", c.State, c.Locator, podUpdatePod)
	}
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsBackgroundWork(claim.RoleTester, "async-job")
	rig.reportsBackgroundWork(claim.RolePlanner, "subagent")
	rig.suspendBy(claim.RoleTester, supervise.SuspendedByDaemon)
	if c := rig.claimOf(claim.RoleTester); c.UpdateRound != podUpdateRound || c.UpdateSignalledAt == nil {
		t.Fatalf("the suspended tester = round %q answered=%t, want the round open on it and its answer standing",
			c.UpdateRound, c.UpdateSignalledAt != nil)
	}

	rig.sweepSettled()

	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("the pod was replaced %d times at the sweep after the live roles answered, want once: a failed or suspended claim holds nothing", len(calls))
	}
	if refused := rig.notDue(); len(refused) != 0 {
		t.Fatalf("the last word refused the replacement %d times, want none: %+v", len(refused),
			loggedMessages(t, rig.logs.String(), backgroundNotDueLine))
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RolePlanner} {
		if lines := holdLinesNaming(t, rig, role); len(lines) != 0 {
			t.Errorf("the sweep named the %s in a hold: %+v", role, lines)
		}
	}
	if replaced := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(replaced) != 1 || replaced[0]["atTheBound"] != false {
		t.Fatalf("the replacement was logged %+v, want one line that no bound made", replaced)
	}
}

func TestPodUpdateBackgroundReportedInTheLaunchTurnRefusesTheReplacement(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.clock.advance(time.Minute)

	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		rig.reportsBackgroundWork(claim.RoleImplementer, "async-job")
	})
	rig.sweepSettled()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times although the implementer reported an async job inside the pod's launch turn", len(calls))
	}
	if refused := rig.notDue(); len(refused) != 1 {
		t.Fatalf("the runtime was told the replacement was no longer due %d times, want once", len(refused))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateSignalledAt == nil {
		t.Fatalf("the implementer after the refusal = round %q answered=%t, want the round open and its answer standing",
			c.UpdateRound, c.UpdateSignalledAt != nil)
	}
	refusals := loggedMessages(t, rig.logs.String(), backgroundNotDueLine)
	if len(refusals) != 1 {
		t.Fatalf("the refusal was logged %d times, want once: %+v", len(refusals), refusals)
	}
	if reason := fmt.Sprint(refusals[0]["reason"]); !strings.Contains(reason, string(claim.RoleImplementer)) || !strings.Contains(reason, "async-job") {
		t.Errorf("the refusal's reason is %q, want it to name the implementer and the async job its report names", reason)
	}

	rig.clock.advance(time.Minute)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.sweepSettled()

	rig.awaitReplacement(1, "once the implementer reported that nothing runs")
}

func TestPodUpdateBackgroundHeldLineNamesEachRoleAndItsKinds(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester), readyWorker(claim.RoleReviewer))
	rig.openRoundAnsweredBy(roles...)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleReviewer)

	rig.clock.advance(time.Minute)
	rig.envoyTurn(claim.RoleTester)
	rig.clock.advance(time.Minute)
	rig.handle(claim.RoleTester, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleTester]})
	rig.reportsBackgroundWork(claim.RoleImplementer, "async-job", "subagent")

	rig.sweepSettled()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the implementer reported background work and the tester had no report since its last turn", len(calls))
	}
	lines := heldLines(t, rig)
	if len(lines) == 0 {
		t.Fatal("the sweep logged no line of the hold, want it to name the implementer with its kinds and the tester as unreported")
	}
	for _, line := range lines {
		wantHold(t, line, map[claim.Role][]string{claim.RoleImplementer: {"async-job", "subagent"}}, claim.RoleTester)
	}
	if named := holdLinesNaming(t, rig, claim.RoleReviewer); len(named) != 0 {
		t.Errorf("the sweep named the reviewer, which reported that nothing runs, in a hold: %+v", named)
	}
}

func TestPodUpdateBackgroundNoReportAtAllHoldsTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleTester)

	rig.sweepSettled()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the implementer had sent no report at all", len(calls))
	}
	lines := heldLines(t, rig)
	if len(lines) == 0 {
		t.Fatal("the sweep logged no line of the hold, want it to name the implementer as unreported")
	}
	for _, line := range lines {
		wantHold(t, line, nil, claim.RoleImplementer)
	}

	rig.clock.advance(time.Minute)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.sweepSettled()

	rig.awaitReplacement(1, "once the implementer sent its first report, that nothing runs")
}

func TestPodUpdateBackgroundDoesNotWaitForAnEndedProcess(t *testing.T) {
	t.Parallel()
	const ended, live = claim.RoleReviewer, claim.RoleImplementer
	reviewer := readyWorker(ended)
	reviewer.agent = "reviewer-2"
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: pacedUntil(pauseLetOut)}, reviewer, readyWorker(live))
	rig.openRoundAnsweredBy(ended, live)
	rig.clock.advance(time.Minute)
	rig.envoyTurn(ended)
	rig.clock.advance(time.Minute)
	rig.handle(ended, supervise.StreamTurnEnd{Claim: rig.tokens[ended]})

	old := rig.claimOf(ended)
	rig.handle(ended, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *old.Locator, Kind: runtime.Gone, At: rig.clock.Now(),
	}})
	after := rig.claimOf(ended)
	if after.State != supervise.StateIdle || after.UpdateSignalledAt == nil || podOf(after.Locator) != podUpdatePod ||
		after.ProcessEndedAt().IsZero() || after.LastTurnStart.IsZero() {
		t.Fatalf("the ended worker must still be idle, answered and recorded in the old pod with a turn and a process end: %+v", after)
	}

	releaser := projectReleaser{store: releasingStore{rig.st}, log: rig.log}
	ask, hold := releaser.asks(rig.ctx, releaseRead{read: true}, []supervise.ClaimView{{Claim: after}})
	if want := "reviewer " + string(rig.tokens[ended]); !ask || !slices.Equal(hold.unreported, []string{want}) {
		t.Fatalf("project release asks = %t, unreported = %v; want an ask for %s despite its process end", ask, hold.unreported, want)
	}

	rig.sweepSettled()
	if got := len(rig.replacements()); got != 0 {
		t.Fatalf("replacement count = %d with a live worker still unreported, want 0", got)
	}

	rig.reportsNothingRunning(live)
	rig.rt.HoldReplacePod(func() {
		rig.rt.ScriptProbeOf(old.Token, fake.ProbeResult{Kind: runtime.Gone})
	})
	rig.sweepSettled()
	if got := len(rig.replacements()); got != 1 {
		t.Fatalf("replacement count = %d after the last live worker reported; the ended worker cannot report, want 1 before the bound", got)
	}
	rig.awaitClaim(live, "its round to end with the replacement", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
}

func TestPodUpdateBackgroundWaitsWhenTheRecordedProcessEndIsNotConfirmed(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		probe fake.ProbeResult
	}{
		{"same process still runs", fake.ProbeResult{Kind: runtime.Alive}},
		{"process status unknown", fake.ProbeResult{Kind: runtime.Uncertain}},
		{"probe unavailable", fake.ProbeResult{Err: errors.New("launcher unavailable")}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			const reviewer, live = claim.RoleReviewer, claim.RoleImplementer
			role := readyWorker(reviewer)
			role.agent = "reviewer-2"
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: pacedUntil(pauseLetOut)}, role, readyWorker(live))
			rig.openRoundAnsweredBy(reviewer, live)
			rig.clock.advance(time.Minute)
			rig.envoyTurn(reviewer)
			rig.clock.advance(time.Minute)
			rig.handle(reviewer, supervise.StreamTurnEnd{Claim: rig.tokens[reviewer]})

			before := rig.claimOf(reviewer)
			rig.handle(reviewer, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *before.Locator, Kind: runtime.Gone, At: rig.clock.Now(),
			}})
			after := rig.claimOf(reviewer)
			if after.ProcessEndedAt().IsZero() || after.Generation != before.Generation || after.Locator.Incarnation != before.Locator.Incarnation {
				t.Fatal("the observation did not record the end of the same process")
			}

			rig.reportsNothingRunning(live)
			rig.rt.HoldReplacePod(func() {
				rig.rt.ScriptProbeOf(before.Token, tt.probe)
			})
			rig.sweepSettled()
			if got := len(rig.replacements()); got != 0 {
				t.Fatalf("replacement count = %d after the last report with %s, want 0 before the bound", got, tt.name)
			}
			if got := len(rig.notDue()); got != 1 {
				t.Fatalf("the replacement's final decision refused %d times, want exactly 1", got)
			}
			if c := rig.claimOf(live); c.UpdateRound != podUpdateRound {
				t.Fatalf("update round = %q, want %q still open", c.UpdateRound, podUpdateRound)
			}
		})
	}
}

func TestPodUpdateBackgroundRechecksTheRoundAfterProbingAnExit(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		change func(*podUpdateRig, claim.Role)
	}{
		{"sibling reports running work", func(r *podUpdateRig, role claim.Role) {
			r.reportsBackgroundWork(role, "async-job")
		}},
		{"sibling starts a turn", func(r *podUpdateRig, role claim.Role) {
			r.envoyTurn(role)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			const ended, live = claim.RoleReviewer, claim.RoleImplementer
			reviewer := readyWorker(ended)
			reviewer.agent = "reviewer-2"
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{wakePace: pacedUntil(pauseLetOut)}, reviewer, readyWorker(live))
			rig.openRoundAnsweredBy(ended, live)
			rig.clock.advance(time.Minute)
			rig.envoyTurn(ended)
			rig.clock.advance(time.Minute)
			rig.handle(ended, supervise.StreamTurnEnd{Claim: rig.tokens[ended]})
			c := rig.claimOf(ended)
			rig.handle(ended, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *c.Locator, Kind: runtime.Gone, At: rig.clock.Now(),
			}})
			rig.reportsNothingRunning(live)

			changed := false
			rig.rt.HoldReplacePod(func() {
				rig.rt.ScriptProbeOf(c.Token, fake.ProbeResult{Kind: runtime.Gone})
				rig.rt.HoldProbe(func(loc runtime.Locator) {
					if loc.Claim != c.Token || loc.Incarnation != c.Locator.Incarnation {
						return
					}
					rig.rt.HoldProbe(nil)
					rig.clock.advance(time.Second)
					tt.change(rig, live)
					changed = true
				})
			})
			rig.sweepSettled()
			if !changed {
				t.Fatal("the sibling did not change while replacement probed the reviewer's exit")
			}
			if got := len(rig.replacements()); got != 0 {
				t.Fatalf("replacement count = %d after a %s during the exit probe, want 0", got, tt.name)
			}
			if got := len(rig.notDue()); got != 1 {
				t.Fatalf("the replacement's final decision refused %d times, want exactly 1", got)
			}
			if c := rig.claimOf(live); c.UpdateRound != podUpdateRound {
				t.Fatalf("update round = %q, want %q still open", c.UpdateRound, podUpdateRound)
			}
		})
	}
}

func TestPodUpdateBackgroundKeepsMissingReportAfterALaterTurn(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)
	loc := podUpdateLocator(token, podUpdateIssue, podUpdatePod)
	worker := supervise.Claim{
		Token: token, Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 1, Locator: loc,
		ProcessEnded:  supervise.EndedProcess{At: podUpdateStart, Generation: 1, Incarnation: loc.Incarnation},
		LastTurnStart: podUpdateStart.Add(time.Minute),
		LastTurnEnd:   podUpdateStart.Add(2 * time.Minute),
	}
	hold := backgroundClaims([]supervise.Claim{worker}, podUpdateRound)
	if !slices.Equal(hold.unreported, []string{holdName(t, claim.RoleImplementer)}) {
		t.Fatalf("unreported = %v after a turn later than the process end, want the implementer", hold.unreported)
	}
}

func TestPodUpdateBackgroundViewOfALaterLaunchReadsAsNoReport(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.settleAll()

	group := rig.snapshot()
	read := rig.claimOf(claim.RoleImplementer).Generation
	rig.suspendBy(claim.RoleImplementer, supervise.SuspendedByDaemon)
	rig.resumeInPod(claim.RoleImplementer)
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); c.Generation <= read || c.UpdateSignalledAt == nil {
		t.Fatalf("the resumed implementer is at generation %d answered=%t, want a launch after generation %d with its answer standing",
			c.Generation, c.UpdateSignalledAt != nil, read)
	}

	rig.s.reconcilePodUpdates(rig.ctx, group)

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times over a relaunch of the implementer that has sent no report", len(calls))
	}
	lines := heldLines(t, rig)
	if len(lines) != 1 {
		t.Fatalf("the walk over the older read logged the hold %d times, want once naming the implementer as unreported: %+v", len(lines), lines)
	}
	wantHold(t, lines[0], nil, claim.RoleImplementer)

	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.awaitReplacement(1, "once the relaunched implementer reported that nothing runs")
}

func TestPodUpdateBackgroundOfAClaimInAnotherPodHoldsNothing(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.settleAll()

	group := rig.snapshot()
	rig.displacedInto(claim.RoleTester, podUpdateReplacementPod)
	rig.settleAll()

	rig.s.reconcilePodUpdates(rig.ctx, group)

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times with the issue's claims in two pods", len(calls))
	}
	twoPods := loggedMessages(t, rig.logs.String(), backgroundTwoPodsLine)
	if len(twoPods) != 1 || twoPods[0]["round"] != podUpdateRound {
		t.Fatalf("the walk logged the two pods %+v, want one line of round %s", twoPods, podUpdateRound)
	}
	if lines := holdLinesNaming(t, rig, claim.RoleTester); len(lines) != 0 {
		t.Fatalf("the sweep named the tester, whose process is in another pod, in a hold: %+v", lines)
	}
}

func TestPodUpdateBackgroundOfAClaimTheRoundHasNotAskedHoldsTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		readyWorker(claim.RoleTester),
		podUpdateRole{role: claim.RolePlanner, state: supervise.StateLaunching, inPod: true, contract: api.DaemonAPIVersion()},
	)
	if c := rig.claimOf(claim.RolePlanner); c.State != supervise.StateLaunching || c.Session != "" || podOf(c.Locator) != podUpdatePod {
		t.Fatalf("the planner is %s with session %q at %+v, want it launching with no session in pod %s", c.State, c.Session, c.Locator, podUpdatePod)
	}
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	rig.reportsBackgroundWork(claim.RolePlanner, "subagent")

	rig.sweepSettled()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the planner, which the round has not asked, reported a subagent that runs in the pod", len(calls))
	}
	if c := rig.claimOf(claim.RolePlanner); c.UpdateRound != "" {
		t.Fatalf("the planner records the round %q, want it in no round: the round asks no claim with no session", c.UpdateRound)
	}
	lines := heldLines(t, rig)
	if len(lines) == 0 {
		t.Fatal("the sweep logged no line of the hold, want it to name the planner and its subagent")
	}
	for _, line := range lines {
		wantHold(t, line, map[claim.Role][]string{claim.RolePlanner: {"subagent"}})
	}

	rig.clock.advance(time.Minute)
	rig.reportsNothingRunning(claim.RolePlanner)
	rig.sweepSettled()

	rig.awaitReplacement(1, "once the planner reported that nothing runs")
}

func TestPodUpdateBackgroundIsReadFromTheStoreAcrossARestart(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
	rig.reportsBackgroundWork(claim.RoleImplementer, "subagent")
	rig.reportsNothingRunning(claim.RoleTester)
	rig.settleAll()

	rig = rig.restart()
	rig.drifts(podUpdateDrift)
	clocks := rig.replacementClocks()
	if c := rig.claimOf(claim.RoleImplementer); !c.ActivityBackground {
		t.Fatalf("the implementer's machine booted with the report at %s background=%t kinds=%v, want the report of the subagent it read at its boot",
			c.ActivityAt, c.ActivityBackground, c.ActivityKinds)
	}

	rig.clock.advance(time.Minute)
	rig.reportsNothingRunning(claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleImplementer); !c.ActivityBackground {
		t.Fatalf("the implementer's machine holds the report at %s background=%t kinds=%v after the report that nothing runs, want the report of its boot still",
			c.ActivityAt, c.ActivityBackground, c.ActivityKinds)
	}

	rig.awaitReplacement(1, "once the store's row of the implementer said that nothing runs")
	for _, at := range clocks() {
		if !at.Before(podUpdateBound) {
			t.Fatalf("the replacement was made at %s, want it before the bound %s: the store said that nothing runs", at, podUpdateBound)
		}
	}
}

func (r *podUpdateRig) reportsBackgroundWork(role claim.Role, kinds ...string) time.Time {
	r.t.Helper()
	at := r.clock.Now().UTC()
	known, err := r.st.PutClaimActivity(r.ctx, r.tokens[role], r.claimOf(role).Generation, claim.SessionActivity{
		At:             at,
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: kinds},
	})
	if err != nil || !known {
		r.t.Fatalf("report the background work of the %s: known %v, %v", role, known, err)
	}
	return at
}

func (r *podUpdateRig) reportsNothingRunning(role claim.Role) {
	r.t.Helper()
	known, err := r.st.PutClaimActivity(r.ctx, r.tokens[role], r.claimOf(role).Generation, claim.SessionActivity{
		At: r.clock.Now().UTC()})
	if err != nil || !known {
		r.t.Fatalf("report that nothing of the %s runs: known %v, %v", role, known, err)
	}
}

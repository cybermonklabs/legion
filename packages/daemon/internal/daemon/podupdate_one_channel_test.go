package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *podUpdateRig) asks() []record.UpdateAsk {
	r.t.Helper()
	return r.asksOn(podUpdateIssue)
}

func (r *podUpdateRig) asksOn(issue string) []record.UpdateAsk {
	r.t.Helper()
	for _, row := range r.rows(record.OutboxKindUpdateAsk) {
		if row.Issue != podUpdateIssue && !r.second[row.Issue] {
			r.t.Fatalf("update ask %d is on %s, want %s or an issue secondIssue seeded", row.ID, row.Issue, podUpdateIssue)
		}
		var ask record.UpdateAsk
		if err := json.Unmarshal(row.Payload, &ask); err != nil {
			r.t.Fatalf("decode update ask %d: %v", row.ID, err)
		}
		r.asked[row.ID] = askedRow{issue: row.Issue, ask: ask}
	}
	ids := make([]int64, 0, len(r.asked))
	for id, row := range r.asked {
		if row.issue == issue {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	asks := make([]record.UpdateAsk, len(ids))
	for i, id := range ids {
		asks[i] = r.asked[id].ask
	}
	return asks
}

func (r *podUpdateRig) prompts() map[claim.Role]int {
	r.t.Helper()
	sent := map[claim.Role]int{}
	for role, conn := range r.workers {
		sent[role] = len(conn.Prompts())
	}
	return sent
}

func TestBreakingRoundAskExplainsWhenAPauseStoppedPodStays(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	for _, stopped := range []bool{true, false} {
		t.Run(fmt.Sprintf("pause stopped a role=%t", stopped), func(t *testing.T) {
			t.Parallel()
			floor := floorDrift(t)
			rig, _ := newStoppedPodRig(t, podUpdateRigOptions{}, floor, readyWorker(tester))
			if stopped {
				rig.stoppedInPod(tester, podUpdatePod)
			}
			rig.tick()
			rig.awaitAsked(tester, podUpdateRound)
			asks := rig.asks()
			if len(asks) != 1 {
				t.Fatalf("got %d update asks, want one", len(asks))
			}
			want := supervise.UpdateTask(podUpdateRound, (runtime.DriftReasons{floor}).String(), podUpdateStart.Add(podUpdateGrace), stopped)
			if asks[0].Text != want {
				t.Errorf("the ask for the round over the pod with pause stop=%t is:\n%s\nwant the task composed for that pod:\n%s", stopped, asks[0].Text, want)
			}
		})
	}
}

func TestPodUpdateAsksEachRoleOnceOnItsOwnTopicOverTenSweeps(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true, contract: api.DaemonAPIVersion()},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateIdle, session: true, inPod: true, contract: api.DaemonAPIVersion()},
		readyWorker(claim.RoleArchitect),
		podUpdateRole{role: claim.RolePlanner, state: supervise.StateFailed, session: true, contract: api.DaemonAPIVersion(),
			round: podUpdateRound, reasons: podUpdateDrift, unasked: true},
		podUpdateRole{role: claim.RoleReviewer, state: supervise.StateSuspended, session: true, contract: api.DaemonAPIVersion(),
			suspendedBy: supervise.SuspendedByDaemon, round: podUpdateRound, reasons: podUpdateDrift, left: podUpdateRound, unasked: true},
	)
	rig.drifts(podUpdateDrift)
	asked := []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester}
	before := rig.prompts()

	for sweep := range 10 {
		if sweep > 0 {
			rig.clock.advance(time.Minute)
		}
		rig.tick()
		rig.runLane()
		if sweep == 0 {
			for _, role := range asked {
				rig.awaitRound(role, podUpdateRound)
			}
		}
	}

	rows := map[claim.Role]int{}
	for _, ask := range rig.asks() {
		rows[ask.Role]++
		text := supervise.UpdateTask(podUpdateRound, recordedReasons(podUpdateDrift), podUpdateStart.Add(podUpdateGrace), false)
		if ask.Round != podUpdateRound || ask.Pod != podUpdatePod || ask.Text != text {
			t.Errorf("the ask to the %s = %+v, want round %s of pod %s with the round's text:\n%s", ask.Role, ask, podUpdateRound, podUpdatePod, text)
		}
	}
	for _, role := range asked {
		if rows[role] != 1 {
			t.Errorf("the %s was asked %d times over ten sweeps, want once", role, rows[role])
		}
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || c.UpdateTaskedAt == nil {
			t.Errorf("the %s = round %q asked at %v, want the round recorded and the ask marked", role, c.UpdateRound, c.UpdateTaskedAt)
		}
	}
	delivered := map[string]int{}
	for _, publish := range rig.listener.delivered {
		delivered[publish.topic]++
	}
	for _, role := range asked {
		if n := delivered[rig.roleTopic(role)]; n != 1 {
			t.Errorf("the %s's topic was delivered %d asks, want one", role, n)
		}
	}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleReviewer} {
		if rows[role] != 0 {
			t.Errorf("the %s was asked %d times, want never: a failed claim and a claim that left the pod are asked nothing", role, rows[role])
		}
		if c := rig.claimOf(role); c.UpdateTaskedAt != nil {
			t.Errorf("the %s records an ask at %v, want none", role, c.UpdateTaskedAt)
		}
	}
	if len(rows) != len(asked) {
		t.Errorf("asks went to %v, want the %v alone", rows, asked)
	}

	for role := range rig.workers {
		rig.settle(role)
	}
	after := rig.prompts()
	for role, n := range after {
		if n != before[role] {
			t.Errorf("the %s was sent %d prompts while the round ran, want none: the round's ask is no task", role, n-before[role])
		}
	}
	for _, role := range asked {
		if p := rig.claimOf(role).Pending; p != nil {
			t.Errorf("the %s holds %+v, want no task queued for the round", role, p)
		}
	}
}

func TestPodUpdateSendsTheSameMessageToEveryRole(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleMerger}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleReviewer), readyWorker(claim.RoleMerger))
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
	}
	rig.clock.advance(time.Minute)
	rig.tick()
	told := map[claim.Role]string{}
	for _, ask := range rig.asks() {
		told[ask.Role] = ask.Text
	}
	for _, role := range roles {
		text := told[role]
		if text == "" {
			t.Fatalf("the %s was asked nothing, want one ask", role)
		}
		if text != told[roles[0]] {
			t.Errorf("the %s received a different update message:\n%s", role, text)
		}
	}
}

func TestPodUpdateALaterSweepThatReadsOtherDriftKeepsTheRoundsTerms(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig.drifts(podUpdateDrift)

	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
	}

	rig.drifts(podUpdateDrift, "disk")
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.tick()
	}
	for _, role := range roles {
		rig.settle(role)
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || c.UpdateReasons != recordedReasons(podUpdateDrift) {
			t.Errorf("the %s records round %q for %q, want %q: a later sweep writes no new reasons over an open round",
				role, c.UpdateRound, c.UpdateReasons, recordedReasons(podUpdateDrift))
		}
	}
	asks := rig.asks()
	if len(asks) != len(roles) {
		t.Fatalf("the sweeps enqueued %d asks, want one for each of the %d roles: %+v", len(asks), len(roles), asks)
	}
	for _, ask := range asks {
		if text := supervise.UpdateTask(podUpdateRound, recordedReasons(podUpdateDrift), podUpdateStart.Add(podUpdateGrace), false); ask.Text != text {
			t.Errorf("the ask to the %s says:\n%s\nwant the round's own terms:\n%s", ask.Role, ask.Text, text)
		}
	}

	rig.suspendByOperator(claim.RoleTester)
	rig.clockAt(podUpdateBound)
	rig.tick()
	notices := rig.notices()
	if len(notices) != 1 || notices[0].Update == nil {
		t.Fatalf("at the bound %s the controller was told %+v, want one update-stalled notice", rig.clock.Now(), notices)
	}
	if got := notices[0].Update.Reasons; got != recordedReasons(podUpdateDrift) {
		t.Errorf("the late-round notice names reasons %q, want the %q the round opened with", got, recordedReasons(podUpdateDrift))
	}
}

func TestPodUpdateWithNoOutboxPublishesNothingAndStillRunsTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.s.plan.enqueue = nil
	rig.drifts(podUpdateDrift)
	before := rig.prompts()

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.tick()
	}

	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 0 {
		t.Fatalf("a daemon with no outbox wrote %d update asks, want none", len(rows))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateTaskedAt != nil {
		t.Fatalf("the implementer = round %q asked at %v, want the round recorded and no ask marked", c.UpdateRound, c.UpdateTaskedAt)
	}
	rig.settle(claim.RoleImplementer)
	if after := rig.prompts(); after[claim.RoleImplementer] != before[claim.RoleImplementer] {
		t.Fatalf("the implementer was sent %d prompts, want none", after[claim.RoleImplementer]-before[claim.RoleImplementer])
	}

	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.tick()

	rig.awaitReplacement(1, "once the one role of a round with no outbox answered")
}

func TestAnUpdateRoundOverASpawnOfAnotherProjectsIssueAsksItNothing(t *testing.T) {
	t.Parallel()
	const (
		other    = "OTHERPROJECT-9"
		otherPod = "5b1e7d20-3c64-4a8f-b2d9-8e0f6a1c4d37"
	)
	rig := newPodUpdateRig(t)
	rig.s.plan.enqueue = (&workflowRuntime{pool: rig.pool, records: projectRecords{Store: rig.records, project: "LEGION", log: rig.log},
		dispatchProject: "LEGION", log: rig.log}).enqueueOutbox
	token := mustClaimToken(t, other, claim.RoleArchitect)
	if err := rig.st.PutClaim(rig.ctx, supervise.Claim{Token: token, Project: podUpdateProject, Tree: other, Issue: other,
		Role: claim.RoleArchitect, Generation: 1, State: supervise.StateReady, PluginContract: api.DaemonAPIVersion(),
		Session: "ses_other", SessionFile: "/sessions/other.jsonl", Locator: podUpdateLocator(token, other, otherPod)}); err != nil {
		t.Fatalf("seed the operator's spawn of %s: %v", other, err)
	}
	stored, err := rig.sup.IssueClaims(rig.ctx, other)
	if err != nil {
		t.Fatalf("read the claims: %v", err)
	}
	if _, err := rig.sup.restore(rig.ctx, slices.DeleteFunc(stored, func(c supervise.Claim) bool { return c.Token != token })); err != nil {
		t.Fatalf("restore the spawn of %s: %v", other, err)
	}
	rig.conns.Register(token, fake.NewConn())
	rig.rt.ScriptPodDrift(token, breaking(podUpdateDrift)...)
	round := supervise.PodRound(otherPod)
	since := len(rig.logs.String())

	rig.tick()
	testwait.Eventually(t, "the round over the spawn's pod to be recorded on its claim", func() bool {
		return rig.machineClaim(token).UpdateRound == round
	})
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.tick()
	}

	var asks []int64
	for _, row := range rig.rows(record.OutboxKindUpdateAsk) {
		asks = append(asks, row.ID)
	}
	if len(asks) != 0 {
		t.Errorf("the sweeps queued update asks %v, want none: no ask of %s is this daemon's to write", asks, other)
	}
	if c := rig.machineClaim(token); c.UpdateRound != round || c.UpdateTaskedAt != nil {
		t.Errorf("the spawn = round %q asked at %v, want the round recorded and no ask marked: nothing asked it", c.UpdateRound, c.UpdateTaskedAt)
	}
	for line := range strings.Lines(rig.logs.String()[since:]) {
		if !strings.Contains(line, other) {
			continue
		}
		if strings.Contains(line, `"level":"WARN"`) {
			t.Errorf("the sweeps logged %s, want no Warn: a spawn of another project's issue in a round is no defect", line)
		}
	}
}

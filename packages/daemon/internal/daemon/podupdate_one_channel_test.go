package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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

func (r *podUpdateRig) askedOf(role claim.Role) int {
	r.t.Helper()
	n := 0
	for _, ask := range r.asks() {
		if ask.Role == role {
			n++
		}
	}
	return n
}

func (r *podUpdateRig) deliveredTo(role claim.Role) int {
	r.listener.mu.Lock()
	defer r.listener.mu.Unlock()
	n := 0
	for _, publish := range r.listener.delivered {
		if publish.topic == r.roleTopic(role) {
			n++
		}
	}
	return n
}

func (r *podUpdateRig) prompts() map[claim.Role]int {
	r.t.Helper()
	sent := map[claim.Role]int{}
	for role, conn := range r.workers {
		sent[role] = len(conn.Prompts())
	}
	return sent
}

func TestPodUpdateAsksNoRoleOverTenSweeps(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true, contract: api.DaemonAPIVersion()},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateIdle, session: true, inPod: true, contract: api.DaemonAPIVersion()},
		readyWorker(claim.RoleArchitect),
	)
	rig.drifts(podUpdateDrift)
	inRound := []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester}
	before := rig.prompts()

	for sweep := range 10 {
		if sweep > 0 {
			rig.clock.advance(time.Minute)
		}
		rig.tick()
		rig.runLane()
		if sweep == 0 {
			for _, role := range inRound {
				rig.awaitRound(role, podUpdateRound)
			}
		}
	}

	if asks := rig.asks(); len(asks) != 0 {
		t.Errorf("the sweeps queued update asks %+v, want none: the round asks no role anything", asks)
	}
	delivered := map[string]int{}
	for _, publish := range rig.listener.delivered {
		delivered[publish.topic]++
	}
	for _, role := range inRound {
		if n := delivered[rig.roleTopic(role)]; n != 0 {
			t.Errorf("the %s's topic was delivered %d messages, want none", role, n)
		}
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || c.UpdateTaskedAt != nil {
			t.Errorf("the %s = round %q asked at %v, want the round recorded and no ask marked", role, c.UpdateRound, c.UpdateTaskedAt)
		}
	}
	if n := len(rig.replacements()); n != 0 {
		t.Errorf("the pod was replaced %d times, want none while the implementer's turn runs", n)
	}

	for role := range rig.workers {
		rig.settle(role)
	}
	after := rig.prompts()
	for role, n := range after {
		if n != before[role] {
			t.Errorf("the %s was sent %d prompts while the round ran, want none", role, n-before[role])
		}
	}
	for _, role := range inRound {
		if p := rig.claimOf(role).Pending; p != nil {
			t.Errorf("the %s holds %+v, want no task queued for the round", role, p)
		}
	}
}

func TestPodUpdateALaterSweepThatReadsOtherDriftKeepsTheRoundsTerms(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true, contract: api.DaemonAPIVersion()},
		readyWorker(claim.RoleTester))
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
}

func TestPodUpdateWithNoOutboxStillRunsTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.s.plan.enqueue = nil
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.tick()

	rig.awaitReplacement(1, "once nothing holds the pod of a round with no outbox")
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 0 {
		t.Fatalf("a daemon with no outbox wrote %d update asks, want none", len(rows))
	}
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
	if _, err := rig.st.PutClaim(rig.ctx, supervise.Claim{Token: token, Project: podUpdateProject, Tree: other, Issue: other,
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
	rig.podAwaited = true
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
	if c := rig.machineClaim(token); c.UpdateTaskedAt != nil {
		t.Errorf("the spawn records an ask at %v, want none: nothing asked it", c.UpdateTaskedAt)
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

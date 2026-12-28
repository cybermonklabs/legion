package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	effectIssue = "TEST-7"
	effectLease = "lease-4b71"
	effectPod   = "pod-a"
)

type effectPods struct {
	*fake.Runtime
	mu    sync.Mutex
	trees []string
}

func (p *effectPods) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	p.mu.Lock()
	p.trees = append(p.trees, issue+" under "+tree)
	p.mu.Unlock()
	return p.Runtime.EndIssuePod(ctx, issue, authorize, settle...)
}

func (p *effectPods) deletedUnder() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.trees)
}

type effectRig struct {
	t            *testing.T
	st           *store.Store
	rt           *fake.Runtime
	pods         *effectPods
	r            effectReconciler
	project      string
	claimProject string
}

func newEffectRig(t *testing.T) *effectRig {
	t.Helper()
	st := testpg.CloneStore(t, "legion_effects_test")
	claimProject, err := claim.ProjectToken(testpg.Project)
	if err != nil {
		t.Fatal(err)
	}
	rt := fake.NewRuntime()
	pods := &effectPods{Runtime: rt}
	sup := newSupervisor(context.Background(), st, claimProject, testpg.Project, t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: pods, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
		Limits: supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second,
			Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	return &effectRig{t: t, st: st, rt: rt, pods: pods, project: testpg.Project, claimProject: claimProject,
		r: effectReconciler{store: st, project: testpg.Project, runtime: pods, machines: sup, log: quietLogger()}}
}

func (r *effectRig) sweep() effectBlockedIssues {
	r.t.Helper()
	return r.r.reconcile(context.Background())
}

func effectLocator(token claim.Token, incarnation, pane string) runtime.Locator {
	return runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: incarnation,
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: pane}}
}

func (r *effectRig) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.claimProject, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *effectRig) claim(issue string, role claim.Role, incarnation string) claim.Token {
	r.t.Helper()
	token := r.token(issue, role)
	ctx := context.Background()
	if _, err := r.st.OpenTreeLifecycle(ctx, r.claimProject, issue, treelifecycle.AuthorityOperator); err != nil {
		r.t.Fatalf("admit the tree of %s: %v", token, err)
	}
	state := supervise.StateIdle
	if incarnation == "" {
		state = supervise.StateQueued
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: r.claimProject, Tree: issue, Issue: issue,
		Role: role, Generation: 1, State: state, Session: "ses_" + strings.ToLower(issue),
		BootTokenHash: supervise.HashBootToken("effects-" + string(token))}); err != nil {
		r.t.Fatalf("put %s: %v", token, err)
	}
	if incarnation != "" {
		locator, err := json.Marshal(effectLocator(token, incarnation, "%1"))
		if err != nil {
			r.t.Fatal(err)
		}
		if _, err := r.st.Pool().Exec(ctx, "update claims set locator = $2::jsonb where token = $1",
			string(token), string(locator)); err != nil {
			r.t.Fatalf("record the process of %s: %v", token, err)
		}
	}
	return token
}

func (r *effectRig) seed(effect store.EffectReconciliation) int64 {
	r.t.Helper()
	locator := ""
	if effect.Locator != nil {
		encoded, err := json.Marshal(effect.Locator)
		if err != nil {
			r.t.Fatal(err)
		}
		locator = string(encoded)
	}
	var id int64
	if err := r.st.Pool().QueryRow(context.Background(), `insert into effect_reconciliations
		(conversion_id, operation, project, issue, claim_token, incarnation, locator, outbox_row, lease_token,
			lease_until, attempts, next_at, payload, release_id, pod_uid, reason)
		select c.conversion_id, $1, $2, $3, $4, $5, nullif($6::text, '')::jsonb, nullif($7::bigint, 0), $8,
			now() - interval '1 minute', 1, now() + interval '1 minute', nullif($9::text, '')::jsonb,
			nullif($10::bigint, 0), $11, $12
		from upgrade_cutover c where c.state <> 'reversed' returning id`,
		string(effect.Operation), r.project, effect.Issue, string(effect.Claim), effect.Incarnation, locator,
		effect.OutboxRow, effectLease, string(effect.Payload), effect.ReleaseID, effect.PodUID,
		"the call may have been sent").Scan(&id); err != nil {
		r.t.Fatalf("seed the %s effect: %v", effect.Operation, err)
	}
	return id
}

func (r *effectRig) processEffect(operation store.EffectOperation, token claim.Token, issue string, captured *runtime.Locator) int64 {
	r.t.Helper()
	effect := store.EffectReconciliation{Operation: operation, Issue: issue, Claim: token, Locator: captured}
	if captured != nil {
		effect.Incarnation = captured.Incarnation
	}
	return r.seed(effect)
}

func (r *effectRig) obligation(releaseID int64, stage, podUID string) int64 {
	r.t.Helper()
	var id int64
	if err := r.st.Pool().QueryRow(context.Background(), `insert into release_obligations
		(conversion_id, release_id, kind, stage, project, issue, pod_uid)
		select c.conversion_id, $1, 'idle', $2, $3, $4, $5 from upgrade_cutover c where c.state <> 'reversed'
		returning id`, releaseID, stage, r.project, effectIssue, podUID).Scan(&id); err != nil {
		r.t.Fatalf("seed the release obligation: %v", err)
	}
	return id
}

func (r *effectRig) obligationSettledAs(id int64) string {
	r.t.Helper()
	var as string
	if err := r.st.Pool().QueryRow(context.Background(),
		"select coalesce(settled_as, '') from release_obligations where id = $1", id).Scan(&as); err != nil {
		r.t.Fatalf("read release obligation %d: %v", id, err)
	}
	return as
}

func (r *effectRig) settlement(id int64) (state, outcome, reason, evidence string) {
	r.t.Helper()
	if err := r.st.Pool().QueryRow(context.Background(), `select state, coalesce(outcome, ''), reason,
		coalesce(evidence::text, '') from effect_reconciliations where id = $1`, id).
		Scan(&state, &outcome, &reason, &evidence); err != nil {
		r.t.Fatalf("read effect %d: %v", id, err)
	}
	return state, outcome, reason, evidence
}

func (r *effectRig) outboxRows() int {
	r.t.Helper()
	var rows int
	if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox").Scan(&rows); err != nil {
		r.t.Fatalf("count the outbox rows: %v", err)
	}
	return rows
}

func (r *effectRig) wantSettled(id int64, outcome string) string {
	r.t.Helper()
	state, settled, _, evidence := r.settlement(id)
	if state != "settled" || settled != outcome {
		r.t.Fatalf("effect %d is %s as %q, want settled as %q", id, state, settled, outcome)
	}
	return evidence
}

func (r *effectRig) wantPending(id int64, reason string) {
	r.t.Helper()
	state, outcome, kept, _ := r.settlement(id)
	if state != "pending" || outcome != "" || !strings.Contains(kept, reason) {
		r.t.Fatalf("effect %d is %s as %q with reason %q, want it pending with no outcome and a reason naming %q",
			id, state, outcome, kept, reason)
	}
}

func (r *effectRig) failSettlementsOf(table, when string) func() {
	r.t.Helper()
	ctx := context.Background()
	if _, err := r.st.Pool().Exec(ctx, fmt.Sprintf(`create function effect_settlement_fault() returns trigger
		language plpgsql as $fault$ begin raise exception 'the settlement of %s failed'; end $fault$;
		create trigger effect_settlement_fault before update on %s for each row when (%s)
			execute function effect_settlement_fault()`, table, table, when)); err != nil {
		r.t.Fatalf("make the settlement of %s fail: %v", table, err)
	}
	return func() {
		r.t.Helper()
		if _, err := r.st.Pool().Exec(ctx, fmt.Sprintf(`drop trigger effect_settlement_fault on %s;
			drop function effect_settlement_fault()`, table)); err != nil {
			r.t.Fatalf("let the settlement of %s succeed again: %v", table, err)
		}
	}
}

func TestASuspendEffectSettlesOnTheIncarnationGoneWithTheClaimsKeptSession(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	token := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	rig.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Gone})
	captured := effectLocator(token, "31001:900001", "%1")
	id := rig.processEffect(store.EffectSuspend, token, effectIssue, &captured)

	rig.sweep()

	evidence := rig.wantSettled(id, "gone")
	if !strings.Contains(evidence, `"session": "ses_test-7"`) {
		t.Fatalf("the evidence is %s, want the session the claim keeps named", evidence)
	}
	if stops, released := rig.rt.CallsOf("Stop"), rig.rt.CallsOf("Release"); len(stops)+len(released) != 0 {
		t.Fatalf("the sweep stopped %+v and released %+v, want nothing ended once the runtime showed the incarnation gone",
			stops, released)
	}
}

func TestASuspendEffectOnAProcessItsMachineHoldsStopsItThroughTheMachineOnceAndKeepsItsSession(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	token := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	rig.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Alive})
	captured := effectLocator(token, "31001:900001", "%1")
	id := rig.processEffect(store.EffectSuspend, token, effectIssue, &captured)
	seedHoldOf(t, rig, token)
	rows := rig.outboxRows()

	rig.sweep()
	rig.sweep()

	evidence := rig.wantSettled(id, "stopped")
	stops := rig.rt.CallsOf("Stop")
	if len(stops) != 1 || stops[0].Locator.Incarnation != "31001:900001" {
		t.Fatalf("the two sweeps stopped %+v, want the claim's machine to suspend incarnation 31001:900001 once", stops)
	}
	if released := rig.rt.CallsOf("Release"); len(released) != 0 {
		t.Fatalf("the sweeps released %+v, want the suspend completed with nothing released", released)
	}
	if spawned := rig.rt.CallsOf("Spawn"); len(spawned) != 0 {
		t.Fatalf("the machine spawned %+v after the stop, want the stopped claim left without a process", spawned)
	}
	var state, session string
	var located bool
	if err := rig.st.Pool().QueryRow(context.Background(), `select state, session, locator is not null from claims where token = $1`,
		string(token)).Scan(&state, &session, &located); err != nil {
		t.Fatal(err)
	}
	if state != "queued" || session != "ses_test-7" || located {
		t.Fatalf("the stored claim is %s in session %q with a process recorded %t, want it queued with its session ses_test-7 kept and no process",
			state, session, located)
	}
	if now := rig.outboxRows(); now != rows {
		t.Fatalf("the outbox holds %d rows, want the %d it held: the sweep writes no start", now, rows)
	}
	if !strings.Contains(evidence, `"stoppedBy": "machine"`) || !strings.Contains(evidence, `"session": "ses_test-7"`) {
		t.Fatalf("the evidence is %s, want the stop named as the claim's machine's and the kept session named", evidence)
	}
	var consumed bool
	if err := rig.st.Pool().QueryRow(context.Background(),
		"select consumed_at is not null from claim_holds where token = $1", string(token)).Scan(&consumed); err != nil {
		t.Fatal(err)
	}
	if consumed {
		t.Fatal("the sweep consumed the claim's hold, want the hold left standing")
	}
}

func seedHoldOf(t *testing.T, rig *effectRig, token claim.Token) {
	t.Helper()
	if _, err := rig.st.Pool().Exec(context.Background(), `insert into claim_holds (conversion_id, token, class,
		project, tree, issue, role, tree_epoch, claim_generation, session, held_at)
		select c.conversion_id, $1, 'operator', $2, $3, $3, 'implementer', 1, 1, 'ses_held', now()
		from upgrade_cutover c where c.state <> 'reversed'`, string(token), rig.project, effectIssue); err != nil {
		t.Fatalf("seed the claim hold: %v", err)
	}
}

func TestTheReconcilersStopOfAHeldTreeArchitectKeepsItsPhaseTaskAndItsHoldConsumable(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	ctx := context.Background()
	token := rig.workingTreeArchitect()
	if _, err := rig.st.Pool().Exec(ctx, `insert into claim_holds (conversion_id, token, class, project, tree, issue, role,
		tree_epoch, claim_generation, session, incarnation, delivery_id, held_at)
		select c.conversion_id, $1, 'operator', $2, $3, $3, 'architect', 1, 1, 'ses_test-7', '31001:900001', 'outbox:30', now()
		from upgrade_cutover c where c.state <> 'reversed'`, string(token), rig.project, effectIssue); err != nil {
		t.Fatalf("seed the claim hold: %v", err)
	}
	rig.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Alive})
	captured := effectLocator(token, "31001:900001", "%1")
	id := rig.processEffect(store.EffectSuspend, token, effectIssue, &captured)
	rig.wantPhaseTaskKept(token, "before the sweep")

	rig.sweep()

	rig.wantSettled(id, "stopped")
	rig.wantPhaseTaskKept(token, "after the sweep")
	taken, err := store.ConsumeClaimHold(ctx, rig.st.Pool(), store.ConsumeClaimHoldRequest{Token: token, By: store.HoldByOperator,
		Session: "ses_operator", ConsumptionID: "resume-after-sweep", OutOfWorkflow: func(string) bool { return false }})
	if err != nil || !taken.Consumed {
		t.Fatalf("the resume after the sweep = %+v, %v; want the hold consumed", taken, err)
	}
}

func (r *effectRig) workingTreeArchitect() claim.Token {
	r.t.Helper()
	ctx := context.Background()
	token := r.token(effectIssue, claim.RoleArchitect)
	if _, err := r.st.OpenTreeLifecycle(ctx, r.claimProject, effectIssue, treelifecycle.AuthorityOperator); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: r.claimProject, Tree: effectIssue,
		Issue: effectIssue, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateWorking, Session: "ses_test-7",
		BootTokenHash: supervise.HashBootToken("effects-" + string(token))}); err != nil {
		r.t.Fatalf("put %s: %v", token, err)
	}
	locator, err := json.Marshal(effectLocator(token, "31001:900001", "%1"))
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(ctx, "update claims set locator = $2::jsonb where token = $1", string(token), string(locator)); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, phase,
		generation, entry, queued_at, delivered_at, confirmed_at) values ($1, 'outbox:30', $2, $3, 1, 1, $4, $4, $4)`,
		string(token), "Plan "+effectIssue+".", string(phase.Planning), time.Now().UTC()); err != nil {
		r.t.Fatalf("seed the phase task: %v", err)
	}
	return token
}

func (r *effectRig) wantPhaseTaskKept(token claim.Token, when string) {
	r.t.Helper()
	var delivery, session string
	if err := r.st.Pool().QueryRow(context.Background(), `select coalesce(d.delivery_id, ''), c.session from claims c
		left join pending_task_deliveries d on d.claim_token = c.token where c.token = $1`, string(token)).
		Scan(&delivery, &session); err != nil {
		r.t.Fatal(err)
	}
	if delivery != "outbox:30" || session != "ses_test-7" {
		r.t.Fatalf("%s the tree architect holds delivery %q in session %q, want its phase task outbox:30 and session ses_test-7",
			when, delivery, session)
	}
}

func TestTheReconcilersStopOfAnUnheldTreeArchitectKeepsItsPhaseTaskAndItsSession(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	token := rig.workingTreeArchitect()
	rig.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Alive})
	captured := effectLocator(token, "31001:900001", "%1")
	id := rig.processEffect(store.EffectSuspend, token, effectIssue, &captured)
	rig.wantPhaseTaskKept(token, "before the sweep")

	rig.sweep()

	evidence := rig.wantSettled(id, "stopped")
	if !strings.Contains(evidence, `"stoppedBy": "machine"`) {
		t.Fatalf("the evidence is %s, want the stop named as the claim's machine's", evidence)
	}
	rig.wantPhaseTaskKept(token, "after the sweep")
}

func TestTheReconcilersSuspendEndsNoIncarnationTheClaimLaunchedAfterTheRead(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	ctx := context.Background()
	const read = "31009:900009"
	token := rig.claim(effectIssue, claim.RoleImplementer, read)
	captured := effectLocator(token, read, "%1")
	id := rig.processEffect(store.EffectSuspend, token, effectIssue, &captured)
	rig.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Alive, Detail: "the read the reconciler acts on"})
	var launched string
	rig.rt.HoldProbe(func(loc runtime.Locator) {
		if loc.Claim != token || loc.Incarnation != read {
			return
		}
		rig.rt.HoldProbe(nil)
		m, release, found, err := rig.r.machines.MachineOf(ctx, token)
		if err != nil || !found {
			t.Errorf("read the machine of %s: found %t, %v", token, found, err)
			return
		}
		defer release()
		if err := m.Handle(ctx, supervise.RequestEnd{Claim: token, Incarnation: read,
			Reason: "an end that landed while the reconciler read the process"}); err != nil {
			t.Errorf("end incarnation %s: %v", read, err)
		}
		if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Errorf("launch %s again: %v", token, err)
		}
		if loc := m.View().Locator; loc != nil {
			launched = loc.Incarnation
		}
	})

	rig.sweep()

	if launched == "" || launched == read {
		t.Fatalf("premise: during the read the claim launched incarnation %q, want a new one after %s", launched, read)
	}
	stopped := func(when string) {
		t.Helper()
		for _, stop := range rig.rt.CallsOf("Stop") {
			if stop.Locator.Incarnation != read {
				t.Fatalf("%s the runtime was asked to stop incarnation %s, which the claim launched after the reconciler read %s; want only %s stopped",
					when, stop.Locator.Incarnation, read, read)
			}
		}
	}
	stopped("after the first sweep")
	rig.wantPending(id, supervise.ErrNotThatIncarnation.Error())

	rig.sweep()

	stopped("after the second sweep")
	if evidence := rig.wantSettled(id, "gone"); !strings.Contains(evidence, `"incarnation": "`+read+`"`) {
		t.Fatalf("the evidence is %s, want the read incarnation %s named", evidence, read)
	}
	m, release, found, err := rig.r.machines.MachineOf(ctx, token)
	if err != nil || !found {
		t.Fatalf("read the machine of %s: found %t, %v", token, found, err)
	}
	defer release()
	if loc := m.View().Locator; loc == nil || loc.Incarnation != launched {
		t.Fatalf("after the sweeps the claim runs %+v, want the incarnation %s it launched", loc, launched)
	}
}

func TestALaunchUncertainEffectAdoptsTheRegisteredIncarnationAndCallsAGoneOneAbsent(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	registered := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	gone := rig.claim("TEST-8", claim.RoleTester, "31002:900002")
	rig.rt.ScriptProbeOf(registered, fake.ProbeResult{Kind: runtime.Alive})
	rig.rt.ScriptProbeOf(gone, fake.ProbeResult{Kind: runtime.Gone})
	adoptedAt, absentAt := effectLocator(registered, "31001:900001", "%1"), effectLocator(gone, "31002:900002", "%1")
	adopted := rig.processEffect(store.EffectLaunchUncertain, registered, effectIssue, &adoptedAt)
	absent := rig.processEffect(store.EffectLaunchUncertain, gone, "TEST-8", &absentAt)
	rows := rig.outboxRows()

	rig.sweep()

	rig.wantSettled(adopted, "adopted")
	rig.wantSettled(absent, "absent")
	if now := rig.outboxRows(); now != rows {
		t.Fatalf("the outbox holds %d rows, want the %d it held: the sweep writes no start", now, rows)
	}
}

func TestAnUncertainProbeKeepsTheLaunchEffectPendingWithItsReason(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	token := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	rig.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pane answered nothing"},
		fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pane answered nothing"})
	captured := effectLocator(token, "31001:900001", "%1")
	id := rig.processEffect(store.EffectLaunchUncertain, token, effectIssue, &captured)

	rig.sweep()
	rig.sweep()

	rig.wantPending(id, "uncertain")
}

func TestALaunchEffectWhoseRecordedProcessIsNotTheOneRunningSettlesAbsent(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	launched := rig.claim(effectIssue, claim.RoleImplementer, "")
	started := rig.claim("TEST-8", claim.RoleTester, "")
	other := fake.ProbeResult{Kind: runtime.NotRecordedProcess, Detail: "pod p is uid u2, not the recorded pod UID u1"}
	rig.rt.ScriptProbeOf(launched, other)
	rig.rt.ScriptProbeOf(started, other)
	launchAt, startAt := effectLocator(launched, "31001:900001", "%1"), effectLocator(started, "31002:900002", "%1")
	launch := rig.processEffect(store.EffectLaunchUncertain, launched, effectIssue, &launchAt)
	start := rig.processEffect(store.EffectSuperviseStart, started, "TEST-8", &startAt)

	rig.sweep()

	for _, id := range []int64{launch, start} {
		if evidence := rig.wantSettled(id, "absent"); !strings.Contains(evidence, string(runtime.NotRecordedProcess)) {
			t.Fatalf("row %d settled absent with evidence %s, want the probe's %s named", id, evidence, runtime.NotRecordedProcess)
		}
	}
}

func TestASuperviseStartEffectSettlesOnItsRunningIncarnationAndWaitsOnAnUnreadOne(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	running := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	unread := rig.claim("TEST-8", claim.RoleTester, "31002:900002")
	rig.rt.ScriptProbeOf(running, fake.ProbeResult{Kind: runtime.Alive})
	rig.rt.ScriptProbeOf(unread, fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pod list could not be read"})
	runningAt, unreadAt := effectLocator(running, "31001:900001", "%1"), effectLocator(unread, "31002:900002", "%1")
	alive := rig.processEffect(store.EffectSuperviseStart, running, effectIssue, &runningAt)
	uncertain := rig.processEffect(store.EffectSuperviseStart, unread, "TEST-8", &unreadAt)

	rig.sweep()

	rig.wantSettled(alive, "running")
	rig.wantPending(uncertain, "no second spawn")
}

func TestALaunchEffectSettlesAsTheClaimsMachineReadsEachObservationKind(t *testing.T) {
	t.Parallel()
	const incarnation = "31001:900001"
	for _, tc := range []struct {
		kind                            runtime.ObservationKind
		heldLaunch, heldStart, captured string
		pends                           string
	}{
		{kind: runtime.Alive, heldLaunch: "adopted", heldStart: "running", pends: "which claim"},
		{kind: runtime.StaleAddress, heldLaunch: "adopted", heldStart: "running", pends: "which claim"},
		{kind: runtime.Gone, heldLaunch: "absent", heldStart: "absent", captured: "absent"},
		{kind: runtime.NotRecordedProcess, heldLaunch: "absent", heldStart: "absent", captured: "absent"},
		{kind: runtime.Uncertain, pends: "as uncertain (scripted)"},
		{kind: "a verdict this daemon does not know", pends: "as a verdict this daemon does not know (scripted)"},
	} {
		for _, row := range []struct {
			name string
			op   store.EffectOperation
			held bool
			want string
		}{
			{name: "held launch_uncertain", op: store.EffectLaunchUncertain, held: true, want: tc.heldLaunch},
			{name: "held supervise_start", op: store.EffectSuperviseStart, held: true, want: tc.heldStart},
			{name: "captured launch_uncertain", op: store.EffectLaunchUncertain, want: tc.captured},
			{name: "captured supervise_start", op: store.EffectSuperviseStart, want: tc.captured},
		} {
			t.Run(string(tc.kind)+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newEffectRig(t)
				relaunch := supervise.Claim{}
				var id int64
				if row.held {
					relaunch.Token = rig.claim(effectIssue, claim.RoleImplementer, incarnation)
					id = rig.seed(store.EffectReconciliation{Operation: row.op, Issue: effectIssue, Claim: relaunch.Token,
						Incarnation: incarnation})
					held := effectLocator(relaunch.Token, incarnation, "%1")
					relaunch.Locator = &held
				} else {
					relaunch.Token = rig.claim(effectIssue, claim.RoleImplementer, "")
					captured := effectLocator(relaunch.Token, incarnation, "%7")
					id = rig.processEffect(row.op, relaunch.Token, effectIssue, &captured)
				}
				rig.rt.ScriptProbeOf(relaunch.Token, fake.ProbeResult{Kind: tc.kind, Detail: "scripted"},
					fake.ProbeResult{Kind: tc.kind, Detail: "scripted"})

				rig.sweep()
				rig.sweep()

				state, outcome, reason, evidence := rig.settlement(id)
				refused := effectLaunchGate(rig.st, nil)(context.Background(), relaunch)
				if row.want != "" {
					if state != "settled" || outcome != row.want || !strings.Contains(evidence, `"probe": "`+string(tc.kind)+`"`) {
						t.Fatalf("the %s row read as %s is %s as %q with evidence %s, want it settled as %q naming the probe",
							row.op, tc.kind, state, outcome, evidence, row.want)
					}
					if refused != nil {
						t.Fatalf("after the row settled the claim's launch is refused: %v, want it let through", refused)
					}
					return
				}
				if state != "pending" || outcome != "" || !strings.Contains(reason, tc.pends) {
					t.Fatalf("the %s row read as %s is %s as %q with reason %q, want it pending with a reason naming %q",
						row.op, tc.kind, state, outcome, reason, tc.pends)
				}
				if !wait.OnlyRoutine(refused) {
					t.Fatalf("while the row pends the claim's launch answered %v, want it refused as a routine wait", refused)
				}
			})
		}
	}
}

func TestAClaimProcessEffectProbesTheLocatorItsRowCaptured(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		now  func(seed int) string
	}{
		{name: "the claim's locator cleared", now: func(int) string { return "" }},
		{name: "the claim moved to another incarnation", now: func(seed int) string { return fmt.Sprintf("3100%d:900009", seed) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newEffectRig(t)
			suspended := rig.claim(effectIssue, claim.RoleImplementer, tc.now(1))
			launched := rig.claim("TEST-8", claim.RoleTester, tc.now(2))
			started := rig.claim("TEST-9", claim.RoleReviewer, tc.now(3))
			suspendAt := effectLocator(suspended, "31001:900001", "%7")
			launchAt := effectLocator(launched, "31002:900002", "%7")
			startAt := effectLocator(started, "31003:900003", "%7")
			suspend := rig.processEffect(store.EffectSuspend, suspended, effectIssue, &suspendAt)
			launch := rig.processEffect(store.EffectLaunchUncertain, launched, "TEST-8", &launchAt)
			start := rig.processEffect(store.EffectSuperviseStart, started, "TEST-9", &startAt)

			rig.sweep()

			rig.wantSettled(suspend, "stopped")
			if stops := rig.rt.CallsOf("Stop"); len(stops) != 1 || stops[0].Locator.Incarnation != "31001:900001" ||
				stops[0].Locator.Tmux == nil || stops[0].Locator.Tmux.Pane != "%7" {
				t.Fatalf("the sweep stopped %+v, want only the captured incarnation 31001:900001 in pane %%7 stopped", stops)
			}
			rig.wantPending(launch, "31002:900002")
			rig.wantPending(start, "31003:900003")
			probed := map[string]bool{}
			for _, call := range rig.rt.CallsOf("Probe") {
				probed[call.Locator.Incarnation] = true
			}
			for _, want := range []string{"31001:900001", "31002:900002", "31003:900003"} {
				if !probed[want] {
					t.Fatalf("the sweep probed %v, want the runtime asked about the captured incarnation %s", probed, want)
				}
			}

			rig.rt.ScriptProbeOf(launched, fake.ProbeResult{Kind: runtime.Gone})
			rig.rt.ScriptProbeOf(started, fake.ProbeResult{Kind: runtime.Gone})
			rig.sweep()

			rig.wantSettled(launch, "absent")
			rig.wantSettled(start, "absent")
		})
	}
}

func TestAClaimProcessEffectWithNoKnownLocatorStaysPendingAndAsksTheRuntimeNothing(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	suspended := rig.claim(effectIssue, claim.RoleImplementer, "")
	launched := rig.claim("TEST-8", claim.RoleTester, "")
	started := rig.claim("TEST-9", claim.RoleReviewer, "")
	suspend := rig.seed(store.EffectReconciliation{Operation: store.EffectSuspend, Issue: effectIssue,
		Claim: suspended, Incarnation: "31001:900001"})
	launch := rig.seed(store.EffectReconciliation{Operation: store.EffectLaunchUncertain, Issue: "TEST-8",
		Claim: launched, Incarnation: "31002:900002"})
	start := rig.seed(store.EffectReconciliation{Operation: store.EffectSuperviseStart, Issue: "TEST-9", Claim: started})

	rig.sweep()
	rig.sweep()

	rig.wantPending(suspend, "no locator of incarnation 31001:900001")
	rig.wantPending(launch, "no locator of incarnation 31002:900002")
	rig.wantPending(start, "names no incarnation")
	if called := rig.rt.Methods(); len(called) != 0 {
		t.Fatalf("the sweeps called the runtime %v, want nothing asked of it without a locator", called)
	}
}

func TestAReleaseTeardownDeletesItsRecordedPodOnceAndSettlesItsObligation(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, effectPod)
	owed := rig.obligation(55, "recorded", effectPod)
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, PodUID: effectPod, Payload: []byte(`{"tree": "TEST-7"}`)})

	rig.sweep()
	rig.sweep()

	rig.wantSettled(id, "deleted")
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 1 || ended[0].Issue != effectIssue {
		t.Fatalf("the two sweeps ended %+v, want the issue's pod deleted once", ended)
	}
	if as := rig.obligationSettledAs(owed); as != "deleted" {
		t.Fatalf("the release obligation settled as %q, want deleted", as)
	}
}

func TestAReleaseTeardownNeverDeletesAReplacementPod(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, "pod-b")
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, PodUID: effectPod})

	rig.sweep()

	evidence := rig.wantSettled(id, "replacement")
	if !strings.Contains(evidence, "pod-b") {
		t.Fatalf("the evidence is %s, want the pod the issue runs in now named", evidence)
	}
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 0 {
		t.Fatalf("the sweep ended %+v, want a replacement pod never deleted", ended)
	}
}

func TestAReleaseTeardownOfAGonePodIsDone(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, "")
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, PodUID: effectPod})

	rig.sweep()

	rig.wantSettled(id, "absent")
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 0 {
		t.Fatalf("the sweep ended %+v, want no delete where there is no pod", ended)
	}
}

func TestAReleaseTeardownWithNoRecordedTargetOfAnIssueWithNoPodIsDone(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, "")
	owed := rig.obligation(55, "committed", "")
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, Payload: []byte(`{"tree": "TEST-7"}`)})

	blocked := rig.sweep()

	if blocked[effectIssue] {
		t.Fatalf("the sweep blocked %v, want %s free: it has no pod, so its teardown is done", blocked, effectIssue)
	}
	rig.wantSettled(id, "absent")
	if as := rig.obligationSettledAs(owed); as != "absent" {
		t.Fatalf("the release obligation settled as %q, want absent", as)
	}
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 0 {
		t.Fatalf("the sweep ended %+v, want no delete where there is no pod", ended)
	}
}

func TestAReleaseTeardownWithNoVerifiedTargetSendsNoDeleteAndBlocksAReplacementPod(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, effectPod)
	owed := rig.obligation(55, "committed", "")
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, Payload: []byte(`{"tree": "TEST-7"}`)})

	blocked := rig.sweep()

	rig.wantPending(id, "teardown target unknown")
	if !blocked[effectIssue] {
		t.Fatalf("the sweep blocked %v, want %s blocked while its teardown target is unknown", blocked, effectIssue)
	}
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 0 {
		t.Fatalf("the sweep ended %+v, want no delete without a verified target", ended)
	}
	if read := len(rig.rt.CallsOf("IssuePod")); read == 0 {
		t.Fatal("the sweep read no pod of the issue, want the runtime read again at each sweep")
	}

	if _, err := rig.st.Pool().Exec(context.Background(),
		"update release_obligations set stage = 'recorded', pod_uid = $2 where id = $1", owed, effectPod); err != nil {
		t.Fatal(err)
	}
	if blocked := rig.sweep(); blocked[effectIssue] {
		t.Fatalf("the sweep still blocks %s once the release recorded its target", effectIssue)
	}
	rig.wantSettled(id, "deleted")
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 1 {
		t.Fatalf("the sweeps ended %+v, want the recorded target deleted once", ended)
	}
}

func TestAReleaseTeardownWhosePodCannotBeReadSendsNoDeleteBlocksAReplacementPodAndReadsAgain(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	owed := rig.obligation(55, "recorded", effectPod)
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, PodUID: effectPod, Payload: []byte(`{"tree": "TEST-7"}`)})

	blocked := rig.sweep()

	rig.wantPending(id, "teardown target unknown")
	if !blocked[effectIssue] {
		t.Fatalf("the sweep blocked %v, want %s blocked while its pod cannot be read", blocked, effectIssue)
	}
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 0 {
		t.Fatalf("the sweep ended %+v, want no delete without a verified target", ended)
	}
	if as := rig.obligationSettledAs(owed); as != "" {
		t.Fatalf("the release obligation settled as %q while the pod was unread, want it owed", as)
	}

	rig.rt.ScriptIssuePod(effectIssue, effectPod)
	if blocked := rig.sweep(); blocked[effectIssue] {
		t.Fatalf("the sweep still blocks %s once the runtime read its pod", effectIssue)
	}
	rig.wantSettled(id, "deleted")
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 1 {
		t.Fatalf("the sweeps ended %+v, want the target deleted once the runtime read it", ended)
	}
	if as := rig.obligationSettledAs(owed); as != "deleted" {
		t.Fatalf("the release obligation settled as %q, want deleted", as)
	}
}

func TestATeardownWhoseSettlementFailsLeavesNothingHalfSettled(t *testing.T) {
	t.Parallel()
	for _, fails := range []struct {
		name, table, when string
	}{
		{name: "the effect's write fails", table: "effect_reconciliations", when: "new.state = 'settled'"},
		{name: "the obligation's write fails", table: "release_obligations", when: "new.settled_at is not null"},
	} {
		for _, target := range []struct {
			name string
			row  string
		}{
			{name: "the target only in the obligation", row: ""},
			{name: "the target in the effect row", row: effectPod},
		} {
			t.Run(fails.name+", "+target.name, func(t *testing.T) {
				t.Parallel()
				rig := newEffectRig(t)
				rig.rt.ScriptIssuePod(effectIssue, effectPod)
				owed := rig.obligation(55, "recorded", effectPod)
				id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
					ReleaseID: 55, PodUID: target.row, Payload: []byte(`{"tree": "TEST-7"}`)})
				recovered := rig.failSettlementsOf(fails.table, fails.when)

				rig.sweep()

				state, _, _, _ := rig.settlement(id)
				as := rig.obligationSettledAs(owed)
				if state != "pending" || as != "" {
					t.Fatalf("after the failed settlement the effect is %s and the obligation settled as %q, want both still owed",
						state, as)
				}
				if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 1 {
					t.Fatalf("the sweep ended %+v, want the verified target deleted once", ended)
				}

				recovered()
				if blocked := rig.sweep(); blocked[effectIssue] {
					t.Fatalf("the next sweep blocks %s, want the teardown settled from what the runtime reads", effectIssue)
				}
				rig.wantSettled(id, "absent")
				if as := rig.obligationSettledAs(owed); as != "absent" {
					t.Fatalf("the release obligation settled as %q, want absent with its effect", as)
				}
				if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 1 {
					t.Fatalf("the sweeps ended %+v, want the pod deleted once", ended)
				}
			})
		}
	}
}

func TestATeardownStaysPendingAndBlockedWhileTheReleaseObligationsCannotBeRead(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, effectPod)
	owed := rig.obligation(55, "recorded", effectPod)
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, PodUID: effectPod, Payload: []byte(`{"tree": "TEST-7"}`)})
	ctx := context.Background()
	if _, err := rig.st.Pool().Exec(ctx, "alter table release_obligations rename to release_obligations_unread"); err != nil {
		t.Fatal(err)
	}

	blocked := rig.sweep()

	rig.wantPending(id, "teardown target unknown")
	if !blocked[effectIssue] {
		t.Fatalf("the sweep blocked %v, want %s blocked while its release obligations cannot be read", blocked, effectIssue)
	}
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 0 {
		t.Fatalf("the sweep ended %+v, want no delete it could not settle with its obligation", ended)
	}

	if _, err := rig.st.Pool().Exec(ctx, "alter table release_obligations_unread rename to release_obligations"); err != nil {
		t.Fatal(err)
	}
	rig.sweep()
	rig.wantSettled(id, "deleted")
	if as := rig.obligationSettledAs(owed); as != "deleted" {
		t.Fatalf("the release obligation settled as %q, want deleted with its effect", as)
	}
}

func TestATeardownDeletesUnderTheTreeItsRecordNamesAndWaitsWhereNoneIsNamed(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, effectPod)
	rig.rt.ScriptIssuePod("TEST-8", "pod-b")
	named := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, PodUID: effectPod, Payload: []byte(`{"tree": "TEST-1"}`)})
	unnamed := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: "TEST-8",
		ReleaseID: 56, PodUID: "pod-b"})

	rig.sweep()

	rig.wantSettled(named, "deleted")
	rig.wantPending(unnamed, "names no tree")
	if deleted := rig.pods.deletedUnder(); len(deleted) != 1 || deleted[0] != "TEST-7 under TEST-1" {
		t.Fatalf("the sweep deleted %v, want only TEST-7's pod deleted under the tree TEST-1 its record names", deleted)
	}
}

func TestAWorkspaceRemovalSettlesOnThePodsWorkspaceAndWaitsWhileItIsUnread(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, effectPod)
	rig.rt.ScriptIssuePod("TEST-8", "pod-b")
	rig.rt.ScriptIssuePod("TEST-9", "pod-c")
	rig.rt.ScriptWorkspaceWork(effectIssue, runtime.WorkspaceWork{Head: "c0ffee"})
	rig.rt.FailWorkspaceWork("TEST-9", runtime.ErrNoWorkspaceReader)
	present := rig.seed(store.EffectReconciliation{Operation: store.EffectWorkspaceRemoval, Issue: effectIssue})
	removed := rig.seed(store.EffectReconciliation{Operation: store.EffectWorkspaceRemoval, Issue: "TEST-8"})
	unread := rig.seed(store.EffectReconciliation{Operation: store.EffectWorkspaceRemoval, Issue: "TEST-9"})
	podless := rig.seed(store.EffectReconciliation{Operation: store.EffectWorkspaceRemoval, Issue: "TEST-10"})

	rig.sweep()

	rig.wantSettled(present, "present")
	rig.wantSettled(removed, "removed")
	rig.wantPending(unread, "could not be read")
	rig.wantPending(podless, "holds no pod of TEST-10")
}

func TestANoticeStaysPendingBecauseNoClientReadsItsReceipt(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	keyed := rig.seed(store.EffectReconciliation{Operation: store.EffectNotice, Issue: effectIssue, OutboxRow: 4201})
	keyless := rig.seed(store.EffectReconciliation{Operation: store.EffectNotice, Issue: effectIssue})

	rig.sweep()
	rig.sweep()

	rig.wantPending(keyed, "receipt not readable")
	rig.wantPending(keyless, "receipt not readable")
	if _, _, reason, _ := rig.settlement(keyed); !strings.Contains(reason, "legion-outbox:4201") {
		t.Fatalf("the pending reason is %q, want the notice's own idempotency key named", reason)
	}
	if called := rig.rt.Methods(); len(called) != 0 {
		t.Fatalf("the sweeps called the runtime %v, want a notice read through no runtime call", called)
	}
}

func TestTheSweepLeavesTheClaimsOfBlockedIssuesOutOfThePodUpdates(t *testing.T) {
	t.Parallel()
	claims := []supervise.Claim{{Token: "a", Issue: "TEST-7"}, {Token: "b", Issue: "TEST-8"}, {Token: "c"}}
	kept := withoutBlockedIssues(claims, effectBlockedIssues{"TEST-7": true})
	if len(kept) != 2 || kept[0].Token != "b" || kept[1].Token != "c" {
		t.Fatalf("the sweep kept %+v, want TEST-8's claim and the claim with no issue", kept)
	}
	if all := withoutBlockedIssues(claims, nil); len(all) != 3 {
		t.Fatalf("with nothing blocked the sweep kept %+v, want every claim", all)
	}
}

func (r *pauseDaemonRig) pendingProcessEffect(operation store.EffectOperation, c supervise.Claim, captured runtime.Locator) int64 {
	r.t.Helper()
	locator, err := json.Marshal(captured)
	if err != nil {
		r.t.Fatal(err)
	}
	var id int64
	if err := r.pool.QueryRow(r.ctx, `insert into effect_reconciliations (conversion_id, operation, project, issue,
			claim_token, incarnation, locator, outbox_row, lease_token, lease_until, attempts, next_at, reason)
		select conversion_id, $1, $2, $3, $4, $5, $6::jsonb, 4201, 'lease-4b71', $7, 1, $7,
			'the old executor held this start under a lease when the upgrade removed it'
		from upgrade_cutover where state <> 'reversed' returning id`,
		string(operation), r.cfg.Project, c.Issue, string(c.Token), captured.Incarnation, string(locator),
		r.clock.Now().UTC()).Scan(&id); err != nil {
		r.t.Fatalf("seed the pending %s effect of %s: %v", operation, c.Token, err)
	}
	return id
}

func (r *pauseDaemonRig) effectState(id int64) (state, outcome string) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `select state, coalesce(outcome, '') from effect_reconciliations where id = $1`, id).
		Scan(&state, &outcome); err != nil {
		r.t.Fatalf("read effect %d: %v", id, err)
	}
	return state, outcome
}

func TestAQueuedClaimLaunchesNothingWhileAPendingEffectNamesAnIncarnationOfIt(t *testing.T) {
	t.Parallel()
	r := newPauseScopeRig(t)
	effected, free := r.issue(1), r.issue(2)
	waiting, control := r.token(effected, claim.RoleImplementer), r.token(free, claim.RoleImplementer)
	held := r.stopped(effected, claim.RoleImplementer)
	r.seed(r.root(effected, phase.Implementing), held)
	r.seed(r.root(free, phase.Implementing), r.stopped(free, claim.RoleImplementer))
	captured := *pauseRigPodLocator(waiting, effected)
	captured.Sandbox.PodUID = "pod-the-old-executor-may-have-started"
	captured.Incarnation = runtime.SandboxIncarnation(captured.Sandbox.PodUID, 1)
	effect := r.pendingProcessEffect(store.EffectSuperviseStart, held, captured)
	r.boot()
	for _, issue := range []string{effected, free} {
		r.enqueue(issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1,
			Task: "Resume the existing phase work.", WakeKind: pods.WakeRoleMessage})
	}

	r.awaitLaunch(control, 1)
	r.twoSweeps()
	noSecondSpawn := func(when string) {
		t.Helper()
		if launched := len(r.rt.launchesOf(waiting)); launched != 0 {
			t.Fatalf("%s %s was launched %d times, want none while the runtime may still run incarnation %s of it",
				when, waiting, launched, captured.Incarnation)
		}
		if state, outcome := r.effectState(effect); state != "pending" {
			t.Fatalf("%s the effect is %s as %q, want it pending while the runtime shows the incarnation", when, state, outcome)
		}
	}
	noSecondSpawn("through its start and two sweeps")

	r.rebooted(2, control, waiting)
	r.twoSweeps()
	noSecondSpawn("through a reboot and two sweeps")

	r.rt.ScriptProbeOf(waiting, fake.ProbeResult{Kind: runtime.Gone})
	r.twoSweeps()
	if state, outcome := r.effectState(effect); state != "settled" || outcome != "absent" {
		t.Fatalf("once the runtime reads the incarnation gone the effect is %s as %q, want it settled absent", state, outcome)
	}
	r.awaitLaunch(waiting, 1)
	r.twoSweeps()
	if launched := len(r.rt.launchesOf(waiting)); launched != 1 {
		t.Fatalf("after the effect settled %s was launched %d times, want its one start run once", waiting, launched)
	}
}

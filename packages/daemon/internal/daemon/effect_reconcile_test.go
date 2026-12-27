package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	effectIssue = "TEST-7"
	effectLease = "lease-4b71"
	effectPod   = "pod-a"
)

// effectPods gives the fake runtime the issue-pod teardown the release's delete uses.
type effectPods struct {
	*fake.Runtime
}

func (p effectPods) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	return p.Runtime.EndIssuePod(ctx, issue, authorize, settle...)
}

type effectRig struct {
	t            *testing.T
	st           *store.Store
	rt           *fake.Runtime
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
	return &effectRig{t: t, st: st, rt: rt, project: testpg.Project, claimProject: claimProject,
		r: effectReconciler{store: st, project: testpg.Project, runtime: effectPods{Runtime: rt}, log: quietLogger()}}
}

func (r *effectRig) sweep() effectBlockedIssues {
	r.t.Helper()
	return r.r.reconcile(context.Background())
}

func (r *effectRig) claim(issue string, role claim.Role, incarnation string) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.claimProject, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := r.st.OpenTreeLifecycle(ctx, r.claimProject, issue, treelifecycle.AuthorityOperator); err != nil {
		r.t.Fatalf("admit the tree of %s: %v", token, err)
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: r.claimProject, Tree: issue, Issue: issue,
		Role: role, Generation: 1, State: supervise.StateIdle,
		BootTokenHash: supervise.HashBootToken("effects-" + string(token))}); err != nil {
		r.t.Fatalf("put %s: %v", token, err)
	}
	if incarnation != "" {
		locator, err := json.Marshal(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token,
			Incarnation: incarnation, Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}})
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
	var id int64
	if err := r.st.Pool().QueryRow(context.Background(), `insert into effect_reconciliations
		(conversion_id, operation, project, issue, claim_token, incarnation, outbox_row, lease_token,
			lease_until, attempts, next_at, payload, release_id, pod_uid, reason)
		select c.conversion_id, $1, $2, $3, $4, $5, nullif($6::bigint, 0), $7, now() - interval '1 minute', 1,
			now() + interval '1 minute', nullif($8::text, '')::jsonb, nullif($9::bigint, 0), $10, $11
		from upgrade_cutover c where c.state <> 'reversed' returning id`,
		string(effect.Operation), r.project, effect.Issue, string(effect.Claim), effect.Incarnation,
		effect.OutboxRow, effectLease, string(effect.Payload), effect.ReleaseID, effect.PodUID,
		"the call may have been sent").Scan(&id); err != nil {
		r.t.Fatalf("seed the %s effect: %v", effect.Operation, err)
	}
	return id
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

func TestASuspendEffectSettlesOnTheIncarnationGoneWithItsSessionKept(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	token := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	rig.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Gone})
	rig.rt.ScriptLaunchSession(token, "ses_kept")
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectSuspend, Issue: effectIssue,
		Claim: token, Incarnation: "31001:900001"})

	rig.sweep()

	evidence := rig.wantSettled(id, effectGone)
	if !strings.Contains(evidence, "ses_kept") {
		t.Fatalf("the evidence is %s, want the kept session named", evidence)
	}
	if stops := rig.rt.CallsOf("Stop"); len(stops) != 0 {
		t.Fatalf("the sweep stopped %+v, want nothing stopped once the runtime showed the incarnation gone", stops)
	}
}

func TestASuspendEffectWithoutEvidenceStopsTheIncarnationOnceAndKeepsItsSession(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	token := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	rig.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Alive})
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectSuspend, Issue: effectIssue,
		Claim: token, Incarnation: "31001:900001"})
	seedHoldOf(t, rig, token)
	rows := rig.outboxRows()

	rig.sweep()
	rig.sweep()

	rig.wantSettled(id, effectStopped)
	if stops := rig.rt.CallsOf("Stop"); len(stops) != 1 || stops[0].Locator.Incarnation != "31001:900001" {
		t.Fatalf("the two sweeps stopped %+v, want the named incarnation stopped once", stops)
	}
	if released := rig.rt.CallsOf("Release"); len(released) != 0 {
		t.Fatalf("the sweep released %+v, want the session kept: a stop, never a release", released)
	}
	if now := rig.outboxRows(); now != rows {
		t.Fatalf("the outbox holds %d rows, want the %d it held: the hold keeps the stopped incarnation from relaunching", now, rows)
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

func TestALaunchUncertainEffectAdoptsTheRegisteredIncarnationAndCallsAGoneOneAbsent(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	registered := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	gone := rig.claim("TEST-8", claim.RoleTester, "31002:900002")
	rig.rt.ScriptProbeOf(registered, fake.ProbeResult{Kind: runtime.Alive})
	rig.rt.ScriptProbeOf(gone, fake.ProbeResult{Kind: runtime.Gone})
	adopted := rig.seed(store.EffectReconciliation{Operation: store.EffectLaunchUncertain, Issue: effectIssue,
		Claim: registered, Incarnation: "31001:900001"})
	absent := rig.seed(store.EffectReconciliation{Operation: store.EffectLaunchUncertain, Issue: "TEST-8",
		Claim: gone, Incarnation: "31002:900002"})
	rows := rig.outboxRows()

	rig.sweep()

	rig.wantSettled(adopted, effectAdopted)
	rig.wantSettled(absent, effectAbsent)
	if now := rig.outboxRows(); now != rows {
		t.Fatalf("the outbox holds %d rows, want the %d it held: the claim's ordinary start makes the launch eligible, and the sweep writes no start", now, rows)
	}
	if spawned := rig.rt.CallsOf("Spawn"); len(spawned) != 0 {
		t.Fatalf("the sweep spawned %+v, want no launch of its own", spawned)
	}
}

func TestAnUncertainProbeKeepsTheLaunchEffectPendingWithItsReason(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	token := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	rig.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pane answered nothing"},
		fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pane answered nothing"})
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectLaunchUncertain, Issue: effectIssue,
		Claim: token, Incarnation: "31001:900001"})

	rig.sweep()
	rig.sweep()

	rig.wantPending(id, "uncertain")
}

func TestASuperviseStartEffectHoldsASecondSpawnWhileItsIncarnationMayExist(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	running := rig.claim(effectIssue, claim.RoleImplementer, "31001:900001")
	unread := rig.claim("TEST-8", claim.RoleTester, "31002:900002")
	rig.rt.ScriptProbeOf(running, fake.ProbeResult{Kind: runtime.Alive})
	rig.rt.ScriptProbeOf(unread, fake.ProbeResult{Kind: runtime.Uncertain, Detail: "the pod list could not be read"})
	alive := rig.seed(store.EffectReconciliation{Operation: store.EffectSuperviseStart, Issue: effectIssue,
		Claim: running, Incarnation: "31001:900001"})
	uncertain := rig.seed(store.EffectReconciliation{Operation: store.EffectSuperviseStart, Issue: "TEST-8",
		Claim: unread, Incarnation: "31002:900002"})

	rig.sweep()

	rig.wantSettled(alive, effectRunning)
	rig.wantPending(uncertain, "no second spawn")
	if spawned := rig.rt.CallsOf("Spawn"); len(spawned) != 0 {
		t.Fatalf("the sweep spawned %+v, want no spawn while an incarnation of the claim may exist", spawned)
	}
}

func TestAReleaseTeardownDeletesItsRecordedPodOnceAndSettlesItsObligation(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, effectPod)
	owed := rig.obligation(55, "recorded", effectPod)
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, PodUID: effectPod})

	rig.sweep()
	rig.sweep()

	rig.wantSettled(id, effectDeleted)
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 1 || ended[0].Issue != effectIssue {
		t.Fatalf("the two sweeps ended %+v, want the issue's pod deleted once", ended)
	}
	var as string
	if err := rig.st.Pool().QueryRow(context.Background(), "select coalesce(settled_as, '') from release_obligations where id = $1", owed).
		Scan(&as); err != nil {
		t.Fatal(err)
	}
	if as != effectDeleted {
		t.Fatalf("the release obligation settled as %q, want %q", as, effectDeleted)
	}
}

func TestAReleaseTeardownNeverDeletesAReplacementPod(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	rig.rt.ScriptIssuePod(effectIssue, "pod-b")
	id := rig.seed(store.EffectReconciliation{Operation: store.EffectReleaseTeardown, Issue: effectIssue,
		ReleaseID: 55, PodUID: effectPod})

	rig.sweep()

	evidence := rig.wantSettled(id, effectReplacement)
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

	rig.wantSettled(id, effectAbsent)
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
		ReleaseID: 55})

	blocked := rig.sweep()

	rig.wantPending(id, effectTeardownTargetUnknown)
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
	rig.wantSettled(id, effectDeleted)
	if ended := rig.rt.CallsOf("EndIssuePod"); len(ended) != 1 {
		t.Fatalf("the sweeps ended %+v, want the recorded target deleted once", ended)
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

	rig.sweep()

	rig.wantSettled(present, effectPresent)
	rig.wantSettled(removed, effectRemoved)
	rig.wantPending(unread, "workspace")
}

func TestANoticeStaysPendingBecauseNoClientReadsItsReceipt(t *testing.T) {
	t.Parallel()
	rig := newEffectRig(t)
	keyed := rig.seed(store.EffectReconciliation{Operation: store.EffectNotice, Issue: effectIssue, OutboxRow: 4201})
	keyless := rig.seed(store.EffectReconciliation{Operation: store.EffectNotice, Issue: effectIssue})

	rig.sweep()
	rig.sweep()

	rig.wantPending(keyed, effectReceiptUnreadable)
	rig.wantPending(keyless, effectReceiptUnreadable)
	if _, _, reason, _ := rig.settlement(keyed); !strings.Contains(reason, record.OutboxKey(4201)) {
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

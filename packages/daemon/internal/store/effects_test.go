package store

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	effectLease      = "lease-9f2c"
	effectOtherLease = "lease-0000"
)

func seedEffect(t *testing.T, st *Store, row EffectReconciliation, state, outcome string) int64 {
	t.Helper()
	var id int64
	if err := st.Pool().QueryRow(t.Context(), `insert into effect_reconciliations
		(conversion_id, operation, project, issue, claim_token, incarnation, outbox_row, lease_token,
			lease_until, attempts, next_at, payload, release_id, pod_uid, state, reason, outcome, settled_at)
		select c.conversion_id, $1, $2, $3, $4, $5, nullif($6::bigint, 0), nullif($7::text, ''),
			$8::timestamptz, $9::int, $10::timestamptz, nullif($11::text, '')::jsonb, nullif($12::bigint, 0),
			$13, $14, $15, nullif($16::text, ''), case when $14 = 'settled' then now() end
		from upgrade_cutover c where c.state <> 'reversed' returning id`,
		string(row.Operation), row.Project, row.Issue, string(row.Claim), row.Incarnation, row.OutboxRow,
		row.LeaseToken, row.LeaseUntil, row.Attempts, row.NextAt, string(row.Payload), row.ReleaseID,
		row.PodUID, state, row.Reason, outcome).Scan(&id); err != nil {
		t.Fatalf("seed the %s effect: %v", row.Operation, err)
	}
	return id
}

func readEffect(t *testing.T, st *Store, id int64) (state, outcome, reason, evidence string, settled bool) {
	t.Helper()
	if err := st.Pool().QueryRow(t.Context(), `select state, coalesce(outcome, ''), reason,
		coalesce(evidence::text, ''), settled_at is not null from effect_reconciliations where id = $1`, id).
		Scan(&state, &outcome, &reason, &evidence, &settled); err != nil {
		t.Fatalf("read effect %d: %v", id, err)
	}
	return state, outcome, reason, evidence, settled
}

func anEffect(operation EffectOperation, project, reason string) EffectReconciliation {
	return EffectReconciliation{
		Operation: operation, Project: project, Issue: "TEST-7", Claim: claim.Token("legion-test-test-7-implementer"),
		Incarnation: "pod-a/3", LeaseToken: effectLease, LeaseUntil: time.Now().UTC().Add(-time.Minute),
		Attempts: 2, NextAt: time.Now().UTC().Add(time.Minute), Reason: reason,
	}
}

func TestThePendingEffectsOfAProjectAreItsUnsettledRowsOldestFirst(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	notice := anEffect(EffectNotice, testProject, "the notice may have reached its receiver")
	notice.OutboxRow, notice.Payload = 4201, []byte(`{"tree": "TEST-7"}`)
	first := seedEffect(t, st, notice, "pending", "")
	settled := anEffect(EffectSuspend, testProject, "the suspend may have been sent")
	seedEffect(t, st, settled, "settled", "gone")
	other := anEffect(EffectLaunchUncertain, "OTHER", "the launch may have been sent")
	seedEffect(t, st, other, "pending", "")
	teardown := anEffect(EffectReleaseTeardown, testProject, "the delete may have been sent")
	teardown.ReleaseID, teardown.PodUID = 55, "pod-a"
	last := seedEffect(t, st, teardown, "pending", "")

	rows, err := st.PendingEffects(t.Context(), testProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != first || rows[1].ID != last {
		t.Fatalf("the pending effects are %+v, want %d and %d: the settled row and the other project's are left out",
			rows, first, last)
	}
	if rows[0].Operation != EffectNotice || rows[0].Issue != "TEST-7" || rows[0].OutboxRow != 4201 ||
		rows[0].LeaseToken != effectLease || rows[0].Attempts != 2 || string(rows[0].Payload) != `{"tree": "TEST-7"}` ||
		rows[0].Claim != "legion-test-test-7-implementer" || rows[0].Incarnation != "pod-a/3" ||
		rows[0].Reason != "the notice may have reached its receiver" {
		t.Fatalf("the notice row reads %+v, want the seeded notice with its lease, attempts, payload and reason", rows[0])
	}
	if rows[1].ReleaseID != 55 || rows[1].PodUID != "pod-a" {
		t.Fatalf("the teardown row reads %+v, want release 55 and pod pod-a", rows[1])
	}
}

func TestAnEffectSettlesOnceAndOnlyUnderItsOriginalLeaseToken(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	id := seedEffect(t, st, anEffect(EffectLaunchUncertain, testProject, "the launch may have been sent"), "pending", "")

	stale, err := st.SettleEffect(t.Context(), EffectSettlement{ID: id, LeaseToken: effectOtherLease,
		Outcome: "adopted", Evidence: map[string]string{"probe": "alive"}})
	if err != nil {
		t.Fatal(err)
	}
	if state, _, _, _, _ := readEffect(t, st, id); stale || state != "pending" {
		t.Fatalf("a settlement under another lease answered %t and left the row %s, want false and pending", stale, state)
	}

	settled, err := st.SettleEffect(t.Context(), EffectSettlement{ID: id, LeaseToken: effectLease,
		Outcome: "adopted", Evidence: map[string]string{"probe": "alive"}})
	if err != nil {
		t.Fatal(err)
	}
	state, outcome, _, evidence, at := readEffect(t, st, id)
	if !settled || state != "settled" || outcome != "adopted" || !at || evidence != `{"probe": "alive"}` {
		t.Fatalf("the settlement answered %t and left state %q, outcome %q, evidence %q, settled_at %t; want true, settled, adopted, the probe evidence and a time",
			settled, state, outcome, evidence, at)
	}

	again, err := st.SettleEffect(t.Context(), EffectSettlement{ID: id, LeaseToken: effectLease,
		Outcome: "absent", Evidence: map[string]string{"probe": "gone"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, outcome, _, _, _ := readEffect(t, st, id); again || outcome != "adopted" {
		t.Fatalf("a second sweep's settlement answered %t and left outcome %q, want false and the first settlement's adopted", again, outcome)
	}
}

func TestOnlyAPendingEffectUnderItsLeaseTakesTheReasonAnOperatorReads(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	id := seedEffect(t, st, anEffect(EffectReleaseTeardown, testProject, "the delete may have been sent"), "pending", "")

	if err := st.KeepEffectPending(t.Context(), id, effectLease, "teardown target unknown"); err != nil {
		t.Fatal(err)
	}
	if _, _, reason, _, _ := readEffect(t, st, id); reason != "teardown target unknown" {
		t.Fatalf("the pending reason is %q, want the one the sweep wrote", reason)
	}
	if err := st.KeepEffectPending(t.Context(), id, effectOtherLease, "another daemon's reason"); err != nil {
		t.Fatal(err)
	}
	if _, _, reason, _, _ := readEffect(t, st, id); reason != "teardown target unknown" {
		t.Fatalf("a reason written under another lease left %q, want the original lease's reason", reason)
	}
	if _, err := st.SettleEffect(t.Context(), EffectSettlement{ID: id, LeaseToken: effectLease,
		Outcome: "absent", Evidence: map[string]string{"pod": "none"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.KeepEffectPending(t.Context(), id, effectLease, "read again"); err != nil {
		t.Fatal(err)
	}
	if _, _, reason, _, _ := readEffect(t, st, id); reason != "teardown target unknown" {
		t.Fatalf("a settled row took the reason %q, want the row untouched after its settlement", reason)
	}
}

func TestAReleaseObligationIsReadWithItsRecordedTargetAndSettlesOnce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	var id int64
	if err := st.Pool().QueryRow(t.Context(), `insert into release_obligations
		(conversion_id, release_id, kind, stage, project, issue, pod_uid, claim_token)
		select c.conversion_id, 55, 'idle', 'recorded', $1, 'TEST-7', 'pod-a', 'legion-test-test-7-implementer'
		from upgrade_cutover c where c.state <> 'reversed' returning id`, testProject).Scan(&id); err != nil {
		t.Fatalf("seed the release obligation: %v", err)
	}
	owed, err := st.PendingReleaseObligations(t.Context(), testProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(owed) != 1 || owed[0].ID != id || owed[0].ReleaseID != 55 || owed[0].Stage != "recorded" ||
		owed[0].PodUID != "pod-a" || owed[0].Issue != "TEST-7" {
		t.Fatalf("the pending obligations are %+v, want release 55's recorded pod-a of TEST-7", owed)
	}

	settled, err := st.SettleReleaseObligation(t.Context(), id, "deleted")
	if err != nil {
		t.Fatal(err)
	}
	again, err := st.SettleReleaseObligation(t.Context(), id, "absent")
	if err != nil {
		t.Fatal(err)
	}
	var as string
	if err := st.Pool().QueryRow(t.Context(), "select settled_as from release_obligations where id = $1", id).Scan(&as); err != nil {
		t.Fatal(err)
	}
	if !settled || again || as != "deleted" {
		t.Fatalf("the settlements answered %t and %t and left %q, want true, false and the first settlement's deleted", settled, again, as)
	}
	rest, err := st.PendingReleaseObligations(t.Context(), testProject)
	if err != nil || len(rest) != 0 {
		t.Fatalf("the settled obligation is still pending: %+v, %v", rest, err)
	}
}

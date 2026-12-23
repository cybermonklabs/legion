package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/poolguard"
)

func TestOlderCheckSettlementCannotConsumeParentVerificationRepair(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := newCheckStatesRig(t, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully."))
	ctx := poolguard.WithTransactionTracking(t.Context())
	publishGatedSteps(t, rig.handler, ciJobProject, []string{})
	approveVersion(t, rig.handler, rig.verification, "alice", 1)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	eachHeadResult(t, rig.handler, rig.issue, check, "tester", "pass", eachHeadH1)
	wantEvents(t, "the v1 pass", settleOwed(t, rig), stateWant{check, eachHeadH1, "yes", ""})

	assertPublished := func(phase string, wantVersion int, wantState, wantReason string) {
		t.Helper()
		var version int
		var state, reason string
		if err := rig.database.Pool.QueryRow(ctx, `
			select check_version, state, reason from check_states
			where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = $4 and event_seq > 0
		`, rig.issue, ciJobRepository, eachHeadH1, check).Scan(&version, &state, &reason); err != nil {
			t.Fatalf("%s: read the published check: %v", phase, err)
		}
		if version != wantVersion || state != wantState || reason != wantReason {
			t.Fatalf("%s: published v%d %s %q, want v%d %s %q", phase, version, state, reason, wantVersion, wantState, wantReason)
		}
	}
	readPublication := func() (serial int64, basisOwed, parentOwed *string) {
		t.Helper()
		var verificationSerial int64
		if err := rig.database.Pool.QueryRow(ctx, `
			select s.serial, s.verification_serial, s.basis_owed::text, s.parent_verification_owed::text
			from check_state_serials s join check_state_sets sets using (issue_key)
			where s.issue_key = $1 and sets.repo = $2 and sets.head_sha = $3
				and sets.event_seq > 0 and sets.verification_serial is not null
		`, rig.issue, ciJobRepository, eachHeadH1).Scan(&serial, &verificationSerial, &basisOwed, &parentOwed); err != nil {
			t.Fatalf("read the check-state publication and its repair stamps: %v", err)
		}
		if verificationSerial != serial {
			t.Fatalf("Verification serial = %d, publication serial = %d; a legacy serial mismatch could also queue repair", verificationSerial, serial)
		}
		return serial, basisOwed, parentOwed
	}

	rig.upload(t, rig.issue, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully and prints a receipt."))
	settleOwed(t, rig)
	assertPublished("before the upgrade", 2, "no", "no_result")
	before, _, _ := readPublication()

	// While the issue is still an ungated root, compute the draft as the previous release does for an ungated child.
	eachHeadResult(t, rig.handler, rig.issue, check, "tester", "fail", eachHeadH1)
	liveDraft, err := rig.settler.compute(ctx, rig.issue)
	if err != nil {
		t.Fatalf("compute the live draft's result: %v", err)
	}
	parent := rig.fileIssue(t, "Parent of the ungated issue")
	requireTaken(t, "make the standing approval apply to the new child", dispatchRequest(t, rig.handler,
		http.MethodPatch, "/api/v1/issues/"+rig.issue, map[string]any{"parent": parent}, "alice"), http.StatusOK)

	// Give the old writer a repair it knows about, beside the separate repair left by the upgrade.
	rig.exec(t, `update check_state_serials set basis_owed = pg_current_xact_id() where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_state_serials set parent_verification_owed = pg_current_xact_id() where issue_key = $1`, rig.issue)
	_, legacyOwed, parentOwed := readPublication()
	if legacyOwed == nil || parentOwed == nil {
		t.Fatal("the old publication needs an old repair stamp and a separate parent Verification repair stamp")
	}
	liveDraft.basisOwed = legacyOwed
	marks, failures, err := dueMarksOf(ctx, rig.database.Pool, rig.issue)
	if err != nil || len(marks) == 0 {
		t.Fatalf("read the previous release's marks: %v, err = %v", marks, err)
	}
	if _, err := rig.settler.publish(ctx, rig.issue, marks, failures, liveDraft); err != nil {
		t.Fatalf("publish the previous release's settlement: %v", err)
	}
	assertPublished("after the previous release publishes", 2, "no", "fail")
	serial, oldOwed, stillOwed := readPublication()
	if serial <= before || oldOwed != nil || stillOwed == nil || *stillOwed != *parentOwed {
		t.Fatalf("the previous release published serial %d (was %d), old repair stamp present = %t, parent repair stamp unchanged = %t",
			serial, before, oldOwed != nil, stillOwed != nil && *stillOwed == *parentOwed)
	}
	if marks := marksOf(t, rig.database, rig.issue); marks != 0 {
		t.Fatalf("the current settler must discover the repair without ordinary marks, got %d", marks)
	}

	rig.settler.pass(ctx)
	assertPublished("after the current release repairs", 1, "yes", "")
	if _, _, owed := readPublication(); owed != nil {
		t.Fatalf("the repair left the parent Verification stamp %s", *owed)
	}
}

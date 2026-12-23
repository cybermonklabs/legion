package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	readPublication := func(wantLag int64) (serial int64, basisOwed, parentOwed *string) {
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
		if serial-verificationSerial != wantLag {
			t.Fatalf("publication serial = %d, Verification serial = %d; want a lag of %d", serial, verificationSerial, wantLag)
		}
		return serial, basisOwed, parentOwed
	}

	rig.upload(t, rig.issue, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully and prints a receipt."))
	settleOwed(t, rig)
	assertPublished("before the upgrade", 2, "no", "no_result")
	before, _, _ := readPublication(0)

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
	_, legacyOwed, parentOwed := readPublication(0)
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
	serial, oldOwed, stillOwed := readPublication(0)
	if serial <= before || oldOwed != nil || stillOwed == nil || *stillOwed != *parentOwed {
		t.Fatalf("the previous release published serial %d (was %d), old repair stamp present = %t, parent repair stamp unchanged = %t",
			serial, before, oldOwed != nil, stillOwed != nil && *stillOwed == *parentOwed)
	}
	if marks := marksOf(t, rig.database, rig.issue); marks != 0 {
		t.Fatalf("the current settler must discover the repair without ordinary marks, got %d", marks)
	}

	rig.settler.pass(ctx)
	assertPublished("after the current release repairs", 1, "yes", "")
	repairedSerial, basisOwed, parentOwed := readPublication(0)
	if basisOwed != nil || parentOwed != nil {
		t.Fatal("the first repair left a Verification repair stamp")
	}

	// A later ordinary mark does not change the draft or recreate the parent repair stamp.
	rig.exec(t, `select check_states_owe($1)`, rig.issue)
	marks, _, err = dueMarksOf(ctx, rig.database.Pool, rig.issue)
	if err != nil || len(marks) != 1 {
		t.Fatalf("read the later ordinary mark: %v, err = %v", marks, err)
	}
	publishLegacyCheckChange(t, ctx, rig, marks, liveDraft)
	assertPublished("after the legacy writer republishes the draft", 2, "no", "fail")
	legacySerial, basisOwed, parentOwed := readPublication(1)
	if legacySerial != repairedSerial+1 || basisOwed != nil || parentOwed != nil {
		t.Fatalf("legacy publication serial = %d, want %d with neither repair stamp", legacySerial, repairedSerial+1)
	}
	if marks := marksOf(t, rig.database, rig.issue); marks != 0 {
		t.Fatalf("the legacy writer left %d ordinary marks, want none", marks)
	}

	after := lastEventID(t, rig.database)
	repairs := 0
	rig.settler.hooks.afterCompute = func(issue string) {
		if issue == rig.issue {
			repairs++
		}
	}
	rig.settler.pass(ctx)
	assertPublished("after the current settler finds the serial mismatch", 1, "yes", "")
	if serial, basisOwed, parentOwed := readPublication(0); serial != legacySerial+1 || basisOwed != nil || parentOwed != nil {
		t.Fatalf("repair publication serial = %d, want %d with neither repair stamp", serial, legacySerial+1)
	}
	rig.settler.pass(ctx)
	wantEvents(t, "the serial mismatch is repaired once", checkStateEventsAfter(t, rig.database, after),
		stateWant{check, eachHeadH1, "yes", ""})
	if repairs != 1 {
		t.Fatalf("computes after the legacy publication = %d, want one", repairs)
	}
}

// publishLegacyCheckChange replays the pre-Verification-basis writer's transaction for one
// changed check at an already published head whose check set did not change.
func publishLegacyCheckChange(t *testing.T, ctx context.Context, rig *checkStatesRig, marks []int64, draft checkStatesComputed) {
	t.Helper()
	if len(draft.heads) != 1 || len(draft.heads[0].states) != 1 || draft.retry || len(draft.expiries) != 0 {
		t.Fatal("legacy publication fixture needs one check change without a CI retry or expiry")
	}
	head := draft.heads[0]
	state := head.states[0]
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	owner := issueOwner(rig.issue)
	broker := rig.settler.events
	if err := broker.LockOwners(ctx, tx, owner.event(model.CheckStateChangedEventType, model.CheckStatesActor, nil)); err != nil {
		t.Fatal(err)
	}
	serial, err := checkStatesSerial(ctx, tx, rig.issue)
	if err != nil {
		t.Fatal(err)
	}
	serial++
	event, err := broker.Append(ctx, tx, owner.event(model.CheckStateChangedEventType, model.CheckStatesActor, model.CheckStateChangedEventPayload{
		Issue: rig.issue, CheckArtifactID: draft.artifact, Repo: head.repo, Head: head.head, Serial: serial,
		PullRequests: head.pullRequests, Checks: head.checks, Check: &state.check, CheckVersion: &state.version,
		State: &state.state, Reason: state.reason, Roles: state.roles, Results: state.results, CICase: state.ciCase,
	}))
	if err != nil {
		t.Fatal(err)
	}
	key := checkStateKey{head.repo, head.head, state.check}
	if err := upsertCheckState(ctx, tx, rig.issue, key, draft.artifact, state, int64(event.Seq)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		insert into check_state_serials (issue_key, serial) values ($1, $2)
		on conflict (issue_key) do update set serial = excluded.serial`, rig.issue, serial); err != nil {
		t.Fatalf("store the legacy publication serial: %v", err)
	}
	if _, err := tx.Exec(ctx, `delete from check_states_owed where id = any($1)`, marks); err != nil {
		t.Fatalf("delete the marks settled by the legacy writer: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	broker.Publish(event)
}

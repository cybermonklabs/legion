package api

import (
	"testing"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const closeBasisVerificationText = "The work is ready.\n"

func TestVerificationVersionWriteRefreshesLiveCloseBasis(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"upload", "edit"} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			rig, _, key, _ := newWorkLedgerRigOn(t, testServerOptions{settle: pastTheRun})
			owner := "/api/v1/issues/" + key
			verification := uploadDocument(t, rig.handler, owner, "verification.md", closeBasisVerificationText)
			seedCloseBasisDelivery(t, rig, key, 1)
			approveVersion(t, rig.handler, verification.Artifact.ID, "alice", 1)
			requireStoredVerificationBasis(t, rig, key, new(int64(1)), true)

			stream, cancel := rig.deps.Events.Subscribe()
			defer cancel()
			const changed = "The work needs another check."
			var written model.Version
			switch writer {
			case "upload":
				written = uploadDocument(t, rig.handler, owner, "verification.md", changed+"\n").Version
			case "edit":
				written = editIssueDocument(t, rig.handler, key, verification.Artifact.Slug, []map[string]any{
					{"op": "replace", "find": "The work is ready.", "with": changed},
				})
			}
			if written.Number != 2 {
				t.Fatalf("wrote version %d, want 2", written.Number)
			}
			requireStoredVerificationBasis(t, rig, key, nil, false)
			requireLiveVerificationBasis(t, rig, stream, key, nil, false)
		})
	}
}

func TestVerificationApprovalCarryRefreshesLiveCloseBasis(t *testing.T) {
	t.Parallel()
	rig, _, key, _ := newWorkLedgerRig(t)
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md", closeBasisVerificationText)
	artifactID := verification.Artifact.ID
	approveVersion(t, rig.handler, artifactID, "alice", 1)
	seedCloseBasisDelivery(t, rig, key, 2)

	ctx := t.Context()
	if _, err := rig.database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors)
		select artifact_id, 2, markdown, authors from artifact_versions where artifact_id=$1 and number=1`, artifactID); err != nil {
		t.Fatal(err)
	}
	stream, cancel := rig.deps.Events.Subscribe()
	defer cancel()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := rig.deps.Events.LockOwners(ctx, tx, model.Event{IssueKey: &key}); err != nil {
		t.Fatal(err)
	}
	documentCtx, ledger := rig.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if err := docs.CarryUploadedApproval(documentCtx, tx, rig.deps.Events, rig.deps.SpecForm.carryBreaksForm,
		artifactID, 2, closeBasisVerificationText, nil, rig.deps.Origins); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireReviewCarriedWith(t, rig.handler, artifactID, 2, 1, restoreSentence(1), nil)
	requireStoredVerificationBasis(t, rig, key, new(int64(2)), true)
	requireLiveVerificationBasis(t, rig, stream, key, new(int64(2)), true)
}

func TestVerificationReviewRefreshesLiveCloseBasisOnlyWithWorkRecord(t *testing.T) {
	t.Parallel()
	rig, _, key, _ := newWorkLedgerRig(t)
	stream, cancel := rig.deps.Events.Subscribe()
	defer cancel()
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md", closeBasisVerificationText)
	approveVersion(t, rig.handler, verification.Artifact.ID, "alice", 1)
	var premature bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from issue_close_basis where issue_key=$1)
		or exists (select from events where issue_key=$1 and type='issue.close_basis')`, key).Scan(&premature); err != nil || premature {
		t.Fatalf("basis recorded without work record: %t, %v", premature, err)
	}
	seedCloseBasisDelivery(t, rig, key, 1)
	reviewDocument(t, rig.handler, verification.Artifact.ID, "alice", "changes_requested", "This verification needs a correction.")
	requireStoredVerificationBasis(t, rig, key, nil, false)
	requireLiveVerificationBasis(t, rig, stream, key, nil, false)
}

func seedCloseBasisDelivery(t *testing.T, rig *brokerTokenRig, key string, verificationVersion int) {
	t.Helper()
	ctx := t.Context()
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_records(issue_key, record_revision) values ($1,1)`, key); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_delivery_sets(issue_key, record_revision, verification_version, delivers, pull_requests)
		values ($1,1,$2,'repository','[{"repo":"acme/repo","number":17,"task_id":"ship","carrier_issue":""}]')`, key, verificationVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_pr_finalized(issue_key, repo, number, task_id, outcome, merged_commit, base_ref, protected_base)
		values ($1,'acme/repo',17,'ship','merged','bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb','main',true)`, key); err != nil {
		t.Fatal(err)
	}
}

func requireStoredVerificationBasis(t *testing.T, rig *brokerTokenRig, key string, version *int64, holds bool) {
	t.Helper()
	var gotVersion *int64
	var gotHolds bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select verification_version, holds from issue_close_basis where issue_key=$1`, key).Scan(&gotVersion, &gotHolds); err != nil {
		t.Fatal(err)
	}
	if gotHolds != holds || !equalVerificationVersion(gotVersion, version) {
		t.Fatalf("stored basis for %s: holds=%t verification_version=%v; want holds=%t verification_version=%v", key, gotHolds, gotVersion, holds, version)
	}
}

func requireLiveVerificationBasis(t *testing.T, rig *brokerTokenRig, stream <-chan model.Event, key string, version *int64, holds bool) {
	t.Helper()
	for {
		select {
		case event, ok := <-stream:
			if !ok {
				t.Fatal("the live event stream closed")
			}
			if event.Type != engineevent.EngineEventIssueCloseBasis || event.IssueKey == nil || *event.IssueKey != key {
				continue
			}
			var gotVersion *int64
			var gotHolds bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select (engine_payload->'payload'->>'verification_version')::bigint,
				(engine_payload->'payload'->>'holds')::boolean from events where id=$1`, event.ID).Scan(&gotVersion, &gotHolds); err != nil {
				t.Fatalf("live event %d was not committed: %v", event.ID, err)
			}
			if gotHolds != holds || !equalVerificationVersion(gotVersion, version) {
				t.Fatalf("live basis for %s: holds=%t verification_version=%v; want holds=%t verification_version=%v", key, gotHolds, gotVersion, holds, version)
			}
			return
		default:
			t.Fatal("the writer returned without publishing its committed close basis to the live subscriber")
		}
	}
}

func equalVerificationVersion(a, b *int64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func TestSettledCICheckRefreshesCloseBasis(t *testing.T) {
	t.Parallel()
	rig, _, key, _ := newWorkLedgerRig(t)
	const repo = "acme/repo"
	setDefaultRepository(t, rig.handler, "WORK", repo)
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md",
		checkStatesBlock("compile", ciCheckOrdinary+` ci_check="compile"`, "The delivered code builds."))
	seedCloseBasisDelivery(t, rig, key, verification.Version.Number)
	writeHead(t, rig.database, repo, 17, eachHeadH1, "merged", key)
	approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
	requireStoredVerificationBasis(t, rig, key, new(int64(verification.Version.Number)), false)

	ctx := t.Context()
	settler := newCheckStatesSettler(&server{deps: rig.deps}, nil, checkStatesTestSchedule, checkStatesHooks{})
	computed := checkStatesComputed{
		artifact: &verification.Artifact.ID,
		heads: []headStates{{
			repo: repo, head: eachHeadH1, pullRequests: []int{17}, checks: []string{"compile"},
			states: []checkStateAt{{check: "compile", state: "yes", version: verification.Version.Number, isCI: true}},
		}},
	}
	if err := settler.prepareEngineCheckStateHooks(ctx, key, &computed); err != nil {
		t.Fatal(err)
	}
	if _, err := settler.publish(ctx, key, markIDs(marksHeld(t, rig.database, key)), 0, computed); err != nil {
		t.Fatal(err)
	}
	requireStoredVerificationBasis(t, rig, key, new(int64(verification.Version.Number)), true)
}

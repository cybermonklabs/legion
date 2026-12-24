package api

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const closeBasisVerificationText = "The work is ready.\n"

func TestConfirmedMergeRefreshesCloseBasisWithoutRegisteredAPI(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const issue = "FINAL-1"
	const repo = "acme/widgets"
	const number = 421
	head := strings.Repeat("a", 40)
	commit := strings.Repeat("b", 40)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('FINAL', 'Finalization', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
		 values ('FINAL-1', 'FINAL', 1, 'Finalize a delivery', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issue_engine_state (issue_key, mode) values ('FINAL-1', 'a2')`,
		`insert into work_records (issue_key, record_revision) values ('FINAL-1', 8)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	broker := events.NewBroker()
	if err := delivery.UpsertPullRequestHead(ctx, database.Pool, broker, delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head, BaseRef: "main", State: "open", IssueKey: new(issue), AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	refresh := newCloseBasisRefresh(broker, delivery.NewAttributor(), ParentStatusRule{})
	written, err := delivery.FinalizeConfirmedMerge(ctx, tx, broker, refresh, repo, number, head, commit, "main", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var finalized string
	if err := database.Pool.QueryRow(ctx, `select merged_commit from work_pr_finalized where issue_key=$1 and repo=$2 and number=$3`,
		issue, repo, number).Scan(&finalized); err != nil || finalized != commit {
		t.Fatalf("merge receipt: commit=%q, err=%v", finalized, err)
	}
	var revision int64
	if err := database.Pool.QueryRow(ctx, `select work_record_revision from issue_close_basis where issue_key=$1`, issue).Scan(&revision); err != nil || revision != 8 {
		t.Fatalf("confirmed merge committed without refreshing close basis: record revision=%d, err=%v", revision, err)
	}
	for _, event := range written {
		if event.Type == engineevent.EngineEventIssueCloseBasis {
			return
		}
	}
	t.Fatal("finalizer did not return the close-basis event for publication")
}

func TestVerificationDocumentRefreshesCloseBasisWithoutRegisteredAPI(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const project, key = "VERIFY", "VERIFY-1"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('VERIFY', 'Verification', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
		 values ('VERIFY-1', 'VERIFY', 1, 'Verify a delivery', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issue_engine_state (issue_key, mode) values ('VERIFY-1', 'a2')`,
		`insert into work_records (issue_key, record_revision) values ('VERIFY-1', 8)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	deps, err := NewDeps(withDocumentService(t, DepsInput{Store: database}))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := deps.Events.LockOwners(ctx, tx, model.Event{IssueKey: new(key)}); err != nil {
		t.Fatal(err)
	}
	stream, cancel := deps.Events.Subscribe()
	defer cancel()
	documentCtx, ledger := deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	actor := model.Actor{Kind: "user", ID: "alice"}
	artifact, written, err := docs.CreateDocument(documentCtx, deps.Docs, docs.NewArtifact{
		IssueKey: new(key), Project: new(project), RefPrefix: key, Slug: "verification-md",
		Name: "verification.md", Role: new(model.ArtifactRoleVerification), CreatedBy: actor,
	}, ":::check{#files when=\"before_merge\"}\nThe delivered files are present.\n:::\n")
	if err != nil {
		t.Fatalf("write the verification document: %v", err)
	}
	var created model.Event
	if err := ledger.Queue(func(batch *store.WriteBatch) error {
		event := model.Event{IssueKey: new(key), Type: "artifact.created", Actor: actor, Payload: docs.ArtifactCreatedEventPayload(artifact, written.Changes)}
		if err := deps.Events.QueueAppend(batch, event, func(event model.Event) { created = event }); err != nil {
			return err
		}
		graphstore.QueueCaused(batch, written.Node, graphstore.LatestEvent)
		graphstore.QueueCaused(batch, written.Blocks, graphstore.LatestEvent)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the verification document: %v", err)
	}
	var eventID int64
	if err := database.Pool.QueryRow(ctx, `select e.id from issue_close_basis b join events e on e.issue_key=b.issue_key
		join engine_events p on p.owner_event_id=e.id
		where b.issue_key=$1 and b.work_record_revision=8 and not b.holds and b.verification_version is null
		and b.unmet @> '[{"condition":"check","ref":"dispatch://VERIFY-1/artifact/verification-md#b-files"}]'::jsonb
		and e.id>$2 and e.type='issue.close_basis' and e.payload->'payload'->'unmet'=b.unmet
		and (p.payload->'payload'->>'basis_revision')::bigint=b.basis_revision`, key, created.ID).Scan(&eventID); err != nil {
		t.Fatalf("the verification write did not store a basis and event for its unmet check: %v", err)
	}
	select {
	case event := <-stream:
		if event.ID != eventID || event.Type != engineevent.EngineEventIssueCloseBasis {
			t.Fatalf("published event = %d %s; want committed close-basis event %d", event.ID, event.Type, eventID)
		}
	default:
		t.Fatal("the verification write did not publish its committed close-basis event")
	}
}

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
			if err := rig.database.Pool.QueryRow(t.Context(), `select (payload->'payload'->>'verification_version')::bigint,
				(payload->'payload'->>'holds')::boolean from engine_events where owner_event_id=$1`, event.ID).Scan(&gotVersion, &gotHolds); err != nil {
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

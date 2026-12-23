package api

import (
	"net/http"
	"testing"
)

func TestCloseCheckPlacementRechecksHeadAndDeliveryRevisionInTransaction(t *testing.T) {
	t.Parallel()
	rig, _, key, _ := newWorkLedgerRig(t)
	ctx := t.Context()
	const (
		repo  = "acme/repo"
		head  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		merge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	if _, err := rig.database.Pool.Exec(ctx, `update issues set repo=$2 where key=$1`, key, repo); err != nil {
		t.Fatal(err)
	}
	verification := uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md",
		":::check{#files when=\"before_merge\"}\nThe delivered files are present.\n:::\n")
	approveVersion(t, rig.handler, verification.Artifact.ID, "alice", verification.Version.Number)
	writeKnownMergeOnBase(t, rig.database, repo, 17, head, key, "main", merge)
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`insert into work_records(issue_key, record_revision) values ($1,2)`, []any{key}},
		{`insert into work_delivery_sets(issue_key, record_revision, verification_version, delivers, pull_requests)
		  values ($1,1,$2,'repository','[{"repo":"acme/repo","number":17,"task_id":"ship","carrier_issue":""}]')`, []any{key, verification.Version.Number}},
		{`insert into work_pr_finalized(issue_key, repo, number, task_id, outcome, merged_commit, base_ref, protected_base)
		  values ($1,$2,17,'ship','merged',$3,'main',true)`, []any{key, repo, merge}},
	} {
		if _, err := rig.database.Pool.Exec(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	record := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/results", map[string]string{
		"check": "files", "verdict": "pass", "commit": head, "observed": "The files were present.",
		"negative_control": "Remove the delivered file; the check refuses the incomplete tree.",
	}, "alice")
	requireTaken(t, "record the check", record, http.StatusCreated)
	preloaded, err := rig.served.preloadEngineCloseChecks(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	issue := engineIssue{Key: key, RunEpoch: 1, ModeEpoch: 1}
	basis, err := rig.served.engineCloseBasisWithPlacement(ctx, tx, issue, 2, preloaded)
	if err != nil || len(basis.Unmet) != 0 {
		t.Fatalf("unchanged heads with a newer work record revision: %+v, %v", basis, err)
	}
	reviewTx, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if tag, err := reviewTx.Exec(ctx, `update artifact_reviews set id=gen_random_uuid() where id=$1`, preloaded.reviewID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("change the preloaded review: %v, %v", tag, err)
	}
	basis, err = rig.served.engineCloseBasisWithPlacement(ctx, reviewTx, issue, 2, preloaded)
	if err != nil || len(basis.Unmet) != 2 || basis.Unmet[0].Condition != "delivery_set" || basis.Unmet[1].Condition != "check" {
		t.Fatalf("the preloaded review changed inside the transaction: %+v, %v", basis, err)
	}
	if err := reviewTx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state,issue_key)
		values ($1,18,$2,'work/parallel','main','open',$3)`, repo, head, key); err != nil {
		t.Fatal(err)
	}
	basis, err = rig.served.engineCloseBasisWithPlacement(ctx, tx, issue, 2, preloaded)
	if err != nil || len(basis.Unmet) != 1 || basis.Unmet[0].Condition != "check" {
		t.Fatalf("the preloaded subject changed inside the transaction: %+v, %v", basis, err)
	}
	if _, err := tx.Exec(ctx, `update work_delivery_sets set invalidated_at_revision=2 where issue_key=$1`, key); err != nil {
		t.Fatal(err)
	}
	basis, err = rig.served.currentEngineCloseBasis(ctx, tx, issue, 2)
	if err != nil || len(basis.Unmet) != 1 || basis.Unmet[0].Condition != "delivery_set" {
		t.Fatalf("database-only basis with current head and obsolete delivery: %+v, %v", basis, err)
	}
}

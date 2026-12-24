package api

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestCloseCommitOnBranchesReadsStoredFactsInTransaction(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	const (
		repo  = "Acme/Repo"
		sha   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		merge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	now := time.Now().Truncate(time.Second)
	reads := closeCheckReads{q: tx, now: now}
	branches := []closeMerge{{repo: repo, branch: "main", commit: merge}}
	assertPlacement := func(stage, want string) {
		t.Helper()
		if got, err := closeCommitOnBranches(ctx, &reads, branches, sha); got != want || err != nil {
			t.Fatalf("%s: placement = %q, %v; want %q", stage, got, err, want)
		}
	}
	assertPlacement("no branch or hold fact", model.CommitUnknown)
	if _, err := tx.Exec(ctx, `insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values ('acme/repo', 'main', $1, false, $2)`, sha, now); err != nil {
		t.Fatal(err)
	}
	assertPlacement("fresh negative branch fact", model.CommitOtherCommit)
	reads.now = now.Add(delivery.BranchCommitStaleAfter)
	assertPlacement("negative branch fact at expiry", model.CommitUnknown)
	if _, err := tx.Exec(ctx, `update branch_commits set on_branch=true where repo='acme/repo' and branch='main' and sha=$1`, sha); err != nil {
		t.Fatal(err)
	}
	assertPlacement("old positive branch fact with no hold fact", model.CommitUnknown)
	if _, err := tx.Exec(ctx, `insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		values ('acme/repo', $1, $2, false, $3)`, sha, merge, now); err != nil {
		t.Fatal(err)
	}
	assertPlacement("old negative hold fact", model.CommitOtherCommit)
	if _, err := tx.Exec(ctx, `update commit_holds set holds=true where repo='acme/repo' and commit_sha=$1 and merge_sha=$2`, sha, merge); err != nil {
		t.Fatal(err)
	}
	assertPlacement("old positive facts in the transaction", model.CommitAtBasis)
	reads.q = pool
	assertPlacement("uncommitted facts outside the transaction", model.CommitUnknown)
}

func TestCloseDefaultBranchReadsStoredFactsInTransaction(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	const repo = "Acme/Shared"
	reads := closeCheckReads{q: tx}
	assertDefault := func(stage, want string) {
		t.Helper()
		if got, err := reads.defaultBranch(ctx, repo); err != nil || got != want {
			t.Errorf("%s: default branch = %q, %v; want %q", stage, got, err, want)
		}
	}
	if _, err := tx.Exec(ctx, `insert into repository_protected_bases (repo,base_ref,source)
		values ('acme/shared','release','explicit')`); err != nil {
		t.Fatal(err)
	}
	assertDefault("explicit protection alone", "")
	if _, err := tx.Exec(ctx, `insert into repository_protected_bases (repo,base_ref,source)
		values ('acme/shared','trunk','github_default')`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into merge_window_repositories (repo,default_branch,base_sha,required_checks,read_at)
		values ('ACME/SHARED','','head','{}',now())`); err != nil {
		t.Fatal(err)
	}
	assertDefault("empty window falls back to GitHub", "trunk")
	if _, err := tx.Exec(ctx, `insert into merge_window_repositories (repo,default_branch,base_sha,required_checks,read_at)
		values ('Acme/Shared','old','head','{}',now()-interval '2 minutes'),
		       ('acme/shared','main','head','{}',now()-interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	assertDefault("newest nonempty window", "main")
	reads.defaults = map[string]defaultBranchAnswer{repo: {branch: "trunk"}}
	assertDefault("branch changed since prefetch", "")
	reads.reader = &comparisonReader{defaults: reads.defaults}
	assertDefault("comparison uses its prefetched branch", "trunk")
	reads = closeCheckReads{q: pool}
	assertDefault("uncommitted facts outside the transaction", "")
}

func TestCloseCheckReadsReturnTransactionErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tx, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	const (
		repo  = "acme/repo"
		sha   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		merge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	reads := closeCheckReads{q: tx}
	if got, err := reads.branch(ctx, repo, "main", sha); got != delivery.BranchUnknown || !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("branch read on a closed transaction = %v, %v; want unknown and ErrTxClosed", got, err)
	}
	if got, err := reads.holds(ctx, repo, sha, merge); got != delivery.HoldUnknown || !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("hold read on a closed transaction = %v, %v; want unknown and ErrTxClosed", got, err)
	}
	if got, err := reads.defaultBranch(ctx, repo); got != "" || !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("default branch read on a closed transaction = %q, %v; want empty and ErrTxClosed", got, err)
	}
}

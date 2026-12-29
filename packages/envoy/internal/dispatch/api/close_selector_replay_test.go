package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type closeSelectorFlip struct {
	stage atomic.Int32
	on    func()
	off   func()
}

type closeSelectorFlipKey struct{}

func (f *closeSelectorFlip) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "close_candidates as (") && f.stage.CompareAndSwap(1, 2) {
		return context.WithValue(ctx, closeSelectorFlipKey{}, 1)
	}
	if strings.Contains(data.SQL, "where check_artifact_id = $1::uuid") && f.stage.CompareAndSwap(2, 3) {
		return context.WithValue(ctx, closeSelectorFlipKey{}, 2)
	}
	return ctx
}

func (f *closeSelectorFlip) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.Err != nil {
		return
	}
	switch ctx.Value(closeSelectorFlipKey{}) {
	case 1:
		f.on()
	case 2:
		f.off()
		f.stage.Store(4)
	}
}

func TestACloseBindsItsLiveChecksToTheCapturedApprovalSelector(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		for _, flips := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/off_on_off=%t", path.name, flips), func(t *testing.T) {
				t.Parallel()
				flip := &closeSelectorFlip{}
				options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind())
				options.store, options.tracer = storetest.Open(t), flip
				handler, _, _, _ := newRegisteredTestServer(t, options)
				database := options.store
				issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A close uses the captured Verification selector").Key
				publishGatedSteps(t, handler, "CLOSE", []string{model.GatedStepCriteria})
				document := uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", ciCheckBlock("k1", `when="after_merge"`)).Artifact.ID
				writeKnownMergeOnBase(t, database, closeCheckRepo, 12, mergeCommit, issue, "main", mergeCommit)
				closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
				writeBranchAnswer(t, database, closeCheckRepo, "main", headCommit, true)
				closeHolds(t, database, closeCheckRepo, headCommit, mergeCommit, true)
				approveVersion(t, handler, document, "alice", 1)
				requireTaken(t, "add a check with no result", editDocument(t, handler, document, map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ciCheckBlock("k2", `when="after_merge"`)}},
				}), http.StatusOK)
				waitForArtifactVersion(t, handler, document, 2)
				if flips {
					flip.off = func() {
						seedExec(t, database, "select the current Verification", `update projects set gated_steps = '{}' where key = 'CLOSE'`)
					}
					flip.on = func() {
						seedExec(t, database, "select the approved Verification", `update projects set gated_steps = '{criteria}' where key = 'CLOSE'`)
					}
					flip.off()
					flip.stage.Store(1)
				}
				answer := closeRequestClose(t, handler, issue, path.statusChange)
				if flips {
					closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k2 (no, no_result)")
					if got := flip.stage.Load(); got != 4 {
						t.Fatalf("selector flip reached stage %d, want both writes during the live read", got)
					}
					closeCheckStatus(t, database, issue, "triage", false)
					if got := countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); got != 0 {
						t.Errorf("the refused close appended %d issue.closed events, want none", got)
					}
					return
				}
				requireTaken(t, "close on the stable approved passing version", answer, http.StatusOK)
				closeCheckStatus(t, database, issue, "done", true)
			})
		}
	}
}

func TestAClosePreservesAFrozenRefusalAtAnExistingPullRequestNumber(t *testing.T) {
	t.Parallel()
	passed := fmt.Sprintf("%040d", 113)
	for _, path := range closeRequestPaths {
		for _, row := range []struct {
			name, state, sha string
			changes          bool
		}{
			{name: "different_head", state: "open", sha: passed},
			{name: "different_state", state: "closed", sha: headCommit},
			{name: "changed_stored_proof", state: "open", sha: passed, changes: true},
		} {
			t.Run(path.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
				issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A held refusal keeps its exact pull request head").Key
				closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
				merged := closeCheckStoredMerge(t, database, issue)
				closeCheckResult(t, handler, issue, "k1", "pass", merged)
				closeCheckResult(t, handler, issue, "k1", "pass", passed)
				closeCheckResult(t, handler, issue, "k1", "fail", headCommit)
				writePullRequestHeads(t, database, pullRequestHead{repo: closeCheckRepo, number: 13, state: row.state, issue: issue})
				seedExec(t, database, "store a different head or state for the same pull request", `
					update pull_request_heads set head_sha = $1 where repo = $2 and number = 13
				`, row.sha, closeCheckRepo)
				fake.answers(closeAnswerAt(headCommit, openPullAt(13, issue)(closeCheckRepo, headCommit)))
				forgetCommitPullReads(t, served)
				finish := closeCheckHoldDiscovery(t, handler, served, issue, closeCheckRepo, headCommit)
				defer finish()
				closeUnstoredPredicate(t, database, closeCheckRepo, headCommit, issue)
				check := checkOf(t, readResults(t, handler, issue), "k1")
				if check.PassStands.Answer != model.PassStandsNo || len(check.PassStands.Subjects) != 1 ||
					check.PassStands.Subjects[0].Basis.Commit != headCommit {
					t.Fatalf("the held live answer = %+v, want only the failing request head", check.PassStands)
				}
				var confirmations atomic.Int64
				served.closeConfirming = func(context.Context, string) func() {
					if confirmations.Add(1) == 1 && row.changes {
						seedExec(t, database, "persist the newly observed head before confirmation", `
							update pull_request_heads set head_sha = $1 where repo = $2 and number = 13
						`, headCommit, closeCheckRepo)
					}
					return nil
				}
				closeCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange), http.StatusConflict, closeCheckNotPassing, "k1 (no, fail)")
				if got := confirmations.Load(); row.changes && got < 2 {
					t.Errorf("the changed stored proof was confirmed %d times, want a reread", got)
				}
				closeCheckStatus(t, database, issue, "triage", false)
				if got := countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, issue); got != 0 {
					t.Errorf("the refused close appended %d issue.closed events, want none", got)
				}
			})
		}
	}
}

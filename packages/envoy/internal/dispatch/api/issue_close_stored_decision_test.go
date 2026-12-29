package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func countVerifiedCloseConfirmations(rig verifiedCloseRig, before func()) *atomic.Int64 {
	var confirmations atomic.Int64
	rig.served.closeConfirming = func(context.Context, string) func() {
		if confirmations.Add(1) == 1 && before != nil {
			before()
		}
		return nil
	}
	return &confirmations
}

func newDocumentCloseRig(t *testing.T, project string) verifiedCloseRig {
	t.Helper()
	rig := newCloseRig(t, project)
	publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
	rig.approveVerification(t, closeDocumentCheck)
	return rig
}

func storedCarries(t *testing.T, rig verifiedCloseRig, sha string) int64 {
	t.Helper()
	return countRows(t, rig.database, `select count(*) from branch_commits where repo = lower($1) and sha = $2 and on_branch`, closeRepo, sha)
}

// The verified close's read stores what it learns from GitHub, so the decision over the stored
// facts agrees with it at the first confirmation and the close is taken on its first request.
func TestAVerifiedCloseIsConfirmedOverTheFactsItsReadStored(t *testing.T) {
	t.Parallel()
	rig := newDocumentCloseRig(t, "VCSA")
	rig.record(t, "d1", "pass", mergeCommit)
	if got := storedCarries(t, rig, mergeCommit); got != 0 {
		t.Fatalf("premise: storage holds %d answers that main carries %s before the close, want the close's read to learn it", got, mergeCommit)
	}
	confirmations := countVerifiedCloseConfirmations(rig, nil)
	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	if got := confirmations.Load(); got != 1 {
		t.Errorf("the verified close confirmed %d reads, want its first", got)
	}
	if got := storedCarries(t, rig, mergeCommit); got != 1 {
		t.Errorf("the verified close's read stored %d answers that main carries %s, want GitHub's one", got, mergeCommit)
	}
	if rig.status(t) != "done" || rig.events(t, "issue.closed") != 1 {
		t.Fatalf("after the verified close %s is %s, want done once", rig.issue, rig.status(t))
	}
}

// A pass whose branch answer storage does not hold rests on an answer only the request holds, so
// the decision over the stored facts never agrees with it and the verified close answers 503
// ISSUE_CHECKS_CHANGED, leaving the issue open.
func TestAVerifiedCloseDoesNotCommitOnABranchAnswerStorageLacks(t *testing.T) {
	t.Parallel()
	rig := newDocumentCloseRig(t, "VCSB")
	rig.record(t, "d1", "pass", mergeCommit)
	if got := storedCarries(t, rig, mergeCommit); got != 0 {
		t.Fatalf("premise: storage holds %d answers that main carries %s before the close, want none", got, mergeCommit)
	}
	closeCheckRefuseWrites(t, rig.database, "branch_commits", "true")
	confirmations := countVerifiedCloseConfirmations(rig, nil)
	wantCloseError(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), apicode.IssueChecksChanged)
	if got := confirmations.Load(); got != closeCheckAttempts {
		t.Errorf("the verified close confirmed %d reads, want %d", got, closeCheckAttempts)
	}
	if rig.status(t) == "done" || rig.events(t, "issue.closed") != 0 || rig.closeRecords(t) != 0 {
		t.Fatalf("the unconfirmed close left %s %s with %d close records", rig.issue, rig.status(t), rig.closeRecords(t))
	}
}

// A negative branch answer that expires between the verified close's read and its confirmation
// makes the close read again, and the new read's GitHub answer places the newer failure on the
// branch, so the close is refused as on main; with the answer fresh, the older pass stands.
func TestAVerifiedCloseReadsAgainABranchAnswerThatExpiredAfterItsRead(t *testing.T) {
	t.Parallel()
	for _, aged := range []bool{true, false} {
		name := "fresh"
		if aged {
			name = "aged"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newDocumentCloseRig(t, map[bool]string{true: "VCSC", false: "VCSD"}[aged])
			rig.record(t, "d1", "pass", headCommit)
			rig.record(t, "d1", "fail", mergeCommit)
			writeBranchAnswer(t, rig.database, closeRepo, "main", headCommit, true)
			writeBranchAnswer(t, rig.database, closeRepo, "main", mergeCommit, false)
			var age func()
			if aged {
				age = func() {
					seedExec(t, rig.database, "the negative branch answer expires after the read", `
						update branch_commits set checked_at = checked_at - interval '6 minutes'
						where repo = lower($1) and branch = 'main' and sha = $2 and not on_branch
					`, closeRepo, mergeCommit)
				}
			}
			confirmations := countVerifiedCloseConfirmations(rig, age)
			answer := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if !aged {
				wantClosed(t, answer, closeOutcomeClosed)
				if got := confirmations.Load(); got != 1 {
					t.Errorf("the verified close confirmed %d reads, want its first", got)
				}
				return
			}
			wantCloseRefused(t, answer, apicode.CloseCheckFailed, "d1 (no, fail)")
			if got := confirmations.Load(); got != 2 {
				t.Errorf("the verified close confirmed %d reads, want 2", got)
			}
			if rig.status(t) == "done" || rig.closeRecords(t) != 1 {
				t.Fatalf("the refused close left %s %s with %d close records, want it open with the refusal's", rig.issue, rig.status(t), rig.closeRecords(t))
			}
			if got := storedCarries(t, rig, mergeCommit); got != 1 {
				t.Errorf("the read again stored %d answers that main carries %s, want GitHub's one", got, mergeCommit)
			}
		})
	}
}

// The read of a verified close's state confirms each stored branch answer its read looked up, as
// main's StillCurrent did: a row that changes between the read and the confirmation makes the
// read run again, and a row that changes at every attempt answers 503 ISSUE_CHECKS_CHANGED.
func TestTheVerifiedCloseStateReadsAgainABranchRowThatChangesDuringTheRead(t *testing.T) {
	t.Parallel()
	for _, every := range []bool{true, false} {
		name := "once"
		if every {
			name = "every_attempt"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newDocumentCloseRig(t, map[bool]string{true: "VCSE", false: "VCSF"}[every])
			rig.record(t, "d1", "pass", mergeCommit)
			writeBranchAnswer(t, rig.database, closeRepo, "main", mergeCommit, true)
			var attempts atomic.Int64
			rig.served.closeConfirming = func(context.Context, string) func() {
				attempt := attempts.Add(1)
				switch {
				case attempt > 1 && !every:
				case attempt%2 == 1:
					seedExec(t, rig.database, "the branch row goes after the read", `
						delete from branch_commits where repo = lower($1) and branch = 'main' and sha = $2
					`, closeRepo, mergeCommit)
				default:
					writeBranchAnswer(t, rig.database, closeRepo, "main", mergeCommit, true)
				}
				return nil
			}
			route := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v2/issues/" + rig.issue + "/close"}}
			response := rig.serve(rig.request(t, route, tourRequest{As: rig.daemon}, ""))
			if every {
				wantCloseError(t, response, apicode.IssueChecksChanged)
				if got := attempts.Load(); got != closeCheckAttempts {
					t.Errorf("the close state confirmed %d reads, want %d", got, closeCheckAttempts)
				}
				return
			}
			state := decodeBody[issueCloseState](t, wantStatus(t, "read the close state", response, http.StatusOK))
			if state.State != "open" || len(state.Blockers) != 0 {
				t.Errorf("the close state read again is %s with blockers %+v, want open with none", state.State, state.Blockers)
			}
			if got := attempts.Load(); got != 2 {
				t.Errorf("the close state confirmed %d reads, want 2", got)
			}
		})
	}
}

func newParentedDocumentCloseRig(t *testing.T, project string) (verifiedCloseRig, string) {
	t.Helper()
	rig := newDocumentCloseRig(t, project)
	rig.record(t, "d1", "pass", mergeCommit)
	parent := issueInRepository(t, rig.handler, rig.project, closeRepo, "The parent of a verified close")
	wantStatus(t, "put the issue under its parent", dispatchRequest(t, rig.handler, http.MethodPatch,
		"/api/v1/issues/"+rig.issue, map[string]any{"parent": parent.Key}, "alice"), http.StatusOK)
	return rig, parent.Key
}

func waitsOnACloseLock(t testing.TB, rig verifiedCloseRig) bool {
	var waiting bool
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select exists (select from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock'
			  and (query like '%dispatch-delivery-evidence-deployment%' or query like '%dispatch-issue-dependencies%'
			       or query like '%owner_lock(%'))
	`).Scan(&waiting); err != nil {
		t.Errorf("read the lock waits of the close's database: %v", err)
	}
	return waiting
}

// writeDuringTheConfirmation closes rig's issue and starts write as the close confirms its read
// inside its transaction. It answers the close's response and whether write then waited on a lock
// of the close's transaction rather than landing between the close's reads.
func writeDuringTheConfirmation(t *testing.T, rig verifiedCloseRig, write func(context.Context) error) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	written := make(chan error, 1)
	var started, waited atomic.Bool
	rig.served.closeConfirming = func(context.Context, string) func() {
		if started.Swap(true) {
			return nil
		}
		go func() { written <- write(context.WithoutCancel(t.Context())) }()
		waited.Store(testwait.Until(t, "the write to land or to wait on a lock of the close", func() (bool, bool) {
			select {
			case err := <-written:
				written <- err
				return false, true
			default:
			}
			return true, waitsOnACloseLock(t, rig)
		}))
		return nil
	}
	response := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
	if err := testwait.Receive(t, "the write started during the close", written); err != nil {
		t.Fatalf("the write started during the close: %v", err)
	}
	if !started.Load() {
		t.Fatalf("the close answered %d %s without confirming its read", response.Code, response.Body.String())
	}
	return response, waited.Load()
}

// A committing close takes the delivery evidence lock exclusive before its owner locks, and holds
// its own and its parent's owner locks and the dependency locks, so a write of what its confirmation
// reads that starts while it confirms waits until it commits: a pull request that merged through
// the parent's merge, a finalization of the parent's pull request, and a cancellation of the closing
// issue's task.
func TestTheWritersOfWhatACloseConfirmsWaitUntilItCommits(t *testing.T) {
	t.Parallel()
	const (
		parentHead  = "7171717171717171717171717171717171717171"
		parentMerge = "7272727272727272727272727272727272727272"
		joinerMerge = "7373737373737373737373737373737373737373"
		finalMerge  = "7474747474747474747474747474747474747474"
	)
	headWrite := func(rig verifiedCloseRig, head delivery.PullRequestHead) func(context.Context) error {
		head.PullRepositoryID, head.PullRequestID = testPullIDs(head.Repo, head.Number)
		head.URL = "https://github.com/" + head.Repo + "/pull/" + strconv.Itoa(head.Number)
		return func(ctx context.Context) error {
			return delivery.UpsertPullRequestHead(ctx, rig.database.Pool, rig.served.deps.Events, head)
		}
	}
	t.Run("joiner", func(t *testing.T) {
		t.Parallel()
		rig, parent := newParentedDocumentCloseRig(t, "VCWA")
		writeKnownMergeOnBase(t, rig.database, closeRepo, 71, parentHead, parent, "main", parentMerge)
		response, waited := writeDuringTheConfirmation(t, rig, headWrite(rig, delivery.PullRequestHead{
			Repo: closeRepo, Number: 72, HeadSHA: parentMerge, HeadRef: "release", BaseRef: "main",
			State: "merged", MergeCommitSHA: joinerMerge, AttributionSource: "none",
		}))
		wantClosed(t, response, closeOutcomeClosed)
		if !waited {
			t.Error("the head write of a pull request that merged through the parent's merge landed between the close's reads")
		}
	})
	t.Run("finalization", func(t *testing.T) {
		t.Parallel()
		rig, parent := newParentedDocumentCloseRig(t, "VCWB")
		response, waited := writeDuringTheConfirmation(t, rig, headWrite(rig, delivery.PullRequestHead{
			Repo: closeRepo, Number: 74, HeadSHA: parentHead, HeadRef: "legion/" + parent, BaseRef: "main",
			State: "merged", MergeCommitSHA: finalMerge, IssueKey: &parent, AttributionComplete: true, AttributionSource: "title",
		}))
		wantClosed(t, response, closeOutcomeClosed)
		if !waited {
			t.Error("the finalization of the parent's pull request landed between the close's reads")
		}
		if got := rig.eventCount(t, parent, delivery.FinalizedEventType); got != 1 {
			t.Errorf("the parent holds %d finalizations after the close, want the write's one", got)
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		t.Parallel()
		rig, _ := newParentedDocumentCloseRig(t, "VCWC")
		wantStatus(t, "select two tasks", rig.putPlan(t, uuid.NewString(), map[string]any{
			"tasks": []any{closeTask("keep", nil), closeTask("drop", nil)},
		}), http.StatusOK)
		plan := uuid.NewString()
		var cancelled atomic.Int64
		response, waited := writeDuringTheConfirmation(t, rig, func(context.Context) error {
			cancelled.Store(int64(rig.putPlan(t, plan, map[string]any{
				"tasks":         []any{closeTask("keep", nil)},
				"cancellations": []planTaskCancellation{{Task: "drop", Reason: "The close delivers the change without it."}},
			}).Code))
			return nil
		})
		if response.Code >= http.StatusInternalServerError {
			t.Fatalf("the close answered %d %s", response.Code, response.Body.String())
		}
		if !waited {
			t.Errorf("the cancellation of the closing issue's task (answered %d) landed between the close's reads", cancelled.Load())
		}
	})
}

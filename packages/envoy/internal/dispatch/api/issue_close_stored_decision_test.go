package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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

func newDocumentCloseRig(t *testing.T, project string, routes ...gitHubRoute) verifiedCloseRig {
	t.Helper()
	rig := newCloseRig(t, project, routes...)
	publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
	rig.approveVerification(t, closeDocumentCheck)
	return rig
}

func storedCarries(t *testing.T, rig verifiedCloseRig, sha string) int64 {
	t.Helper()
	return countRows(t, rig.database, `select count(*) from branch_commits where repo = lower($1) and sha = $2 and on_branch`, closeRepo, sha)
}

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

func newUnreadMergeCloseRig(t *testing.T, project, mode string) (verifiedCloseRig, *afterMergeGitHub) {
	t.Helper()
	github := &afterMergeGitHub{pulls: map[int]map[string]any{}, pullStatus: map[int]int{}, pullReads: map[int]int{}}
	rig := newDocumentCloseRig(t, project, gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: github.pull}, closeCommitList)
	rig.record(t, "d1", "pass", mergeCommit)
	rig.protectedMerge(t, 70)
	github.setPull(70, afterMergePull(rig.issue, 70, headCommit, "legion/"+strings.ToLower(rig.issue), "main", mergeCommit, "2026-11-21T12:00:00Z"), 0)
	seedExec(t, rig.database, "leave the merge commit of the issue's pull request unread, under a newer event where GitHub's answer is older", `
		update pull_request_heads set merge_commit_sha = '', merged_at = null, attribution_rule = 0,
			event_at = case when $2 then now() + interval '1 day' end
		where repo = $1 and number = 70
	`, closeRepo, mode == "rejected")
	if mode == "store_fails" {
		refuseHeadWrites(t, rig.database, 70)
	}
	rig.served.branches = delivery.Branches{}
	return rig, github
}

// A verified close's read-only read takes the merge of the issue's pull request from GitHub once.
// The close stores it as evidence that appends no event, so the issue keeps the revision the close
// expects and closes. Where that store fails, or where the stored row holds a newer event that
// GitHub's older answer cannot replace, the merge stays missing and the close answers 503 after its
// windows, having asked GitHub once for the pull request and once for the repository's default
// branch, and leaving that answer out of the process cache, which a writer's read keeps.
func TestAVerifiedCloseStoresTheMergeItsReadFetchedWithoutMovingItsRevision(t *testing.T) {
	t.Parallel()
	for project, mode := range map[string]string{"VCSG": "stored", "VCSH": "store_fails", "VCSJ": "rejected"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			rig, github := newUnreadMergeCloseRig(t, project, mode)
			metadata := "/repos/" + closeRepo
			before := closeRequestGets(rig.github, metadata)
			confirmations := countVerifiedCloseConfirmations(rig, nil)
			answer := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
			if got := github.pullReadsOf(70); got != 1 {
				t.Errorf("the verified close read %s#70 from GitHub %d times, want once", closeRepo, got)
			}
			if got := rig.events(t, delivery.FinalizedEventType); got != 0 {
				t.Errorf("the verified close appended %d pull_request.finalized events to %s, want none", got, rig.issue)
			}
			if mode == "stored" {
				wantClosed(t, answer, closeOutcomeClosed)
				if rig.status(t) != "done" || rig.closeRecords(t) != 1 || rig.events(t, "issue.closed") != 1 {
					t.Fatalf("the verified close left %s %s with %d close records, want done once", rig.issue, rig.status(t), rig.closeRecords(t))
				}
				if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 70 and merge_commit_sha = $2`,
					closeRepo, mergeCommit); got != 1 {
					t.Errorf("the verified close stored the merge commit it read in %d rows, want 1", got)
				}
				return
			}
			wantCloseError(t, answer, apicode.IssueChecksChanged)
			if got := confirmations.Load(); got != closeCheckAttempts {
				t.Errorf("the verified close confirmed %d reads, want %d", got, closeCheckAttempts)
			}
			if rig.status(t) == "done" || rig.events(t, "issue.closed") != 0 || rig.closeRecords(t) != 0 {
				t.Fatalf("the unconfirmed close left %s %s with %d close records", rig.issue, rig.status(t), rig.closeRecords(t))
			}
			if got := closeRequestGets(rig.github, metadata) - before; got != 1 {
				t.Errorf("the verified close's %d attempts asked GitHub for %s %d times, want once", closeCheckAttempts, metadata, got)
			}
			if _, read := rig.served.branches.CachedDefaultBranch(closeRepo); read != delivery.RepositoryUnseen {
				t.Errorf("the verified close left the process cache answering %s for %s, want no answer", read, closeRepo)
			}
			if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 70 and coalesce(merge_commit_sha, '') = ''`,
				closeRepo); mode == "rejected" && got != 1 {
				t.Errorf("the verified close replaced the newer stored row of %s#70 with GitHub's older answer, want the row kept", closeRepo)
			}
		})
	}
}

// A verified close's read-only read discovers that the newer failure's commit heads another
// issue's pull request, so that failure is not this issue's. The close stores the discovery as
// evidence that appends no event, closes on the stored row, and asks GitHub once for the commit's
// pull requests.
func TestAVerifiedCloseStoresTheDiscoveryItsReadFetched(t *testing.T) {
	t.Parallel()
	const elsewhere = "5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
	var armed atomic.Bool
	var other string
	rig := newCloseRig(t, "VCSI", gitHubRoute{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && r.PathValue("sha") == elsewhere {
			fmt.Fprint(w, openPullAt(91, other)(closeRepo, elsewhere))
			return
		}
		fmt.Fprint(w, `[]`)
	}})
	rig.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
	rig.protectedMerge(t, 70)
	other = createOutcomeIssue(t, rig.handler, rig.project, "Another issue owns the pull request at the newer failure")
	rig.record(t, "k1", "pass", headCommit)
	rig.record(t, "k1", "fail", elsewhere)
	forgetCommitPullReads(t, rig.served)
	armed.Store(true)
	closeUnstoredPredicate(t, rig.database, closeRepo, elsewhere, rig.issue)
	discovery := "/repos/" + closeRepo + "/commits/" + elsewhere + "/pulls"
	before := closeRequestGets(rig.github, discovery)

	wantClosed(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), closeOutcomeClosed)
	if got := closeRequestGets(rig.github, discovery) - before; got != 1 {
		t.Errorf("the verified close asked GitHub for the pull requests of %s %d times, want once", elsewhere, got)
	}
	if got := countRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 91 and head_sha = $2 and issue_key = $3`,
		closeRepo, elsewhere, other); got != 1 {
		t.Errorf("the verified close stored %d rows of the discovered pull request credited to %s, want 1", got, other)
	}
	for _, issue := range []string{rig.issue, other} {
		if got := rig.eventCount(t, issue, delivery.AttributionEventType); got != 0 {
			t.Errorf("the verified close's discovery appended %d attribution events to %s, want none", got, issue)
		}
	}
	if rig.status(t) != "done" || rig.events(t, "issue.closed") != 1 {
		t.Fatalf("after the verified close %s is %s, want done once", rig.issue, rig.status(t))
	}
}

func TestAVerifiedCloseReadsAgainABranchAnswerThatExpiredAfterItsRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		sameSHA bool
	}{
		{name: "newest_failure_other_sha"},
		{name: "older_linked_failure_same_sha", sameSHA: true},
	} {
		for _, aged := range []bool{true, false} {
			name := "fresh"
			if aged {
				name = "aged"
			}
			t.Run(row.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				var rig verifiedCloseRig
				var age func()
				repo, sha, check := closeRepo, mergeCommit, "d1"
				refusal, refused := apicode.CloseCheckFailed, "d1 (no, fail)"
				if row.sameSHA {
					linked, _ := closeLinkedSharedRig(t, "An older linked failure at the newer own pass's commit", closeOwnPassNewest,
						closeCompareAnswers(map[[2]string]int{{"main", closeLinkedShared}: http.StatusOK}))
					rig = verifiedCloseRig{routeTour: &routeTour{handler: linked.handler, database: linked.database, served: linked.served},
						project: "CLOSE", issue: linked.issue}
					verifyFixturePullRepository(t, rig.database, closeCheckRepo, 12)
					verifyFixturePullRepository(t, rig.database, closeTools, 70)
					seedExec(t, rig.database, "the default branches of the linked merges", `
						insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
						values ($1, 'main', 'base', '{}', now()), ($2, 'main', 'base', '{}', now())
						on conflict (repo) do nothing
					`, closeCheckRepo, closeTools)
					writeBranchAnswer(t, rig.database, closeTools, "main", closeLinkedShared, false)
					closeHolds(t, rig.database, closeTools, closeLinkedShared, closeLinkedToolsMerge, true)
					publishGatedSteps(t, rig.handler, rig.project, []string{model.GatedStepCriteria})
					approveVersion(t, rig.handler, readResults(t, rig.handler, rig.issue).VerificationArtifactID, "alice", 1)
					age = func() { linked.ageLinkedNegativeBranchAnswer(t) }
					repo, sha, check = closeTools, closeLinkedShared, "k1"
					refusal, refused = apicode.CloseCheckPending, "k1 (unknown, pass_and_fail)"
				} else {
					rig = newDocumentCloseRig(t, map[bool]string{true: "VCSC", false: "VCSD"}[aged])
					rig.record(t, "d1", "pass", headCommit)
					rig.record(t, "d1", "fail", mergeCommit)
					writeBranchAnswer(t, rig.database, closeRepo, "main", headCommit, true)
					writeBranchAnswer(t, rig.database, closeRepo, "main", mergeCommit, false)
					age = func() {
						seedExec(t, rig.database, "the negative branch answer expires after the read", `
							update branch_commits set checked_at = checked_at - interval '6 minutes'
							where repo = lower($1) and branch = 'main' and sha = $2 and not on_branch
						`, closeRepo, mergeCommit)
					}
				}
				if row.sameSHA {
					before := checkOf(t, readResults(t, rig.handler, rig.issue), check)
					if len(before.Results) != 2 {
						t.Fatalf("before the close k1 holds %+v, want the own pass and older linked failure", before.Results)
					}
					pass, fail := before.Results[0], before.Results[1]
					if pass.Verdict != "pass" || fail.Verdict != "fail" || pass.CommitSHA != closeLinkedShared || fail.CommitSHA != closeLinkedShared ||
						!pass.OrderTime().After(fail.OrderTime()) || pass.CommitStands == nil || pass.CommitStands.Answer != model.CommitAtBasis ||
						fail.CommitStands == nil || fail.CommitStands.Answer != model.CommitOtherCommit || before.PassStands.Answer != model.PassStandsYes {
						t.Fatalf("before the close k1 stands %+v with results %+v, want a newer own pass beside an off-branch older linked failure at the same SHA",
							before.PassStands, before.Results)
					}
				} else {
					rig.passStands(t, check, model.PassStandsYes)
				}
				if !aged {
					age = nil
				}
				confirmations := countVerifiedCloseConfirmations(rig, age)
				caller := rig.daemon
				if row.sameSHA {
					caller = tourPerson("alice")
				}
				answer := rig.close(t, caller, uuid.NewString(), rig.revision(t))
				if !aged {
					wantClosed(t, answer, closeOutcomeClosed)
					if got := confirmations.Load(); got != 1 {
						t.Errorf("the verified close confirmed %d reads, want its first", got)
					}
					if rig.status(t) != "done" || rig.closeRecords(t) != 1 || rig.events(t, "issue.closed") != 1 {
						t.Fatalf("the verified close left %s %s with %d close records, want done once", rig.issue, rig.status(t), rig.closeRecords(t))
					}
					return
				}
				wantCloseRefused(t, answer, refusal, refused)
				if got := confirmations.Load(); got != 2 {
					t.Errorf("the verified close confirmed %d reads, want 2", got)
				}
				if rig.status(t) == "done" || rig.closeRecords(t) != 1 || rig.events(t, "issue.closed") != 0 {
					t.Fatalf("the refused close left %s %s with %d close records, want it open with the refusal's", rig.issue, rig.status(t), rig.closeRecords(t))
				}
				if got := countRows(t, rig.database, `select count(*) from branch_commits where repo = lower($1) and branch = 'main' and sha = $2 and on_branch`, repo, sha); got != 1 {
					t.Errorf("the read again stored %d answers that main carries %s@%s, want GitHub's one", got, repo, sha)
				}
			})
		}
	}
}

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
	parent := createOutcomeIssue(t, rig.handler, rig.project, "The parent of a verified close")
	wantStatus(t, "put the issue under its parent", dispatchRequest(t, rig.handler, http.MethodPatch,
		"/api/v1/issues/"+rig.issue, map[string]any{"parent": parent}, "alice"), http.StatusOK)
	return rig, parent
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
	if !started.Load() {
		t.Fatalf("the close answered %d %s without confirming its read", response.Code, response.Body.String())
	}
	if err := testwait.Receive(t, "the write started during the close", written); err != nil {
		t.Fatalf("the write started during the close: %v", err)
	}
	return response, waited.Load()
}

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

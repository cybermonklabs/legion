package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	mergedOrderF70 = "7070707070707070707070707070707070707070"
	mergedOrderF71 = "7171717171717171717171717171717171717171"
	mergedOrderM70 = "a070a070a070a070a070a070a070a070a070a070"
	mergedOrderM71 = "a071a071a071a071a071a071a071a071a071a071"
	mergedOrderT1  = "2026-11-20T11:00:00Z"
	mergedOrderT2  = "2026-11-20T12:00:00Z"
)

var mergedOrderVerification = ciCheckBlock("c1", ciCheckKept) + "\n" + ciCheckBlock("k1", ciCheckOrdinary)

type mergedOrderPulls struct {
	mu    sync.Mutex
	pulls map[string]map[string]any
}

func (p *mergedOrderPulls) set(number int, pull map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pulls[fmt.Sprint(number)] = pull
}

func (p *mergedOrderPulls) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	pull, held := p.pulls[r.PathValue("number")]
	p.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return
	}
	body, err := json.Marshal(pull)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

func mergedPull(issue string, number int, head, merge, mergedAt string) map[string]any {
	return map[string]any{
		"number": number, "title": issue + ": a change", "body": "",
		"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"user":     map[string]any{"login": "alice"}, "labels": []any{},
		"state": "closed", "merged": true, "merged_at": mergedAt, "merge_commit_sha": merge,
		"created_at": "2026-11-20T09:00:00Z", "updated_at": mergedAt,
		"head": map[string]any{"ref": "legion/" + issue, "sha": head, "repo": map[string]any{"full_name": "acme/widgets"}},
		"base": map[string]any{"ref": "main"},
	}
}

func writeMergeWithNoTime(t *testing.T, database *store.Store, number int, head, issueKey string) {
	t.Helper()
	attributed := issueKey
	if err := delivery.UpsertPullRequestHead(context.Background(), database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: number, HeadSHA: head, HeadRef: "legion/" + issueKey,
		BaseRef: "main", State: "merged", IssueKey: &attributed, AttributionSource: "title",
		AttributionComplete: true, Title: issueKey + ": a change",
		URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
	}); err != nil {
		t.Fatalf("store the merge of acme/widgets#%d: %v", number, err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update pull_request_heads set attribution_rule = $3 where repo = $1 and number = $2`,
		"acme/widgets", number, delivery.AttributionRuleVersion-1); err != nil {
		t.Fatalf("judge acme/widgets#%d by the rule before this build's: %v", number, err)
	}
}

type mergedOrderRig struct {
	handler http.Handler
	github  *githubtest.Counter
	issue   string
}

func newMergedOrderRig(t *testing.T, seventyGone bool) mergedOrderRig {
	t.Helper()
	pulls := &mergedOrderPulls{pulls: map[string]map[string]any{}}
	options, github := resultsGitHubCountedOptions(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: pulls.serve},
		gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}})
	options.ciRecord = newCIRecordRig(t)
	handler, database, _, _ := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "RESMO", "acme/widgets", "Two merges").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", mergedOrderVerification)
	pulls.set(71, mergedPull(issue, 71, mergedOrderF71, mergedOrderM71, mergedOrderT1))
	if !seventyGone {
		pulls.set(70, mergedPull(issue, 70, mergedOrderF70, mergedOrderM70, mergedOrderT2))
	}
	writeMergeWithNoTime(t, database, 70, mergedOrderF70, issue)
	writeMergeWithNoTime(t, database, 71, mergedOrderF71, issue)
	deliverCIRuns(t, options.ciRecord, "acme/widgets", mergedOrderF70, []map[string]any{completedRun(170, ciCheckRun, "success")})
	deliverCIRuns(t, options.ciRecord, "acme/widgets", mergedOrderF71, []map[string]any{completedRun(171, ciCheckRun, "success")})
	return mergedOrderRig{handler: handler, github: github, issue: issue}
}

type mergedOrderCheck struct {
	CI      map[string]any `json:"ci"`
	Results []struct {
		ID string `json:"id"`
	} `json:"results"`
	ComparedWith []struct {
		Commit      string `json:"commit"`
		PullRequest *int   `json:"pull_request"`
		Merged      bool   `json:"merged"`
	} `json:"compared_with"`
	PassStands struct {
		Answer   string `json:"answer"`
		Reason   string `json:"reason"`
		Subjects []struct {
			Basis struct {
				Commit      string `json:"commit"`
				PullRequest *int   `json:"pull_request"`
			} `json:"basis"`
		} `json:"subjects"`
	} `json:"pass_stands"`
}

func (r mergedOrderRig) read(t *testing.T) map[string]mergedOrderCheck {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodGet, "/api/v1/issues/"+r.issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", r.issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			mergedOrderCheck
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", r.issue, err)
	}
	checks := map[string]mergedOrderCheck{}
	for _, check := range read.Checks {
		checks[check.BlockID] = check.mergedOrderCheck
	}
	if len(checks) != 2 {
		t.Fatalf("the read of %s holds the checks %v, want c1 and k1: %s", r.issue, checks, response.Body.String())
	}
	return checks
}

// If this test fails because it is brittle, delete it.
func TestTheNewestMergedSubjectIsTheLastToMerge(t *testing.T) {
	t.Parallel()
	rig := newMergedOrderRig(t, false)
	k1 := rig.read(t)["k1"]
	if subjects := k1.PassStands.Subjects; len(subjects) != 1 || subjects[0].Basis.Commit != mergedOrderF70 {
		t.Fatalf("k1's subjects are %+v, want #70's final head %s alone: #70 merged last", subjects, mergedOrderF70)
	}
}

func TestTheCIReadWithNoOpenHeadReadsTheLastToMerge(t *testing.T) {
	t.Parallel()
	rig := newMergedOrderRig(t, false)
	c1 := rig.read(t)["c1"]
	if commit := c1.CI["commit"]; commit != mergedOrderF70 {
		t.Fatalf("c1's read is %v, want the read at #70's final head %s: #70 merged last", c1.CI, mergedOrderF70)
	}
	if len(c1.Results) != 1 || c1.Results[0].ID != "ci-run:170" {
		t.Fatalf("c1 holds the results %+v, want ci-run:170 of #70's head alone: #71's head is not read", c1.Results)
	}
	requireNoCIReadOfGitHub(t, rig.github, "the read with no open head")
}

func TestAMergedSubjectThatCannotBeOrderedReadsNotKnown(t *testing.T) {
	t.Parallel()
	t.Run("no result", func(t *testing.T) {
		t.Parallel()
		rig := newMergedOrderRig(t, true)
		checks := rig.read(t)
		k1 := checks["k1"]
		if k1.PassStands.Answer != "unknown" || k1.PassStands.Reason != "read_failed" || len(k1.PassStands.Subjects) != 0 {
			t.Fatalf("k1 reads %q (reason %q) with the subjects %+v, want unknown for read_failed with no subject",
				k1.PassStands.Answer, k1.PassStands.Reason, k1.PassStands.Subjects)
		}
		merged := map[int]string{}
		for _, basis := range k1.ComparedWith {
			if basis.PullRequest != nil && basis.Merged {
				merged[*basis.PullRequest] = basis.Commit
			}
		}
		if len(k1.ComparedWith) != 2 || merged[70] != mergedOrderF70 || merged[71] != mergedOrderF71 {
			t.Fatalf("k1 compares with %+v, want the merged heads of #70 (%s) and #71 (%s)", k1.ComparedWith, mergedOrderF70, mergedOrderF71)
		}
		c1 := checks["c1"]
		if c1.CI["state"] != "unread" || c1.CI["case"] != "read_failed" || c1.PassStands.Answer != "unknown" || c1.PassStands.Reason != "read_failed" {
			t.Fatalf("c1's read is %v and it reads %q (reason %q), want unread for read_failed, and unknown for read_failed",
				c1.CI, c1.PassStands.Answer, c1.PassStands.Reason)
		}
		if len(c1.Results) != 0 {
			t.Fatalf("c1 holds the results %+v, want none: no head is read while the order is not known", c1.Results)
		}
		requireNoCIReadOfGitHub(t, rig.github, "the read whose merges cannot be ordered")
	})
	t.Run("a pass at the older merged head", func(t *testing.T) {
		t.Parallel()
		rig := newMergedOrderRig(t, true)
		recorded := recordResult(t, rig.handler, rig.issue, resultBody("k1", "pass", mergedOrderF71, map[string]any{"role": "tester"}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("the tester's pass of k1 at #71's head: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		if k1 := rig.read(t)["k1"]; k1.PassStands.Answer != "unknown" || k1.PassStands.Reason != "read_failed" {
			t.Fatalf("with a pass at #71's final head, the older merge, k1 reads %q (reason %q), want unknown for read_failed and never yes",
				k1.PassStands.Answer, k1.PassStands.Reason)
		}
	})
}

const (
	mergeOrderF5 = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
	mergeOrderF6 = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	mergeOrderM5 = "a005a005a005a005a005a005a005a005a005a005"
	mergeOrderM6 = "a006a006a006a006a006a006a006a006a006a006"
	mergeOrderP  = "9090909090909090909090909090909090909090"
)

const mergeOrderBranchChecks = ":::check{#a1 when=\"after_merge\"}\n" +
	"The branch the work merged into answers at the merged commit.\n" +
	":::\n"

func newMergeOrderBranchRig(t *testing.T) (*afterMergeRig, string) {
	t.Helper()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "Two merges into main", mergeOrderBranchChecks)
	rig.github.setPull(5, afterMergePull(issue, 5, mergeOrderF5, "legion/"+issue, "main", mergeOrderM5, mergedOrderT2), 0)
	rig.github.setPull(6, afterMergePull(issue, 6, mergeOrderF6, "legion/"+issue, "main", mergeOrderM6, mergedOrderT1), 0)
	rig.github.carry("main", mergeOrderP)
	rig.github.hold(mergeOrderM6, mergeOrderP)
	return rig, issue
}

func wantMergeNotKnown(t *testing.T, what string, a1 afterMergeCheck, pass string) {
	t.Helper()
	wantBases(t, what, a1, branchBasis("main", ""))
	if stands := a1.result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != "read_failed" {
		t.Fatalf("%s: the pass at a commit that holds M6 alone stands %+v, want unknown for read_failed", what, stands)
	}
	wantStands(t, what, a1.PassStands, "unknown", "not_placed", []string{pass}, mergeOrderP)
}

func TestTwoMergesWithNoTimeAreReadInTheOrderTheyMerged(t *testing.T) {
	t.Parallel()
	rig, issue := newMergeOrderBranchRig(t)
	writeMergeWithNoTime(t, rig.database, 5, mergeOrderF5, issue)
	writeMergeWithNoTime(t, rig.database, 6, mergeOrderF6, issue)
	pass := rig.record(t, issue, "a1", "tester", "pass", mergeOrderP)
	a1 := rig.read(t, issue)["a1"]
	wantBases(t, "two merges with no time", a1, branchBasis("main", mergeOrderM5))
	if stands := a1.result(t, pass).CommitStands; stands.Answer != "other_commit" {
		t.Fatalf("the pass at a commit that holds M6 and not M5 stands %+v, want other_commit", stands)
	}
}

// If this test fails because it is brittle, delete it.
func TestAFilledMergeAndAnUnfilledOneAreReadInTheOrderTheyMerged(t *testing.T) {
	t.Parallel()
	rig, issue := newMergeOrderBranchRig(t)
	writeMergeWithNoTime(t, rig.database, 5, mergeOrderF5, issue)
	sixMerged, err := time.Parse(time.RFC3339, mergedOrderT1)
	if err != nil {
		t.Fatalf("read #6's time of merge: %v", err)
	}
	attributed := issue
	if err := delivery.UpsertPullRequestHead(context.Background(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 6, HeadSHA: mergeOrderF6, HeadRef: "legion/" + issue, BaseRef: "main",
		State: "merged", IssueKey: &attributed, AttributionSource: "title", AttributionComplete: true,
		Title: issue + ": the work", URL: "https://github.com/acme/widgets/pull/6",
		MergeCommitSHA: mergeOrderM6, MergedAt: &sixMerged,
	}); err != nil {
		t.Fatalf("store the merge of acme/widgets#6: %v", err)
	}
	wantBases(t, "a filled merge and an unfilled one", rig.read(t, issue)["a1"], branchBasis("main", mergeOrderM5))
	seedExec(t, rig.database, "stored ancestry of the two default-branch merges",
		`insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
		values ('acme/widgets', $1, $2, true, now())`, mergeOrderM6, mergeOrderM5)
	wantBases(t, "stored ancestry orders the merges despite their timestamps", rig.read(t, issue)["a1"], branchBasis("main", mergeOrderM6))
}

func seedJoinedPulls(t *testing.T, database *store.Store, inputIssue string, joinerIssue *string, joinerOpen bool) {
	t.Helper()
	for offset, pull := range []struct {
		number      int
		head, merge string
		issue       *string
	}{
		{1360, integrationCommit, mergeCommit, joinerIssue},
		{1358, headCommit, integrationCommit, &inputIssue},
		{1359, newHeadCommit, integrationCommit, &inputIssue},
	} {
		mergedAt := mergedHeadsAt.Add(time.Duration(offset) * time.Second)
		repositoryID, pullID := testPullIDs("acme/widgets", pull.number)
		row := delivery.PullRequestHead{
			Repo: "acme/widgets", Number: pull.number, HeadSHA: pull.head, BaseRef: "main", State: "merged",
			PullRepositoryID: repositoryID, PullRequestID: pullID,
			HeadRef: fmt.Sprintf("legion/%s.%d", inputIssue, pull.number), IssueKey: pull.issue,
			AttributionComplete: true, MergeCommitSHA: pull.merge, MergedAt: &mergedAt,
			// The webhook path names each pull's head repository (VerifiedHeadRepository) with the
			// event that carried it; these are branches of acme/widgets itself.
			VerifiedHeadRepository: "acme/widgets", EventAt: &mergedAt,
		}
		if pull.issue != nil {
			row.AttributionSource = "title"
		}
		if offset == 0 && joinerOpen {
			row.State, row.MergeCommitSHA, row.MergedAt = "open", "", nil
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, row); err != nil {
			t.Fatalf("record pull request #%d: %v", pull.number, err)
		}
	}
}

func finishJoinedPull(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "the joiner's merge into main", `update pull_request_heads
		set state = 'merged', merge_commit_sha = $1, merged_at = $2
		where repo = 'acme/widgets' and number = 1360`, mergeCommit, mergedHeadsAt)
}

func TestAfterMergeResultsUseTheJoinedPullRequestsMerge(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A joined merge into main", afterMergeChecks)
	seedJoinedPulls(t, rig.database, issue, &issue, false)
	read := rig.read(t, issue)
	t.Run("after_merge", func(t *testing.T) {
		wantBases(t, "the joined pull request merged before GitHub marked its inputs merged", read["k5"], branchBasis("main", mergeCommit))
	})
	t.Run("default_branch", func(t *testing.T) {
		wantBases(t, "the default branch uses the joined pull request's merge", read["k6"], branchBasis("main", mergeCommit))
	})
	t.Run("containment considers only protected merge candidates", func(t *testing.T) {
		writeKnownMergeOnBase(t, rig.database, "acme/widgets", 1361, mergeOrderF6, issue, "main", mergeOrderM6)
		seedExec(t, rig.database, "ancestry of the input's recorded commit", `insert into commit_holds
			(repo, commit_sha, merge_sha, holds, checked_at) values ('acme/widgets', $1, $2, true, now())`,
			integrationCommit, mergeOrderM6)
		read := rig.read(t, issue)
		wantBases(t, "after merge orders the protected merge candidates", read["k5"], branchBasis("main", mergeOrderM6))
		wantBases(t, "default branch orders the protected merge candidates", read["k6"], branchBasis("main", mergeOrderM6))
	})
}

func TestAfterMergeResultsFollowTheJoinersMergeOutsideTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		attributed bool
	}{{"another issue", true}, {"no issue", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			issue := rig.issue(t, "An input to a joined merge", afterMergeChecks)
			var joiner *string
			if tc.attributed {
				other := rig.issue(t, "The joiner's issue", afterMergeChecks)
				joiner = &other
			}
			seedJoinedPulls(t, rig.database, issue, joiner, true)
			rig.github.carry("main", mergeCommit)
			pass := rig.record(t, issue, "k5", "tester", "pass", mergeCommit)
			t.Run("pending", func(t *testing.T) {
				check := rig.read(t, issue)["k5"]
				wantBases(t, "the joiner's merge is pending", check, branchBasis("main", ""))
				if stands := check.result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != "read_failed" {
					t.Fatalf("pending joiner result stands %+v, want unknown for read_failed", stands)
				}
			})
			finishJoinedPull(t, rig.database)
			t.Run("merged", func(t *testing.T) {
				read := rig.read(t, issue)
				wantBases(t, "after merge follows the joiner", read["k5"], branchBasis("main", mergeCommit))
				wantBases(t, "default branch follows the joiner", read["k6"], branchBasis("main", mergeCommit))
			})
		})
	}
}

type joinedMergeChainCase struct {
	name            string
	hops            int
	closedDuplicate bool
	pending         bool
}

var joinedMergeChainCases = []joinedMergeChainCase{
	{name: "closed duplicate", hops: 1, closedDuplicate: true},
	{name: "two hops", hops: 2},
	{name: "eight hops", hops: 8},
	{name: "nine hops", hops: 9, pending: true},
}

func (tc joinedMergeChainCase) seed(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	const repo = "acme/widgets"
	seedJoinedPulls(t, database, issue, nil, false)
	if tc.closedDuplicate {
		writeHeadOnBase(t, database, repo, 1357, integrationCommit, "closed", "", "main")
	}
	commit := mergeCommit
	for hop := 2; hop <= tc.hops; hop++ {
		next := fmt.Sprintf("%040x", hop)
		writeKnownMergeOnBase(t, database, repo, 1359+hop, commit, "", "main", next)
		commit = next
	}
	return commit
}

func TestResultsFollowTheProtectedMergeThroughJoiners(t *testing.T) {
	t.Parallel()
	for _, tc := range joinedMergeChainCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			issue := rig.issue(t, "The input to successive joined merges", afterMergeChecks)
			commit := tc.seed(t, rig.database, issue)
			rig.github.carry("main", commit)
			for _, check := range []struct{ name, id string }{{"after_merge", "k5"}, {"default_branch", "k6"}} {
				t.Run(check.name, func(t *testing.T) {
					pass := rig.record(t, issue, check.id, "tester", "pass", commit)
					read := rig.read(t, issue)[check.id]
					if tc.pending {
						wantBases(t, "the chain exceeds the merge lookup bound", read, branchBasis("main", ""))
						if stands := read.result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != "read_failed" {
							t.Fatalf("pending chain result stands %+v, want unknown for read_failed", stands)
						}
						return
					}
					wantBases(t, "the pull request that made the merge", read, branchBasis("main", commit))
				})
			}
		})
	}
}

func TestResultsSelectionFollowsAJoinerLearnedByRefreshingTheInput(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, mode := range []string{"after_merge", "default_branch"} {
		for _, tc := range []struct {
			name      string
			delivered bool
		}{{"merged", true}, {"open", false}} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig := newAfterMergeRig(t)
				issue := rig.issue(t, "An input without a recorded merge commit", afterMergeChecks)
				writeHeadOnBase(t, rig.database, repo, 1358, headCommit, "merged", issue, "main")
				want := mergeAnswer{state: mergeUnknown}
				if tc.delivered {
					writeKnownMergeOnBase(t, rig.database, repo, 1360, integrationCommit, "", "main", mergeCommit)
					want = mergeAnswer{state: mergeHeld, commit: mergeCommit}
				} else {
					writeHeadOnBase(t, rig.database, repo, 1360, integrationCommit, "open", "", "main")
				}
				rig.github.setPull(1358, afterMergePull(issue, 1358, headCommit, "legion/"+issue,
					"main", integrationCommit, mergedOrderT1), 0)

				reader := newComparisonReader(t.Context(), rig.served, noCommitNamed, nil)
				var got mergeAnswer
				if mode == "after_merge" {
					got = reader.afterMergeIn(t.Context(), issue, repo, false).merge
				} else {
					got = reader.mergeOn(t.Context(), issue, repo, "main", false)
				}
				if reads := rig.github.pullReadsOf(1358); reads != 1 {
					t.Fatalf("read input pull request #1358 %d times, want one refresh", reads)
				}
				if got != want {
					t.Fatalf("the first selection after refreshing the input = %+v, want %+v", got, want)
				}
			})
		}
	}
}

func TestAfterMergeResultsKeepAMergeAtTheHeadOfAReleasePullRequest(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A merge into main before promotion", mergeOrderBranchChecks)
	const repo = "acme/widgets"
	writeKnownMergeOnBase(t, rig.database, repo, 5, mergeOrderF5, issue, "main", mergeOrderM5)
	writeHeadOnBase(t, rig.database, repo, 6, mergeOrderM5, "open", "", "release/1")

	wantBases(t, "a release pull request uses the default-branch merge as its head",
		rig.read(t, issue)["a1"], branchBasis("main", mergeOrderM5))
}

type matchingMergeHeadCase struct {
	name, merge, otherRepo string
}

var matchingMergeHeadCases = []matchingMergeHeadCase{
	{name: "own head", merge: headCommit},
	{name: "another repository", merge: mergeCommit, otherRepo: "acme/tools"},
}

func (tc matchingMergeHeadCase) seed(t *testing.T, database *store.Store, repo, issue string, number int) {
	t.Helper()
	// Recorded as the webhook path records it, with the head repository its event names, so the
	// pull's protection rests on that proof as in production. The envelope also carries the
	// repository and pull IDs of the same observation, which the writer stores
	// (recordPullRequestHead, delivery/pull_request_heads.go).
	mergedAt := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	repositoryID, pullID := testPullIDs(repo, number)
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: headCommit, HeadRef: "legion/work", VerifiedHeadRepository: repo,
		PullRepositoryID: repositoryID, PullRequestID: pullID,
		BaseRef: "main", State: "merged", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
		EventAt: &mergedAt, CheckedAt: &mergedAt, MergeCommitSHA: tc.merge, MergedAt: &mergedAt,
	}); err != nil {
		t.Fatalf("record the merge of %s#%d: %v", repo, number, err)
	}
	if tc.otherRepo != "" {
		writeHeadOnBase(t, database, tc.otherRepo, number+1, tc.merge, "open", "", "main")
	}
}

func TestAfterMergeResultsKeepAMergeWithAMatchingHead(t *testing.T) {
	t.Parallel()
	for _, tc := range matchingMergeHeadCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			issue := rig.issue(t, "A merge into main with a matching pull request head", mergeOrderBranchChecks)
			tc.seed(t, rig.database, "acme/widgets", issue, 5)

			wantBases(t, tc.name, rig.read(t, issue)["a1"], branchBasis("main", tc.merge))
		})
	}
}

func TestAMergeTimeThatCannotBeReadLeavesTheMergeNotKnown(t *testing.T) {
	t.Parallel()
	rig, issue := newMergeOrderBranchRig(t)
	rig.github.setPull(5, nil, http.StatusBadGateway)
	writeMergeWithNoTime(t, rig.database, 5, mergeOrderF5, issue)
	writeMergeWithNoTime(t, rig.database, 6, mergeOrderF6, issue)
	pass := rig.record(t, issue, "a1", "tester", "pass", mergeOrderP)
	wantMergeNotKnown(t, "#5's time cannot be read", rig.read(t, issue)["a1"], pass)
}

func TestAMergeGitHubNoLongerAnswersLeavesTheOrderNotKnown(t *testing.T) {
	t.Parallel()
	rig, issue := newMergeOrderBranchRig(t)
	writeMergeWithNoTime(t, rig.database, 5, mergeOrderF5, issue)
	writeMergeWithNoTime(t, rig.database, 6, mergeOrderF6, issue)
	if err := delivery.MarkPullRequestHeadChecked(context.Background(), rig.database.Pool, "acme/widgets", 5, time.Now()); err != nil {
		t.Fatalf("stamp #5 at this build's rule: %v", err)
	}
	pass := rig.record(t, issue, "a1", "tester", "pass", mergeOrderP)
	wantMergeNotKnown(t, "#5 stamped with no time", rig.read(t, issue)["a1"], pass)
	if reads := rig.github.pullReadsOf(5); reads != 0 {
		t.Fatalf("the read asked GitHub for #5 %d times, want none: the current rule already offered it", reads)
	}
}

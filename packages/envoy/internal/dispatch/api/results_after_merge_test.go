package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const afterMergeChecks = ":::check{#k5 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#k6 when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

const (
	afterMergeM  = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
	afterMergeH1 = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	afterMergeC0 = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	afterMergeC1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	afterMergeT  = "2026-11-20T12:00:00Z"
)

func mergedSeventy(t *testing.T, rig *afterMergeRig, issue, base, merge string) {
	t.Helper()
	rig.github.setPull(70, afterMergePull(issue, 70, afterMergeH1, "legion/"+issue, base, merge, afterMergeT), 0)
	writeHeadOnBase(t, rig.database, "acme/widgets", 70, afterMergeH1, "merged", issue, base)
}

func wantStands(t *testing.T, what string, stands afterMergeStands, answer, reason string, results []string, commit string) {
	t.Helper()
	if stands.Answer != answer || stands.Reason != reason || !slices.Equal(stands.Results, results) || stands.Commit != commit {
		t.Fatalf("%s: the check answers %+v, want %s (reason %q) with the results %v at the commit %q",
			what, stands, answer, reason, results, commit)
	}
}

func wantBases(t *testing.T, what string, check afterMergeCheck, want ...afterMergeBasis) {
	t.Helper()
	if check.ComparedNothing != "" || !slices.Equal(check.ComparedWith, want) {
		t.Fatalf("%s: the check compares with %+v (compared_nothing %q), want %+v", what, check.ComparedWith, check.ComparedNothing, want)
	}
}

func branchBasis(branch, merge string) afterMergeBasis {
	return afterMergeBasis{Kind: "branch", Branch: branch, MergeCommit: merge}
}

func TestAfterMergeResultsUseTheRepositoryTokenSourceWithoutAnAppKey(t *testing.T) {
	t.Parallel()
	var refuse atomic.Bool
	var refused atomic.Int32
	rig := newAfterMergeRigWithSource(t, func(_ context.Context, owner, repo string) (string, int64, time.Time, error) {
		if owner != "acme" || repo != "widgets" {
			return "", 0, time.Time{}, fmt.Errorf("unexpected result repository %s/%s", owner, repo)
		}
		if refuse.Load() {
			refused.Add(1)
			return "", 0, time.Time{}, errors.New("repository token source refused the read")
		}
		return afterMergeReadToken, 77, time.Now().Add(time.Hour), nil
	})
	issue := rig.issue(t, "A merged change with a results-only GitHub reader", afterMergeChecks)
	writeKnownMergeOnBase(t, rig.database, "acme/widgets", 70, afterMergeH1, issue, "main", afterMergeM)
	rig.github.carry("main", afterMergeM, afterMergeC0, afterMergeC1)
	rig.github.hold(afterMergeM, afterMergeC1)

	early := rig.record(t, issue, "k5", "tester", "pass", afterMergeC0)
	earlyRead := rig.read(t, issue)["k5"]
	got := earlyRead.result(t, early).CommitStands
	if got.Answer != "other_commit" {
		t.Fatalf("the result before the merge stands at %+v, want other_commit", got)
	}
	wantStands(t, "a pass before the merge", earlyRead.PassStands, "no", "no_result", nil, "")

	later := rig.record(t, issue, "k5", "tester", "pass", afterMergeC1)
	if called := rig.github.comparesOf(afterMergeC1, afterMergeM); called != 0 {
		t.Fatalf("GitHub compared the later result before the results read: %d calls", called)
	}
	refuse.Store(true)
	blocked := rig.read(t, issue)["k5"]
	refuse.Store(false)
	if refused.Load() == 0 || blocked.result(t, later).CommitStands.Answer != "unknown" || blocked.PassStands.Answer == "yes" {
		t.Fatalf("the refused token source qualified the fresh pass or was not reached: refusals=%d check=%+v", refused.Load(), blocked)
	}
	if branchCalls, mergeCalls := rig.github.comparesOf("main", afterMergeC1), rig.github.comparesOf(afterMergeC1, afterMergeM); branchCalls != 0 || mergeCalls != 0 {
		t.Fatalf("GitHub received compares for the refused result: branch=%d merge=%d", branchCalls, mergeCalls)
	}
	read := rig.read(t, issue)["k5"]
	wantBases(t, "the results-only GitHub reader", read, branchBasis("main", afterMergeM))
	wantStands(t, "a pass after the merge", read.PassStands, "yes", "", []string{later}, afterMergeC1)
	if called := rig.github.comparesOf(afterMergeC1, afterMergeM); called != 1 {
		t.Fatalf("the results read compared the later commit with the merge %d times, want one", called)
	}

	response := agentRequest(t, rig.handler, http.MethodGet, "/api/v1/github/app-installation/acme/widgets", nil, "agent-token")
	body := decodeBody[map[string]string](t, response)
	if response.Code != http.StatusServiceUnavailable || body["code"] != "GITHUB_APP_UNCONFIGURED" {
		t.Fatalf("the App installation route with only the comparison reader: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestAnAfterMergePassStaysOnTheDefaultBranchAfterASideMerge(t *testing.T) {
	t.Parallel()
	const (
		repo      = "acme/widgets"
		side      = "slice/one"
		sideMerge = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		sideHead  = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	)
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A default-branch merge and a later slice merge", afterMergeChecks)
	rig.github.carry("main", afterMergeC0, afterMergeM)
	rig.github.carry(side, sideMerge)
	putMerge := func(t *testing.T, number int, base, head, commit string) {
		t.Helper()
		mergedAt := mergedHeadsAt.Add(time.Duration(number) * time.Second)
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: fmt.Sprintf("work/%d", number),
			BaseRef: base, State: "merged", IssueKey: &issue, AttributionSource: "title",
			AttributionComplete: true, MergedAt: &mergedAt, MergeCommitSHA: commit,
		}); err != nil {
			t.Fatalf("store the merge of #%d into %s: %v", number, base, err)
		}
	}
	putMerge(t, 69, "main", afterMergeC1, afterMergeC0)
	putMerge(t, 70, "main", afterMergeH1, afterMergeM)
	pass := rig.record(t, issue, "k5", "tester", "pass", afterMergeM)
	check := func(t *testing.T) {
		t.Helper()
		read := rig.read(t, issue)["k5"]
		basis := branchBasis("main", afterMergeM)
		stands := read.result(t, pass).CommitStands
		if read.ComparedNothing != "" || !slices.Equal(read.ComparedWith, []afterMergeBasis{basis}) ||
			stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != basis {
			t.Fatalf("compared with %+v (%q); result stands %+v and pass stands %+v; want only %+v with the result standing at it",
				read.ComparedWith, read.ComparedNothing, stands, read.PassStands, basis)
		}
		wantStands(t, "pass at the default-branch merge", read.PassStands, "yes", "", []string{pass}, afterMergeM)
	}
	t.Run("only default-branch merges", check)
	t.Run("later side-branch merge", func(t *testing.T) {
		putMerge(t, 71, side, sideHead, sideMerge)
		check(t)
	})
	t.Run("side-branch merge with no stored merge time", func(t *testing.T) {
		putMerge(t, 71, side, sideHead, sideMerge)
		if _, err := rig.database.Pool.Exec(t.Context(),
			`update pull_request_heads set merged_at = null where repo = $1 and number = 71`, repo); err != nil {
			t.Fatal(err)
		}
		check(t)
	})
}

func TestAfterMergeCurrencyOnTheRecordedBase(t *testing.T) {
	t.Parallel()
	const (
		repo       = "acme/widgets"
		baseBranch = "maintenance"
		before     = "1010101010101010101010101010101010101010"
		head       = "2020202020202020202020202020202020202020"
		merge      = "3030303030303030303030303030303030303030"
		descendant = "4040404040404040404040404040404040404040"
		offBranch  = "5050505050505050505050505050505050505050"
		unrelated  = "6060606060606060606060606060606060606060"
		onDefault  = "7070707070707070707070707070707070707070"
		unread     = "8080808080808080808080808080808080808080"
	)
	for _, route := range []struct {
		name string
		read func(*testing.T, http.Handler, string) issueResults
	}{
		{"v1", readResults},
		{"v2", readChecksV2},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			ancestors := map[string][]string{
				before:     {},
				head:       {before},
				merge:      {before, head},
				descendant: {before, head, merge, unrelated},
				offBranch:  {before, head, merge},
				unrelated:  {before},
				onDefault:  {before, head, merge},
				unread:     {before, head, merge},
			}
			tips := map[string]string{baseBranch: descendant, "main": onDefault}
			commits := make(map[string]bool, len(ancestors))
			for commit := range ancestors {
				commits[commit] = true
			}
			var deleted atomic.Bool
			var unreadBranchReads atomic.Int32
			handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, commits, "main",
				func(base, commit string) (int, string) {
					if base == baseBranch && commit == unread {
						return http.StatusForbidden, ""
					}
					if base == baseBranch && commit == offBranch {
						unreadBranchReads.Add(1)
					}
					if base == baseBranch && deleted.Load() {
						return http.StatusNotFound, ""
					}
					if tip, branch := tips[base]; branch {
						base = tip
					}
					switch {
					case base == commit:
						return http.StatusOK, "identical"
					case slices.Contains(ancestors[base], commit):
						return http.StatusOK, "behind"
					case slices.Contains(ancestors[commit], base):
						return http.StatusOK, "ahead"
					default:
						return http.StatusOK, "diverged"
					}
				})
			issue := issueInRepository(t, handler, afterMergeProject, repo, "Work merged into a non-default base").Key
			uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", afterMergeChecks)
			mergedAt := mergedHeadsAt
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: repo, Number: 70, HeadSHA: head, HeadRef: "work/70", BaseRef: baseBranch, State: "merged",
				IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
				MergedAt: &mergedAt, MergeCommitSHA: merge,
			}); err != nil {
				t.Fatalf("store the merge: %v", err)
			}
			current := func(t *testing.T, read issueResults, result, branch string) {
				t.Helper()
				stands := standsAt(t, read, "k5", result, "the after-merge result", model.CommitAtBasis, false)
				if stands.Basis == nil || *stands.Basis != (model.CheckBasis{Kind: "branch", Branch: branch, MergeCommit: merge}) {
					t.Errorf("the result stands at %+v, want %s at %s", stands.Basis, branch, merge)
				}
				if route.name == "v1" && resultRead(t, read, "k5", result).Currency != model.CurrencyCurrent {
					t.Error("v1 did not mark the result current")
				}
				comparedNothing(t, read, "k5", model.ReasonNotMerged, model.PassStandsNo)
			}

			atMerge := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", merge)
			t.Run("exact merge", func(t *testing.T) {
				read := route.read(t, handler, issue)
				current(t, read, atMerge, baseBranch)
			})
			later := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", descendant)
			defaultLater := recordAfterMerge(t, handler, issue, "k6", "tester", "pass", descendant)
			unrelatedResult := recordAfterMerge(t, handler, issue, "k5", "tester", "fail", unrelated)
			t.Run("descendant and default-only control", func(t *testing.T) {
				read := route.read(t, handler, issue)
				if got := checkOf(t, read, "k6"); len(got.ComparedWith) != 1 || got.ComparedWith[0].Branch != "main" || got.PassStands.Answer != "no" {
					t.Fatalf("default_branch used the non-default base: %+v", got)
				}
				standsAt(t, read, "k6", defaultLater, "a default_branch pass only on the base", model.CommitOtherCommit, false)
				current(t, read, later, baseBranch)
				standsAt(t, read, "k5", unrelatedResult, "a same-branch result that does not hold the merge", model.CommitOtherCommit, false)
			})
			t.Run("a refusal is not a deleted branch", func(t *testing.T) {
				result := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", unread)
				read := route.read(t, handler, issue)
				standsAt(t, read, "k5", result, "forbidden comparison", model.CommitUnknown, false)
			})
			t.Run("deleted base", func(t *testing.T) {
				var stored, carried bool
				if err := database.Pool.QueryRow(t.Context(), `select
					exists(select 1 from branch_commits where repo = $1 and branch = $2 and sha = $3 and on_branch),
					exists(select 1 from branch_commits where repo = $1 and branch = $2 and sha = $4)`,
					repo, baseBranch, merge, offBranch).Scan(&carried, &stored); err != nil {
					t.Fatalf("read the stored delivery membership: %v", err)
				}
				if !carried || stored || unreadBranchReads.Load() != 0 {
					t.Fatalf("before deletion: exact merge carried=%v, off-branch descendant stored=%v, reads=%d",
						carried, stored, unreadBranchReads.Load())
				}
				deleted.Store(true)
				onNeither := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", offBranch)
				onMain := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", onDefault)
				read := route.read(t, handler, issue)
				current(t, read, atMerge, baseBranch)
				current(t, read, onMain, "main")
				standsAt(t, read, "k5", onNeither, "the descendant on neither branch", model.CommitOtherCommit, false)
				if route.name == "v1" && resultRead(t, read, "k5", onNeither).Currency != model.CurrencyOlder {
					t.Error("v1 did not mark the descendant on neither branch older")
				}
				if unreadBranchReads.Load() == 0 {
					t.Error("the results read did not ask about the previously unread descendant on the deleted branch")
				}
			})
		})
	}
}

func TestAForbiddenLandingComparisonRetainsTheRecordedMerge(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, route := range []struct {
		name string
		read func(*testing.T, http.Handler, string) issueResults
	}{
		{"v1", readResults},
		{"v2", readChecksV2},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			var refused atomic.Int32
			handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(base, commit string) (int, string) {
					if base == afterMergeH1 && commit == baseMergeCommit {
						refused.Add(1)
						return http.StatusForbidden, ""
					}
					return http.StatusOK, "diverged"
				})
			issue := issueInRepository(t, handler, afterMergeProject, repo, "A possible landing with unreadable ancestry").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k5", `when="after_merge"`))
			writeKnownMergeOnBase(t, database, repo, 70, headCommit, issue, branch, baseMergeCommit)
			pass := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", baseMergeCommit)
			at, err := time.Parse(time.RFC3339, afterMergeT)
			if err != nil {
				t.Fatal(err)
			}
			landed := at.Add(time.Hour)
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: repo, Number: 71, HeadRef: branch, HeadSHA: afterMergeH1, BaseRef: "main", State: "merged",
				MergedAt: &landed, MergeCommitSHA: afterMergeM,
			}); err != nil {
				t.Fatal(err)
			}
			var cached bool
			if err := database.Pool.QueryRow(t.Context(), `select exists(select 1 from commit_holds
				where repo = $1 and commit_sha = $2 and merge_sha = $3)`, repo, afterMergeH1, baseMergeCommit).Scan(&cached); err != nil || cached {
				t.Fatalf("carrier comparison already cached=%v, error=%v", cached, err)
			}
			before := refused.Load()
			read := route.read(t, handler, issue)
			check := checkOf(t, read, "k5")
			if refused.Load() == before || check.PassStands.Answer != "no" || check.PassStands.Reason != "no_result" ||
				len(check.ComparedWith) != 1 || check.ComparedWith[0].Branch != "main" || check.ComparedWith[0].MergeCommit != "" {
				t.Fatalf("carrier refusals %d, verdict %+v", refused.Load()-before, check.PassStands)
			}
			response := closeCheckPatch(t, handler, issue, "done")
			closeCheckRefusal(t, response, http.StatusConflict, closeCheckNotPassing, "k5")
			closeCheckStatus(t, database, issue, "triage", false)
			stands := standsAt(t, read, "k5", pass, "the recorded merge with unreadable carrier ancestry", model.CommitAtBasis, false)
			if stands.Basis == nil || stands.Basis.Branch != branch || stands.Basis.MergeCommit != baseMergeCommit {
				t.Fatalf("the recorded merge lost its base: %+v", stands)
			}
			if route.name == "v1" && resultRead(t, read, "k5", pass).Currency != model.CurrencyCurrent {
				t.Error("the exact merge lost its current currency")
			}
		})
	}
}

func TestAnUnreadableAttributedSquashKeepsTheRecordedSource(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, route := range []struct {
		name string
		read func(*testing.T, http.Handler, string) issueResults
	}{
		{"v1", readResults},
		{"v2", readChecksV2},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			var refusals atomic.Int32
			handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(base, commit string) (int, string) {
					switch {
					case base == afterMergeH1 && commit == baseMergeCommit:
						refusals.Add(1)
						return http.StatusForbidden, ""
					case base == "main" && commit == afterMergeM:
						return http.StatusOK, "identical"
					case base == branch:
						return http.StatusNotFound, ""
					default:
						return http.StatusOK, "diverged"
					}
				})
			issue := issueInRepository(t, handler, afterMergeProject, repo, "A recorded source of a directly attributed squash").Key
			closeCheckDocument(t, handler, issue, afterMergeChecks)
			writeKnownMergeOnBase(t, database, repo, 70, headCommit, issue, branch, baseMergeCommit)
			source := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", baseMergeCommit)
			wrongTrunk := recordAfterMerge(t, handler, issue, "k6", "tester", "pass", baseMergeCommit)

			mergedAt, err := time.Parse(time.RFC3339, afterMergeT)
			if err != nil {
				t.Fatal(err)
			}
			landedAt := mergedAt.Add(time.Hour)
			if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
				Repo: repo, Number: 71, HeadRef: branch, HeadSHA: afterMergeH1, BaseRef: "main", State: "merged",
				IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
				MergedAt: &landedAt, MergeCommitSHA: afterMergeM,
			}); err != nil {
				t.Fatal(err)
			}
			closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k5", "k6")
			closeCheckStatus(t, database, issue, "triage", false)
			landing := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeM)
			trunk := recordAfterMerge(t, handler, issue, "k6", "tester", "pass", afterMergeM)

			var cached bool
			err = database.Pool.QueryRow(t.Context(), `select exists(select 1 from commit_holds
				where repo = $1 and commit_sha = $2 and merge_sha = $3)`, repo, afterMergeH1, baseMergeCommit).Scan(&cached)
			if err != nil || cached {
				t.Fatalf("carrier comparison already cached=%v, error=%v", cached, err)
			}
			before := refusals.Load()
			read := route.read(t, handler, issue)
			if refusals.Load() == before {
				t.Fatal("the read never reached the forbidden carrier comparison")
			}
			for _, expected := range []struct{ check, decidingResult string }{{"k5", landing}, {"k6", trunk}} {
				got := checkOf(t, read, expected.check)
				if len(got.ComparedWith) != 1 || got.ComparedWith[0].Branch != "main" || got.ComparedWith[0].MergeCommit != afterMergeM ||
					got.PassStands.Answer != "yes" || !slices.Equal(got.PassStands.Results, []string{expected.decidingResult}) {
					t.Errorf("%s lost the verified main decision: comparison=%+v pass=%+v", expected.check, got.ComparedWith, got.PassStands)
				}
			}
			standsAt(t, read, "k6", wrongTrunk, "the original maintenance merge on a default-only check", "other_commit", false)
			requireTaken(t, "close with both verified main results", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
			closeCheckStatus(t, database, issue, "done", true)

			got := standsAt(t, read, "k5", source, "the exact recorded source of the unreadable attributed squash", "at_basis", false)
			if got.Basis == nil || got.Basis.Branch != branch || got.Basis.MergeCommit != baseMergeCommit {
				t.Errorf("the exact recorded source lost %s at %s: %+v", branch, baseMergeCommit, got)
			}
			if route.name == "v1" && resultRead(t, read, "k5", source).Currency != "current" {
				t.Error("v1 did not mark the exact recorded source current")
			}
		})
	}
}

func TestInconclusiveDeliveryKeepsTheExactRecordedMerge(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, scenario := range []string{"complete", "mixed carriers", "unordered landings", "unreadable winner", "unread only carrier"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			var refused atomic.Int32
			handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(base, commit string) (int, string) {
					switch {
					case scenario == "unread only carrier" && base == afterMergeH1 && commit == baseMergeCommit:
						refused.Add(1)
						return http.StatusBadGateway, ""
					case base == afterMergeC0 && commit == baseMergeCommit:
						refused.Add(1)
						return http.StatusBadGateway, ""
					case base == afterMergeH1 && commit == baseMergeCommit,
						base == "main" && commit == afterMergeM,
						base == branch && commit == afterMergeC1,
						base == afterMergeC1 && commit == baseMergeCommit,
						base == "other" && commit == nearHeadCommit,
						base == nearHeadCommit && commit == integrationCommit:
						return http.StatusOK, "behind"
					default:
						return http.StatusOK, "diverged"
					}
				}, gitHubRoute{"GET /repos/acme/widgets/pulls/71", func(w http.ResponseWriter, _ *http.Request) {
					refused.Add(1)
					w.WriteHeader(http.StatusBadGateway)
				}})
			issue := issueInRepository(t, handler, afterMergeProject, repo, "A stored merge with incomplete delivery evidence").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k5", `when="after_merge"`))
			writeKnownMergeOnBase(t, database, repo, 70, headCommit, issue, branch, baseMergeCommit)
			writeKnownBranchLanding(t, database, 71, branch, "main", afterMergeH1, afterMergeM)
			switch scenario {
			case "mixed carriers":
				writeKnownBranchLanding(t, database, 72, branch, "release", afterMergeC0, strayCommit)
			case "unordered landings":
				writeKnownMergeOnBase(t, database, repo, 72, newHeadCommit, issue, "main", strayCommit)
				if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set merged_at = null where repo = $1 and number = 72`, repo); err != nil {
					t.Fatal(err)
				}
			case "unreadable winner":
				if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set merge_commit_sha = '' where repo = $1 and number = 71`, repo); err != nil {
					t.Fatal(err)
				}
			}
			writeKnownMergeOnBase(t, database, repo, 73, mergeCommit, issue, "other", integrationCommit)
			if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set merged_at = merged_at + interval '1 hour' where repo = $1 and number = 73`, repo); err != nil {
				t.Fatal(err)
			}
			exact := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", baseMergeCommit)
			descendant := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeC1)
			landed := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeM)
			later := recordAfterMerge(t, handler, issue, "k5", "tester", "fail", integrationCommit)
			laterDescendant := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", nearHeadCommit)

			for _, route := range []struct {
				name string
				read func(*testing.T, http.Handler, string) issueResults
			}{
				{"v1", readResults},
				{"v2", readChecksV2},
			} {
				t.Run(route.name, func(t *testing.T) {
					before := refused.Load()
					read := route.read(t, handler, issue)
					check := checkOf(t, read, "k5")
					if (scenario == "mixed carriers" || scenario == "unreadable winner" || scenario == "unread only carrier") && refused.Load() == before {
						t.Fatal("the route did not reach the GitHub refusal")
					}
					if scenario == "complete" {
						if !slices.Equal(check.PassStands.Results, []string{landed}) || check.PassStands.Answer != "yes" || check.PassStands.Commit != afterMergeM {
							t.Fatalf("complete delivery decided %+v, want the main pass", check.PassStands)
						}
						standsAt(t, read, "k5", descendant, "descendant on the verified source", "at_basis", false)
					} else {
						if check.PassStands.Answer != "unknown" || check.PassStands.Reason != "not_placed" ||
							!slices.Equal(check.PassStands.Results, []string{landed}) ||
							len(check.ComparedWith) != 1 || check.ComparedWith[0].Branch != "main" || check.ComparedWith[0].MergeCommit != "" {
							t.Fatalf("incomplete delivery compared with %+v and decided %+v", check.ComparedWith, check.PassStands)
						}
						standsAt(t, read, "k5", descendant, "descendant without a verified source", "other_commit", false)
					}
					stands := standsAt(t, read, "k5", exact, "the exact recorded merge", "at_basis", false)
					if stands.Basis == nil || stands.Basis.Branch != branch || stands.Basis.MergeCommit != baseMergeCommit {
						t.Errorf("the recorded merge lost its basis: %+v", stands)
					}
					if route.name == "v1" && resultRead(t, read, "k5", exact).Currency != "current" {
						t.Error("v1 did not mark the exact recorded merge current")
					}
					standsAt(t, read, "k5", laterDescendant, "the descendant of the later unrelated merge", "other_commit", false)
					if scenario == "complete" {
						standsAt(t, read, "k5", later, "a later merge outside the verified landing", "other_commit", false)
					} else {
						stands := standsAt(t, read, "k5", later, "a later merge on its own recorded branch", "at_basis", false)
						if stands.Basis == nil || stands.Basis.Branch != "other" || stands.Basis.MergeCommit != integrationCommit {
							t.Errorf("the unrelated merge is shown at %+v, want its own branch at %s", stands.Basis, integrationCommit)
						}
					}
				})
			}

			response := closeCheckPatch(t, handler, issue, "done")
			if scenario == "complete" {
				requireTaken(t, "close after the verified main pass", response, http.StatusOK)
				closeCheckStatus(t, database, issue, "done", true)
			} else {
				closeCheckRefusal(t, response, http.StatusServiceUnavailable, closeCheckUnreadable, "k5 (unknown, read_failed)")
				closeCheckStatus(t, database, issue, "triage", false)
			}
		})
	}
}

func TestAnUnreadSquashSourceStaysCurrentInEitherMergeOrder(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, route := range []struct {
		name string
		read func(*testing.T, http.Handler, string) issueResults
	}{
		{"v1", readResults},
		{"v2", readChecksV2},
	} {
		for _, order := range []struct {
			name          string
			held, refused int
		}{
			{"held source first", 70, 69},
			{"refused source first", 69, 70},
		} {
			t.Run(route.name+"/"+order.name, func(t *testing.T) {
				t.Parallel()
				var refusals atomic.Int32
				handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
					func(base, commit string) (int, string) {
						switch {
						case base == afterMergeH1 && commit == strayCommit:
							refusals.Add(1)
							return http.StatusForbidden, ""
						case base == afterMergeH1 && commit == baseMergeCommit,
							base == "main" && commit == afterMergeM:
							return http.StatusOK, "behind"
						case base == branch:
							return http.StatusNotFound, ""
						default:
							return http.StatusOK, "diverged"
						}
					})
				issue := issueInRepository(t, handler, afterMergeProject, repo, "Two recorded sources of one squash").Key
				closeCheckDocument(t, handler, issue, ciCheckBlock("k5", `when="after_merge"`))
				writeKnownMergeOnBase(t, database, repo, order.held, headCommit, issue, branch, baseMergeCommit)
				writeKnownMergeOnBase(t, database, repo, order.refused, newHeadCommit, issue, branch, strayCommit)
				writeKnownBranchLanding(t, database, 71, branch, "main", afterMergeH1, afterMergeM)
				held := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", baseMergeCommit)
				unread := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", strayCommit)
				closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k5")
				landed := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeM)

				before := refusals.Load()
				read := route.read(t, handler, issue)
				check := checkOf(t, read, "k5")
				if refusals.Load() == before || check.PassStands.Answer != "yes" ||
					!slices.Equal(check.PassStands.Results, []string{landed}) || check.PassStands.Commit != afterMergeM {
					t.Fatalf("carrier refusals %d, delivery verdict %+v, want the main pass", refusals.Load()-before, check.PassStands)
				}
				requireTaken(t, "close after the verified squash pass", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
				closeCheckStatus(t, database, issue, "done", true)
				standsAt(t, read, "k5", held, "the exact merge of the held source", "at_basis", false)
				stands := standsAt(t, read, "k5", unread, "the exact merge of the unread source", "at_basis", false)
				if stands.Basis == nil || stands.Basis.Branch != branch || stands.Basis.MergeCommit != strayCommit {
					t.Errorf("the unread source lost its recorded basis: %+v", stands)
				}
			})
		}
	}
}

func TestAnUnreadLastSquashKeepsTheRecordedMergeThroughAnIntermediate(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, route := range []struct {
		name string
		read func(*testing.T, http.Handler, string) issueResults
	}{
		{"v1", readResults},
		{"v2", readChecksV2},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			var refusals atomic.Int32
			handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(base, commit string) (int, string) {
					switch {
					case base == afterMergeC0 && commit == integrationCommit:
						refusals.Add(1)
						return http.StatusForbidden, ""
					case base == afterMergeH1 && commit == baseMergeCommit,
						base == "main" && commit == afterMergeM,
						base == branch && commit == afterMergeC1,
						base == afterMergeC1 && commit == baseMergeCommit:
						return http.StatusOK, "behind"
					default:
						return http.StatusOK, "diverged"
					}
				})
			issue := issueInRepository(t, handler, afterMergeProject, repo, "An attributed squash after a verified intermediate merge").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k5", `when="after_merge"`))
			writeKnownMergeOnBase(t, database, repo, 70, headCommit, issue, branch, baseMergeCommit)
			writeKnownBranchLanding(t, database, 71, branch, "release", afterMergeH1, integrationCommit)
			writeKnownBranchLanding(t, database, 72, "release", "main", afterMergeC0, afterMergeM)
			if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set issue_key = $2 where repo = $1 and number = 72`, repo, issue); err != nil {
				t.Fatal(err)
			}
			source := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", baseMergeCommit)
			descendant := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeC1)
			closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k5")
			landed := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeM)

			before := refusals.Load()
			read := route.read(t, handler, issue)
			check := checkOf(t, read, "k5")
			if refusals.Load() == before || check.PassStands.Answer != "yes" ||
				!slices.Equal(check.PassStands.Results, []string{landed}) || check.PassStands.Commit != afterMergeM {
				t.Fatalf("carrier refusals %d, delivery verdict %+v, want the attributed main pass", refusals.Load()-before, check.PassStands)
			}
			requireTaken(t, "close after the verified squash pass", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
			closeCheckStatus(t, database, issue, "done", true)
			standsAt(t, read, "k5", descendant, "the descendant across the unread comparison", "other_commit", false)
			stands := standsAt(t, read, "k5", source, "the exact source behind the intermediate landing", "at_basis", false)
			if stands.Basis == nil || stands.Basis.Branch != branch || stands.Basis.MergeCommit != baseMergeCommit {
				t.Errorf("the intermediate landing lost the source's recorded basis: %+v", stands)
			}
			if route.name == "v1" && resultRead(t, read, "k5", source).Currency != "current" {
				t.Error("v1 did not mark the exact source current")
			}
		})
	}
}

func TestOneCommitHasSeparateMembershipOnMaintenanceAndMain(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	var branchReads atomic.Int32
	handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
		func(base, commit string) (int, string) {
			if base == afterMergeC1 && commit == baseMergeCommit {
				return http.StatusOK, "behind"
			}
			if commit == afterMergeC1 && (base == branch || base == "main") {
				branchReads.Add(1)
			}
			return http.StatusForbidden, ""
		})
	issue := issueInRepository(t, handler, afterMergeProject, repo, "A descendant only on maintenance").Key
	closeCheckDocument(t, handler, issue, afterMergeChecks)
	writeKnownMergeOnBase(t, database, repo, 70, headCommit, issue, branch, baseMergeCommit)
	writeKnownBranchLanding(t, database, 71, branch, "main", baseMergeCommit, afterMergeM)
	writeBranchAnswer(t, database, repo, branch, afterMergeC1, true)
	writeBranchAnswer(t, database, repo, "main", afterMergeC1, false)
	after := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeC1)
	trunk := recordAfterMerge(t, handler, issue, "k6", "tester", "pass", afterMergeC1)
	for _, read := range []issueResults{readResults(t, handler, issue), readChecksV2(t, handler, issue)} {
		result := standsAt(t, read, "k5", after, "the cached maintenance descendant", model.CommitAtBasis, false)
		if result.Basis == nil || result.Basis.Branch != branch || result.Basis.MergeCommit != baseMergeCommit {
			t.Fatalf("the maintenance descendant lost its base: %+v", result)
		}
		standsAt(t, read, "k6", trunk, "the same commit on main", model.CommitOtherCommit, false)
		if got := checkOf(t, read, "k5"); len(got.ComparedWith) != 1 || got.ComparedWith[0].MergeCommit != afterMergeM || got.PassStands.Answer != "no" {
			t.Fatalf("the maintenance descendant displaced the squash: %+v", got)
		}
		if got := checkOf(t, read, "k6"); len(got.ComparedWith) != 1 || got.ComparedWith[0].Branch != "main" || got.ComparedWith[0].MergeCommit != afterMergeM || got.PassStands.Answer != "no" {
			t.Fatalf("the default-only check used maintenance: %+v", got)
		}
	}
	if branchReads.Load() != 0 {
		t.Errorf("%d branch comparisons despite warm membership on both branches", branchReads.Load())
	}
}

func TestAfterMergeCurrencyDoesNotAuthorizeClose(t *testing.T) {
	t.Parallel()
	t.Run("unattributed landing", func(t *testing.T) { checkSquashClose(t, false) })
	t.Run("same issue landing", func(t *testing.T) { checkSquashClose(t, true) })
}

func checkSquashClose(t *testing.T, attributed bool) {
	t.Helper()
	const repo, branch = "acme/widgets", "maintenance"
	var deleted atomic.Bool
	var missing atomic.Int32
	handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
		func(base, commit string) (int, string) {
			if base == branch && deleted.Load() {
				missing.Add(1)
				return http.StatusNotFound, ""
			}
			if base == "main" && (commit == afterMergeM || commit == afterMergeC1) ||
				base == afterMergeC1 && commit == afterMergeM {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
	issue := issueInRepository(t, handler, afterMergeProject, repo, "An intermediate merge followed by a squash").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k5", `when="after_merge"`))
	recordMerge(t, database, repo, 70, issue, branch)
	early := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", baseMergeCommit)
	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k5")
	closeCheckStatus(t, database, issue, "triage", false)

	landed := mergedHeadsAt.Add(time.Hour)
	carrier := delivery.PullRequestHead{
		Repo: repo, Number: 71, HeadRef: branch, HeadSHA: baseMergeCommit, BaseRef: "main", State: "merged",
		MergedAt: &landed, MergeCommitSHA: afterMergeM,
	}
	if attributed {
		carrier.IssueKey, carrier.AttributionSource, carrier.AttributionComplete = &issue, "title", true
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, carrier); err != nil {
		t.Fatal(err)
	}
	deleted.Store(true)
	closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k5")
	pass := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeC1)
	later := landed.Add(time.Hour)
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: 72, HeadRef: "another-part", HeadSHA: newHeadCommit, BaseRef: "other", State: "merged",
		IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, MergedAt: &later, MergeCommitSHA: strayCommit,
	}); err != nil {
		t.Fatal(err)
	}
	side := recordAfterMerge(t, handler, issue, "k5", "tester", "fail", strayCommit)
	for _, read := range []issueResults{readResults(t, handler, issue), readChecksV2(t, handler, issue)} {
		original := standsAt(t, read, "k5", early, "the recorded merge after a squash", model.CommitAtBasis, false)
		if original.Basis == nil || original.Basis.Branch != branch || original.Basis.MergeCommit != baseMergeCommit {
			t.Errorf("the original merge lost its base: %+v", original)
		}
		standsAt(t, read, "k5", side, "a later unrelated merge", model.CommitOtherCommit, false)
		check := checkOf(t, read, "k5")
		if len(check.ComparedWith) != 1 || check.ComparedWith[0].Branch != "main" || check.ComparedWith[0].MergeCommit != afterMergeM ||
			check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Results, []string{pass}) {
			t.Errorf("the later side failure displaced the pass on main: %+v", check)
		}
	}
	if missing.Load() == 0 {
		t.Error("the recorded base was not checked after deletion")
	}
	requireTaken(t, "close with a pass at the verified landing", closeCheckPatch(t, handler, issue, "done"), http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

type knownLanding struct {
	handler              http.Handler
	database             *store.Store
	issue, first, second string
	pass                 string
	entered              <-chan string
	release              func()
}

func holdLandingSources(t *testing.T) knownLanding {
	t.Helper()
	const repo, branch = "acme/widgets", "maintenance"
	entered, release := make(chan string), make(chan struct{})
	handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
		func(base, commit string) (int, string) {
			switch {
			case base == afterMergeH1 && (commit == baseMergeCommit || commit == integrationCommit):
				select {
				case entered <- commit:
					<-release
				case <-release:
				}
				return http.StatusOK, "behind"
			case base == "main" && commit == afterMergeM:
				return http.StatusOK, "identical"
			}
			return http.StatusOK, "diverged"
		})
	issue := issueInRepository(t, handler, afterMergeProject, repo, "Two changes and their attributed squash").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k5", `when="after_merge"`))
	writeKnownMergeOnBase(t, database, repo, 69, headCommit, issue, branch, baseMergeCommit)
	writeKnownMergeOnBase(t, database, repo, 70, newHeadCommit, issue, branch, integrationCommit)
	landed, err := time.Parse(time.RFC3339, afterMergeT)
	if err != nil {
		t.Fatal(err)
	}
	landed = landed.Add(time.Hour)
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: 71, HeadRef: branch, HeadSHA: afterMergeH1, BaseRef: "main", State: "merged",
		MergedAt: &landed, MergeCommitSHA: afterMergeM, IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
	}); err != nil {
		t.Fatal(err)
	}
	first := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", baseMergeCommit)
	second := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", integrationCommit)
	pass := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeM)

	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	return knownLanding{handler, database, issue, first, second, pass, entered, unblock}
}

func (r knownLanding) checkSources(t *testing.T, read issueResults) {
	t.Helper()
	standsAtBranch(t, read, "k5", r.first, "maintenance")
	standsAtBranch(t, read, "k5", r.second, "maintenance")
	if stands := checkOf(t, read, "k5").PassStands; stands.Answer != "yes" || !slices.Equal(stands.Results, []string{r.pass}) {
		t.Fatalf("the squash pass did not decide the check: %+v", stands)
	}
}

func TestCloseDoesNotWaitForTheSourcesOfAKnownLanding(t *testing.T) {
	t.Parallel()
	r := holdLandingSources(t)
	ctx := testwait.Context(t)
	closes := startJSONRequest(t, ctx, r.handler, http.MethodPatch, "/api/v1/issues/"+r.issue, map[string]any{"status": "done"})
	select {
	case commit := <-r.entered:
		r.release()
		response := testwait.Receive(t, "close after releasing the source comparison", closes)
		t.Fatalf("close waited for the display-only comparison of %s with %s and returned %d after release", afterMergeH1, commit, response.Code)
	case response := <-closes:
		r.release()
		requireTaken(t, "close with the attributed landing pass", response, http.StatusOK)
	case <-ctx.Done():
		t.Fatal("close did not answer")
	}
	closeCheckStatus(t, r.database, r.issue, "done", true)
	r.checkSources(t, readResults(t, r.handler, r.issue))
	r.checkSources(t, readChecksV2(t, r.handler, r.issue))
}

func TestCloseWhileEightResultsReadsWaitForDisplayAncestry(t *testing.T) {
	t.Parallel()
	r := holdLandingSources(t)
	ctx := testwait.Context(t)
	path := "/api/v1/issues/" + r.issue
	var reads [8]<-chan *httptest.ResponseRecorder
	for i := range reads {
		reads[i] = startJSONRequest(t, ctx, r.handler, http.MethodGet, path+"/results", nil)
	}
	for range reads {
		testwait.Receive(t, "a display read reached the held comparison", r.entered)
	}
	closes := startJSONRequest(t, ctx, r.handler, http.MethodPatch, path, map[string]any{"status": "done"})
	response, before := testwait.Within(closes, 2*time.Second)
	r.release()
	if !before {
		response = testwait.Receive(t, "close after releasing eight comparisons", closes)
		t.Errorf("eight display reads held close until release, then close returned %d", response.Code)
	}
	requireTaken(t, "close during eight results reads", response, http.StatusOK)
	closeCheckStatus(t, r.database, r.issue, "done", true)
	for _, read := range reads {
		reply := testwait.Receive(t, "results after releasing the comparison", read)
		requireTaken(t, "results with both sources", reply, http.StatusOK)
		r.checkSources(t, decodeBody[issueResults](t, reply))
	}
}

func TestCheckVerdictsKeepDeliveryWithoutReadingDisplayAncestry(t *testing.T) {
	t.Parallel()
	r := holdLandingSources(t)
	ctx := testwait.Context(t)
	path := "/api/v1/issues/" + r.issue + "/results?exclude=results"
	read := startJSONRequest(t, ctx, r.handler, http.MethodGet, path, nil)
	select {
	case <-r.entered:
		r.release()
		testwait.Receive(t, "checks after releasing the comparison", read)
		t.Fatal("a read excluding the result rows waited for display ancestry")
	case reply := <-read:
		requireTaken(t, "read the check without its results", reply, http.StatusOK)
		check := checkOf(t, decodeBody[issueResults](t, reply), "k5")
		if len(check.Results) != 0 || len(check.ComparedWith) != 1 || check.ComparedWith[0].MergeCommit != afterMergeM ||
			check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Results, []string{r.pass}) {
			t.Fatalf("want the deciding pass and landing without result rows, got %+v", check)
		}
	case <-ctx.Done():
		t.Fatal("the checks did not answer")
	}
	r.release()
	r.checkSources(t, readResults(t, r.handler, r.issue))
}

func TestAfterMergeKeepsEverySourceOfASquash(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
		func(base, commit string) (int, string) {
			switch {
			case base == "main" && commit == baseMergeCommit:
				return http.StatusForbidden, ""
			case base == afterMergeH1 && (commit == baseMergeCommit || commit == integrationCommit),
				base == branch && commit == afterMergeC1, base == afterMergeC1 && commit == integrationCommit:
				return http.StatusOK, "behind"
			default:
				return http.StatusOK, "diverged"
			}
		})
	issue := issueInRepository(t, handler, afterMergeProject, repo, "Two changes delivered in one squash").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k5", `when="after_merge"`))
	writeKnownMergeOnBase(t, database, repo, 69, headCommit, issue, branch, baseMergeCommit)
	writeKnownMergeOnBase(t, database, repo, 70, newHeadCommit, issue, branch, integrationCommit)
	writeKnownBranchLanding(t, database, 71, branch, "main", afterMergeH1, afterMergeM)
	first := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", baseMergeCommit)
	second := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", integrationCommit)
	descendant := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeC1)
	for _, read := range []issueResults{readResults(t, handler, issue), readChecksV2(t, handler, issue)} {
		for id, merge := range map[string]string{first: baseMergeCommit, second: integrationCommit, descendant: integrationCommit} {
			stands := standsAt(t, read, "k5", id, "a result on the original base", model.CommitAtBasis, false)
			if stands.Basis == nil || stands.Basis.MergeCommit != merge || stands.Basis.Branch != branch {
				t.Errorf("result %s stands at %+v, want %s at %s", id, stands.Basis, branch, merge)
			}
		}
		check := checkOf(t, read, "k5")
		if check.PassStands.Answer == "yes" || len(check.ComparedWith) != 1 || check.ComparedWith[0].MergeCommit != afterMergeM {
			t.Fatalf("the source displaced the required squash: %+v", check)
		}
	}
}

func TestAnUnreadMergeCannotPlaceACommitOnNeitherBranch(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A merge without a recorded commit", afterMergeChecks)
	writeHeadOnBase(t, rig.database, "acme/widgets", 70, headCommit, "merged", issue, "maintenance")
	rig.github.carry("maintenance", integrationCommit)
	onBase := rig.record(t, issue, "k5", "tester", "pass", integrationCommit)
	neither := rig.record(t, issue, "k5", "tester", "pass", strayCommit)
	for _, read := range []issueResults{readResults(t, rig.handler, issue), readChecksV2(t, rig.handler, issue)} {
		standsAt(t, read, "k5", onBase, "an unknown required merge", model.CommitUnknown, false)
		standsAt(t, read, "k5", neither, "a commit on neither branch", model.CommitOtherCommit, false)
	}
}

func TestAnAfterMergePassBeforeALandingDoesNotStand(t *testing.T) {
	t.Parallel()
	const (
		repo        = "acme/widgets"
		integration = "legion/ACME-0"
		side        = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		sideHead    = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
		landingHead = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
		landing     = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		onMain      = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	)
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A direct merge followed by work that lands from an integration branch", afterMergeChecks)
	rig.github.carry("main", afterMergeM, afterMergeC1, landing, onMain)
	rig.github.hold(afterMergeM, afterMergeC1, landing, onMain)
	rig.github.hold(side, landingHead, landing, onMain)
	rig.github.hold(landing, onMain)
	put := func(number int, head, headRef, baseRef, commit string, issueKey *string, mergedAt time.Time) {
		t.Helper()
		row := delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: headRef, BaseRef: baseRef, State: "merged",
			IssueKey: issueKey, MergedAt: &mergedAt, MergeCommitSHA: commit,
		}
		if issueKey != nil {
			row.AttributionSource, row.AttributionComplete = "title", true
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, row); err != nil {
			t.Fatalf("store the merge of #%d into %s: %v", number, baseRef, err)
		}
	}
	put(69, afterMergeH1, "work/69", "main", afterMergeM, &issue, mergedHeadsAt)
	put(70, sideHead, "work/70", integration, side, &issue, mergedHeadsAt.Add(time.Hour))
	put(5, landingHead, integration, "main", landing, nil, mergedHeadsAt.Add(2*time.Hour))

	early := rig.record(t, issue, "k5", "tester", "pass", afterMergeC1)
	before := rig.read(t, issue)["k5"]
	if stands := before.result(t, early).CommitStands; stands.Answer != "other_commit" {
		t.Errorf("the pass before the landing stands %+v, want other_commit; compared with %+v", stands, before.ComparedWith)
	}
	wantBases(t, "the landing supersedes the earlier direct merge", before, branchBasis("main", landing))
	wantStands(t, "the pass before the landing", before.PassStands, "no", "no_result", nil, "")

	later := rig.record(t, issue, "k5", "tester", "pass", onMain)
	after := rig.read(t, issue)["k5"]
	wantBases(t, "the comparison stays at the landing", after, branchBasis("main", landing))
	wantStands(t, "the pass at a commit containing the landing", after.PassStands, "yes", "", []string{later}, onMain)

	t.Run("the unlanded merge does not restore the older direct merge", func(t *testing.T) {
		put(71, "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4", "work/71", integration,
			"b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5", &issue, mergedHeadsAt.Add(3*time.Hour))
		check := rig.read(t, issue)["k5"]
		wantBases(t, "the landing still supersedes the earlier direct merge", check, branchBasis("main", landing))
		if stands := check.result(t, early).CommitStands; stands.Answer != "other_commit" {
			t.Fatalf("the pass before the landing stands %+v, want other_commit", stands)
		}
		wantStands(t, "the pass at the landing still stands", check.PassStands, "yes", "", []string{later}, onMain)
	})
}

func TestAnAfterMergeLinkedPassSurvivesAnUnreadableOwnDefaultBranch(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	github := &linkedGitHub{
		hidden:   []string{own},
		held:     map[string][]string{linked: {afterMergeM, afterMergeH1}},
		pulls:    map[string]string{linked + "#9": "merged"},
		branches: map[string][]string{linked + ":main": {afterMergeM}},
	}
	handler, database := linkedRepositoriesGitHub(t, github)
	issue := issueInRepository(t, handler, "REL", own, "Work merged into a linked repository").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", afterMergeChecks)
	linkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
	writeKnownMergeOnBase(t, database, own, 70, afterMergeC0, issue, "slice/one", afterMergeC1)
	writeKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "main", afterMergeM)
	pass := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeM)
	check := readAfterMerge(t, handler, issue)["k5"]
	wantBases(t, "the readable linked comparison", check,
		afterMergeBasis{Kind: "branch", Repo: linked, Branch: "main", MergeCommit: afterMergeM})
	wantStands(t, "the linked pass", check.PassStands, "yes", "", []string{pass}, afterMergeM)
}

func TestAnAfterMergeCheckCannotRuleOutAMergeWithoutTheLinkedDefaultBranch(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	handler, database := linkedRepositoriesGitHub(t, &linkedGitHub{hidden: []string{linked}})
	issue := issueInRepository(t, handler, "REL", own, "Linked work with no readable default branch").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", afterMergeChecks)
	linkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
	writeKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "slice/one", afterMergeM)

	comparedNothing(t, readResults(t, handler, issue), "k5", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
}

// TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge: v-after-merge, cases 1, 2 and 3. An
// `after_merge` check counts a result only at a commit of the branch that holds the merge, and the
// newest that counts decides; a `default_branch` check of an issue with no merged pull request
// counts any commit of the default branch. Case 1 records at C1 a fail and then a later pass, and
// at C2, another commit of main that holds the merge, a pass and then a later fail: in either
// order, a pass and a fail at one commit read as not known.
func TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A merged change", afterMergeChecks)
	rig.github.carry("main", afterMergeC0, afterMergeM, afterMergeC1, afterMergeC2)
	rig.github.hold(afterMergeM, afterMergeC1, afterMergeC2)
	mergedSeventy(t, rig, issue, "main", afterMergeM)
	k5 := func() afterMergeCheck { t.Helper(); return rig.read(t, issue)["k5"] }

	wantStands(t, "no result", k5().PassStands, "no", "no_result", nil, "")
	atC0 := rig.record(t, issue, "k5", "tester", "pass", afterMergeC0)
	read := k5()
	if stands := read.result(t, atC0).CommitStands; stands.Answer != "other_commit" {
		t.Fatalf("the pass at C0, a commit of main before the merge, stands %+v, want other_commit", stands)
	}
	wantStands(t, "a pass at C0 alone", read.PassStands, "no", "no_result", nil, "")
	rig.record(t, issue, "k5", "tester", "pass", afterMergeH1)
	wantStands(t, "and a pass at H1, #70's head", k5().PassStands, "no", "no_result", nil, "")
	atM := rig.record(t, issue, "k5", "tester", "pass", afterMergeM)
	read = k5()
	wantBases(t, "after the pass at M", read, branchBasis("main", afterMergeM))
	wantStands(t, "a pass at M", read.PassStands, "yes", "", []string{atM}, afterMergeM)
	if asked := rig.github.comparesOf(afterMergeM, afterMergeM); asked != 0 {
		t.Fatalf("GitHub was asked whether M holds M %d times, want never: a commit holds itself", asked)
	}
	failAtC1 := rig.record(t, issue, "k5", "tester", "fail", afterMergeC1)
	wantStands(t, "a later fail at C1", k5().PassStands, "no", "fail", []string{failAtC1}, afterMergeC1)
	passAtC1 := rig.record(t, issue, "k5", "tester", "pass", afterMergeC1)
	wantStands(t, "a pass at C1 after that fail", k5().PassStands, "unknown", "pass_and_fail", []string{passAtC1, failAtC1}, afterMergeC1)
	secondAtC1 := rig.record(t, issue, "k5", "reviewer", "pass", afterMergeC1)
	wantStands(t, "a second pass at C1", k5().PassStands, "unknown", "pass_and_fail", []string{secondAtC1, failAtC1}, afterMergeC1)
	passAtC2 := rig.record(t, issue, "k5", "tester", "pass", afterMergeC2)
	wantStands(t, "a pass at C2, another commit of main that holds the merge", k5().PassStands, "yes", "", []string{passAtC2}, afterMergeC2)
	failAtC2 := rig.record(t, issue, "k5", "tester", "fail", afterMergeC2)
	wantStands(t, "a later fail at C2 after that pass", k5().PassStands, "unknown", "pass_and_fail", []string{passAtC2, failAtC2}, afterMergeC2)

	liveIssue := rig.issue(t, "A live observation after its deploy", ":::check{#live when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe running program answers.\n:::\n")
	writeKnownMergeOnBase(t, rig.database, "acme/widgets", 71, afterMergeH1, liveIssue, "main", afterMergeM)
	current := postDeploy(t, rig.handler, deployBody("renderer", afterMergeC1), http.StatusCreated)
	latePass := rig.record(t, liveIssue, "live", "tester", "pass", afterMergeC0)
	live := readLiveCheck(t, rig.handler, liveIssue, "")
	requireNotCounted(t, live, latePass, "it names a commit that the current deploy of the program this check reads does not run")
	requireLiveDecision(t, "a late pass at an old commit", live, "unknown", "no_result_from_deploy", "", &current)

	unmerged := rig.issue(t, "A change with no pull request", afterMergeChecks)
	atC1 := rig.record(t, unmerged, "k6", "tester", "pass", afterMergeC1)
	k6 := rig.read(t, unmerged)["k6"]
	wantBases(t, "the default_branch check of an issue with no pull request", k6, branchBasis("main", ""))
	wantStands(t, "case 3, a pass at C1", k6.PassStands, "yes", "", []string{atC1}, afterMergeC1)
}

// Neither check may count the side branch itself; both can count its landing on main.
func TestAnIntegrationBranchReachesTheDefaultBranchThroughItsLanding(t *testing.T) {
	t.Parallel()
	const (
		integration = "legion/ACME-0"
		m1          = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		m2          = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		f5          = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
		onMain      = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	)
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "Work on an integration branch", afterMergeChecks)
	rig.github.carry(integration, m1, f5)
	rig.github.carry("main", m2, onMain)
	rig.github.hold(m1, f5, m2, onMain)
	rig.github.hold(m2, onMain)
	mergedSeventy(t, rig, issue, integration, m1)
	before := rig.read(t, issue)
	if check := before["k5"]; check.ComparedNothing != "not_merged" || len(check.ComparedWith) != 0 {
		t.Fatalf("side-only after_merge: compared_with=%+v, compared_nothing=%q", check.ComparedWith, check.ComparedNothing)
	}
	wantBases(t, "default_branch before #5 merges", before["k6"], branchBasis("main", ""))

	mergedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	rig.github.setPull(5, afterMergePull("ACME-0", 5, f5, integration, "main", m2, mergedAt.Format(time.RFC3339)), 0)
	if err := delivery.UpsertPullRequestHead(context.Background(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 5, HeadSHA: f5, HeadRef: integration, BaseRef: "main", State: "merged",
		Title: "Land the integration branch", URL: "https://github.com/acme/widgets/pull/5", MergedAt: &mergedAt,
	}); err != nil {
		t.Fatalf("store the merge of #5: %v", err)
	}
	wantLandingPass := func(t *testing.T, id, pass string) {
		t.Helper()
		check := rig.read(t, issue)[id]
		basis := branchBasis("main", m2)
		wantBases(t, id+" after #5 merged", check, basis)
		if stands := check.result(t, pass).CommitStands; stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != basis {
			t.Fatalf("%s: the pass stands %+v, want at_basis on main at M2", id, stands)
		}
		wantStands(t, id+" at a commit of main that holds M2", check.PassStands, "yes", "", []string{pass}, onMain)
	}
	afterPass := rig.record(t, issue, "k5", "tester", "pass", onMain)
	wantLandingPass(t, "k5", afterPass)
	wantLandingPass(t, "k6", rig.record(t, issue, "k6", "tester", "pass", onMain))

	t.Run("a later side merge does not replace the landing", func(t *testing.T) {
		mergedLater := mergedAt.Add(time.Hour)
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
			Repo: "acme/widgets", Number: 71, HeadRef: "work/later",
			HeadSHA: "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4", BaseRef: integration, State: "merged",
			IssueKey: &issue, AttributionSource: "title", AttributionComplete: true, MergedAt: &mergedLater,
			MergeCommitSHA: "b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5",
		}); err != nil {
			t.Fatalf("store the later side merge: %v", err)
		}
		wantLandingPass(t, "k5", afterPass)
	})

	t.Run("a later landing on another side branch does not replace the default landing", func(t *testing.T) {
		const head = "b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6"
		rig.github.hold(m1, head)
		mergedLater := mergedAt.Add(2 * time.Hour)
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
			Repo: "acme/widgets", Number: 6, HeadSHA: head, HeadRef: integration, BaseRef: "release", State: "merged",
			MergedAt: &mergedLater, MergeCommitSHA: "b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7",
		}); err != nil {
			t.Fatalf("store the later landing on release: %v", err)
		}
		wantLandingPass(t, "k5", afterPass)
	})
}

func TestProbeTheLandingWalkSkipsLandingsOlderThanTheMerge(t *testing.T) {
	t.Parallel()
	const (
		repo    = "acme/widgets"
		develop = "develop"
		s1      = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		s2      = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		s3      = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
		newHead = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		landing = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	)
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "Work merged into a long-lived branch", afterMergeChecks)
	rig.github.carry("main", landing)
	rig.github.hold(s1, newHead, landing)
	start := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	put := func(number int, head, headRef, baseRef, commit string, issueKey *string, mergedAt time.Time) {
		t.Helper()
		row := delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: headRef, BaseRef: baseRef, State: "merged",
			IssueKey: issueKey, MergedAt: &mergedAt, MergeCommitSHA: commit,
			Title: "Merge into " + baseRef, URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		}
		if issueKey != nil {
			row.AttributionSource, row.AttributionComplete = "title", true
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, row); err != nil {
			t.Fatalf("store the merge of #%d into %s: %v", number, baseRef, err)
		}
	}
	var oldHeads [10]string
	for index := range oldHeads {
		head := fmt.Sprintf("%040x", 0xa000+index)
		oldHeads[index] = head
		put(101+index, head, develop, "main", fmt.Sprintf("%040x", 0xb000+index), nil, start.Add(time.Duration(index)*time.Minute))
	}
	sourceTime, landingTime := start.Add(time.Hour), start.Add(2*time.Hour)
	put(70, fmt.Sprintf("%040x", 0xc070), "work/70", develop, s1, &issue, sourceTime)
	put(111, newHead, develop, "main", landing, nil, landingTime)
	put(71, fmt.Sprintf("%040x", 0xc071), "work/71", develop, s2, &issue, start.Add(3*time.Hour))
	put(72, fmt.Sprintf("%040x", 0xc072), "work/72", develop, s3, &issue, start.Add(4*time.Hour))

	read := rig.read(t, issue)["k5"]
	wantBases(t, "the selected landing", read, branchBasis("main", landing))
	asked := 0
	for _, head := range oldHeads {
		asked += rig.github.comparesOf(head, s1) + rig.github.comparesOf(head, s2)
	}
	t.Logf("ancestry compares of ten earlier landings against the first two side merges: %d", asked)
	if asked != 0 {
		t.Errorf("the selector asked GitHub %d times whether an earlier landing holds a later merge, want none", asked)
	}

	for _, test := range []struct {
		name                string
		sourceAt, landingAt *time.Time
	}{
		{name: "unknown source time", landingAt: &landingTime},
		{name: "unknown landing time", sourceAt: &sourceTime},
		{name: "equal merge times", sourceAt: &sourceTime, landingAt: &sourceTime},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := rig.database.Pool.Exec(t.Context(), `update pull_request_heads
				set merged_at = case number when 70 then $2::timestamptz else $3::timestamptz end
				where repo = $1 and number in (70, 111)`, repo, test.sourceAt, test.landingAt); err != nil {
				t.Fatalf("set merge times: %v", err)
			}
			wantBases(t, test.name, rig.read(t, issue)["k5"], branchBasis("main", landing))
		})
	}
}

// TestAResultBeforeTheLinkedMergeDoesNotCount: an issue whose only merge is acme/tools#9, a pull
// request it links, merged into acme/tools' main as toolsMerge. Its `after_merge` check compares
// with its own main, which holds no merge of the work, and with acme/tools' main at toolsMerge,
// before any result of acme/tools exists. A result at a commit of acme/tools' main counts only
// where it holds toolsMerge, and toolsMerge holds itself with no read. An issue with no merge
// anywhere compares with nothing for not_merged. An issue with a merge of its own and the linked
// one walks its own results in its own repository alone.
// If this test fails because it is brittle, delete it.
func TestAResultBeforeTheLinkedMergeDoesNotCount(t *testing.T) {
	t.Parallel()
	const (
		toolsEarly   = "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0"
		toolsMerge   = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		toolsLate    = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		toolsHead    = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
		widgetsEarly = "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0"
		widgetsMerge = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		widgetsHead  = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
		toolsPull    = "https://github.com/acme/tools/pull/9"
	)
	linked := &linkedGitHub{
		held: map[string][]string{
			"acme/tools":   {toolsEarly, toolsMerge, toolsLate, toolsHead},
			"acme/widgets": {widgetsEarly, widgetsMerge, widgetsHead},
		},
		pulls: map[string]string{"acme/tools#9": "merged", "acme/widgets#3": "merged"},
		merged: map[string]linkedMerge{
			"acme/tools#9": {title: "The second half of the work", headRef: "work", headSHA: toolsHead, base: "main",
				mergeCommit: toolsMerge, mergedAt: "2026-11-20T12:00:00Z"},
		},
		branches: map[string][]string{
			"acme/tools:main":         {toolsEarly, toolsMerge, toolsLate},
			"acme/tools:" + toolsLate: {toolsMerge},
			"acme/widgets:main":       {widgetsEarly, widgetsMerge},
		},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	onlyLinked := issueInRepository(t, handler, afterMergeProject, "acme/widgets", "Work merged in the second repository").Key
	uploadDocument(t, handler, "/api/v1/issues/"+onlyLinked, "verification.md", afterMergeAndDefaultChecks)
	linkPullRequests(t, handler, onlyLinked, toolsPull)
	writeHeadOnBase(t, database, "acme/tools", 9, toolsHead, "merged", "", "main")

	bases := []afterMergeBasis{branchBasis("main", ""), {Kind: "branch", Repo: "acme/tools", Branch: "main", MergeCommit: toolsMerge}}
	toolsMain := bases[1]
	k4 := func() afterMergeCheck {
		t.Helper()
		check := readAfterMerge(t, handler, onlyLinked)["k4"]
		wantBases(t, "k4", check, bases...)
		return check
	}
	k4()
	early := recordAfterMerge(t, handler, onlyLinked, "k4", "tester", "pass", toolsEarly)
	read := k4()
	if stands := read.result(t, early).CommitStands; stands.Answer != "other_commit" || stands.Repo != "acme/tools" {
		t.Fatalf("the pass at toolsEarly, before the linked merge, stands %+v, want other_commit naming acme/tools", stands)
	}
	wantStands(t, "a pass before the linked merge", read.PassStands, "no", "no_result", nil, "")
	atMerge := recordAfterMerge(t, handler, onlyLinked, "k4", "tester", "pass", toolsMerge)
	read = k4()
	if stands := read.result(t, atMerge).CommitStands; stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != toolsMain {
		t.Fatalf("the pass at toolsMerge stands %+v, want at_basis on acme/tools' main at toolsMerge", stands)
	}
	wantStands(t, "a pass at the linked merge", read.PassStands, "yes", "", []string{atMerge}, toolsMerge)
	late := recordAfterMerge(t, handler, onlyLinked, "k4", "tester", "pass", toolsLate)
	if stands := k4().result(t, late).CommitStands; stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != toolsMain {
		t.Fatalf("the pass at toolsLate, after the linked merge, stands %+v, want at_basis on acme/tools' main", stands)
	}

	unmerged := issueOfProject(t, handler, afterMergeProject, "Work merged nowhere", afterMergeAndDefaultChecks)
	if check := readAfterMerge(t, handler, unmerged)["k4"]; len(check.ComparedWith) != 0 || check.ComparedNothing != "not_merged" ||
		check.PassStands.Answer != "no" {
		t.Fatalf("the after_merge check of an issue with no merge anywhere compares with %+v for %q and answers %+v, want nothing for not_merged, and no",
			check.ComparedWith, check.ComparedNothing, check.PassStands)
	}

	linked.mu.Lock()
	linked.pulls["acme/tools#10"] = "merged"
	linked.merged["acme/tools#10"] = linked.merged["acme/tools#9"]
	linked.mu.Unlock()
	both := issueOfProject(t, handler, afterMergeProject, "Work merged in both repositories", afterMergeAndDefaultChecks)
	linkPullRequests(t, handler, both, "https://github.com/acme/tools/pull/10")
	writeHeadOnBase(t, database, "acme/tools", 10, toolsHead, "merged", "", "main")
	linked.mu.Lock()
	linked.merged["acme/widgets#3"] = linkedMerge{title: both + ": the work", headRef: "legion/" + both, headSHA: widgetsHead,
		base: "main", mergeCommit: widgetsMerge, mergedAt: "2026-11-21T12:00:00Z"}
	linked.mu.Unlock()
	writeHeadOnBase(t, database, "acme/widgets", 3, widgetsHead, "merged", both, "main")
	atOwnMerge := recordAfterMerge(t, handler, both, "k4", "tester", "pass", widgetsMerge)
	beforeOwnMerge := recordAfterMerge(t, handler, both, "k4", "tester", "pass", widgetsEarly)
	toolsBefore := linked.compareReads("acme/tools")
	check := readAfterMerge(t, handler, both)["k4"]
	wantBases(t, "the issue merged in both repositories", check, branchBasis("main", widgetsMerge), toolsMain)
	if stands := check.result(t, atOwnMerge).CommitStands; stands.Answer != "at_basis" || stands.Basis == nil || *stands.Basis != branchBasis("main", widgetsMerge) {
		t.Fatalf("the pass at widgetsMerge stands %+v, want at_basis on the issue's own main at widgetsMerge", stands)
	}
	if stands := check.result(t, beforeOwnMerge).CommitStands; stands.Answer != "other_commit" || stands.Repo != "" {
		t.Fatalf("the pass at widgetsEarly, before the own merge, stands %+v, want other_commit of the issue's own repository", stands)
	}
	if asked := linked.compareReads("acme/tools") - toolsBefore; asked != 0 {
		t.Fatalf("the read of the issue's own results asked acme/tools %d compare reads, want none: an own result walks its own repository's bases alone", asked)
	}
}

// TestAMergeCommitDispatchHasNotStoredIsReadOnce: #70's row holds no merge commit. The first read
// refreshes the row from GitHub once, which stores the merge commit and the time GitHub gives,
// and names the merge; a second read asks GitHub nothing.
func TestAMergeCommitDispatchHasNotStoredIsReadOnce(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A merge with no stored commit", afterMergeChecks)
	mergedSeventy(t, rig, issue, "main", afterMergeM)
	wantBases(t, "the first read", rig.read(t, issue)["k5"], branchBasis("main", afterMergeM))
	if reads := rig.github.pullReadsOf(70); reads != 1 {
		t.Fatalf("the first read asked GitHub for #70 %d times, want once", reads)
	}
	wantBases(t, "the second read", rig.read(t, issue)["k5"], branchBasis("main", afterMergeM))
	if reads := rig.github.pullReadsOf(70); reads != 1 {
		t.Fatalf("after a second read GitHub was asked for #70 %d times, want once", reads)
	}
}

// TestAMergeThatCannotBeLearnedReadsNotKnown: #70's row holds no merge commit, and the refresh
// cannot give it one: GitHub's read fails, or its answer names none. The branch names no merge, a
// result at a commit main carries is not known for read_failed, and the check answers not known
// for not_placed, named by that result.
func TestAMergeThatCannotBeLearnedReadsNotKnown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer func(rig *afterMergeRig, issue string)
	}{
		{"GitHub's read fails", func(rig *afterMergeRig, _ string) { rig.github.setPull(70, nil, 502) }},
		{"GitHub names no merge commit", func(rig *afterMergeRig, issue string) {
			rig.github.setPull(70, afterMergePull(issue, 70, afterMergeH1, "legion/"+issue, "main", "", afterMergeT), 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			issue := rig.issue(t, "A merge Dispatch cannot learn", afterMergeChecks)
			rig.github.carry("main", afterMergeC1)
			writeHeadOnBase(t, rig.database, "acme/widgets", 70, afterMergeH1, "merged", issue, "main")
			row.answer(rig, issue)
			pass := rig.record(t, issue, "k5", "tester", "pass", afterMergeC1)
			k5 := rig.read(t, issue)["k5"]
			wantBases(t, row.name, k5, branchBasis("main", ""))
			if stands := k5.result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != "read_failed" {
				t.Fatalf("%s: the pass at a commit of main stands %+v, want unknown for read_failed", row.name, stands)
			}
			wantStands(t, row.name, k5.PassStands, "unknown", "not_placed", []string{pass}, afterMergeC1)
		})
	}
}

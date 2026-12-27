package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	writeKnownMergeOnBase(t, rig.database, "acme/widgets", 70, afterMergeH1, issue, base, merge)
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
	seedAfterMergeMain(t, rig.database, "acme/widgets", afterMergeC0, afterMergeC1)
	rig.github.hold(afterMergeM, afterMergeC1)

	early := rig.record(t, issue, "k5", "tester", "pass", afterMergeC0)
	earlyRead := rig.read(t, issue)["k5"]
	got := earlyRead.result(t, early).CommitStands
	if got.Answer != "other_commit" {
		t.Fatalf("the result before the merge stands at %+v, want other_commit", got)
	}
	wantStands(t, "a pass before the merge", earlyRead.PassStands, "no", "no_result", nil, "")

	later := rig.recordKeyless(t, issue, "k5", "tester", "pass", afterMergeC1)
	if err := delivery.RecordCommitPullCoverage(t.Context(), rig.database.Pool, "acme/widgets", afterMergeC1, "read", time.Now()); err != nil {
		t.Fatal(err)
	}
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
		rig.settle(t, issue)
		check := rig.read(t, issue)["k5"]
		wantBases(t, "the landing still supersedes the earlier direct merge", check, branchBasis("main", landing))
		if stands := check.result(t, early).CommitStands; stands.Answer != "other_commit" {
			t.Fatalf("the pass before the landing stands %+v, want other_commit", stands)
		}
		wantStands(t, "the pass at the landing still stands", check.PassStands, "yes", "", []string{later}, onMain)
	})
}

type issueMerge struct {
	number                      int
	head, headRef, base, commit string
	credited, unproven          bool
	mergedAfter                 time.Duration
}

func storeIssueMerge(t *testing.T, database *store.Store, repo, issue string, merged issueMerge) {
	t.Helper()
	mergedAt := mergedHeadsAt.Add(merged.mergedAfter)
	put := delivery.PullRequestHead{
		Repo: repo, Number: merged.number, HeadSHA: merged.head, HeadRef: merged.headRef, BaseRef: merged.base,
		State: "merged", MergedAt: &mergedAt, MergeCommitSHA: merged.commit,
		Title: "Merge into " + merged.base, URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, merged.number),
	}
	if merged.credited {
		put.IssueKey, put.AttributionSource, put.AttributionComplete = &issue, "title", true
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, put); err != nil {
		t.Fatalf("store the merge of #%d into %s: %v", merged.number, merged.base, err)
	}
	if !merged.unproven {
		return
	}
	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads
		set attribution_source = 'commit_message', attribution_whole_read_at = null
		where repo = $1 and number = $2`, repo, merged.number); err != nil {
		t.Fatalf("leave the credit of #%d unproven: %v", merged.number, err)
	}
}

const scopedBranchChecks = afterMergeChecks + "\n" +
	":::check{#k7 when=\"after_merge\" ci_repo=\"acme/widgets\"}\n" +
	"Production answers at the merged commit of acme/widgets.\n" +
	":::\n\n" +
	":::check{#k8 when=\"default_branch\" ci_repo=\"acme/widgets\"}\n" +
	"The trunk of acme/widgets answers at the merged commit.\n" +
	":::\n"

const (
	comparedWithNothing   = "compared with nothing"
	comparedWithMainAlone = "compared with main at no merge commit"
)

const (
	unprovenIntegration = "legion/ACME-0"
	unprovenOlderMerge  = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	unprovenOlderHead   = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	unprovenOnMain      = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	unprovenSideMerge   = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	unprovenSideHead    = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	unprovenLandingHead = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
	unprovenLanding     = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
)

func newerMainMerge(unproven bool) issueMerge {
	return issueMerge{70, afterMergeH1, "work/70", "main", afterMergeM, true, unproven, time.Hour}
}

func olderMainMerge(unproven bool) issueMerge {
	return issueMerge{69, unprovenOlderHead, "work/69", "main", unprovenOlderMerge, true, unproven, 0}
}

func integrationBranchMerge(unproven bool) issueMerge {
	return issueMerge{71, unprovenSideHead, "work/71", unprovenIntegration, unprovenSideMerge, true, unproven, 2 * time.Hour}
}

func integrationBranchLanding() issueMerge {
	return issueMerge{5, unprovenLandingHead, unprovenIntegration, "main", unprovenLanding, false, false, 3 * time.Hour}
}

type unprovenMergeRow struct {
	name                      string
	merges                    []issueMerge
	afterMerge, defaultBranch string
}

// restsOnAnUnprovenCredit is whether a check's answer in row rests on what an unproven credit
// holds: a result write refuses where that read fails, so such a row's passes are written before
// its merges reach the store.
func (row unprovenMergeRow) restsOnAnUnprovenCredit() bool {
	return slices.ContainsFunc([]string{row.afterMerge, row.defaultBranch}, func(want string) bool {
		return want == comparedWithNothing || want == comparedWithMainAlone
	})
}

// decidesWhetherMerged is whether an unproven credit among merges decides whether the issue merged
// at all, so that a result write's answer rests on what the credit holds and its failed read
// refuses the write.
func decidesWhetherMerged(merges []issueMerge) bool {
	return len(merges) > 0 && !slices.ContainsFunc(merges, func(merged issueMerge) bool { return !merged.unproven })
}

// stampUnproven stores, for each unproven credit of merges, the failed read again of a history
// writer, so a read names a writer's stored failure where it once named a failure of its own read.
func stampUnproven(t *testing.T, database *store.Store, repo string, merges []issueMerge, failure string) {
	t.Helper()
	at := time.Now().Truncate(time.Microsecond)
	for _, merged := range merges {
		if merged.unproven {
			stampStoredHead(t, database, repo, merged.number, "the history writer", failure, at)
		}
	}
}

func settleResultsFacts(t *testing.T, deps Deps, issue string) {
	t.Helper()
	if _, err := NewResultsFacts(deps).Settle(t.Context(), issue,
		delivery.SettlePolicy{FailedBy: t.Name(), Writer: "test"}, delivery.NewReadCap(0)); err != nil {
		t.Fatalf("settle the results facts of %s: %v", issue, err)
	}
}

// recordAskingNoCredit runs record, writes whose answers no unproven credit can change: while the
// issue's default branch is not stored no answer about a credit changes a check's answer, and once
// main is named a credit older than a proven merge cannot be the newest, so no write's settle may
// ask GitHub for a credit. asks counts the reads of the credits so far; the count is checked even
// where a refused write stops record.
func recordAskingNoCredit(t *testing.T, asks func() int, record func()) {
	t.Helper()
	before := asks()
	defer func() {
		if asked := asks() - before; asked != 0 {
			t.Errorf("the writes' settles asked GitHub for an unproven credit %d times, want none: no answer of the credit could change an answer", asked)
		}
	}()
	record()
}

func readUnprovenMergeRows(t *testing.T, rows []unprovenMergeRow) {
	t.Helper()
	const repo = "acme/widgets"
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rig := newAfterMergeRig(t)
			issue := rig.issue(t, "Two merges, one of them unproven", scopedBranchChecks)
			rig.github.carry("main", unprovenOlderMerge, afterMergeM, unprovenLanding, unprovenOnMain)
			rig.github.hold(unprovenOlderMerge, afterMergeM, unprovenOnMain)
			rig.github.hold(afterMergeM, unprovenOnMain)
			rig.github.hold(unprovenSideMerge, unprovenLandingHead)
			rig.github.hold(unprovenLanding, unprovenOnMain)
			passes := map[string]string{}
			recordPasses := func() {
				for _, id := range []string{"k5", "k6", "k7", "k8"} {
					passes[id] = rig.record(t, issue, id, "tester", "pass", unprovenOnMain)
				}
			}
			rests := row.restsOnAnUnprovenCredit()
			if rests {
				recordPasses()
			}
			for _, merged := range row.merges {
				storeIssueMerge(t, rig.database, repo, issue, merged)
				if merged.unproven {
					rig.github.setPull(merged.number, nil, http.StatusBadGateway)
				}
			}
			if rests {
				stampUnproven(t, rig.database, repo, row.merges, "GitHub answered 502")
				rig.settle(t, issue)
			} else {
				recordAskingNoCredit(t, func() int {
					asked := 0
					for _, merged := range row.merges {
						if merged.unproven {
							asked += rig.github.pullAsksOf(merged.number)
						}
					}
					return asked
				}, recordPasses)
			}
			read := rig.read(t, issue)
			wants := map[string]string{"k5": row.afterMerge, "k6": row.defaultBranch, "k7": row.afterMerge, "k8": row.defaultBranch}
			for _, id := range []string{"k5", "k6", "k7", "k8"} {
				t.Run(id, func(t *testing.T) {
					got, want, what := read[id], wants[id], row.name+": "+id
					switch want {
					case comparedWithNothing:
						if got.ComparedNothing != model.ReasonReadFailed || len(got.ComparedWith) != 0 || got.PassStands.Answer != model.PassStandsUnknown {
							t.Errorf("%s compares with %+v (compared_nothing %q) and its pass stands %+v; want it compared with nothing for %s and its pass unknown",
								what, got.ComparedWith, got.ComparedNothing, got.PassStands, model.ReasonReadFailed)
						}
					case comparedWithMainAlone:
						wantBases(t, what, got, branchBasis("main", ""))
						wantStands(t, what, got.PassStands, "unknown", "not_placed", []string{passes[id]}, unprovenOnMain)
					default:
						wantBases(t, what, got, branchBasis("main", want))
						wantStands(t, what, got.PassStands, "yes", "", []string{passes[id]}, unprovenOnMain)
					}
				})
			}
		})
	}
}

// TestAnUnprovenMergeIntoMainOlderThanTheProvenOneLeavesEveryBranchPassStanding: k5, an after_merge
// check, k6, a default_branch check, and k7 and k8, the same checks scoped by ci_repo to the issue's
// own repository, each hold a pass at a commit of main that holds every merge into main below. Each
// merge carries its merge commit and its time of merge, and each unproven one is credited to the
// issue by a commit trailer no whole read proved, whose read again GitHub answers 502. Where every
// merge is proven, or the unproven merge into main is older than the proven one, no answer about a
// credit can displace the proven merge as the newest, so every check compares with main at the
// proven merge and every pass stands. Control: the unproven gate before any selection (every check
// reads not known in each row that holds an unproven merge).
func TestAnUnprovenMergeIntoMainOlderThanTheProvenOneLeavesEveryBranchPassStanding(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"both merges proven", []issueMerge{olderMainMerge(false), newerMainMerge(false)}, afterMergeM, afterMergeM},
		{"an unproven merge older than the proven one", []issueMerge{olderMainMerge(true), newerMainMerge(false)}, afterMergeM, afterMergeM},
	})
}

// TestAnUnprovenMergeIntoMainThatCouldBeTheNewestLeavesABranchCheckNotKnown: k5, k6, k7 and k8 hold
// their passes, and the issue's merges carry their commits, times and credits, as in
// TestAnUnprovenMergeIntoMainOlderThanTheProvenOneLeavesEveryBranchPassStanding. Where the unproven
// merge is the newer, it could be the newest: k5 and k7 compare with nothing for read_failed, k6 and
// k8 with main at no merge commit, and every pass reads unknown. Where the unproven merge is the only
// one, whether the issue merged at all is not known, so every check compares with nothing for
// read_failed. Control: the unproven gate before any selection (every check reads not known in each
// row that holds an unproven merge).
func TestAnUnprovenMergeIntoMainThatCouldBeTheNewestLeavesABranchCheckNotKnown(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"an unproven merge newer than the proven one", []issueMerge{olderMainMerge(false), newerMainMerge(true)}, comparedWithNothing, comparedWithMainAlone},
		{"an unproven merge alone", []issueMerge{newerMainMerge(true)}, comparedWithNothing, comparedWithNothing},
	})
}

// TestAProvenMergeIntoAnIntegrationBranchThatLandedOnMainMovesEveryBranchCheckToTheLanding: k5, k6,
// k7 and k8 hold their passes, and the issue's merges carry their commits, times and credits, as in
// TestAnUnprovenMergeIntoMainOlderThanTheProvenOneLeavesEveryBranchPassStanding, and a proven merge
// into main sits beside a proven merge into an integration branch. Where that merge landed on main
// after the proven merge into main, every check compares with main at the landing.
func TestAProvenMergeIntoAnIntegrationBranchThatLandedOnMainMovesEveryBranchCheckToTheLanding(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"a proven merge into an integration branch that landed after the proven merge",
			[]issueMerge{newerMainMerge(false), integrationBranchMerge(false), integrationBranchLanding()}, unprovenLanding, unprovenLanding},
	})
}

// TestAnUnprovenMergeIntoAnIntegrationBranchLeavesABranchCheckNotKnownOnlyWhereItCouldBeTheNewest:
// k5, k6, k7 and k8 hold their passes, and the issue's merges carry their commits, times and
// credits, as in TestAnUnprovenMergeIntoMainOlderThanTheProvenOneLeavesEveryBranchPassStanding, and
// a proven merge into main sits beside an unproven merge into an integration branch. Where a landing
// of the integration branch onto main after the proven merge holds the unproven merge's commit, the
// unproven merge could be the newest: k5 and k7 compare with nothing for read_failed, k6 and k8 with
// main at no merge commit, and every pass reads unknown. k5 and k7 take the newest merge that
// reached main, so their passes stand where an unproven merge into an integration branch never
// landed; k6 and k8 follow the issue's newest merge, which that unproven merge could be, so they
// read unknown there. Control: the unproven gate before any selection (every check reads not known
// in each row that holds an unproven merge).
func TestAnUnprovenMergeIntoAnIntegrationBranchLeavesABranchCheckNotKnownOnlyWhereItCouldBeTheNewest(t *testing.T) {
	t.Parallel()
	readUnprovenMergeRows(t, []unprovenMergeRow{
		{"an unproven merge into an integration branch that landed after the proven merge",
			[]issueMerge{newerMainMerge(false), integrationBranchMerge(true), integrationBranchLanding()}, comparedWithNothing, comparedWithMainAlone},
		{"an unproven merge into an integration branch that never landed",
			[]issueMerge{newerMainMerge(false), integrationBranchMerge(true)}, afterMergeM, comparedWithMainAlone},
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
	if err := delivery.RecordRepositoryRefused(t.Context(), database.Pool, own, "Not Found", "repository_read"); err != nil {
		t.Fatal(err)
	}
	seedAfterMergeMain(t, database, linked, afterMergeM)
	pass := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeM)
	check := readAfterMerge(t, handler, issue)["k5"]
	wantBases(t, "the readable linked comparison", check,
		afterMergeBasis{Kind: "branch", Repo: linked, Branch: "main", MergeCommit: afterMergeM})
	wantStands(t, "the linked pass", check.PassStands, "yes", "", []string{pass}, afterMergeM)
}

// TestALinkedPassStandsWhereOnlyAnOwnMergeIsUnproven: an issue of acme/widgets links acme/tools#9,
// merged into acme/tools' main at toolsMerge, and k5, an after_merge check, and k6, a
// default_branch check, each hold a pass at toolsMerge. Each of the issue's own merges into main
// carries its merge commit and its time of merge, and the unproven one is credited by a commit
// trailer no whole read proved, whose read again GitHub answers 500. Where the unproven own merge is
// older than a proven one, both checks compare with main at the proven merge beside acme/tools'
// main at toolsMerge. Where the unproven own merge is the only one, it could be the own merge or
// there could be none: k5 names no own basis and k6 names main at no merge commit, and neither
// touches acme/tools' basis. Both passes stand in each row. Control: the unproven gate before any
// selection, or an uncertain own after_merge selection read as a failed store read, either of which
// drops acme/tools' basis, so the pass reads not known.
func TestALinkedPassStandsWhereOnlyAnOwnMergeIsUnproven(t *testing.T) {
	t.Parallel()
	const (
		own, linked = "acme/widgets", "acme/tools"
		olderMerge  = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		olderHead   = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		toolsMerge  = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		toolsHead   = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	)
	toolsMain := afterMergeBasis{Kind: "branch", Repo: linked, Branch: "main", MergeCommit: toolsMerge}
	for _, row := range []struct {
		name   string
		merges []issueMerge
		k5, k6 []afterMergeBasis
	}{
		{"an unproven own merge older than a proven one",
			[]issueMerge{{69, olderHead, "work/69", "main", olderMerge, true, true, 0}, newerMainMerge(false)},
			[]afterMergeBasis{branchBasis("main", afterMergeM), toolsMain}, []afterMergeBasis{branchBasis("main", afterMergeM), toolsMain}},
		{"an unproven own merge alone", []issueMerge{newerMainMerge(true)},
			[]afterMergeBasis{toolsMain}, []afterMergeBasis{branchBasis("main", ""), toolsMain}},
	} {
		t.Run(row.name, func(t *testing.T) {
			github := &linkedGitHub{
				held:     map[string][]string{linked: {toolsMerge, toolsHead}},
				pulls:    map[string]string{linked + "#9": "merged"},
				branches: map[string][]string{linked + ":main": {toolsMerge}},
				erroring: []string{own},
			}
			handler, database, deps := linkedRepositoriesGitHubWith(t, github, testServerOptions{})
			issue := issueInRepository(t, handler, "REL", own, "Work merged in its own repository and a linked one").Key
			uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", afterMergeChecks)
			linkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
			writeKnownMergeOnBase(t, database, linked, 9, toolsHead, "", "main", toolsMerge)
			// The fixture serves no branch ref, so no writer could read what acme/tools' main holds.
			seedAfterMergeMain(t, database, linked, toolsMerge)
			var passK5, passK6 string
			record := func() {
				passK5 = recordAfterMerge(t, handler, issue, "k5", "tester", "pass", toolsMerge)
				passK6 = recordAfterMerge(t, handler, issue, "k6", "tester", "pass", toolsMerge)
			}
			decides := decidesWhetherMerged(row.merges)
			if decides {
				record()
			}
			for _, merged := range row.merges {
				storeIssueMerge(t, database, own, issue, merged)
			}
			if decides {
				stampUnproven(t, database, own, row.merges, "GitHub answered 500")
				settleResultsFacts(t, deps, issue)
			} else {
				recordAskingNoCredit(t, func() int { asked, _ := github.counts(own); return asked }, record)
			}
			read := readAfterMerge(t, handler, issue)
			wantBases(t, row.name+": k5", read["k5"], row.k5...)
			wantStands(t, row.name+": k5", read["k5"].PassStands, "yes", "", []string{passK5}, toolsMerge)
			wantBases(t, row.name+": k6", read["k6"], row.k6...)
			wantStands(t, row.name+": k6", read["k6"].PassStands, "yes", "", []string{passK6}, toolsMerge)
		})
	}
}

type linkedScopedRow struct {
	name   string
	merges []issueMerge
	hidden bool
	answer string
}

func readLinkedScopedRows(t *testing.T, rows []linkedScopedRow) {
	t.Helper()
	const (
		own, linked = "acme/widgets", "acme/tools"
		toolsOnMain = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
		scopedCheck = ":::check{#d1 when=\"default_branch\" ci_repo=\"acme/tools\"}\nThe trunk of acme/tools answers.\n:::\n"
	)
	toolsMain := afterMergeBasis{Kind: "branch", Repo: linked, Branch: "main"}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			github := &linkedGitHub{
				held:     map[string][]string{linked: {toolsOnMain}},
				pulls:    map[string]string{linked + "#9": "open"},
				branches: map[string][]string{linked + ":main": {toolsOnMain}},
				erroring: []string{own},
			}
			if row.hidden {
				github.hidden = []string{linked}
			}
			handler, database, deps := linkedRepositoriesGitHubWith(t, github, testServerOptions{})
			issue := issueInRepository(t, handler, "REL", own, "Work checked on a linked repository's trunk").Key
			uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", scopedCheck)
			linkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
			if !row.hidden {
				// The fixture serves no branch ref, so no writer could read what acme/tools' main holds.
				seedAfterMergeMain(t, database, linked, toolsOnMain)
			}
			var pass string
			decides := decidesWhetherMerged(row.merges)
			if decides {
				pass = recordAfterMerge(t, handler, issue, "d1", "tester", "pass", toolsOnMain)
			}
			for _, merged := range row.merges {
				storeIssueMerge(t, database, own, issue, merged)
			}
			if decides {
				stampUnproven(t, database, own, row.merges, "GitHub answered 500")
				settleResultsFacts(t, deps, issue)
			} else {
				pass = recordAfterMerge(t, handler, issue, "d1", "tester", "pass", toolsOnMain)
			}
			d1 := readAfterMerge(t, handler, issue)["d1"]
			switch row.answer {
			case model.PassStandsYes:
				wantBases(t, row.name, d1, toolsMain)
				wantStands(t, row.name, d1.PassStands, "yes", "", []string{pass}, toolsOnMain)
			case model.PassStandsNo:
				wantBases(t, row.name, d1, toolsMain)
				wantStands(t, row.name, d1.PassStands, "no", "no_result", nil, "")
			default:
				if d1.ComparedNothing != row.answer || len(d1.ComparedWith) != 0 || d1.PassStands.Answer != model.PassStandsUnknown {
					t.Fatalf("%s: d1 compares with %+v (compared_nothing %q) and its pass stands %+v; want it compared with nothing for %s and its pass unknown",
						row.name, d1.ComparedWith, d1.ComparedNothing, d1.PassStands, row.answer)
				}
			}
		})
	}
}

// TestALinkedScopedCheckCountsTheLinkedDefaultBranchOnlyUntilTheIssueMerges: d1, a default_branch
// check scoped by ci_repo to acme/tools, a repository the issue links an open pull request in, holds
// a pass at a commit of acme/tools' main, where nothing of the issue merged. With no merge of the
// issue anywhere, any commit of that main counts and the pass stands; once the issue merged in its
// own repository acme/widgets, no commit of acme/tools' main counts and d1 reads no.
func TestALinkedScopedCheckCountsTheLinkedDefaultBranchOnlyUntilTheIssueMerges(t *testing.T) {
	t.Parallel()
	readLinkedScopedRows(t, []linkedScopedRow{
		{"no own merge", nil, false, model.PassStandsYes},
		{"a proven own merge", []issueMerge{newerMainMerge(false)}, false, model.PassStandsNo},
	})
}

// TestALinkedScopedCheckReadsAnUnprovenOwnMergeOnlyWhereItDecidesWhetherTheIssueMerged: d1 holds its
// pass as in TestALinkedScopedCheckCountsTheLinkedDefaultBranchOnlyUntilTheIssueMerges. An unproven
// own merge, credited by a commit trailer no whole read proved, whose read again GitHub answers 500,
// changes neither of that test's answers where it is older than a proven one, so d1 reads no; alone,
// it decides whether the issue merged at all, so d1 compares with nothing for read_failed and its
// pass reads unknown. Where acme/tools' default branch cannot be read, d1 compares with nothing for
// repository_unreadable whatever an unproven own merge older than a proven one. Control: the
// unproven gate before any selection (each row with an unproven merge compares with nothing for
// read_failed).
func TestALinkedScopedCheckReadsAnUnprovenOwnMergeOnlyWhereItDecidesWhetherTheIssueMerged(t *testing.T) {
	t.Parallel()
	const (
		olderMerge = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		olderHead  = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	)
	readLinkedScopedRows(t, []linkedScopedRow{
		{"an unproven own merge older than a proven one",
			[]issueMerge{{69, olderHead, "work/69", "main", olderMerge, true, true, 0}, newerMainMerge(false)}, false, model.PassStandsNo},
		{"an unproven own merge alone", []issueMerge{newerMainMerge(true)}, false, model.ReasonReadFailed},
		{"an unproven own merge older than a proven one, the linked default branch unread",
			[]issueMerge{{69, olderHead, "work/69", "main", olderMerge, true, true, 0}, newerMainMerge(false)}, true, model.ReasonRepositoryUnreadable},
	})
}

func TestAnAfterMergeCheckCannotRuleOutAMergeWithoutTheLinkedDefaultBranch(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	handler, database := linkedRepositoriesGitHub(t, &linkedGitHub{hidden: []string{linked}})
	issue := issueInRepository(t, handler, "REL", own, "Linked work with no readable default branch").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", afterMergeChecks)
	linkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
	writeKnownMergeOnBase(t, database, linked, 9, afterMergeH1, "", "slice/one", afterMergeM)
	if err := delivery.RecordRepositoryRefused(t.Context(), database.Pool, linked, "Not Found", "repository_read"); err != nil {
		t.Fatal(err)
	}

	comparedNothing(t, readResults(t, handler, issue), "k5", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
}

// TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge checks results from before and
// after a merge, conflicting results at the same commit, and a default-branch check with no merge.
func TestAnAfterMergeResultCountsOnlyAtACommitThatHoldsTheMerge(t *testing.T) {
	t.Parallel()
	rig := newAfterMergeRig(t)
	issue := rig.issue(t, "A merged change", afterMergeChecks)
	rig.github.carry("main", afterMergeC0, afterMergeM, afterMergeC1, afterMergeC2)
	rig.github.hold(afterMergeM, afterMergeC1, afterMergeC2)
	mergedSeventy(t, rig, issue, "main", afterMergeM)
	rig.settle(t, issue)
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

// TestAnIntegrationBranchReachesTheDefaultBranchThroughItsLanding checks that neither check
// counts the side branch itself and both can count its landing on main.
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
	rig.settle(t, issue)
	before := rig.read(t, issue)
	if check := before["k5"]; check.ComparedNothing != "not_merged" || len(check.ComparedWith) != 0 {
		t.Fatalf("side-only after_merge: compared_with=%+v, compared_nothing=%q", check.ComparedWith, check.ComparedNothing)
	}
	wantBases(t, "default_branch before #5 merges", before["k6"], branchBasis("main", ""))

	mergedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequestHead(context.Background(), rig.database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 5, HeadSHA: f5, HeadRef: integration, BaseRef: "main", State: "merged",
		Title: "Land the integration branch", URL: "https://github.com/acme/widgets/pull/5", MergedAt: &mergedAt, MergeCommitSHA: m2,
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
		rig.settle(t, issue)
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
		rig.settle(t, issue)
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
	if err := delivery.RecordDefaultBranch(t.Context(), rig.database.Pool, repo, "main", start, "pull_request"); err != nil {
		t.Fatal(err)
	}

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
	writeKnownMergeOnBase(t, database, "acme/tools", 9, toolsHead, "", "main", toolsMerge)
	seedAfterMergeMain(t, database, "acme/widgets", widgetsEarly, widgetsMerge)
	seedAfterMergeMain(t, database, "acme/tools", toolsEarly, toolsMerge, toolsLate)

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
	writeKnownMergeOnBase(t, database, "acme/tools", 10, toolsHead, "", "main", toolsMerge)
	linked.mu.Lock()
	linked.merged["acme/widgets#3"] = linkedMerge{title: both + ": the work", headRef: "legion/" + both, headSHA: widgetsHead,
		base: "main", mergeCommit: widgetsMerge, mergedAt: "2026-11-21T12:00:00Z"}
	linked.mu.Unlock()
	writeKnownMergeOnBase(t, database, "acme/widgets", 3, widgetsHead, both, "main", widgetsMerge)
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

// TestAMergeThatCannotBeLearnedReadsNotKnown distinguishes a writer's failed read from
// a successful pull request read that names no merge commit.
func TestAMergeThatCannotBeLearnedReadsNotKnown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, reason string
		answer       func(rig *afterMergeRig, issue string)
	}{
		{"GitHub's read fails", "read_failed", func(rig *afterMergeRig, _ string) { rig.github.setPull(70, nil, http.StatusBadGateway) }},
		{"GitHub names no merge commit", "not_recorded", func(rig *afterMergeRig, issue string) {
			rig.github.setPull(70, afterMergePull(issue, 70, afterMergeH1, "legion/"+issue, "main", "", afterMergeT), 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAfterMergeRig(t)
			issue := rig.issue(t, "A merge Dispatch cannot learn", afterMergeChecks)
			seedAfterMergeMain(t, rig.database, "acme/widgets", afterMergeC1)
			pass := rig.record(t, issue, "k5", "tester", "pass", afterMergeC1)
			writeHeadOnBase(t, rig.database, "acme/widgets", 70, afterMergeH1, "merged", issue, "main")
			row.answer(rig, issue)
			rig.settle(t, issue)
			k5 := rig.read(t, issue)["k5"]
			wantBases(t, row.name, k5, branchBasis("main", ""))
			if stands := k5.result(t, pass).CommitStands; stands.Answer != "unknown" || stands.Reason != row.reason {
				t.Fatalf("%s: the pass at a commit of main stands %+v, want unknown for %s", row.name, stands, row.reason)
			}
			wantStands(t, row.name, k5.PassStands, "unknown", "not_placed", []string{pass}, afterMergeC1)
		})
	}
}

func TestAnUncertainOwnMergeStillRulesOutAFailureKnownOffTheDefaultBranch(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/tools"
	const linkedMerge = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
	const linkedHead = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	for _, onMain := range []bool{false, true} {
		t.Run(fmt.Sprintf("own-failure-on-main=%t", onMain), func(t *testing.T) {
			branches := map[string][]string{linked + ":main": {linkedMerge}}
			if onMain {
				branches[own+":main"] = []string{afterMergeC1}
			}
			handler, database, deps := linkedRepositoriesGitHubWith(t, &linkedGitHub{
				held:     map[string][]string{own: {afterMergeC1}, linked: {linkedMerge, linkedHead}},
				pulls:    map[string]string{linked + "#9": "merged"},
				branches: branches,
				erroring: []string{own},
			}, testServerOptions{})
			issue := issueInRepository(t, handler, "RELEV", own, "A known off-main failure cannot hold a linked pass").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k5", `when="after_merge"`))
			linkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
			writeKnownMergeOnBase(t, database, linked, 9, linkedHead, "", "main", linkedMerge)
			// The fixture serves no branch ref, so no writer could read what either main holds.
			seedAfterMergeMain(t, database, linked, linkedMerge)
			writeResultsDefaultBranch(t, database, own, "main")
			if onMain {
				writeResultsBranchMembership(t, database, own, "main", afterMergeM, []string{afterMergeC1}, nil)
			} else {
				writeResultsBranchMembership(t, database, own, "main", afterMergeM, nil, []string{afterMergeC1})
			}
			// Each answer's basis rests on what the unproven own credit holds, so the results are
			// written before the merge reaches the store.
			pass := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", linkedMerge)
			fail := recordAfterMerge(t, handler, issue, "k5", "tester", "fail", afterMergeC1)
			storeIssueMerge(t, database, own, issue, newerMainMerge(true))
			stampUnproven(t, database, own, []issueMerge{newerMainMerge(true)}, "GitHub answered 500")
			settleResultsFacts(t, deps, issue)
			read := readAfterMerge(t, handler, issue)["k5"]
			want := "yes"
			standing := "other_commit"
			if onMain {
				want, standing = "unknown", "unknown"
			}
			if read.PassStands.Answer != want {
				t.Errorf("k5 stands %+v, want %s", read.PassStands, want)
			}
			if !onMain && !slices.Equal(read.PassStands.Results, []string{pass}) {
				t.Errorf("k5 names results %v, want the proven linked pass %s", read.PassStands.Results, pass)
			}
			if result := read.result(t, fail); result.CommitStands.Answer != standing {
				t.Errorf("own failure stands %+v, want %s", result.CommitStands, standing)
			}
		})
	}
}

func TestAFailedDiscoveryKeepsAnOffMainResultUnknownBesideALinkedPass(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "OFFDISC", nil)
		rig.upload(t, parityBeforeMergeCheck+"\n"+ciCheckBlock("k5", `when="after_merge"`))
		rig.stack.github.linksTo(parityLinked{
			held:     []string{linkedUnheadedCommit},
			states:   map[int]string{7: "merged"},
			branches: map[string][]string{"main": {linkedUnheadedCommit}},
		})
		linkPullRequests(t, rig.stack.rig.handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
		writeKnownMergeOnBase(t, rig.stack.rig.database, parityLinkedRepo, 7, headCommit, "", "main", linkedUnheadedCommit)
		storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue, newerMainMerge(true))
		// The fixture serves no branch ref, so no writer could read what acme/tools' main holds.
		seedAfterMergeMain(t, rig.stack.rig.database, parityLinkedRepo, linkedUnheadedCommit)
		rig.recordOfLinked(t, "the linked pass", "k5", linkedUnheadedCommit)
		rig.record(t, "the off-main failure", "k5", "fail", unheadedCommit)
		discovery := pullsKey(parityRepo, secondUnheadedCommit)
		rig.github.answer(discovery, discoveryBadGateway)
		before := rig.github.snapshot()
		rig.record(t, "the discovery result", "k1", "pass", secondUnheadedCommit)
		if got := rig.github.since(before)[discovery]; got != pageAttempts {
			t.Errorf("the result writer attempted %d reads of %s, want %d", got, discovery, pageAttempts)
		}
		// The failure is known off main, so only the failed discovery in its repository keeps it
		// unknown: without that guard the read would rule it out.
		const mainTip = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
		writeResultsBranchMembership(t, rig.stack.rig.database, parityRepo, "main", mainTip, nil, []string{unheadedCommit})
		if stored, _, err := delivery.StoredOnBranch(t.Context(), rig.stack.rig.database.Pool, parityRepo, "main", unheadedCommit); err != nil || stored != delivery.OnBranchNo {
			t.Fatalf("main of %s holds %.7s: %v (%v), want a stored no at its tip %.7s", parityRepo, unheadedCommit, stored, err, mainTip)
		}
		rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)

		read, asked := rig.read(t, caller, "the branch read beside a failed discovery in its repository")
		wantAsked(t, asked, discovery, 0)
		rig.wantStands(t, read, "k5", "the off-main failure", notKnownResult)
		rig.wantStands(t, read, "k1", "the discovery result", notKnownResult)
		check := checkOf(t, read, "k5")
		if check.PassStands.Answer != model.PassStandsUnknown || check.PassStands.Reason != model.PassStandsReasonNotPlaced {
			t.Errorf("k5 stands %+v, want unknown for not_placed despite its older linked pass", check.PassStands)
		}
		linked := resultRead(t, read, "k5", rig.ids["the linked pass"])
		if linked.CommitStands == nil || linked.CommitStands.Answer != model.CommitAtBasis {
			t.Errorf("the linked pass stands %+v, want at_basis in the repository whose discovery succeeded", linked.CommitStands)
		}
	})
	t.Run("uncertain attribution keeps own and linked failed-discovery placement", func(t *testing.T) {
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiagnosticsRig(t, appKey, "UNCDISC", nil)
			rig.upload(t, parityBeforeMergeCheck+"\n"+parityDefaultBranchCheck+"\n"+
				ciCheckBlock("d2", `when="default_branch" ci_repo="`+parityLinkedRepo+`"`)+"\n"+
				ciCheckBlock("d3", `when="default_branch" ci_repo="`+parityRepo+`"`))
			rig.linksTools(t)
			storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue, newerMainMerge(true))
			rig.recordOfLinked(t, "the linked discovery result", "k1", linkedUnheadedCommit)
			rig.record(t, "the own discovery result", "k1", "pass", secondUnheadedCommit)
			rig.recordOfLinked(t, "the unscoped linked branch result", "d1", linkedUnheadedCommit)
			rig.recordOfLinked(t, "the scoped linked branch result", "d2", linkedUnheadedCommit)
			rig.record(t, "the scoped own off-main result", "d3", "fail", unheadedCommit)
			rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "diverged" })
			rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
			const failure = "GitHub answered 502"
			own := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: secondUnheadedCommit}
			linked := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityLinkedRepo, Commit: linkedUnheadedCommit}
			writers := map[delivery.MissingFact]string{own: "the own result write", linked: "the linked result write"}
			awaitBackgroundWrites(t, rig.served)
			pool := rig.stack.rig.database.Pool
			for fact, writer := range writers {
				if _, err := pool.Exec(t.Context(), `delete from commit_pull_coverage where repo = lower($1) and sha = $2`,
					fact.Repo, fact.Commit); err != nil {
					t.Fatalf("forget the read the record made of %s: %v", fact, err)
				}
				if err := delivery.StoreUnread(t.Context(), pool, fact, delivery.UnreadReadFailed, writer, errors.New(failure)); err != nil {
					t.Fatalf("store %s unread: %v", fact, err)
				}
				coverage, err := delivery.StoredCommitPullCoverage(t.Context(), pool, fact.Repo, []string{fact.Commit})
				if covered := coverage[fact.Commit]; err != nil || covered.Read || covered.Unread.By != writer || covered.Unread.Cause != failure {
					t.Fatalf("setup: %s is stored %+v (%v), want it unread by %s for %q", fact, covered, err, writer, failure)
				}
			}

			read, logID, lines := rig.readLogged(t, caller, "uncertain attribution beside own and linked discovery failures")
			rig.wantStands(t, read, "d1", "the unscoped linked branch result", notKnownResult+" of "+parityLinkedRepo)
			rig.wantStands(t, read, "d2", "the scoped linked branch result", notKnownResult+" of "+parityLinkedRepo)
			rig.wantStands(t, read, "d3", "the scoped own off-main result", notKnownResult)
			for _, id := range []string{"d1", "d2", "d3"} {
				check := checkOf(t, read, id)
				if len(check.ComparedWith) != 0 || len(check.PassStands.Subjects) != 0 ||
					check.ComparedNothing != model.ReasonReadFailed || check.PassStands.Answer != model.PassStandsUnknown {
					t.Errorf("%s adds a basis or subject, or loses uncertainty: %+v", id, check)
				}
			}
			wantCauseOnceFor(t, lines, logID, causeWant{dependencyCommitPulls, map[string]any{
				"repo": parityRepo, "commit": secondUnheadedCommit, "earlier_log_id": writers[own], "earlier_error": failure,
			}, "stored the fact unread"}, "k1", "d1", "d3")
			wantCauseOnceFor(t, lines, logID, causeWant{dependencyCommitPulls, map[string]any{
				"repo": parityLinkedRepo, "commit": linkedUnheadedCommit, "earlier_log_id": writers[linked], "earlier_error": failure,
			}, "stored the fact unread"}, "k1", "d1", "d2")
		})
	})
}

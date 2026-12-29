// The readers of a parent's pull request that the red team's findings 3 and 9 and Pass 4 name
// (planB.md, Task 1 step 2).
package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// pipelineHoldBound is how long a held GitHub read waits for the other read of one results read
// before the test names the order it saw.
const pipelineHoldBound = 5 * time.Second

func parityParentPullAt(number int, head, headRef string) string {
	return fmt.Sprintf(`[{"number":%d,"title":"Fix the popup","body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":"2026-12-10T05:13:17Z",
		"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q,"id":4242}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
		number, parityParentRepo, number, headRef, head, parityRepo, parityParentRepo)
}

// TestAReadOnlyReadLaysAParentRowAtTheForksCommit is red-team finding 3: a read-only caller that
// learns an installed parent's pull request at the fork's commit lays it where a later read of the
// commit's stored heads in the same request finds it, as the writer finds the row it stored: two
// passes at the fork's commit read GitHub's pull requests of the commit once, in both readers, and
// stand alike.
func TestAReadOnlyReadLaysAParentRowAtTheForksCommit(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, fixtureAppPEM(t))
	issue := pair.issue(t, "RLA", parityBeforeMergeCheck+"\n"+strings.ReplaceAll(parityBeforeMergeCheck, "#k1", "#k2"))
	pair.record(t, issue, "k1", headCommit)
	pair.record(t, issue, "k2", headCommit)
	pair.github.installsOnParent()
	pair.github.namesParentPulls(headCommit, parityParentPull(22415, headCommit, issue))
	read := pair.read(t, issue, "the read that learns the parent's pull request")
	read.calls(t, parityPulls, 1)
	for _, check := range []string{"k1", "k2"} {
		if answer := checkOf(t, read.writer, check).PassStands.Answer; answer != model.PassStandsYes {
			t.Errorf("%s's pass_stands answer = %q, want %q", check, answer, model.PassStandsYes)
		}
	}
}

// TestAReadOnlyCallerThatLearnsAParentPullRequestKeepsAForkBranchRuleOff is the Pass 4 finding: a
// read-only caller that learns the parent's pull request in the same request, under a check with
// branches="fix", answers as the writer does: the check does not apply at the fork head, whose
// branch is the fork's (in_repo false by the head repository the caller laid). Control: the same
// request with the row stored first.
func TestAReadOnlyCallerThatLearnsAParentPullRequestKeepsAForkBranchRuleOff(t *testing.T) {
	t.Parallel()
	const headRef = "RLB-1-fix"
	const branchCheck = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\"" + headRef + "\"}\nThe server records a result against a check.\n:::\n"
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored first %v", stored), func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, fixtureAppPEM(t))
			issue := pair.issue(t, "RLB", branchCheck)
			pair.record(t, issue, "k1", headCommit)
			pair.github.installsOnParent()
			if issue != "RLB-1" {
				t.Fatalf("the issue is %s, want RLB-1, the key its head branch names", issue)
			}
			pair.github.namesParentPulls(headCommit, parityParentPullAt(22415, headCommit, headRef))
			if stored {
				learned := pair.clock.now().Add(-time.Hour)
				pair.each(func(stack *parityStack) {
					storeParityParentHead(t, stack.rig.database, 22415, headCommit, issue, learned, parityRepo, 4242)
					if _, err := stack.rig.database.Pool.Exec(context.Background(),
						`update pull_request_heads set head_ref = $2, read_via = null where repo = $1 and number = 22415`, parityParentRepo, headRef); err != nil {
						t.Fatalf("put (%s, 22415) on branch %s: %v", parityParentRepo, headRef, err)
					}
				})
			}
			read := pair.read(t, issue, "the read under a branch rule")
			stands := checkOf(t, read.writer, "k1").PassStands
			if stands.Answer != model.PassStandsNo || stands.Reason != model.ReasonNoPullRequestOnBranches {
				t.Errorf("k1 reads %q for %q, want no for %s: a fork's branch fix is no branch of the parent", stands.Answer, stands.Reason, model.ReasonNoPullRequestOnBranches)
			}
		})
	}
}

// TestCoveredRepositoriesListAParentRowsFork is red-team finding 9: the covered repositories list
// the head repository of a parent's row, whose CI record PR B reads. Control: before the row names
// its head repository, the fork is not listed.
func TestCoveredRepositoriesListAParentRowsFork(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, "")
	writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", "")
	listed := func() []string {
		t.Helper()
		repos, err := rig.served.coveredRepositories(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, len(repos))
		for index, repo := range repos {
			names[index] = repo.Repo
		}
		return names
	}
	if names := listed(); slices.Contains(names, matrixFork) || !slices.Contains(names, matrixParent) {
		t.Fatalf("control: the covered repositories are %v, want %s and not %s", names, matrixParent, matrixFork)
	}
	rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
	if names := listed(); !slices.Contains(names, matrixFork) {
		t.Fatalf("the covered repositories are %v, want the parent row's fork %s among them", names, matrixFork)
	}
}

// TestAForkCommitsCIWriteOwesTheParentPullRequestsIssue: a CI fact of the fork at the head of an
// installed parent's pull request (head_repo the fork, no read_via) owes the issue that holds it.
// Control: a fact of a third repository at the same commit owes nothing.
func TestAForkCommitsCIWriteOwesTheParentPullRequestsIssue(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", rig.issue)
	rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
	rig.exec(t, `delete from check_states_owed`)
	rig.ci.webhook(matrixThird, eachHeadH1, checkStatesJob, 903, "completed", "success", ciRunCompletedAt)
	if marks := marksOf(t, rig.database, rig.issue); marks != 0 {
		t.Fatalf("control: a CI fact of %s at the parent's head owes %d marks of %s, want none", matrixThird, marks, rig.issue)
	}
	rig.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 902, "completed", "success", ciRunCompletedAt)
	if marks := marksOf(t, rig.database, rig.issue); marks == 0 {
		t.Fatalf("a CI fact of the fork at the parent's head owes no mark of %s, want it owed", rig.issue)
	}
}

// TestAParentPullRequestReadThroughEitherRepositoryFirstStands: one results read prefetches the
// commit pulls of the fork's commit twice, once as the fork's (k1's pass names no commit repository,
// so the issue's own, the fork) and once as the parent's (k2's pass names the parent, as the release
// before recorded it), and GitHub answers the two reads in either order: the read-through via the
// fork and the read-through via the parent both key the parent's pull request under the parent, the
// second store meets the first's row (Table A row A12a), and both passes stand at the parent's pull
// request in both readers. The writer's store holds one row, (parent, 22415), whose head is the fork
// (id 4242), credited to the issue; nothing under the fork.
func TestAParentPullRequestReadThroughEitherRepositoryFirstStands(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	atParent := fmt.Sprintf("pull request 22415 at %.7s of %s", headCommit, parityParentRepo)
	for _, first := range []string{parityRepo, parityParentRepo} {
		second := parityParentRepo
		if first == parityParentRepo {
			second = parityRepo
		}
		t.Run(first+" answered last", func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, appKey)
			issue := pair.issue(t, "RPF", parityBeforeMergeCheck+"\n"+strings.ReplaceAll(parityBeforeMergeCheck, "#k1", "#k2"))
			pair.record(t, issue, "k1", headCommit)
			pair.record(t, issue, "k2", headCommit)
			pair.each(func(stack *parityStack) {
				seedExec(t, stack.rig.database, "record the fork's GitHub repository ID", `
					insert into project_repository_ids (project, repo, repository_id)
					select project_key, lower($2), 4242 from issues where key = $1
					on conflict (project, repo) do update set repository_id = excluded.repository_id`, issue, parityRepo)
				if _, err := stack.rig.database.Pool.Exec(context.Background(),
					`update check_results set commit_repo = $1 where id = $2::uuid`, parityParentRepo, stack.ids[1]); err != nil {
					t.Fatalf("name the parent as k2's commit repository on %s's stack: %v", stack.who, err)
				}
				secondDone := make(chan struct{})
				stack.github.mu.Lock()
				stack.github.parentInstalled, stack.github.parentReadable = true, true
				stack.github.pullsHold = map[string]func(context.Context){first: func(ctx context.Context) {
					select {
					case <-secondDone:
					case <-ctx.Done():
					case <-time.After(pipelineHoldBound):
						t.Errorf("%s's stack: the read asked %s's commit pulls only after %s's, or never", stack.who, second, first)
					}
				}}
				stack.github.pullsDone = map[string]func(){second: sync.OnceFunc(func() { close(secondDone) })}
				stack.github.mu.Unlock()
			})
			pair.github.namesParentPulls(headCommit, parityParentPullAt(22415, headCommit, issue+"-fix"))
			read := pair.read(t, issue, "the read that prefetches both repositories, "+first+" answered last")
			read.calls(t, parityPulls, 2)
			for index, check := range []string{"k1", "k2"} {
				standsAtBasis(t, read.writer, check, pair.writer.ids[index], atParent)
				if answer := checkOf(t, read.writer, check).PassStands.Answer; answer != model.PassStandsYes {
					t.Errorf("%s's pass_stands answer = %q, want %q", check, answer, model.PassStandsYes)
				}
			}
			var rows []string
			if err := pair.writer.rig.database.Pool.QueryRow(context.Background(), `
				select coalesce(array_agg(repo || '#' || number || ' head ' || coalesce(head_repo, '-') || ' id ' || coalesce(head_repo_id, 0) ||
					' read_via ' || coalesce(read_via, '-') || ' issue ' || coalesce(issue_key, '-') order by repo), '{}')
				from pull_request_heads where number = 22415`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			want := []string{fmt.Sprintf("%s#22415 head %s id 4242 read_via - issue %s", parityParentRepo, parityRepo, issue)}
			if !slices.Equal(rows, want) {
				t.Errorf("the writer stored %q, want %q", rows, want)
			}
		})
	}
}

// TestAForeignRepositorysPassAtTheGatesCommitIsNoEvidence: the gate reads the merge bot's claimed
// pull request, a parent's #70 whose head is the fork's commit. A pass recorded at that commit of a
// third repository, neither the pull request's nor its head's, is that repository's own and is no
// evidence of this head, whether or not the issue resolves to a repository of its own: the gate
// scopes its evidence to the head group it was asked about, as the results route does (POLL's
// acceptance of 2a27f732, HIGH 3).
//
// Mutant: the gate's named basis names no repository, so any result at the commit stands
// (M-GateEvidence).
func TestAForeignRepositorysPassAtTheGatesCommitIsNoEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		issueRepo string
	}{
		{"the issue resolves to the fork", matrixFork},
		{"the issue resolves to no repository", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newParentMatrixRig(t, checkStatesBlock("k1", ciCheckOrdinary, "The server answers."))
			r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
			if tc.issueRepo == "" {
				r.exec(t, `update projects set default_repo = null where key = $1`, ciJobProject)
			}
			storedResult(t, r.checkStatesRig, "k1", "tester", "pass", eachHeadH1, matrixThird)
			r.settle(t)
			failing := func(stage string, want bool) {
				t.Helper()
				got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
				if err != nil || !got.Read || slices.Contains(got.Failing, "k1") != want {
					t.Errorf("%s: the gate answered %+v, %v; want read with k1 failing %v", stage, got, err, want)
				}
			}
			failing("a pass of a third repository at the head's commit", true)
			storedResult(t, r.checkStatesRig, "k1", "tester", "pass", eachHeadH1, matrixParent)
			r.settle(t)
			failing("control: the same pass recorded as the parent's", false)
		})
	}
}

// TestAFailedIssueRepositoryReadLeavesTheGatesEvidenceUnread: where the gate cannot tell whose a
// result at its commit is, because the read of the issue's own repository fails, or because the
// read of the issue's heads that names the gate's head fails, the check reads unknown for
// read_failed: the results are unread, the check fails, and the merge bot may not waive it as a
// branchless check with no result (NoBranchNoResult). The gate never takes the result as the pull
// request's own, nor as no result (POLL's acceptance of f51234ea, HIGH 2). The control, read
// before each fault, is the parent's own pass standing.
//
// Mutants: an unplaced result reads as no result (M-UnreadIsAbsence); a failed read of the heads
// falls back to a basis that names no repository (M-HeadsFallback).
func TestAFailedIssueRepositoryReadLeavesTheGatesEvidenceUnread(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"the issue's repository", "the issue's heads"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			r := newParentMatrixRig(t, checkStatesBlock("k1", ciCheckOrdinary, "The server answers."))
			r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
			storedResult(t, r.checkStatesRig, "k1", "tester", "pass", eachHeadH1, matrixParent)
			r.settle(t)
			if got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70); err != nil || !got.Read || slices.Contains(got.Failing, "k1") {
				t.Fatalf("control: the gate answered %+v, %v; want the parent's own pass to stand", got, err)
			}
			switch fault {
			case "the issue's repository":
				// A parent loop is a chain the repository walk cannot finish (refs.IssueRepository
				// answers an error), so the read of the issue's repository fails.
				r.exec(t, `update issues set parent_key = key where key = $1`, r.issue)
			default:
				var once sync.Once
				r.gate.s.namedBasisHeadsFault = func() error {
					failed := false
					once.Do(func() { failed = true })
					if failed {
						return errors.New("the read of the issue's heads failed once")
					}
					return nil
				}
			}
			got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
			if err != nil || got.Read || !slices.Contains(got.Failing, "k1") || slices.Contains(got.NoBranchNoResult, "k1") {
				t.Errorf("with %s unread the gate answered %+v, %v; want unread results with k1 failing and not waivable", fault, got, err)
			}
		})
	}
}

// TestAParentScopedCheckAtAParentsHeadTakesOnlyTheParentsCIWhereTheIssueNamesNoRepository: where
// the issue resolves to no repository, a result that names either repository of a parent's pull
// request stands at its head (the control: an unscoped pass recorded as the parent's). A check whose
// ci_repo names the parent is another matter: the head is named by its commit repository, the
// fork, so only the CI derived from the parent's record stands there, as on the results route; a
// pass recorded as the parent's or as the fork's does not.
//
// Mutant: a recorded result stands under a ci_repo of the parent where the issue names no
// repository (M-ParentScopeRecorded).
func TestAParentScopedCheckAtAParentsHeadTakesOnlyTheParentsCIWhereTheIssueNamesNoRepository(t *testing.T) {
	t.Parallel()
	scoped := ciCheckOrdinary + ` ci_repo="` + matrixParent + `"`
	r := newParentMatrixRig(t, checkStatesBlock("rp", scoped, "The server answers, as the parent records.")+"\n"+
		checkStatesBlock("rf", scoped, "The server answers, as the fork records.")+"\n"+
		checkStatesBlock("ci", scoped+` ci_check="`+checkStatesJob+`"`, "The parent's CI builds the server.")+"\n"+
		checkStatesBlock("un", ciCheckOrdinary, "The server answers, with no ci_repo."))
	r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
	r.exec(t, `update projects set default_repo = null where key = $1`, ciJobProject)
	r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	storedResult(t, r.checkStatesRig, "rp", "tester", "pass", eachHeadH1, matrixParent)
	storedResult(t, r.checkStatesRig, "rf", "tester", "pass", eachHeadH1, matrixFork)
	storedResult(t, r.checkStatesRig, "un", "tester", "pass", eachHeadH1, matrixParent)
	r.settle(t)
	got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
	if err != nil || !got.Read {
		t.Fatalf("the gate answered %+v, %v; want read results", got, err)
	}
	for check, failing := range map[string]bool{"rp": true, "rf": true, "ci": false, "un": false} {
		if slices.Contains(got.Failing, check) != failing {
			t.Errorf("%s: the gate answered failing %v (%+v), want %v", check, !failing, got.Failing, failing)
		}
	}
}

// TestAParentRowOfAnotherIssueHoldsNoReadOfTheForksCommitOff is finding 7 of the review of
// 3f81c926: a complete row of an uninstalled parent's pull request whose head is the fork's commit,
// credited to another issue, is no basis of the fork issue's pass at that commit, and it says
// nothing of the fork's own pull requests there. The fork's own pull request at the commit, whose
// events never reached Dispatch (a lost webhook), is found by the read of the fork's commit: GitHub
// lists it, the results read asks GitHub once, and the pass stands at it, in both readers (the
// writer's read and the read-only caller's, each GET /api/v1/issues/{key}/results).
//
// Controls: the parent's row is stored, complete, under the parent's key, headed at the fork's commit
// by the fork (requireParityParentRow), the row a lookup of the fork's commit that counted parent
// rows would reach; after the read the row is still that issue's. A read of the fork's commit already
// answered (commit_pull_reads) still holds the next read off, so the read asks GitHub nothing there.
//
// Mutant: HeadStoredAt counts a parent's row whose head is the fork's commit whatever issue it
// credits (M-ParentRowOfAnyIssue).
func TestAParentRowOfAnotherIssueHoldsNoReadOfTheForksCommitOff(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	seeded := func(t *testing.T, project string) (pair *parityPair, issue, other string) {
		t.Helper()
		pair = newParityPair(t, appKey)
		other = pair.issue(t, project+"O", parityBeforeMergeCheck)
		issue = pair.issue(t, project+"F", parityBeforeMergeCheck)
		pair.record(t, issue, "k1", headCommit)
		learned := pair.clock.now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			storeParityParentHead(t, stack.rig.database, 22415, headCommit, other, learned, parityRepo, 4242)
			requireParityParentRow(t, stack, other)
		})
		pair.github.answersPulls(func(sha string) string {
			if sha != headCommit {
				return ""
			}
			return parityOpenPull(61, headCommit, issue)
		})
		return pair, issue, other
	}

	t.Run("the read finds the fork's own pull request", func(t *testing.T) {
		t.Parallel()
		pair, issue, other := seeded(t, "RDA")
		read := pair.read(t, issue, "the read of a pass at the head of another issue's parent row")
		rows := parityRows(t, pair.writer.rig.database)
		parentRow := fmt.Sprintf("pull request head %s#22415 at %s, base main, open, issue %s", parityParentRepo, headCommit, other)
		if !rows[parentRow] {
			t.Errorf("control: the writer holds %v, want %q among them", rows, parentRow)
		}
		read.calls(t, parityPulls, 1)
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 61 at %.7s", headCommit))
		if answer := checkOf(t, read.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
			t.Errorf("the writer's k1 pass_stands answer = %q, want %q", answer, model.PassStandsYes)
		}
		ownRow := fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, headCommit, issue)
		if !rows[ownRow] {
			t.Errorf("the writer holds %v, want the fork's own pull request %q among them", rows, ownRow)
		}
	})

	t.Run("control: an answered read of the fork's commit holds the next off", func(t *testing.T) {
		t.Parallel()
		pair, issue, _ := seeded(t, "RDB")
		now := pair.clock.now()
		pair.each(func(stack *parityStack) {
			if err := delivery.RecordCommitPullAnswered(context.Background(), stack.rig.database.Pool, parityRepo, headCommit,
				delivery.CommitPullHeldUntil(headCommit, now), now, false); err != nil {
				t.Fatalf("record on %s's stack that a read of %s at %.7s was answered: %v", stack.who, parityRepo, headCommit, err)
			}
		})
		read := pair.read(t, issue, "the read inside the answered read's hold")
		read.calls(t, parityPulls, 0)
	})
}

// TestAParentRowOfTheIssueOnAnotherBranchHoldsNoReadOfTheForksCommitOff is blocker 3 of the review
// of e0b41e8b: a complete row of an uninstalled parent's pull request whose head is the fork's
// commit, credited to the fork's issue itself but on a fork branch the issue's check does not name,
// is no basis of that check's pass at the commit, and it says nothing of the fork's own pull
// requests there. The fork's own pull request at the commit, on the branch the check names, whose
// events never reached Dispatch (a lost webhook), is found by the read of the fork's commit: GitHub
// lists it, the results read asks GitHub once, and the pass stands at it, in both readers (the
// writer's read and the read-only caller's, each GET /api/v1/issues/{key}/results).
//
// Controls: the parent's row is stored, complete, under the parent's key, headed at the fork's
// commit by the fork (requireParityParentRow), and after the read it is still the issue's. With the
// parent's row on the branch the check names, the row is the pass's basis, so the results read
// stands at it and asks GitHub nothing, in both readers.
//
// Mutants: HeadStoredAt counts a parent's row whose head is the fork's commit where it credits the
// issue asking (M-ParentRowOfItsIssue, e0b41e8b's headStoredAtQuery), so the read is held off and the
// pass stands at nothing; the results read reads a result's commit through though the result stands
// at a basis, in its prefetch or in its read through (M-PrefetchPastABasis, M-ReadThroughPastABasis),
// which the control catches.
func TestAParentRowOfTheIssueOnAnotherBranchHoldsNoReadOfTheForksCommitOff(t *testing.T) {
	t.Parallel()
	// checkBranch is the branch of the fork's own pull request parityOpenPull answers; the parent's
	// row heads the fork's commit on otherBranch unless a case puts it on checkBranch.
	const checkBranch, otherBranch = "legion/x", "legion/work"
	const branchCheck = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\"" + parityRepo + ":" + checkBranch + "\"}\n" +
		"The server records a result against a check.\n:::\n"
	appKey := fixtureAppPEM(t)
	seeded := func(t *testing.T, project, parentBranch string) (pair *parityPair, issue string) {
		t.Helper()
		pair = newParityPair(t, appKey)
		issue = pair.issue(t, project, branchCheck)
		pair.record(t, issue, "k1", headCommit)
		learned := pair.clock.now().Add(-time.Hour)
		pair.each(func(stack *parityStack) {
			storeParityParentHead(t, stack.rig.database, 22415, headCommit, issue, learned, parityRepo, 4242)
			if _, err := stack.rig.database.Pool.Exec(context.Background(),
				`update pull_request_heads set head_ref = $2 where repo = $1 and number = 22415`, parityParentRepo, parentBranch); err != nil {
				t.Fatalf("put %s#22415 on %s's branch %s on %s's stack: %v", parityParentRepo, parityRepo, parentBranch, stack.who, err)
			}
			requireParityParentRow(t, stack, issue)
		})
		pair.github.answersPulls(func(sha string) string {
			if sha != headCommit {
				return ""
			}
			return parityOpenPull(61, headCommit, issue)
		})
		return pair, issue
	}

	t.Run("the read finds the fork's own pull request on the check's branch", func(t *testing.T) {
		t.Parallel()
		pair, issue := seeded(t, "RDC", otherBranch)
		read := pair.read(t, issue, "the read of a pass at the head of the issue's parent row on another branch")
		rows := parityRows(t, pair.writer.rig.database)
		parentRow := fmt.Sprintf("pull request head %s#22415 at %s, base main, open, issue %s", parityParentRepo, headCommit, issue)
		if !rows[parentRow] {
			t.Errorf("control: the writer holds %v, want %q among them", rows, parentRow)
		}
		read.calls(t, parityPulls, 1)
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 61 at %.7s", headCommit))
		if answer := checkOf(t, read.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
			t.Errorf("the writer's k1 pass_stands answer = %q, want %q", answer, model.PassStandsYes)
		}
		ownRow := fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, headCommit, issue)
		if !rows[ownRow] {
			t.Errorf("the writer holds %v, want the fork's own pull request %q among them", rows, ownRow)
		}
	})

	t.Run("control: the parent's row on the check's branch is the pass's basis", func(t *testing.T) {
		t.Parallel()
		pair, issue := seeded(t, "RDD", checkBranch)
		read := pair.read(t, issue, "the read of a pass at the head of the issue's parent row on the check's branch")
		read.callsNone(t)
		standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 22415 at %.7s of %s", headCommit, parityParentRepo))
		if answer := checkOf(t, read.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
			t.Errorf("the writer's k1 pass_stands answer = %q, want %q", answer, model.PassStandsYes)
		}
	})
}

// requireParityParentRow is the control that the parent's row storeParityParentHead stored as
// 22415 is complete and open under the parent's key and credited to issue (HeadStoredAt of the
// parent at the fork's commit finds it, nothing unattributed), and that its head is the fork's
// commit, head_repo the fork: the row a lookup of the fork's commit that counted parent rows would
// reach.
func requireParityParentRow(t *testing.T, stack *parityStack, issue string) {
	t.Helper()
	stored, unattributed, err := delivery.HeadStoredAt(context.Background(), stack.rig.database.Pool, parityParentRepo, headCommit, issue, delivery.HeadAnswers{})
	if err != nil || !stored || unattributed {
		t.Fatalf("control: on %s's stack, HeadStoredAt(%s, %.7s) asked for %s = %t, %t, %v; want the parent's complete row",
			stack.who, parityParentRepo, headCommit, issue, stored, unattributed, err)
	}
	var headRepo, credited string
	if err := stack.rig.database.Pool.QueryRow(context.Background(),
		`select head_repo, issue_key from pull_request_heads where repo = $1 and number = 22415 and head_sha = $2`,
		parityParentRepo, headCommit).Scan(&headRepo, &credited); err != nil || headRepo != parityRepo || credited != issue {
		t.Fatalf("control: on %s's stack, %s#22415 at %.7s has the head repository %q and the issue %q (%v), want %s and %s",
			stack.who, parityParentRepo, headCommit, headRepo, credited, err, parityRepo, issue)
	}
}

func newBranchAbsenceRig(t *testing.T) (*checkStatesRig, *parentAbsenceRecords) {
	t.Helper()
	const attributes = ciCheckOrdinary + ` ci_check="` + checkStatesJob + `" branches="fix"`
	records := &parentAbsenceRecords{}
	r := newCheckStatesRigOf(t, checkStatesBlock("build", attributes, "CI builds the fix branch."),
		checkStatesRigOptions{}, settlerServerOptions{ciRecords: records}, nil)
	writeHead(t, r.database, ciJobRepository, 70, eachHeadH1, "open", r.issue)
	writeHead(t, r.database, ciJobRepository, 71, eachHeadH1, "open", r.issue)
	r.exec(t, `update pull_request_heads set head_ref = case number when 70 then 'fix' else 'other' end where repo = $1`, ciJobRepository)
	records.set(parentAbsenceState(ciJobRepository))
	records.set(siblingListenerRecord(ciJobRepository))
	return r, records
}

func TestCIAbsenceWriterCountsTheSameRepositoryFailureOnAnotherBranch(t *testing.T) {
	t.Parallel()
	r, records := newBranchAbsenceRig(t)
	_, base := newGitHubTrap(t)
	route, _, _, _ := newRegisteredTestServer(t, testServerOptions{
		store: r.database, app: &auth.AppConfig{ClientID: "Iv1.route", PEM: fixtureAppPEM(t)}, githubAPIBase: base,
		stagedCI: true, ciRecords: records,
	})
	body := resultBody("build", "pass", eachHeadH1, map[string]any{"role": "tester"})
	control := recordResult(t, route, r.issue, body)
	if control.Code != http.StatusCreated {
		t.Fatalf("control: with the job absent in both listener records, got %d %s, want a recorded CI-absent pass", control.Code, control.Body)
	}
	id := decodeBody[recordedResult](t, control).Result.ID
	var absent bool
	if err := r.database.Pool.QueryRow(t.Context(), `select ci_absent from check_results where id = $1::uuid`, id).
		Scan(&absent); err != nil || !absent {
		t.Fatalf("control: result %s was not stored as CI-absent: absent=%v err=%v", id, absent, err)
	}

	records.set(siblingListenerRecord(ciJobRepository, parentAbsenceJob("failure")))
	response := recordResult(t, route, r.issue, body)
	if response.Code != http.StatusConflict {
		t.Fatalf("with a counted failure on the other branch, got %d %s, want 409 CHECK_PROVED_BY_CI", response.Code, response.Body)
	}
	if code, _ := refusalOf(t, response); code != "CHECK_PROVED_BY_CI" {
		t.Errorf("with a counted failure on the other branch, got %s, want CHECK_PROVED_BY_CI", code)
	}
}

func TestCIAbsenceSettlerCountsTheSameRepositoryFailureOnAnotherBranch(t *testing.T) {
	t.Parallel()
	r, records := newBranchAbsenceRig(t)
	storedParentAbsence(t, r, "build", eachHeadH1, ciJobRepository)
	r.owe(t, r.issue)
	settleOwed(t, r)
	wantPublished(t, "control: the job is absent in both listener records", r, "build", ciJobRepository, eachHeadH1, routeYes)

	records.set(siblingListenerRecord(ciJobRepository, parentAbsenceJob("failure")))
	r.owe(t, r.issue)
	settleOwed(t, r)
	wantPublished(t, "the other branch has a counted failure", r, "build", ciJobRepository, eachHeadH1, parentCIFail)
}

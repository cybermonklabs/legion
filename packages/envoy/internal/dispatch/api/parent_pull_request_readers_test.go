// The readers of a parent's pull request that the red team's findings 3, 4 and 9 and Pass 4 name
// (planB.md, Task 1 step 2).
package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

// TestAParentRowsReadCauseNamesTheParentsPullRequest is red-team finding 4: a parent's row found at
// the fork's commit, unattributed for the issue and stamped by an earlier read, is the cause of the
// pass's not-known answer under the parent's own key, acme-upstream/widgets#70, with that read.
// Control: the row under the fork's own key names the fork.
func TestAParentRowsReadCauseNamesTheParentsPullRequest(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, key := range []string{parityParentRepo, parityRepo} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			rig := newDiagnosticsRig(t, appKey, "PRC", nil)
			rig.upload(t, parityBeforeMergeCheck)
			rig.record(t, passAtHead, "k1", "pass", headCommit)
			stampedAt := rig.clock.now().Add(-time.Hour).Truncate(time.Microsecond)
			if _, err := rig.stack.rig.database.Pool.Exec(context.Background(), `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_source, attribution_complete,
					title, url, event_at, checked_at, attribution_rule, head_repo, head_repo_id,
					attribution_incomplete_by, attribution_incomplete_cause, attribution_incomplete_at)
				values ($1, 70, $2, 'fix', 'main', 'open', 'none', false, 'Fix the popup', 'https://github.com/' || $1 || '/pull/70',
					$3, $3, 20, $4, 4242, 'earlier-read', 'the planted history failure', $3)`,
				key, headCommit, stampedAt, parityRepo); err != nil {
				t.Fatalf("store the unattributed row (%s, 70): %v", key, err)
			}
			read, id, lines := rig.readLogged(t, discoveryWriter, "the read of the pass at the fork's commit")
			wantNotKnown(t, read, "k1")
			wantEarlier(t, lines, id, causeWant{dependencyStoredHeads, map[string]any{"repo": key, "number": float64(70)}, ""},
				earlierAt("earlier-read", stampedAt, "the planted history failure"))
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

// TestAFailedIssueRepositoryReadLeavesTheGatesEvidenceUnread: where the read of the issue's own
// repository fails, the gate cannot tell whose a result at its commit is, so a check reads unknown
// for read_failed; it never takes the result as the pull request's own (POLL's acceptance of
// f51234ea, HIGH 2).
//
// Mutant: a failed resolution falls back to the basis's own repository (M-FailedRepo).
func TestAFailedIssueRepositoryReadLeavesTheGatesEvidenceUnread(t *testing.T) {
	t.Parallel()
	r := newParentMatrixRig(t, checkStatesBlock("k1", ciCheckOrdinary, "The server answers."))
	r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
	storedResult(t, r.checkStatesRig, "k1", "tester", "pass", eachHeadH1, matrixParent)
	r.settle(t)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70); err != nil || slices.Contains(got.Failing, "k1") {
		t.Fatalf("control: the gate answered %+v, %v; want the parent's own pass to stand", got, err)
	}
	// A parent loop is a chain the repository walk cannot finish (refs.IssueRepository answers an
	// error), so the read of the issue's repository fails.
	r.exec(t, `update issues set parent_key = key where key = $1`, r.issue)
	got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
	if err == nil && got.Read && !slices.Contains(got.Failing, "k1") {
		t.Errorf("with the issue's repository unread the gate answered %+v, want k1 unread: a failed resolution is no answer", got)
	}
}

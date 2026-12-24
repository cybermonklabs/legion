// The readers of a parent's pull request that the red team's findings 3, 4 and 9 and Pass 4 name
// (planB.md, Task 1 step 2).
package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// parityParentPullAt is GitHub's answer for the fork's commit head: the parent's pull request
// number, whose head is the fork's (id 4242) on branch headRef.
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
	const branchCheck = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" branches=\"fix\"}\nThe server records a result against a check.\n:::\n"
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored first %v", stored), func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, fixtureAppPEM(t))
			issue := pair.issue(t, "RLB", branchCheck)
			pair.record(t, issue, "k1", headCommit)
			pair.github.installsOnParent()
			pair.github.namesParentPulls(headCommit, parityParentPullAt(22415, headCommit, "fix"))
			if stored {
				learned := pair.clock.now().Add(-time.Hour)
				pair.each(func(stack *parityStack) {
					storeParityParentHead(t, stack.rig.database, 22415, headCommit, issue, learned, parityRepo, 4242)
					if _, err := stack.rig.database.Pool.Exec(context.Background(),
						`update pull_request_heads set head_ref = 'fix', read_via = null where repo = $1 and number = 22415`, parityParentRepo); err != nil {
						t.Fatalf("put (%s, 22415) on branch fix: %v", parityParentRepo, err)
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

// TestAParentPullRequestReadThroughEitherRepositoryFirstStands: the results read takes the parent's
// pull request at the fork's commit whether the pass names the fork or the parent as its commit's
// repository, and both readers answer alike: the pass stands at the parent's pull request.
func TestAParentPullRequestReadThroughEitherRepositoryFirstStands(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	atParent := fmt.Sprintf("pull request 22415 at %.7s of %s", headCommit, parityParentRepo)
	for _, named := range []string{parityRepo, parityParentRepo} {
		t.Run(named, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, appKey)
			issue := pair.issue(t, "RPF", parityBeforeMergeCheck)
			pair.record(t, issue, "k1", headCommit)
			if named == parityParentRepo {
				layInTheReleaseBeforesCommitRepo(t, pair)
			}
			pair.github.installsOnParent()
			pair.github.namesParentPulls(headCommit, parityParentPull(22415, headCommit, issue))
			read := pair.read(t, issue, "the read naming "+named)
			standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atParent)
			if answer := checkOf(t, read.writer, "k1").PassStands.Answer; answer != model.PassStandsYes {
				t.Errorf("k1's pass_stands answer = %q, want %q", answer, model.PassStandsYes)
			}
		})
	}
}

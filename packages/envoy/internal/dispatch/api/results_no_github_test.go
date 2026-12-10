// results_no_github_test.go holds the results read (GET /api/v1/issues/{key}/results and GET
// /api/v2/issues/{key}/checks) to the rule that it sends GitHub no request of its own but the
// check-run read and the installation token mint that read needs. Every other answer it gives about
// GitHub comes from a stored row: a commit's pull requests (pull_request_heads, commit_pull_reads),
// a repository's default branch (repository_default_branches), a commit's place on a branch
// (branch_commits, branch_compare_refusals), whether a commit holds a merge (commit_holds) and a
// merged pull request's merge (pull_request_heads). Where no stored answer stands, or one stands
// past its span, the read owes one background read in comparison_reads_owed, and the delivery
// reconcile reads it, stores GitHub's answer and appends issue.github_read_landed to each issue
// that owed it.
//
// The tests seed and read those tables by SQL, and drive the reconcile through
// delivery.Reconcile.Run, as the server runs it.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAResultsReadSendsGitHubNoRequestButTheCheckRunRead is the state table of the rule that a
// results read sends GitHub no request but the check-run read (GET
// /repos/{owner}/{repo}/commits/{sha}/check-runs) and the installation token mint it needs (GET
// /repos/{owner}/{repo}/installation, POST /app/installations/{id}/access_tokens). Each row is one
// state: an open head, a merged head, a result commit with no stored pull request, a linked pull
// request with no stored head, a repository with no stored default branch, a commit with no stored
// branch answer, a commit and merge pair with no stored hold answer, and a merged pull request with
// no stored merge time or merge commit. Each row is read by a writer and by a read-only caller, on
// each route, and each read is the first read of its state, on a stack of its own that ran every
// step of the row (githubCountRow), so what it counts is what one read of that state sends. Each
// read fails naming the row, the caller, the route and each request no results read may send, and
// the read-only caller's answer on each route must be the writer's.
//
// Each read logs what it sent on one line, `github requests: row="<row>" caller=<writer|read-only>
// route=<v1|v2> <route>=<count> ...`, or `none` after the route, which the pull request reports at
// its base and at its head.
//
// A row's stored default branch is a row of repository_default_branches, which the row stores only
// where the schema holds that table. On a schema without it, the default branch is learned by a read
// of GitHub, so the row stands as the state it names, and its count shows that read.
func TestAResultsReadSendsGitHubNoRequestButTheCheckRunRead(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, state := range []struct {
		row          string
		verification string
		// made puts the row's state on every stack of the row: its stored rows, its results and
		// what GitHub answers.
		made func(t *testing.T, row *githubCountRow, issue string)
	}{
		{"1 an open head", ciCheckBlock("c1", ciCheckKept) + "\n" + parityBeforeMergeCheck, func(t *testing.T, row *githubCountRow, issue string) {
			// Pull request 41 is open and stored at headCommit, where k1's result is. c1 is a check
			// CI proves, read from the run GitHub lists at that head: the one read the row makes.
			row.defaultBranch(t, parityRepo)
			row.each(func(stack *parityStack) {
				storeParityHead(t, stack.rig.database, 41, headCommit, issue, row.pair.clock.now().Add(-time.Hour))
				stack.github.listsRuns(headCommit, completedRun(11, ciCheckRun, "success"))
			})
			row.record(t, issue, "k1", headCommit)
		}},
		{"2 a merged head", parityBeforeMergeCheck, func(t *testing.T, row *githubCountRow, issue string) {
			// Pull request 41 merged into main as baseMergeCommit, and its row holds the time and
			// the commit of the merge. k1's result is at its final head.
			row.defaultBranch(t, parityRepo)
			row.each(func(stack *parityStack) {
				writeKnownMergeAt(t, stack.rig.database, parityRepo, 41, headCommit, issue, "main", baseMergeCommit, row.pair.clock.now().Add(-time.Hour))
			})
			row.record(t, issue, "k1", headCommit)
		}},
		{"3 a result commit with no stored pull request", parityBeforeMergeCheck, func(t *testing.T, row *githubCountRow, issue string) {
			// No stored row heads headCommit, and no read of its pull requests answered.
			row.defaultBranch(t, parityRepo)
			row.record(t, issue, "k1", headCommit)
		}},
		{"4 a linked pull request with no stored head", parityBeforeMergeCheck, func(t *testing.T, row *githubCountRow, issue string) {
			// toolsHead is a commit parityLinkedRepo holds and parityRepo does not. The issue links
			// parityLinkedRepo's pull request 7, of which no row is stored, and its own pull request
			// 5 is stored. The record takes the result to be of parityLinkedRepo.
			const toolsHead = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
			row.defaultBranch(t, parityRepo, parityLinkedRepo)
			row.each(func(stack *parityStack) {
				stack.github.linksTo(parityLinked{held: []string{toolsHead}, states: map[int]string{7: "open"}})
				linkPullRequests(t, stack.rig.handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
				storeParityHead(t, stack.rig.database, 5, headCommit, issue, row.pair.clock.now().Add(-time.Hour))
			})
			row.record(t, issue, "k1", toolsHead)
			// From here GitHub names pull request 7, headed at the result's commit, and no event tells
			// Dispatch of it.
			row.each(func(stack *parityStack) {
				stack.github.namesLinkedPulls(toolsHead, parityLinkedPull(7, toolsHead, "main", ""))
			})
		}},
		{"5 a repository with no stored default branch", parityDefaultBranchCheck, func(t *testing.T, row *githubCountRow, issue string) {
			// The stored yes places mergeCommit on main: the default branch is the one answer missing.
			row.each(func(stack *parityStack) {
				writeBranchAnswer(t, stack.rig.database, parityRepo, "main", mergeCommit, true)
			})
			row.record(t, issue, "d1", mergeCommit)
		}},
		{"6 a commit with no stored branch answer", parityDefaultBranchCheck, func(t *testing.T, row *githubCountRow, issue string) {
			// main is the stored default branch, and no row says whether it carries mergeCommit.
			row.defaultBranch(t, parityRepo)
			row.record(t, issue, "d1", mergeCommit)
		}},
		{"7 a commit and merge pair with no stored hold answer", parityAfterMergeCheck, func(t *testing.T, row *githubCountRow, issue string) {
			// Pull request 51 merged into main as baseMergeCommit, and a stored yes places
			// mergeCommit on main. No row says whether mergeCommit holds baseMergeCommit.
			row.defaultBranch(t, parityRepo)
			row.each(func(stack *parityStack) {
				writeKnownMergeAt(t, stack.rig.database, parityRepo, 51, headCommit, issue, "main", baseMergeCommit, row.pair.clock.now().Add(-time.Hour))
				writeBranchAnswer(t, stack.rig.database, parityRepo, "main", mergeCommit, true)
			})
			row.record(t, issue, "m1", mergeCommit)
		}},
		{"8 a merged pull request with no stored merge time or merge commit", parityAfterMergeCheck, func(t *testing.T, row *githubCountRow, issue string) {
			// Pull request 51 is stored merged into main with neither the time nor the commit of its
			// merge, and a stored yes places mergeCommit on main.
			row.defaultBranch(t, parityRepo)
			row.each(func(stack *parityStack) {
				storeMergeWithNeitherTimeNorCommit(t, stack.rig.database, parityRepo, 51, headCommit, issue, "main", row.pair.clock.now().Add(-time.Hour))
				writeBranchAnswer(t, stack.rig.database, parityRepo, "main", mergeCommit, true)
			})
			row.record(t, issue, "m1", mergeCommit)
		}},
	} {
		t.Run(state.row, func(t *testing.T) {
			t.Parallel()
			row := newGitHubCountRow(t, appKey)
			issue := row.issue(t, state.verification)
			state.made(t, row, issue)
			row.readEach(t, state.row, issue)
		})
	}
}

// TestAMissWakesTheIssueOnceTheBackgroundReadLands holds one row for each kind of owed read: the
// pull requests of a commit, the default branch of a repository, the place of a commit on a branch,
// whether a commit holds a merge, and a merged pull request. In each, every answer the read needs is
// stored but the row's own. The first read, by a writer and by a read-only caller, sends GitHub no
// request, answers the result unknown for read_failed, as a read whose own GitHub read failed
// answers, or, for a merged pull request with no stored merge commit, as its row stands, and leaves
// one row in comparison_reads_owed, keyed by what it reads and owed by the issue. One reconcile pass
// (delivery.Reconcile.Run, drainOwedReads) reads GitHub once for that key, stores GitHub's answer
// where the read reads it, deletes the owed row and appends one issue.github_read_landed to the
// issue, naming the kind and the repository. The next read, by either caller on either route,
// answers from the stored row, sends GitHub no request and owes nothing.
//
// A row's stored default branch is stored only where the schema holds repository_default_branches
// (storeDefaultBranchWhereHeld), so on a schema without it the row still reaches its reads.
func TestAMissWakesTheIssueOnceTheBackgroundReadLands(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	unknown := model.CommitUnknown + " (" + model.ReasonReadFailed + ")"
	atMain := model.CommitAtBasis + " branch main"
	for _, miss := range []struct {
		kind         string
		verification string
		check        string
		commit       string
		// made stores, before the result is recorded, every answer the row's reads need but the
		// owed one. now is the moment the reads are made at.
		made func(t *testing.T, database *store.Store, issue string, now time.Time)
		// answers is what GitHub answers from the record on; nil leaves the stand-in as it is.
		answers func(github *parityGitHub, issue string)
		// owed is the owed read's key, route the stand-in's route that reads it, and stored the
		// query of the stored answer, which must read wantStored once the read landed.
		owed       owedRead
		route      string
		stored     string
		wantStored string
		// before and after are where the result stands at the first read and at the read after
		// the read landed (standsText); beforeCompared, where set, is what the check compared with
		// at the first read (comparedText).
		before, after  string
		beforeCompared string
	}{
		{
			kind: "commit_pulls", verification: parityBeforeMergeCheck, check: "k1", commit: headCommit,
			made: func(t *testing.T, database *store.Store, _ string, now time.Time) {
				storeDefaultBranchWhereHeld(t, database, parityRepo, "main", now)
			},
			// From the record on GitHub names pull request 61, open, headed at the result's commit
			// and titled after the issue, and answers its own read the same.
			answers: func(github *parityGitHub, issue string) {
				github.answersPulls(func(string) string { return parityOpenPull(61, headCommit, issue) })
				answerPullDetail(github, 61, parityOpenPullTitled(61, headCommit, issue+" the work"))
			},
			owed:  owedRead{kind: "commit_pulls", repo: parityRepo, sha: headCommit},
			route: parityPulls,
			stored: `select string_agg(format('%s#%s at %s, %s', lower(repo), number, head_sha, state), '; ' order by number)
				from pull_request_heads`,
			wantStored: fmt.Sprintf("%s#61 at %s, open", parityRepo, headCommit),
			before:     unknown,
			after:      model.CommitAtBasis + fmt.Sprintf(" pull request 61 at %.7s", headCommit),
		},
		{
			kind: "default_branch", verification: parityDefaultBranchCheck, check: "d1", commit: mergeCommit,
			// The stored yes places mergeCommit on main, which is the stand-in's default branch.
			made: func(t *testing.T, database *store.Store, _ string, _ time.Time) {
				writeBranchAnswer(t, database, parityRepo, "main", mergeCommit, true)
			},
			owed:  owedRead{kind: "default_branch", repo: parityRepo},
			route: parityRepository,
			stored: `select string_agg(format('%s: %s, readable %s', repo, branch, readable::text), '; ' order by repo)
				from repository_default_branches`,
			wantStored:     parityRepo + ": main, readable true",
			before:         unknown,
			beforeCompared: "nothing (" + model.ReasonReadFailed + ")",
			after:          atMain,
		},
		{
			kind: "commit_on_branch", verification: parityDefaultBranchCheck, check: "d1", commit: mergeCommit,
			made: func(t *testing.T, database *store.Store, _ string, now time.Time) {
				storeDefaultBranchWhereHeld(t, database, parityRepo, "main", now)
			},
			answers: func(github *parityGitHub, _ string) {
				github.answersCompare(func(base, head string) (int, string) {
					if base == "main" && head == mergeCommit {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			},
			owed:  owedRead{kind: "commit_on_branch", repo: parityRepo, ref: "main", sha: mergeCommit},
			route: parityCompare,
			stored: `select string_agg(format('%s %s@%s on the branch: %s', repo, branch, sha, on_branch::text), '; ' order by branch, sha)
				from branch_commits`,
			wantStored: fmt.Sprintf("%s main@%s on the branch: true", parityRepo, mergeCommit),
			before:     unknown,
			after:      atMain,
		},
		{
			kind: "commit_holds", verification: parityAfterMergeCheck, check: "m1", commit: mergeCommit,
			// Pull request 51 merged into main as baseMergeCommit, and the stored yes places
			// mergeCommit on main.
			made: func(t *testing.T, database *store.Store, issue string, now time.Time) {
				storeDefaultBranchWhereHeld(t, database, parityRepo, "main", now)
				writeKnownMergeOnBase(t, database, parityRepo, 51, headCommit, issue, "main", baseMergeCommit)
				writeBranchAnswer(t, database, parityRepo, "main", mergeCommit, true)
			},
			// GitHub's compare of mergeCommit with baseMergeCommit says mergeCommit holds it.
			answers: func(github *parityGitHub, _ string) {
				github.answersCompare(func(base, head string) (int, string) {
					if base == mergeCommit && head == baseMergeCommit {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
			},
			owed:  owedRead{kind: "commit_holds", repo: parityRepo, ref: baseMergeCommit, sha: mergeCommit},
			route: parityCompare,
			stored: `select string_agg(format('%s %s holds %s: %s', repo, commit_sha, merge_sha, holds::text), '; ' order by commit_sha, merge_sha)
				from commit_holds`,
			wantStored: fmt.Sprintf("%s %s holds %s: true", parityRepo, mergeCommit, baseMergeCommit),
			before:     unknown,
			after:      atMain + fmt.Sprintf(" holding merge %.7s", baseMergeCommit),
		},
		{
			kind: "merged_pull_request", verification: parityAfterMergeCheck, check: "m1", commit: mergeCommit,
			// Pull request 51 is stored merged into main with neither the time nor the commit of
			// its merge, and the stored yes places mergeCommit on main.
			made: func(t *testing.T, database *store.Store, issue string, now time.Time) {
				storeDefaultBranchWhereHeld(t, database, parityRepo, "main", now)
				storeMergeWithNeitherTimeNorCommit(t, database, parityRepo, 51, headCommit, issue, "main", now)
				writeBranchAnswer(t, database, parityRepo, "main", mergeCommit, true)
			},
			// GitHub's read of pull request 51 names mergeCommit as its merge.
			answers: func(github *parityGitHub, issue string) {
				answerPullDetail(github, 51, mergedPullDetail(51, headCommit, issue, mergeCommit, time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)))
			},
			owed:  owedRead{kind: "merged_pull_request", repo: parityRepo, number: 51},
			route: parityPull,
			stored: `select string_agg(format('%s#%s merged at a time: %s, merge commit %s', lower(repo), number,
					(merged_at is not null)::text, coalesce(nullif(merge_commit_sha, ''), 'none')), '; ' order by number)
				from pull_request_heads`,
			wantStored: fmt.Sprintf("%s#51 merged at a time: true, merge commit %s", parityRepo, mergeCommit),
			// The row as it stands names main with no merge, so the result is not known.
			before:         unknown,
			beforeCompared: "[branch main]",
			after:          atMain + fmt.Sprintf(" holding merge %.7s", mergeCommit),
		},
	} {
		t.Run(miss.kind, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, appKey)
			// One server holds the row; both callers read it, each with its own token.
			stack := pair.writer
			database := stack.rig.database
			issue := issueOn(t, stack, "RNW", miss.verification)
			miss.made(t, database, issue, pair.clock.now())
			id := recordOn(t, stack, issue, miss.check, miss.commit)
			if miss.answers != nil {
				miss.answers(stack.github, issue)
			}

			for _, caller := range noGitHubCallers {
				read, _, calls := resultsReadOn(t, pair.caller, stack, caller.token, resultsRouteV1, issue)
				what := fmt.Sprintf("%s: the %s caller's first read", miss.kind, caller.name)
				t.Logf("github requests: %s %s", what, githubRequests(calls))
				requireOnlyTheCheckRunRead(t, what, calls)
				if got := standsOf(t, read, miss.check, id); got != miss.before {
					t.Errorf("%s stands the result %s, want %s", what, got, miss.before)
				}
				if miss.beforeCompared != "" {
					if got := comparedText(checkOf(t, read, miss.check)); got != miss.beforeCompared {
						t.Errorf("%s compares %s with %s, want %s", what, miss.check, got, miss.beforeCompared)
					}
				}
				requireOwed(t, what, database, issue, miss.owed)
			}

			drained := drainOwedReads(t, stack, miss.kind)
			t.Logf("github requests: %s: the delivery reconcile sent %s", miss.kind, githubRequests(drained))
			if drained[miss.route] != 1 {
				t.Errorf("%s: the delivery reconcile sent %d requests of %s, want one read of the owed %s (all it sent: %s)",
					miss.kind, drained[miss.route], miss.route, miss.owed.key(), githubRequests(drained))
			}
			if got := storedText(t, database, miss.stored); got != miss.wantStored {
				t.Errorf("%s: once the read landed the stored answer is %q, want %q", miss.kind, got, miss.wantStored)
			}
			want := []string{fmt.Sprintf("kind %s, repo %s", miss.kind, parityRepo)}
			if got := landedEvents(t, database, issue); !slices.Equal(got, want) {
				t.Errorf("%s: once the read landed the issue holds the %s events %v, want %v", miss.kind, githubReadLanded, got, want)
			}

			for _, route := range []string{resultsRouteV1, resultsRouteV2} {
				for _, caller := range noGitHubCallers {
					read, _, calls := resultsReadOn(t, pair.caller, stack, caller.token, route, issue)
					what := fmt.Sprintf("%s: the %s caller's read on %s after the read landed", miss.kind, caller.name, resultsPath(route))
					t.Logf("github requests: %s %s", what, githubRequests(calls))
					requireOnlyTheCheckRunRead(t, what, calls)
					if got := standsOf(t, read, miss.check, id); got != miss.after {
						t.Errorf("%s stands the result %s, want %s", what, got, miss.after)
					}
				}
			}
			requireOwed(t, miss.kind+": the reads after the read landed", database, issue)
		})
	}
}

// TestAStaleStoredAnswerAnswersAndOwesARead holds the three stored answers believed for
// delivery.BranchCommitStaleAfter (5 minutes): a repository's default branch, a branch's no for a
// commit, and a compare read refused as unseen for a branch that is not the default one. Read twice
// that span ago, each answers as it stands and owes one read of it, which a read-only caller's read
// owes alone and a writer's read after it owes again into the same row. Read a fifth of that span
// ago, each answers the same and owes nothing. No read sends GitHub a request.
//
// Each row holds both ages on stacks of its own: the stale one on the pair's writer stack and the
// fresh one on its read-only stack, each read by both callers.
func TestAStaleStoredAnswerAnswersAndOwesARead(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, row := range []struct {
		name         string
		verification string
		check        string
		commit       string
		// made stores the row's answer read at readAt, and every other answer its read needs read
		// at now, the moment the reads are made at.
		made   func(t *testing.T, database *store.Store, issue string, now, readAt time.Time)
		stands string
		owed   owedRead
	}{
		{
			name: "a default branch", verification: parityDefaultBranchCheck, check: "d1", commit: mergeCommit,
			// The stored yes, kept for good, places mergeCommit on main.
			made: func(t *testing.T, database *store.Store, _ string, _, readAt time.Time) {
				storeDefaultBranch(t, database, parityRepo, "main", readAt)
				writeBranchAnswer(t, database, parityRepo, "main", mergeCommit, true)
			},
			stands: model.CommitAtBasis + " branch main",
			owed:   owedRead{kind: "default_branch", repo: parityRepo},
		},
		{
			name: "a branch's no", verification: parityDefaultBranchCheck, check: "d1", commit: strayCommit,
			made: func(t *testing.T, database *store.Store, _ string, now, readAt time.Time) {
				storeDefaultBranch(t, database, parityRepo, "main", now)
				storeBranchAnswerAt(t, database, parityRepo, "main", strayCommit, false, readAt)
			},
			stands: model.CommitOtherCommit,
			owed:   owedRead{kind: "commit_on_branch", repo: parityRepo, ref: "main", sha: strayCommit},
		},
		{
			name: "a compare read refused as unseen", verification: parityAfterMergeCheck, check: "m1", commit: strayCommit,
			// Pull request 52 merged into integration/x, which never reached main, so the check
			// compares with integration/x alone, and GitHub refused a compare read of it.
			made: func(t *testing.T, database *store.Store, issue string, now, readAt time.Time) {
				storeDefaultBranch(t, database, parityRepo, "main", now)
				writeKnownMergeOnBase(t, database, parityRepo, 52, headCommit, issue, "integration/x", baseMergeCommit)
				storeCompareRefusal(t, database, parityRepo, "integration/x", readAt)
			},
			stands: model.CommitUnknown + " (" + model.ReasonReadFailed + ")",
			owed:   owedRead{kind: "commit_on_branch", repo: parityRepo, ref: "integration/x", sha: strayCommit},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, appKey)
			issue := pair.issue(t, "RNS", row.verification)
			pair.record(t, issue, row.check, row.commit)
			now := pair.clock.now()
			for _, age := range []struct {
				name   string
				stack  *parityStack
				readAt time.Time
				owed   []owedRead
			}{
				{"read longer ago than its span", pair.writer, now.Add(-2 * delivery.BranchCommitStaleAfter), []owedRead{row.owed}},
				{"read within its span", pair.readOnly, now.Add(-delivery.BranchCommitStaleAfter / 5), nil},
			} {
				row.made(t, age.stack.rig.database, issue, now, age.readAt)
				for _, caller := range noGitHubCallers {
					read, _, calls := resultsReadOn(t, pair.caller, age.stack, caller.token, resultsRouteV1, issue)
					what := fmt.Sprintf("%s %s: the %s caller's read", row.name, age.name, caller.name)
					t.Logf("github requests: %s %s", what, githubRequests(calls))
					requireOnlyTheCheckRunRead(t, what, calls)
					if got := standsOf(t, read, row.check, age.stack.ids[0]); got != row.stands {
						t.Errorf("%s stands the result %s, want %s", what, got, row.stands)
					}
					requireOwed(t, what, age.stack.rig.database, issue, age.owed...)
				}
			}
		})
	}
}

// TestAResultRecordedAtAnOpenHeadStandsAtItWithNoMiss holds the result write's read-through
// (server.readThroughPullRequests): GitHub names an open pull request headed at a commit no stored
// row holds, and a result recorded at that commit stores the pull request's head as the record
// returns. The next results read, by a writer and by a read-only caller on each route, stands the
// result at that head, sends GitHub no request and owes no read.
func TestAResultRecordedAtAnOpenHeadStandsAtItWithNoMiss(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, fixtureAppPEM(t))
	issue := pair.issue(t, "RNH", parityBeforeMergeCheck)
	pair.each(func(stack *parityStack) {
		storeDefaultBranchWhereHeld(t, stack.rig.database, parityRepo, "main", pair.clock.now())
	})
	// Pull request 61 is open at headCommit, titled after the issue, and no event told Dispatch of it.
	pair.github.answersPulls(func(string) string { return parityOpenPull(61, headCommit, issue) })
	pair.record(t, issue, "k1", headCommit)

	stored := fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, headCommit, issue)
	atPull61 := model.CommitAtBasis + fmt.Sprintf(" pull request 61 at %.7s", headCommit)
	for _, reader := range []struct {
		caller, token string
		stack         *parityStack
	}{
		{"writer", parityWriterToken, pair.writer},
		{"read-only", parityReadOnlyToken, pair.readOnly},
	} {
		if held := parityRows(t, reader.stack.rig.database); !held[stored] {
			t.Errorf("the record on the %s caller's stack left the rows %v, want %s among them",
				reader.caller, slices.Sorted(maps.Keys(held)), stored)
		}
		for _, route := range []string{resultsRouteV1, resultsRouteV2} {
			read, _, calls := resultsReadOn(t, pair.caller, reader.stack, reader.token, route, issue)
			what := fmt.Sprintf("the %s caller's read on %s after the record", reader.caller, resultsPath(route))
			t.Logf("github requests: %s %s", what, githubRequests(calls))
			requireOnlyTheCheckRunRead(t, what, calls)
			if got := standsOf(t, read, "k1", reader.stack.ids[0]); got != atPull61 {
				t.Errorf("%s stands the result %s, want %s", what, got, atPull61)
			}
		}
		requireOwed(t, fmt.Sprintf("the %s caller's reads after the record", reader.caller), reader.stack.rig.database, issue)
	}
}

// githubReadLanded is the event the delivery reconcile appends to each issue that owed a read once
// the read landed. It is spelled out, as is the payload landedEvents decodes, rather than taken
// from delivery.GitHubReadLandedEventType: this file names only what the base commit's delivery
// package has, so it compiles there too, where the base's GitHub requests per row are counted.
const githubReadLanded = "issue.github_read_landed"

// The two routes of the results read, as a row names them.
const (
	resultsRouteV1 = "v1"
	resultsRouteV2 = "v2"
)

// resultsPath is the route a row's route name stands for.
func resultsPath(route string) string {
	if route == resultsRouteV2 {
		return "GET /api/v2/issues/{key}/checks"
	}
	return "GET /api/v1/issues/{key}/results"
}

// noGitHubCallers are the two callers of one identity whose reads a row makes, a read-only
// caller's first: the stand-in broker of every parity stack knows both tokens.
var noGitHubCallers = []struct{ name, token string }{
	{"read-only", parityReadOnlyToken},
	{"writer", parityWriterToken},
}

// resultsReadOn is one results read of issueKey on stack, presenting token through caller, on route
// (resultsRouteV1 or resultsRouteV2), once stack's documents are settled and its background writes
// have landed (settleAndQuiesce). It answers the read's checks, the /api/v2 page's items read as
// the /api/v1 read's checks, its body as served, and the GitHub requests it sent, by the
// stand-in's route.
func resultsReadOn(t *testing.T, caller *brokerCaller, stack *parityStack, token, route, issueKey string) (issueResults, string, map[string]int) {
	t.Helper()
	settleAndQuiesce(t, stack.rig, stack.documentClock)
	path := "/api/v1/issues/" + issueKey + "/results"
	if route == resultsRouteV2 {
		path = "/api/v2/issues/" + issueKey + "/checks"
	}
	before := stack.calls.snapshot()
	response := stack.rig.serve(caller.presenting(t, http.MethodGet, path, token, nil))
	calls := stack.calls.since(before)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s on the stack of %s: status=%d body=%s", path, stack.who, response.Code, response.Body.String())
	}
	read := issueResults{Issue: issueKey}
	if route == resultsRouteV2 {
		read.Checks = decodeBody[page[displaymodel.CheckBlock]](t, response).Items
	} else {
		read = decodeBody[issueResults](t, response)
	}
	return read, response.Body.String(), calls
}

// sentByTheCheckRunRead is whether route is one a results read may send GitHub: the check-run read
// and the installation token mint it needs, of either repository the stand-in holds.
func sentByTheCheckRunRead(route string) bool {
	switch strings.TrimSuffix(route, " of "+parityLinkedRepo) {
	case parityCheckRuns, parityInstallation, parityToken:
		return true
	}
	return false
}

// requireOnlyTheCheckRunRead fails t naming what and each route of calls that no results read may
// send, with its count.
func requireOnlyTheCheckRunRead(t *testing.T, what string, calls map[string]int) {
	t.Helper()
	for _, route := range slices.Sorted(maps.Keys(calls)) {
		if !sentByTheCheckRunRead(route) {
			t.Errorf("%s sent GitHub %d requests of %s; a results read sends GitHub only %s and its token mint (%s, %s)",
				what, calls[route], route, parityCheckRuns, parityInstallation, parityToken)
		}
	}
}

// githubRequests is calls on one line, each route with its count, in route order, or none.
func githubRequests(calls map[string]int) string {
	if len(calls) == 0 {
		return "none"
	}
	made := make([]string, 0, len(calls))
	for _, route := range slices.Sorted(maps.Keys(calls)) {
		made = append(made, fmt.Sprintf("%s=%d", route, calls[route]))
	}
	return strings.Join(made, " ")
}

// githubCountRow is one row of TestAResultsReadSendsGitHubNoRequestButTheCheckRunRead: a parity
// pair's clock, caller and tokens, and four stacks in one state, one for each read the row makes,
// so each read is the first read of that state. The pair's own two stacks carry the reads on
// /api/v1, and two more of the pair's making the reads on /api/v2.
type githubCountRow struct {
	pair  *parityPair
	reads []githubCountRead
}

// githubCountRead is one read of a row: the caller that makes it, with its token, the route it
// reads and the stack it reads.
type githubCountRead struct {
	caller, token, route string
	stack                *parityStack
}

func newGitHubCountRow(t *testing.T, appKey string) *githubCountRow {
	t.Helper()
	pair := newParityPair(t, appKey)
	return &githubCountRow{pair: pair, reads: []githubCountRead{
		{"writer", parityWriterToken, resultsRouteV1, pair.writer},
		{"read-only", parityReadOnlyToken, resultsRouteV1, pair.readOnly},
		{"writer", parityWriterToken, resultsRouteV2, pair.stack(t, "the writer's read on /api/v2", parityWriterToken)},
		{"read-only", parityReadOnlyToken, resultsRouteV2, pair.stack(t, "the read-only read on /api/v2", parityReadOnlyToken)},
	}}
}

// each runs step on every stack of the row.
func (r *githubCountRow) each(step func(stack *parityStack)) {
	for _, read := range r.reads {
		step(read.stack)
	}
}

// issue makes the same issue of parityRepo on every stack, with verification as its Verification
// document, and answers its key.
func (r *githubCountRow) issue(t *testing.T, verification string) string {
	t.Helper()
	keys := map[string]bool{}
	r.each(func(stack *parityStack) { keys[issueOn(t, stack, "RNG", verification)] = true })
	if len(keys) != 1 {
		t.Fatalf("the row's stacks made the issues %v, want one key", slices.Sorted(maps.Keys(keys)))
	}
	return slices.Collect(maps.Keys(keys))[0]
}

// record records a pass of check at commit on every stack.
func (r *githubCountRow) record(t *testing.T, issueKey, check, commit string) {
	t.Helper()
	r.each(func(stack *parityStack) { recordOn(t, stack, issueKey, check, commit) })
}

// defaultBranch stores main as the default branch of each of repos on every stack, read at the
// row's moment, where the schema holds repository_default_branches, and logs once where it does
// not (storeDefaultBranchWhereHeld).
func (r *githubCountRow) defaultBranch(t *testing.T, repos ...string) {
	t.Helper()
	held := true
	r.each(func(stack *parityStack) {
		for _, repo := range repos {
			held = storeDefaultBranchWhereHeld(t, stack.rig.database, repo, "main", r.pair.clock.now()) && held
		}
	})
	if !held {
		t.Logf("the schema holds no repository_default_branches table, so the row stores no default branch of %v: a read learns it from GitHub", repos)
	}
}

// readEach makes each read of the row, one on each stack, logs what each sent GitHub on its
// count line, fails naming each request no results read may send, and fails where the read-only
// caller's answer on a route is not the writer's (parityStack.normalized).
func (r *githubCountRow) readEach(t *testing.T, row, issueKey string) {
	t.Helper()
	bodies := map[string]map[string]string{}
	for _, read := range r.reads {
		_, raw, calls := resultsReadOn(t, r.pair.caller, read.stack, read.token, read.route, issueKey)
		t.Logf("github requests: row=%q caller=%s route=%s %s", row, read.caller, read.route, githubRequests(calls))
		requireOnlyTheCheckRunRead(t, fmt.Sprintf("row %q, the %s caller's read on %s,", row, read.caller, resultsPath(read.route)), calls)
		if bodies[read.route] == nil {
			bodies[read.route] = map[string]string{}
		}
		bodies[read.route][read.caller] = read.stack.normalized(t, raw)
	}
	for _, route := range []string{resultsRouteV1, resultsRouteV2} {
		if writer, readOnly := bodies[route]["writer"], bodies[route]["read-only"]; readOnly != writer {
			t.Errorf("row %q: on %s the read-only caller answered\n%s\nwant the writer's answer\n%s", row, resultsPath(route), readOnly, writer)
		}
	}
}

// issueOn makes an issue of project in parityRepo on stack, with verification as its Verification
// document, and answers its key.
func issueOn(t *testing.T, stack *parityStack, project, verification string) string {
	t.Helper()
	issue := issueInRepository(t, stack.rig.handler, project, parityRepo, "Read with no GitHub request")
	uploadDocument(t, stack.rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
	return issue.Key
}

// recordOn records a pass of check at commit on stack, as a person does, keeps its id among the
// stack's (parityStack.ids) and answers it.
func recordOn(t *testing.T, stack *parityStack, issueKey, check, commit string) string {
	t.Helper()
	response := recordResult(t, stack.rig.handler, issueKey, resultBody(check, "pass", commit, nil))
	if response.Code != http.StatusCreated {
		t.Fatalf("record %s at %s on the stack of %s: status=%d body=%s", check, commit, stack.who, response.Code, response.Body.String())
	}
	id := decodeBody[recordedResult](t, response).Result.ID
	stack.ids = append(stack.ids, id)
	return id
}

// standsOf is where result id of check stands in read, in short (standsText).
func standsOf(t *testing.T, read issueResults, check, id string) string {
	t.Helper()
	result := resultRead(t, read, check, id)
	if result.CommitStands == nil {
		return "no commit_stands"
	}
	return standsText(*result.CommitStands)
}

// standsText is where a result's commit stands, in short: the answer, the basis it stands at
// (basisText), and the reason it is not known.
func standsText(stands model.ResultCommitStands) string {
	text := stands.Answer
	if stands.Basis != nil {
		text += " " + basisText(*stands.Basis)
	}
	if stands.Reason != "" {
		text += " (" + stands.Reason + ")"
	}
	return text
}

// comparedText is what check compared its results with, in short: each basis (basisText), or
// nothing with the reason.
func comparedText(check displaymodel.CheckBlock) string {
	if len(check.ComparedWith) == 0 {
		return "nothing (" + check.ComparedNothing + ")"
	}
	bases := make([]string, 0, len(check.ComparedWith))
	for _, basis := range check.ComparedWith {
		bases = append(bases, basisText(basis))
	}
	return "[" + strings.Join(bases, ", ") + "]"
}

// basisText is a basis in short (parityBasisName), with the merge a branch basis names.
func basisText(basis model.CheckBasis) string {
	text := parityBasisName(&basis)
	if basis.MergeCommit != "" {
		text += fmt.Sprintf(" holding merge %.7s", basis.MergeCommit)
	}
	return text
}

// owedRead is one row of comparison_reads_owed: the read it owes, by its key, and the issues that
// owe it, each once.
type owedRead struct {
	kind, repo, ref, sha string
	number               int
	issues               []string
}

// key is the owed read's key in short.
func (o owedRead) key() string {
	return fmt.Sprintf("%s of %s (ref %q, sha %q, number %d)", o.kind, o.repo, o.ref, o.sha, o.number)
}

func (o owedRead) String() string {
	return o.key() + " owed by " + strings.Join(o.issues, ", ")
}

// owedReads is every row comparison_reads_owed holds, in key order.
func owedReads(t *testing.T, database *store.Store) []owedRead {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select kind, repo, ref, sha, number, issue_keys from comparison_reads_owed
		order by kind, repo, ref, sha, number
	`)
	if err != nil {
		t.Fatalf("read the owed GitHub reads (comparison_reads_owed): %v", err)
	}
	defer rows.Close()
	var owed []owedRead
	for rows.Next() {
		var read owedRead
		if err := rows.Scan(&read.kind, &read.repo, &read.ref, &read.sha, &read.number, &read.issues); err != nil {
			t.Fatalf("read an owed GitHub read: %v", err)
		}
		slices.Sort(read.issues)
		read.issues = slices.Compact(read.issues)
		owed = append(owed, read)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the owed GitHub reads (comparison_reads_owed): %v", err)
	}
	return owed
}

// requireOwed fails t, naming what, unless comparison_reads_owed holds exactly want, each owed by
// issue alone.
func requireOwed(t *testing.T, what string, database *store.Store, issue string, want ...owedRead) {
	t.Helper()
	got := []string{}
	for _, read := range owedReads(t, database) {
		got = append(got, read.String())
	}
	wanted := []string{}
	for _, read := range want {
		read.issues = []string{issue}
		wanted = append(wanted, read.String())
	}
	if !slices.Equal(got, wanted) {
		t.Errorf("%s left the owed reads %v, want %v", what, got, wanted)
	}
}

// drainOwedReads runs the delivery reconcile over stack's database and stand-in GitHub as the server
// runs it (delivery.Reconcile.Run, under the delivery-reconcile lease): its first pass at its start
// and a pass every second after it, until comparison_reads_owed holds no row, and then stops it and
// waits for it to return. It answers the GitHub requests the reconcile sent, by route. The wait is
// testwait.Eventually's, so a reconcile that never reads the owed row fails the row, naming kind,
// rather than holding it.
func drainOwedReads(t *testing.T, stack *parityStack, kind string) map[string]int {
	t.Helper()
	deps := stack.rig.deps
	reconcile := delivery.NewReconcile(deps.Store.Pool, deps.GitHub, deps.Events, deps.Attributor).
		FirstPassAtStart().TickEvery(time.Second)
	leases := storetest.RawLeases(t, deps.Store.Pool)
	before := stack.calls.snapshot()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		reconcile.Run(ctx, leases)
	}()
	stop := func() {
		cancel()
		testwait.Receive(t, kind+": the delivery reconcile to stop", stopped)
	}
	testcleanup.Add(t, stop)
	testwait.Eventually(t, kind+": the delivery reconcile to read the owed read and delete its row", func() bool {
		return len(owedReads(t, stack.rig.database)) == 0
	})
	stop()
	return stack.calls.since(before)
}

// landedEvents is each issue.github_read_landed event of issue, in order, as its payload's kind and
// repository.
func landedEvents(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select payload from events where issue_key = $1 and type = $2 order by id`, issue, githubReadLanded)
	if err != nil {
		t.Fatalf("read the %s events of %s: %v", githubReadLanded, issue, err)
	}
	defer rows.Close()
	landed := []string{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("read a %s event of %s: %v", githubReadLanded, issue, err)
		}
		var read struct {
			Kind string `json:"kind"`
			Repo string `json:"repo"`
		}
		if err := json.Unmarshal(payload, &read); err != nil {
			t.Fatalf("decode the %s payload %s: %v", githubReadLanded, payload, err)
		}
		landed = append(landed, fmt.Sprintf("kind %s, repo %s", read.Kind, read.Repo))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the %s events of %s: %v", githubReadLanded, issue, err)
	}
	return landed
}

// storedText is query's one text answer, or "nothing" where it answers null.
func storedText(t *testing.T, database *store.Store, query string) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce((`+query+`), 'nothing')`).Scan(&text); err != nil {
		t.Fatalf("read the stored answer (%s): %v", query, err)
	}
	return text
}

// storeDefaultBranch stores branch as repo's default branch, which the App can read, read at readAt,
// as the delivery reconcile stores GitHub's answer (repository_default_branches).
func storeDefaultBranch(t *testing.T, database *store.Store, repo, branch string, readAt time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into repository_default_branches (repo, branch, readable, read_at)
		values (lower($1), $2, true, $3)
		on conflict (repo) do update set branch = excluded.branch, readable = excluded.readable, read_at = excluded.read_at
	`, repo, branch, readAt); err != nil {
		t.Fatalf("store %s as the default branch of %s: %v", branch, repo, err)
	}
}

// storeDefaultBranchWhereHeld is storeDefaultBranch on a schema that holds
// repository_default_branches, and nothing on one that does not, where a read learns a default
// branch from GitHub alone. It reports whether it stored the row.
func storeDefaultBranchWhereHeld(t *testing.T, database *store.Store, repo, branch string, readAt time.Time) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(context.Background(),
		`select to_regclass('repository_default_branches') is not null`).Scan(&held); err != nil {
		t.Fatalf("ask whether the schema holds repository_default_branches: %v", err)
	}
	if held {
		storeDefaultBranch(t, database, repo, branch, readAt)
	}
	return held
}

// storeBranchAnswerAt is writeBranchAnswer read at at: whether branch of repo carries sha.
func storeBranchAnswerAt(t *testing.T, database *store.Store, repo, branch, sha string, onBranch bool, at time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into branch_commits (repo, branch, sha, on_branch, checked_at)
		values (lower($1), $2, $3, $4, $5)
		on conflict (repo, branch, sha) do update set on_branch = excluded.on_branch, checked_at = excluded.checked_at
	`, repo, branch, sha, onBranch, at); err != nil {
		t.Fatalf("store whether %s@%s is on %s: %v", repo, sha, branch, err)
	}
}

// storeCompareRefusal stores that GitHub refused a compare read of branch of repo as unseen at
// refusedAt (branch_compare_refusals).
func storeCompareRefusal(t *testing.T, database *store.Store, repo, branch string, refusedAt time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into branch_compare_refusals (repo, branch, refused_at)
		values (lower($1), $2, $3)
		on conflict (repo, branch) do update set refused_at = excluded.refused_at
	`, repo, branch, refusedAt); err != nil {
		t.Fatalf("store GitHub's refusal of a compare read of %s of %s: %v", branch, repo, err)
	}
}

// storeMergeWithNeitherTimeNorCommit stores pull request number of repo merged into base, headed at
// head and attributed to issue, with neither the time nor the commit of its merge (an empty
// merge_commit_sha), last read at checkedAt. The row is checked and judged by this build's rule
// (writeHeadOnBase), so the reconcile's head pass does not read it, and it holds no event time, so
// GitHub's answer to a read of it is written whatever that answer's updated_at.
func storeMergeWithNeitherTimeNorCommit(t *testing.T, database *store.Store, repo string, number int, head, issue, base string, checkedAt time.Time) {
	t.Helper()
	writeHeadOnBase(t, database, repo, number, head, "merged", issue, base)
	if _, err := database.Pool.Exec(context.Background(), `
		update pull_request_heads set merged_at = null, merge_commit_sha = '', event_at = null, checked_at = $3
		where repo = $1 and number = $2
	`, repo, number, checkedAt); err != nil {
		t.Fatalf("clear the merge of %s#%d: %v", repo, number, err)
	}
}

// writeKnownMergeAt is writeKnownMergeOnBase with at as the moment GitHub last updated the pull
// request (event_at) and the moment it was last read (checked_at), which an answer names as when
// its head was learned: each stack of a row stores the same moments, so the stacks' answers can be
// compared whole.
func writeKnownMergeAt(t *testing.T, database *store.Store, repo string, number int, head, issue, base, merge string, at time.Time) {
	t.Helper()
	writeKnownMergeOnBase(t, database, repo, number, head, issue, base, merge)
	if _, err := database.Pool.Exec(context.Background(), `
		update pull_request_heads set event_at = $3, checked_at = $3 where repo = $1 and number = $2
	`, repo, number, at); err != nil {
		t.Fatalf("set the moments %s#%d was updated and read at: %v", repo, number, err)
	}
}

// answerPullDetail makes github answer detail to every read of parityRepo's pull request number
// from now on.
func answerPullDetail(github *parityGitHub, number int, detail string) {
	github.mu.Lock()
	defer github.mu.Unlock()
	if github.details == nil {
		github.details = map[int]string{}
	}
	github.details[number] = detail
}

// mergedPullDetail is GitHub's answer to a read of parityRepo's pull request number: merged into
// main as merge at mergedAt, headed at head and titled after issue.
func mergedPullDetail(number int, head, issue, merge string, mergedAt time.Time) string {
	at := mergedAt.Format(time.RFC3339)
	return fmt.Sprintf(`{"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"closed","merged":true,"merged_at":%q,"merge_commit_sha":%q,"updated_at":%q,
		"head":{"ref":"legion/work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}`,
		number, issue+" the work", parityRepo, number, at, merge, at, head, parityRepo)
}

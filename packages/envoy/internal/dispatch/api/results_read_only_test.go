package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestAReadOnlyResultsReadAnswersAsAWriterInEveryState compares complete answers and owes on
// independent stacks. Each row asserts its answer, not just parity.
func TestAReadOnlyResultsReadAnswersAsAWriterInEveryState(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	unknown := model.CommitUnknown + " (" + model.ReasonReadFailed + ")"
	other := model.CommitOtherCommit
	atPull := model.CommitAtBasis + fmt.Sprintf(" pull request 61 at %.7s", headCommit)
	atMain := model.CommitAtBasis + " branch main"
	atIntegration := model.CommitAtBasis + " branch integration/x"
	pulls := func(sha string) owedRead { return owedRead{kind: "commit_pulls", repo: parityRepo, sha: sha} }
	branch := func(ref, sha string) owedRead {
		return owedRead{kind: "commit_on_branch", repo: parityRepo, ref: ref, sha: sha}
	}
	answerPulls := func(pair *parityPair, issue string) {
		pair.github.answersPulls(func(string) string { return parityOpenPull(61, headCommit, issue) })
	}
	// notAvailable is GitHub's 422 for a compare whose diff it cannot build, which
	// githubapp.Client.CommitOnBranch answers as a branch that does not carry the commit.
	notAvailable, err := os.ReadFile(filepath.Join("..", "githubapp", "testdata", "compare-not-available.json"))
	if err != nil {
		t.Fatal(err)
	}
	merge := func(t *testing.T, pair *parityPair, issue, base string) {
		pair.each(func(stack *parityStack) {
			writeKnownMergeAt(t, stack.rig.database, parityRepo, 51, headCommit, issue, base, baseMergeCommit, pair.clock.now().Add(-time.Hour))
		})
	}
	for _, row := range []struct {
		name, verification, check  string
		commits, before, after     []string
		owes                       []owedRead
		missingDefault, repeat, ci bool
		seed                       func(*testing.T, *parityPair, string)
		github                     func(*parityPair, string)
	}{
		{name: "1 the result's commit is a stored head", check: "k1", commits: []string{headCommit}, before: []string{atPull},
			seed: func(t *testing.T, p *parityPair, issue string) {
				p.each(func(s *parityStack) {
					storeParityHead(t, s.rig.database, 61, headCommit, issue, p.clock.now().Add(-time.Hour))
				})
			}},
		{name: "2 two result commits whose pull requests have never been read", commits: []string{behindHeadCommit, headCommit},
			before: []string{unknown, unknown}, after: []string{other, atPull}, owes: []owedRead{pulls(headCommit), pulls(behindHeadCommit)}, github: answerPulls},
		{name: "3 a repeated miss owes the same keys", commits: []string{behindHeadCommit, headCommit},
			before: []string{unknown, unknown}, owes: []owedRead{pulls(headCommit), pulls(behindHeadCommit)}, repeat: true, github: answerPulls},
		{name: "4 an answered commit read within its span", check: "k1", commits: []string{headCommit}, before: []string{other},
			seed: func(t *testing.T, p *parityPair, _ string) {
				p.each(func(s *parityStack) {
					storeParityPullRead(t, s.rig.database, parityRepo, headCommit, p.clock.now().Add(delivery.CommitPullReadStaleAfter))
				})
			}},
		{name: "5 an answered commit read past its span keeps its answer and owes", commits: []string{behindHeadCommit, headCommit},
			before: []string{other, atPull}, owes: []owedRead{pulls(behindHeadCommit)},
			seed: func(t *testing.T, p *parityPair, issue string) {
				p.each(func(s *parityStack) {
					storeParityHead(t, s.rig.database, 61, headCommit, issue, p.clock.now().Add(-time.Hour))
					storeParityPullRead(t, s.rig.database, parityRepo, behindHeadCommit, p.clock.now().Add(-time.Second))
				})
			}},
		{name: "6 a stored branch yes and hold", verification: parityAfterMergeCheck, check: "m1", commits: []string{integrationCommit},
			before: []string{atIntegration + fmt.Sprintf(" holding merge %.7s", baseMergeCommit)},
			seed: func(t *testing.T, p *parityPair, issue string) {
				merge(t, p, issue, "integration/x")
				p.each(func(s *parityStack) {
					writeBranchAnswer(t, s.rig.database, parityRepo, "integration/x", integrationCommit, true)
					storeParityHold(t, s.rig.database, parityRepo, integrationCommit, baseMergeCommit)
				})
			}},
		{name: "7 a stored branch refusal leaves each commit on that branch unknown and owes nothing", verification: parityAfterMergeCheck, check: "m1", commits: []string{strayCommit, integrationCommit},
			before: []string{unknown, unknown},
			seed: func(t *testing.T, p *parityPair, issue string) {
				merge(t, p, issue, "integration/x")
				p.each(func(s *parityStack) {
					storeCompareRefusal(t, s.rig.database, parityRepo, "integration/x", p.clock.now())
				})
			}},
		{name: "8 the stored repository is unreadable", verification: parityDefaultBranchCheck, check: "d1", commits: []string{mergeCommit},
			before: []string{model.CommitUnknown + " (" + model.ReasonRepositoryUnreadable + ")"},
			seed: func(t *testing.T, p *parityPair, _ string) {
				p.each(func(s *parityStack) {
					if _, err := s.rig.database.Pool.Exec(t.Context(), `update repository_default_branches set branch = '', readable = false`); err != nil {
						t.Fatal(err)
					}
				})
			}},
		{name: "9 a missing branch answer is owed", verification: parityDefaultBranchCheck, check: "d1", commits: []string{mergeCommit},
			before: []string{unknown}, owes: []owedRead{branch("main", mergeCommit)}},
		{name: "10 no stored default branch is unknown, not unreadable", verification: parityDefaultBranchCheck, check: "d1", commits: []string{mergeCommit},
			before: []string{unknown}, missingDefault: true, owes: []owedRead{{kind: "default_branch", repo: parityRepo}}},
		{name: "11 a stored branch no within its span", verification: parityDefaultBranchCheck, check: "d1", commits: []string{strayCommit}, before: []string{other},
			seed: func(t *testing.T, p *parityPair, _ string) {
				p.each(func(s *parityStack) {
					storeBranchAnswerAt(t, s.rig.database, parityRepo, "main", strayCommit, false, p.clock.now())
				})
			}},
		{name: "12 a stale default branch still answers and owes", verification: parityDefaultBranchCheck, check: "d1", commits: []string{mergeCommit},
			before: []string{atMain}, owes: []owedRead{{kind: "default_branch", repo: parityRepo}},
			seed: func(t *testing.T, p *parityPair, _ string) {
				p.each(func(s *parityStack) {
					storeDefaultBranch(t, s.rig.database, parityRepo, "main", p.clock.now().Add(-2*delivery.BranchCommitStaleAfter))
					writeBranchAnswer(t, s.rig.database, parityRepo, "main", mergeCommit, true)
				})
			}},
		{name: "13 two missing commits on one named branch owe two reads", verification: parityAfterMergeCheck, check: "m1",
			commits: []string{strayCommit, integrationCommit}, before: []string{unknown, unknown},
			owes: []owedRead{branch("integration/x", strayCommit), branch("integration/x", integrationCommit)},
			seed: func(t *testing.T, p *parityPair, issue string) { merge(t, p, issue, "integration/x") }},
		{name: "14 an after-merge walk keeps its stored answers with a stale default branch", verification: parityAfterMergeCheck, check: "m1",
			commits: []string{mergeCommit}, before: []string{atMain + fmt.Sprintf(" holding merge %.7s", baseMergeCommit)},
			owes: []owedRead{{kind: "default_branch", repo: parityRepo}},
			seed: func(t *testing.T, p *parityPair, issue string) {
				merge(t, p, issue, "main")
				p.each(func(s *parityStack) {
					storeDefaultBranch(t, s.rig.database, parityRepo, "main", p.clock.now().Add(-2*delivery.BranchCommitStaleAfter))
					writeBranchAnswer(t, s.rig.database, parityRepo, "main", mergeCommit, true)
					storeParityHold(t, s.rig.database, parityRepo, mergeCommit, baseMergeCommit)
				})
			}},
		{name: "15 a merged branch still answers with no stored default branch", verification: parityAfterMergeCheck, check: "m1",
			commits: []string{baseMergeCommit}, before: []string{atMain + fmt.Sprintf(" holding merge %.7s", baseMergeCommit)},
			missingDefault: true, owes: []owedRead{{kind: "default_branch", repo: parityRepo}},
			// The merge recorded main as carrying its own merge commit, kept for good
			// (delivery.UpsertPullRequestHead): the stored yes the branch answers from.
			seed: func(t *testing.T, p *parityPair, issue string) {
				merge(t, p, issue, "main")
				p.each(func(s *parityStack) {
					writeBranchAnswer(t, s.rig.database, parityRepo, "main", baseMergeCommit, true)
				})
			}},
		{name: "16 CI reads the head only after the owed read learns it", verification: ciCheckBlock("c1", ciCheckKept) + "\n" + parityBeforeMergeCheck,
			check: "k1", commits: []string{headCommit}, before: []string{unknown}, after: []string{atPull}, owes: []owedRead{pulls(headCommit)}, ci: true,
			github: func(p *parityPair, issue string) {
				answerPulls(p, issue)
				p.github.listsRuns(headCommit, completedRun(11, ciCheckRun, "success"))
			}},
		{name: "17 an owe reads neither pull requests nor their rate-limited commit messages", check: "k1", commits: []string{headCommit},
			before: []string{unknown}, owes: []owedRead{pulls(headCommit)},
			github: func(p *parityPair, issue string) {
				p.github.answersPulls(func(string) string {
					return "[" + parityOpenPullTitled(61, headCommit, issue+" the work") + "," + parityOpenPullTitled(62, newHeadCommit, "Tidy the build") + "]"
				})
				p.github.limitsCommitsOf(62)
			}},
		{name: "18 a stored row newer than GitHub stays until and after the owed read", check: "k1", commits: []string{headCommit},
			before: []string{unknown}, after: []string{other}, owes: []owedRead{pulls(headCommit)},
			seed: func(t *testing.T, p *parityPair, issue string) {
				p.each(func(s *parityStack) {
					storeParityHead(t, s.rig.database, 61, newHeadCommit, issue, p.clock.now().Add(-time.Hour))
				})
			}, github: answerPulls},
		{name: "19 two owed commits name one pull request", commits: []string{headCommit, newHeadCommit},
			before: []string{unknown, unknown}, after: []string{atPull, other}, owes: []owedRead{pulls(headCommit), pulls(newHeadCommit)},
			github: func(p *parityPair, issue string) {
				p.github.answersPulls(func(sha string) string {
					if sha == headCommit {
						return "[" + parityOpenPullUpdated(61, headCommit, issue+" the work", "2026-11-07T07:15:08Z") + "]"
					}
					return "[" + parityOpenPullUpdated(61, newHeadCommit, issue+" the work", "2026-11-05T07:15:08Z") + "]"
				})
			}},
		{name: "20 a writer after a read-only owe gives the same answer", check: "k1", commits: []string{headCommit},
			before: []string{unknown}, owes: []owedRead{pulls(headCommit)}, repeat: true},
		{name: "21 another issue's stored head holds only its own commit off the queue", commits: []string{behindHeadCommit, headCommit},
			before: []string{unknown, unknown}, after: []string{other, other}, owes: []owedRead{pulls(behindHeadCommit)},
			seed: func(t *testing.T, p *parityPair, _ string) {
				p.each(func(s *parityStack) {
					other := issueInRepository(t, s.rig.handler, "ROZ", parityRepo, "Other work")
					storeParityHead(t, s.rig.database, 71, headCommit, other.Key, p.clock.now().Add(-time.Hour))
				})
			}},
		{name: "22 a missing branch answer whose owed compare GitHub answers 422 not_available", verification: parityDefaultBranchCheck,
			check: "d1", commits: []string{mergeCommit}, before: []string{unknown}, after: []string{other},
			owes: []owedRead{branch("main", mergeCommit)},
			// GitHub answers not_available only where the branch does not carry the commit, since a
			// branch that carries it leaves an empty diff. So the owed read stores a no, and the
			// result is at another commit once it lands, where a failed read leaves it unknown.
			github: func(p *parityPair, _ string) {
				p.github.answersCompare(func(string, string) (int, string) {
					return http.StatusUnprocessableEntity, string(notAvailable)
				})
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, appKey)
			verification := row.verification
			if verification == "" {
				verification = siblingChecks
			}
			issue := pair.issue(t, "ROW", verification)
			if !row.missingDefault {
				pair.defaultBranches(t, parityRepo)
			}
			if row.seed != nil {
				row.seed(t, pair, issue)
			}
			checks := make([]string, len(row.commits))
			unansweredWhile(row.owes, pair.github.failsPullsOf, func() {
				for index, commit := range row.commits {
					check := row.check
					if check == "" {
						check = []string{"k1", "k3"}[index]
					}
					checks[index] = check
					pair.record(t, issue, check, commit)
				}
			})
			if row.github != nil {
				row.github(pair, issue)
			}
			assert := func(read parityRead, want []string) {
				t.Helper()
				for index, check := range checks {
					if got := standsOf(t, read.writer, check, pair.writer.ids[index]); got != want[index] {
						t.Errorf("%s result %d = %s, want %s", row.name, index, got, want[index])
					}
				}
			}
			first := pair.read(t, issue, row.name)
			assert(first, row.before)
			first.callsNone(t)
			requireOwedSet(t, row.name, pair.readOnly.rig.database, issue, row.owes...)
			if row.repeat {
				second := pair.read(t, issue, row.name+" again")
				assert(second, row.before)
				second.callsNone(t)
				if first.writerBody != second.writerBody {
					t.Errorf("repeated owe changed the body\n%s\n%s", first.writerBody, second.writerBody)
				}
				after := pair.writersRead(t, issue, "writer after read-only owe")
				if after.writerBody != first.writerBody {
					t.Errorf("writer after read-only owe changed the body\n%s\n%s", after.writerBody, first.writerBody)
				}
				requireOwedSet(t, row.name, pair.readOnly.rig.database, issue, row.owes...)
			}
			if row.after != nil {
				pair.drain(t)
				read := pair.read(t, issue, row.name+" after the drain")
				assert(read, row.after)
				if row.ci {
					read.calls(t, parityCheckRuns, 1)
					assertDerived(t, checkOf(t, read.writer, "c1"), 11, ciCheckRun, "success", model.CIStatePass, headCommit)
				} else {
					read.callsNone(t)
				}
			}
		})
	}
}

// Linked results use the linked repository's stored readability, heads and branches. In
// particular a missing default branch is read_failed, not repository_unreadable.
func TestAReadOnlyResultsReadOfALinkedRepositoryAnswersAsAWriter(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, row := range []struct {
		name            string
		branch, missing bool
	}{
		{"1 a linked head is owed and then learned", false, false},
		{"2 a linked merge is learned before its branch answers", true, false},
		{"3 a linked repository with no stored default branch", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const toolsHead = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
			const toolsMerge = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
			pair := newParityPair(t, appKey)
			pair.github.linksTo(parityLinked{held: []string{toolsHead, toolsMerge}, states: map[int]string{7: "merged"}, branches: map[string][]string{}})
			verification := parityBeforeMergeCheck
			if row.branch {
				verification = parityChecksOfEachWhen
			}
			issue := pair.issue(t, "ROL", verification)
			pair.defaultBranches(t, parityRepo)
			if !row.missing {
				pair.defaultBranches(t, parityLinkedRepo)
			}
			pair.each(func(s *parityStack) {
				linkPullRequests(t, s.rig.handler, issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
				storeParityHead(t, s.rig.database, 5, headCommit, issue, pair.clock.now().Add(-time.Hour))
			})
			linkedPulls := []owedRead{{kind: "commit_pulls", repo: parityLinkedRepo, sha: toolsHead}}
			unansweredWhile(linkedPulls, pair.github.failsPullsOf, func() { pair.record(t, issue, "k1", toolsHead) })
			if row.branch {
				pair.record(t, issue, "k4", toolsMerge)
			}
			pair.takenAsLinked(t, 0)
			merge := ""
			if row.branch {
				merge = toolsMerge
			}
			pair.github.namesLinkedPulls(toolsHead, parityLinkedPull(7, toolsHead, "integration/x", merge))
			first := pair.read(t, issue, "linked miss")
			if got := standsOf(t, first.writer, "k1", pair.writer.ids[0]); got != model.CommitUnknown+" ("+model.ReasonReadFailed+")" {
				t.Errorf("linked miss = %s", got)
			}
			if got := resultRead(t, first.writer, "k1", pair.writer.ids[0]).CommitStands.Repo; got != parityLinkedRepo {
				t.Errorf("linked result names repo %q", got)
			}
			first.callsNone(t)
			want := linkedPulls
			if row.missing {
				want = append(want, owedRead{kind: "default_branch", repo: parityLinkedRepo})
			}
			requireOwedSet(t, row.name, pair.readOnly.rig.database, issue, want...)
			if row.missing {
				return
			}
			pair.drain(t)
			second := pair.read(t, issue, "linked answer after the drain")
			standsAtBasis(t, second.writer, "k1", pair.writer.ids[0], fmt.Sprintf("pull request 7 at %.7s of %s", toolsHead, parityLinkedRepo))
			if row.branch {
				standsAtBasis(t, second.writer, "k4", pair.writer.ids[1], "branch integration/x of "+parityLinkedRepo)
			}
			second.callsNone(t)
		})
	}
}

func ciCheckAtLearnedHead(t *testing.T, appKey, project string) (pair *parityPair, issue, atHead string) {
	t.Helper()
	pair = newParityPair(t, appKey)
	issue = pair.issue(t, project, ciCheckBlock("c1", ciCheckKept)+"\n"+parityBeforeMergeCheck)
	pair.defaultBranches(t, parityRepo)
	unansweredWhile([]owedRead{{kind: "commit_pulls", repo: parityRepo, sha: headCommit}}, pair.github.failsPullsOf, func() {
		pair.record(t, issue, "k1", headCommit)
	})
	pair.github.answersPulls(func(string) string { return parityOpenPull(5, headCommit, issue) })
	pair.github.listsRuns(headCommit, completedRun(11, ciCheckRun, "success"))
	return pair, issue, fmt.Sprintf("pull request 5 at %.7s", headCommit)
}

// The first read owes the head; one delivery pass learns it. Only the read after that pass can
// derive CI at it. Both callers give the same complete body before and after that pass.
func TestACheckCIProvesIsAnsweredFromTheHeadItsFirstReadLearned(t *testing.T) {
	t.Parallel()
	pair, issue, atHead := ciCheckAtLearnedHead(t, fixtureAppPEM(t), "RON")
	first := pair.read(t, issue, "first read owes the head")
	first.callsNone(t)
	if ci := checkOf(t, first.writer, "c1").CI; ci == nil || ci.Case != ciCaseNoHead {
		t.Fatalf("first CI = %+v, want no_head", ci)
	}
	pair.drain(t)
	read := pair.read(t, issue, "read after the head was learned")
	standsAtBasis(t, read.writer, "k1", pair.writer.ids[0], atHead)
	ci := checkOf(t, read.writer, "c1")
	assertDerived(t, ci, 11, ciCheckRun, "success", model.CIStatePass, headCommit)
	read.calls(t, parityPulls, 0)
	read.calls(t, parityCheckRuns, 1)
}

func (p *parityPair) defaultBranches(t *testing.T, repos ...string) {
	t.Helper()
	p.each(func(s *parityStack) {
		for _, repo := range repos {
			storeDefaultBranch(t, s.rig.database, repo, "main", p.clock.now())
		}
	})
}

func storeParityPullRead(t *testing.T, database *store.Store, repo, sha string, until time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into commit_pull_reads (repo, sha, not_before, answered) values (lower($1), $2, $3, true)`, repo, sha, until); err != nil {
		t.Fatal(err)
	}
}

func storeParityHold(t *testing.T, database *store.Store, repo, commit, merge string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`, repo, commit, merge); err != nil {
		t.Fatal(err)
	}
}

func requireOwedSet(t *testing.T, what string, database *store.Store, issue string, want ...owedRead) {
	t.Helper()
	slices.SortFunc(want, func(a, b owedRead) int {
		for _, pair := range [][2]string{{a.kind, b.kind}, {a.repo, b.repo}, {a.ref, b.ref}, {a.sha, b.sha}} {
			if order := strings.Compare(pair[0], pair[1]); order != 0 {
				return order
			}
		}
		return a.number - b.number
	})
	requireOwed(t, what, database, issue, want...)
}

// drain is a replayable step, so every oracle runs the same real delivery pass. The pass takes
// wall time; its checked_at is put on the row's held results clock so complete bodies compare
// the same moment, not the elapsed time between running two independent stacks.
func (p *parityPair) drain(t *testing.T) {
	t.Helper()
	p.each(func(s *parityStack) {
		drainOwedReads(t, s, "parity")
		if _, err := s.rig.database.Pool.Exec(t.Context(), `update pull_request_heads set checked_at = $1 where checked_at is not null`, p.clock.now()); err != nil {
			t.Fatal(err)
		}
	})
}

// parityRepo is the repository the stand-in GitHub holds and the test's issues resolve to; its
// default branch is main.
const parityRepo = "acme/widgets"

// parityLinkedRepo is the second repository the stand-in GitHub holds once a test gives it one
// (parityGitHub.linksTo): one a test's issue links a pull request in and does not resolve to. Its
// default branch is main too.
const parityLinkedRepo = "acme/tools"

// behindHeadCommit is a commit a push left behind: GitHub names a pull request for it whose head
// is another commit.
const behindHeadCommit = "7777777777777777777777777777777777777777"

// The table's Verification documents: one check of each `when`, and one document holding all
// three.
const (
	parityBeforeMergeCheck   = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\nThe server records a result against a check.\n:::\n"
	parityAfterMergeCheck    = ":::check{#m1 when=\"after_merge\"}\nThe branch the work merged into carries the commit.\n:::\n"
	parityDefaultBranchCheck = ":::check{#d1 when=\"default_branch\"}\nThe trunk carries the commit.\n:::\n"
	parityChecksOfEachWhen   = parityBeforeMergeCheck + "\n" + afterMergeAndDefaultChecks
)

// The stand-in GitHub's routes, which name the calls a read makes. A call about parityLinkedRepo
// is counted apart, under parityLinkedCall's name.
const (
	parityInstallation = "GET /repos/{owner}/{repo}/installation"
	parityToken        = "POST /app/installations/{id}/access_tokens"
	parityRepository   = "GET /repos/{owner}/{repo}"
	parityCommit       = "GET /repos/{owner}/{repo}/commits/{sha}"
	parityPulls        = "GET /repos/{owner}/{repo}/commits/{sha}/pulls"
	parityPull         = "GET /repos/{owner}/{repo}/pulls/{number}"
	parityPullCommits  = "GET /repos/{owner}/{repo}/pulls/{number}/commits"
	parityCompare      = "GET /repos/{owner}/{repo}/compare/{basehead}"
	parityCheckRuns    = "GET /repos/{owner}/{repo}/commits/{sha}/check-runs"
)

// parityLinkedCall is the name a call of route about parityLinkedRepo is counted under.
func parityLinkedCall(route string) string {
	return route + " of " + parityLinkedRepo
}

// parityTestSession is the session both tokens act for.
const parityTestSession = "ses_parity"

// The two tokens of one identity every stack's stub broker knows (parityPair.stack): a machine
// login's token holding the person scope and not narrowed, which the writer's reads present, and
// the same login's token narrowed to reading (read-person), which the read-only reads present.
// Both act for the same session and the same person
// (TestANarrowedTokenActsAsItsIdentityAndOnlyReads).
const (
	parityWriterToken   = "a-token-that-writes"
	parityReadOnlyToken = "a-token-narrowed-to-reading"
)

// parityClock is the clock every stack's results reads take each moment from
// (server.resultsClock). It stands still until the test moves it.
type parityClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *parityClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// set puts the clock at at, so a step run again on another stack runs at the moment it first ran
// (parityPair.replayed).
func (c *parityClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

// parityGitHub is the script one stack's stand-in GitHub answers from: the pull requests GitHub
// names for a commit of parityRepo (none until the test sets any), a
// compare read's HTTP status and status field, or for a status other than 200 the body GitHub sends
// with it (200 and diverged until the test sets them), the pull requests of it whose commits GitHub
// refuses to list for a rate limit (limitsCommitsOf), the commits whose pull requests GitHub fails to
// list (failsPullsOf), the check runs it lists at each of its commits (listsRuns), and
// parityLinkedRepo, which the stand-in holds only once the test gives it one (linksTo). A row
// changes the script through parityScript, which makes each change on the script of every stack.
type parityGitHub struct {
	mu      sync.Mutex
	pulls   func(sha string) string
	compare func(base, head string) (int, string)
	limited map[int]bool
	// failing holds, as repo@sha, each commit whose pull requests GitHub answers 500 for.
	failing map[string]bool
	runs    map[string][]map[string]any
	details map[int]string
	linked  *parityLinked
}

// parityLinked is parityLinkedRepo as the script answers it, as linkedGitHub answers each of its
// repositories: the commits it holds, which parityRepo does not; the state of each of its pull
// requests by number, open or merged, any other being GitHub's 404; the pull requests GitHub
// names for each commit, a JSON array each, none until the test names any (namesLinkedPulls);
// and the commits each of its branches carries (compare).
type parityLinked struct {
	held     []string
	states   map[int]string
	pulls    map[string]string
	branches map[string][]string
}

// compare is GitHub's answer to a compare read of parityLinkedRepo: 404 for a commit it does not
// hold, which is what GitHub answers a compare naming a commit it cannot find, `behind` for a
// commit base carries, and `diverged` for every other.
func (l *parityLinked) compare(base, head string) (int, string) {
	switch {
	case !slices.Contains(l.held, head):
		return http.StatusNotFound, ""
	case slices.Contains(l.branches[base], head):
		return http.StatusOK, "behind"
	}
	return http.StatusOK, "diverged"
}

func (g *parityGitHub) answersPulls(pulls func(sha string) string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = pulls
}

func (g *parityGitHub) answersCompare(compare func(base, head string) (int, string)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.compare = compare
}

// limitsCommitsOf makes GitHub refuse every read of the commits of parityRepo's pull request
// number for a rate limit from now on, as it refuses a request once an installation's budget is
// spent: 403, no requests remaining and a Retry-After.
func (g *parityGitHub) limitsCommitsOf(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.limited == nil {
		g.limited = map[int]bool{}
	}
	g.limited[number] = true
}

// failsPullsOf makes GitHub answer 500, which no read retries, to each read of the pull requests of
// sha in repo while fail holds, and answer it as the script says once it does not.
func (g *parityGitHub) failsPullsOf(repo, sha string, fail bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failing == nil {
		g.failing = map[string]bool{}
	}
	g.failing[repo+"@"+sha] = fail
}

// listsRuns makes GitHub list runs as the check runs of parityRepo's commit sha from now on, on
// one page.
func (g *parityGitHub) listsRuns(sha string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.runs == nil {
		g.runs = map[string][]map[string]any{}
	}
	g.runs[sha] = runs
}

// linksTo makes the stand-in hold parityLinkedRepo as linked says, from now on.
func (g *parityGitHub) linksTo(linked parityLinked) {
	g.mu.Lock()
	defer g.mu.Unlock()
	linked.pulls = map[string]string{}
	g.linked = &linked
}

// namesLinkedPulls makes GitHub answer pulls, a JSON array, as the pull requests of sha in
// parityLinkedRepo from now on.
func (g *parityGitHub) namesLinkedPulls(sha, pulls string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.linked.pulls[sha] = pulls
}

// parityScript is a row's GitHub script. Each change of it is a step of the row, made on the
// script of every stack (parityPair.each), so each stack's stand-in answers as the row's script
// stood when the step it is running was made.
type parityScript struct {
	pair *parityPair
}

func (s parityScript) answersPulls(pulls func(sha string) string) {
	s.pair.each(func(stack *parityStack) { stack.github.answersPulls(pulls) })
}

func (s parityScript) answersCompare(compare func(base, head string) (int, string)) {
	s.pair.each(func(stack *parityStack) { stack.github.answersCompare(compare) })
}

func (s parityScript) limitsCommitsOf(number int) {
	s.pair.each(func(stack *parityStack) { stack.github.limitsCommitsOf(number) })
}

func (s parityScript) listsRuns(sha string, runs ...map[string]any) {
	s.pair.each(func(stack *parityStack) { stack.github.listsRuns(sha, runs...) })
}

func (s parityScript) linksTo(linked parityLinked) {
	s.pair.each(func(stack *parityStack) { stack.github.linksTo(linked) })
}

func (s parityScript) namesLinkedPulls(sha, pulls string) {
	s.pair.each(func(stack *parityStack) { stack.github.namesLinkedPulls(sha, pulls) })
}

func (s parityScript) failsPullsOf(repo, sha string, fail bool) {
	s.pair.each(func(stack *parityStack) { stack.github.failsPullsOf(repo, sha, fail) })
}

// unansweredWhile runs records while GitHub fails, through fails, each read of a commit's pull
// requests that owed names, so the record's read-through of each such commit stores no answered
// read (delivery.ReadThroughCommitPulls), as a record whose read GitHub failed leaves it, and the
// read after it owes that commit. GitHub answers those reads again once records returns, for the
// reconcile's read of what the row owes.
func unansweredWhile(owed []owedRead, fails func(repo, sha string, fail bool), records func()) {
	for _, read := range owed {
		if read.kind == "commit_pulls" {
			fails(read.repo, read.sha, true)
		}
	}
	records()
	for _, read := range owed {
		if read.kind == "commit_pulls" {
			fails(read.repo, read.sha, false)
		}
	}
}

// holds is whether repo holds sha: parityLinkedRepo the commits the script names it, and
// parityRepo every other commit.
func (g *parityGitHub) holds(repo, sha string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	linked := g.linked != nil && slices.Contains(g.linked.held, sha)
	if repo == parityLinkedRepo {
		return linked
	}
	return !linked
}

// parityCalls counts one stand-in's requests by route, a request about parityLinkedRepo under
// parityLinkedCall's name.
type parityCalls struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *parityCalls) add(route string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[route]++
}

func (c *parityCalls) snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.counts)
}

// since is the requests made after before was taken, by route, each route asked at least once.
func (c *parityCalls) since(before map[string]int) map[string]int {
	made := map[string]int{}
	for route, count := range c.snapshot() {
		if count > before[route] {
			made[route] = count - before[route]
		}
	}
	return made
}

// parityStandIn serves script to one stack and counts that stack's requests in calls.
func parityStandIn(t *testing.T, script *parityGitHub, calls *parityCalls) string {
	t.Helper()
	mux := http.NewServeMux()
	repoOf := func(r *http.Request) string { return r.PathValue("owner") + "/" + r.PathValue("repo") }
	route := func(pattern string, serve func(w http.ResponseWriter, r *http.Request)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if repoOf(r) == parityLinkedRepo {
				calls.add(parityLinkedCall(pattern))
			} else {
				calls.add(pattern)
			}
			serve(w, r)
		})
	}
	// unread answers 404 for a repository the App cannot read, and reports whether it did: every
	// repository but parityRepo and, once the stand-in holds it, parityLinkedRepo.
	unread := func(w http.ResponseWriter, r *http.Request) bool {
		script.mu.Lock()
		readable := repoOf(r) == parityRepo || (repoOf(r) == parityLinkedRepo && script.linked != nil)
		script.mu.Unlock()
		if readable {
			return false
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
		return true
	}
	route(parityInstallation, func(w http.ResponseWriter, r *http.Request) {
		if !unread(w, r) {
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
		}
	})
	route(parityToken, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	route(parityRepository, func(w http.ResponseWriter, r *http.Request) {
		if !unread(w, r) {
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, repoOf(r))
		}
	})
	route(parityCommit, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		sha := r.PathValue("sha")
		if !script.holds(repoOf(r), sha) {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, sha)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, sha)
	})
	route(parityPulls, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		sha := r.PathValue("sha")
		script.mu.Lock()
		failing := script.failing[repoOf(r)+"@"+sha]
		pulls, named := script.pulls, ""
		if repoOf(r) == parityLinkedRepo {
			pulls, named = nil, script.linked.pulls[sha]
		}
		script.mu.Unlock()
		if failing {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		if pulls != nil {
			named = pulls(sha)
		}
		if named == "" {
			named = `[]`
		}
		fmt.Fprint(w, named)
	})
	route(parityPull, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		number, _ := strconv.Atoi(r.PathValue("number"))
		state := ""
		detail := ""
		script.mu.Lock()
		if repoOf(r) == parityRepo {
			detail = script.details[number]
		}
		if repoOf(r) == parityLinkedRepo {
			state = script.linked.states[number]
		}
		script.mu.Unlock()
		if detail != "" {
			fmt.Fprint(w, detail)
			return
		}
		switch state {
		case "open":
			fmt.Fprintf(w, `{"number":%d,"state":"open","merged":false,"merged_at":null}`, number)
		case "merged":
			fmt.Fprintf(w, `{"number":%d,"state":"closed","merged":true,"merged_at":"2026-11-14T00:00:00Z"}`, number)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	})
	route(parityPullCommits, func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.PathValue("number"))
		script.mu.Lock()
		limited := repoOf(r) == parityRepo && script.limited[number]
		script.mu.Unlock()
		if limited {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 77."}`)
			return
		}
		fmt.Fprint(w, `[]`)
	})
	route(parityCheckRuns, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		script.mu.Lock()
		listed := script.runs[r.PathValue("sha")]
		script.mu.Unlock()
		// Every run is on the first page, and parityLinkedRepo lists none.
		runs := []map[string]any{}
		if repoOf(r) == parityRepo && r.URL.Query().Get("page") == "1" && listed != nil {
			runs = listed
		}
		body, err := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs})
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
	})
	route(parityCompare, func(w http.ResponseWriter, r *http.Request) {
		if unread(w, r) {
			return
		}
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		script.mu.Lock()
		compare := script.compare
		if repoOf(r) == parityLinkedRepo {
			compare = script.linked.compare
		}
		script.mu.Unlock()
		status, comparison := http.StatusOK, "diverged"
		if compare != nil {
			status, comparison = compare(base, head)
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			if comparison != "" {
				_, _ = fmt.Fprint(w, comparison)
				return
			}
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		fmt.Fprintf(w, `{"status":%q}`, comparison)
	})
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

// parityOpenPull is GitHub's answer naming one open pull request of parityRepo whose head is
// head, titled after issueKey, whichever commit was asked about.
func parityOpenPull(number int, head, issueKey string) string {
	return "[" + parityOpenPullTitled(number, head, issueKey+" the work") + "]"
}

// parityOpenPullTitled is one open pull request of parityRepo as GitHub's answer naming a
// commit's pull requests lists it: headed at head, titled title, from the branch legion/x of
// parityRepo into main, its body empty.
func parityOpenPullTitled(number int, head, title string) string {
	return parityOpenPullUpdated(number, head, title, "2026-11-05T07:15:08Z")
}

// parityOpenPullUpdated is parityOpenPullTitled with updatedAt as GitHub's updated_at of it.
func parityOpenPullUpdated(number int, head, title, updatedAt string) string {
	return fmt.Sprintf(`{"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":%q,
		"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}`,
		number, title, parityRepo, number, updatedAt, head, parityRepo)
}

// parityLinkedPull is GitHub's answer naming one pull request of parityLinkedRepo whose head is
// head, from a branch of that repository into base: open where mergeCommit is "", and else merged
// as mergeCommit. Its title names no issue, so the row a read-through writes of it is attributed
// to none, and only the issue's link makes it the issue's.
func parityLinkedPull(number int, head, base, mergeCommit string) string {
	state := `"state":"open","merged_at":null,"merge_commit_sha":null`
	if mergeCommit != "" {
		state = fmt.Sprintf(`"state":"closed","merged_at":"2026-11-14T00:00:00Z","merge_commit_sha":%q`, mergeCommit)
	}
	return fmt.Sprintf(`[{"number":%d,"title":"The second half of the work","body":"","html_url":"https://github.com/%s/pull/%d",
		%s,"updated_at":"2026-11-14T00:00:00Z",
		"head":{"ref":"work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":%q}}]`,
		number, parityLinkedRepo, number, state, head, parityLinkedRepo, base)
}

// parityStack is one stack a row runs: its server, its stand-in's script and calls, the token its
// own reads present, and the id of each result recorded on it, in the order recorded.
type parityStack struct {
	who    string
	rig    *brokerTokenRig
	github *parityGitHub
	calls  *parityCalls
	token  string
	ids    []string
	// documentClock is the fake clock rig's document service runs on, which settleAndQuiesce
	// moves to each settlement it armed.
	documentClock *clocktest.Fake
}

// parityPair is one row's stacks, on one clock and one GitHub script: the read-only stack, which
// the row's read-only reads read, and the writer's stack, the oracle a read-only read is compared
// with. Every step the row runs on the read-only stack is kept with the moment it ran at, so the
// oracle of each read is a stack built by running the same steps the read-only stack ran before
// that read (read, replayed).
type parityPair struct {
	clock  *parityClock
	github parityScript
	caller *brokerCaller
	appKey string
	// writing and narrowed are what every stack's stub broker says of parityWriterToken and of
	// parityReadOnlyToken.
	writing, narrowed ciphertoken.Introspection
	// writer is the writer's stack: until the row's first read a stack that ran every step the
	// read-only stack ran, and from then on the oracle of the last read.
	writer   *parityStack
	readOnly *parityStack
	// steps is every step the read-only stack ran, in order.
	steps []parityStep
	// spent is whether writer has made a writer's read the read-only stack did not make, so the
	// next read's oracle is built again.
	spent bool
	// tracer is installed on the pool of every stack built after it is set (testServerOptions'
	// tracer); nil leaves the pools untraced.
	tracer pgx.QueryTracer
}

// parityStep is one step of a row and the moment of the row's clock it ran at.
type parityStep struct {
	at  time.Time
	run func(stack *parityStack)
}

// newParityPair builds a row's two first stacks, on a clock of its own and a GitHub App whose key
// is appKey (stack).
func newParityPair(t *testing.T, appKey string) *parityPair {
	t.Helper()
	pair := newParityIdentity(t, appKey)
	pair.writer = pair.stack(t, "the writer's read", parityWriterToken)
	pair.readOnly = pair.stack(t, "the read-only read", parityReadOnlyToken)
	return pair
}

// newParityIdentity is a pair with no stack yet: its clock, its caller, and what every stack's
// stub broker says of parityWriterToken and of parityReadOnlyToken. A test that reads one stack
// with both tokens builds that one stack alone from it (stack).
func newParityIdentity(t *testing.T, appKey string) *parityPair {
	t.Helper()
	pair := &parityPair{
		clock:  &parityClock{at: time.Now().UTC().Truncate(time.Second)},
		caller: newBrokerCaller(t),
		appKey: appKey,
	}
	pair.github = parityScript{pair: pair}
	pair.narrowed = ciphertokentest.NarrowedAnswers(t, pair.caller.jkt, parityTestSession, time.Now().Add(pastTheRun).Unix())["machine-login"]
	pair.writing = pair.narrowed
	pair.writing.ProjectScope, pair.writing.Scope = ciphertoken.ProjectScopePerson, ""
	return pair
}

// stack is a fresh stack of the row: the package's test server with the stub broker, the pair's
// GitHub App and clock, a stand-in GitHub of its own, whose stub broker knows both tokens, and its
// document service on a fake clock of its own. Its own reads present token.
func (p *parityPair) stack(t *testing.T, who, token string) *parityStack {
	t.Helper()
	stack := &parityStack{who: who, token: token, github: &parityGitHub{}, calls: &parityCalls{counts: map[string]int{}}, documentClock: clocktest.New(time.Now())}
	stack.rig = newBrokerTokenRigOn(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: p.appKey},
		githubAPIBase: parityStandIn(t, stack.github, stack.calls),
		documentClock: stack.documentClock,
		tracer:        p.tracer,
	})
	stack.rig.served.resultsClock = p.clock.now
	stack.rig.broker.Says(parityWriterToken, p.writing)
	stack.rig.broker.Says(parityReadOnlyToken, p.narrowed)
	return stack
}

// each runs step on the writer's stack and then on the read-only stack, and keeps it among the
// row's steps. Once the writer's stack has made a read of its own it runs on the read-only stack
// alone, and the next read's oracle runs it in its place among the others (replayed).
func (p *parityPair) each(step func(stack *parityStack)) {
	p.steps = append(p.steps, parityStep{at: p.clock.now(), run: step})
	if !p.spent {
		step(p.writer)
	}
	step(p.readOnly)
}

// replayed is a fresh writer's stack that has run every step of the row, each at the moment it
// ran on the read-only stack: the state the read-only stack holds, its claims, settles, holds
// and cache entries among it, made by the same steps rather than set by hand.
func (p *parityPair) replayed(t *testing.T) *parityStack {
	t.Helper()
	oracle := p.stack(t, "the writer's read", parityWriterToken)
	now := p.clock.now()
	for _, step := range p.steps {
		p.clock.set(step.at)
		step.run(oracle)
	}
	p.clock.set(now)
	return oracle
}

// issue makes the same issue of project in parityRepo on every stack, with verification as its
// Verification document, and answers its key.
func (p *parityPair) issue(t *testing.T, project, verification string) string {
	t.Helper()
	keys := map[string]bool{}
	p.each(func(stack *parityStack) {
		issue := issueInRepository(t, stack.rig.handler, project, parityRepo, "Read as a writer reads")
		uploadDocument(t, stack.rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", verification)
		keys[issue.Key] = true
	})
	if len(keys) != 1 {
		t.Fatalf("the two stacks made the issues %v, want one key", slices.Collect(maps.Keys(keys)))
	}
	return slices.Collect(maps.Keys(keys))[0]
}

// record records a pass of check at commit on every stack, as a person does.
func (p *parityPair) record(t *testing.T, issueKey, check, commit string) {
	t.Helper()
	p.each(func(stack *parityStack) {
		response := recordResult(t, stack.rig.handler, issueKey, resultBody(check, "pass", commit, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s at %s on %s's stack: status=%d body=%s", check, commit, stack.who, response.Code, response.Body.String())
		}
		stack.ids = append(stack.ids, decodeBody[recordedResult](t, response).Result.ID)
	})
}

// takenAsLinked asserts that each stack stored the result it recorded at index with
// parityLinkedRepo as its commit's repository, as the record route stores a result at a commit
// only a repository the issue links a pull request in holds (refuseUnknownCommit).
func (p *parityPair) takenAsLinked(t *testing.T, index int) {
	t.Helper()
	p.each(func(stack *parityStack) {
		repo := storedCommitRepo(t, stack.rig.database, displaymodel.CheckResult{ID: stack.ids[index]})
		if repo == nil || *repo != parityLinkedRepo {
			t.Fatalf("result %d, on the stack of %s, stored commit_repo %v, want %s", index, stack.who, repo, parityLinkedRepo)
		}
	})
}

// parityRead is what one writer's read gave: its answer, decoded and as compared, and the GitHub
// calls it made, by route.
type parityRead struct {
	writer      issueResults
	writerBody  string
	writerCalls map[string]int
}

// calls asserts that the writer's read made count calls of route, the table's call count.
func (s parityRead) calls(t *testing.T, route string, count int) {
	t.Helper()
	if s.writerCalls[route] != count {
		t.Errorf("the writer's read made %d calls of %s, want %d (all its calls: %v)", s.writerCalls[route], route, count, s.writerCalls)
	}
}

// callsNone asserts that the writer's read made no GitHub call at all.
func (s parityRead) callsNone(t *testing.T) {
	t.Helper()
	if len(s.writerCalls) != 0 {
		t.Errorf("the writer's read made the GitHub calls %v, want none", s.writerCalls)
	}
}

// serve reads issueKey's results on the stack with token, and answers the body and the GitHub
// calls the read made, by route.
func (s *parityStack) serve(t *testing.T, caller *brokerCaller, issueKey, token, what string) (string, map[string]int) {
	t.Helper()
	before := s.calls.snapshot()
	response := s.rig.serve(caller.presenting(t, http.MethodGet, "/api/v1/issues/"+issueKey+"/results", token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("%s, on the stack of %s: status=%d body=%s", what, s.who, response.Code, response.Body.String())
	}
	return response.Body.String(), s.calls.since(before)
}

// answered is a writer's read of this stack, its body raw and its calls as served.
func (s *parityStack) answered(t *testing.T, raw string, calls map[string]int, what string) parityRead {
	t.Helper()
	read := parityRead{writerBody: s.normalized(t, raw), writerCalls: calls}
	if err := json.Unmarshal([]byte(raw), &read.writer); err != nil {
		t.Fatalf("decode %s, on the stack of %s: %v", what, s.who, err)
	}
	return read
}

// writersRead is a writer's read of issueKey's results at the clock's moment, made as a step of
// the row on every stack (each): it is how a row makes a state a writer's read leaves, its claims,
// settles, holds and cache entries among it. It answers that read on the read-only stack.
func (p *parityPair) writersRead(t *testing.T, issueKey, what string) parityRead {
	t.Helper()
	var made parityRead
	p.each(func(stack *parityStack) {
		settleAndQuiesce(t, stack.rig, stack.documentClock)
		raw, calls := stack.serve(t, p.caller, issueKey, parityWriterToken, what)
		if stack == p.readOnly {
			made = stack.answered(t, raw, calls, what)
		}
	})
	t.Logf("%s: answered %s, with the GitHub calls %v", what, p.readOnly.summary(made.writer), made.writerCalls)
	return made
}

// read is one read-only read of issueKey's results at the clock's moment, compared with its
// oracle: the writer's read of the same identity at that moment, on a stack built by running every
// step the read-only stack ran before it (replayed). It asserts what every row asserts: the two
// answers are one body, but for each stack's own ids and record times (normalized); the two reads
// make the same GitHub calls and owe the same keys; and the read-only read leaves facts and
// events unchanged (parityStateOf). The read-only read is a step of the row from then on,
// which a later read's oracle runs too. It answers the oracle's read.
func (p *parityPair) read(t *testing.T, issueKey, what string) parityRead {
	t.Helper()
	if p.spent {
		p.writer = p.replayed(t)
	}
	p.spent = true
	settleAndQuiesce(t, p.writer.rig, p.writer.documentClock)
	settleAndQuiesce(t, p.readOnly.rig, p.readOnly.documentClock)

	writerRaw, writerCalls := p.writer.serve(t, p.caller, issueKey, p.writer.token, what)
	found := parityStateOf(t, p.readOnly)
	readOnlyRaw, readOnlyCalls := p.readOnly.serve(t, p.caller, issueKey, p.readOnly.token, what)
	left := parityStateOf(t, p.readOnly)
	p.steps = append(p.steps, parityStep{at: p.clock.now(), run: func(stack *parityStack) {
		settleAndQuiesce(t, stack.rig, stack.documentClock)
		stack.serve(t, p.caller, issueKey, parityReadOnlyToken, what+", made again")
	}})

	read := p.writer.answered(t, writerRaw, writerCalls, what)
	t.Logf("%s: the writer answered %s, with the GitHub calls %v", what, p.writer.summary(read.writer), writerCalls)
	if got := p.readOnly.normalized(t, readOnlyRaw); got != read.writerBody {
		var readOnly issueResults
		if err := json.Unmarshal([]byte(readOnlyRaw), &readOnly); err != nil {
			t.Fatalf("decode %s, the read-only read's: %v", what, err)
		}
		t.Errorf("%s: the read-only read answered %s, and the writer %s; in whole, the read-only read answered\n%s\nwant the writer's answer\n%s",
			what, p.readOnly.summary(readOnly), p.writer.summary(read.writer), got, read.writerBody)
	}
	if !maps.Equal(readOnlyCalls, writerCalls) {
		t.Errorf("%s: the read-only read made the GitHub calls %v, want the writer's %v", what, readOnlyCalls, writerCalls)
	}
	if left.stored != found.stored {
		t.Errorf("%s: the read-only read changed the rows its stack holds; it found\n%s\nand left\n%s", what, found.stored, left.stored)
	}
	writerOwes := owedReads(t, p.writer.rig.database)
	readOnlyOwes := owedReads(t, p.readOnly.rig.database)
	if fmt.Sprint(writerOwes) != fmt.Sprint(readOnlyOwes) {
		t.Errorf("%s: read-only owes %v, want writer's %v", what, readOnlyOwes, writerOwes)
	}
	return read
}

// settleAndQuiesce waits until rig's database owes no settlement, moving documentClock, the fake
// clock rig's document service runs on, to each settlement it armed (awaitNoSettlementOwedOn),
// and then for the writes rig's server left running past its answers (awaitBackgroundWrites), so a
// read made next, and a comparison of the stack's rows across it, finds every document settled and
// no write of the server still landing. It holds no span of its own and asserts nothing of what is
// owed when it is called: a write before it may have left a settlement owed, and it drives that
// settlement. It is the one place where the tests of results_read_only_test.go and results_test.go
// wait for a settlement.
func settleAndQuiesce(t *testing.T, rig *brokerTokenRig, documentClock *clocktest.Fake) {
	t.Helper()
	awaitNoSettlementOwedOn(t, rig.database, documentClock)
	awaitBackgroundWrites(t, rig.served)
}

// parityState holds facts and events a results read must not change. Its only comparison write
// is the owe, checked separately against the writer's owe in parityPair.read.
type parityState struct {
	stored string
}

func parityStateOf(t *testing.T, stack *parityStack) parityState {
	t.Helper()
	return parityState{stored: parityStored(t, stack.rig.database)}
}

// parityStored records every head, branch answer and commit-history answer, whole and ordered,
// and the event count, so a read-only read cannot hide a write to either kind of cached fact.
func parityStored(t *testing.T, database *store.Store) string {
	t.Helper()
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(row, E'\n' order by row), '')
		from (
			select 'pull request head ' || to_jsonb(head)::text as row from pull_request_heads head
			union all
			select 'branch answer ' || to_jsonb(answer)::text from branch_commits answer
			union all
			select 'commit history answer ' || to_jsonb(answer)::text from commit_holds answer
			union all
			select count(*)::text || ' events' from events
		) held
	`).Scan(&stored); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return stored
}

// normalized is a results answer of this stack as JSON, with every member that names this
// stack's own rows rather than the answer replaced: each result's id by its place in the order
// the test recorded it, and the artifact ids, the record times and the event sequence numbers
// cleared. Every other member, the moment each head was learned at among them, is as answered.
func (s *parityStack) normalized(t *testing.T, body string) string {
	t.Helper()
	var answer any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode %s: %v", s.who, err)
	}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for member, inner := range value {
				switch member {
				case "verification_artifact_id", "artifact_id", "check_artifact_id", "created_at", "event_seq":
					value[member] = "cleared"
				case "id":
					if id, isString := inner.(string); isString {
						if index := slices.Index(s.ids, id); index >= 0 {
							value[member] = fmt.Sprintf("result %d", index)
						}
					}
				default:
					walk(inner)
				}
			}
		case []any:
			for place, inner := range value {
				if id, isString := inner.(string); isString {
					if index := slices.Index(s.ids, id); index >= 0 {
						value[place] = fmt.Sprintf("result %d", index)
						continue
					}
				}
				walk(inner)
			}
		}
	}
	walk(answer)
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode %s: %v", s.who, err)
	}
	return string(encoded)
}

// summary is a results answer of this stack in short, for the log: what each check compared
// with, each pull request with the time it was learned by, what CI answered of a check CI proves,
// and where each result's commit stands, each result named by its place in the order the test
// recorded it.
func (s *parityStack) summary(read issueResults) string {
	var checks []string
	for _, check := range read.Checks {
		bases := make([]string, 0, len(check.ComparedWith))
		for _, basis := range check.ComparedWith {
			name := parityBasisName(&basis)
			if basis.LearnedAt != nil {
				name += fmt.Sprintf(" learned by %s %s", basis.LearnedAt.Kind, basis.LearnedAt.At.Format(time.TimeOnly))
			}
			bases = append(bases, name)
		}
		compared := "[" + strings.Join(bases, ", ") + "]"
		if check.ComparedNothing != "" {
			compared = "nothing (" + check.ComparedNothing + ")"
		}
		if check.CI != nil {
			compared += fmt.Sprintf(", CI %s (%s)", check.CI.State, check.CI.Case)
		}
		results := make([]string, 0, len(check.Results))
		for _, result := range check.Results {
			stands := "no answer"
			if result.CommitStands != nil {
				stands = result.CommitStands.Answer
				if result.CommitStands.Basis != nil {
					stands += " " + parityBasisName(result.CommitStands.Basis)
				}
				if result.CommitStands.Reason != "" {
					stands += " (" + result.CommitStands.Reason + ")"
				}
			}
			results = append(results, fmt.Sprintf("result %d at %.7s %s", slices.Index(s.ids, result.ID), result.CommitSHA, stands))
		}
		checks = append(checks, fmt.Sprintf("%s compared with %s: %s", check.BlockID, compared, strings.Join(results, "; ")))
	}
	return strings.Join(checks, " | ")
}

// parityBasisName is a basis in short: a pull request with its head, a branch, or a commit, and
// the linked repository it is of where it names one.
func parityBasisName(basis *model.CheckBasis) string {
	var name string
	switch {
	case basis.PullRequest != nil:
		name = fmt.Sprintf("pull request %d at %.7s", *basis.PullRequest, basis.Commit)
	case basis.Branch != "":
		name = "branch " + basis.Branch
	default:
		name = fmt.Sprintf("commit %.7s", basis.Commit)
	}
	if basis.Repo != "" {
		name += " of " + basis.Repo
	}
	return name
}

// standsAtBasis asserts that the writer's result stands at the basis parityBasisName names want.
func standsAtBasis(t *testing.T, read issueResults, check, resultID, want string) {
	t.Helper()
	stands := standsAt(t, read, check, resultID, "the writer's result of "+check, model.CommitAtBasis, false)
	if stands.Basis == nil || parityBasisName(stands.Basis) != want {
		t.Errorf("the writer's result of %s stands at %+v, want %s", check, stands.Basis, want)
	}
}

// storeParityHead stores the open pull request number of parityRepo with its head at sha,
// attributed to issueKey and learned at learned, as the intake's write of a `pull_request`
// envelope would leave it.
func storeParityHead(t *testing.T, database *store.Store, number int, sha, issueKey string, learned time.Time) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
		values ($1, $2, $3, 'legion/work', 'main', 'open', $4, $5, $5)
	`, parityRepo, number, sha, issueKey, learned); err != nil {
		t.Fatalf("store the head of %s#%d: %v", parityRepo, number, err)
	}
}

// storeUnattributedHead stores the open pull request number of repo with its head at sha,
// credited to nobody by a write that could not read every source of its attribution
// (attribution_complete false), with no event time and no read time, as an incomplete write of a
// pull request no event has told Dispatch of leaves it.
func storeUnattributedHead(t *testing.T, database *store.Store, repo string, number int, sha string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_complete)
		values ($1, $2, $3, 'legion/x', 'main', 'open', false)
	`, repo, number, sha); err != nil {
		t.Fatalf("store the head of %s#%d: %v", repo, number, err)
	}
}

// parityAttributionComplete is whether database stores the attribution of parityRepo's pull
// request number as read from every source (pull_request_heads.attribution_complete).
func parityAttributionComplete(t *testing.T, database *store.Store, number int) bool {
	t.Helper()
	var complete bool
	if err := database.Pool.QueryRow(context.Background(),
		`select attribution_complete from pull_request_heads where repo = $1 and number = $2`, parityRepo, number).Scan(&complete); err != nil {
		t.Fatalf("read the attribution of %s#%d: %v", parityRepo, number, err)
	}
	return complete
}

// parityRows is every pull_request_heads and branch_commits row database holds, each named by its
// key and what it says, without the moments it was written at.
func parityRows(t *testing.T, database *store.Store) map[string]bool {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format('pull request head %s#%s at %s, base %s, %s, issue %s', repo, number, head_sha, base_ref, state, coalesce(issue_key, 'none'))
		from pull_request_heads
		union all
		select format('branch answer %s %s %s on the branch: %s', repo, branch, sha, on_branch)
		from branch_commits
	`)
	if err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	defer rows.Close()
	held := map[string]bool{}
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a stored row: %v", err)
		}
		held[row] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return held
}

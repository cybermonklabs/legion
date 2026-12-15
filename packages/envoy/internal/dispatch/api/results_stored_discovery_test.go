package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// results_stored_discovery_test.go holds the failed-discovery rule of a results read that answers
// from stored answers alone. A result commit no basis names, whose pull requests have no answered
// read stored, at which a stored open head is unattributed for the issue, or whose stored heads
// the database fails to read, may head a pull request Dispatch has not stored. So the read answers
// not known in the repository whose discovery failed, owes the delivery reconcile the missing read,
// and asks GitHub nothing about it. An unknown answer names a linked repository only where that
// repository's own discovery failed: a reader takes the repository it names for the one whose read
// did not answer. It also holds a linked repository that two results' rows spell in two cases as
// one repository, each result answering as a read of its own row alone answers it.

// The commits of the results whose pull requests a row's discoveries ask about: two of parityRepo
// and one of parityLinkedRepo that no stored head names, one both repositories hold, and the head
// and the merge commit of a merged pull request of parityLinkedRepo.
const (
	unheadedCommit       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	secondUnheadedCommit = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	linkedUnheadedCommit = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	linkedMergedHead     = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	linkedMergeCommit    = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
	sharedCommit         = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
)

// capitalLinkedRepo is parityLinkedRepo spelled with capitals, as GitHub spells a head's
// repository on a row the record route writes from it; GitHub reads it as the same repository.
const capitalLinkedRepo = "Acme/Tools"

// The names a row gives the results it records, which its failures name.
const (
	passAtHead      = "k1's pass at the head"
	failAtHead      = "k3's fail at the head"
	passAtUnheaded  = "k1's pass at a commit no head names"
	passAtSecond    = "k1's pass at a second commit no head names"
	passAtLinked    = "k1's pass at a commit of the linked repository no head names"
	branchPass      = "the branch check's pass at a commit of the own default branch"
	mergePass       = "the branch check's pass at the own merge commit"
	linkedTrunkPass = "the branch check's pass at a commit of the linked repository"
	linkedMergePass = "the branch check's pass at the linked merge commit"
)

// The answers a row's failures compare, in the words standsOf, comparedText and passText write.
var (
	readFailed     = model.CommitUnknown + " (" + model.ReasonReadFailed + ")"
	readFailedPass = model.PassStandsUnknown + " (" + model.PassStandsReasonReadFailed + ")"
	ofLinked       = " of " + parityLinkedRepo
	headBasis41    = fmt.Sprintf("pull request 41 at %.7s", headCommit)
	atMain         = model.CommitAtBasis + " branch main"
	atOwnMerge     = atMain + fmt.Sprintf(" holding merge %.7s", mergeCommit)
	ownPullsOwed   = []owedRead{{kind: "commit_pulls", repo: parityRepo, sha: unheadedCommit}}
	linkedOwed     = []owedRead{{kind: "commit_pulls", repo: parityLinkedRepo, sha: linkedUnheadedCommit}}
)

// TestAFailedDiscoveryOfALinkedCommitNamesTheLinkedRepository reads an issue whose pull request 41
// is open at headCommit, where k1 holds a pass and k3 a fail, which links pull request 7 of
// parityLinkedRepo, and whose k1 holds passes at two commits of its own repository and one of the
// linked repository that no head names. Each row fails the discovery of one commit: no answered read
// of its pull requests is stored, a stored open head at it is unattributed for the issue, or the
// database fails the read of the heads stored at it. While it fails, every k1 result no basis names
// reads unknown for read_failed, the results at the head stand there, and k1 and k3 read their pass
// unknown for read_failed, each subject keeping its own state; the linked result names
// parityLinkedRepo where the linked discovery failed and no repository where the own one did. Each
// read, by a read-only caller and by a writer, asks GitHub nothing but check runs, and owes exactly
// the missing read, and nothing where the database read failed. Once the reconcile stores GitHub's
// answer naming no pull request, a complete write attributes the head, or the database answers,
// each result no basis names stands at another commit and the checks answer yes and no.
func TestAFailedDiscoveryOfALinkedCommitNamesTheLinkedRepository(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	atHead := model.CommitAtBasis + " " + headBasis41
	for _, row := range []struct {
		name string
		// fault stores every answer the row's discoveries need but the one it fails.
		fault func(t *testing.T, r *discoveryStack)
		owed  []owedRead
		// linked is where passAtLinked stands while the discovery fails.
		linked string
		mend   func(t *testing.T, r *discoveryStack)
	}{
		{
			name: "no answered read of the linked commit's pull requests is stored",
			fault: func(t *testing.T, r *discoveryStack) {
				r.answered(t, parityRepo, unheadedCommit, secondUnheadedCommit)
			},
			owed:   linkedOwed,
			linked: readFailed + ofLinked,
			mend:   func(t *testing.T, r *discoveryStack) { r.drain(t, linkedOwed) },
		},
		{
			name: "a stored open head at the linked commit is unattributed for the issue",
			fault: func(t *testing.T, r *discoveryStack) {
				r.answered(t, parityRepo, unheadedCommit, secondUnheadedCommit)
				r.answered(t, parityLinkedRepo, linkedUnheadedCommit)
				storeUnattributedHead(t, r.database(), parityLinkedRepo, 8, linkedUnheadedCommit)
			},
			linked: readFailed + ofLinked,
			mend: func(t *testing.T, r *discoveryStack) {
				r.completeHead(t, parityLinkedRepo, 8, linkedUnheadedCommit)
			},
		},
		{
			name: "control: no answered read of an own commit's pull requests is stored, so the linked result names no repository",
			fault: func(t *testing.T, r *discoveryStack) {
				r.answered(t, parityRepo, secondUnheadedCommit)
				r.answered(t, parityLinkedRepo, linkedUnheadedCommit)
			},
			owed:   ownPullsOwed,
			linked: readFailed,
			mend:   func(t *testing.T, r *discoveryStack) { r.drain(t, ownPullsOwed) },
		},
		{
			name: "control: a stored open head at an own commit is unattributed for the issue, so the linked result names no repository",
			fault: func(t *testing.T, r *discoveryStack) {
				r.answered(t, parityRepo, unheadedCommit, secondUnheadedCommit)
				r.answered(t, parityLinkedRepo, linkedUnheadedCommit)
				storeUnattributedHead(t, r.database(), parityRepo, 62, unheadedCommit)
			},
			linked: readFailed,
			mend: func(t *testing.T, r *discoveryStack) {
				r.completeHead(t, parityRepo, 62, unheadedCommit)
			},
		},
		{
			name: "the database fails the read of the heads stored at the linked commit",
			fault: func(t *testing.T, r *discoveryStack) {
				r.answered(t, parityRepo, unheadedCommit, secondUnheadedCommit)
				r.answered(t, parityLinkedRepo, linkedUnheadedCommit)
				r.heads.fail(linkedUnheadedCommit)
			},
			linked: readFailed + ofLinked,
			mend:   func(_ *testing.T, r *discoveryStack) { r.heads.fail("") },
		},
		{
			name: "control: the database fails the read of the heads stored at an own commit, so the linked result names no repository",
			fault: func(t *testing.T, r *discoveryStack) {
				r.answered(t, parityRepo, unheadedCommit, secondUnheadedCommit)
				r.answered(t, parityLinkedRepo, linkedUnheadedCommit)
				r.heads.fail(unheadedCommit)
			},
			linked: readFailed,
			mend:   func(_ *testing.T, r *discoveryStack) { r.heads.fail("") },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newDiscoveryHeadIssue(t, appKey, parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}})
			r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			r.recordOwn(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
			r.recordLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
			row.fault(t, r)

			failing := "the read while the discovery fails"
			read := r.read(t, failing)
			r.wantStands(t, failing, read, map[string]string{
				passAtLinked: row.linked, passAtUnheaded: readFailed, passAtSecond: readFailed,
				passAtHead: atHead, failAtHead: atHead,
			})
			wantPassStands(t, failing, read, "k1", readFailedPass, headBasis41+": yes")
			wantPassStands(t, failing, read, "k3", readFailedPass, headBasis41+": no (fail)")
			r.owes(t, failing, row.owed...)

			row.mend(t, r)
			mended := "the read once the discovery is mended"
			read = r.read(t, mended)
			r.wantStands(t, mended, read, map[string]string{
				passAtLinked: model.CommitOtherCommit + ofLinked, passAtUnheaded: model.CommitOtherCommit,
				passAtSecond: model.CommitOtherCommit, passAtHead: atHead, failAtHead: atHead,
			})
			wantPassStands(t, mended, read, "k1", model.PassStandsYes, headBasis41+": yes")
			wantPassStands(t, mended, read, "k3", model.PassStandsNo, headBasis41+": no (fail)")
			r.owes(t, mended)
		})
	}
}

// TestAResultRecordedAtACommitIsKnownAtOnce records k1's pass at a commit of the issue's own
// repository that no stored head names. The record asks GitHub for the commit's pull requests
// (readThroughPullRequests). Where GitHub names pull request 41, whose head is another commit, it
// has answered for now: the read right after the record answers the result at another commit with
// the checks' yes and no, owes nothing and asks GitHub nothing but check runs, and the delivery
// reconcile's next pass asks GitHub for no commit's pull requests. Where GitHub names none, the
// question stays open, since a pull request may open at the commit a moment later: the record
// stores no answer, so the read answers the result unknown for read_failed and owes the commit.
func TestAResultRecordedAtACommitIsKnownAtOnce(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, row := range []struct {
		name  string
		pulls func(issue string) string
		known bool
	}{
		{"GitHub names a pull request whose head is another commit", func(issue string) string { return parityOpenPull(41, headCommit, issue) }, true},
		{"control: GitHub names no pull request", func(string) string { return "[]" }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newDiscoveryHeadIssue(t, appKey, parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}})
			r.stack.github.answersPulls(func(string) string { return row.pulls(r.issue) })
			r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)

			what := "the read right after the record"
			read := r.read(t, what)
			atHead := model.CommitAtBasis + " " + headBasis41
			stands, pass, owed := model.CommitOtherCommit, model.PassStandsYes, []owedRead(nil)
			if !row.known {
				stands, pass, owed = readFailed, readFailedPass, ownPullsOwed
			}
			r.wantStands(t, what, read, map[string]string{passAtUnheaded: stands, passAtHead: atHead, failAtHead: atHead})
			wantPassStands(t, what, read, "k1", pass, headBasis41+": yes")
			r.owes(t, what, owed...)
			if !row.known {
				return
			}
			before := r.stack.calls.snapshot()
			drainResultsComparisonPass(t, r.stack.rig.served)
			if sent := r.stack.calls.since(before); sent[parityPulls] != 0 {
				t.Errorf("the delivery reconcile's pass after the read sent GitHub %s, want no read of a commit's pull requests", githubRequests(sent))
			}
		})
	}
}

// TestAPushLeavesTheResultsAtTheOldHeadKnown records k1's pass and k3's fail at headCommit while
// pull request 41 stands open there, so the record asks GitHub nothing. Then a push moves 41's
// head to another commit, as a synchronize webhook writes it. GitHub would name 41 for the old
// commit, with its head elsewhere, and Dispatch holds that answer: the read right after the push
// answers both results at another commit and each pass as no result at the new head leaves it,
// owes nothing, and so asks GitHub nothing for the old commit.
func TestAPushLeavesTheResultsAtTheOldHeadKnown(t *testing.T) {
	t.Parallel()
	r := newDiscoveryHeadIssue(t, fixtureAppPEM(t), parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}})
	const pushed = "4545454545454545454545454545454545454545"
	now := time.Now()
	if err := delivery.UpsertPullRequestHead(context.Background(), r.database().Pool, nil, delivery.PullRequestHead{
		Repo: parityRepo, Number: 41, HeadSHA: pushed, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &r.issue, AttributionSource: "branch", AttributionComplete: true,
		URL: "https://github.com/" + parityRepo + "/pull/41", EventAt: &now, CheckedAt: &now,
	}); err != nil {
		t.Fatalf("push pull request 41 to %s: %v", pushed, err)
	}
	what := "the read right after the push"
	read := r.read(t, what)
	r.wantStands(t, what, read, map[string]string{passAtHead: model.CommitOtherCommit, failAtHead: model.CommitOtherCommit})
	for _, check := range []string{"k1", "k3"} {
		if stands := checkOf(t, read, check).PassStands; stands.Answer == model.PassStandsUnknown {
			t.Errorf("%s: %s's pass stands unknown (%s), want it answered from the stored heads", what, check, stands.Reason)
		}
	}
	r.owes(t, what)
}

// TestAnOwnAndALinkedResultAtOneCommitAreDiscoveredInEachRepository reads k1's passes at one commit
// that the issue's own repository and parityLinkedRepo both hold, as a fork and its upstream do, one
// result of each, where only the own repository's discovery of the commit is answered. Each
// repository's discovery is its own, whichever result a read walks first: the linked result reads
// unknown for read_failed naming parityLinkedRepo, the own one unknown for read_failed, and each
// check's pass unknown for read_failed. The reconcile's answer for the linked repository's
// discovery leaves both at another commit.
func TestAnOwnAndALinkedResultAtOneCommitAreDiscoveredInEachRepository(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	atHead := model.CommitAtBasis + " " + headBasis41
	const (
		ownAtShared    = "k1's pass at the shared commit, of the issue's own repository"
		linkedAtShared = "k1's pass at the shared commit, of the linked repository"
	)
	sharedOwed := []owedRead{{kind: "commit_pulls", repo: parityLinkedRepo, sha: sharedCommit}}
	for _, order := range []struct {
		name     string
		ownFirst bool
	}{
		{"the own result walked first", true},
		{"the linked result walked first", false},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			// The stand-in holds a commit in one repository at a time, so each result is recorded
			// while its repository alone holds the shared commit.
			ownHolds := parityLinked{states: map[int]string{7: "open"}}
			r := newDiscoveryHeadIssue(t, appKey, ownHolds)
			recordOwn := func() {
				r.stack.github.linksTo(ownHolds)
				r.recordOwn(t, ownAtShared, "k1", "pass", sharedCommit)
			}
			recordLinked := func() {
				r.stack.github.linksTo(parityLinked{held: []string{sharedCommit}, states: map[int]string{7: "open"}})
				r.recordLinked(t, linkedAtShared, "k1", sharedCommit)
			}
			// A read walks a check's results newest first (results_rows.go).
			if order.ownFirst {
				recordLinked()
				recordOwn()
			} else {
				recordOwn()
				recordLinked()
			}
			r.answered(t, parityRepo, sharedCommit)

			failing := "the read while the linked discovery of the shared commit fails"
			read := r.read(t, failing)
			r.wantStands(t, failing, read, map[string]string{
				linkedAtShared: readFailed + ofLinked, ownAtShared: readFailed, passAtHead: atHead, failAtHead: atHead,
			})
			wantPassStands(t, failing, read, "k1", readFailedPass, headBasis41+": yes")
			wantPassStands(t, failing, read, "k3", readFailedPass, headBasis41+": no (fail)")
			r.owes(t, failing, sharedOwed...)

			r.drain(t, sharedOwed)
			mended := "the read once the reconcile answered the linked discovery"
			read = r.read(t, mended)
			r.wantStands(t, mended, read, map[string]string{
				linkedAtShared: model.CommitOtherCommit + ofLinked, ownAtShared: model.CommitOtherCommit,
				passAtHead: atHead, failAtHead: atHead,
			})
			wantPassStands(t, mended, read, "k1", model.PassStandsYes, headBasis41+": yes")
			wantPassStands(t, mended, read, "k3", model.PassStandsNo, headBasis41+": no (fail)")
			r.owes(t, mended)
		})
	}
}

// discoveryRow is one row of a branch check's failed discovery: what the row stores and records
// before its first read, what that read owes, what the check compares with, where each named result
// stands and what the check answers the gate's question with, before and after the reconcile
// answers what the first read owed. A row that owes nothing reads once.
type discoveryRow struct {
	name string
	// verification is the check block beside k1 in the issue's Verification document.
	verification string
	linked       parityLinked
	link         int
	arrange      func(t *testing.T, r *discoveryStack)
	owed         []owedRead
	check        string
	// comparedAfter is what the check compares with after the reconcile, where it differs.
	compared, comparedAfter string
	before, after           map[string]string
	pass, passAfter         string
}

// TestABranchCheckReadsAFailedDiscoveryAsItsKnownMergesAllow reads a `default_branch` check (d1),
// or an `after_merge` one (m1), beside k1, whose results no basis names fail their discovery. With
// no known merge, a failed discovery in any repository may hide the issue's first merge: every d1
// result reads unknown for read_failed, naming no repository, and so does its pass, while d1 keeps
// its default branch, and m1 compares with nothing for read_failed in place of not_merged; a
// linked result the App cannot read keeps repository_unreadable naming it. With a known merge, only
// the results of the repository whose discovery failed read unknown, naming a linked one, and d1's
// pass follows its newest result. Each read asks GitHub nothing but check runs and owes exactly the
// missing read, and after the reconcile answers it each result stands where the stored branches
// place it.
func TestABranchCheckReadsAFailedDiscoveryAsItsKnownMergesAllow(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	tools := parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}}
	// ownMerge is the issue's own merge: pull request 51, headed at headCommit and merged into main
	// as mergeCommit, which main carries.
	ownMerge := func(t *testing.T, r *discoveryStack) {
		writeKnownMergeOnBase(t, r.database(), parityRepo, 51, headCommit, r.issue, "main", mergeCommit)
		writeBranchAnswer(t, r.database(), parityRepo, "main", mergeCommit, true)
	}
	// linkedMerge is pull request 10 of parityLinkedRepo, which the issue links, headed at
	// linkedMergedHead and merged into main as linkedMergeCommit, which that main carries.
	linkedMerge := func(t *testing.T, r *discoveryStack) {
		writeKnownMergeOnBase(t, r.database(), parityLinkedRepo, 10, linkedMergedHead, "", "main", linkedMergeCommit)
		writeBranchAnswer(t, r.database(), parityLinkedRepo, "main", linkedMergeCommit, true)
	}
	bothMerges := parityLinked{held: []string{linkedMergedHead, linkedMergeCommit}, states: map[int]string{10: "merged"}}
	atLinkedMerge := model.CommitAtBasis + fmt.Sprintf(" branch main of %s holding merge %.7s", parityLinkedRepo, linkedMergeCommit)
	onlyMain := "[branch main]"
	ownMergeBasis := fmt.Sprintf("[branch main holding merge %.7s]", mergeCommit)
	bothMergeBases := fmt.Sprintf("[branch main holding merge %.7s, branch main of %s holding merge %.7s]", mergeCommit, parityLinkedRepo, linkedMergeCommit)
	// mergesRecorded arranges both merges and k1's pass at unheadedCommit, then d1's passes at the
	// two merge commits with the own one recorded last, and so walked first, where ownNewest says,
	// and the own discovery answered where answered says.
	mergesRecorded := func(ownNewest, answered bool) func(t *testing.T, r *discoveryStack) {
		return func(t *testing.T, r *discoveryStack) {
			ownMerge(t, r)
			linkedMerge(t, r)
			r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			if ownNewest {
				r.recordLinked(t, linkedMergePass, "d1", linkedMergeCommit)
				r.recordOwn(t, mergePass, "d1", "pass", mergeCommit)
			} else {
				r.recordOwn(t, mergePass, "d1", "pass", mergeCommit)
				r.recordLinked(t, linkedMergePass, "d1", linkedMergeCommit)
			}
			if answered {
				r.answered(t, parityRepo, unheadedCommit)
			}
		}
	}
	for _, row := range []discoveryRow{
		{
			name:   "no known merge: an own result reads unknown naming no repository while only a linked discovery fails",
			linked: tools, link: 7,
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
				writeBranchAnswer(t, r.database(), parityRepo, "main", secondUnheadedCommit, true)
				r.recordOwn(t, branchPass, "d1", "pass", secondUnheadedCommit)
			},
			owed: linkedOwed, compared: onlyMain,
			before:    map[string]string{branchPass: readFailed, passAtLinked: readFailed + ofLinked},
			pass:      readFailedPass,
			after:     map[string]string{branchPass: atMain, passAtLinked: model.CommitOtherCommit + ofLinked},
			passAfter: model.PassStandsYes,
		},
		{
			name:   "no known merge and no result: the pass reads unknown while an own discovery fails",
			linked: tools, link: 7,
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			},
			owed: ownPullsOwed, compared: onlyMain,
			before:    map[string]string{passAtUnheaded: readFailed},
			pass:      readFailedPass,
			after:     map[string]string{passAtUnheaded: model.CommitOtherCommit},
			passAfter: model.PassStandsNo + " (" + model.PassStandsReasonNoResult + ")",
		},
		{
			name:   "no known merge: an own result reads unknown while an own discovery fails",
			linked: tools, link: 7,
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				writeBranchAnswer(t, r.database(), parityRepo, "main", secondUnheadedCommit, true)
				r.recordOwn(t, branchPass, "d1", "pass", secondUnheadedCommit)
			},
			owed: ownPullsOwed, compared: onlyMain,
			before:    map[string]string{branchPass: readFailed, passAtUnheaded: readFailed},
			pass:      readFailedPass,
			after:     map[string]string{branchPass: atMain, passAtUnheaded: model.CommitOtherCommit},
			passAfter: model.PassStandsYes,
		},
		{
			name:         "no known merge: after_merge compares with nothing for read_failed in place of not_merged while an own discovery fails",
			verification: parityAfterMergeCheck, check: "m1",
			linked: tools, link: 7,
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				r.recordOwn(t, branchPass, "m1", "pass", secondUnheadedCommit)
			},
			owed:     ownPullsOwed,
			compared: "nothing (" + model.ReasonReadFailed + ")", comparedAfter: "nothing (" + model.ReasonNotMerged + ")",
			before:    map[string]string{branchPass: readFailed, passAtUnheaded: readFailed},
			pass:      readFailedPass,
			after:     map[string]string{branchPass: model.CommitOtherCommit, passAtUnheaded: model.CommitOtherCommit},
			passAfter: model.PassStandsNo + " (" + model.PassStandsReasonNoResult + ")",
		},
		{
			name:   "control: no known merge: a linked result the App cannot read keeps repository_unreadable naming it while an own discovery fails",
			linked: tools, link: 7,
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				r.recordLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
				// The App lost parityLinkedRepo before Dispatch ever read its default branch, as
				// the reconcile stores a refused read of it.
				if _, err := r.database().Pool.Exec(context.Background(),
					`update repository_default_branches set branch = '', readable = false where repo = $1`, parityLinkedRepo); err != nil {
					t.Fatalf("store %s unreadable: %v", parityLinkedRepo, err)
				}
			},
			owed: ownPullsOwed, compared: onlyMain,
			before: map[string]string{
				linkedTrunkPass: model.CommitUnknown + " (" + model.ReasonRepositoryUnreadable + ")" + ofLinked,
				passAtUnheaded:  readFailed,
			},
			pass: readFailedPass,
			after: map[string]string{
				linkedTrunkPass: model.CommitUnknown + " (" + model.ReasonRepositoryUnreadable + ")" + ofLinked,
				passAtUnheaded:  model.CommitOtherCommit,
			},
			passAfter: model.PassStandsUnknown + " (" + model.PassStandsReasonNotPlaced + ")",
		},
		{
			name:   "control: a known own merge keeps the own result at its basis while only a linked discovery fails",
			linked: tools, link: 7,
			arrange: func(t *testing.T, r *discoveryStack) {
				ownMerge(t, r)
				r.recordLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
				r.recordOwn(t, mergePass, "d1", "pass", mergeCommit)
			},
			owed: linkedOwed, compared: ownMergeBasis,
			before:    map[string]string{mergePass: atOwnMerge, passAtLinked: readFailed + ofLinked},
			pass:      model.PassStandsYes,
			after:     map[string]string{mergePass: atOwnMerge, passAtLinked: model.CommitOtherCommit + ofLinked},
			passAfter: model.PassStandsYes,
		},
		{
			name:   "a known own merge: the own result reads unknown naming no repository while an own discovery fails",
			linked: tools, link: 7,
			arrange: func(t *testing.T, r *discoveryStack) {
				ownMerge(t, r)
				r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				r.recordOwn(t, mergePass, "d1", "pass", mergeCommit)
			},
			owed: ownPullsOwed, compared: ownMergeBasis,
			before:    map[string]string{mergePass: readFailed, passAtUnheaded: readFailed},
			pass:      model.PassStandsUnknown + " (" + model.PassStandsReasonNotPlaced + ")",
			after:     map[string]string{mergePass: atOwnMerge, passAtUnheaded: model.CommitOtherCommit},
			passAfter: model.PassStandsYes,
		},
		{
			name:   "a known own merge: a linked result reads unknown naming its repository while that repository's discovery fails",
			linked: tools, link: 7,
			arrange: func(t *testing.T, r *discoveryStack) {
				ownMerge(t, r)
				r.recordLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
				r.recordLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
			},
			owed: linkedOwed, compared: ownMergeBasis,
			before:    map[string]string{linkedTrunkPass: readFailed + ofLinked, passAtLinked: readFailed + ofLinked},
			pass:      model.PassStandsUnknown + " (" + model.PassStandsReasonNotPlaced + ")",
			after:     map[string]string{linkedTrunkPass: model.CommitOtherCommit + ofLinked, passAtLinked: model.CommitOtherCommit + ofLinked},
			passAfter: model.PassStandsNo + " (" + model.PassStandsReasonNoResult + ")",
		},
		{
			name:   "known merges in both repositories: an own result newer than the linked one leaves the pass not placed while an own discovery fails",
			linked: bothMerges, link: 10,
			arrange: mergesRecorded(true, false),
			owed:    ownPullsOwed, compared: bothMergeBases,
			before:    map[string]string{mergePass: readFailed, linkedMergePass: atLinkedMerge, passAtUnheaded: readFailed},
			pass:      model.PassStandsUnknown + " (" + model.PassStandsReasonNotPlaced + ")",
			after:     map[string]string{mergePass: atOwnMerge, linkedMergePass: atLinkedMerge, passAtUnheaded: model.CommitOtherCommit},
			passAfter: model.PassStandsYes,
		},
		{
			name:   "known merges in both repositories: an own result older than the linked one leaves the linked result's yes while an own discovery fails",
			linked: bothMerges, link: 10,
			arrange: mergesRecorded(false, false),
			owed:    ownPullsOwed, compared: bothMergeBases,
			before:    map[string]string{mergePass: readFailed, linkedMergePass: atLinkedMerge, passAtUnheaded: readFailed},
			pass:      model.PassStandsYes,
			after:     map[string]string{mergePass: atOwnMerge, linkedMergePass: atLinkedMerge, passAtUnheaded: model.CommitOtherCommit},
			passAfter: model.PassStandsYes,
		},
		{
			name:   "control: known merges in both repositories and no failed discovery: both results stand at their bases",
			linked: bothMerges, link: 10,
			arrange:  mergesRecorded(false, true),
			compared: bothMergeBases,
			before:   map[string]string{mergePass: atOwnMerge, linkedMergePass: atLinkedMerge, passAtUnheaded: model.CommitOtherCommit},
			pass:     model.PassStandsYes,
		},
	} {
		if row.check == "" {
			row.verification, row.check = parityDefaultBranchCheck, "d1"
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newDiscoveryStack(t, appKey, row.linked, row.link), nil)
		})
	}
}

// TestAScopedCheckReadsOnlyTheFailedDiscoveriesItsScopeReads reads checks that name a repository
// in `ci_repo`. A branch check scoped to the issue's own repository reads that repository's failed
// discoveries alone: an own discovery that fails leaves its result and its pass unknown for
// read_failed, or an `after_merge` check comparing with nothing for read_failed in place of
// not_merged, while a failed linked discovery leaves its answer standing. A branch check scoped to a
// linked repository, whose merge may be in any repository, reads every repository's, and names its
// branch as the check spells that repository, whatever case a result's row spells it in. A check CI
// proves keeps a subject's answer from its runs while the failed linked discovery leaves its pass
// unknown, and one scoped to the own repository keeps its yes.
func TestAScopedCheckReadsOnlyTheFailedDiscoveriesItsScopeReads(t *testing.T) {
	// Not parallel: seedRepositoryApplicability swaps pmdoc's schema manifest for the whole process.
	appKey := fixtureAppPEM(t)
	tools := parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}}
	scoped := func(check, attributes string) string {
		return ciCheckBlock(check, ciCheckOrdinary+" "+attributes)
	}
	ownScoped := ` ci_repo="` + parityRepo + `"`
	notMerged := "nothing (" + model.ReasonNotMerged + ")"
	nothingRead := "nothing (" + model.ReasonReadFailed + ")"
	noResult := model.PassStandsNo + " (" + model.PassStandsReasonNoResult + ")"
	branchPassAt := func(check string) func(t *testing.T, r *discoveryStack) {
		return func(t *testing.T, r *discoveryStack) {
			writeBranchAnswer(t, r.database(), parityRepo, "main", secondUnheadedCommit, true)
			r.recordOwn(t, branchPass, check, "pass", secondUnheadedCommit)
		}
	}
	for _, row := range []discoveryRow{
		{
			name:         "default_branch scoped to the issue's own repository keeps its answer while only a linked discovery fails",
			verification: scoped("d1", `when="default_branch"`+ownScoped), check: "d1",
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
				branchPassAt("d1")(t, r)
			},
			owed: linkedOwed, compared: "[branch main]",
			before:    map[string]string{branchPass: atMain, passAtLinked: readFailed + ofLinked},
			pass:      model.PassStandsYes,
			after:     map[string]string{branchPass: atMain, passAtLinked: model.CommitOtherCommit + ofLinked},
			passAfter: model.PassStandsYes,
		},
		{
			name:         "default_branch scoped to the issue's own repository reads unknown while an own discovery fails",
			verification: scoped("d1", `when="default_branch"`+ownScoped), check: "d1",
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				branchPassAt("d1")(t, r)
			},
			owed: ownPullsOwed, compared: "[branch main]",
			before:    map[string]string{branchPass: readFailed, passAtUnheaded: readFailed},
			pass:      readFailedPass,
			after:     map[string]string{branchPass: atMain, passAtUnheaded: model.CommitOtherCommit},
			passAfter: model.PassStandsYes,
		},
		{
			name:         "after_merge scoped to the issue's own repository compares with nothing for read_failed while an own discovery fails",
			verification: scoped("m1", `when="after_merge"`+ownScoped), check: "m1",
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				branchPassAt("m1")(t, r)
			},
			owed: ownPullsOwed, compared: nothingRead, comparedAfter: notMerged,
			before:    map[string]string{branchPass: readFailed, passAtUnheaded: readFailed},
			pass:      readFailedPass,
			after:     map[string]string{branchPass: model.CommitOtherCommit, passAtUnheaded: model.CommitOtherCommit},
			passAfter: noResult,
		},
		{
			name:         "after_merge scoped to a linked repository compares with nothing for read_failed while an own discovery fails",
			verification: scoped("m1", `when="after_merge" ci_repo="`+parityLinkedRepo+`"`), check: "m1",
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordOwn(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			},
			owed: ownPullsOwed, compared: nothingRead, comparedAfter: notMerged,
			before:    map[string]string{passAtUnheaded: readFailed},
			pass:      readFailedPass,
			after:     map[string]string{passAtUnheaded: model.CommitOtherCommit},
			passAfter: noResult,
		},
		{
			name:         "default_branch scoped to a linked repository names its branch as the check spells the repository when the result's row spells it in capitals",
			verification: scoped("d1", `when="default_branch" ci_repo="`+parityLinkedRepo+`"`), check: "d1",
			arrange: func(t *testing.T, r *discoveryStack) {
				r.recordLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
				r.spell(t, linkedTrunkPass, capitalLinkedRepo)
				writeBranchAnswer(t, r.database(), parityLinkedRepo, "main", linkedUnheadedCommit, true)
			},
			compared: "[branch main" + ofLinked + "]",
			before:   map[string]string{linkedTrunkPass: atMain + ofLinked},
			pass:     model.PassStandsYes,
		},
	} {
		row.linked, row.link = tools, 7
		t.Run(row.name, func(t *testing.T) {
			r := newDiscoveryStack(t, appKey, row.linked, row.link)
			row.run(t, r, func(upload func()) { seedRepositoryApplicability(t, upload) })
		})
	}

	t.Run("a check CI proves whose heads the failed linked discovery could add to reads unknown, its subject keeping its runs' answer, and one scoped to the own repository keeps its yes", func(t *testing.T) {
		r := newDiscoveryStack(t, appKey, tools, 7)
		seedRepositoryApplicability(t, func() {
			r.upload(t, ciCheckBlock("c1", ciCheckKept)+"\n"+
				ciCheckBlock("c2", ciCheckOrdinary+` ci_check="go-vet"`+ownScoped)+"\n"+parityBeforeMergeCheck)
		})
		storeParityHead(t, r.database(), 41, headCommit, r.issue, r.clock.now().Add(-time.Hour))
		r.stack.github.listsRuns(headCommit, completedRun(11, ciCheckRun, "success"), completedRun(12, "go-vet", "success"))
		r.recordLinked(t, passAtLinked, "k1", linkedUnheadedCommit)

		failing := "the read while the linked discovery fails"
		read := r.read(t, failing)
		r.wantStands(t, failing, read, map[string]string{passAtLinked: readFailed + ofLinked})
		wantPassStands(t, failing, read, "k1", readFailedPass, headBasis41+": no (no_result)")
		wantPassStands(t, failing, read, "c1", readFailedPass, headBasis41+": yes")
		wantPassStands(t, failing, read, "c2", model.PassStandsYes, headBasis41+": yes")
		r.owes(t, failing, linkedOwed...)

		r.drain(t, linkedOwed)
		mended := "the read once the reconcile answered the linked discovery"
		read = r.read(t, mended)
		r.wantStands(t, mended, read, map[string]string{passAtLinked: model.CommitOtherCommit + ofLinked})
		wantPassStands(t, mended, read, "k1", model.PassStandsNo, headBasis41+": no (no_result)")
		wantPassStands(t, mended, read, "c1", model.PassStandsYes, headBasis41+": yes")
		wantPassStands(t, mended, read, "c2", model.PassStandsYes, headBasis41+": yes")
		r.owes(t, mended)
	})
}

// TestTwoSpellingsOfALinkedRepositoryAreOneRepository reads two passes of one check at one commit
// of parityLinkedRepo, whose rows spell the repository alike or in two cases: the record route
// keeps a head's repository as GitHub spells it and a link's lowercased, and GitHub reads both as
// one repository. Whichever spelling the read walks first, it owes the missing read once, and each
// result names the repository as its own row does, as a read of that row alone names it. A
// `before_merge` check (k1) owes the commit's pull requests and reads each result unknown for
// read_failed until the reconcile answers them, then at another commit. A `default_branch` check
// (d1) owes whether the linked main carries the commit and reads each result unknown until the
// reconcile answers that it does, asking GitHub once, then at that main. An `after_merge` check
// (m1) of an issue whose linked pull request merged into main owes that answer once and reads each
// result unknown while it is owed.
func TestTwoSpellingsOfALinkedRepositoryAreOneRepository(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	const (
		olderAtLinked = "the older pass at the commit of the linked repository"
		newerAtLinked = "the newer pass at the commit of the linked repository"
	)
	// A read walks a check's results newest first (results_rows.go), so it walks the repository by
	// the newer row's spelling.
	spellings := []struct{ name, older, newer string }{
		{"control: both rows spelled as the link spells the repository", parityLinkedRepo, parityLinkedRepo},
		{"control: both rows spelled in capitals", capitalLinkedRepo, capitalLinkedRepo},
		{"the older row spelled in capitals, the newer one walked first", capitalLinkedRepo, parityLinkedRepo},
		{"the newer row, walked first, spelled in capitals", parityLinkedRepo, capitalLinkedRepo},
	}
	record := func(t *testing.T, r *discoveryStack, check, older, newer string) {
		t.Helper()
		r.recordLinked(t, olderAtLinked, check, linkedUnheadedCommit)
		r.recordLinked(t, newerAtLinked, check, linkedUnheadedCommit)
		r.spell(t, olderAtLinked, older)
		r.spell(t, newerAtLinked, newer)
	}
	onMainOwed := []owedRead{{kind: "commit_on_branch", repo: parityLinkedRepo, ref: "main", sha: linkedUnheadedCommit}}
	notPlaced := model.PassStandsUnknown + " (" + model.PassStandsReasonNotPlaced + ")"
	for _, spelled := range spellings {
		each := func(stands string) map[string]string {
			return map[string]string{olderAtLinked: stands + " of " + spelled.older, newerAtLinked: stands + " of " + spelled.newer}
		}
		t.Run("before_merge: "+spelled.name, func(t *testing.T) {
			t.Parallel()
			r := newDiscoveryHeadIssue(t, appKey, parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}})
			record(t, r, "k1", spelled.older, spelled.newer)

			failing := "the read while no read of the commit's pull requests is stored"
			read := r.read(t, failing)
			r.wantStands(t, failing, read, each(readFailed))
			wantPassStands(t, failing, read, "k1", readFailedPass, headBasis41+": yes")
			r.owes(t, failing, linkedOwed...)

			r.drain(t, linkedOwed)
			mended := "the read once the reconcile answered the commit's pull requests"
			read = r.read(t, mended)
			r.wantStands(t, mended, read, each(model.CommitOtherCommit))
			wantPassStands(t, mended, read, "k1", model.PassStandsYes, headBasis41+": yes")
			r.owes(t, mended)
		})
		t.Run("default_branch: "+spelled.name, func(t *testing.T) {
			t.Parallel()
			r := newDiscoveryStack(t, appKey, parityLinked{
				held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"},
				branches: map[string][]string{"main": {linkedUnheadedCommit}},
			}, 7)
			r.upload(t, parityBeforeMergeCheck+"\n"+parityDefaultBranchCheck)
			record(t, r, "d1", spelled.older, spelled.newer)

			failing := "the read while no answer of whether the linked main carries the commit is stored"
			read := r.read(t, failing)
			wantCompared(t, failing, read, "d1", "[branch main]")
			r.wantStands(t, failing, read, each(readFailed))
			wantPassStands(t, failing, read, "d1", notPlaced)
			r.owes(t, failing, onMainOwed...)

			drained := drainOwedReads(t, r.stack, "whether the linked main carries the commit")
			if drained[parityLinkedCall(parityCompare)] != 1 || drained[parityLinkedCall(parityPulls)] != 0 {
				t.Errorf("the delivery reconcile sent GitHub %s, want one comparison of the linked repository and no read of its pull requests", githubRequests(drained))
			}
			mended := "the read once the reconcile answered that the linked main carries the commit"
			read = r.read(t, mended)
			r.wantStands(t, mended, read, each(model.CommitAtBasis+" branch main"))
			wantPassStands(t, mended, read, "d1", model.PassStandsYes)
			r.owes(t, mended)
		})
		t.Run("after_merge: "+spelled.name, func(t *testing.T) {
			t.Parallel()
			r := newDiscoveryStack(t, appKey, parityLinked{
				held: []string{linkedUnheadedCommit, linkedMergedHead, linkedMergeCommit}, states: map[int]string{10: "merged"},
			}, 10)
			r.upload(t, parityBeforeMergeCheck+"\n"+parityAfterMergeCheck)
			writeKnownMergeOnBase(t, r.database(), parityLinkedRepo, 10, linkedMergedHead, "", "main", linkedMergeCommit)
			writeBranchAnswer(t, r.database(), parityLinkedRepo, "main", linkedMergeCommit, true)
			record(t, r, "m1", spelled.older, spelled.newer)

			owing := "the read while no answer of whether the linked main carries the commit is stored"
			read := r.read(t, owing)
			r.wantStands(t, owing, read, each(readFailed))
			wantPassStands(t, owing, read, "m1", notPlaced)
			r.owes(t, owing, onMainOwed...)
		})
	}
}

// run uploads the row's document beside k1, through seed where one is given, arranges and reads the
// row, and, where the first read owed something, drains the reconcile and reads again.
func (row discoveryRow) run(t *testing.T, r *discoveryStack, seed func(upload func())) {
	t.Helper()
	upload := func() { r.upload(t, parityBeforeMergeCheck+"\n"+row.verification) }
	if seed == nil {
		upload()
	} else {
		seed(upload)
	}
	row.arrange(t, r)

	failing := "the first read"
	read := r.read(t, failing)
	wantCompared(t, failing, read, row.check, row.compared)
	r.wantStands(t, failing, read, row.before)
	wantPassStands(t, failing, read, row.check, row.pass)
	r.owes(t, failing, row.owed...)
	if len(row.owed) == 0 {
		return
	}

	r.drain(t, row.owed)
	mended := "the read once the reconcile answered what the first read owed"
	read = r.read(t, mended)
	wantCompared(t, mended, read, row.check, cmp.Or(row.comparedAfter, row.compared))
	r.wantStands(t, mended, read, row.after)
	wantPassStands(t, mended, read, row.check, row.passAfter)
	r.owes(t, mended)
}

// discoveryStack is one Dispatch whose reads a row makes by a read-only caller and by a writer: a
// parity stack, on the stand-in that holds parityLinkedRepo as the row says, holding an issue of
// parityRepo and main as the stored default branch of both repositories, so the answers a row
// leaves unstored are the only ones its reads miss. ids and checks are each recorded result's id
// and check by the name the row gave it.
type discoveryStack struct {
	caller *brokerCaller
	clock  *parityClock
	stack  *parityStack
	issue  string
	ids    map[string]string
	checks map[string]string
	// heads fails the read of the heads stored at the commit it names, on the stack's pool.
	heads *storedHeadsFault
}

// newDiscoveryStack builds the stack, its issue linking the pull request link of parityLinkedRepo
// where link is not 0.
func newDiscoveryStack(t *testing.T, appKey string, linked parityLinked, link int) *discoveryStack {
	t.Helper()
	identity := newParityIdentity(t, appKey)
	heads := &storedHeadsFault{}
	identity.tracer = heads
	r := &discoveryStack{
		caller: identity.caller, clock: identity.clock, stack: identity.stack(t, "the row's Dispatch", parityWriterToken),
		ids: map[string]string{}, checks: map[string]string{}, heads: heads,
	}
	r.stack.github.linksTo(linked)
	r.issue = issueInRepository(t, r.stack.rig.handler, "FDS", parityRepo, "Work whose discoveries are stored").Key
	for _, repo := range []string{parityRepo, parityLinkedRepo} {
		storeDefaultBranch(t, r.database(), repo, "main", r.clock.now())
	}
	if link != 0 {
		linkPullRequests(t, r.stack.rig.handler, r.issue, fmt.Sprintf("https://github.com/%s/pull/%d", parityLinkedRepo, link))
	}
	return r
}

// newDiscoveryHeadIssue is a stack whose issue's Verification document holds k1 and k3, which holds
// pull request 41 open at headCommit, where k1 holds a pass and k3 a fail, and which links pull
// request 7 of parityLinkedRepo, of which Dispatch stores no row.
func newDiscoveryHeadIssue(t *testing.T, appKey string, linked parityLinked) *discoveryStack {
	t.Helper()
	r := newDiscoveryStack(t, appKey, linked, 7)
	r.upload(t, siblingChecks)
	storeParityHead(t, r.database(), 41, headCommit, r.issue, r.clock.now().Add(-time.Hour))
	r.recordOwn(t, passAtHead, "k1", "pass", headCommit)
	r.recordOwn(t, failAtHead, "k3", "fail", headCommit)
	return r
}

func (r *discoveryStack) database() *store.Store {
	return r.stack.rig.database
}

func (r *discoveryStack) upload(t *testing.T, verification string) {
	t.Helper()
	uploadDocument(t, r.stack.rig.handler, "/api/v1/issues/"+r.issue, "verification.md", verification)
}

// storedHeadsFault fails the results read's read of the pull request heads stored at one commit
// (delivery.HeadStoredAt) as a database read that does not answer fails, by handing that statement
// alone a cancelled context. The statement is told by its text: should the text change, the fault
// misses it, and a row reading through the fault answers where it wants unknown.
type storedHeadsFault struct {
	sha atomic.Pointer[string]
}

// fail fails each read of the heads stored at sha from now on, and with "" fails none.
func (f *storedHeadsFault) fail(sha string) {
	f.sha.Store(&sha)
}

func (f *storedHeadsFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sha := f.sha.Load()
	if sha == nil || *sha == "" || len(data.Args) != 3 || data.Args[1] != *sha ||
		!strings.Contains(data.SQL, "bool_or(not attribution_complete") {
		return ctx
	}
	failing, cancel := context.WithCancel(ctx)
	cancel()
	return failing
}

func (*storedHeadsFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// spell stores repo as the repository of the result named name, as the record route stores a
// head's repository as GitHub spells it.
func (r *discoveryStack) spell(t *testing.T, name, repo string) {
	t.Helper()
	if _, err := r.database().Pool.Exec(context.Background(),
		`update check_results set commit_repo = $2 where id = $1::uuid`, r.ids[name], repo); err != nil {
		t.Fatalf("store %s as the repository of %s: %v", repo, name, err)
	}
}

// record records verdict of check at commit as the result named name, and answers the repository
// the record took the commit to be of, nil for the issue's own.
func (r *discoveryStack) record(t *testing.T, name, check, verdict, commit string) *string {
	t.Helper()
	var fields map[string]any
	if verdict == "fail" {
		fields = map[string]any{"failed": 1}
	}
	response := recordResult(t, r.stack.rig.handler, r.issue, resultBody(check, verdict, commit, fields))
	if response.Code != http.StatusCreated {
		t.Fatalf("record %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	id := decodeBody[recordedResult](t, response).Result.ID
	r.ids[name], r.checks[name] = id, check
	r.stack.ids = append(r.stack.ids, id)
	return storedCommitRepo(t, r.database(), displaymodel.CheckResult{ID: id})
}

func (r *discoveryStack) recordOwn(t *testing.T, name, check, verdict, commit string) {
	t.Helper()
	if repo := r.record(t, name, check, verdict, commit); repo != nil {
		t.Fatalf("%s is stored as of %s, want the issue's own repository", name, *repo)
	}
}

func (r *discoveryStack) recordLinked(t *testing.T, name, check, commit string) {
	t.Helper()
	if repo := r.record(t, name, check, "pass", commit); repo == nil || *repo != parityLinkedRepo {
		t.Fatalf("%s is stored as of %v, want %s", name, repo, parityLinkedRepo)
	}
}

// answered stores, for each of commits of repo, the answered read of its pull requests the
// reconcile stores where GitHub names none, standing past every read of the row.
func (r *discoveryStack) answered(t *testing.T, repo string, commits ...string) {
	t.Helper()
	for _, sha := range commits {
		storeParityPullRead(t, r.database(), repo, sha, r.clock.now().Add(delivery.CommitPullReadStaleAfter))
	}
}

// completeHead writes pull request number of repo, open at sha, as a read of every source of its
// attribution that found no issue leaves it, through the writer every writer of the row goes
// through (delivery.UpsertPullRequestHead).
func (r *discoveryStack) completeHead(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	at := r.clock.now()
	if err := delivery.UpsertPullRequestHead(context.Background(), r.database().Pool, nil, delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: sha, HeadRef: "legion/x", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "Tidy the build",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("write the complete head of %s#%d: %v", repo, number, err)
	}
}

// read is a read-only caller's read of the issue's results and then a writer's, each failing t
// for any GitHub request but the check-run read and its token mint, and the two answers held to
// one body. It answers the writer's.
func (r *discoveryStack) read(t *testing.T, what string) issueResults {
	t.Helper()
	bodies := map[string]string{}
	var read issueResults
	for _, caller := range noGitHubCallers {
		answered, raw, calls := resultsReadOn(t, r.caller, r.stack, caller.token, resultsRouteV1, r.issue)
		said := fmt.Sprintf("%s, by the %s caller,", what, caller.name)
		t.Logf("%s sent GitHub %s", said, githubRequests(calls))
		requireOnlyTheCheckRunRead(t, said, calls)
		bodies[caller.name] = r.stack.normalized(t, raw)
		read = answered
	}
	if bodies["read-only"] != bodies["writer"] {
		t.Errorf("%s: the read-only caller answered\n%s\nwant the writer's answer\n%s", what, bodies["read-only"], bodies["writer"])
	}
	return read
}

// drain runs the delivery reconcile until it has read every owed row, GitHub naming no pull
// request for any commit, and fails t unless it asked GitHub for the pull requests of a commit of
// each repository as many times as owed owes them: the stand-in counts those requests, which no
// results read may make.
func (r *discoveryStack) drain(t *testing.T, owed []owedRead) {
	t.Helper()
	want := map[string]int{}
	for _, read := range owed {
		if read.kind == "commit_pulls" && read.repo == parityLinkedRepo {
			want[parityLinkedCall(parityPulls)]++
		} else if read.kind == "commit_pulls" {
			want[parityPulls]++
		}
	}
	drained := drainOwedReads(t, r.stack, "the failed discovery")
	t.Logf("the delivery reconcile sent GitHub %s", githubRequests(drained))
	for _, route := range []string{parityPulls, parityLinkedCall(parityPulls)} {
		if drained[route] != want[route] {
			t.Errorf("the delivery reconcile sent %d requests of %s, want %d (all it sent: %s)", drained[route], route, want[route], githubRequests(drained))
		}
	}
}

func (r *discoveryStack) owes(t *testing.T, what string, want ...owedRead) {
	t.Helper()
	requireOwed(t, what, r.database(), r.issue, want...)
}

// standsOf is where the result named name stands in read (standsText), with the repository it
// names after "of".
func (r *discoveryStack) standsOf(t *testing.T, read issueResults, name string) string {
	t.Helper()
	result := resultRead(t, read, r.checks[name], r.ids[name])
	if result.CommitStands == nil {
		return "no commit_stands"
	}
	text := standsText(*result.CommitStands)
	if result.CommitStands.Repo != "" {
		text += " of " + result.CommitStands.Repo
	}
	return text
}

// wantStands asserts where each result want names stands (standsOf).
func (r *discoveryStack) wantStands(t *testing.T, what string, read issueResults, want map[string]string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got := r.standsOf(t, read, name); got != want[name] {
			t.Errorf("%s: %s stands %q, want %q", what, name, got, want[name])
		}
	}
}

// wantCompared asserts what check compares with (comparedText).
func wantCompared(t *testing.T, what string, read issueResults, check, want string) {
	t.Helper()
	if got := comparedText(checkOf(t, read, check)); got != want {
		t.Errorf("%s: %s compares with %s, want %s", what, check, got, want)
	}
}

// wantPassStands asserts check's answer to the gate's question (passText) and the subjects it
// names, each as its basis (parityBasisName) and its state, in any order.
func wantPassStands(t *testing.T, what string, read issueResults, check, want string, subjects ...string) {
	t.Helper()
	stands := checkOf(t, read, check).PassStands
	got := make([]string, 0, len(stands.Subjects))
	for _, subject := range stands.Subjects {
		text := parityBasisName(&subject.Basis) + ": " + subject.Answer
		if subject.Reason != "" {
			text += " (" + subject.Reason + ")"
		}
		got = append(got, text)
	}
	slices.Sort(got)
	slices.Sort(subjects)
	if passText(stands) != want || !slices.Equal(got, subjects) {
		t.Errorf("%s: %s answers %q with the subjects %q, want %q with %q", what, check, passText(stands), got, want, subjects)
	}
}

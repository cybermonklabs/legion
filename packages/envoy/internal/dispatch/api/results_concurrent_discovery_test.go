package api

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// results_concurrent_discovery_test.go holds what a results read answers while the delivery
// reconcile's read of one of its results' commits has not landed: the pull request headed at that
// commit, which no envelope announced, is one no read can see yet. A read before the pass that reads
// the commit never answers as though that head were not there: it answers the result not known for
// read_failed, and so each check whose heads that pull request could add to. Once the pass has
// stored the pull request, every read stands the result at its head. Where the pass's read fails,
// every read after it answers the result not known for read_failed and sends GitHub nothing.

// TestNoReadAnswersWithoutTheHeadTheBackgroundReadFinds reads an issue whose pull request 41 is
// open at headCommit, where k1 holds a pass and k3 a fail, and whose k1 holds a pass at
// unheadedCommit, for which GitHub names pull request 61 of the issue, open and headed there, which
// no envelope announced. A writer's read and a read-only caller's read, both before the delivery
// reconcile's pass, answer the result at unheadedCommit unknown for read_failed and both checks
// unknown for read_failed, each subject keeping its state: never other_commit, and never the yes and
// the no the heads without pull request 61 give. After one pass both reads answer the oracle, the
// answer a read gives once the head is learned: pull request 61 is a basis and a subject of both
// checks, the pass at unheadedCommit stands there, k1 answers yes and k3 no. The control is that
// oracle itself: an answer with pull request 61 missing from its bases and subjects, or with
// read_failed, fails the row. Where the pass's read of the commit fails, both reads after it answer
// the result and both checks unknown for read_failed, and ask GitHub nothing.
func TestNoReadAnswersWithoutTheHeadTheBackgroundReadFinds(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	t.Run("before the pass lands, a writer's and a read-only read answer unknown for read_failed, and after it both stand the result at the head the pass stored", func(t *testing.T) {
		t.Parallel()
		rig, head := newDiscoveryIssue(t, appKey, false)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
		for _, caller := range discoveryCallers {
			wantHeadNotLearned(t, rig, rig.readStored(t, caller, "a read before the pass"), head)
		}
		if stored := learnedHeadRows(t, rig); stored != 0 {
			t.Errorf("before the pass Dispatch stores %d rows of pull request 61, want none: no read stores it", stored)
		}
		asked := rig.drain(t, "the pass the reads owed")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
		if stored := learnedHeadRows(t, rig); stored != 1 {
			t.Errorf("after the pass Dispatch stores %d rows of pull request 61, want the pass's one", stored)
		}
		for _, caller := range discoveryCallers {
			wantLearnedHead(t, rig, rig.readStored(t, caller, "a read after the pass"), head)
		}
	})
	t.Run("the pass's read fails, and a writer's and a read-only read after it answer read_failed with no request", func(t *testing.T) {
		t.Parallel()
		rig, head := newDiscoveryIssue(t, appKey, false)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
		rig.readStored(t, discoveryWriter, "the writer's read that owes the commit")
		asked := rig.drain(t, "the pass whose read of the commit fails")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
		for _, caller := range discoveryCallers {
			wantHeadNotLearned(t, rig, rig.readStored(t, caller, "a read after the failed pass"), head)
		}
	})
}

// wantHeadNotLearned asserts what a read answers before pull request 61 is learned, on
// newDiscoveryIssue's issue, whose stored head's basis is head: k1's pass at unheadedCommit unknown
// for read_failed, never other_commit; each result at the stored head standing there; and both
// checks unknown for read_failed, never the yes and the no their stored head alone gives, k1's
// subject keeping its yes and k3's its no.
func wantHeadNotLearned(t *testing.T, rig *discoveryRig, read issueResults, head string) {
	t.Helper()
	rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", notKnownPass, head+": yes")
	wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
}

// wantLearnedHead asserts the oracle of TestNoReadAnswersWithoutTheHeadTheBackgroundReadFinds on
// newDiscoveryIssue's issue, whose stored head's basis is head: pull request 61, open at
// unheadedCommit, is a basis and a subject of both checks, k1's pass there stands at it, k1 answers
// yes with a pass at each head, and k3 no.
func wantLearnedHead(t *testing.T, rig *discoveryRig, read issueResults, head string) {
	t.Helper()
	learned := fmt.Sprintf("pull request 61 at %.7s", unheadedCommit)
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+learned)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes", learned+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", learned+": no (no_result)")
}

// learnedHeadRows is how many rows of pull request 61 the rig's database holds.
func learnedHeadRows(t *testing.T, rig *discoveryRig) int {
	t.Helper()
	var count int
	if err := rig.stack.rig.database.Pool.QueryRow(t.Context(),
		`select count(*) from pull_request_heads where repo = $1 and number = 61`, parityRepo).Scan(&count); err != nil {
		t.Fatalf("count the rows of pull request 61: %v", err)
	}
	return count
}

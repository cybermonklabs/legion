//go:build testhooks

package main

import (
	"testing"
)

// TestAnUnconfirmedFilterWriteOnAnotherListenerSendsTheNextHeartbeatToTheFullPath runs two
// listeners on one server's account: the answering listener holds its machine's durable binding,
// relays the session's consumer and answers its heartbeats, and the writing listener makes a write
// of the session consumer's filter, built from an older interest row, that its fence cannot
// confirm, while the answering listener stores a newer row before that write lands. One row for
// each end the fence leaves unconfirmed - its read of the row failing after the write landed, the
// row moving past its passes, the session's lock not free after an earlier write that landed with
// its answer lost, and the unsubscribe's and the administrative route's refollow whose step did not
// answer - and four for the rewrite's own rules: a request cancelled before the rewrite could land,
// a rewrite whose first attempt failed, the ordered stop with a rewrite in its backoff, and a key
// value loop's pass that asks for one only once the stop waits for it.
//
// In each the writing listener rewrites the entry unchanged, its bytes kept and its revision moved,
// and counts each compare-and-swap it sends; the answering listener's next heartbeat takes the full
// path and leaves the consumer filtering on the newer row, a message stored on the topic that row
// added reaches the session, and the heartbeat after takes the unchanged path.
func TestAnUnconfirmedFilterWriteOnAnotherListenerSendsTheNextHeartbeatToTheFullPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"FenceReadFails", rewriteRowReadFails},
		{"RowMovesPastThePasses", rewriteRowOutOfPasses},
		{"LockNotFree", rewriteRowLockNotFree},
		{"UnsubscribeRefollowUnanswered", rewriteRowUnsubscribeUnanswered},
		{"AdministrativeRefollowUnanswered", rewriteRowAdminUnanswered},
		{"RequestCancelled", rewriteRowRequestCancelled},
		{"FirstAttemptFails", rewriteRowRetry},
		{"OrderedStop", rewriteRowOrderedStop},
		{"LateProducerAtTheStop", rewriteRowLateProducer},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// TestSessionRewritesFoldTryAgainAndStopWithTheListener holds the rules of the rewrites a listener
// keeps (sessionRewrites), each row on a session registry of its own and a fake clock it moves: a
// cause while a write is in flight queues one more write, and causes while a rewrite has not sent
// fold into one write; a refused or unanswered write is tried again after 1, 2 and 4 seconds, each
// failed attempt writing its line with the session's id; an entry that is gone ends the rewrite
// with no write; stopping cuts every wait short and tries again with none, and a cause after it is
// taken until close; await returns once every rewrite has ended, or at its bound with the stop's
// line for each rewrite left; a cause before close is taken while await waits, and one after close
// is turned away with that line; and a rewrite that ended leaves nothing behind it, so the next
// cause of its session sends a write of its own. Each row reads the writes sent, how they ended and
// what the bucket holds, and the counter against the writes sent.
func TestSessionRewritesFoldTryAgainAndStopWithTheListener(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"CausesBeforeTheFirstSendFold", rewritesRowBeforeFirstSend},
		{"CausesDuringAWriteQueueOneMore", rewritesRowInFlight},
		{"CausesBeforeTheNextWriteFold", rewritesRowFoldPending},
		{"TriedAgainAfterOneTwoAndFourSeconds", rewritesRowBackoff},
		{"EntryGoneEndsWithNoWrite", rewritesRowGone},
		{"StoppingCutsEveryWaitShort", rewritesRowStopping},
		{"AwaitBoundAndClose", rewritesRowAwaitAndClose},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

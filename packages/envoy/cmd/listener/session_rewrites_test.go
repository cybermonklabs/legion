//go:build testhooks

package main

import (
	"testing"
)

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

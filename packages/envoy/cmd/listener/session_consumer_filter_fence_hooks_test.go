//go:build testhooks

package main

import (
	"context"
	"sync"
	"testing"
)

func TestARepairWhoseConsumerCallAnsweredNothingTriesAgainOverTheRowThatMoved(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_lost_answer_fence"
	const kept = "notifications.dispatch.issue.LOSTANSWERKEPT.>"
	const added = "notifications.dispatch.issue.LOSTANSWERADD.>"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", kept))
	freezeRegistrationBudgets(rig.deps)

	var faulted sync.Once
	rig.deps.consumers.consumers.SetCreateFault(func(string) error {
		var answer error
		faulted.Do(func() { answer = context.DeadlineExceeded })
		return answer
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetCreateFault(nil) })

	requireRestoreMakesACorrectivePass(t, rig, sessionID, added, nil)
	rig.deps.consumers.consumers.SetCreateFault(nil)

	requireFilters(t, rig, sessionID, kept, added)
	rig.store(t, "notifications.dispatch.issue.LOSTANSWERADD.comment")
	rig.awaitPending(t, sessionID, 1)
}

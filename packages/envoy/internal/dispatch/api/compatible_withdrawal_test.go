package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	stoppedTarget = "session:" + interruptTestSession
	stoppedRole   = "role:r-stop"
)

func mappedStopRig(t *testing.T) (*inventoryRig, *agentstream.Memory) {
	t.Helper()
	modes := []string{"aside", "btw", "steer"}
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		interruptTestSession:      {title: "stop target", capabilities: modes},
		otherInterruptTestSession: {title: "other session", capabilities: modes},
	}, map[string]string{"r-stop": interruptTestSession})
	stream := agentstream.NewMemory()
	return &inventoryRig{intentRig: newIntentRig(t, "PAIR", listener, nil, testServerOptions{
		store: storetest.OpenRelease1Mapping(t), agentStream: stream,
	})}, stream
}

func withdrawnAttempts(t *testing.T, database *store.Store, post string) []string {
	t.Helper()
	return enterPostAttemptAddresses(t, database, `
		select format('comment %s=%s/%s', post_attempt, target, attempt) from comment_deliveries
		where comment_id = $1 and withdrawn_at is not null
		union all
		select format('message %s=%s/%s', attempt, comment_target, comment_attempt) from message_deliveries
		where message_id = $1 and withdrawn_at is not null
		order by 1
	`, post)
}

func requireWithdrawal(t *testing.T, database *store.Store, want model.MessageWithdrawnEventPayload) {
	t.Helper()
	var got []model.MessageWithdrawnEventPayload
	for _, event := range withdrawalEvents(t, database) {
		if event.Payload.MessageID == want.MessageID {
			got = append(got, event.Payload)
		}
	}
	if !slices.Equal(got, []model.MessageWithdrawnEventPayload{want}) {
		t.Errorf("the Stop of %s recorded the withdrawals\n  %+v\nwant only\n  %+v", want.MessageID, got, want)
	}
}

func TestAStopNamesTheStoredTargetOfTheAttemptItWithdraws(t *testing.T) {
	t.Parallel()
	rig, stream := mappedStopRig(t)
	moved := movedMessages(t, rig, stoppedTarget)[0]
	retry := func(t *testing.T, post string) {
		if attempt := pressRetry(t, rig, messagePath, post, "steer"); attempt != 3 {
			t.Fatalf("the message Retry answered attempt %d, want the post's third", attempt)
		}
		settleAttempt(t, rig.database, post, stoppedTarget, 2, "sent", interruptTestSession)
	}
	for _, row := range []struct {
		name, removed   string
		then            func(t *testing.T, post string)
		target          string
		number, attempt int
	}{
		{"of a message that names several targets", "", nil, stoppedRole, 1, 2},
		{"of a mention that is gone", stoppedRole, nil, stoppedRole, 1, 2},
		{"past a later attempt that reached another session", stoppedTarget, func(t *testing.T, post string) {
			settleAttempt(t, rig.database, post, stoppedRole, 1, "sent", otherInterruptTestSession)
		}, stoppedTarget, 1, 1},
		{"of a Retry whose two numbers differ", stoppedRole, retry, stoppedTarget, 2, 3},
		{"before a Retry made after the press", stoppedRole, func(t *testing.T, post string) {
			retry(t, post)
			execRows(t, rig.database, 1, `
				update message_deliveries set created_at = now() + interval '1 hour' where message_id = $1 and attempt = 3
			`, post)
		}, stoppedRole, 1, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := movedReply(t, rig, moved, "steer", stoppedTarget, stoppedRole)
			execRows(t, rig.database, 2, `
				update comment_deliveries set state = 'sent', session_id = $2 where comment_id = $1
			`, post, interruptTestSession)
			if row.removed != "" {
				execRows(t, rig.database, 1, `delete from comment_mentions where comment_id = $1 and target = $2`, post, row.removed)
			}
			if row.then != nil {
				row.then(t, post)
			}
			setStopped(t, stream, interruptTestSession, post)
			for _, turn := range []string{row.name, row.name + " again"} {
				expectInterrupt(t, postInterrupt(t, rig.handler, turn), turn, agentstream.Stopped, []string{post}, "")
			}
			requireWithdrawal(t, rig.database, model.MessageWithdrawnEventPayload{
				MessageID: post, Attempt: row.attempt, SessionID: interruptTestSession, Target: row.target, TurnID: row.name,
			})
			address := fmt.Sprintf("%d=%s/%d", row.attempt, row.target, row.number)
			if got, want := withdrawnAttempts(t, rig.database, post), []string{"comment " + address, "message " + address}; !slices.Equal(got, want) {
				t.Errorf("the Stop marked the attempts %q, want %q", got, want)
			}
		})
	}
}

func TestAStopLeavesAMessageWhoseAttemptHasNoStoredTarget(t *testing.T) {
	t.Parallel()
	rig, stream := mappedStopRig(t)
	posts := make([]string, 3)
	for index := range posts {
		posts[index] = createIssueMessage(t, rig.handler, rig.issue, map[string]any{
			"body": "Please check the release notes.", "target": stoppedTarget, "delivery": "steer",
		}, "alice").ID
	}
	uncopied, frozen, unknown := posts[0], posts[1], posts[2]
	execRows(t, rig.database, 3, `
		update message_deliveries set state = 'sent', session_id = $2 where message_id = any($1::uuid[])
	`, posts, interruptTestSession)
	partlyCarried(t, rig.database, frozen, 1, "session:"+otherInterruptTestSession)
	partlyCarried(t, rig.database, unknown, 0, "session:"+otherInterruptTestSession)
	storetest.ArmRelease1Mapping(t, rig.database)

	setStopped(t, stream, interruptTestSession, unknown, frozen, uncopied)
	expectInterrupt(t, postInterrupt(t, rig.handler, "turn"), "turn", agentstream.Stopped, []string{frozen, uncopied}, "")
	for _, post := range []string{frozen, uncopied} {
		requireWithdrawal(t, rig.database, model.MessageWithdrawnEventPayload{
			MessageID: post, Attempt: 1, SessionID: interruptTestSession, Target: stoppedTarget, TurnID: "turn",
		})
		enterPostAttemptRequireMessage(t, rig.database, post, "1="+stoppedTarget+"/1")
	}
	if events := withdrawalEvents(t, rig.database); len(events) != 2 {
		t.Errorf("the Stop recorded %+v, want no withdrawal of %s", events, unknown)
	}
	if got := readText(t, rig.database, `
		select format('%s withdrawn %s, pair %s', state, (withdrawn_at is not null)::text, coalesce(comment_target, 'none'))
		from message_deliveries where message_id = $1
	`, unknown); got != "sent withdrawn false, pair none" {
		t.Errorf("the attempt with no stored target reads %q, want it unchanged", got)
	}
}

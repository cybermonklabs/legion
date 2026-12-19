package api

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A mention published for a role no live session holds is published on the role's topic, and
// where the listener keeps it (its 202) it hands the role's kept lane to the first session that
// holds the role live in the order the lane holds its copies, so the publish keeps the order the
// outbox keeps for the role's route: it waits behind an earlier event of the comment's owner that
// still owes the role's topic - the key the outbox records a role route it has not reached under
// (owedKeys), and keys a copy kept for the role's next holder on (fallbackCopyKey) - and is made
// once that event is published.
//
// No outbox runs, so every earlier event of the issue is unrecorded when the mention is written,
// which holds every copy, and the first try waits for its retry. The test then publishes every earlier event but
// one, records that one owing the row's key as of the issue's last event (owed_seq at last_seq, so
// the key alone decides), and steps the mention sender's held lane one try at a time by running
// each retry's timer itself. While the event owes the role's topic the listener takes no publish,
// and each held try reads the rule alone for the role's topic, writing no claim: the attempt's
// claim stays as the first try left it. Once the event is published, the next try publishes, and
// the attempt reads queued for the role's next holder with the kept copy's envelope. The control is
// the same event owing another role's topic, which holds nothing: the next try publishes.
func TestAMentionKeptForARolesFirstHolderWaitsForAnEarlierEventOwedToTheRole(t *testing.T) {
	t.Parallel()
	roleTopic := contracts.RoleTopicPrefix + unstartedRole
	for _, row := range []struct {
		name  string
		owed  string
		holds bool
	}{
		{name: "the role's topic", owed: roleTopic, holds: true},
		{name: "control: another role's topic", owed: contracts.RoleTopicPrefix + "legion-test-test-1-tester"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStoppedAgentListener(t)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, envoyTimeout: 30 * time.Second, outboxPublishes: true,
			})
			served.mentions.wait()
			sender := newMentionSender(served.lifetime, nil, time.Hour, served.sendCommentMention,
				served.refreshMentionClaims, served.rereadMentionClaims, served.releaseMentionClaims)
			timers := make(chan func(), 4)
			sender.mu.Lock()
			sender.after = func(_ time.Duration, f func()) { timers <- f }
			sender.mu.Unlock()
			served.mentions = sender

			roleTarget := "role:" + unstartedRole
			issue := createInteractionIssue(t, handler, "TEST", "A kept mention behind an earlier event", "before")
			earlier := commentEventID(t, database, decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key,
				map[string]any{"body": "the earlier event"})).ID)
			comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "the kept mention", "mentions": []map[string]any{{"target": roleTarget}},
			})).ID
			// retryScheduledOrPublished waits for the lane to schedule its next retry, answering its timer, or for a publish,
			// answering nil.
			retryScheduledOrPublished := func(what string) func() {
				t.Helper()
				var scheduledRetry func()
				waitUntil(t, what, func() bool {
					select {
					case scheduledRetry = <-timers:
						return true
					default:
						return len(listener.published()) > 0
					}
				})
				return scheduledRetry
			}
			fireRetry := retryScheduledOrPublished("the kept mention's first try waiting for a retry, or its publish made")
			if got := listener.published(); fireRetry == nil || len(got) != 0 {
				t.Fatalf("the listener took publishes %v while every earlier event of the issue was unrecorded, want none and the send waiting for its retry", got)
			}
			claimed := attemptClaimedAt(t, database, comment, roleTarget)

			if _, err := database.Pool.Exec(t.Context(), `
				update events set published_at = case when id = $2 then null else coalesce(published_at, now()) end,
					owed_keys = case when id = $2 then array[$3]::text[] else owed_keys end,
					owed_seq = case when id = $2 then (select last_seq from issues where key = $1) else owed_seq end
				where issue_key = $1
			`, issue.Key, earlier, row.owed); err != nil {
				t.Fatalf("record the earlier event owing %s: %v", row.owed, err)
			}
			fireRetry()
			scheduledRetry := retryScheduledOrPublished("the kept mention's send waiting for a retry again, or its publish made")
			t.Logf("the earlier event owes %s: the send waits for a retry again %t, the listener took %d publishes",
				row.owed, scheduledRetry != nil, len(listener.published()))
			if row.holds {
				if got := listener.published(); scheduledRetry == nil || len(got) != 0 {
					t.Fatalf("the listener took publishes %v while the earlier event owed %s, want none and the send waiting for its retry", got, row.owed)
				}
				if again := attemptClaimedAt(t, database, comment, roleTarget); !again.Equal(claimed) {
					t.Fatalf("the held try moved the attempt's claim from %v to %v, want it to read the rule alone, writing nothing", claimed, again)
				}
				if got := commentAttemptRow(t, database, comment, roleTarget, 1); got != "pending///" {
					t.Fatalf("the held mention's attempt row = %q, want pending with no session", got)
				}
				publishIssueEvents(t, database, issue.Key)
				scheduledRetry()
			} else if scheduledRetry != nil {
				t.Fatalf("the send waited for a retry again while the earlier event owed %s, which no copy kept for %s waits on", row.owed, roleTarget)
			}

			settled := settledCommentDeliveries(t, database, comment)
			if len(settled) != 1 || settled[0].State != model.DeliveryStateQueued || settled[0].SessionID != nil ||
				settled[0].EnvelopeID == nil || *settled[0].EnvelopeID != "kept-1" {
				t.Fatalf("the kept mention's attempts = %#v, want one queued for the role's next holder with the kept copy's envelope", settled)
			}
			if got := listener.published(); len(got) != 1 || got[0]["topic"] != roleTopic || got[0]["keep"] != true {
				t.Fatalf("the listener took publishes %v, want the kept mention's one, kept on %s", got, roleTopic)
			}
		})
	}
}

package bus

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A write the rule answers a time for, made while the stream holds nothing stored from that time
// on, changes the consumer's filters in place: UpdateFilter's update (setFilters) and
// RestartAtFloor's keep (keepAtFloor). A message stored on the gained subject after that read and
// before the change lands, which the consumer passes over with the filters it still has, is
// delivered all the same: the write reads the stream again once the change has landed and
// restarts the consumer at that message (storedSinceKeep). The window is held open by the delete
// of the consumer that counts what the change passes over (pendingOn), which the write sends after
// its first read of the stream and before the change itself (deleteSendFault). There each row
// stores the message, then an agent message after it, and has the session take and ack the agent
// message, so the consumer has moved past the message on the gained subject before its filters
// change.
func TestAMessageStoredWhileTheFiltersChangeInPlaceIsDelivered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		write func(ctx context.Context, consumers *SessionConsumers, session string, filters []string) error
	}{
		{"update_filter", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string) error {
			return consumers.UpdateFilter(ctx, session, filters)
		}},
		{"restart_at_floor", func(ctx context.Context, consumers *SessionConsumers, session string, filters []string) error {
			_, err := consumers.RestartAtFloor(ctx, session, filters)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx := context.Background()
			session := "ses_since_window_" + row.name
			const dropped = "notifications.team.window-dropped"
			agent := contracts.LegacyAgentSubject(session)
			if _, err := consumers.Ensure(ctx, session, []string{agent, dropped}, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			// The narrowed hook makes the change count what it passes over on dropped, which sends
			// the delete the window is held open by.
			consumers.SetNarrowed(func(string, map[string]uint64, bool) {})
			calls := rewindAt(consumers, time.Now())

			var once sync.Once
			var unseen, passed uint64
			consumers.SetDeleteSendFault(func(consumer string) error {
				if !strings.HasPrefix(consumer, passedOverConsumerPrefix) {
					return nil
				}
				once.Do(func() {
					unseen = publishStored(t, owner, sinceOnGained, "stored while the filters change")
					passed = publishStored(t, owner, agent, "taken while the filters change")
					pull, err := consumers.Pull(ctx, session, fixedName(t, session))
					if err != nil {
						t.Errorf("pull %s: %v", session, err)
						return
					}
					defer pull.Stop()
					msg := next(t, pull)
					if msg.StreamSeq != passed {
						t.Errorf("the pull in the window took %d, want the agent message %d", msg.StreamSeq, passed)
						return
					}
					if err := msg.Ack(); err != nil {
						t.Errorf("ack: %v", err)
					}
				})
				return nil
			})
			err := row.write(ctx, consumers, session, []string{agent, sinceGained})
			consumers.SetDeleteSendFault(nil)
			if err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
			if unseen == 0 {
				t.Fatalf("UNKNOWN: the write sent no delete of a counting consumer, so the row held no window open")
			}
			if len(*calls) != 1 {
				t.Fatalf("the rule was asked %d times, want once", len(*calls))
			}
			later := publishStored(t, owner, agent, "stored after the write")
			pull := pullSession(t, consumers, session)
			if msg := next(t, pull); msg.StreamSeq != unseen {
				t.Fatalf("after the write the consumer delivered %d first (the message after the write is %d), want %d, the message stored on %s while its filters changed", msg.StreamSeq, later, unseen, sinceGained)
			}
		})
	}
}

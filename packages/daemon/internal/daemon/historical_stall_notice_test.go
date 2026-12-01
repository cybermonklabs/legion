package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestHistoricalStallNoticeWaitsForTheNextArchitectClaim(t *testing.T) {
	t.Parallel()
	for _, kind := range []record.NoticeKind{"pr-closed-unmerged", "pull-request-read-unavailable"} {
		for _, state := range []supervise.ClaimState{"", supervise.StateFailed, supervise.StateRetired, supervise.StateSuspended} {
			t.Run(fmt.Sprintf("%s/%s", kind, state), func(t *testing.T) {
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				noticeTree(t, pool, records, state == supervise.StateSuspended)
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				if state != "" {
					architectClaimOn(t, sup, "LEGION-1", state, "ses_ended")
				}
				publisher := &holderPublisher{} // Even a lingering old listener registration cannot consume this history.
				clock := time.Now().UTC()
				runner := &outbox{log: quietLogger(), pool: pool, records: records, notices: publisher, supervisor: sup, project: "legion", dispatchProject: "LEGION", now: func() time.Time { return clock }}
				notice := record.Notice{Kind: kind, Role: claim.RoleArchitect, Reason: "an episode the architect has not heard"}
				enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, clock))
				original := noticeRowID(t, pool)
				runAt(t, runner, clock)
				var left int
				if err := pool.QueryRow(t.Context(), `select count(*) from outbox where id=$1`, original).Scan(&left); err != nil {
					t.Fatal(err)
				}
				if attempts, sent := publisher.snapshot(); left != 1 || attempts != 0 || len(sent) != 0 {
					t.Fatalf("ended architect consumed history: left=%d, attempts=%d, sent=%v", left, attempts, sent)
				}
				// A fresh supervisor represents the later claim/restart, with only the database carrying debt.
				noticeTree(t, pool, records, false)
				next, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				architectClaimOn(t, next, "LEGION-1", supervise.StateReady, "ses_next")
				runner.supervisor = next
				publisher.holdBy(func() string { return "ses_next" })
				runAt(t, runner, clock.Add(time.Hour))
				runAt(t, runner, clock.Add(2*time.Hour))
				if attempts, sent := publisher.snapshot(); attempts != 1 || len(sent) != 1 || sent[0].key != record.OutboxKey(original) || sent[0].payload.(record.Notice).Reason != notice.Reason {
					t.Fatalf("next claim did not receive exactly the original episode: attempts=%d, sent=%+v", attempts, sent)
				}
				if got := queuedNotices(t, pool); len(got) != 0 {
					t.Fatalf("received history still queued: %v", got)
				}
			})
		}
	}
}

func TestUnreceivedHistoricalStallNoticeKeepsItsOriginalRow(t *testing.T) {
	t.Parallel()
	for _, kind := range []record.NoticeKind{"pr-closed-unmerged", "pull-request-read-unavailable"} {
		for _, answer := range []error{notify.ErrNoHolder, confirmedAnswer(notify.ReasonReceiptTimeout, "ses_ended"), notify.ErrRefusedByHolder{Holder: "ses_ended"}, notify.ErrPublishDenied{Message: "permission denied"}} {
			t.Run(fmt.Sprintf("%s/%T", kind, answer), func(t *testing.T) {
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				noticeTree(t, pool, records, false)
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				architectClaimOn(t, sup, "LEGION-1", supervise.StateReady, "ses_arch")
				publisher := &outboxPublisher{err: answer}
				clock := time.Now().UTC()
				runner := &outbox{log: quietLogger(), pool: pool, records: records, notices: publisher, supervisor: sup, project: "legion", dispatchProject: "LEGION", now: func() time.Time { return clock }}
				notice := record.Notice{Kind: kind, Role: claim.RoleArchitect, Reason: "original historical episode"}
				enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, clock))
				original := noticeRowID(t, pool)
				for i := range len(noticeReholdDelays) + 2 {
					runAt(t, runner, clock.Add(time.Duration(i)*time.Hour))
					var left int
					if err := pool.QueryRow(t.Context(), `select count(*) from outbox where id=$1`, original).Scan(&left); err != nil {
						t.Fatal(err)
					}
					if left != 1 || len(queuedNotices(t, pool)) != 1 {
						t.Fatalf("attempt %d consumed historical debt or changed row identity", i)
					}
				}
				publisher.err = nil
				runAt(t, runner, clock.Add(10*time.Hour))
				before := len(publisher.publishes())
				runAt(t, runner, clock.Add(11*time.Hour))
				if len(queuedNotices(t, pool)) != 0 || len(publisher.publishes()) != before {
					t.Fatal("received history was not retired exactly once")
				}
				for _, sent := range publisher.publishes() {
					if sent.key != record.OutboxKey(original) || sent.payload.(record.Notice).Reason != notice.Reason {
						t.Fatalf("changed episode identity/wording: %+v", sent)
					}
				}
			})
		}
	}
}

func TestOlderListenerKeepsHistoricalStallAfterTheOrdinaryResendCap(t *testing.T) {
	t.Parallel()
	for _, kind := range []record.NoticeKind{"pr-blocked", "pr-closed-unmerged", "pull-request-read-unavailable"} {
		t.Run(string(kind), func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, true)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateRetired, "ses_ended")
			runner := &outbox{log: quietLogger(), pool: pool, records: records, supervisor: sup, project: "legion", dispatchProject: "LEGION", now: time.Now}
			notice := record.Notice{Kind: kind, Role: claim.RoleArchitect, Reason: "original episode", Resends: len(noticeReholdDelays)}
			report := reportedNotice{issue: "LEGION-2", notice: notice, row: 7, architect: mustClaimToken(t, "LEGION-1", claim.RoleArchitect)}
			for range 2 {
				if err := runner.reholdNotice(context.Background(), report, "delivery_failed", "ses_ended"); err != nil {
					t.Fatal(err)
				}
			}
			want := 1
			if kind == "pr-blocked" {
				want = 0
			}
			if got := queuedNotices(t, pool); len(got) != want {
				t.Fatalf("queued %v, want %d historical copies after duplicate reports", got, want)
			}
			if want == 0 {
				return
			}
			var data []byte
			if err := pool.QueryRow(t.Context(), `select payload from outbox where kind='notice'`).Scan(&data); err != nil {
				t.Fatal(err)
			}
			row := record.OutboxRow{Kind: record.OutboxKindNotice, Payload: data}
			decoded, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			copy := decoded.(record.Notice)
			_, key := copy.Published(99)
			if key != record.OutboxKey(7) || copy.Resends != len(noticeReholdDelays)+1 || copy.Reason != notice.Reason {
				t.Fatalf("reheld history lost its episode: %+v, key=%s", copy, key)
			}
		})
	}
}

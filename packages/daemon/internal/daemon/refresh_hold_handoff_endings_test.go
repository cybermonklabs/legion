package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type unheardEnding struct {
	name      string
	lingers   bool
	claims    func(r *unheardRig) []supervise.Claim
	issue     string
	role      claim.Role
	ph        phase.Phase
	asTold    func(record.Notice) record.Notice
	answer    func(r *unheardRig)
	run       func(r *unheardRig, row record.OutboxRow, told record.Notice)
	told      int
	diskToo   bool
	architect string
	why       string
	settled   bool
}

func rootWorking(r *unheardRig) []supervise.Claim {
	return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, "")}
}

func rootRefusing(err error) func(r *unheardRig) {
	return func(r *unheardRig) { r.listener.refuse(architectTopic(r.t, "LEGION-1"), err) }
}

func rootUnheld(r *unheardRig) {
	topic := architectTopic(r.t, "LEGION-1")
	r.listener.refuse(topic, unheardNoHolder(topic))
}

func unheardEndings() []unheardEnding {
	const endedClaim = "its claim has failed, retired, or is not supervised"
	return []unheardEnding{
		{name: "L4f an owner the finished tree suspended", lingers: true, issue: "LEGION-1", role: claim.RoleTester, ph: phase.Verifying,
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)}
			}, answer: rootUnheld, diskToo: true, architect: "LEGION-1", why: "the architect stopped with its finished tree"},
		{name: "L4g a root architect that failed", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateFailed, "")}
			}, answer: rootUnheld, diskToo: true, architect: "LEGION-1", why: endedClaim},
		{name: "L4g a root architect that retired", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateRetired, "")}
			}, answer: rootUnheld, diskToo: true, architect: "LEGION-1", why: endedClaim},
		{name: "L4g a root architect released in a tree that lingers past any retro's wake", lingers: true, issue: "LEGION-2",
			role: claim.RoleImplementer, ph: phase.Implementing,
			claims: func(r *unheardRig) []supervise.Claim {
				return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByReleased)}
			}, answer: rootUnheld, diskToo: true, architect: "LEGION-1", why: "its tree lingers or has closed"},
		{name: "L4h no architect for the issue", issue: "LEGION-9", role: claim.RoleImplementer, ph: phase.Implementing,
			why: "the issue has no architect the notice can reach"},
		{name: "L4i a holder that does not take the delivery mode", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: rootWorking, answer: rootRefusing(notify.ErrRefusedByHolder{Holder: "ses_architect_legion-1"}),
			architect: "LEGION-1", why: "its architect's session does not take the notice's delivery mode"},
		{name: "L4i a forward the listener's NATS grant denies", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: rootWorking, answer: rootRefusing(notify.ErrPublishDenied{
				Message: "envoy: the message bus denied the publish under this listener's own permissions: Permissions Violation for Publish"}),
			architect: "LEGION-1", why: "the listener's NATS grant denied the forward to its architect"},
		{name: "L4i copies spent", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing, claims: rootWorking,
			asTold: func(notice record.Notice) record.Notice {
				notice.Resends, notice.ResendOf = len(noticeReholdDelays), 77
				return notice
			},
			answer:    rootRefusing(notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_architect_legion-1"}),
			architect: "LEGION-1", why: "the notice was sent again the most times a notice is"},
		{name: "L4i a message the listener refuses", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing,
			claims: rootWorking, answer: rootRefusing(notify.ErrMessageRefused{Status: 413, Message: "nats: maximum payload exceeded"}),
			why: "the listener refused the message itself", settled: true},
		{name: "L4i the finished-tree check after a send the listener did not confirm", lingers: true, issue: "LEGION-1", role: claim.RoleTester,
			ph: phase.Verifying, claims: rootWorking, diskToo: true, architect: "LEGION-1", why: "the architect stopped with its finished tree",
			answer: func(r *unheardRig) {
				rootRefusing(notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_architect_legion-1"})(r)
				r.listener.during = func() {
					r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)})
				}
			}},
		{name: "L4i the finished-tree check at a re-hold", lingers: true, issue: "LEGION-1", role: claim.RoleTester, ph: phase.Verifying,
			claims: rootWorking, told: 1, diskToo: true, architect: "LEGION-1", why: "the architect stopped with its finished tree",
			run: func(r *unheardRig, row record.OutboxRow, told record.Notice) {
				r.drain(1)
				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)})
				for _, event := range []string{"evt-failed", "evt-failed-again"} {
					report := laneReport{event, "delivery_failed", architectTopic(r.t, "LEGION-1"), noticeSummary(told.Kind, row.Issue), told,
						record.OutboxKey(row.ID), "ses_architect_legion-1"}
					if err := r.runner.rehold(r.ctx, report.envelope(r.t)); err != nil {
						r.t.Fatalf("rehold the notice on report %s: %v", event, err)
					}
				}
				r.drain(2)
			}},
	}
}

func (r *unheardRig) endAt(tc unheardEnding, told record.Notice) string {
	r.t.Helper()
	if tc.claims != nil {
		r.withClaims(tc.claims(r))
	}
	if tc.answer != nil {
		tc.answer(r)
	}
	if tc.asTold != nil {
		told = tc.asTold(told)
	}
	row := r.queue(tc.issue, told)
	_, key := told.Published(row.ID)
	if tc.run != nil {
		tc.run(r, row, told)
		return key
	}
	r.runLost(row)
	if left := r.tellings(); told.Kind == record.RefreshHeldNotice && !tc.settled && len(left) != 0 {
		r.t.Errorf("the telling's rows %v stand after the run that wrote it on the issue, want the row ended with the write", left)
	}
	r.drain(3)
	return key
}

// Wherever the delivery of a held role's refresh-held telling to its owner ends undelivered
// (unheardEndings), the telling is written on the held role's issue as one Dispatch message and
// alerted once, both with the telling's reason field by field, why its owner did not take it and
// the operator's commands that end the hold; the alert topic takes the alert with the summary that
// names the held role, its issue and the hold's start and the key of its row, and the owner's row
// ends with the write. Each row runs with a registered, live controller, under `controller:
// operator` and under `controller: daemon`, and the controller gets nothing. The message and the
// alert are made once, and later runs make none more. The once-only mark of the telling's key stands.
func TestAHeldRefreshTellsItsOwnerByAMessageAndAnAlertWhereItsDeliveryEndsUndelivered(t *testing.T) {
	t.Parallel()
	for _, tc := range unheardEndings() {
		for _, launched := range []bool{false, true} {
			name := tc.name + ", controller: operator"
			if launched {
				name = tc.name + ", controller: daemon"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newUnheardRig(t, unheardOptions{lingers: tc.lingers, launched: launched})
				told := unheardTelling(tc.role, tc.issue, tc.ph, "outbox:41")
				key := r.endAt(tc, told)

				r.wantUnheard(unheardWant{told: told, sentences: unheardSentences(tc.role, tc.issue, "outbox:41"), issue: tc.issue,
					architect: tc.architect, why: tc.why, commands: unheardCommands(mustClaimToken(t, tc.issue, tc.role), false)})
				if !r.unheardMarked(key) {
					t.Errorf("no once-only mark of the message and the alert of the telling under %s", key)
				}
				if left := r.tellings(); len(left) != 0 {
					t.Errorf("the owner's telling rows %v are still queued, want the row ended with the write", left)
				}
				owner := 0
				for _, issue := range []string{"LEGION-1", "LEGION-2", "LEGION-3"} {
					owner += len(r.listener.taken(architectTopic(t, issue), record.RefreshHeldNotice))
				}
				if owner != tc.told {
					t.Errorf("architects were told %d times, want %d", owner, tc.told)
				}
				r.wantNoControllerCopy()

				r.drain(2)
				if posts, alerts := r.dispatch.postsTo(tc.issue), r.alertsOn(tc.issue); len(posts) != 1 || len(alerts) != 1 {
					t.Errorf("after later runs, Dispatch took %d messages and the alert topic %d alerts of %s, want still one each", len(posts), len(alerts), tc.issue)
				}
			})
		}
	}
}

// A held role's refresh-held telling whose send ends undelivered reaches its issue, as one message
// and one alert, or its owner, never both, though the attempt after a refusal goes out under a key
// the listener has not refused (record.AfterRefusals) and a session that takes the telling holds the
// owner's role by then. The message, the alert and the end of the telling's row are one write: where
// the store refuses the row's end, and where another run took the row's lease while this one sent,
// this run writes none of them, and leaves the row as the other run has it. A send the listener
// could not confirm keeps its key, and the listener can forward it again, so the ending after the
// last copy is written the same way. The listener is the HTTP stand-in that answers a key it refused
// with that refusal, and the publisher is the daemon's own client.
func TestAHeldRefreshReachesItsIssueOrItsOwnerAndNotBoth(t *testing.T) {
	t.Parallel()
	rootFailed := func(r *unheardRig) []supervise.Claim {
		return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateFailed, "")}
	}
	const recorded, lost, taken = "the row's end recorded", "the row's end lost", "the row's lease taken by another run"
	for _, tc := range []struct {
		answer  listenerAnswer
		claims  func(*unheardRig) []supervise.Claim
		resends int
	}{
		{answer: refusedMessage, claims: rootWorking},
		{answer: refusedTooLarge, claims: rootWorking},
		{answer: refusedCapability, claims: rootWorking},
		{answer: refusedDenied, claims: rootWorking},
		{answer: refusedUnclaimed, claims: rootFailed},
		{answer: answeredUnconfirmed, claims: rootWorking, resends: len(noticeReholdDelays)},
	} {
		for _, run := range []string{recorded, lost, taken} {
			t.Run(tc.answer.name+", "+run, func(t *testing.T) {
				t.Parallel()
				r := newUnheardRig(t, unheardOptions{})
				r.withClaims(tc.claims(r))
				listener := newListenerStandIn(t, 0, "")
				service := listener.answersAsRoleService(tc.answer)
				r.runner.notices = listener.publisher
				told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
				if tc.resends > 0 {
					told.Resends, told.ResendOf = tc.resends, 77
				}
				row := r.queue("LEGION-2", told)
				_, mark := told.Published(row.ID)
				first := publishKey(t, r.pool, row.ID)
				switch run {
				case lost:
					r.exec(`create function refuse_row_end() returns trigger language plpgsql as $$
						begin raise exception 'the test refuses the end of the telling''s row'; end $$`)
					r.exec(fmt.Sprintf(`create trigger refuse_row_end before delete on outbox for each row when (old.id = %d)
						execute function refuse_row_end()`, row.ID))
				case taken:
					service.intercept(func(listenerwire.PublishRequest) (listenerAnswer, bool) {
						if _, err := r.pool.Exec(r.ctx, `update outbox set lease_token = 'another-run', lease_until = now() + interval '1 hour'
							where id = $1`, row.ID); err != nil {
							t.Errorf("UNKNOWN: give the lease of row %d to another run: %v", row.ID, err)
						}
						return listenerAnswer{}, false
					})
				}
				r.drain(1)
				if keys := publishedKeys(listener); !slices.Equal(keys, []string{first}) {
					t.Fatalf("UNKNOWN: publishes under %v, want the one that did not reach the owner, under %s", keys, first)
				}
				if marked, queued := r.unheardMarked(mark), len(r.messageIDs["LEGION-2"])+len(r.alertIDs["LEGION-2"]); marked != (run == recorded) || (queued == 2) != marked {
					t.Errorf("after the run the telling is marked written: %t, with %d message and alert rows; want both, or neither where the row did not end", marked, queued)
				}
				if standing := len(r.tellings()) == 1; standing != (run != recorded) {
					t.Errorf("after the run the telling's row stands: %t, want %t", standing, run != recorded)
				}
				if run == taken {
					var lease string
					var attempts, refusals int
					if err := r.pool.QueryRow(r.ctx, `select lease_token, attempts, refusals from outbox where id = $1`, row.ID).Scan(&lease, &attempts, &refusals); err != nil {
						t.Fatalf("read the row the other run holds: %v", err)
					}
					if lease != "another-run" || attempts != 0 || refusals != 0 {
						t.Errorf("the row the other run holds has lease %q, %d attempts and %d refusals, want it untouched", lease, attempts, refusals)
					}
					if failures := slices.DeleteFunc(strings.Split(r.logged.String(), "\n"), func(line string) bool {
						return !strings.Contains(line, `"level":"ERROR"`) && !strings.Contains(line, `"level":"WARN"`)
					}); len(failures) != 0 {
						t.Errorf("the run that lost its lease logged %q, want no warning and no error", failures)
					}
				}
				if run == lost {
					r.exec(`drop trigger refuse_row_end on outbox`)
				}
				service.intercept(nil)
				r.exec(`update outbox set lease_token = '', lease_until = null`)
				r.withClaims(rootWorking(r))
				service.holderTakes()
				r.drain(4)

				owner, posts, alerts := service.takenKeys(), r.dispatch.postsTo("LEGION-2"), r.alertsOn("LEGION-2")
				if len(owner)+len(posts) != 1 || len(alerts) != len(posts) {
					t.Errorf("the owner took the telling under %v, Dispatch took %d messages and the alert topic %d alerts of LEGION-2; want the owner to take it once, or one message and one alert",
						owner, len(posts), len(alerts))
				}
				if left := r.tellings(); len(left) != 0 {
					t.Errorf("the telling's rows %v are still queued, want the row ended", left)
				}
			})
		}
	}
}

// leaseLostAfterRead is a store in which another run takes a row's lease once this run has read that
// it still holds it, as a run that stalls past its lease finds it.
type leaseLostAfterRead struct {
	record.Store
	lose func()
}

func (s *leaseLostAfterRead) OutboxLeased(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (bool, error) {
	leased, err := s.Store.OutboxLeased(ctx, tx, id, leaseToken)
	if lose := s.lose; lose != nil {
		s.lose = nil
		lose()
	}
	return leased, err
}

// A run that ends a telling before any send, or writes it beside a suspended owner's waiting copy, and
// whose row's lease another run took after this run read the owner, writes no mark, no message and no
// alert, and leaves the row as the other run has it, with no warning and no error. The run that holds
// the row then writes the telling once.
func TestAHeldRefreshWhoseRowAnotherRunTookIsWrittenByThatRunAlone(t *testing.T) {
	t.Parallel()
	suspended := func(by supervise.SuspendSource) func(*unheardRig) []supervise.Claim {
		return func(r *unheardRig) []supervise.Claim {
			return []supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, by)}
		}
	}
	for _, tc := range []struct {
		name    string
		lingers bool
		claims  func(*unheardRig) []supervise.Claim
		issue   string
		role    claim.Role
		stands  bool
	}{
		{name: "a suspended owner, whose copy waits", claims: suspended(supervise.SuspendedByOperator), issue: "LEGION-2", role: claim.RoleImplementer, stands: true},
		{name: "an owner that stopped with its finished tree", lingers: true, claims: suspended(supervise.SuspendedByDaemon), issue: "LEGION-1", role: claim.RoleTester},
		{name: "no architect for the issue", claims: rootWorking, issue: "LEGION-9", role: claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			records := &leaseLostAfterRead{}
			r := newUnheardRig(t, unheardOptions{lingers: tc.lingers, records: func(inner record.Store) record.Store {
				records.Store = inner
				return records
			}})
			r.withClaims(tc.claims(r))
			rootUnheld(r)
			row := r.queue(tc.issue, unheardTelling(tc.role, tc.issue, phase.Implementing, "outbox:41"))
			lost := false
			records.lose = func() {
				other, err := pgx.ConnectConfig(r.ctx, r.pool.Config().ConnConfig.Copy())
				if err != nil {
					t.Errorf("UNKNOWN: connect as the other run: %v", err)
					return
				}
				defer func() { _ = other.Close(r.ctx) }()
				tag, err := other.Exec(r.ctx, `update outbox set lease_token = 'another-run', lease_until = now() + interval '1 hour' where id = $1`, row.ID)
				lost = err == nil && tag.RowsAffected() == 1
			}
			r.drain(1)
			if !lost {
				t.Fatal("UNKNOWN: the other run took no lease, so this run lost none")
			}
			if messages, alerts := r.messages(), r.alerts(); len(messages) != 0 || len(alerts) != 0 || r.unheardMarked(record.OutboxKey(row.ID)) {
				t.Errorf("the run that lost its row queued message rows %v and alert rows %v, and marked the telling written: %t; want none of them",
					messages, alerts, r.unheardMarked(record.OutboxKey(row.ID)))
			}
			var lease string
			var attempts int
			if err := r.pool.QueryRow(r.ctx, `select lease_token, attempts from outbox where id = $1`, row.ID).Scan(&lease, &attempts); err != nil {
				t.Fatalf("read the row the other run holds: %v", err)
			}
			if lease != "another-run" || attempts != 0 {
				t.Errorf("the row the other run holds has lease %q and %d attempts, want it untouched", lease, attempts)
			}
			if logged := r.logged.String(); strings.Contains(logged, `"level":"ERROR"`) || strings.Contains(logged, `"level":"WARN"`) {
				t.Errorf("the run that lost its row logged %s, want no warning and no error", logged)
			}

			r.exec(`update outbox set lease_token = '', lease_until = null`)
			r.drain(4)
			if posts, alerts := r.dispatch.postsTo(tc.issue), r.alertsOn(tc.issue); len(posts) != 1 || len(alerts) != 1 {
				t.Errorf("Dispatch took %d messages and the alert topic %d alerts of %s from the run that holds the row, want one each", len(posts), len(alerts), tc.issue)
			}
			if stands := len(r.tellings()) == 1; stands != tc.stands {
				t.Errorf("the telling's row stands: %t, want %t", stands, tc.stands)
			}
		})
	}
}

// Where the role notice of a telling's row is still owed to the worker lane when the telling's write
// ends the row, that write records it, and the finish that follows records nothing more.
func TestTheEndOfAHeldRefreshRecordsItsOwedRoleNoticeOnce(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{})
	r.withClaims(rootWorking(r))
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	row := r.queue("LEGION-2", told)
	row.LeaseToken = leaseOutboxRow(t, r.pool, row.ID)
	sent := record.FirstPublish{Message: "told", Payload: `{}`, DedupeKey: publishKey(t, r.pool, row.ID)}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, sent, nil)
		return err
	}); err != nil {
		t.Fatalf("keep the first publish of row %d: %v", row.ID, err)
	}
	recorded := 0
	r.runner.queueWorkerEvent = func(context.Context, pgx.Tx, workerevent.Event) error {
		recorded++
		return nil
	}
	r.runner.oweNotice(row.ID, roleNotice{lease: row.LeaseToken, sent: sent,
		event: workerevent.Event{Kind: workerevent.Notice, Issue: row.Issue, Role: string(claim.RoleArchitect)}})
	notice, key := told.Published(row.ID)
	if err := r.runner.writeUnheardTelling(r.ctx, row.Issue, row.ID, notice, key, mustClaimToken(t, "LEGION-1", claim.RoleArchitect),
		"the listener's NATS grant denied the forward to its architect", r.runner.endsTold(row)); err != nil {
		t.Fatalf("write the telling and end its row: %v", err)
	}
	if err := r.runner.finish(r.ctx, row); err != nil {
		t.Fatalf("finish the row the write ended: %v", err)
	}
	if _, stands := outboxRowOf(t, r.pool, row.ID); recorded != 1 || stands {
		t.Errorf("the owed role notice was recorded %d times and the row stands: %t, want it recorded once and the row ended", recorded, stands)
	}
}

// Reports that a telling's attempts failed name each attempt by its own key: the row's key, then
// the same key with the count of the refusals before it. The telling is written on its issue and
// alerted once for them all, under the key of its row, at each ending a report brings it to, and
// also where every attempt they name follows a refusal.
func TestAHeldRefreshIsWrittenOnceForEveryAttemptItsReportsName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		issue    string
		role     claim.Role
		ph       phase.Phase
		lingers  bool
		resends  int
		refusals []int
	}{
		{name: "the architect stopped with its finished tree", issue: "LEGION-1", role: claim.RoleTester, ph: phase.Verifying, lingers: true, refusals: []int{0, 1, 2}},
		{name: "the architect stopped with its finished tree, each attempt after a refusal", issue: "LEGION-1", role: claim.RoleTester, ph: phase.Verifying, lingers: true, refusals: []int{1, 2}},
		{name: "copies spent", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing, resends: len(noticeReholdDelays), refusals: []int{0, 1, 2}},
		{name: "copies spent, each attempt after a refusal", issue: "LEGION-2", role: claim.RoleImplementer, ph: phase.Implementing, resends: len(noticeReholdDelays), refusals: []int{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{lingers: tc.lingers})
			r.withClaims(rootWorking(r))
			told := unheardTelling(tc.role, tc.issue, tc.ph, "outbox:41")
			row := r.queue(tc.issue, told)
			first := publishKey(t, r.pool, row.ID)
			r.drain(1)
			if tc.lingers {
				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByDaemon)})
			}
			told.Resends = tc.resends
			for _, refusals := range tc.refusals {
				key := record.AfterRefusals(first, refusals)
				if err := store.KeepPublishedNoticeKey(r.ctx, r.pool, key); err != nil {
					t.Fatalf("keep the key of the attempt %s: %v", key, err)
				}
				report := laneReport{fmt.Sprintf("evt-failed-%d", refusals), "delivery_failed", architectTopic(t, "LEGION-1"),
					noticeSummary(told.Kind, row.Issue), told, key, "ses_architect_legion-1"}
				if err := r.runner.rehold(r.ctx, report.envelope(t)); err != nil {
					t.Fatalf("rehold the telling on the report of its attempt %s: %v", key, err)
				}
			}
			r.drain(3)
			if posts, alerts := r.dispatch.postsTo(tc.issue), r.alertsOn(tc.issue); len(posts) != 1 || len(alerts) != 1 {
				t.Errorf("Dispatch took %d messages and the alert topic %d alerts of %s, want one each for the %d reports", len(posts), len(alerts), tc.issue, len(tc.refusals))
			}
			written := loggedMessages(t, r.logged.String(), "outbox refresh-held telling written on its issue and sent to the alert route: its architect did not take it")
			if len(written) != 1 || written[0]["row"] != float64(row.ID) {
				t.Errorf("the log says the telling was written as %v, want one line that names row %d", written, row.ID)
			}
			if !r.unheardMarked(record.OutboxKey(row.ID)) {
				t.Errorf("no once-only mark of the telling under its row's key %s", record.OutboxKey(row.ID))
			}
		})
	}
}

func (r *unheardRig) exec(statement string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, statement); err != nil {
		r.t.Fatalf("run %q: %v", statement, err)
	}
}

// The message and the alert of a telling its owner did not take name the operator's commands for
// the held role's kind, as each row writes them: the suspend and then the resume, and the stop for
// every role but a tree's root architect, whose stop the daemon refuses; a role that holds a claim
// other than its role's own is named by that claim. Each telling ends at a forward the listener's
// NATS grant denies, but the one of a root's architect on an issue no workflow record holds, as the
// operator spawns one, which ends with no architect the notice can reach: its commands leave out the
// stop too, since the daemon refuses that claim the stop by the claim it supervises, not by a record.
func TestAHeldRefreshTellsItsOwnerTheOperatorsCommandsForEachKindOfRole(t *testing.T) {
	t.Parallel()
	numbered, err := claim.AgentToken("legion", "LEGION-2", claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	if err != nil {
		t.Fatalf("the numbered implementer's token: %v", err)
	}
	for _, tc := range []struct {
		name    string
		issue   string
		role    claim.Role
		held    claim.Token
		root    bool
		spawned bool
	}{
		{name: "a root's architect", issue: "LEGION-1", role: claim.RoleArchitect, root: true},
		{name: "L4h a root's architect on an issue no workflow record holds, as the operator spawns one", issue: "LEGION-9",
			role: claim.RoleArchitect, root: true, spawned: true},
		{name: "a child's architect", issue: "LEGION-2", role: claim.RoleArchitect},
		{name: "a numbered agent, whose claim is not its role's own", issue: "LEGION-2", role: claim.RoleImplementer, held: numbered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{})
			told := unheardTelling(tc.role, tc.issue, phase.Implementing, "outbox:41")
			held := mustClaimToken(t, tc.issue, tc.role)
			if tc.held != "" {
				told.Claim, held = tc.held, tc.held
			}
			claims, architect, why := rootWorking(r), "LEGION-1", "the listener's NATS grant denied the forward to its architect"
			if tc.spawned {
				claims = append(claims, supervise.Claim{Token: held, Tree: tc.issue, Issue: tc.issue, Role: tc.role, State: supervise.StateIdle,
					Session: "ses_architect_" + strings.ToLower(tc.issue)})
				architect, why = "", "the issue has no architect the notice can reach"
			}
			r.withClaims(claims)
			rootRefusing(notify.ErrPublishDenied{Message: "Permissions Violation for Publish"})(r)
			r.queue(tc.issue, told)
			r.drain(3)
			r.wantUnheard(unheardWant{told: told, sentences: unheardSentences(tc.role, tc.issue, "outbox:41"), issue: tc.issue,
				architect: architect, why: why, commands: unheardCommands(held, tc.root)})
		})
	}
}

// A notice of an issue pod's disk is handed to the controller where no architect will hold the
// owner's role again (a finished tree's suspended architect, a root architect that will not hold
// its role again and the finished-tree check at a re-hold), and at none of the other endings, where
// it ends with nobody told. No ending writes a disk notice on the issue or alerts it: the message
// and the alert are a held refresh's alone.
func TestADiskNoticeIsHandedToTheControllerOnlyWhereNoArchitectWillHoldTheRole(t *testing.T) {
	t.Parallel()
	for _, tc := range unheardEndings() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{lingers: tc.lingers})
			kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
				Reason: "The daemon did not delete the pod of " + tc.issue + " (pod pod-a)."}
			r.endAt(tc, kept)
			want := 0
			if tc.diskToo {
				want = 1
			}
			taken := r.listener.taken(controllerRoleTopic, record.WorkspaceKeptNotice)
			if len(taken) != want {
				t.Fatalf("the controller's role topic took %d copies of the workspace-kept notice, want %d", len(taken), want)
			}
			if want == 1 && taken[0].Reason != kept.Reason {
				t.Errorf("the controller's copy says %q, want the notice's words %q", taken[0].Reason, kept.Reason)
			}
			r.wantNoUnheard()
		})
	}
}

// Where the owner takes the telling, of whichever hold class, nothing is written on the issue and
// nothing is alerted.
func TestAHeldRefreshTellsItsOwnerNoMessageAndNoAlertWhereTheOwnerTakesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, reason string }{
		{name: "turn", reason: "Reason: the role is in a turn."},
		{name: "background", reason: "Reason: the process reported that its background work runs."},
		{name: "unreported", reason: "Reason: the daemon holds no accepted report of the process's work since its last turn started: the process sent none, or the daemon refused each report it sent (the daemon's `api: refused a session activity report` lines)."},
		{name: "read-failed", reason: "Reason: the daemon could not read the last report of the process: the store did not answer within its bound."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{})
			r.withClaims(rootWorking(r))
			sentences := unheardSentences(claim.RoleImplementer, "LEGION-2", "outbox:41")
			sentences[2] = tc.reason
			told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
			told.Reason = strings.Join(sentences, " ")
			r.queue("LEGION-2", told)
			r.drain(3)
			if taken := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
				t.Fatalf("LEGION-1's architect took %v, want the telling once", taken)
			}
			r.wantNoUnheard()
			r.wantNoControllerCopy()
		})
	}
}

// A held worker of a child whose own architect failed is told by the architect above that child,
// which the owner walk reaches past the failed one: the delivery ends delivered, and nothing is
// written on the issue or alerted.
func TestAHeldRefreshTellsItsOwnerAboveAChildArchitectThatFailed(t *testing.T) {
	t.Parallel()
	r := newUnheardRig(t, unheardOptions{})
	r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, ""), r.architectOf("LEGION-2", supervise.StateFailed, "")})
	child := architectTopic(t, "LEGION-2")
	r.listener.refuse(child, unheardNoHolder(child))
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	r.queue("LEGION-2", told)
	r.drain(3)

	root := r.listener.taken(architectTopic(t, "LEGION-1"), record.RefreshHeldNotice)
	if len(root) != 1 || root[0].Reason != told.Reason {
		t.Fatalf("LEGION-1's architect took %v, want the telling once", root)
	}
	if attempts := r.listener.attemptsOf(child); attempts != 0 {
		t.Errorf("%d publishes to the failed child architect's topic, want none: the walk passes over it", attempts)
	}
	r.wantNoUnheard()
	r.wantNoControllerCopy()
	if left := r.tellings(); len(left) != 0 {
		t.Errorf("the telling rows %v are still queued, want the row finished", left)
	}
}

// A telling whose owner walk cannot read the tree at its delivery, the store failing the read, has
// met no ending: nothing is published, written or alerted, and its row stands with that failure as
// its last error. Its next attempt, with the read answered, tells the owning architect once.
func TestAHeldRefreshTellsItsOwnerOnTheAttemptAfterItsOwnerWalkFailed(t *testing.T) {
	t.Parallel()
	armed := &armedFailure{}
	r := newUnheardRig(t, unheardOptions{records: func(records record.Store) record.Store {
		return failingIssueRecords{Store: records, armed: armed}
	}})
	r.withClaims(rootWorking(r))
	root := architectTopic(t, "LEGION-1")
	told := unheardTelling(claim.RoleImplementer, "LEGION-2", phase.Implementing, "outbox:41")
	row := r.queue("LEGION-2", told)
	armed.on.Store(true)
	r.drain(1)

	if armed.on.Load() {
		t.Fatalf("the delivery read no issue, want the walk's read failed")
	}
	var attempts int
	var lastError string
	if err := r.pool.QueryRow(r.ctx, "select attempts, last_error from outbox where id = $1", row.ID).Scan(&attempts, &lastError); err != nil {
		t.Fatalf("read the telling's row after the failed read, want it standing: %v", err)
	}
	if attempts != 1 || !strings.Contains(lastError, "read the tree of notice row") || !strings.Contains(lastError, "the database closed the connection") {
		t.Fatalf("the telling's row stands after %d attempts with the last error %q, want one attempt failed at the walk's read", attempts, lastError)
	}
	if published := r.listener.attemptsOf(root) + r.listener.attemptsOf(controllerRoleTopic); published != 0 {
		t.Fatalf("%d publishes after the failed read, want none", published)
	}
	r.wantNoUnheard()

	r.drain(1)
	if taken := r.listener.taken(root, record.RefreshHeldNotice); len(taken) != 1 || taken[0].Reason != told.Reason {
		t.Fatalf("LEGION-1's architect took %v, want the telling once", taken)
	}
	if left := r.tellings(); len(left) != 0 {
		t.Errorf("the telling rows %v are still queued, want the row finished", left)
	}
	r.wantNoUnheard()
	r.wantNoControllerCopy()
}

// The owner's claim is suspended, not by the idle release, in a tree that does not linger, with or
// without an earlier notice to that owner still waiting. Two tellings follow: each is written on
// its issue and alerted once, ahead of any fence that holds it behind the earlier notice, with the
// telling's own fields, why the owner did not take it and the operator's commands; the owner's rows
// keep waiting, and once its claim resumes, the owner is told the earlier notice where one waits and
// then each telling, in order. The controller is told nothing, and the resume writes and alerts
// nothing more.
func TestAHeldRefreshTellsItsOwnerWhoseClaimIsSuspendedByAMessageAndAnAlertAheadOfTheFence(t *testing.T) {
	t.Parallel()
	for _, earlierWaits := range []bool{true, false} {
		for _, launched := range []bool{false, true} {
			name := "no earlier notice waits"
			if earlierWaits {
				name = "an earlier notice waits"
			}
			if launched {
				name += ", controller: daemon"
			} else {
				name += ", controller: operator"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				r := newUnheardRig(t, unheardOptions{launched: launched})
				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateSuspended, supervise.SuspendedByOperator)})
				root := architectTopic(t, "LEGION-1")
				r.listener.refuse(root, unheardNoHolder(root))
				var want []string
				if earlierWaits {
					earlier := record.Notice{Kind: "worker-died", Role: claim.RolePlanner, Phase: phase.Planning,
						Reason: "The planner of LEGION-2 died."}
					r.queue("LEGION-2", earlier)
					want = append(want, string(earlier.Kind)+": "+earlier.Reason)
				}
				first := unheardTelling(claim.RoleTester, "LEGION-3", phase.Testing, "outbox:41")
				second := unheardTelling(claim.RolePlanner, "LEGION-2", phase.Planning, "outbox:52")
				firstRow, secondRow := r.queue("LEGION-3", first), r.queue("LEGION-2", second)
				want = append(want, string(first.Kind)+": "+first.Reason, string(second.Kind)+": "+second.Reason)
				r.drain(3)

				const why = "its architect's claim is suspended"
				r.wantUnheard(unheardWant{told: first, sentences: unheardSentences(claim.RoleTester, "LEGION-3", "outbox:41"), issue: "LEGION-3",
					architect: "LEGION-1", why: why, commands: unheardCommands(mustClaimToken(t, "LEGION-3", claim.RoleTester), false)})
				r.wantUnheard(unheardWant{told: second, sentences: unheardSentences(claim.RolePlanner, "LEGION-2", "outbox:52"), issue: "LEGION-2",
					architect: "LEGION-1", why: why, commands: unheardCommands(mustClaimToken(t, "LEGION-2", claim.RolePlanner), false)})
				for _, row := range []record.OutboxRow{firstRow, secondRow} {
					if !r.unheardMarked(record.OutboxKey(row.ID)) {
						t.Errorf("no once-only mark of the message and the alert of telling row %d", row.ID)
					}
				}
				if waiting := r.tellings(); len(waiting) != 2 {
					t.Fatalf("the owner's telling rows %v, want both still waiting for the owner", waiting)
				}
				if told := r.listener.takenBy(root); len(told) != 0 {
					t.Fatalf("the suspended owner took %v, want nothing", told)
				}
				r.wantNoControllerCopy()

				r.withClaims([]supervise.Claim{r.architectOf("LEGION-1", supervise.StateWorking, "")})
				r.listener.refuse(root, nil)
				r.drain(6)
				if told := r.listener.takenBy(root); !slices.Equal(told, want) {
					t.Fatalf("the resumed owner took %q, want %q in that order", told, want)
				}
				if waiting := r.tellings(); len(waiting) != 0 {
					t.Errorf("the owner's telling rows %v are still queued, want them published", waiting)
				}
				if posts, alerts := len(r.dispatch.postsTo("LEGION-3"))+len(r.dispatch.postsTo("LEGION-2")), len(r.alertsTaken()); posts != 2 || alerts != 2 {
					t.Errorf("once the owner resumed, Dispatch took %d messages and the alert topic %d alerts, want still two each", posts, alerts)
				}
				r.wantNoControllerCopy()
			})
		}
	}
}

// The owner is the tree root's architect, suspended other than by the idle release, in a tree that
// does not linger. Whatever the telling's wake then does, the telling is written on its issue and
// alerted once with why, ahead of the wake, and the controller is told nothing. Where its own exit
// suspended it and a wake reaches its issue, that wake resumes it, and the woken owner takes the
// telling once. Everywhere else the claim stays suspended by its source and the owner's row keeps
// waiting for it: the same owner whose root left the workflow while the operator runs a tree under
// its key, a leave that takes no linger, so that no wake reaches the issue (wakeableIssue); the
// same owner while a project's pause holds its resume; the same owner whose recorded session
// another claim holds, so that the rule refuses the resume the wake asks (supervise's
// resumeRefusal), and the same again with a start of it queued, which that refusal keeps queued;
// and an owner the controller, the daemon or a project release suspended, which the delivery never
// resumes. The pause stands in the supervisor's Deps.Paused alone: a notice row does not run while
// an open pause names its project, so the attempt is one leased before the pause. The operator's
// suspension is
// TestAHeldRefreshTellsItsOwnerWhoseClaimIsSuspendedByAMessageAndAnAlertAheadOfTheFence's.
func TestAHeldRefreshTellsASuspendedRootByAMessageAndAnAlertWhateverItsWakeDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                            string
		by                                              supervise.SuspendSource
		leftWorkflow, paused, sessionTaken, startQueued bool
		resumed                                         bool
	}{
		{name: "its own exit, of an issue a wake reaches", by: supervise.SuspendedByExit, resumed: true},
		{name: "its own exit, its recorded session held by another claim", by: supervise.SuspendedByExit, sessionTaken: true},
		{name: "its own exit, its session held by another claim and a start of it queued", by: supervise.SuspendedByExit, sessionTaken: true, startQueued: true},
		{name: "its own exit, its root out of the workflow under the operator's tree", by: supervise.SuspendedByExit, leftWorkflow: true},
		{name: "its own exit, while the project is paused", by: supervise.SuspendedByExit, paused: true},
		{name: "the controller", by: supervise.SuspendedByController},
		{name: "the daemon", by: supervise.SuspendedByDaemon},
		{name: "a project release", by: supervise.SuspendedByProjectRelease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUnheardRig(t, unheardOptions{})
			if tc.leftWorkflow {
				r.leaveUnderOperator()
			}
			owner := r.architectOf("LEGION-1", supervise.StateSuspended, tc.by)
			r.withClaims([]supervise.Claim{owner})
			if tc.paused {
				r.runner.supervisor.deps.Paused = func() (int64, bool) { return 7, true }
			}
			if tc.sessionTaken {
				takeSessions(t, r.runner.supervisor, owner.Session)
			}
			if tc.startQueued {
				r.queueExitWakeStart(owner)
			}
			machine, found := r.runner.supervisor.Machine(owner.Token)
			if !found {
				t.Fatalf("no machine supervises %s", owner.Token)
			}
			root := architectTopic(t, "LEGION-1")
			r.listener.refuse(root, unheardNoHolder(root))
			told := unheardTelling(claim.RoleTester, "LEGION-3", phase.Testing, "outbox:41")
			row := r.queue("LEGION-3", told)
			r.drain(3)

			r.wantUnheard(unheardWant{told: told, sentences: unheardSentences(claim.RoleTester, "LEGION-3", "outbox:41"), issue: "LEGION-3",
				architect: "LEGION-1", why: "its architect's claim is suspended", commands: unheardCommands(mustClaimToken(t, "LEGION-3", claim.RoleTester), false)})
			if !r.unheardMarked(record.OutboxKey(row.ID)) {
				t.Errorf("no once-only mark of the message and the alert of telling row %d", row.ID)
			}
			held := machine.View()
			if !tc.resumed {
				if held.State != supervise.StateSuspended || held.SuspendedBy != tc.by {
					t.Fatalf("the owner's claim is %s by %q, want it still suspended by %q: the telling's wake resumes nothing", held.State, held.SuspendedBy, tc.by)
				}
				if waiting := r.tellings(); len(waiting) != 1 {
					t.Fatalf("the owner's telling rows %v, want the one still waiting for the owner", waiting)
				}
				if tc.startQueued {
					var lastError string
					if err := r.pool.QueryRow(r.ctx, "select last_error from outbox where id = $1", row.ID).Scan(&lastError); err != nil {
						t.Fatalf("read the last error of telling row %d: %v", row.ID, err)
					}
					if want := "waits for the start queued for LEGION-1's architect"; !strings.Contains(lastError, want) {
						t.Errorf("telling row %d's last error is %q, want the wait for the queued start (%q)", row.ID, lastError, want)
					}
				}
				if taken := r.listener.takenBy(root); len(taken) != 0 {
					t.Fatalf("the suspended owner took %v, want nothing", taken)
				}
				r.wantNoControllerCopy()
				return
			}
			if held.State == supervise.StateSuspended {
				t.Fatalf("after the telling's attempts the owner's claim is %s by %q, want it resumed by the telling's wake", held.State, held.SuspendedBy)
			}
			r.listener.refuse(root, nil)
			r.drain(3)
			if taken, want := r.listener.takenBy(root), []string{string(told.Kind) + ": " + told.Reason}; !slices.Equal(taken, want) {
				t.Fatalf("the woken owner took %q, want %q once", taken, want)
			}
			if waiting := r.tellings(); len(waiting) != 0 {
				t.Errorf("the owner's telling rows %v are still queued, want the one published", waiting)
			}
			if posts, alerts := len(r.dispatch.postsTo("LEGION-3")), len(r.alertsTaken()); posts != 1 || alerts != 1 {
				t.Errorf("once the owner resumed, Dispatch took %d messages and the alert topic %d alerts, want still one each", posts, alerts)
			}
			r.wantNoControllerCopy()
		})
	}
}

// The owner's claim was suspended by the idle release, so the telling wakes its pod and waits, and
// the woken owner is told; nothing is written on the issue, nothing is alerted and the controller
// is told nothing.
func TestAHeldRefreshTellsItsOwnerTheIdleReleaseStoppedByWakingIt(t *testing.T) {
	t.Parallel()
	r := newCloseWaitRig(t, claim.RoleTester)
	registerProjectControllerAs(t, r.pool.Config().ConnString(), "LEGION", "ses_controller")
	r.publisher.holds(legionController, "ses_controller")
	r.release()
	told := unheardTelling(claim.RoleTester, "LEGION-2", phase.Verifying, "outbox:41")
	row := r.enqueue("LEGION-2", told)
	r.attempt(row)
	if resumes := podResumes(t, r.pool, "LEGION-1"); resumes != 1 {
		t.Fatalf("recorded resumes of LEGION-1 = %d, want the one wake the telling took", resumes)
	}
	r.publisher.setAbsent()
	for range 4 {
		if !r.stands(row.ID) {
			break
		}
		r.attempt(row)
	}
	_, delivered := r.publisher.snapshot()
	var toOwner, toController int
	for _, published := range delivered {
		notice, ok := published.payload.(record.Notice)
		if !ok || notice.Kind != record.RefreshHeldNotice {
			continue
		}
		switch published.topic {
		case architectTopic(t, "LEGION-1"):
			if notice.Reason != told.Reason {
				t.Errorf("the woken owner took %q, want the telling's words", notice.Reason)
			}
			toOwner++
		case controllerRoleTopic:
			toController++
		}
	}
	if toOwner != 1 || toController != 0 || r.stands(row.ID) {
		t.Fatalf("the woken owner was told %d times and the controller %d times, row %d still queued: %t; want the owner told once and the controller never",
			toOwner, toController, row.ID, r.stands(row.ID))
	}
	var written int
	if err := r.pool.QueryRow(t.Context(), `select (select count(*) from outbox where kind = $1 or (kind = $2 and payload->>'kind' in ($3, $4)))
		+ (select count(*) from processed_events where source = 'refresh-held-unheard')`,
		string(record.OutboxKindDispatchMessage), string(record.OutboxKindControllerNotice),
		string(record.RefreshHeldNotice), string(record.RefreshHeldAlertNotice)).Scan(&written); err != nil {
		t.Fatalf("count the messages, alerts and controller copies: %v", err)
	}
	if written != 0 {
		t.Fatalf("%d message, alert, controller copy rows and marks of the telling, want none for an owner the idle release stopped", written)
	}
}

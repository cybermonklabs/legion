package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sessionView is, in the one order they reached it, every copy of one issue's events that reaches
// session s1, which follows the issue's topic family: what the outbox publishes to that family or
// to s1's own subject, and the mentions the listener hands s1. Each copy is appended under the
// view's lock at the moment it lands - the outbox's publish as it is accepted, the listener's send
// as it records it - so the order of the list is the order s1's relay hands them on.
//
// It is also the outbox's publisher, and refuses every publish to a topic under refused while that
// is set: the stream not capturing the issue's topic family, so the outbox backs the send off.
type sessionView struct {
	mu      sync.Mutex
	issue   string
	refused string
	// ownOnly is that s1 follows no topic family: only its own subject and its mentions reach it.
	ownOnly bool
	copies  []sessionCopy
}

// sessionCopy is one copy that reached s1: the event it is a copy of, by its id for the outbox's
// envelopes and by the comment's body for a mention, and the channel it came on.
type sessionCopy struct {
	eventID int64
	body    string
	channel string
}

// mentionChannel is the channel a mention the listener hands s1 comes on.
const mentionChannel = "mention"

func (v *sessionView) topicFamily() string {
	return "notifications.dispatch.issue." + v.issue + "."
}

// refuseTopics makes the stream refuse every publish to the issue's topic family, or capture it
// again when refuse is false.
func (v *sessionView) refuseTopics(refuse bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.refused = ""
	if refuse {
		v.refused = v.topicFamily()
	}
}

// mentionLanded is the stand-in listener's landed hook: a send it handed s1.
func (v *sessionView) mentionLanded(send mentionListenerSend) {
	if send.session != "s1" {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.copies = append(v.copies, sessionCopy{body: send.body, channel: mentionChannel})
}

func (v *sessionView) Connected() bool { return true }

func (v *sessionView) ConnectionChanged() <-chan struct{} { return nil }

func (v *sessionView) WindowUntil(func() time.Time) bus.Sender { return v }

func (v *sessionView) Request(_ string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return v.PublishAsync(item)
}

func (v *sessionView) PublishStoredAsync(_ string, item contracts.Envelope, _ string) <-chan error {
	return v.PublishAsync(item)
}

func (v *sessionView) Probe(time.Duration) error { return nil }

func (v *sessionView) PublishAsync(item contracts.Envelope) <-chan error {
	answer := make(chan error, 1)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.refused != "" && strings.HasPrefix(item.Topic, v.refused) {
		answer <- errors.New("the stream does not capture " + item.Topic)
		return answer
	}
	if (!v.ownOnly && strings.HasPrefix(item.Topic, v.topicFamily())) || item.Topic == contracts.LegacyAgentSubject("s1") {
		id, err := strconv.ParseInt(item.SourceEventID, 10, 64)
		if err != nil {
			answer <- err
			return answer
		}
		v.copies = append(v.copies, sessionCopy{eventID: id, channel: item.Topic})
	}
	answer <- nil
	return answer
}

// order is the order s1 takes the events of ids in: every copy of one of them, in the order the
// copies reached s1, a repeat of an event s1 already took dropped, as its host drops one by its
// event id. mentioned maps the comment bodies of mentions to their events. own is the channel of
// each copy of commentEvent that reached s1 on its own channels - the listener's mentions
// (mentionChannel) and the outbox's publishes to s1's own subject - before any dedupe.
func (v *sessionView) order(ids []int64, mentioned map[string]int64, commentEvent int64) (taken []int64, own []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	seen := map[int64]bool{}
	for _, copied := range v.copies {
		id := copied.eventID
		if copied.channel == mentionChannel {
			id = mentioned[copied.body]
		}
		if !slices.Contains(ids, id) {
			continue
		}
		if id == commentEvent && (copied.channel == mentionChannel || copied.channel == contracts.LegacyAgentSubject("s1")) {
			own = append(own, copied.channel)
		}
		if !seen[id] {
			seen[id] = true
			taken = append(taken, id)
		}
	}
	return taken, own
}

// commentEventID is the id of the comment.created event of commentID.
func commentEventID(t *testing.T, database *store.Store, commentID string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events where type = 'comment.created' and payload ->> 'id' = $1
	`, commentID).Scan(&id); err != nil {
		t.Fatalf("read the comment.created event of %s: %v", commentID, err)
	}
	return id
}

// eventAttempts is the attempt count of event id and whether it is published.
func eventAttempts(t *testing.T, database *store.Store, id int64) (attempts int, published bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select attempt_count, published_at is not null from events where id = $1
	`, id).Scan(&attempts, &published); err != nil {
		t.Fatalf("read event %d: %v", id, err)
	}
	return attempts, published
}

// unpublishedEvents counts the events of issueKey the outbox has not published.
func unpublishedEvents(t *testing.T, database *store.Store, issueKey string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where issue_key = $1 and published_at is null
	`, issueKey).Scan(&count); err != nil {
		t.Fatalf("count the unpublished events of %s: %v", issueKey, err)
	}
	return count
}

// A session takes a mention's copy only after each earlier event of the same issue that targets
// it, on both roads a mention's copy takes: the API's own send of the mention, and the outbox's
// comment_fallback_copies row, which it publishes when that send does not settle. Session s1
// follows the issue's topic family, so event 1 - a session's comment, which the outbox sends to
// that family alone - targets it, and the stream refuses the family's subjects, so event 1's
// topic send backs off. A person's later comment of the issue mentions s1. s1 takes event 1
// first and the comment's copy once.
//
// The control is the same issue with the stream capturing the topic family: event 1 is published
// before the comment is written, and s1 takes them in that order. It is what shows the rig reads
// s1's copies in the order they landed: a rig that read them in any other order would fail it too.
func TestAMentionCopyKeepsTheIssueOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// backsOff is whether the stream refuses the topic family while event 1 is first sent.
		backsOff bool
		// fallback is whether the mention's send is held past a claim lease, the outbox holding
		// s1's copy of the comment as a comment_fallback_copies row, and then fails while event 1
		// still backs off, so the row is the copy s1 takes. The issue's route is s1 then, which is
		// the copy the outbox holds; event 1, a session's comment, goes to the topic family alone
		// either way.
		fallback bool
		// channel is where the comment's one copy reaches s1: the listener's mention, or the
		// outbox's publish of the row to s1's own subject.
		channel string
	}{
		{name: "the API's send of the mention, event 1's topic send backed off", backsOff: true, channel: mentionChannel},
		{name: "the outbox's fallback copy of the mention, event 1's topic send backed off", backsOff: true, fallback: true, channel: contracts.LegacyAgentSubject("s1")},
		{name: "control: event 1's topic send published before the comment", channel: mentionChannel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Logf("start %s", time.Now().UTC().Format(time.RFC3339Nano))
			clock := clocktest.Held()
			listener, state := newMentionListenerOn(t, clock.Now)
			// The deployment publishes its events through an outbox, which runs beside the server
			// below, so a mention's send keeps its order behind the events that outbox still owes.
			// The listener answers every call at once - a send the test stalls is released by the
			// test - and no send of these rows meets a take-over's answer, so nothing a row waits for
			// runs on the server's clock (Deps.Clock): it is held still, which ends no listener call
			// and no lookup by a timer. The outbox runs on its own clock, the wall clock. The
			// sender's parks run on the sender's own clock (mentionSender.clock): the wall clock
			// too, but in the row of the API's own send behind a backed-off event 1, which gives
			// the sender a fake it moves (senderClock).
			handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, clock: clock, outboxPublishes: true,
			})
			issue := createInteractionIssue(t, handler, "TEST", "A mention after a backed-off event", "before")
			if tc.fallback {
				if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
					"route": "session:s1",
				}, "alice"); patched.Code != http.StatusOK {
					t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
				}
			}
			view := &sessionView{issue: issue.Key}
			state.mu.Lock()
			state.landed = view.mentionLanded
			state.mu.Unlock()
			runOutboxBeside(t, deps, view)
			// wakeOutbox wakes the outbox beside the row as an insert of events wakes it, a
			// notification on EventsChannel: it scans at once, and runs its fallback pass after the
			// scan, rather than when its retry timer, armed to the earliest back-off on the real
			// clock, fires.
			wakeOutbox := func() {
				t.Helper()
				if _, err := database.Pool.Exec(context.Background(), `select pg_notify($1, '')`, EventsChannel); err != nil {
					t.Fatalf("wake the outbox: %v", err)
				}
			}
			endEventWait := func(id int64, what string) {
				t.Helper()
				if _, err := database.Pool.Exec(context.Background(), `
					update events set next_attempt_at = now() where id = $1 and published_at is null
				`, id); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			waitUntil(t, "the issue's first events published", func() bool {
				return unpublishedEvents(t, database, issue.Key) == 0
			})

			view.refuseTopics(tc.backsOff)
			firstComment := decodeMentionedComment(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "event 1, by a session", "actor": map[string]any{"kind": "session", "id": "s2"},
			}))
			first := commentEventID(t, database, firstComment.ID)
			firstPublished := func() bool {
				_, published := eventAttempts(t, database, first)
				return published
			}
			if tc.backsOff {
				waitUntil(t, "event 1's topic send backed off", func() bool {
					attempts, _ := eventAttempts(t, database, first)
					return attempts > 0
				})
			} else {
				waitUntil(t, "event 1 published", firstPublished)
			}

			release := func() {}
			if tc.fallback {
				_, release = state.stall("s1")
				t.Cleanup(release)
			}
			// senderClock is the clock of the sender's parks in the row of the API's own send
			// behind a backed-off event 1. That send parks on a held lane while event 1 is owed,
			// and each park's timer (mentionOrderRetry: 50 ms, doubling to 2 s) runs on the
			// sender's clock, so on the wall clock the send would wait out the park still pending
			// once event 1 is published. On this fake no park ends until the test moves it, which
			// it does twice: once while event 1 is owed, so the send is tried again and must wait
			// behind event 1 again (below), and once event 1 is published, so no park is waited
			// out on the wall clock. What the sender stamps on it - when a send began to wait
			// (heldSince) - stays in the sender, judged on the same fake and written to no row, so
			// the fake's fixed moment is safe. The other rows keep the wall clock: no test moves a
			// fake there, so a park in them would never end. It is set under the sender's lock
			// before the mention's send is queued.
			var senderClock *clocktest.Fake
			if tc.backsOff && !tc.fallback {
				senderClock = fakeMentionClock()
				served.mentions.mu.Lock()
				served.mentions.clock = senderClock
				served.mentions.mu.Unlock()
			}
			const body = "the comment that mentions s1"
			mention := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
				"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
			}))
			comment := commentEventID(t, database, mention.ID)
			t.Logf("event 1 id=%d, the comment's event id=%d", first, comment)

			if tc.fallback {
				// The send is held, at the listener or before it, under the sender's live claim;
				// a claim lease passes, and the outbox holds s1's copy as a fallback row.
				waitUntil(t, "the mention's send held under a live claim", func() bool {
					return claimedPending(t, database, mention.ID, "session:s1")
				})
				ageAttempts(t, database, mention.ID)
				// The outbox holds the copy as a row only on a scan that reads the comment's event
				// after its attempt is aged. The scan the comment's insert woke may have read it
				// before: it found the send live and held the event back behind event 1 (holdBack
				// in internal/dispatch/outbox), due at the end of event 1's first back-off
				// (retry.Delay, 1 s), so the next scan to read it would come only then, on the
				// outbox's own timer. Once that first scan has recorded its hold (the event's
				// next_attempt_at set), no scan reads the event before it is due and none writes
				// that hold again: it ends now and the outbox is woken, so a scan reads the aged
				// attempt and holds the copy as a row at once. Where the first scan read the aged
				// attempt, it holds the row already and this changes nothing.
				testwait.Until(t, "the outbox's first scan of the comment's event to hold it back", func() (string, bool) {
					var held bool
					if err := database.Pool.QueryRow(context.Background(), `
						select next_attempt_at is not null from events where id = $1
					`, comment).Scan(&held); err != nil {
						t.Fatalf("read the comment's event: %v", err)
					}
					return fmt.Sprintf("held back: %t", held), held
				})
				endEventWait(comment, "end the hold of the comment's event")
				wakeOutbox()
				awaitHeldCopy(t, database, mention.ID, contracts.LegacyAgentSubject("s1"))
				// The send fails while event 1 still backs off: here its attempt is written failed,
				// as a send that found s1 no longer live records it with no try, and a send that
				// does reach the listener is refused. The row is the copy s1 takes.
				state.refuseSends("s1")
				if _, err := database.Pool.Exec(context.Background(), `
					update comment_deliveries set state = 'failed', error = 'no live session'
					where comment_id = $1 and state = 'pending'
				`, mention.ID); err != nil {
					t.Fatalf("fail the mention's attempt: %v", err)
				}
				// The row is made due with the failure, so the outbox's next fallback pass claims it
				// and decides it with the attempt failed; a pass that claimed it before records
				// nothing over this write (its record is guarded on its own claim).
				if _, err := database.Pool.Exec(context.Background(), `
					update comment_fallback_copies set next_attempt_at = now() - interval '1 second' where comment_id = $1
				`, mention.ID); err != nil {
					t.Fatalf("make the mention's fallback row due: %v", err)
				}
				release()
				// The outbox is woken, so a fallback pass decides the row now, while event 1 still
				// backs off: it holds the copy back behind event 1 rather than publishing it.
				wakeOutbox()
				awaitFallbackReleased(t, database, mention.ID, contracts.LegacyAgentSubject("s1"))
			} else if tc.backsOff {
				// The mention's send waits behind event 1 on a held lane, so nothing reaches s1
				// before event 1 does.
				awaitHeldBehind(t, served.mentions, state, mention.ID, first)
				if sent := state.sent(); len(sent) != 0 {
					t.Fatalf("the listener took %v while event 1 still backed off, want nothing: the mention's send "+
						"waits behind event 1, which targets s1 through the topic family it follows", sent)
				}
				// A retry of the parked send while event 1 is still owed waits behind it again. The
				// fake moves to the deadline of the park's timer, so the lane tries the send once
				// more at once: it finds event 1 still owed and parks the send again, on a timer
				// mentionOrderRetry(2) past the first, where a retry that did not wait would hand
				// the listener the send. The wait ends at either, and its reading says which.
				parked := senderClock.AwaitArmed(t, "the timer of the first park of the mention's send behind event 1", 1)[0]
				senderClock.Set(parked)
				next := parked.Add(mentionOrderRetry(2))
				var retried []mentionListenerSend
				var armed []time.Time
				testwait.Until(t, "the retry of the mention's send while event 1 is owed to park it again, or the listener to take a send", func() (string, bool) {
					retried, armed = state.sent(), senderClock.Armed()
					return fmt.Sprintf("the listener took %v; the sender's park timers armed at %v", retried, armed),
						len(retried) > 0 || len(armed) > 0
				})
				if len(retried) != 0 {
					t.Fatalf("the listener took %v from the retry of the mention's send while event 1 still backed off, want "+
						"nothing: the retry while event 1 is owed sends nothing and parks the send behind event 1 again", retried)
				}
				if !slices.Equal(armed, []time.Time{next}) {
					t.Fatalf("the sender's park timers armed at %v after the retry of the mention's send while event 1 is owed, "+
						"want the next park's alone, at %s: the retry parks the send behind event 1 again", armed, next.Format(time.RFC3339Nano))
				}
			}
			view.refuseTopics(false)
			if tc.backsOff {
				// Event 1's back-off ends now on the database's clock, which the outbox's scan reads
				// it due by (next_attempt_at), and the outbox is woken, so the scan publishes event 1
				// now rather than at the end of the back-off its refused sends earned.
				endEventWait(first, "end event 1's back-off")
				if tc.fallback {
					// The fallback row's wait, which the pass that held the copy back gave it, ends
					// too, so the fallback pass that follows the woken scan - after event 1 is
					// published - decides the row on this wake rather than once that wait has passed.
					if _, err := database.Pool.Exec(context.Background(), `
						update comment_fallback_copies set next_attempt_at = now() - interval '1 second'
						where comment_id = $1 and settled_at is null
					`, mention.ID); err != nil {
						t.Fatalf("end the mention's fallback row's wait: %v", err)
					}
				}
				wakeOutbox()
				if !tc.fallback {
					// The mention's send is still parked behind event 1, its second park's timer
					// pending on senderClock. Once event 1 is published the fake moves to that
					// timer's deadline: the lane tries again at once, finds event 1 published and
					// sends. A move before then would find event 1 still owed and park the send
					// again, as the move above did, on a timer nobody moves.
					testwait.Until(t, "event 1 published", func() (string, bool) {
						attempts, published := eventAttempts(t, database, first)
						return fmt.Sprintf("event 1 (id %d): %d attempts, published %t", first, attempts, published), published
					})
					senderClock.Set(senderClock.AwaitArmed(t, "the timer of the second park of the mention's send behind event 1", 1)[0])
					// The comment's own event and the receipt the mention's send writes as it settles
					// its attempt (comment.delivery) still wait on the outbox. The scan that read the
					// comment's event while event 1 backed off held it back behind event 1 (holdBack
					// in internal/dispatch/outbox), due when event 1 then was, at the end of event 1's
					// first back-off (retry.Delay, 1 s), which the update above did not move; the scan
					// the receipt's insert wakes holds the receipt back behind it until then too. The
					// receipt is written with the attempt's settle, so once that scan has held it back
					// (its next_attempt_at set) no scan holds the comment's event back behind a
					// mention still in flight, for the outbox's pending delay, and none writes its
					// wait over the end below: both waits end and the outbox is woken once more, so the
					// scan publishes both now, as the fallback row does the comment's event.
					testwait.Until(t, "the mention's receipt held back behind the comment's event", func() (string, bool) {
						var held bool
						if err := database.Pool.QueryRow(context.Background(), `
							select coalesce(bool_or(published_at is not null or next_attempt_at is not null), false)
							from events where issue_key = $1 and type = 'comment.delivery'
						`, issue.Key).Scan(&held); err != nil {
							t.Fatalf("read the mention's receipt: %v", err)
						}
						return fmt.Sprintf("held back or published: %t", held), held
					})
					if _, err := database.Pool.Exec(context.Background(), `
						update events set next_attempt_at = now() where issue_key = $1 and published_at is null
					`, issue.Key); err != nil {
						t.Fatalf("end the waits of the comment's event and the mention's receipt: %v", err)
					}
					wakeOutbox()
				}
			}
			if tc.fallback {
				// The woken scan held the comment's own event back again, for the outbox's pending
				// delay, before the pass after it published the copy. Once the row has settled - the
				// copy out behind event 1, the mention's attempt already failed - that wait ends too
				// and the outbox is woken once more, so the scan publishes the comment's event now.
				testwait.Until(t, "the mention's fallback row settled (its rows)", func() (string, bool) {
					rows := fallbackCopiesOf(t, database, mention.ID)
					settled := len(rows) > 0
					for _, row := range rows {
						settled = settled && row.settled
					}
					return fmt.Sprintf("%+v", rows), settled
				})
				endEventWait(comment, "end the comment's event's wait")
				wakeOutbox()
			}

			waitUntil(t, "every event of the issue published and the mention settled", func() bool {
				settled := true
				for _, attempt := range waitForCommentDeliveries(t, database, mention.ID, "the mention's attempts", func([]model.CommentDelivery) bool { return true }) {
					settled = settled && attempt.State != "pending"
				}
				if tc.fallback {
					for _, row := range fallbackCopiesOf(t, database, mention.ID) {
						settled = settled && row.settled
					}
				}
				return settled && unpublishedEvents(t, database, issue.Key) == 0
			})

			taken, own := view.order([]int64{first, comment}, map[string]int64{body: comment}, comment)
			t.Logf("s1 takes %v (want %v), the comment's copies on s1's own channels: %v (want one, %s)", taken, []int64{first, comment}, own, tc.channel)
			t.Logf("end %s", time.Now().UTC().Format(time.RFC3339Nano))
			if !slices.Equal(taken, []int64{first, comment}) {
				t.Errorf("s1 took the issue's events as %v, want %v: event 1 targets s1 through the topic family it follows, so the mention's copy comes after it", taken, []int64{first, comment})
			}
			if !slices.Equal(own, []string{tc.channel}) {
				t.Errorf("the comment reached s1 on its own channels as %v, want once, on %s", own, tc.channel)
			}
		})
	}
}

// awaitHeldCopy waits until the outbox holds the copy of commentID at destination as a
// comment_fallback_copies row. Its one bound is the test binary's deadline (waitUntil): a
// fallback pass a loaded machine runs late still ends the wait, and one that never holds the copy
// fails the test by name.
func awaitHeldCopy(t *testing.T, database *store.Store, commentID, destination string) {
	t.Helper()
	waitUntil(t, "the copy at "+destination+" held as a fallback row", func() bool {
		return slices.ContainsFunc(fallbackCopiesOf(t, database, commentID), func(row heldCopy) bool {
			return row.destination == destination
		})
	})
}

// awaitFallbackReleased waits until a fallback pass has decided the copy of commentID at
// destination, made due before the wait, to wait: its record released the row for the outbox's
// pending delay (2 s), next_attempt_at that short a time ahead on the database's clock, where a
// pass still deciding it holds it a claim (fallbackClaim, a minute) ahead and a row no pass has
// claimed since it was made due is behind. Thirty seconds lies between the two. A row a pass
// settled instead - published, or settled with nothing sent - fails the test at once. A try that
// finds the row not released reads its next_attempt_at, its attempt count and the database's
// clock beside them.
func awaitFallbackReleased(t *testing.T, database *store.Store, commentID, destination string) {
	t.Helper()
	testwait.Until(t, "a fallback pass to release the copy at "+destination+" to wait", func() (string, bool) {
		var settled, published, released bool
		var attempts int
		var next *time.Time
		var now time.Time
		if err := database.Pool.QueryRow(context.Background(), `
			select settled_at is not null, published, attempt_count,
				coalesce(next_attempt_at > now() and next_attempt_at < now() + interval '30 seconds', false),
				next_attempt_at, now()
			from comment_fallback_copies where comment_id = $1 and destination = $2
		`, commentID, destination).Scan(&settled, &published, &attempts, &released, &next, &now); err != nil {
			t.Fatalf("read the copy of %s at %s: %v", commentID, destination, err)
		}
		if settled {
			t.Fatalf("the copy of %s at %s was settled (published %t) while the event it must follow was still owed",
				commentID, destination, published)
		}
		due := "none"
		if next != nil {
			due = next.Format(time.RFC3339Nano)
		}
		return fmt.Sprintf("next attempt at %s after %d attempts, the database's clock at %s: released for the pending delay: %t",
			due, attempts, now.Format(time.RFC3339Nano), released), released
	})
}

// awaitHeldBehind waits until sender holds the send of commentID on a held lane behind the earlier
// event eventID, or until listener has taken a send, which a send that waits on nothing makes at
// once; the caller reads what listener took. A try that finds neither reads every held lane, the
// event it waits behind and the comments queued on it.
func awaitHeldBehind(t *testing.T, sender *mentionSender, listener *mentionListener, commentID string, eventID int64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the send of comment %s held behind event %d", commentID, eventID), func() (string, bool) {
		if sent := listener.sent(); len(sent) > 0 {
			return fmt.Sprintf("the listener took %v", sent), true
		}
		sender.mu.Lock()
		defer sender.mu.Unlock()
		lanes := make([]string, 0, len(sender.waits))
		for lane, wait := range sender.waits {
			comments := make([]string, 0, len(sender.lanes[lane]))
			for _, send := range sender.lanes[lane] {
				if send.comment.ID == commentID && wait.by.EventID == eventID {
					return fmt.Sprintf("held behind event %d", eventID), true
				}
				comments = append(comments, send.comment.ID)
			}
			lanes = append(lanes, fmt.Sprintf("%+v behind event %d holds %v", lane, wait.by.EventID, comments))
		}
		slices.Sort(lanes)
		return fmt.Sprintf("on no held lane behind event %d; the held lanes: %v", eventID, lanes), false
	})
}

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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type sessionView struct {
	mu      sync.Mutex
	issue   string
	refused string
	ownOnly bool
	copies  []sessionCopy
}

type sessionCopy struct {
	eventID int64
	body    string
	channel string
}

const mentionChannel = "mention"

func (v *sessionView) topicFamily() string {
	return "notifications.dispatch.issue." + v.issue + "."
}

// refuseTopics makes the stream refuse every publish to the issue's topic family, or capture it
func (v *sessionView) refuseTopics(refuse bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.refused = ""
	if refuse {
		v.refused = v.topicFamily()
	}
}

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

func eventAttempts(t *testing.T, database *store.Store, id int64) (attempts int, published bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select attempt_count, published_at is not null from events where id = $1
	`, id).Scan(&attempts, &published); err != nil {
		t.Fatalf("read event %d: %v", id, err)
	}
	return attempts, published
}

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

// TestAParkedLanesWaitKeepsItsSchedule holds the schedule a lane parks on after its head send
// waited for an earlier event of its comment's owner (mentionOrderRetry, which park reads by the
// send's parks), through its cap twice: 50 ms doubling to 1.6 s, then 2 s and 2 s. So a wrong base
// or cap at the mention sender fails it.
func TestAParkedLanesWaitKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	const ms = time.Millisecond
	want := []time.Duration{50 * ms, 100 * ms, 200 * ms, 400 * ms, 800 * ms, 1600 * ms, 2000 * ms, 2000 * ms}
	waits := make([]time.Duration, 0, len(want))
	for parks := 1; parks <= len(want); parks++ {
		waits = append(waits, mentionOrderRetry.Ceiling(parks))
	}
	if !slices.Equal(waits, want) {
		t.Errorf("a lane parked 1 to %d times waits %v, want %v", len(want), waits, want)
	}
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
		run  func(t *testing.T)
	}{
		{name: "the API's send of the mention, event 1's topic send backed off", run: orderOfTheAPISend},
		{name: "the outbox's fallback copy of the mention, event 1's topic send backed off", run: orderOfTheFallbackCopy},
		{name: "control: event 1's topic send published before the comment", run: orderOfThePublishedEvent},
	} {
		t.Run(tc.name, tc.run)
	}
}

func orderOfTheAPISend(t *testing.T) {
	rig := newOrderRig(t, orderStart{refused: true})
	rig.awaitFirstBackedOff(t)
	senderClock := fakeMentionClock()
	rig.served.mentions.mu.Lock()
	rig.served.mentions.clock = senderClock
	rig.served.mentions.mu.Unlock()
	mention, comment := rig.postMention(t)

	awaitHeldBehind(t, rig.served.mentions, rig.listener, mention, rig.first)
	if sent := rig.listener.sent(); len(sent) != 0 {
		t.Fatalf("the listener took %v while event 1 still backed off, want nothing: the mention's send "+
			"waits behind event 1, which targets s1 through the topic family it follows", sent)
	}
	parked := senderClock.AwaitArmed(t, "the timer of the first park of the mention's send behind event 1", 1)[0]
	senderClock.Set(parked)
	next := parked.Add(mentionOrderRetry.Ceiling(2))
	var retried []mentionListenerSend
	var armed []time.Time
	testwait.Until(t, "the retry of the mention's send while event 1 is owed to park it again, or the listener to take a send", func() (string, bool) {
		retried, armed = rig.listener.sent(), senderClock.Armed()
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

	rig.endFirstBackOff(t)
	rig.wakeOutbox(t)
	rig.awaitFirstPublished(t)
	senderClock.Set(senderClock.AwaitArmed(t, "the timer of the second park of the mention's send behind event 1", 1)[0])
	testwait.Until(t, "the mention's receipt held back behind the comment's event", func() (string, bool) {
		var held bool
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select coalesce(bool_or(published_at is not null or next_attempt_at is not null), false)
			from events where issue_key = $1 and type = 'comment.delivery'
		`, rig.issue).Scan(&held); err != nil {
			t.Fatalf("read the mention's receipt: %v", err)
		}
		return fmt.Sprintf("held back or published: %t", held), held
	})
	rig.endIssueWaits(t, "end the waits of the comment's event and the mention's receipt")
	rig.wakeOutbox(t)

	rig.checkOrder(t, mention, comment, mentionChannel)
}

func orderOfTheFallbackCopy(t *testing.T) {
	rig := newOrderRig(t, orderStart{route: "session:s1", refused: true})
	rig.awaitFirstBackedOff(t)
	_, release := rig.listener.stall("s1")
	testcleanup.Add(t, release)
	mention, comment := rig.postMention(t)

	waitUntil(t, "the mention's send held under a live claim", func() bool {
		return claimedPending(t, rig.database, mention, "session:s1")
	})
	ageAttempts(t, rig.database, mention)
	testwait.Until(t, "the outbox's first scan of the comment's event to hold it back", func() (string, bool) {
		var held bool
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select next_attempt_at is not null from events where id = $1
		`, comment).Scan(&held); err != nil {
			t.Fatalf("read the comment's event: %v", err)
		}
		return fmt.Sprintf("held back: %t", held), held
	})
	rig.endEventWait(t, comment, "end the hold of the comment's event")
	rig.wakeOutbox(t)
	awaitHeldCopy(t, rig.database, mention, contracts.LegacyAgentSubject("s1"))
	rig.listener.refuseSends("s1")
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update comment_deliveries set state = 'failed', error = 'no live session'
		where comment_id = $1 and state = 'pending'
	`, mention); err != nil {
		t.Fatalf("fail the mention's attempt: %v", err)
	}
	rig.makeFallbackDue(t, mention, "make the mention's fallback row due")
	release()
	rig.wakeOutbox(t)
	awaitFallbackReleased(t, rig.database, mention, contracts.LegacyAgentSubject("s1"))

	rig.endFirstBackOff(t)
	rig.makeFallbackDue(t, mention, "end the mention's fallback row's wait")
	rig.wakeOutbox(t)
	awaitFallbackCopies(t, rig.database, mention, []string{contracts.LegacyAgentSubject("s1")}, true)
	rig.endEventWait(t, comment, "end the comment's event's wait")
	rig.wakeOutbox(t)

	rig.checkOrder(t, mention, comment, contracts.LegacyAgentSubject("s1"))
}

func orderOfThePublishedEvent(t *testing.T) {
	rig := newOrderRig(t, orderStart{})
	rig.awaitFirstPublished(t)
	mention, comment := rig.postMention(t)

	rig.checkOrder(t, mention, comment, mentionChannel)
}

type orderRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	listener *mentionListener
	issue    string
	view     *sessionView
	first    int64
}

type orderStart struct {
	route   string
	refused bool
}

const orderMentionBody = "the comment that mentions s1"

func newOrderRig(t *testing.T, start orderStart) *orderRig {
	t.Helper()
	t.Logf("start %s", time.Now().UTC().Format(time.RFC3339Nano))
	clock := clocktest.Held()
	listener, state := newMentionListenerOn(t, clock.Now)
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clock, outboxPublishes: true,
	})
	issue := createInteractionIssue(t, handler, "TEST", "A mention after a backed-off event", "before")
	if start.route != "" {
		if patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
			"route": start.route,
		}, "alice"); patched.Code != http.StatusOK {
			t.Fatalf("set the route: status=%d body=%s", patched.Code, patched.Body.String())
		}
	}
	view := &sessionView{issue: issue.Key}
	state.mu.Lock()
	state.landed = view.mentionLanded
	state.mu.Unlock()
	runOutboxBeside(t, deps, view)
	waitUntil(t, "the issue's first events published", func() bool {
		return unpublishedEvents(t, database, issue.Key) == 0
	})

	view.refuseTopics(start.refused)
	firstComment := decodeMentionedComment(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "event 1, by a session", "actor": map[string]any{"kind": "session", "id": "s2"},
	}))
	return &orderRig{
		handler: handler, database: database, served: served, listener: state,
		issue: issue.Key, view: view, first: commentEventID(t, database, firstComment.ID),
	}
}

func (rig *orderRig) awaitFirstBackedOff(t *testing.T) {
	t.Helper()
	waitUntil(t, "event 1's topic send backed off", func() bool {
		attempts, _ := eventAttempts(t, rig.database, rig.first)
		return attempts > 0
	})
}

func (rig *orderRig) awaitFirstPublished(t *testing.T) {
	t.Helper()
	testwait.Until(t, "event 1 published", func() (string, bool) {
		attempts, published := eventAttempts(t, rig.database, rig.first)
		return fmt.Sprintf("event 1 (id %d): %d attempts, published %t", rig.first, attempts, published), published
	})
}

func (rig *orderRig) postMention(t *testing.T) (mention string, comment int64) {
	t.Helper()
	posted := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
		"body": orderMentionBody, "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	comment = commentEventID(t, rig.database, posted.ID)
	t.Logf("event 1 id=%d, the comment's event id=%d", rig.first, comment)
	return posted.ID, comment
}

func (rig *orderRig) wakeOutbox(t *testing.T) {
	t.Helper()
	notifyChannel(t, rig.database, EventsChannel, "")
}

func (rig *orderRig) endEventWait(t *testing.T, id int64, what string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update events set next_attempt_at = now() where id = $1 and published_at is null
	`, id); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (rig *orderRig) endFirstBackOff(t *testing.T) {
	t.Helper()
	rig.view.refuseTopics(false)
	rig.endEventWait(t, rig.first, "end event 1's back-off")
}

func (rig *orderRig) endIssueWaits(t *testing.T, what string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update events set next_attempt_at = now() where issue_key = $1 and published_at is null
	`, rig.issue); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (rig *orderRig) makeFallbackDue(t *testing.T, mention, what string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update comment_fallback_copies set next_attempt_at = now() - interval '1 second'
		where comment_id = $1 and settled_at is null
	`, mention); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (rig *orderRig) checkOrder(t *testing.T, mention string, comment int64, channel string) {
	t.Helper()
	waitForCommentDeliveries(t, rig.database, mention, "settled (none pending, at least one), with every event of the issue published", func(attempts []model.CommentDelivery) bool {
		return attemptsSettled(attempts) && unpublishedEvents(t, rig.database, rig.issue) == 0
	})

	taken, own := rig.view.order([]int64{rig.first, comment}, map[string]int64{orderMentionBody: comment}, comment)
	t.Logf("s1 takes %v (want %v), the comment's copies on s1's own channels: %v (want one, %s)", taken, []int64{rig.first, comment}, own, channel)
	t.Logf("end %s", time.Now().UTC().Format(time.RFC3339Nano))
	if !slices.Equal(taken, []int64{rig.first, comment}) {
		t.Errorf("s1 took the issue's events as %v, want %v: event 1 targets s1 through the topic family it follows, so the mention's copy comes after it", taken, []int64{rig.first, comment})
	}
	if !slices.Equal(own, []string{channel}) {
		t.Errorf("the comment reached s1 on its own channels as %v, want once, on %s", own, channel)
	}
}

func awaitHeldCopy(t *testing.T, database *store.Store, commentID, destination string) {
	t.Helper()
	waitUntil(t, "the copy at "+destination+" held as a fallback row", func() bool {
		return slices.ContainsFunc(fallbackCopiesOf(t, database, commentID), func(row heldCopy) bool {
			return row.destination == destination
		})
	})
}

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

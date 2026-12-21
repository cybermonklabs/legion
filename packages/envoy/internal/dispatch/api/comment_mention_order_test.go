package api

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// unmark deletes the mark and the event_recipients rows of event id, which leaves the event as a
// build before the static recipients wrote it: the outbox routes it by its lookups, against the
// routing as it stands when it reads it.
func unmark(t *testing.T, database *store.Store, id int64) {
	t.Helper()
	for _, statement := range []string{
		`delete from event_recipients_written where event_id = $1`,
		`delete from event_recipients where event_id = $1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement, id); err != nil {
			t.Fatalf("unmark event %d: %s: %v", id, statement, err)
		}
	}
}

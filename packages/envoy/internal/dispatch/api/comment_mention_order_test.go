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

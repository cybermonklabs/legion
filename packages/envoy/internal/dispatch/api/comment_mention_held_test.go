package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// scrape answers registry's /metrics body.
func scrape(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return response.Body.String()
}

// A mention's send that waits behind an earlier event shows, since nothing bounds the wait: the
// server's gauges count it and read how long the oldest has waited, naming no owner, since
// /metrics answers whoever reaches the port; and past the warn threshold - shortened here to a
// second - the sender logs one WARN naming the owner, the event it waits behind and that event's
// last publish error. Once the topic family is captured again the send lands, the gauges read
// none and no second WARN comes. The controls are the scrape before the comment and the one after
// the send landed. Each of the test's waits for the lane ends on what it waits for, bounded only by
// the test binary's deadline, never by the bound under test.
// If this test fails because it is brittle, delete it.
func TestAHeldMentionSendIsCountedAndReportedOnce(t *testing.T) {
	t.Parallel()
	logs, logger := serverLog()
	database := storetest.Open(t)
	registry := metrics.New()
	listener, state := newMentionListener(t)
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, envoyTimeout: 30 * time.Second, outboxPublishes: true, metrics: registry,
		store: database, logger: logger,
	})
	// A sender whose claim refresh cannot tick while the test runs, with the held gauges read off
	// it on a registry of its own (the server's read the sender it replaces).
	withMentionClaimRefresh(t, served, time.Hour)
	registry = metrics.New()
	served.registerHeldGauges(registry)
	// The sender's park timer: until the test steps the lane, each park's timer starts as the
	// sender starts it; from then each park hands its timer's run to the test instead.
	parked := make(chan func(), 4)
	var stepping atomic.Bool
	served.mentions.mu.Lock()
	served.mentions.heldWarnAfter = time.Second
	own := served.mentions.after
	served.mentions.after = func(delay time.Duration, f func()) {
		if stepping.Load() {
			parked <- f
			return
		}
		own(delay, f)
	}
	served.mentions.mu.Unlock()
	issue := createInteractionIssue(t, handler, "TEST", "A held mention", "before")
	view := &sessionView{issue: issue.Key}
	state.mu.Lock()
	state.landed = view.mentionLanded
	state.mu.Unlock()
	runOutboxBeside(t, deps, view)
	waitUntil(t, "the issue's first events published", func() bool {
		return unpublishedEvents(t, database, issue.Key) == 0
	})

	if body := scrape(t, registry); !strings.Contains(body, "envoy_dispatch_mention_sends_held 0\n") {
		t.Fatalf("the gauges read %q before any mention, want no held send", heldLines(body))
	}

	view.refuseTopics(true)
	firstComment := decodeMentionedComment(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "event 1, by a session", "actor": map[string]any{"kind": "session", "id": "s2"},
	}))
	first := commentEventID(t, database, firstComment.ID)
	waitUntil(t, "event 1's topic send backed off", func() bool {
		attempts, _ := eventAttempts(t, database, first)
		return attempts > 0
	})
	mention := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "the comment that mentions s1", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	const warning = `level=WARN msg="dispatch: a comment mention's send waits behind an earlier event of its owner"`
	waitUntil(t, "the held send counted and reported", func() bool {
		return strings.Contains(scrape(t, registry), "envoy_dispatch_mention_sends_held 1\n") &&
			strings.Contains(logs.String(), warning)
	})
	// Scraped while the lane is parked: the gauges leave out a held lane's head while a try of it
	// is in flight. From here each park hands its timer's run to the test, which runs it once it
	// has scraped.
	stepping.Store(true)
	unpark := nextPark(t, parked)
	body := scrape(t, registry)
	stepping.Store(false)
	unpark()
	t.Logf("gauges:\n%s", heldLines(body))
	if !strings.Contains(body, "envoy_dispatch_mention_send_held_oldest_seconds ") ||
		strings.Contains(body, "envoy_dispatch_mention_send_held_oldest_seconds 0\n") {
		t.Errorf("the gauges read %q, want the held send's age past zero seconds", heldLines(body))
	}
	if lines := heldLines(body); strings.Contains(lines, "{") || strings.Contains(lines, issue.Key) {
		t.Errorf("the gauges read %q, want no label and no owner's key: /metrics answers whoever reaches the port", lines)
	}
	logged := logs.String()
	if got := strings.Count(logged, warning); got != 1 {
		t.Errorf("%d WARN lines for the held send, want one", got)
	}
	for _, want := range []string{"owner=" + issue.Key, fmt.Sprintf("event_id=%d", first), "session=s1",
		"publish_error=", "notifications.dispatch.issue." + issue.Key + ".comment.created"} {
		if !strings.Contains(warningLine(logged, warning), want) {
			t.Errorf("the WARN line does not name %q: %s", want, warningLine(logged, warning))
		}
	}

	view.refuseTopics(false)
	waitUntil(t, "the held send landed", func() bool {
		attempts := waitForCommentDeliveries(t, database, mention.ID, "the mention's attempts", func([]model.CommentDelivery) bool { return true })
		return len(attempts) == 1 && attempts[0].State == "sent"
	})

	if body := scrape(t, registry); !strings.Contains(body, "envoy_dispatch_mention_sends_held 0\n") {
		t.Fatalf("the gauges read %q once the send landed, want no held send", heldLines(body))
	}
	if got := strings.Count(logs.String(), warning); got != 1 {
		t.Fatalf("%d WARN lines in all, want the one", got)
	}
}

// heldLines is the held gauges' lines of a /metrics body.
func heldLines(body string) string {
	var lines []string
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, "envoy_dispatch_mention_send") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// warningLine is the first line of logged holding marker, "" for none.
func warningLine(logged, marker string) string {
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, marker) {
			return line
		}
	}
	return ""
}

// nextPark waits for the sender's next park and answers its timer's run, which the test makes.
// A try takes milliseconds, and a park the sender started before the test held the timers waits
// at most its own delay; the wait's one bound is the test binary's deadline (testwait.Receive).
func nextPark(t *testing.T, parked <-chan func()) func() {
	t.Helper()
	return testwait.Receive(t, "the held send's next park", parked)
}

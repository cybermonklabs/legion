//go:build twobuild

// A row of the two-build suite (twobuild_harness_test.go holds its harness): what this build's
// outbox and answers view do with the events the previous release writes, which carry no mark of
// their static recipients.

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The sessions of the row: the writer of the thread's root, the session that opens the ask and so
// follows it, and the party the answer names.
const (
	staticWriter   = "twobuild-static-writer"
	staticFollower = "twobuild-static-follower"
	staticParty    = "twobuild-static-party"
)

// staticAnswersWait is how long the row waits, counted from the copies' arrival, for this build's
// answers view to list each item. This build holds the outbox, so its record of each publish
// (recordBatch) writes the rows of the previous release's unmarked event, and the view lists the
// item once that record commits, just after the copies arrive; the catch-up tick, which writes the
// rows of a publish no outbox of this build recorded, runs within recipientsCatchUpInterval of any
// moment. staticAnswersReadMargin covers that commit and the reads of the view.
const (
	staticAnswersReadMargin = 5 * time.Second
	staticAnswersWait       = recipientsCatchUpInterval + staticAnswersReadMargin
)

// staticCopy is a copy of the event, by its id as the envelope's source_event_id carries it, on
// the subject of session.
type staticCopy struct {
	event, session string
}

// staticRecipient is a static recipient of one of the row's events, and what a failure calls it.
type staticRecipient struct {
	what string
	staticCopy
}

// sessionCopies counts each copy the notification stream holds on a session's subject, by event
// and session, as an ordered consumer of every such subject reads them from the stream's first
// message.
type sessionCopies struct {
	mu     sync.Mutex
	counts map[staticCopy]int
}

func (c *sessionCopies) receive(msg *natsgo.Msg) {
	session, ok := subjectSession(msg.Subject)
	if !ok {
		return
	}
	var item contracts.Envelope
	if json.Unmarshal(msg.Data, &item) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[staticCopy{event: item.SourceEventID, session: session}]++
}

func (c *sessionCopies) count(key staticCopy) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[key]
}

// missing names each of recipients whose subject holds no copy of its event, "" where none.
func (c *sessionCopies) missing(recipients []staticRecipient) string {
	var lines []string
	for _, recipient := range recipients {
		if c.count(recipient.staticCopy) == 0 {
			lines = append(lines, fmt.Sprintf("event %s (%s) reached no copy on the subject of %s", recipient.event, recipient.what, recipient.session))
		}
	}
	return strings.Join(lines, "; ")
}

// subjectSession is the session whose subject subject is, in either form: the form of
// contracts.TopicForms that is contracts.AgentTopicPrefix followed by one token.
func subjectSession(subject string) (string, bool) {
	for _, form := range contracts.TopicForms(subject) {
		if session, ok := strings.CutPrefix(form, contracts.AgentTopicPrefix); ok && session != "" && !strings.ContainsAny(session, ".*>") {
			return session, true
		}
	}
	return "", false
}

// postedID is the id of what a write of p answered 201 for.
func postedID(t *testing.T, p *dispatchProcess, what, path string, body map[string]any, header http.Header) string {
	t.Helper()
	answer := p.send(t, http.MethodPost, path, jsonBody(t, body), header)
	var posted struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &posted); answer.status != http.StatusCreated || err != nil || posted.ID == "" {
		t.Fatalf("%s: %s (%v)", what, answer, err)
	}
	return posted.ID
}

// staticItem is an item the answers view of session lists.
type staticItem struct {
	session, kind, id, what string
}

// missingItems names each of items that this build's answers view does not list for its session,
// "" where it lists them all.
func missingItems(p *dispatchProcess, items []staticItem) string {
	var lines []string
	for _, item := range items {
		body, err := p.tryCall(http.MethodGet, "/api/v2/agents/"+item.session+"/answers", "", http.StatusOK)
		if err != nil {
			lines = append(lines, fmt.Sprintf("the answers of %s: %v", item.session, err))
			continue
		}
		var page struct {
			Items []struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			lines = append(lines, fmt.Sprintf("the answers of %s: %v: %s", item.session, err, body))
			continue
		}
		listed := false
		for _, answer := range page.Items {
			listed = listed || (answer.Kind == item.kind && answer.ID == item.id)
		}
		if !listed {
			lines = append(lines, fmt.Sprintf("the answers of %s do not list %s %s (%s)", item.session, item.kind, item.id, item.what))
		}
	}
	return strings.Join(lines, "; ")
}

// While this build holds the outbox, the previous release writes, through its own routes, a
// person's reply in a thread whose root a session wrote, and a person's answer to an ask a session
// opened, and so follows, that names another session as its party. The previous release marks
// neither event, so this build's outbox reads their recipients as it reads every event an older
// build wrote: each static recipient's subject holds exactly one copy of each event. The outbox's
// record of each publish writes the event's rows, so this build's answers view lists each item for
// its session within one tick of the catch-up pass and a read's margin of the copies' arrival.
// Where a column default or a trigger marked the previous release's events, this build's outbox
// would read no recipient for them, and the row names each event and recipient that got no copy.
func TestTheStaticRecipientsOfWhatThePreviousReleaseWritesGetOneCopy(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	// Both builds' processes serve at once, so both slots are reserved before the first start.
	dispatchSlots.reserve(t, 2)
	current := builds.startCurrent(t, nil)
	testwait.Until(t, "this build to take the outbox's publisher hold before the previous release starts", func() (string, bool) {
		publishing, err := storedTwoBuildPublishing(current)
		return fmt.Sprintf("publishing=%v error=%v", publishing, err), err == nil && publishing
	})
	previous := builds.startPrevious(t, nil)
	defer func() {
		if t.Failed() {
			t.Logf("%s output:\n%s\n%s output:\n%s",
				builds.previousName(), previous.Output.String(), builds.currentName(), current.Output.String())
		}
	}()
	conn := testnats.Connect(t, builds.nats)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the two builds' JetStream: %v", err)
	}
	copies := &sessionCopies{counts: map[staticCopy]int{}}
	subscription, err := js.Subscribe(contracts.AgentTopicPrefix+">", copies.receive, natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the session subjects of the two builds' stream: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })

	project := uniqueProjectKey(t, "TWS")
	previous.createProject(t, project, "Static recipients across a release")
	issue, _ := previous.createIssueIn(t, project, "What the previous release writes", "Each static recipient gets one copy.")
	comments := "/api/v1/issues/" + issue + "/comments"
	root := postedID(t, previous, "the writer's comment on the previous release", comments, map[string]any{
		"body": "The pool needs a resize.", "actor": map[string]string{"kind": "session", "id": staticWriter},
	}, agentBearer())
	reply := postedID(t, previous, "the person's reply on the previous release", comments, map[string]any{
		"body": "Resize it after the release.", "reply_to": root,
	}, asUser(dispatchTestLogin))
	ask := postedID(t, previous, "the follower's ask on the previous release", "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Should the pool keep its drafts for a week?",
		"options": []map[string]string{
			{"label": "Keep them", "description": "A week."}, {"label": "Drop them", "description": "At once."},
		},
		"actor": map[string]string{"kind": "session", "id": staticFollower},
	}, agentBearer())
	if answer := previous.send(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer", jsonBody(t, map[string]any{
		"selected": []string{"Keep them"}, "text": "Keep them. [@Party](dispatch://agent/" + staticParty + ") takes it from here.",
		"expected_edited_at": nil,
	}), asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("the person's answer on the previous release: %s", answer)
	}
	eventOf := func(eventType, id string) string {
		t.Helper()
		var event string
		if err := builds.database.Pool.QueryRow(t.Context(), `
			select id::text from events where type = $1 and payload->>'id' = $2
		`, eventType, id).Scan(&event); err != nil {
			t.Fatalf("read the %s event of %s: %v", eventType, id, err)
		}
		return event
	}
	replyEvent, answerEvent := eventOf("comment.created", reply), eventOf("ask.answered", ask)

	recipients := []staticRecipient{
		{"the person's reply in the thread " + staticWriter + " wrote", staticCopy{replyEvent, staticWriter}},
		{"the person's answer to the ask " + staticFollower + " follows", staticCopy{answerEvent, staticFollower}},
		{"the person's answer, which names " + staticParty, staticCopy{answerEvent, staticParty}},
	}
	copiesBy := time.Now().Add(intentRelayWait)
	if missing := testwait.Until(t, "each static recipient's copy of each event", func() (string, bool) {
		missing := copies.missing(recipients)
		return missing, missing == "" || !time.Now().Before(copiesBy)
	}); missing != "" {
		t.Fatalf("within %v of the writes, %s", intentRelayWait, missing)
	}
	arrived := time.Now()

	items := []staticItem{
		{staticWriter, "comment", reply, "the person's reply in its thread"},
		{staticFollower, "answer", ask, "the answer to the ask it follows"},
		{staticParty, "answer", ask, "the answer that names it"},
	}
	itemsBy := arrived.Add(staticAnswersWait)
	if missing := testwait.Until(t, "this build's answers view to list each item", func() (string, bool) {
		missing := missingItems(current, items)
		return missing, missing == "" || !time.Now().Before(itemsBy)
	}); missing != "" {
		t.Fatalf("within %v of the copies, %s", staticAnswersWait, missing)
	}

	testwait.Span(t, 3*intentSweep, "No test state can show that no second copy follows: a second publish of "+
		"either build's outbox would show only as one more message on the stream, which nothing later in the row "+
		"waits for. The span gives this build's outbox, which holds the hold, several passes over both events.")
	for _, recipient := range recipients {
		if count := copies.count(recipient.staticCopy); count != 1 {
			t.Errorf("event %s (%s) reached the subject of %s %d times, want once", recipient.event, recipient.what, recipient.session, count)
		}
	}
}

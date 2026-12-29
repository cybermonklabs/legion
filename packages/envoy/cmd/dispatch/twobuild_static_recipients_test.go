//go:build twobuild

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
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	staticWriter   = "twobuild-static-writer"
	staticFollower = "twobuild-static-follower"
	staticParty    = "twobuild-static-party"
)

// staticCopyWait is how long the outbox of either build has to send each copy.
const staticCopyWait = 120 * time.Second

// Copies can arrive before recordBatch commits their recipient rows. The wait
// also allows one catch-up interval for publishes no outbox of this build recorded;
// the margin covers the commit and answers-view reads.
const (
	staticAnswersReadMargin = 5 * time.Second
	staticAnswersWait       = recipientsCatchUpInterval + staticAnswersReadMargin
)

type staticCopy struct {
	event, session string
}

type staticRecipient struct {
	what string
	staticCopy
}

type sessionCopies struct {
	mu     sync.Mutex
	counts map[staticCopy]int
}

func (c *sessionCopies) receive(msg *natsgo.Msg) {
	session, ok := subjectnames.SessionOfSubject(msg.Subject)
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

func (c *sessionCopies) missing(recipients []staticRecipient) string {
	var lines []string
	for _, recipient := range recipients {
		if c.count(recipient.staticCopy) == 0 {
			lines = append(lines, fmt.Sprintf("event %s (%s) reached no copy on the subject of %s", recipient.event, recipient.what, recipient.session))
		}
	}
	return strings.Join(lines, "; ")
}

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

type staticItem struct {
	session, kind, id, what string
}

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

func writeStaticItems(t *testing.T, builds *twoBuilds, writer *dispatchProcess, project, build string) (recipients []staticRecipient, items []staticItem) {
	t.Helper()
	issue, _ := writer.createIssueIn(t, project, "What "+build+" writes", "Each static recipient gets one copy.")
	comments := "/api/v1/issues/" + issue + "/comments"
	root := postedID(t, writer, "the writer's comment on "+build, comments, map[string]any{
		"body": "The pool needs a resize.", "actor": map[string]string{"kind": "session", "id": staticWriter},
	}, agentBearer())
	reply := postedID(t, writer, "the person's reply on "+build, comments, map[string]any{
		"body": "Resize it after the release.", "reply_to": root,
	}, asUser(dispatchTestLogin))
	ask := postedID(t, writer, "the follower's ask on "+build, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": "Should the pool keep its drafts for a week?",
		"options": []map[string]string{
			{"label": "Keep them", "description": "A week."}, {"label": "Drop them", "description": "At once."},
		},
		"actor": map[string]string{"kind": "session", "id": staticFollower},
	}, agentBearer())
	if answer := writer.send(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer", jsonBody(t, map[string]any{
		"selected": []string{"Keep them"}, "text": "Keep them. [@Party](dispatch://agent/" + staticParty + ") takes it from here.",
		"expected_edited_at": nil,
	}), asUser(dispatchTestLogin)); answer.status != http.StatusOK {
		t.Fatalf("the person's answer on %s: %s", build, answer)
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
	recipients = []staticRecipient{
		{"the person's reply on " + build + " in the thread " + staticWriter + " wrote", staticCopy{replyEvent, staticWriter}},
		{"the person's answer on " + build + " to the ask " + staticFollower + " follows", staticCopy{answerEvent, staticFollower}},
		{"the person's answer on " + build + ", which names " + staticParty, staticCopy{answerEvent, staticParty}},
	}
	items = []staticItem{
		{staticWriter, "comment", reply, "the person's reply on " + build + " in its thread"},
		{staticFollower, "answer", ask, "the answer on " + build + " to the ask it follows"},
		{staticParty, "answer", ask, "the answer on " + build + " that names it"},
	}
	return recipients, items
}

// Both builds serve one database through a roll, and this build's outbox sends what either writes.
// A column default or trigger marking the previous release's events would leave
// this build's outbox with no recipients for them, and the previous release lists only what
// published_destinations names.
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
	recipients, items := writeStaticItems(t, builds, previous, project, "the previous release")
	ours, oursListed := writeStaticItems(t, builds, current, project, "this build")
	recipients, items = append(recipients, ours...), append(items, oursListed...)
	copiesBy := time.Now().Add(staticCopyWait)
	if missing := testwait.Until(t, "each static recipient's copy of each event", func() (string, bool) {
		missing := copies.missing(recipients)
		return missing, missing == "" || !time.Now().Before(copiesBy)
	}); missing != "" {
		t.Fatalf("within %v of the writes, %s", staticCopyWait, missing)
	}
	arrived := time.Now()

	itemsBy := arrived.Add(staticAnswersWait)
	for _, reader := range []struct {
		name    string
		process *dispatchProcess
	}{{"this build", current}, {"the previous release", previous}} {
		if missing := testwait.Until(t, "the answers view of "+reader.name+" to list each item", func() (string, bool) {
			missing := missingItems(reader.process, items)
			return missing, missing == "" || !time.Now().Before(itemsBy)
		}); missing != "" {
			t.Errorf("within %v of the copies, on %s, %s", staticAnswersWait, reader.name, missing)
		}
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

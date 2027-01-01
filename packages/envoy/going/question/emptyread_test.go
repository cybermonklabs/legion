package question

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const inboxRead = "GET /api/v2/me/inbox"

type inboxReads struct{ catalogue goingapi.Catalogue }

func (r *inboxReads) Catalogue() goingapi.Catalogue { return r.catalogue }

func (r *inboxReads) Groups(covered string) map[string]string {
	return map[string]string{NoRead: covered, "me": "What waits on the person who asks."}
}

func (r *inboxReads) Choose(_ context.Context, _ ReadSource, group agentloop.Decision, _ string, left []string) (string, error) {
	if group.Choice != "me" || slices.Contains(left, inboxRead) {
		return "", nil
	}
	return inboxRead, nil
}

func (r *inboxReads) Fill(context.Context, ReadSource, string, bool) ([]goingapi.Call, string, []string, error) {
	return []goingapi.Call{{Path: "/api/v2/me/inbox"}}, "", nil, nil
}

// TestAReadThatAnswersWithAnEmptyListIsGivenAsAnAnswerAndAFailedOneIsNot: a catalogue read that
// answers with no record is given to the writer in the form of every read that answered, with the
// rest of what it answered, such as its counts, and not as a read that did not answer. A read that
// fails is given as one that did not answer, and never as one that answered.
func TestAReadThatAnswersWithAnEmptyListIsGivenAsAnAnswerAndAFailedOneIsNot(t *testing.T) {
	catalogue, err := goingapi.New([]goingapi.Operation{{Name: inboxRead, Method: "GET", Pattern: "/api/v2/me/inbox", Group: "me",
		Description: "Reads your whole Inbox in one read."}}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	label := readLabel(catalogue, catalogue.Operations()[0], "/api/v2/me/inbox", "")
	for _, c := range []struct {
		name   string
		status int
		body   string
		failed bool
	}{
		{name: "an empty Inbox", status: http.StatusOK,
			body: `{"items":[],"counts":{"asks_waiting":0,"threads_unread":0,"plans_waiting":0,"needs_you":0,"by_type":{}},"total":0}`},
		{name: "an Inbox that could not be read", status: http.StatusInternalServerError, body: `{"code":"INTERNAL"}`, failed: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := ferryRun("Nothing in your Inbox needs an answer from you.")
			run.picks = map[string]string{pickReadGroup: "me"}
			run.reads["/api/v2/me/inbox"] = c.body
			run.statuses = map[string]int{"/api/v2/me/inbox": c.status}
			reads := &inboxReads{catalogue: catalogue}
			if _, err := Answer(t.Context(), run, Request{Words: "What in my inbox needs an answer from me first?", Now: time.Date(2027, 1, 1, 13, 0, 0, 0, time.UTC), Reads: reads, Level: levelStandard}); err != nil {
				t.Fatal(err)
			}
			facts := factsOf(run)
			if !slices.Contains(slices.Collect(maps.Values(run.steps)), "/api/v2/me/inbox") {
				t.Fatalf("the answer never read the Inbox, so this test shows nothing: %q", stepsShown(run))
			}
			answered := strings.Contains(facts, answeredRead(label))
			unread := strings.Contains(facts, fmt.Sprintf("%q, because", label))
			if answered == c.failed || unread != c.failed {
				t.Errorf("the writer was given the read %q as one that answered %t and as one that did not %t, want answered %t:\n%s", label, answered, unread, !c.failed, facts)
			}
			if !c.failed && !strings.Contains(facts, "needs_you: 0") {
				t.Errorf("the writer was not given the counts the empty read answered:\n%s", facts)
			}
		})
	}
}

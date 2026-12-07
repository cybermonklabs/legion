package api

//ci:reads packages/contracts/fixtures/approval-readers/* TestTheApprovalReaderFixturesAreThisBuildsAnswers compares each fixture with this build's answers, and -update writes them

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// approvalReaderFixtures holds, from this package's directory, the answers of this build's real
// routes about a document's review, its approval and the artifact.approved payload, which the
// replay tests of the approval reader inventory (packages/contracts/src/approval-readers.test.ts)
// read; packages/contracts/README.md, "Approval reader fixtures", names each replay and the files
// it reads. TestTheApprovalReaderFixturesAreThisBuildsAnswers writes them under -update
// (updateFixtures) and otherwise requires each to be this build's answer.
var approvalReaderFixtures = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "approval-readers")

// The values two runs of the same writes answer apart, which the fixtures hold normalized:
// every UUID, every RFC 3339 time, and the event ids and sequences (a number of an "id",
// "opened_event_id" or "seq" member).
var (
	readerUUIDPattern    = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	readerTimePattern    = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})`)
	readerCounterPattern = regexp.MustCompile(`"(id|opened_event_id|seq)":(\d+)`)
)

// readerNumbering is the numbering the number of a counter member is ranked in. An event's "id"
// and an ask's "opened_event_id", the id of the event that opened the ask, are one numbering, the
// event ids, so one event's id is replaced by one placeholder whichever member names it; "seq",
// an event's and an approval's sequence, is the other.
func readerNumbering(member []byte) string {
	if string(member) == "seq" {
		return "seq"
	}
	return "id"
}

// readerNormalizer replaces those values across one capture, the same value with the same
// placeholder in every answer of it: the n-th UUID to first appear with
// 00000000-0000-4000-8000-<n, 12 digits>, the n-th earliest instant with 2000-01-01T00:00:00Z plus
// n seconds, the n-th smallest event id, of an "id" or an "opened_event_id" alike, with n, and
// separately the n-th smallest sequence with n. So a placeholder is still a value of its kind that
// every reader parses, two answers that named one value still name one, and times, event ids and
// sequences keep their order.
type readerNormalizer struct {
	ids      map[string]string
	times    map[string]string
	counters map[string]map[string]string
}

// newReaderNormalizer reads answers, in the order the capture wrote them, for the values the
// normalizer replaces.
func newReaderNormalizer(t *testing.T, answers [][]byte) readerNormalizer {
	t.Helper()
	normalizer := readerNormalizer{ids: map[string]string{}, times: map[string]string{}, counters: map[string]map[string]string{}}
	instants := map[string]int64{}
	counted := map[string]map[int64]bool{}
	for _, answer := range answers {
		for _, id := range readerUUIDPattern.FindAll(answer, -1) {
			if _, seen := normalizer.ids[string(id)]; !seen {
				normalizer.ids[string(id)] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(normalizer.ids)+1)
			}
		}
		for _, text := range readerTimePattern.FindAll(answer, -1) {
			at, err := time.Parse(time.RFC3339Nano, string(text))
			if err != nil {
				t.Fatalf("read the time %q of an answer: %v", text, err)
			}
			instants[string(text)] = at.UnixNano()
		}
		for _, match := range readerCounterPattern.FindAllSubmatch(answer, -1) {
			value, err := strconv.ParseInt(string(match[2]), 10, 64)
			if err != nil {
				t.Fatalf("read the %s %q of an answer: %v", match[1], match[2], err)
			}
			numbering := readerNumbering(match[1])
			if counted[numbering] == nil {
				counted[numbering] = map[int64]bool{}
			}
			counted[numbering][value] = true
		}
	}
	ranks := map[int64]int{}
	for _, instant := range instants {
		ranks[instant] = 0
	}
	ordered := slices.Sorted(maps.Keys(ranks))
	for rank, instant := range ordered {
		ranks[instant] = rank + 1
	}
	base := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	for text, instant := range instants {
		normalizer.times[text] = base.Add(time.Duration(ranks[instant]) * time.Second).Format(time.RFC3339Nano)
	}
	for name, values := range counted {
		normalizer.counters[name] = map[string]string{}
		for rank, value := range slices.Sorted(maps.Keys(values)) {
			normalizer.counters[name][strconv.FormatInt(value, 10)] = strconv.Itoa(rank + 1)
		}
	}
	return normalizer
}

// apply is answer with each value the normalizer replaces replaced, every other byte as the route
// wrote it.
func (n readerNormalizer) apply(answer []byte) []byte {
	answer = readerUUIDPattern.ReplaceAllFunc(answer, func(id []byte) []byte { return []byte(n.ids[string(id)]) })
	answer = readerTimePattern.ReplaceAllFunc(answer, func(text []byte) []byte { return []byte(n.times[string(text)]) })
	return readerCounterPattern.ReplaceAllFunc(answer, func(match []byte) []byte {
		parts := readerCounterPattern.FindSubmatch(match)
		return []byte(`"` + string(parts[1]) + `":` + n.counters[readerNumbering(parts[1])][string(parts[2])])
	})
}

// readerAnswer is one answer a fixture holds: the scenario it is filed under and the route's body.
type readerAnswer struct {
	scenario string
	body     []byte
}

// readerFixture is one fixture file: the answers of one route, or of one kind of write, by
// scenario, in the order the capture took them.
type readerFixture struct {
	name    string
	answers []readerAnswer
}

// readerCapture is the answers of one capture, by fixture, in the order the files are written.
type readerCapture struct {
	t        *testing.T
	fixtures []*readerFixture
}

// take files response's body under scenario in the fixture name, failing t unless the route
// answered want.
func (c *readerCapture) take(name, scenario string, response *httptest.ResponseRecorder, want int) {
	c.t.Helper()
	if response.Code != want {
		c.t.Fatalf("%s %s: status=%d body=%s, want %d", name, scenario, response.Code, response.Body.String(), want)
	}
	c.keep(name, scenario, response.Body.Bytes())
}

// keep files body, bytes a route wrote, under scenario in the fixture name.
func (c *readerCapture) keep(name, scenario string, body []byte) {
	var fixture *readerFixture
	for _, held := range c.fixtures {
		if held.name == name {
			fixture = held
		}
	}
	if fixture == nil {
		fixture = &readerFixture{name: name}
		c.fixtures = append(c.fixtures, fixture)
	}
	fixture.answers = append(fixture.answers, readerAnswer{scenario: scenario, body: bytes.TrimSpace(append([]byte(nil), body...))})
}

// documents is each fixture as the file holds it: one JSON object of the normalized answers by
// scenario, indented, ending in one line feed.
func (c *readerCapture) documents() map[string][]byte {
	c.t.Helper()
	var answers [][]byte
	for _, fixture := range c.fixtures {
		for _, answer := range fixture.answers {
			answers = append(answers, answer.body)
		}
	}
	normalizer := newReaderNormalizer(c.t, answers)
	documents := map[string][]byte{}
	for _, fixture := range c.fixtures {
		var assembled bytes.Buffer
		assembled.WriteByte('{')
		for index, answer := range fixture.answers {
			if index > 0 {
				assembled.WriteByte(',')
			}
			key, err := json.Marshal(answer.scenario)
			if err != nil {
				c.t.Fatalf("encode the scenario %q: %v", answer.scenario, err)
			}
			assembled.Write(key)
			assembled.WriteByte(':')
			assembled.Write(normalizer.apply(answer.body))
		}
		assembled.WriteByte('}')
		var indented bytes.Buffer
		if err := json.Indent(&indented, assembled.Bytes(), "", "  "); err != nil {
			c.t.Fatalf("indent %s: %v\n%s", fixture.name, err, assembled.Bytes())
		}
		indented.WriteByte('\n')
		documents[fixture.name] = indented.Bytes()
	}
	return documents
}

// readerEvent is one event of the issue's event log as the capture picks it out: its type, the
// document and the version it names, and its bytes as the route wrote them.
type readerEvent struct {
	eventType, artifactID string
	version               int
	raw                   json.RawMessage
}

// readerEvents is the issue's event log, oldest first, each event with its bytes.
func readerEvents(t *testing.T, handler http.Handler, issueKey string) []readerEvent {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("read the events of %s: status=%d body=%s", issueKey, listed.Code, listed.Body.String())
	}
	raws := decodeBody[[]json.RawMessage](t, listed)
	events := make([]readerEvent, 0, len(raws))
	for _, raw := range raws {
		var event struct {
			Type    string                     `json:"type"`
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode the event %s: %v", raw, err)
		}
		read := readerEvent{eventType: event.Type, raw: raw}
		// A review and a version name their document by artifact_id, artifact.created by the
		// document it carries; a review names its version as a number, a version event as the
		// version's own object. Another event's members are read as naming neither.
		var artifact struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(event.Payload["artifact_id"], &read.artifactID) != nil || read.artifactID == "" {
			if json.Unmarshal(event.Payload["artifact"], &artifact) == nil {
				read.artifactID = artifact.ID
			}
		}
		var version struct {
			Number int `json:"number"`
		}
		if json.Unmarshal(event.Payload["version"], &read.version) != nil && json.Unmarshal(event.Payload["version"], &version) == nil {
			read.version = version.Number
		}
		events = append(events, read)
	}
	return events
}

// onlyEvent is the bytes of the one event of events of eventType that names artifactID at version.
func onlyEvent(t *testing.T, events []readerEvent, eventType, artifactID string, version int) json.RawMessage {
	t.Helper()
	var found []json.RawMessage
	for _, event := range events {
		if event.eventType == eventType && event.artifactID == artifactID && event.version == version {
			found = append(found, event.raw)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the event log holds %d %s events of %s at version %d, want one: %s", len(found), eventType, artifactID, version, found)
	}
	return found[0]
}

// approvalStateAndKind is the approval state GET /api/v1/artifacts/{id} answers, and after a slash
// the kind of the review it stands on, empty where none does.
func approvalStateAndKind(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	artifact := decodeBody[model.Artifact](t, treesRequest(t, handler, "/api/v1/artifacts/"+artifactID, false))
	if artifact.Approval == nil {
		t.Fatalf("GET /api/v1/artifacts/%s answers no approval", artifactID)
	}
	return artifact.Approval.State + "/" + artifact.Approval.Kind
}

// The replay tests of the approval reader inventory read what this build's real routes answer
// about a document's review, its approval and its artifact.approved payload, never a hand-written
// body. This test writes those answers into packages/contracts/fixtures/approval-readers under
// -update, and otherwise holds each fixture to this build's answer, so a change of any of the
// three shapes fails it until the fixtures are captured again and each replay that reads them is
// run on the new answers.
//
// One issue holds a document in each approval state a reader is given: the spec, which alice
// approves (a person's own review, through POST /api/v1/artifacts/{id}/reviews); notes, which
// alice approves through the version-guarded route, which the agent then edits (stale) and edits
// back to the approved text, so Dispatch carries her approval to version 3 with the restore's
// reason (a carried review, the old reason prefix and all); a plan, which a plan review approves at
// version 1 through /api/v1 and, once a second version is uploaded, at version 2 through /api/v2;
// a document alice asks changes of through /api/v2; one whose approval the agent requests
// (awaiting); and one nobody reviewed (draft). Each document is read through GET
// /api/v1/artifacts/{id} as every client but the dashboard asks (no header, no query: the read
// the daemon's HTTPClient.Approval makes), as the dashboard asks (Dispatch-Trees: 1), and through
// GET /api/v2/artifacts/{id}; each reviewed document's reviews through GET
// /api/v1/artifacts/{id}/reviews, with and without the trees, and through /api/v2's page; every
// review route's 201 and both answers of the approval request route (the 201 that opens a request,
// and the 200 on a document whose approval stands, which carries that approval); and, out of the
// issue's event log as the daemon's catch-up reads it, the artifact.approved of the spec, of the
// carried notes and of the plan's version 1, the artifact.changes_requested, the carried version's
// artifact.version and the draft's artifact.created.
func TestTheApprovalReaderFixturesAreThisBuildsAnswers(t *testing.T) {
	t.Parallel()
	handler := approvalCarryHandler(t)
	capture := &readerCapture{t: t}
	issue := createInteractionIssue(t, handler, "READER", "The approval readers' answers", "A spec")
	owner := "/api/v1/issues/" + issue.Key
	spec := issue.PrimaryArtifactID
	reads := func(scenario, artifactID string) {
		t.Helper()
		capture.take("v1-artifact.json", scenario, treesRequest(t, handler, "/api/v1/artifacts/"+artifactID, false), http.StatusOK)
		capture.take("v1-artifact-trees.json", scenario, treesRequest(t, handler, "/api/v1/artifacts/"+artifactID, true), http.StatusOK)
		capture.take("v2-artifact.json", scenario, treesRequest(t, handler, "/api/v2/artifacts/"+artifactID, false), http.StatusOK)
	}
	reviews := func(scenario, artifactID string) {
		t.Helper()
		capture.take("v1-reviews.json", scenario, treesRequest(t, handler, "/api/v1/artifacts/"+artifactID+"/reviews", false), http.StatusOK)
		capture.take("v1-reviews-trees.json", scenario, treesRequest(t, handler, "/api/v1/artifacts/"+artifactID+"/reviews", true), http.StatusOK)
		capture.take("v2-reviews.json", scenario, treesRequest(t, handler, "/api/v2/artifacts/"+artifactID+"/reviews", false), http.StatusOK)
	}
	wantState := func(scenario, artifactID, want string) {
		t.Helper()
		if got := approvalStateAndKind(t, handler, artifactID); got != want {
			t.Fatalf("the %s document reads %s, want %s", scenario, got, want)
		}
	}

	capture.take("write-answers.json", "v1_reviews", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, "alice"), http.StatusCreated)
	wantState("own", spec, "approved/person")
	capture.take("write-answers.json", "v1_approval_requests_standing", sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{"actor": sessionActor()}), http.StatusOK)
	wantState("own", spec, "approved/person")

	notes := uploadDocument(t, handler, owner, "notes.md", restoreSpec).Artifact.ID
	capture.take("write-answers.json", "v1_version_reviews", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+notes+"/versions/1/reviews", map[string]any{"state": "approved"}, "alice"), http.StatusCreated)
	agentEdit(t, handler, notes, 2, replaceOp("behind a flag.", "behind a flag and a canary."))
	wantState("stale", notes, "stale/person")
	reads("stale", notes)
	agentEdit(t, handler, notes, 3, replaceOp("behind a flag and a canary.", "behind a flag."))
	requireReviewCarriedWith(t, handler, notes, 3, 1, restoreSentence(1), nil)

	plan := uploadDocument(t, handler, owner, "plan.md", "# Plan\n\nOne.\n").Artifact.ID
	capture.take("write-answers.json", "v1_plan_reviews", sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+plan+"/plan-reviews", map[string]any{"actor": sessionActor(), "version": 1}), http.StatusCreated)
	uploadDocument(t, handler, owner, "plan.md", "# Plan\n\nTwo.\n")
	capture.take("write-answers.json", "v2_plan_reviews", dispatchRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+plan+"/plan-reviews", map[string]any{"version": 2}, "alice"), http.StatusCreated)
	wantState("plan_review", plan, "approved/plan_review")

	changes := uploadDocument(t, handler, owner, "changes.md", "# Changes\n\nThe rollback is left open.\n").Artifact.ID
	capture.take("write-answers.json", "v2_reviews", dispatchRequest(t, handler, http.MethodPost,
		"/api/v2/artifacts/"+changes+"/reviews", map[string]any{"state": "changes_requested", "reason": "Name the rollback path.", "version": 1}, "alice"), http.StatusCreated)
	wantState("changes_requested", changes, "changes_requested/person")

	awaiting := uploadDocument(t, handler, owner, "awaiting.md", "# Awaiting\n\nAsk the person.\n").Artifact.ID
	capture.take("write-answers.json", "v1_approval_requests_open", sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+awaiting+"/approval-requests", map[string]any{"actor": sessionActor()}), http.StatusCreated)
	wantState("awaiting", awaiting, "awaiting/")
	draft := uploadDocument(t, handler, owner, "draft.md", "# Draft\n\nNobody reviewed it.\n").Artifact.ID
	wantState("draft", draft, "draft/")

	wantState("carried", notes, "approved/person")
	for _, document := range []struct{ scenario, id string }{
		{"own", spec}, {"carried", notes}, {"plan_review", plan}, {"changes_requested", changes},
		{"awaiting", awaiting}, {"draft", draft},
	} {
		reads(document.scenario, document.id)
	}
	for _, document := range []struct{ scenario, id string }{
		{"own", spec}, {"carried", notes}, {"plan_review", plan}, {"changes_requested", changes},
	} {
		reviews(document.scenario, document.id)
	}

	events := readerEvents(t, handler, issue.Key)
	for _, event := range []struct {
		scenario, eventType, artifactID string
		version                         int
	}{
		{"own_approved", "artifact.approved", spec, 1},
		{"carried_approved", "artifact.approved", notes, 3},
		{"plan_review_approved", "artifact.approved", plan, 1},
		{"changes_requested", "artifact.changes_requested", changes, 1},
		{"carried_version", "artifact.version", notes, 3},
		{"draft_created", "artifact.created", draft, 0},
	} {
		capture.keep("events.json", event.scenario, onlyEvent(t, events, event.eventType, event.artifactID, event.version))
	}

	documents := capture.documents()
	if *updateFixtures {
		if err := os.MkdirAll(approvalReaderFixtures, 0o755); err != nil {
			t.Fatalf("make %s: %v", approvalReaderFixtures, err)
		}
	}
	for _, fixture := range capture.fixtures {
		path := filepath.Join(approvalReaderFixtures, fixture.name)
		if *updateFixtures {
			if err := os.WriteFile(path, documents[fixture.name], 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			t.Logf("wrote %s", path)
			continue
		}
		held, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s, which -update writes: %v", path, err)
		}
		if !bytes.Equal(held, documents[fixture.name]) {
			t.Errorf("%s is not what this build answers. Capture it again with -update, then run each replay that "+
				"packages/contracts/README.md names under \"Approval reader fixtures\".\nfixture:\n%s\nanswer:\n%s", path, held, documents[fixture.name])
		}
	}
}

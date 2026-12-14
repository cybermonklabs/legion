package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prclose"
	"github.com/sjawhar/envoy/internal/dispatch/specsource"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

// The fixture's owners are the ones the captures' redaction names (testdata/event-log-capture.sh):
// the project ACME and its issues, numbered from 1 in each event.
const (
	eventsProject     = "ACME"
	eventsIssue       = "ACME-1"
	eventsSecondIssue = "ACME-2"
)

// eventsBatch is how many events of one type the bound test appends to measure what one adds.
const eventsBatch = 1000

// eventsPageBytes is the size of one page: PostgreSQL extends a heap, a TOAST table and an index a
// page of 8,192 bytes at a time, so the growth over a batch holds the pages the batch started and
// did not fill (eventsAllowancePages).
const eventsPageBytes = 8192

// eventsSampleDivisor is what the production-shaped sequence divides each type's sampled count by:
// a fifth of the 2% sample, about 7,100 events.
const eventsSampleDivisor = 5

// eventsFixtureTime is the time each payload the fixture builds names, so the payloads are the
// same bytes on every run.
var eventsFixtureTime = time.Date(2026, time.December, 2, 12, 0, 0, 0, time.UTC)

var (
	// eventsPerson is alice, the person the test server's header identity names.
	eventsPerson = model.Actor{Kind: "user", ID: "alice"}
	// eventsSession is the session sessionActor names.
	eventsSession = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
)

// Source locations identify the inventory; they do not prove execution of a writer.
var eventTypeWriters = map[string]string{
	"access_group.changed":                      "access/store.go",
	"architecture.sync_failed":                  "architecture/importer.go",
	"architecture.synced":                       "architecture/importer.go",
	"artifact.approved":                         "docs/approval_review.go",
	"artifact.changes_requested":                "docs/approval_review.go",
	"artifact.created":                          "api/artifacts.go",
	"artifact.human_edited":                     "docs/edit_notices.go",
	"artifact.removed":                          "api/artifact_removal.go",
	"artifact.renamed":                          "api/artifact_rename.go",
	"artifact.restored":                         "api/artifact_removal.go",
	"artifact.version":                          "api/artifacts.go",
	"ask.anchor_refreshed":                      "docs/anchor_refresh.go",
	"ask.answered":                              "api/ask_transitions.go",
	"ask.asked_of":                              "api/ask_asked_of.go",
	"ask.edited":                                "api/asks.go",
	"ask.follower_added":                        "api/ask_followers.go",
	"ask.follower_removed":                      "api/ask_followers.go",
	"ask.handed_back":                           "api/reviews.go",
	"ask.opened":                                "api/asks.go",
	"ask.resolved":                              "api/ask_transitions.go",
	"ask.rewrite_failed":                        "api/ask_rewrite.go",
	"ask.rewriting":                             "api/ask_rewrite.go",
	"block.invalid":                             "docs/ask_blocks.go",
	"block.repaired":                            "docs/ask_blocks.go",
	"child.added":                               "api/issue_patch.go",
	"child.removed":                             "api/issue_patch.go",
	"child.status":                              "api/issue_patch.go",
	"comment.anchor_refreshed":                  "docs/anchor_refresh.go",
	"comment.answered":                          "api/comment_delivery.go",
	"comment.created":                           "api/comment_create.go",
	"comment.deleted":                           "api/comment_delete.go",
	"comment.delivery":                          "api/comment_delivery.go",
	"comment.edited":                            "api/comment_actions.go",
	"comment.reopened":                          "api/comment_actions.go",
	"comment.resolved":                          "api/comment_actions.go",
	"decision.kept":                             "api/decisions.go",
	"deploy.recorded":                           "delivery/deploy_fan_out.go",
	"document.retired":                          "docs/retire.go",
	"handoff.recorded":                          "api/handoffs.go",
	"issue.claimed":                             "api/issue_claim.go",
	"issue.closed":                              "api/issue_patch.go",
	"issue.created":                             "api/issue_create.go",
	"issue.deployed":                            "delivery/deployed.go",
	"issue.pull_request_attribution_changed":    "delivery/pull_request_heads.go",
	"issue.pull_request_closed":                 "prclose/records.go",
	"issue.released":                            "api/issue_claim.go",
	"issue.role_holders_changed":                "api/issue_role_holders.go",
	"issue.updated":                             "api/issue_patch.go",
	"message.accepted":                          "api/message_delivery.go",
	"message.answered":                          "api/messages.go",
	"message.created":                           "api/messages.go",
	"message.deleted":                           "api/message_corrections.go",
	"message.delivery":                          "api/message_delivery.go",
	"message.edited":                            "api/message_corrections.go",
	"message.withdrawn":                         "api/agent_interrupts.go",
	"priority.updated":                          "api/priorities.go",
	"project.access_changed":                    "access/store.go",
	"project.controller_changed":                "api/project_controller.go",
	"project.created":                           "api/projects.go",
	"project.updated":                           "api/project_gated_steps.go",
	"references.published":                      "docs/block_index.go",
	"result.recorded":                           "api/results.go",
	"result.retracted":                          "api/results_retract.go",
	"role.undelivered":                          "outbox/role_expiry.go",
	"settings.architecture_source.updated":      "api/architecture_source.go",
	"settings.project_default_assignee.updated": "api/project_default_assignee.go",
	"settings.spec_source.updated":              "api/spec_source.go",
	"subscription.remove_requested":             "api/subscribers.go",
	"subscription.removed":                      "api/subscribers.go",
	"suggestion.accepted":                       "api/comment_actions.go",
	"suggestion.rejected":                       "api/comment_actions.go",
	"thread.follower_added":                     "api/thread_followers.go",
	"thread.follower_removed":                   "api/thread_followers.go",
	"user_agent_state.updated":                  "api/state.go",
	"user_state.updated":                        "api/state.go",
	"user_thread_state.updated":                 "api/inbox_read.go",
}

// retainedEventTypes are the event types no build writes now, each with where that is said. One
// adds no new bytes, so it gets no bound: its payload stays in the fixture and in every read,
// replay and restore, and its batch's figure is a measurement of the fixture alone.
var retainedEventTypes = map[string]string{
	"settings.repo_project.updated": `packages/contracts/src/dispatch-api-events.ts ("A retained event: no build writes it now"); events/broker.go (Quiet: "This build writes no settings.repo_project.updated")`,
}

// These budgets hold the captured storage fixture, not all route-accepted payloads.
// In particular, ask_sessions and thread_logins have no cardinality limit.
var eventBytesBounds = map[string]int64{
	"access_group.changed":                      924,
	"architecture.sync_failed":                  3804,
	"architecture.synced":                       1116,
	"artifact.approved":                         1756,
	"artifact.changes_requested":                1500,
	"artifact.created":                          2908,
	"artifact.human_edited":                     1564,
	"artifact.removed":                          1628,
	"artifact.renamed":                          1756,
	"artifact.restored":                         1516,
	"artifact.version":                          3484,
	"ask.anchor_refreshed":                      2652,
	"ask.answered":                              2428,
	"ask.asked_of":                              2396,
	"ask.edited":                                2652,
	"ask.follower_added":                        1884,
	"ask.follower_removed":                      1884,
	"ask.handed_back":                           2428,
	"ask.opened":                                4732,
	"ask.resolved":                              2300,
	"ask.rewrite_failed":                        1564,
	"ask.rewriting":                             1500,
	"block.invalid":                             1180,
	"block.repaired":                            1628,
	"child.added":                               1244,
	"child.removed":                             1244,
	"child.status":                              1116,
	"comment.anchor_refreshed":                  15260,
	"comment.answered":                          15260,
	"comment.created":                           15324,
	"comment.deleted":                           2652,
	"comment.delivery":                          1372,
	"comment.edited":                            15068,
	"comment.reopened":                          15260,
	"comment.resolved":                          15260,
	"decision.kept":                             1116,
	"deploy.recorded":                           1180,
	"document.retired":                          1628,
	"handoff.recorded":                          1372,
	"issue.claimed":                             2364,
	"issue.closed":                              2620,
	"issue.created":                             2620,
	"issue.deployed":                            1116,
	"issue.pull_request_attribution_changed":    1244,
	"issue.pull_request_closed":                 1404,
	"issue.released":                            1916,
	"issue.role_holders_changed":                1884,
	"issue.updated":                             2620,
	"message.accepted":                          1116,
	"message.answered":                          26524,
	"message.created":                           15324,
	"message.deleted":                           2396,
	"message.delivery":                          1244,
	"message.edited":                            15260,
	"message.withdrawn":                         1372,
	"priority.updated":                          924,
	"project.access_changed":                    988,
	"project.controller_changed":                1116,
	"project.created":                           1436,
	"project.updated":                           1244,
	"references.published":                      988,
	"result.recorded":                           1628,
	"result.retracted":                          1692,
	"role.undelivered":                          1244,
	"settings.architecture_source.updated":      1244,
	"settings.project_default_assignee.updated": 1308,
	"settings.spec_source.updated":              1244,
	"subscription.remove_requested":             1180,
	"subscription.removed":                      1244,
	"suggestion.accepted":                       15964,
	"suggestion.rejected":                       15260,
	"thread.follower_added":                     1692,
	"thread.follower_removed":                   1756,
	"user_agent_state.updated":                  988,
	"user_state.updated":                        1180,
	"user_thread_state.updated":                 1052,
}

// The sampled mix has a separate regression budget; it is not a boundary workload.
const eventBytesMeanBound = 1608

// productionEventSample is production's 2% page sample of the events table by type: for each
// type, how many of the 35,481 sampled events are of it (the column sampled).
var productionEventSample = map[string]int{
	"artifact.version": 9872, "comment.created": 5209, "issue.updated": 2623, "artifact.created": 2326,
	"result.recorded": 7020, "message.created": 661, "ask.opened": 278, "issue.created": 345,
	"ask.answered": 192, "issue.closed": 268, "issue.claimed": 426, "ask.edited": 128,
	"artifact.approved": 374, "comment.delivery": 662, "ask.resolved": 92, "handoff.recorded": 1410,
	"comment.anchor_refreshed": 62, "child.status": 1937, "message.answered": 74,
	"issue.role_holders_changed": 219, "comment.edited": 47, "issue.released": 149,
	"user_state.updated": 236, "result.retracted": 67, "issue.pull_request_attribution_changed": 154,
	"user_thread_state.updated": 370, "message.delivery": 71, "comment.resolved": 13,
	"ask.handed_back": 10, "artifact.changes_requested": 16, "message.edited": 3,
	"message.accepted": 21, "block.repaired": 12, "user_agent_state.updated": 39,
	"architecture.synced": 16, "comment.deleted": 2, "child.removed": 36, "artifact.human_edited": 2,
	"child.added": 32, "comment.reopened": 1, "ask.follower_added": 2, "ask.follower_removed": 1,
	"thread.follower_removed": 1, "settings.repo_project.updated": 1, "priority.updated": 1,
}

// productionSampleEvents is the sample's total, which its rows must add up to.
const productionSampleEvents = 35481

// eventsOwner is which of the fixture's owners an event is appended on, as a captured event's
// envelope names its own: the issue ACME-1, the project document, the project, or none (a
// session-addressed message or viewer state, a priority, a group).
type eventsOwner int

const (
	eventsOnIssue eventsOwner = iota
	eventsOnDocument
	eventsOnProject
	eventsOnNone
)

// eventsPayload is one event the fixture appends or a test writes beside it: its owner, its actor
// and its payload, and where the payload comes from (a capture's path, or the writer whose payload
// the test builds).
type eventsPayload struct {
	source  string
	owner   eventsOwner
	actor   model.Actor
	payload map[string]any
}

// eventsWorld is what the fixture makes through the server's routes before it appends an event,
// so every reader that joins an event to a row finds the row: the issues ACME-1 and ACME-2, ACME-1's
// primary document and a second document of it, a project document, an ask, a comment and a
// message on ACME-1, and an ask and a comment on the project document.
type eventsWorld struct {
	primary, primaryName     string
	spare                    model.Artifact
	document                 string
	ask, documentAsk         string
	comment, documentComment string
	message                  string
	// spec is the markdown of the primary document's first version.
	spec string
	// revision is the number its "Revision N." line holds now, which each version the test writes
	// of it through the route moves one on.
	revision int
}

// eventsFixture is the fixture as written: the world, the broker and database it was appended
// through, and what it appended.
type eventsFixture struct {
	world         eventsWorld
	broker        *events.Broker
	database      *store.Store
	writerProofs  []eventWriterProof
	producerReads []string
	// payloads are the payloads of the events the fixture appended, by type, in the order it
	// appended them.
	payloads map[string][]eventsPayload
	// named is each event type that the fixture's captures and its writers name, with the first
	// that names it.
	named map[string]string
	// appended is the id of the last event of each type the fixture appended.
	appended map[string]int64
	// diffFrom and diffTo are the markdown of the two versions whose unified diff, cut at 4 KiB as
	// the code before the rule cut it, the fixture's named version with a diff carries.
	diffFrom, diffTo string
}

// eventsCaptureDirectories are where the captured events are, relative to this package's
// directory, in the order the fixture reads them: an event of production's log that two of them
// hold is appended once, from the first.
var eventsCaptureDirectories = []string{
	"testdata/event_types",
	"../asof/testdata/payloads",
	"../textversions/testdata/payloads",
}

// eventsCapture is one captured event as GET /api/v1/events/log answered it, redacted, and the
// path it was read from.
type eventsCapture struct {
	path       string
	ID         int64           `json:"id"`
	IssueKey   *string         `json:"issue_key"`
	ArtifactID *string         `json:"artifact_id"`
	Project    string          `json:"project"`
	Type       string          `json:"type"`
	Actor      model.Actor     `json:"actor"`
	Payload    json.RawMessage `json:"payload"`
}

// readEventsCaptures reads every captured event of eventsCaptureDirectories once each, by
// production's id: a <type>.json of testdata/event_types, and a <type>-<n>.json of the asof and
// textversions packages' payloads (a <type>-<n>.expected.json there is a test's expectation, no
// event).
func readEventsCaptures(t *testing.T) []eventsCapture {
	t.Helper()
	seen := map[int64]bool{}
	var captures []eventsCapture
	for _, directory := range eventsCaptureDirectories {
		paths, err := filepath.Glob(filepath.Join(directory, "*.json"))
		if err != nil {
			t.Fatalf("list the captured events of %s: %v", directory, err)
		}
		for _, path := range paths {
			if strings.HasSuffix(path, ".expected.json") {
				continue
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read the captured event %s: %v", path, err)
			}
			var capture eventsCapture
			if err := json.Unmarshal(raw, &capture); err != nil || capture.Type == "" || capture.ID == 0 {
				t.Fatalf("decode the captured event %s: type %q, id %d, %v", path, capture.Type, capture.ID, err)
			}
			if capture.IssueKey != nil && *capture.IssueKey != eventsIssue {
				t.Fatalf("the captured event %s is of the issue %s; the redaction names an event's own issue %s", path, *capture.IssueKey, eventsIssue)
			}
			capture.path = path
			if seen[capture.ID] {
				continue
			}
			seen[capture.ID] = true
			captures = append(captures, capture)
		}
	}
	slices.SortFunc(captures, func(a, b eventsCapture) int { return cmp.Compare(a.ID, b.ID) })
	return captures
}

// owner is the fixture's owner of the captured event: the owner its envelope names.
func (c eventsCapture) owner() eventsOwner {
	switch {
	case c.IssueKey != nil:
		return eventsOnIssue
	case c.ArtifactID != nil:
		return eventsOnDocument
	case c.Project != "":
		return eventsOnProject
	}
	return eventsOnNone
}

// decodeEventsPayload decodes raw, a JSON object, keeping each number's text (json.Number), so
// the payload encodes again to the numbers it held.
func decodeEventsPayload(t *testing.T, what string, raw []byte) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var payload map[string]any
	if err := decoder.Decode(&payload); err != nil || payload == nil {
		t.Fatalf("decode the payload of %s as an object: %v", what, err)
	}
	return payload
}

// eventsPayloadOf is value, a payload a writer builds, as the JSON object it is stored as.
func eventsPayloadOf(t *testing.T, what string, value any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the payload of %s: %v", what, err)
	}
	return decodeEventsPayload(t, what, raw)
}

// encodedSize is how many bytes value's JSON encoding takes.
func encodedSize(t *testing.T, value any) int {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return len(raw)
}

// cloned is p with a payload of its own.
func (p eventsPayload) cloned(t *testing.T) eventsPayload {
	t.Helper()
	p.payload = eventsPayloadOf(t, p.source, p.payload)
	return p
}

// pointAt points payload, of an event of eventType on owner, at the rows of the world a reader
// joins it to: an ask's events at the ask (a read of the event log attaches the ask's fields and
// fails for an ask it cannot find, attachAskEventFields), a comment's at the comment and an issue
// message's at the message (the comments and messages shadows of a read at a cut start from the
// row), each the document's own for an event the document owns, the document a payload names at
// the owner's, and an issue's primary document at ACME-1's (the keyword fill reads the version of
// it an issue's event names). A project's and a session-addressed event keep their ids: no reader
// joins one to a row of the world.
func (w eventsWorld) pointAt(eventType string, owner eventsOwner, payload map[string]any) {
	if owner == eventsOnProject || owner == eventsOnNone {
		return
	}
	ask, comment, document := w.ask, w.comment, w.primary
	if owner == eventsOnDocument {
		ask, comment, document = w.documentAsk, w.documentComment, w.document
	}
	replace := func(key, value string) {
		if current, ok := payload[key].(string); ok && current != "" {
			payload[key] = value
		}
	}
	switch {
	case strings.HasPrefix(eventType, "ask."):
		replace("id", ask)
		replace("ask_id", ask)
	case slices.Contains(asof.CommentStateTypes(), eventType):
		replace("id", comment)
		replace("ask_id", ask)
	case slices.Contains(asof.MessageStateTypes(), eventType):
		replace("id", w.message)
	case eventType == "comment.delivery", strings.HasPrefix(eventType, "thread.follower_"):
		replace("comment_id", comment)
	case eventType == "message.delivery", eventType == "message.accepted":
		replace("message_id", w.message)
	case strings.HasPrefix(eventType, "issue.") && owner == eventsOnIssue:
		replace("primary_artifact_id", w.primary)
	}
	replace("artifact_id", document)
}

// typedEventPayload is raw decoded as the payload type T a writer hands the broker.
func typedEventPayload[T any](t *testing.T, eventType string, raw []byte) T {
	t.Helper()
	var payload T
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode the %s payload as %T: %v", eventType, payload, err)
	}
	return payload
}

// appendPayload is p's payload as the broker is handed it. An ask.opened goes as its typed payload,
// which the broker needs to record the event's own id in it, and an event of no owner as the typed
// payload the broker keys it by (events.eventOwnerKey); every other payload goes as its JSON.
func appendPayload(t *testing.T, eventType string, p eventsPayload) any {
	t.Helper()
	raw, err := json.Marshal(p.payload)
	if err != nil {
		t.Fatalf("encode the %s payload of %s: %v", eventType, p.source, err)
	}
	switch {
	case eventType == "ask.opened":
		return typedEventPayload[model.AskEventPayload](t, eventType, raw)
	case p.owner != eventsOnNone:
		return json.RawMessage(raw)
	case slices.Contains(asof.MessageStateTypes(), eventType):
		return typedEventPayload[model.MessageEventPayload](t, eventType, raw)
	case eventType == "message.delivery":
		return typedEventPayload[model.MessageDeliveryEventPayload](t, eventType, raw)
	case eventType == "message.accepted":
		return typedEventPayload[model.MessageAcceptedEventPayload](t, eventType, raw)
	case eventType == "user_agent_state.updated":
		return typedEventPayload[model.UserAgentStateEventPayload](t, eventType, raw)
	case eventType == "priority.updated":
		return typedEventPayload[model.PriorityEventPayload](t, eventType, raw)
	case eventType == "access_group.changed":
		return typedEventPayload[model.AccessGroupEventPayload](t, eventType, raw)
	case eventType == "references.published":
		return typedEventPayload[model.ReferencesPublishedEventPayload](t, eventType, raw)
	}
	t.Fatalf("%s of %s names no owner, and no writer appends one of its type with none", eventType, p.source)
	return nil
}

// event is the event of eventType the broker is handed for p.
func (f *eventsFixture) event(t *testing.T, eventType string, p eventsPayload) model.Event {
	t.Helper()
	event := model.Event{Type: eventType, Actor: p.actor, Payload: appendPayload(t, eventType, p)}
	switch p.owner {
	case eventsOnIssue:
		event.IssueKey = new(eventsIssue)
	case eventsOnDocument:
		event.ArtifactID = new(f.world.document)
	case eventsOnProject:
		event.ProjectKey = new(eventsProject)
	}
	return event
}

// appendEvent appends one event of eventType with p through the broker, in a transaction of its
// own, as a writer appends its event, and keeps p among the fixture's payloads.
func (f *eventsFixture) appendEvent(t *testing.T, eventType string, p eventsPayload) model.Event {
	t.Helper()
	ctx := context.Background()
	event := f.event(t, eventType, p)
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the append of %s (%s): %v", eventType, p.source, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	written, err := f.broker.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append %s (%s): %v", eventType, p.source, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the append of %s (%s): %v", eventType, p.source, err)
	}
	f.payloads[eventType] = append(f.payloads[eventType], p)
	f.appended[eventType] = written.ID
	return written
}

// nameType records that source names eventType, keeping the first source.
func (f *eventsFixture) nameType(eventType, source string) {
	if _, named := f.named[eventType]; !named {
		f.named[eventType] = source
	}
}

// largest is the payload of the fixture's events of eventType on owner whose JSON is the longest.
func (f *eventsFixture) largest(t *testing.T, eventType string, owner eventsOwner) (eventsPayload, bool) {
	t.Helper()
	return largestPayload(t, slices.DeleteFunc(slices.Clone(f.payloads[eventType]), func(p eventsPayload) bool { return p.owner != owner }))
}

// largestPayload is the payload of payloads whose JSON is the longest, false for none.
func largestPayload(t *testing.T, payloads []eventsPayload) (eventsPayload, bool) {
	t.Helper()
	var best eventsPayload
	size := -1
	for _, p := range payloads {
		if encoded := encodedSize(t, p.payload); encoded > size {
			best, size = p, encoded
		}
	}
	return best, size >= 0
}

// eventsFixtureWords is the vocabulary eventsFixtureText writes from: 512 words of two to four
// syllables, made by a seeded generator.
var eventsFixtureWords = func() []string {
	syllables := []string{"ka", "lo", "mi", "ne", "ru", "sa", "ti", "vo", "pe", "da", "fu", "gi", "ho", "ja", "be", "zo", "qua", "rel", "tam", "wix"}
	random := rand.New(rand.NewPCG(7337, 1))
	words := make([]string, 512)
	for index := range words {
		var word strings.Builder
		for range 2 + random.IntN(3) {
			word.WriteString(syllables[random.IntN(len(syllables))])
		}
		words[index] = word.String()
	}
	return words
}()

// The production-shaped mix uses a seeded, finite vocabulary independently of boundary inputs.
func eventsFixtureText(seed uint64, units int) string {
	random := rand.New(rand.NewPCG(seed, 0x7337))
	var prose strings.Builder
	prose.Grow(units + 16)
	paragraph, length := 300+random.IntN(500), 0
	for prose.Len() < units {
		switch {
		case length >= paragraph:
			prose.WriteString(".\n\n")
			paragraph, length = 300+random.IntN(500), 0
		case prose.Len() > 0:
			prose.WriteByte(' ')
		}
		word := eventsFixtureWords[random.IntN(len(eventsFixtureWords))]
		prose.WriteString(word)
		length += len(word) + 1
	}
	body := []byte(prose.String()[:units])
	for index := len(body) - 1; index >= 0 && (body[index] < 'a' || body[index] > 'z'); index-- {
		body[index] = 'x'
	}
	return string(body)
}

// eventsSeed is a seed of eventsFixtureText named by words, so each body the test writes is text
// of its own and the same text on every run.
func eventsSeed(words ...string) uint64 {
	hash := fnv.New64a()
	for _, word := range words {
		_, _ = hash.Write([]byte(word))
		_, _ = hash.Write([]byte{0})
	}
	return hash.Sum64()
}

// The unified diff a named version's event carried before the rule (text.UnifiedDiff, deleted by
// the rule): the diff from the version before, cut at 4 KiB and marked cut.
const (
	preRuleDiffBytes    = 4 << 10
	preRuleTruncatedTag = "\n… (truncated)\n"
)

// preRuleUnifiedDiff is the diff the code before the rule wrote into a named version's event, from
// previous markdown to current: the whole context diff (text.UnifiedDiffCut with no limit), cut as
// text.UnifiedDiff cut it, to its first 4 KiB less the mark, on a character boundary, and the mark.
func preRuleUnifiedDiff(previous, current string) string {
	diff, _ := text.UnifiedDiffCut(previous, current, math.MaxInt)
	if len(diff) <= preRuleDiffBytes {
		return diff
	}
	prefix := diff[:preRuleDiffBytes-len(preRuleTruncatedTag)]
	for !utf8.ValidString(prefix) {
		prefix = prefix[:len(prefix)-1]
	}
	return prefix + preRuleTruncatedTag
}

// eventsBodyTypes are the event types whose payload is a whole comment or message, with its body.
func eventsBodyTypes() []string {
	return slices.Sorted(slices.Values(slices.Concat(asof.CommentStateTypes(), asof.MessageStateTypes())))
}

// Historical bodies stay separate from the route-driven boundary fixtures.
func eventAtCap(t *testing.T, eventType string, p eventsPayload) (eventsPayload, bool) {
	t.Helper()
	if !slices.Contains(eventsBodyTypes(), eventType) {
		return p, false
	}
	p = p.cloned(t)
	capped := false
	for _, key := range []string{"body", "reply_body"} {
		if current, ok := p.payload[key].(string); ok && current != "" {
			units := contracts.DispatchEventBodyMax
			if key == "reply_body" {
				units = maxMessageReplyPreview16
			}
			p.payload[key] = eventsFixtureText(eventsSeed(eventType, key, p.source), units)
			capped = true
		}
	}
	if _, carries := p.payload["body_truncated"]; carries && capped {
		p.payload["body_truncated"] = false
	}
	p.source += ", at its caps"
	return p, capped
}

// versionParts are what an artifact.version payload is built from (docs.ArtifactVersionEventPayload):
// the document's name, the version and what the write moved in the reference graph.
type versionParts struct {
	name    string
	version model.Version
	changes model.ReferenceChanges
}

// versionPartsOf reads the parts of the artifact.version payload p.
func versionPartsOf(t *testing.T, p eventsPayload) versionParts {
	t.Helper()
	raw, err := json.Marshal(p.payload)
	if err != nil {
		t.Fatalf("encode the artifact.version payload of %s: %v", p.source, err)
	}
	var parts struct {
		Name           string                   `json:"name"`
		Version        model.Version            `json:"version"`
		Targets        []model.ChangedReference `json:"references_changed"`
		TruncatedKinds []string                 `json:"references_changed_truncated_kinds"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		t.Fatalf("decode the artifact.version payload of %s: %v", p.source, err)
	}
	return versionParts{
		name: parts.Name, version: parts.Version,
		changes: model.ReferenceChanges{Targets: parts.Targets, TruncatedKinds: parts.TruncatedKinds},
	}
}

func (f *eventsFixture) versionPayload(t *testing.T, parts versionParts) eventsPayload {
	t.Helper()
	payload := docs.ArtifactVersionEventPayload(f.world.primary, parts.name, parts.version, parts.changes)
	source := "docs.ArtifactVersionEventPayload"
	actor := eventsSession
	if len(parts.version.Authors) > 0 {
		actor = parts.version.Authors[0]
	}
	return eventsPayload{source: source, owner: eventsOnIssue, actor: actor, payload: eventsPayloadOf(t, source, payload)}
}

// reviewPayload is a captured non-carry review in the head's payload shape. The old payload
// remains in the fixture for replay; the current writer also emits carries_version as null.
func reviewPayload(t *testing.T, eventType string, p eventsPayload) eventsPayload {
	t.Helper()
	raw, err := json.Marshal(p.payload)
	if err != nil {
		t.Fatalf("encode the %s payload of %s: %v", eventType, p.source, err)
	}
	p.payload = eventsPayloadOf(t, p.source, typedEventPayload[model.ArtifactReviewEventPayload](t, eventType, raw))
	return p
}

// Historical captures are storage inputs, not evidence that an active writer produced them.
func (f *eventsFixture) headPayload(t *testing.T, eventType string) eventsPayload {
	t.Helper()
	if eventType == "artifact.version" {
		var largest versionParts
		versionSize, changesSize := -1, -1
		for _, p := range f.payloads[eventType] {
			parts := versionPartsOf(t, p)
			if len(parts.name) > len(largest.name) {
				largest.name = parts.name
			}
			if size := encodedSize(t, parts.version); size > versionSize {
				largest.version, versionSize = parts.version, size
			}
			if size := encodedSize(t, parts.changes.Targets) + encodedSize(t, parts.changes.TruncatedKinds); size > changesSize {
				largest.changes, changesSize = parts.changes, size
			}
		}
		if versionSize < 0 {
			t.Fatalf("the fixture holds no artifact.version payload")
		}
		return f.versionPayload(t, largest)
	}
	var best eventsPayload
	size := -1
	for _, p := range f.payloads[eventType] {
		if eventType == "artifact.approved" || eventType == "artifact.changes_requested" {
			p = reviewPayload(t, eventType, p)
		}
		capped, _ := eventAtCap(t, eventType, p)
		if encoded := encodedSize(t, capped.payload); encoded > size {
			best, size = capped, encoded
		}
	}
	if size < 0 {
		t.Fatalf("the fixture holds no %s payload", eventType)
	}
	return best
}

// eventsBuilders build the payload of each event type that production's log held none of in the
// captured window (testdata/event_types/capture.sh), as the type's writer builds it; the one
// retained type, which no writer at the head builds, as the contract records its payload. Each
// runs after the captured events are appended, in the order of its type, so a builder may read
// them.
var eventsBuilders = map[string]func(t *testing.T, f *eventsFixture) eventsPayload{
	"access_group.changed": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "access/store.go, groupChangeEvent"
		return eventsPayload{source: source, owner: eventsOnNone, actor: eventsPerson,
			payload: eventsPayloadOf(t, source, model.AccessGroupEventPayload{Name: "events-fixture-group", Change: model.AccessGroupCreated})}
	},
	"architecture.sync_failed": func(t *testing.T, f *eventsFixture) eventsPayload {
		// A failure's message is capped at maxFailureMessage, 4 KiB (capFailureMessage).
		source := "architecture/importer.go, a failed sync's record"
		return eventsPayload{source: source, owner: eventsOnProject, actor: architecture.SystemActor, payload: map[string]any{
			"repo": "acme/widgets", "branch": "main", "error": eventsFixtureText(eventsSeed(source), 4<<10),
		}}
	},
	"artifact.removed": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "api/artifact_removal.go, deleteArtifactAs"
		removed := f.world.spare
		removed.Versions, removed.Approval = nil, nil
		return eventsPayload{source: source, owner: eventsOnIssue, actor: eventsSession,
			payload: eventsPayloadOf(t, source, map[string]any{"artifact": removed})}
	},
	"artifact.renamed": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "api/artifact_rename.go, renameArtifact"
		renamed := f.world.spare
		renamed.Name = "Renamed " + renamed.Name
		return eventsPayload{source: source, owner: eventsOnIssue, actor: eventsSession,
			payload: eventsPayloadOf(t, source, map[string]any{"artifact": renamed, "previous_name": f.world.spare.Name})}
	},
	"artifact.restored": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "api/artifact_removal.go, restoreArtifact"
		restored := f.world.spare
		restored.Versions, restored.Approval = nil, nil
		return eventsPayload{source: source, owner: eventsOnIssue, actor: eventsSession,
			payload: eventsPayloadOf(t, source, map[string]any{"artifact": restored})}
	},
	"ask.rewrite_failed": func(t *testing.T, f *eventsFixture) eventsPayload {
		return eventsAskRewrite(t, f, model.RewriteFailed)
	},
	"ask.rewriting": func(t *testing.T, f *eventsFixture) eventsPayload {
		return eventsAskRewrite(t, f, model.RewriteRewriting)
	},
	"block.invalid": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "docs/ask_blocks.go, an invalid question block's repair"
		return eventsPayload{source: source, owner: eventsOnIssue, actor: eventsPerson, payload: eventsPayloadOf(t, source, model.BlockInvalidEventPayload{
			BlockID: "b2", Reason: "a question block names at least one option", DisturbedBy: eventsPerson,
		})}
	},
	"comment.answered": func(t *testing.T, f *eventsFixture) eventsPayload {
		// A delivery callback's reply is built by commentEventPayload, as every comment.created
		// is: the largest comment.created the fixture holds on the issue is its shape.
		created, ok := f.largest(t, "comment.created", eventsOnIssue)
		if !ok {
			t.Fatalf("the fixture holds no comment.created on %s to give comment.answered its shape", eventsIssue)
		}
		answered := created.cloned(t)
		answered.source = "api/comment_delivery.go, commentEventPayload (the shape of " + created.source + ")"
		return answered
	},
	"decision.kept": func(t *testing.T, f *eventsFixture) eventsPayload {
		return eventsPayload{source: "api/decisions.go, keepDecision", owner: eventsOnIssue, actor: eventsPerson, payload: map[string]any{
			"artifact_id": f.world.primary, "block_id": "b1", "changed_version": 1,
		}}
	},
	"deploy.recorded": func(t *testing.T, f *eventsFixture) eventsPayload {
		return eventsPayload{source: "delivery/deploy_fan_out.go, fanOutBatch", owner: eventsOnIssue, actor: eventsSession, payload: map[string]any{
			"repo": "acme/widgets", "program": "dispatch", "commit": strings.Repeat("7c3a91e0", 5),
			"deployed_at": eventsFixtureTime, "source": "delivery_run",
		}}
	},
	"document.retired": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "docs/retire.go, retireDocument"
		return eventsPayload{source: source, owner: eventsOnIssue, actor: docs.DecisionStepActor,
			payload: eventsPayloadOf(t, source, model.DocumentRetiredEventPayload{
				ArtifactID: f.world.spare.ID, RefKey: f.world.spare.RefKey, Name: f.world.spare.Name,
				Role: "decisions", VersionsThrough: 3,
				Reason: "The decisions step converted every section of the issue's decisions document into the spec's decisions and readings, and moved every ask block it held into the spec.",
				SupersededApproval: &model.SupersededApproval{
					ReviewID: "01a20000-0000-7000-8000-000000000004", ApprovedVersion: 3,
					ApprovedBy: eventsPerson, Kind: "person",
				},
			})}
	},
	"issue.deployed": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "delivery/deployed.go, recordDeployedEvent"
		return eventsPayload{source: source, owner: eventsOnIssue, actor: delivery.DeployedEventActor, payload: eventsPayloadOf(t, source, delivery.IssueDeployedEventPayload{
			Repo: "acme/widgets", Number: 7, RunID: 19283746501, CompletedAt: eventsFixtureTime,
		})}
	},
	"issue.pull_request_closed": func(t *testing.T, f *eventsFixture) eventsPayload {
		// The close records its event as a system actor of its own (prclose/records.go).
		source := "prclose/records.go, recordClose"
		return eventsPayload{source: source, owner: eventsOnIssue, actor: model.Actor{Kind: "system", ID: "pull-request-close"},
			payload: eventsPayloadOf(t, source, prclose.IssuePullRequestClosedEventPayload{
				Repo: "acme/widgets", Number: 7, URL: "https://github.com/acme/widgets/pull/7", Rule: "done", Status: "done",
				Since: eventsFixtureTime, CommentID: 2513004417, CommentURL: "https://github.com/acme/widgets/pull/7#issuecomment-2513004417",
			})}
	},
	"message.withdrawn": func(t *testing.T, f *eventsFixture) eventsPayload {
		// recordWithdrawals' payload at its largest: a stop accepts a turn id of up to 200 characters.
		source := "api/agent_interrupts.go, recordWithdrawals"
		session := "01a20000-0000-7000-8000-000000000003"
		return eventsPayload{source: source, owner: eventsOnIssue, actor: eventsPerson, payload: eventsPayloadOf(t, source, model.MessageWithdrawnEventPayload{
			MessageID: f.world.message, Attempt: 1, SessionID: session, Target: "session:" + session,
			TurnID: eventsFixtureText(eventsSeed(source), contracts.AgentStreamTurnIDChars),
		})}
	},
	"priority.updated": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "api/priorities.go, priorityEvent"
		return eventsPayload{source: source, owner: eventsOnNone, actor: eventsPerson,
			payload: eventsPayloadOf(t, source, model.PriorityEventPayload{ID: "events-fixture-priority", Change: model.PriorityCreated})}
	},
	"project.access_changed": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "access/store.go, projectChangeEvent"
		return eventsPayload{source: source, owner: eventsOnProject, actor: eventsPerson,
			payload: eventsPayloadOf(t, source, model.ProjectAccessEventPayload{Project: eventsProject, Change: model.AccessVisibilityChanged})}
	},
	"project.controller_changed": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "api/project_controller.go, storeProjectController"
		return eventsPayload{source: source, owner: eventsOnProject, actor: eventsPerson,
			payload: eventsPayloadOf(t, source, projectControllerChange{
				// Two session ids of a session id's full length (a UUID), the controller before and after.
				PreviousSession: new("01a20000-0000-7000-8000-000000000001"), Session: new("01a20000-0000-7000-8000-000000000002"),
				WrittenAt: eventsFixtureTime,
			})}
	},
	"references.published": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "docs/block_index.go, indexStoredVersion"
		var version int
		var eventID int64
		if err := f.database.Pool.QueryRow(t.Context(), `
			select id, (payload->'version'->>'number')::int from events
			 where type = 'artifact.version' and payload->>'artifact_id' = $1
			 order by id desc limit 1`, f.world.primary).Scan(&eventID, &version); err != nil {
			t.Fatalf("read the version event for the late reference publication: %v", err)
		}
		return eventsPayload{source: source, owner: eventsOnNone, actor: model.Actor{Kind: "system", ID: "block-index"},
			payload: eventsPayloadOf(t, source, model.ReferencesPublishedEventPayload{
				ArtifactID: f.world.primary, Version: version, VersionEventID: &eventID,
			})}
	},
	"role.undelivered": func(t *testing.T, f *eventsFixture) eventsPayload {
		// The outbox writes it as its graph writer, a system actor (outbox/delivered_graph.go).
		source := "outbox/role_expiry.go, appendUndelivered"
		return eventsPayload{source: source, owner: eventsOnIssue, actor: model.Actor{Kind: "system", ID: "dispatch-outbox"},
			payload: eventsPayloadOf(t, source, model.RoleUndeliveredEventPayload{
				EventID: f.appended["comment.created"], EventType: "comment.created", Role: "reviewer", Keeps: 3,
				KeptAt: eventsFixtureTime, DroppedAt: eventsFixtureTime.Add(time.Hour), Reason: model.RoleUndeliveredExpired,
			})}
	},
	"settings.architecture_source.updated": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "api/architecture_source.go, putArchitectureSource"
		return eventsPayload{source: source, owner: eventsOnProject, actor: eventsPerson, payload: eventsPayloadOf(t, source, map[string]any{
			"source": model.ArchitectureSource{
				Project: eventsProject, Repo: "acme/widgets", Branch: "main", Enabled: true,
				CreatedBy: eventsPerson, CreatedAt: eventsFixtureTime,
			},
			"deleted": false,
		})}
	},
	"settings.repo_project.updated": func(t *testing.T, f *eventsFixture) eventsPayload {
		// No build writes it: the payload is the contract's RepoProjectUpdatedEventPayload, the
		// mapping as a stored event of the type holds it.
		return eventsPayload{source: "packages/contracts' RepoProjectUpdatedEventPayload (retained)", owner: eventsOnProject, actor: eventsPerson, payload: map[string]any{
			"mapping": map[string]any{
				"repo": "acme/widgets", "project": eventsProject, "default": true, "renamed_to": nil,
				"created_by": eventsPerson, "created_at": eventsFixtureTime,
			},
			"deleted": false,
		}}
	},
	"settings.spec_source.updated": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "api/spec_source.go, putSpecSource"
		return eventsPayload{source: source, owner: eventsOnProject, actor: eventsPerson, payload: eventsPayloadOf(t, source, map[string]any{
			"source": specsource.SpecSource{
				Project: eventsProject, Repo: "acme/widgets", Branch: "main", Enabled: true,
				CreatedBy: eventsPerson, CreatedAt: eventsFixtureTime, UpdatedAt: eventsFixtureTime,
			},
			"deleted": false,
		})}
	},
	"subscription.remove_requested": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "api/subscribers.go, removeSubscriber"
		return eventsPayload{source: source, owner: eventsOnIssue, actor: eventsSession, payload: eventsPayloadOf(t, source, subscriptionRemovedPayload{
			SessionID: eventsSession.ID, By: eventsSession, Topics: []string{"notifications.dispatch.issue." + eventsIssue + ".>"}, Pending: true,
		})}
	},
	"subscription.removed": func(t *testing.T, f *eventsFixture) eventsPayload {
		source := "api/subscribers.go, completeSubscriptionRemoval"
		return eventsPayload{source: source, owner: eventsOnIssue, actor: eventsSession, payload: eventsPayloadOf(t, source, subscriptionRemovedPayload{
			SessionID: eventsSession.ID, By: eventsSession, Topics: []string{"notifications.dispatch.issue." + eventsIssue + ".>"},
			RequestEventID: f.appended["subscription.remove_requested"],
		})}
	},
	"suggestion.accepted": func(t *testing.T, f *eventsFixture) eventsPayload {
		return suggestionDecision(t, f, true)
	},
	"suggestion.rejected": func(t *testing.T, f *eventsFixture) eventsPayload {
		return suggestionDecision(t, f, false)
	},
}

// eventsAskRewrite builds the rewrite event from the largest captured issue ask's wording.
// The failure is the refusal applyAskRewrite returns after an agent edits that question.
func eventsAskRewrite(t *testing.T, f *eventsFixture, state string) eventsPayload {
	t.Helper()
	opened, ok := f.largest(t, "ask.opened", eventsOnIssue)
	if !ok {
		t.Fatalf("the fixture holds no ask.opened on %s to give its rewrite a wording", eventsIssue)
	}
	raw, err := json.Marshal(opened.payload)
	if err != nil {
		t.Fatalf("encode the captured question for its rewrite: %v", err)
	}
	ask := typedEventPayload[model.AskEventPayload](t, "ask.opened", raw).Ask
	rewrite := model.TextRewrite{
		State: state, By: model.RewriteByPerson, At: eventsFixtureTime, Original: askWordingRead(ask),
	}
	actor, source := eventsPerson, "api/ask_rewrite.go, startAskRewrite"
	if state == model.RewriteFailed {
		actor, source = reviewerActor, "api/ask_rewrite.go, writeAskRewriteFailure"
		rewrite.Reason = "the asking agent changed the question while it was rewritten"
	}
	return eventsPayload{source: source, owner: eventsOnIssue, actor: actor,
		payload: eventsPayloadOf(t, source, model.AskRewriteEventPayload{
			ID: f.world.ask, IssueKey: new(eventsIssue), Rewrite: rewrite, ScopeArtifactID: f.world.primary,
		})}
}

// suggestionDecision is the payload of a suggestion's accept or reject (api/comment_actions.go,
// commentActionAs): the comment, resolved, with its suggestion decided. The largest comment.resolved
// the fixture holds on the issue is its shape.
func suggestionDecision(t *testing.T, f *eventsFixture, accepted bool) eventsPayload {
	t.Helper()
	resolved, ok := f.largest(t, "comment.resolved", eventsOnIssue)
	if !ok {
		t.Fatalf("the fixture holds no comment.resolved on %s to give a suggestion's decision its shape", eventsIssue)
	}
	decided := resolved.cloned(t)
	decided.source = "api/comment_actions.go, commentActionAs (the shape of " + resolved.source + ")"
	decided.payload["resolved"] = true
	decided.payload["suggestion"] = map[string]any{
		"replace_with": eventsFixtureText(eventsSeed("suggestion", strconv.FormatBool(accepted)), 600), "accepted": accepted,
	}
	return decided
}

// writeEventsFixture makes the fixture's world through the server's routes and appends its events
// through the server's broker, each in a transaction of its own, as the code before the rule wrote
// them: every captured event of production's log, pointed at the world's rows (pointAt); for each
// type the captures hold none of, the payload its writer builds (eventsBuilders); the comment and
// message bodies at their cap, 32,000 UTF-16 units (eventAtCap); and two artifact.version events of the
// primary document, a named one carrying the 4,096-byte diff the code before the rule wrote, cut at
// 4 KiB (production's median), and an unnamed one with none.
func writeEventsFixture(t *testing.T, handler http.Handler, database *store.Store, served *server) *eventsFixture {
	t.Helper()
	f := &eventsFixture{
		broker: served.deps.Events, database: database,
		payloads: map[string][]eventsPayload{}, named: map[string]string{}, appended: map[string]int64{},
	}
	captures := readEventsCaptures(t)
	// Every version of the primary document an old event names is written before the event, as
	// production wrote it: the keyword fill reads the markdown of the version an issue's version
	// names, and a version first written after the fixture would change what it reads.
	versions := 2
	for _, capture := range captures {
		if capture.Type == "artifact.version" && capture.owner() == eventsOnIssue {
			versions = max(versions, versionPartsOf(t, eventsPayload{source: capture.path, payload: decodeEventsPayload(t, capture.path, capture.Payload)}).version.Number)
		}
	}
	f.world = makeEventsWorld(t, handler, versions)

	for _, capture := range captures {
		payload := decodeEventsPayload(t, capture.path, capture.Payload)
		owner := capture.owner()
		f.world.pointAt(capture.Type, owner, payload)
		f.nameType(capture.Type, capture.path)
		f.appendEvent(t, capture.Type, eventsPayload{source: capture.path, owner: owner, actor: capture.Actor, payload: payload})
	}
	for _, eventType := range slices.Sorted(maps.Keys(eventsBuilders)) {
		built := eventsBuilders[eventType](t, f)
		f.world.pointAt(eventType, built.owner, built.payload)
		f.nameType(eventType, built.source)
		f.appendEvent(t, eventType, built)
	}
	// The primary document's first version has no artifact.version event to name.
	publication := f.payloads["references.published"][0].cloned(t)
	publication.payload["version"] = 1
	publication.payload["version_event_id"] = nil
	f.appendEvent(t, "references.published", publication)
	for _, eventType := range eventsBodyTypes() {
		largest, ok := f.largest(t, eventType, eventsOnIssue)
		if !ok {
			continue
		}
		if capped, ok := eventAtCap(t, eventType, largest); ok {
			f.appendEvent(t, eventType, capped)
		}
	}

	f.diffFrom = f.world.spec
	f.diffTo = "# Events fixture\n\nRevision 1.\n\n" + eventsFixtureText(eventsSeed("the named version with a diff"), 8000) + "\n"
	diff := preRuleUnifiedDiff(f.diffFrom, f.diffTo)
	if len(diff) != preRuleDiffBytes {
		t.Fatalf("the named version's diff is %d bytes; the fixture holds one of %d, cut as the code before the rule cut it", len(diff), preRuleDiffBytes)
	}
	for _, named := range []bool{true, false} {
		version := model.Version{Number: 2, Named: named, Authors: []model.Actor{eventsSession}, CreatedAt: eventsFixtureTime, Size: new(len(f.diffTo))}
		if named {
			version.Summary = new("A named version, as the code before the rule wrote it")
		}
		payload := docs.ArtifactVersionEventPayload(f.world.primary, f.world.primaryName, version, model.ReferenceChanges{})
		source := "docs.ArtifactVersionEventPayload, unnamed"
		if named {
			payload["diff"] = diff
			source = "docs.ArtifactVersionEventPayload, named, with the diff the code before the rule added"
		}
		f.nameType("artifact.version", source)
		f.appendEvent(t, "artifact.version", eventsPayload{source: source, owner: eventsOnIssue, actor: eventsSession, payload: eventsPayloadOf(t, source, payload)})
	}
	return f
}

// makeEventsWorld makes the fixture's world through the server's routes, the primary document
// with versions named versions.
func makeEventsWorld(t *testing.T, handler http.Handler, versions int) eventsWorld {
	t.Helper()
	var w eventsWorld
	w.spec = "# Events fixture\n\nRevision 0.\n\n" + eventsFixtureText(eventsSeed("the primary document"), 6000) + "\n"
	issue := createInteractionIssue(t, handler, eventsProject, "The events fixture", w.spec)
	if issue.Key != eventsIssue {
		t.Fatalf("the fixture's first issue is %s, want %s, the issue the captures name", issue.Key, eventsIssue)
	}
	w.primary = issue.PrimaryArtifactID
	for newest := newestVersion(t, handler, w.primary); newest < versions; newest = newestVersion(t, handler, w.primary) {
		if w.revision > 2*versions {
			t.Fatalf("%d named edits of the primary document leave its newest version %d; want %d", w.revision, newest, versions)
		}
		writeRevision(t, handler, w.primary, w.revision, true)
		w.revision++
	}
	if second := createProjectIssue(t, handler, eventsProject, "The events fixture's second issue", "A second issue the captures name."); second != eventsSecondIssue {
		t.Fatalf("the fixture's second issue is %s, want %s", second, eventsSecondIssue)
	}
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+w.primary, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the primary document: status=%d body=%s", read.Code, read.Body.String())
	}
	w.primaryName = decodeBody[struct {
		Name string `json:"name"`
	}](t, read).Name
	w.spare = createIssueDocument(t, handler, eventsIssue, "spare.md", "# Spare\n\n"+eventsFixtureText(eventsSeed("the spare document"), 2000)+"\n")

	uploaded := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+eventsProject+"/artifacts", map[string]any{
		"name": "events-fixture.md", "content": "# Project notes\n\n" + eventsFixtureText(eventsSeed("the project document"), 3000) + "\n",
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the project document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	w.document = decodeBody[artifactUploadResponse](t, uploaded).Artifact.ID

	openAsk := func(target string) string {
		t.Helper()
		response := sessionRequest(t, handler, http.MethodPost, target, map[string]any{
			"question": "Which of the two does the fixture keep?",
			"options":  []map[string]string{{"label": "The first"}, {"label": "The second"}},
			"actor":    sessionActor(),
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("open an ask at %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return decodeBody[model.Ask](t, response).ID
	}
	w.ask = openAsk("/api/v1/issues/" + eventsIssue + "/asks")
	w.documentAsk = openAsk("/api/v1/artifacts/" + w.document + "/asks")
	w.comment = createThreadComment(t, handler, eventsIssue, map[string]any{"body": "The fixture's comment.", "actor": sessionActor()}, "").ID
	documentComment := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+w.document+"/comments", map[string]any{
		"body": "The fixture's comment on the project document.", "actor": sessionActor(),
	})
	if documentComment.Code != http.StatusCreated {
		t.Fatalf("comment on the project document: status=%d body=%s", documentComment.Code, documentComment.Body.String())
	}
	w.documentComment = decodeBody[model.Comment](t, documentComment).ID
	w.message = createSessionIssueMessage(t, handler, eventsIssue, "The fixture's message.").ID
	return w
}

// settleEventsFixture ends everything the fixture's writes left running: the documents'
// settlements, the server's detached work and the event horizon.
func settleEventsFixture(t *testing.T, database *store.Store, served *server) {
	t.Helper()
	settlePendingDocuments(t, database, served)
	settleServed(t, served)
}

// eventTypeCounts is how many events of each type the log holds.
func eventTypeCounts(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select type, count(*)::int from events group by type`)
	if err != nil {
		t.Fatalf("count the events by type: %v", err)
	}
	counts := map[string]int{}
	for rows.Next() {
		var eventType string
		var count int
		if err := rows.Scan(&eventType, &count); err != nil {
			t.Fatalf("count the events by type: %v", err)
		}
		counts[eventType] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("count the events by type: %v", err)
	}
	return counts
}

// eventsScalar is the one value statement answers.
func eventsScalar[T any](t *testing.T, database *store.Store, what, statement string, arguments ...any) T {
	t.Helper()
	var value T
	if err := database.Pool.QueryRow(t.Context(), statement, arguments...).Scan(&value); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return value
}

// The fixture holds an event of every type Dispatch writes, read back from its database, and every
// type the fixture's captures and writers name is one of them, access_group.changed among them:
// the list is the inventory the bound and the reads tests stand on.
func TestTheEventsFixtureHoldsEveryEventType(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	fixture := writeEventsFixture(t, handler, database, served)

	held := eventTypeCounts(t, database)
	for _, eventType := range contracts.DispatchEventTypes {
		if held[eventType] == 0 {
			t.Errorf("the fixture holds no %s event: no capture of %v and no writer of eventsBuilders gives one", eventType, eventsCaptureDirectories)
		}
	}
	for _, eventType := range slices.Sorted(maps.Keys(fixture.named)) {
		if !slices.Contains(contracts.DispatchEventTypes, eventType) {
			t.Errorf("%s, which %s names, is no member of contracts.DispatchEventTypes", eventType, fixture.named[eventType])
		}
	}
	for _, eventType := range slices.Sorted(maps.Keys(held)) {
		if !slices.Contains(contracts.DispatchEventTypes, eventType) {
			t.Errorf("the broker wrote %d %s events into the fixture, a type contracts.DispatchEventTypes lacks", held[eventType], eventType)
		}
	}
	if _, named := fixture.named["access_group.changed"]; !named {
		t.Errorf("neither the captures nor the fixture's writers name access_group.changed, which access.groupChangeEvent appends")
	}
}

// eventsTableSize is pg_total_relation_size('events'): the heap with every column, the owner keys
// and the outbox columns included, its TOAST table and every index, the partial ones included.
func eventsTableSize(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return eventsScalar[int64](t, database, "the events table's size", `select pg_total_relation_size('events')`)
}

// Empty relations still allocate root and unfinished pages, so small batches need a page allowance.
func eventsAllowancePages(t *testing.T, database *store.Store) (pages, indexes int64) {
	t.Helper()
	var tables int64
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from pg_index i where i.indrelid in (c.oid, c.reltoastrelid)),
		       1 + (c.reltoastrelid <> 0)::int
		  from pg_class c where c.oid = 'events'::regclass`).Scan(&indexes, &tables); err != nil {
		t.Fatalf("read the events table's indexes, heap and TOAST table: %v", err)
	}
	return 2*indexes + tables, indexes
}

// emptyEvents empties events and both tables that reference it: project_access_changes and
// event_write_ids. It uses truncate events cascade. The bound test alone calls it, on
// the database newRegisteredTestServer opens for a test that passes no store (storetest.Open):
// that database is the test's own, so the truncate reaches no other test's events.
//
// The bound test measures each batch, and the production-shaped sequence, from an empty table
// because two writers update the event they appended in its own transaction, which leaves a dead
// version of the row: an ask.opened takes its own id into its payload (events.Broker.QueueAppend)
// and an approval's event takes the digest of the approved bytes (docs, approval_review.go). Once
// a read prunes a page of dead versions, later inserts take its space, and when a read does that
// depends on timing, so a batch appended to such a table extends the heap in one run and not in
// the next. A batch appended to an empty table reuses no space another batch freed, and its own
// dead versions cannot be pruned before its commit, so on one PostgreSQL major and one page size
// its growth follows from its own events alone. Those differ between runs only in the ids the
// server draws at random for the fixture's rows, each as long in every run. A batch of one type
// holds one payload under one owner, so the ids change no order among its index keys; the
// sequence mixes owners and payloads, and takes a few pages more or fewer with the order of those
// ids (eventBytesMeanBound).
func emptyEvents(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `truncate events cascade`); err != nil {
		t.Fatalf("empty the events table: %v", err)
	}
}

// Storage copies isolate relation growth after a route has supplied its payload.
func measureBatch(t *testing.T, f *eventsFixture, eventType string, p eventsPayload) int64 {
	t.Helper()
	figure := measureEventCopies(t, f, eventType, p, eventsBatch)
	return (figure.AllocatedBytes + int64(figure.Rows) - 1) / int64(figure.Rows)
}

type eventBytesFigure struct {
	Rows           int
	AllocatedBytes int64
	PayloadBytes   int64
	StoredBytes    int64
}

func measureEventCopies(t *testing.T, f *eventsFixture, eventType string, p eventsPayload, count int) eventBytesFigure {
	t.Helper()
	ctx := context.Background()
	event := f.event(t, eventType, p)
	emptyEvents(t, f.database)
	before := eventsTableSize(t, f.database)
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the batch of %s: %v", eventType, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for index := range count {
		if _, err := f.broker.Append(ctx, tx, event); err != nil {
			t.Fatalf("append event %d of the %s batch: %v", index, eventType, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the batch of %s: %v", eventType, err)
	}
	if held := eventTypeCounts(t, f.database); len(held) != 1 || held[eventType] != count {
		t.Fatalf("after the batch of %s, appended to an empty log, the log holds %v; want %d of %s and no other event", eventType, held, count, eventType)
	}
	figure := eventBytesFigure{Rows: count, AllocatedBytes: eventsTableSize(t, f.database) - before}
	if err := f.database.Pool.QueryRow(ctx, `
		select sum(octet_length(payload::text)), sum(pg_column_size(payload)) from events
	`).Scan(&figure.PayloadBytes, &figure.StoredBytes); err != nil {
		t.Fatalf("measure the %s payload bytes: %v", eventType, err)
	}
	t.Logf("events figure: source=storage-copies type=%s rows=%d allocated_bytes=%d payload_text_bytes=%d payload_stored_bytes=%d allocated_bytes_per_event=%.6f",
		eventType, figure.Rows, figure.AllocatedBytes, figure.PayloadBytes, figure.StoredBytes, float64(figure.AllocatedBytes)/float64(figure.Rows))
	return figure
}

// productionShape is the production-shaped sequence of new events: for each type of the sample
// that a writer at the head writes, its sampled count over eventsSampleDivisor, rounded and at
// least one, in an order a seeded shuffle gives.
func productionShape() (map[string]int, []string) {
	counts := map[string]int{}
	var sequence []string
	for _, eventType := range slices.Sorted(maps.Keys(productionEventSample)) {
		if _, retained := retainedEventTypes[eventType]; retained {
			continue
		}
		count := max(1, int(math.Round(float64(productionEventSample[eventType])/eventsSampleDivisor)))
		counts[eventType] = count
		for range count {
			sequence = append(sequence, eventType)
		}
	}
	rand.New(rand.NewPCG(7337, 2)).Shuffle(len(sequence), func(i, j int) { sequence[i], sequence[j] = sequence[j], sequence[i] })
	return counts, sequence
}

// measureProductionShape empties the events table (emptyEvents) and appends the production-shaped
// sequence through the broker, in one transaction that holds its owners' locks first, each event
// of a type with the next of the type's payloads as its writer builds them at the head: the
// fixture's payloads of the type, reviews in the head's shape, and for artifact.version each of
// the fixture's versions as docs.ArtifactVersionEventPayload builds it, with no diff. It reads
// back the events the table holds by type, and fails unless they are the sequence's own and no
// other, before it answers the bytes the sequence added and its length.
func measureProductionShape(t *testing.T, f *eventsFixture) (int64, int) {
	t.Helper()
	ctx := context.Background()
	counts, sequence := productionShape()
	written := map[string][]model.Event{}
	for eventType := range counts {
		for _, p := range f.payloads[eventType] {
			switch eventType {
			case "artifact.version":
				p = f.versionPayload(t, versionPartsOf(t, p))
			case "artifact.approved", "artifact.changes_requested":
				p = reviewPayload(t, eventType, p)
			}
			written[eventType] = append(written[eventType], f.event(t, eventType, p))
		}
		if len(written[eventType]) == 0 {
			t.Fatalf("the fixture holds no %s payload for the production-shaped sequence", eventType)
		}
	}
	emptyEvents(t, f.database)
	before := eventsTableSize(t, f.database)
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the production-shaped sequence: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := f.broker.LockOwners(ctx, tx,
		model.Event{IssueKey: new(eventsIssue)}, model.Event{ArtifactID: new(f.world.document)}, model.Event{ProjectKey: new(eventsProject)},
	); err != nil {
		t.Fatalf("lock the owners of the production-shaped sequence: %v", err)
	}
	next := map[string]int{}
	for _, eventType := range sequence {
		built := written[eventType]
		if _, err := f.broker.Append(ctx, tx, built[next[eventType]%len(built)]); err != nil {
			t.Fatalf("append a %s of the production-shaped sequence: %v", eventType, err)
		}
		next[eventType]++
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the production-shaped sequence: %v", err)
	}
	if held := eventTypeCounts(t, f.database); !maps.Equal(held, counts) {
		t.Fatalf("after the production-shaped sequence, appended to an empty log, the log holds %v; want its own %v and no other event", held, counts)
	}
	return eventsTableSize(t, f.database) - before, len(sequence)
}

// Captured payloads measure storage regressions, not execution of every active writer.
// The separate route tests exercise finite text boundaries and the named-version writer.
func TestTheBytesAnEventAddsStayWithinTheStatedBound(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	if _, err := database.Pool.Exec(t.Context(), `alter table events set (autovacuum_enabled = off, toast.autovacuum_enabled = off)`); err != nil {
		t.Fatalf("turn autovacuum off on events: %v", err)
	}
	fixture := writeEventsFixture(t, handler, database, served)
	settleEventsFixture(t, database, served)

	sampled := 0
	for _, count := range productionEventSample {
		sampled += count
	}
	if sampled != productionSampleEvents {
		t.Fatalf("productionEventSample's counts add up to %d, not the sample's %d events", sampled, productionSampleEvents)
	}
	for eventType := range productionEventSample {
		if !slices.Contains(contracts.DispatchEventTypes, eventType) {
			t.Errorf("productionEventSample names %s, no member of contracts.DispatchEventTypes", eventType)
		}
	}

	pages, indexes := eventsAllowancePages(t, database)
	t.Logf("events relations: the heap, its TOAST table and %d indexes (the table's own and its TOAST table's); the page-rounding allowance over all indexes is %d pages, %d bytes, over a batch from an empty table",
		indexes, pages, pages*eventsPageBytes)
	for _, eventType := range contracts.DispatchEventTypes {
		_, retained := retainedEventTypes[eventType]
		writer, written := eventTypeWriters[eventType]
		switch {
		case retained && written:
			t.Errorf("events: %s is both retained and written by %s", eventType, writer)
		case !retained && !written:
			t.Errorf("events: %s is in neither the retained table nor written by a writer this test names", eventType)
			continue
		}

		var payload eventsPayload
		if retained {
			largest, ok := largestPayload(t, fixture.payloads[eventType])
			if !ok {
				t.Fatalf("the fixture holds no %s payload", eventType)
			}
			payload = largest
		} else {
			payload = fixture.headPayload(t, eventType)
		}
		figure := measureBatch(t, fixture, eventType, payload)
		if retained {
			t.Logf("events bytes: fixture=captured type=%s rows=%d bytes_an_event=%d budget=none retained=true", eventType, eventsBatch, figure)
			continue
		}
		bound, stated := eventBytesBounds[eventType]
		if !stated {
			t.Logf("events bytes: type=%s bytes_an_event=%d bound=unstated", eventType, figure)
			t.Errorf("events: %s has no bound the handoff states (eventBytesBounds)", eventType)
			continue
		}
		t.Logf("events bytes: fixture=captured type=%s rows=%d bytes_an_event=%d fixture_budget=%d", eventType, eventsBatch, figure, bound)
		if figure > bound {
			t.Errorf("events: the captured %s storage fixture adds %d bytes per event, over its regression budget of %d; this budget is not a route-accepted payload cap", eventType, figure, bound)
		}
	}

	grown, length := measureProductionShape(t, fixture)
	mean := (grown + int64(length) - 1) / int64(length)
	t.Logf("events bytes: fixture=production-shaped rows=%d allocated_bytes=%d bytes_an_event=%d mean_budget=%d", length, grown, mean, eventBytesMeanBound)
	if mean > eventBytesMeanBound {
		t.Errorf("events: a new event of the production-shaped sequence adds %d bytes on average to the events table, over the mean of %d the handoff states", mean, eventBytesMeanBound)
	}
}

// eventsAnswer is one entry of a read of the fixture's old events: what names it (its event id, a
// row of the keyword table, the read itself) and its bytes as the read answered them.
type eventsAnswer struct {
	key   string
	bytes []byte
}

// oldEvents is what the reads test reads of the fixture's old events: the newest id among them,
// every event at or below which is one; the cut, after them and before any new write; and the
// windows of the live feed's replay, each a resume from its first id through its second.
type oldEvents struct {
	through int64
	cut     asof.Cut
	windows [][2]int64
}

// eventReplayWindows cuts the old events into resumes of the live feed that its bounds replay
// whole (maxLiveReplay events, maxLiveReplayBytes of encodings): at most 16 events, whose payloads
// total at most 128 KiB, so their encodings, trees and all, stay well inside a MiB.
func eventReplayWindows(t *testing.T, database *store.Store, through int64) [][2]int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select id, octet_length(payload::text) from events where id <= $1 order by id`, through)
	if err != nil {
		t.Fatalf("read the old events' sizes: %v", err)
	}
	var sizes [][2]int64
	for rows.Next() {
		var id, size int64
		if err := rows.Scan(&id, &size); err != nil {
			t.Fatalf("read the old events' sizes: %v", err)
		}
		sizes = append(sizes, [2]int64{id, size})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the old events' sizes: %v", err)
	}
	var windows [][2]int64
	from, count, total := int64(0), 0, int64(0)
	for index, event := range sizes {
		if count > 0 && (count == 16 || total+event[1] > 128<<10) {
			windows = append(windows, [2]int64{from, sizes[index-1][0]})
			from, count, total = sizes[index-1][0], 0, 0
		}
		count++
		total += event[1]
	}
	if count > 0 {
		windows = append(windows, [2]int64{from, sizes[len(sizes)-1][0]})
	}
	return windows
}

// readEventPages pages target from its start by after, limit at a time, as alice, and answers each
// old event the pages hold (an id at most through), in their order, by its id and its bytes.
// envelope says the route answers a v2 page, whose events are its items; position is what after
// counts, the event's id or its seq.
func readEventPages(t *testing.T, handler http.Handler, target string, limit int, envelope bool, position string, through int64) []eventsAnswer {
	t.Helper()
	var answers []eventsAnswer
	after := int64(0)
	for {
		page := fmt.Sprintf("%s?after=%d&limit=%d", target, after, limit)
		response := dispatchRequest(t, handler, http.MethodGet, page, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%.600s", page, response.Code, response.Body.String())
		}
		var items []json.RawMessage
		if envelope {
			items = decodeBody[struct {
				Items []json.RawMessage `json:"items"`
			}](t, response).Items
		} else {
			items = decodeBody[[]json.RawMessage](t, response)
		}
		for _, item := range items {
			var key struct {
				ID  int64 `json:"id"`
				Seq int64 `json:"seq"`
			}
			if err := json.Unmarshal(item, &key); err != nil {
				t.Fatalf("GET %s: an item that names no id: %v", page, err)
			}
			if key.ID <= through {
				answers = append(answers, eventsAnswer{key: "event " + strconv.FormatInt(key.ID, 10), bytes: item})
			}
			after = key.ID
			if position == "seq" {
				after = key.Seq
			}
		}
		if len(items) < limit {
			return answers
		}
	}
}

// readOldEvents takes every read of the fixture's old events the reads test compares, from the
// server handler serves and its database: the event log's pages, each owner's, v1 and v2, the live
// feed's replay of each window, the issue read at the cut, each ask's edit history, and a keyword
// fill run from an empty cursor.
func readOldEvents(t *testing.T, handler http.Handler, served *server, database *store.Store, world eventsWorld, old oldEvents) map[string][]eventsAnswer {
	t.Helper()
	reads := map[string][]eventsAnswer{
		"GET /api/v1/events/log":                              readEventPages(t, handler, "/api/v1/events/log", maxEventReplay, false, "id", old.through),
		"GET /api/v2/events":                                  readEventPages(t, handler, "/api/v2/events", maxEventReplay, true, "id", old.through),
		"GET /api/v1/artifacts/{the project document}/events": readEventPages(t, handler, "/api/v1/artifacts/"+world.document+"/events", maxEventPage, false, "seq", old.through),
		"GET /api/v2/artifacts/{the project document}/events": readEventPages(t, handler, "/api/v2/artifacts/"+world.document+"/events", maxEventPage, true, "seq", old.through),
	}
	cutHandler := http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		request = request.Clone(request.Context())
		target := *request.URL
		query := target.Query()
		query.Set("as_of", old.cut.String())
		target.RawQuery = query.Encode()
		request.URL = &target
		handler.ServeHTTP(w, request)
	})
	reads["GET /api/v1/events/log at the cut"] = readEventPages(t, cutHandler, "/api/v1/events/log", maxEventReplay, false, "id", old.through)
	for _, key := range []string{eventsIssue, eventsSecondIssue} {
		reads["GET /api/v1/issues/"+key+"/events"] = readEventPages(t, handler, "/api/v1/issues/"+key+"/events", maxEventPage, false, "seq", old.through)
		reads["GET /api/v2/issues/"+key+"/events"] = readEventPages(t, handler, "/api/v2/issues/"+key+"/events", maxEventPage, true, "seq", old.through)
	}

	var replayed []eventsAnswer
	for _, window := range old.windows {
		replay, err := served.replayThrough(t.Context(), window[0], window[1], true, -1)
		if err != nil {
			t.Fatalf("replay the live feed from %d through %d: %v", window[0], window[1], err)
		}
		if !replay.complete || len(replay.events) == 0 {
			t.Fatalf("the live feed's replay from %d through %d sent %d events (complete %t); the window is past its bounds", window[0], window[1], len(replay.events), replay.complete)
		}
		for _, event := range replay.events {
			replayed = append(replayed, eventsAnswer{key: "event " + strconv.FormatInt(event.Event.ID, 10), bytes: event.Encoded})
		}
	}
	reads["the live feed's replay from a cursor"] = replayed

	atTheCut := withAsOf(t, "/api/v1/issues/"+eventsIssue, old.cut)
	issue := dispatchRequest(t, handler, http.MethodGet, atTheCut, nil, "alice")
	if issue.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%.600s", atTheCut, issue.Code, issue.Body.String())
	}
	reads["GET "+atTheCut] = []eventsAnswer{{key: "the issue at the cut", bytes: issue.Body.Bytes()}}

	for name, ask := range map[string]string{"the issue's ask": world.ask, "the project document's ask": world.documentAsk} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/asks/%s: status=%d body=%.600s", ask, response.Code, response.Body.String())
		}
		edits := decodeBody[struct {
			Edits []json.RawMessage `json:"edits"`
		}](t, response).Edits
		// Each rewording is an entry of its own; an ask no old event rewords answers its empty
		// history as one.
		history := []eventsAnswer{{key: "no edit", bytes: []byte("[]")}}
		if len(edits) > 0 {
			history = history[:0]
		}
		for index, edit := range edits {
			history = append(history, eventsAnswer{key: "edit " + strconv.Itoa(index), bytes: edit})
		}
		reads["the edit history of "+name+" (GET /api/v1/asks/{id})"] = history
	}

	for _, statement := range []string{`delete from search_text_versions`, `delete from search_text_versions_fill`} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("empty the keyword fill (%s): %v", statement, err)
		}
	}
	if err := textversions.FillToHorizon(t.Context(), database, events.NewHorizon(database.Pool)); err != nil {
		t.Fatalf("fill the keyword table from an empty cursor: %v", err)
	}
	var rows []eventsAnswer
	for _, row := range keywordTableRows(t, database, old.through) {
		rows = append(rows, eventsAnswer{key: "row " + strconv.Itoa(len(rows)), bytes: []byte(row)})
	}
	reads["the keyword fill from an empty cursor"] = rows
	fillTextVersionsPast(t, database, old.cut)
	for _, word := range []string{"fixture", "eventwriterquartz"} {
		target := withAsOf(t, "/api/v1/search/results?q="+word+"&keywords_only=true", old.cut)
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%.600s", target, response.Code, response.Body.String())
		}
		answer := decodeBody[struct {
			Total   int               `json:"total"`
			Results []json.RawMessage `json:"results"`
		}](t, response)
		raw, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		reads["the keyword HTTP read at the cut for "+word] = []eventsAnswer{{key: word, bytes: raw}}
	}
	for _, target := range []string{
		"/api/v1/artifacts/" + world.primary,
		"/api/v1/artifacts/" + world.primary + "/versions/" + strconv.Itoa(eventsScalar[int](t, database,
			"the newest stored document version at the cut", `select max(number) from artifact_versions where artifact_id = $1 and created_at <= $2`, world.primary, old.cut.Time())),
	} {
		at := withAsOf(t, target, old.cut)
		response := dispatchRequest(t, handler, http.MethodGet, at, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%.600s", at, response.Code, response.Body.String())
		}
		reads["GET "+at] = []eventsAnswer{{key: "the document at the cut", bytes: response.Body.Bytes()}}
	}
	return reads
}

// requireSameReads fails for each read whose answer of the old events got differs from want's: in
// how many it names, in their ids or order, or in their bytes.
func requireSameReads(t *testing.T, when string, want, got map[string][]eventsAnswer) {
	t.Helper()
	for _, read := range slices.Sorted(maps.Keys(want)) {
		wanted, answered := want[read], got[read]
		if len(wanted) == 0 {
			t.Errorf("%s answers nothing of the fixture's old events; the comparison needs them", read)
		}
		if len(answered) != len(wanted) {
			t.Errorf("%s, %s: %d entries of the old events; want the %d it answered before the new writes", when, read, len(answered), len(wanted))
			continue
		}
		for index := range wanted {
			switch {
			case answered[index].key != wanted[index].key:
				t.Errorf("%s, %s: entry %d is %s; want %s, as before the new writes", when, read, index, answered[index].key, wanted[index].key)
			case !bytes.Equal(answered[index].bytes, wanted[index].bytes):
				t.Errorf("%s, %s: %s answers\n\t%.600s\nwant, as before the new writes,\n\t%.600s", when, read, wanted[index].key, answered[index].bytes, wanted[index].bytes)
			}
		}
	}
}

// newestVersion is the number of the newest version of the document id, as alice reads it.
func newestVersion(t *testing.T, handler http.Handler, id string) int {
	t.Helper()
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+id, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read the document %s: status=%d body=%s", id, read.Code, read.Body.String())
	}
	newest := 0
	for _, version := range decodeBody[model.Artifact](t, read).Versions {
		newest = max(newest, version.Number)
	}
	return newest
}

// writeRevision writes a version of the document id through POST /api/v1/artifacts/{id}/edits as
// the session sessionActor names, moving its "Revision N." line from revision to the next, named
// with a summary where named says so.
func writeRevision(t *testing.T, handler http.Handler, id string, revision int, named bool) {
	t.Helper()
	body := map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": fmt.Sprintf("Revision %d.", revision), "with": fmt.Sprintf("Revision %d.", revision+1)}},
		"actor": sessionActor(),
	}
	if named {
		body["summary"] = fmt.Sprintf("Revision %d", revision+1)
	}
	if response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/edits", body); response.Code != http.StatusOK {
		t.Fatalf("write revision %d of the document %s: status=%d body=%s", revision+1, id, response.Code, response.Body.String())
	}
}

// New writes go through the routes; broker-authored captures remain historical replay inputs.
func (f *eventsFixture) writeAgain(t *testing.T, handler http.Handler) {
	t.Helper()
	for _, p := range slices.Clone(f.payloads["artifact.version"]) {
		parts := versionPartsOf(t, p)
		writeRevision(t, handler, f.world.primary, f.world.revision, parts.version.Named)
		f.world.revision++
	}
	capped := func(words ...string) string {
		return eventsFixtureText(eventsSeed(words...), contracts.DispatchEventBodyMax)
	}
	createThreadComment(t, handler, eventsIssue, map[string]any{"body": "eventwriterquartz " + capped("a comment again")[len("eventwriterquartz "):], "actor": sessionActor()}, "")
	if response := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+f.world.document+"/comments", map[string]any{
		"body": capped("a document comment again"), "actor": sessionActor(),
	}); response.Code != http.StatusCreated {
		t.Fatalf("comment on the project document again: status=%d body=%s", response.Code, response.Body.String())
	}
	createSessionIssueMessage(t, handler, eventsIssue, capped("a message again"))
	writeEventTextRoutes(t, handler, f.database, "ascii", false)
}

// Every read of an event written before the rule answers the same IDs, in the same order, with the
// same bytes, before new writes are made under the rule, after them, and on a restore of the
// database: the event log's pages, an issue's and a project document's, v1 and v2, the live feed's
// replay from a cursor, an issue read at a cut before the new writes, each ask's edit history, and
// the keyword fill run from an empty cursor. The comparison reads the old events' entries alone:
// the new writes add entries, and an old event's id is at most the newest old one. No event row is
// deleted.
func TestEveryReadOfAnOldEventAnswersTheSameAfterTheRuleAndARestore(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	fixture := writeEventsFixture(t, handler, database, served)
	settleEventsFixture(t, database, served)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	through := eventsScalar[int64](t, database, "the newest old event's id", `select max(id) from events`)
	oldCount := eventsScalar[int64](t, database, "the old events' count", `select count(*) from events`)
	old := oldEvents{through: through, cut: cut, windows: eventReplayWindows(t, database, through)}
	before := readOldEvents(t, handler, served, database, fixture.world, old)
	for _, read := range slices.Sorted(maps.Keys(before)) {
		t.Logf("events reads: %s answers %d entries of the %d old events", read, len(before[read]), oldCount)
	}

	fixture.writeAgain(t, handler)
	fixture.writeNamedProducerCases(t, handler, served)
	settleEventsFixture(t, database, served)
	after := readOldEvents(t, handler, served, database, fixture.world, old)
	requireSameReads(t, "after the new writes", before, after)
	requireOldEventsKept := func(database *store.Store, where string) {
		t.Helper()
		if kept := eventsScalar[int64](t, database, "the old events' count", `select count(*) from events where id <= $1`, through); kept != oldCount {
			t.Errorf("%s the log holds %d of the %d old events; want none deleted", where, kept, oldCount)
		}
	}
	requireOldEventsKept(database, "after the new writes")
	if newer := eventsScalar[int64](t, database, "the new events' count", `select count(*) from events where id > $1`, through); newer == 0 {
		t.Errorf("the new writes appended no event")
	}
	currentCut := databaseCut(t, database)
	awaitDatabasePast(t, database, currentCut.Time())
	currentThrough := eventsScalar[int64](t, database, "the newest new event's id", `select max(id) from events`)
	current := oldEvents{through: currentThrough, cut: currentCut, windows: eventReplayWindows(t, database, currentThrough)}
	currentReads := readOldEvents(t, handler, served, database, fixture.world, current)
	fixture.addProducerReadAnswers(t, handler, current, currentReads)
	fixture.requireProducerReadIDs(t, currentReads)
	requireNewNamedEventReads(t, currentReads, through)
	if newRows := eventsScalar[int64](t, database, "the new keyword versions", `select count(*) from search_text_versions where event_id > $1`, through); newRows == 0 {
		t.Error("the keyword fill read no newly written event")
	}
	keyword := currentReads["the keyword HTTP read at the cut for eventwriterquartz"]
	if len(keyword) != 1 || !bytes.Contains(keyword[0].bytes, []byte("eventwriterquartz")) {
		t.Error("the keyword HTTP read did not find the newly written comment")
	}
	newTypes := map[string]int{}
	rows, err := database.Pool.Query(t.Context(), `select type, count(*)::int from events where id > $1 group by type`, through)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var eventType string
		var count int
		if err := rows.Scan(&eventType, &count); err != nil {
			t.Fatal(err)
		}
		newTypes[eventType] = count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, eventType := range []string{
		"artifact.version", "comment.created", "comment.edited", "comment.resolved", "comment.reopened", "comment.deleted",
		"suggestion.rejected", "ask.opened", "ask.edited", "ask.answered", "ask.resolved",
		"message.created", "message.answered", "message.edited", "message.deleted",
	} {
		if newTypes[eventType] == 0 {
			t.Errorf("the actual new routes wrote no %s event", eventType)
		}
	}
	t.Logf("events real writers: exercised_types=%d active_inventory_types=%d counts=%v (the remaining types have capture replay, not writer-execution proof)", len(newTypes), len(eventTypeWriters), newTypes)

	restored := storetest.Restore(t, database)
	restoredHandler, _, _, restoredServed := newRegisteredTestServer(t, testServerOptions{store: restored})
	requireOldEventsKept(restored, "on the restored database")
	again := readOldEvents(t, restoredHandler, restoredServed, restored, fixture.world, old)
	requireSameReads(t, "on the restored database", before, again)
	currentAgain := readOldEvents(t, restoredHandler, restoredServed, restored, fixture.world, current)
	fixture.addProducerReadAnswers(t, restoredHandler, current, currentAgain)
	fixture.requireProducerReadIDs(t, currentAgain)
	requireSameReads(t, "new and old events on the restored database", currentReads, currentAgain)
	requireNewNamedEventReads(t, currentAgain, through)
}

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
)

// legionWakeFixture is packages/contracts/fixtures/legion-wake-envelopes.json, read from this
// package's directory: the two copies of each project wake kind as the listener stores them, for
// the Legion daemon's future tests of its decode of a project's wake subject (its README names the
// test that writes it).
const legionWakeFixture = "../../../contracts/fixtures/legion-wake-envelopes.json"

// legionWakeFixtureCopy is one stored copy of a wake report: the subject that stores it, its
// stream message id and its envelope as stored.
type legionWakeFixtureCopy struct {
	Subject         string          `json:"subject"`
	StreamMessageID string          `json:"stream_message_id"`
	Envelope        json.RawMessage `json:"envelope"`
}

// legionWakeFixtureEntry is one project wake kind's two copies.
type legionWakeFixtureEntry struct {
	Shared  legionWakeFixtureCopy `json:"shared"`
	Project legionWakeFixtureCopy `json:"project"`
}

// wakeFixtureMadeNew stands in the comparison for each part of a wake report that the report makes
// new: the last segment of its key, what is made of the key (its event id), its trace id and its
// time.
const wakeFixtureMadeNew = "<made new by each report>"

// wakeFixtureKeyForm is key, a wake report's key (its shared copy's stream message id and its
// dedupe key), with its last segment written as wakeFixtureMadeNew. That segment is what each
// report makes new: a new id for the route's role wake (freshWakeID), the dedupe key of its
// message for an agent wake (agentWakeID), which for the fixture's message holds no dot, and the
// time of its interval for a followed-topic wake (followedWakeID). The rest is the form the
// listener gives the key of each kind, and the comparison holds it.
func wakeFixtureKeyForm(t *testing.T, key string) string {
	t.Helper()
	last := strings.LastIndexByte(key, '.')
	if last < 0 {
		t.Fatalf("the wake key %q has no segment after a dot, which each report makes new", key)
	}
	return key[:last+1] + wakeFixtureMadeNew
}

// wakeFixtureMsgIDForms is the stream message ids of entry's two copies in the key's form
// (wakeFixtureKeyForm): the shared copy's is the report's key in that form, and the project copy's
// is that form followed by what the project copy's id adds to the key, the subject that
// bus.ForwardMsgID appends, as requireWakeFixtureEntry holds.
func wakeFixtureMsgIDForms(t *testing.T, entry legionWakeFixtureEntry) (shared, project string) {
	t.Helper()
	key := entry.Shared.StreamMessageID
	added, ok := strings.CutPrefix(entry.Project.StreamMessageID, key)
	if !ok {
		t.Fatalf("the project copy's msg id %q does not begin with the shared copy's %q", entry.Project.StreamMessageID, key)
	}
	form := wakeFixtureKeyForm(t, key)
	return form, form + added
}

// wakeFixtureFields is raw, a stored envelope, decoded with each field a report makes new written
// as wakeFixtureMadeNew: the event id and the source event id, which are made of the report's key
// (rolenotice.KeyedEventID), the trace id, issued_at, and its payload's at, the payload decoded. Its dedupe
// key, the report's key, is written in the key's form (wakeFixtureKeyForm).
func wakeFixtureFields(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode the envelope %s: %v", raw, err)
	}
	for _, field := range []string{"event_id", "source_event_id", "trace_id", "issued_at"} {
		if _, ok := fields[field]; ok {
			fields[field] = wakeFixtureMadeNew
		}
	}
	key, ok := fields["dedupe_key"].(string)
	if !ok {
		t.Fatalf("the envelope %s carries no dedupe key", raw)
	}
	fields["dedupe_key"] = wakeFixtureKeyForm(t, key)
	text, _ := fields["payload"].(string)
	var payload map[string]any
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode the payload %q: %v", text, err)
	}
	if _, ok := payload["at"]; ok {
		payload["at"] = wakeFixtureMadeNew
	}
	fields["payload"] = payload
	return fields
}

// requireWakeFixtureEntry fails the test unless entry is two copies of one report as the listener
// stores them: the shared copy on the shared wake subject under its key, the envelope's dedupe
// key, with the event id made of it (rolenotice.KeyedEventID) as its event and source event ids, the project
// copy on project A's subject under that key with its subject appended (bus.ForwardMsgID), each
// envelope's topic the subject that stores it, issued_at the payload's at, and the two one envelope
// but for their topics.
func requireWakeFixtureEntry(t *testing.T, what string, entry legionWakeFixtureEntry) {
	t.Helper()
	if entry.Shared.Subject != bus.LegionWakeTopic || entry.Project.Subject != wakeRowProjectSubject {
		t.Errorf("%s: the copies are on %s and %s, want %s and %s", what, entry.Shared.Subject, entry.Project.Subject, bus.LegionWakeTopic, wakeRowProjectSubject)
	}
	var shared, project contracts.Envelope
	if err := json.Unmarshal(entry.Shared.Envelope, &shared); err != nil {
		t.Fatalf("%s: decode the shared copy: %v", what, err)
	}
	if err := json.Unmarshal(entry.Project.Envelope, &project); err != nil {
		t.Fatalf("%s: decode the project copy: %v", what, err)
	}
	key := entry.Shared.StreamMessageID
	if shared.DedupeKey != key || shared.EventID != rolenotice.KeyedEventID(key) || shared.SourceEventID != shared.EventID {
		t.Errorf("%s: the shared copy carries dedupe key %q, event %s and source event %s under msg id %q; want the msg id, and the event id made of it as both",
			what, shared.DedupeKey, shared.EventID, shared.SourceEventID, key)
	}
	if want := bus.ForwardMsgID(key, entry.Project.Subject); entry.Project.StreamMessageID != want {
		t.Errorf("%s: the project copy's msg id is %q, want %q", what, entry.Project.StreamMessageID, want)
	}
	if shared.Topic != entry.Shared.Subject || project.Topic != entry.Project.Subject {
		t.Errorf("%s: the copies carry topics %s and %s, want the subjects that store them", what, shared.Topic, project.Topic)
	}
	var payload wakeReport
	if err := json.Unmarshal([]byte(shared.Payload), &payload); err != nil || payload.At != shared.IssuedAt {
		t.Errorf("%s: the payload %s (%v) is dated otherwise than the envelope's issued_at %d", what, shared.Payload, err, shared.IssuedAt)
	}
	if !reflect.DeepEqual(envelopeButTopic(t, entry.Shared.Envelope), envelopeButTopic(t, entry.Project.Envelope)) {
		t.Errorf("%s: the copies differ but for their topic:\nshared:  %s\nproject: %s", what, entry.Shared.Envelope, entry.Project.Envelope)
	}
}

// TestTheProjectWakeFixtureIsTheListenersEnvelope builds each project wake kind from fixed inputs
// on an in-process server, through the listener's own producers - the role wake of a role publish
// no session holds (role legion-acme-acme-1-reviewer), the durable's agent wake and the
// followed-topic wake of session fixture-session, whose registry entry names acme, the second for a
// message on notifications.team.fixture - and holds both stored copies of each, subject, stream
// message id and envelope, to packages/contracts/fixtures/legion-wake-envelopes.json, field by
// field, but for the parts each report makes new: the stream message ids and the dedupe key in the
// key's form (wakeFixtureMsgIDForms, wakeFixtureKeyForm), and the other fields as
// wakeFixtureFields writes them. With -update it writes the file from what it built.
func TestTheProjectWakeFixtureIsTheListenersEnvelope(t *testing.T) {
	t.Parallel()
	const role, sessionID, topic = "legion-acme-acme-1-reviewer", "fixture-session", "notifications.team.fixture"
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	rig.agentOf(t, sessionID, wakeRowProject)
	if status, body := rig.publishToRole(t, role); status != http.StatusNotFound {
		t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
	}
	awaitNoWakeInFlight(t, rig.deps.wakes)
	handler := durableTestHandler(t, rig.cfg())
	handFollowedMessage(t, client, handler, rig.store(t, listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "fixture-agent-message")))
	putWakeFollower(t, rig.harness, sessionID, topic, true)
	handFollowedMessage(t, client, handler, rig.store(t, listenerTestEnvelope(topic, "fixture-followed-message")))

	built := map[string]legionWakeFixtureEntry{}
	for kind, name := range map[string]string{wakeKindRole: role, wakeKindAgent: sessionID, wakeKindFollowed: sessionID} {
		copies := storedWakeCopies(t, client, kind, name)
		shared, project := copies[bus.LegionWakeTopic], copies[wakeRowProjectSubject]
		if len(shared) != 1 || len(project) != 1 {
			t.Fatalf("the %s wake is stored as %v, want one copy on %s and one on %s", kind, copies, bus.LegionWakeTopic, wakeRowProjectSubject)
		}
		entry := legionWakeFixtureEntry{
			Shared:  legionWakeFixtureCopy{Subject: shared[0].subject, StreamMessageID: shared[0].msgID, Envelope: shared[0].data},
			Project: legionWakeFixtureCopy{Subject: project[0].subject, StreamMessageID: project[0].msgID, Envelope: project[0].data},
		}
		requireWakeFixtureEntry(t, "the "+kind+" wake the listener stored", entry)
		built[kind] = entry
	}
	if *update {
		encoded, err := json.MarshalIndent(built, "", "  ")
		if err != nil {
			t.Fatalf("encode the fixture: %v", err)
		}
		if err := os.WriteFile(legionWakeFixture, append(encoded, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", legionWakeFixture, err)
		}
		return
	}

	raw, err := os.ReadFile(legionWakeFixture)
	if err != nil {
		t.Fatalf("read the fixture %s: %v", legionWakeFixture, err)
	}
	var fixture map[string]legionWakeFixtureEntry
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture %s: %v", legionWakeFixture, err)
	}
	if len(fixture) != len(built) {
		t.Errorf("the fixture holds the kinds of %d wakes, want the %d project wake kinds", len(fixture), len(built))
	}
	for kind, entry := range built {
		held, found := fixture[kind]
		if !found {
			t.Errorf("the fixture holds no %s wake", kind)
			continue
		}
		requireWakeFixtureEntry(t, "the fixture's "+kind+" wake", held)
		listenerShared, listenerProject := wakeFixtureMsgIDForms(t, entry)
		fileShared, fileProject := wakeFixtureMsgIDForms(t, held)
		for _, pair := range []struct {
			copy                     string
			listener, file           legionWakeFixtureCopy
			listenerMsgID, fileMsgID string
		}{
			{"shared", entry.Shared, held.Shared, listenerShared, fileShared},
			{"project", entry.Project, held.Project, listenerProject, fileProject},
		} {
			if pair.listener.Subject != pair.file.Subject {
				t.Errorf("the %s wake's %s copy is on %s, and the fixture's on %s", kind, pair.copy, pair.listener.Subject, pair.file.Subject)
			}
			if pair.listenerMsgID != pair.fileMsgID {
				t.Errorf("the %s wake's %s copy is stored under msg id %q and the fixture's under %q: they differ in more than the part each report makes new (%q against %q)",
					kind, pair.copy, pair.listener.StreamMessageID, pair.file.StreamMessageID, pair.listenerMsgID, pair.fileMsgID)
			}
			if listener, file := wakeFixtureFields(t, pair.listener.Envelope), wakeFixtureFields(t, pair.file.Envelope); !reflect.DeepEqual(listener, file) {
				t.Errorf("the %s wake's %s copy differs from the fixture's but for the parts each report makes new:\nlistener: %v\nfixture:  %v",
					kind, pair.copy, listener, file)
			}
		}
	}
}

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The clean stop, DELETE /v1/sessions/<session_id>, removes the session's live registration as the
// conditions it names say, under each condition alone, both, or none, and removes nothing else:
// the session's interest row stands, and so do its 30-day known-session record and that record's
// topics, with last_seen moved to the stop where the registration went
// (session.KnownSessions.TouchWithin) and left where it stayed. So a publish on a topic the session
// followed still counts it once its interest row is gone too, from the record alone, and counts it
// connected only where its registration stayed. The rows are the conditions of the stop: none; the
// client instance that registered; another client instance; a moment at the registration; a
// moment before it; both, matching; both, with another instance; both, with the moment before.
// The record is read from the known-session bucket's leader (session.KnownSessions.Read), so a
// stop that deletes it fails its row whatever this listener's copy still holds. The known-session
// store's clock moves a minute before each stop, and the session registry's stands where the rig
// built it (listenerDeliveryHarness.sessionClock), so every registration stays live unless the
// stop removed it. Control: a clean stop under both conditions that also deletes the
// known-session record fails the row "both, matching".
func TestACleanStopUnderEachConditionKeepsTheKnownSessionRecord(t *testing.T) {
	t.Parallel()
	rig := newRecipientRig(t)
	const (
		registered     = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
		another        = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		instanceReason = "the registration belongs to another client instance"
		laterReason    = "the registration was written after the moment the delete belongs to"
	)
	// The if_not_registered_after of a row's stop, against the moment the registration was written
	// (session.SessionEntry.UpdatedAt): none, that very moment, a millisecond after it, or a
	// millisecond before it.
	const (
		noMoment = iota
		atTheRegistration
		afterTheRegistration
		beforeTheRegistration
	)
	for i, tc := range []struct {
		name string
		// instance is the client_instance_id the stop names, "" for none, and moment its
		// if_not_registered_after.
		instance string
		moment   int
		deleted  bool
		// reason is what a stop that keeps the registration answers.
		reason string
	}{
		{"no condition", "", noMoment, true, ""},
		{"the client instance that registered", registered, noMoment, true, ""},
		{"another client instance", another, noMoment, false, instanceReason},
		{"a moment at the registration", "", atTheRegistration, true, ""},
		{"a moment before the registration", "", beforeTheRegistration, false, laterReason},
		{"both, matching", registered, afterTheRegistration, true, ""},
		{"both, with another client instance", another, atTheRegistration, false, instanceReason},
		{"both, with the moment before the registration", registered, beforeTheRegistration, false, laterReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessionID := fmt.Sprintf("ses_clean_stop_%d", i)
			topic := fmt.Sprintf("notifications.team.clean-stop-%d", i)
			rig.knownSessionRig.register(t, sessionID, map[string]any{
				"topics":             []string{topic},
				"title":              "a session that stops",
				"client_instance_id": registered,
			})
			registration := rig.entry(t, sessionID)
			before := knownRecordAtTheLeader(t, rig.known, sessionID)
			if !slices.Contains(before.Topics, topic) {
				t.Fatalf("the registration's known-session record follows %v, want %s among them", before.Topics, topic)
			}

			query := url.Values{}
			if tc.instance != "" {
				query.Set("client_instance_id", tc.instance)
			}
			switch tc.moment {
			case atTheRegistration:
				query.Set("if_not_registered_after", strconv.FormatInt(registration.UpdatedAt, 10))
			case afterTheRegistration:
				query.Set("if_not_registered_after", strconv.FormatInt(registration.UpdatedAt+1, 10))
			case beforeTheRegistration:
				query.Set("if_not_registered_after", strconv.FormatInt(registration.UpdatedAt-1, 10))
			}
			rig.clock.Advance(time.Minute)
			answer := stopSession(t, rig.mux, sessionID, query.Encode())
			awaitConsumerDeletes(t, rig.deps.consumers, "the reads after the stop of "+sessionID)

			if len(query) == 0 {
				if answer.Body.Len() != 0 {
					t.Errorf("the stop naming no condition answered %s, want no body", answer.Body.String())
				}
			} else {
				var stopped listenerwire.DeleteSessionResponse
				if err := json.Unmarshal(answer.Body.Bytes(), &stopped); err != nil {
					t.Fatalf("decode the stop's answer %s: %v", answer.Body.String(), err)
				}
				if stopped.Deleted == nil || *stopped.Deleted != tc.deleted || stopped.Reason != tc.reason {
					t.Errorf("the stop ?%s answered %s, want deleted %t with reason %q", query.Encode(), answer.Body.String(), tc.deleted, tc.reason)
				}
			}

			entry, err := rig.deps.sessions.Refresh(testwait.Context(t), sessionID)
			switch {
			case tc.deleted && !errors.Is(err, nats.ErrKeyNotFound):
				t.Errorf("the session bucket answers %+v (%v) for %s after the stop, want the registration gone", entry, err, sessionID)
			case !tc.deleted && (err != nil || entry.ClientInstanceID != registered || entry.UpdatedAt != registration.UpdatedAt):
				t.Errorf("the session bucket answers %+v (%v) for %s after the stop, want the registration of %s at %d kept as it was",
					entry, err, sessionID, registered, registration.UpdatedAt)
			}
			if interest, cached := rig.harness.registry.CachedInterest(sessionID); !cached || !slices.Contains(interest.Topics, topic) {
				t.Errorf("the interest row of %s after the stop is %+v (held: %t), want it standing with %s", sessionID, interest, cached, topic)
			}

			after := knownRecordAtTheLeader(t, rig.known, sessionID)
			if !slices.Equal(after.Topics, before.Topics) {
				t.Errorf("the known-session record follows %v after the stop, want the registration's %v", after.Topics, before.Topics)
			}
			wantSeen := before.LastSeen
			if tc.deleted {
				wantSeen = rig.clock.Now().UnixMilli()
			}
			if after.LastSeen != wantSeen {
				t.Errorf("the known-session record's last_seen is %d after the stop, want %d (the registration's %d, the stop's clock %d)",
					after.LastSeen, wantSeen, before.LastSeen, rig.clock.Now().UnixMilli())
			}

			rig.removeInterest(t, sessionID)
			connected := 1
			if tc.deleted {
				connected = 0
			}
			assertCounts(t, rig.publish(t, topic, "clean-stop-"+strconv.Itoa(i)), 1, connected)
		})
	}
}

// A conditional stop judges its condition on the live revision it would delete before it touches
// the known-session record: a stop that keeps the registration - another client instance's, or a
// moment before the registration - answers 200 with deleted false and its reason, as before the
// stop copied the live scope, however the record reads, and leaves the record as it was, at the
// same revision. Rows run over a malformed record, a value no reader decodes, and over the
// registration's own readable record, on which a copy made before the condition would write the
// live entry's scope and admission token and move the record's revision. Control: a stop whose
// condition admits the registration deletes it, over the malformed record too, which the copy
// reads as no record and leaves as it is.
func TestAConditionalStopThatKeepsTheRegistrationReadsNoKnownRecord(t *testing.T) {
	t.Parallel()
	rig := newRecipientRig(t)
	const registered, another = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a", "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	const malformedValue = "not a known-session record"
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.KnownSessionBucket, err)
	}
	for i, tc := range []struct {
		name      string
		malformed bool
		instance  string
		before    bool
		deleted   bool
		reason    string
	}{
		{"another client instance, a malformed record", true, another, false, false, "the registration belongs to another client instance"},
		{"a moment before the registration, a malformed record", true, "", true, false, "the registration was written after the moment the delete belongs to"},
		{"another client instance, a readable record", false, another, false, false, "the registration belongs to another client instance"},
		{"a moment before the registration, a readable record", false, "", true, false, "the registration was written after the moment the delete belongs to"},
		{"control: the client instance that registered, a malformed record", true, registered, false, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessionID := fmt.Sprintf("ses_malformed_stop_%d", i)
			rig.knownSessionRig.register(t, sessionID, map[string]any{"client_instance_id": registered})
			registration := rig.entry(t, sessionID)
			if tc.malformed {
				if _, err := kv.Put(sessionID, []byte(malformedValue)); err != nil {
					t.Fatalf("write a malformed known-session record: %v", err)
				}
			}
			held, err := kv.Get(sessionID)
			if err != nil {
				t.Fatalf("read the known-session record before the stop: %v", err)
			}
			query := url.Values{}
			if tc.instance != "" {
				query.Set("client_instance_id", tc.instance)
			}
			if tc.before {
				query.Set("if_not_registered_after", strconv.FormatInt(registration.UpdatedAt-1, 10))
			}
			answer := stopSession(t, rig.mux, sessionID, query.Encode())
			awaitConsumerDeletes(t, rig.deps.consumers, "the reads after the stop of "+sessionID)
			var stopped listenerwire.DeleteSessionResponse
			if err := json.Unmarshal(answer.Body.Bytes(), &stopped); err != nil || answer.Code != 200 {
				t.Fatalf("the stop ?%s answered %d %s (%v), want 200 with deleted %t", query.Encode(), answer.Code, answer.Body.String(), err, tc.deleted)
			}
			if stopped.Deleted == nil || *stopped.Deleted != tc.deleted || stopped.Reason != tc.reason {
				t.Errorf("the stop ?%s answered %s, want deleted %t with reason %q", query.Encode(), answer.Body.String(), tc.deleted, tc.reason)
			}
			after, err := kv.Get(sessionID)
			switch {
			case err != nil:
				t.Errorf("read the known-session record after the stop: %v", err)
			case tc.malformed && string(after.Value()) != malformedValue:
				t.Errorf("the known-session record after the stop is %s, want the malformed value left as it was", after.Value())
			case !tc.deleted && after.Revision() != held.Revision():
				t.Errorf("the stop that kept the registration moved the known-session record from revision %d to %d (%s), want it untouched",
					held.Revision(), after.Revision(), after.Value())
			}
		})
	}
}

// knownRecordAtTheLeader is sessionID's known-session record as the bucket stream's leader holds
// it (session.KnownSessions.Read), which must be there.
func knownRecordAtTheLeader(t *testing.T, known *session.KnownSessions, sessionID string) session.KnownSession {
	t.Helper()
	record, found, err := known.Read(testwait.Context(t), sessionID)
	if err != nil || !found {
		t.Fatalf("the known-session bucket's leader answers %+v (found: %t, %v) for %s, want its record", record, found, err, sessionID)
	}
	return record
}

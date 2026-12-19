//go:build testhooks

package main

// What a session that does not change for more than 30 days keeps while its heartbeats take the
// unchanged path: its known-session record, its principal binding and, once it stops, its
// subscriptions for 30 days from its last heartbeat.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// interestPass runs one pass of rig A's interest reaper as main runs it (StartReaper's pass):
// liveness from the session copy, or the bucket where the copy holds no entry (sessionMayBeLive),
// and the session's last heartbeat from the copy (sessionLastHeartbeat), with main's grace.
func (c *clockedCase) interestPass(t *testing.T) store.InterestSweep {
	t.Helper()
	sessions := c.a.harness.sessions
	sweep, err := c.a.harness.registry.Reap(testwait.Context(t), func(sessionID string) (bool, error) {
		return sessionMayBeLive(clock.Real(), sessions, sessionID)
	}, sessionLastHeartbeat(sessions), store.InterestReapGrace)
	if err != nil {
		t.Fatalf("the interest reaper's pass failed: %v", err)
	}
	return sweep
}

// storedInterest is the interest row of sessionID as rig A's registry reads it from the bucket, and
// whether the bucket holds one.
func (c *clockedCase) storedInterest(t *testing.T, sessionID string) (store.Interest, bool) {
	t.Helper()
	row, err := c.a.harness.registry.Get(testwait.Context(t), sessionID)
	switch {
	case errors.Is(err, natsgo.ErrKeyNotFound):
		return store.Interest{}, false
	case err != nil:
		t.Fatalf("read the interest row of %s: %v", sessionID, err)
	}
	return row, true
}

// requireKeptSubscriptions fails the row unless the bucket holds an interest row of s that keeps
// each of topics, stopped as stopped says.
func (c *clockedCase) requireKeptSubscriptions(t *testing.T, s *causeSession, topics []string, stopped bool, what string) store.Interest {
	t.Helper()
	row, held := c.storedInterest(t, s.id)
	if !held {
		t.Errorf("%s: the bucket holds no interest row of %s, want its subscriptions kept", what, s.id)
		return row
	}
	for _, topic := range topics {
		if !slices.Contains(row.Topics, topic) {
			t.Errorf("%s: the interest row of %s holds %v, want it to keep %s", what, s.id, row.Topics, topic)
		}
	}
	if row.Stopped != stopped {
		t.Errorf("%s: the interest row of %s is stopped %t, want %t", what, s.id, row.Stopped, stopped)
	}
	return row
}

// requireRecordedPrincipal fails the row unless rig A's known-session store holds s's record
// naming principal, recorded.
func (c *clockedCase) requireRecordedPrincipal(t *testing.T, s *causeSession, principal, what string) {
	t.Helper()
	record, held := c.a.known.Get(s.id)
	if !held || !record.PrincipalRecorded || record.Principal != principal {
		t.Errorf("%s: the known-session store holds %+v for %s (held %t), want its record naming the principal %q, recorded", what, record, s.id, held, principal)
	}
}

// personSession is a session of the row whose registrations and claims present a credential acting
// for person on its own project.
func personSession(t *testing.T, name, person string, topics ...string) *causeSession {
	t.Helper()
	s := newCauseSession(t, name, topics...)
	s.caller = &ciphertoken.Caller{Session: s.id, Person: person, ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"RETAIN"}}
	return s
}

// claimReplacing has s claim role through rig A's routes, presenting its credential and naming
// replaced as the session it replaces, and answers the claim's warnings.
func (c *clockedCase) claimReplacing(t *testing.T, s *causeSession, role string, replaced *causeSession) []string {
	t.Helper()
	recorder := c.a.send(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"previous_session_id":%q}`, s.id, role, replaced.id), s.caller)
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s's claim of %s naming %s was answered %d %s, want 200", s.id, role, replaced.id, recorder.Code, recorder.Body.String())
	}
	var answer roleSetResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the claim's answer %s: %v", recorder.Body.String(), err)
	}
	return answer.Warnings
}

// refusesHandoverOf reports whether warnings hold the claim's warning that no message of replaced
// is handed over (handoverRefusedWarning), and answers it.
func refusesHandoverOf(warnings []string, replaced string) (string, bool) {
	for _, warning := range warnings {
		if strings.HasPrefix(warning, "no message of "+replaced) {
			return warning, true
		}
	}
	return "", false
}

// TestALiveSessionUnchangedForThirtyOneDaysKeepsItsRecordAndItsSubscriptions holds that a live
// session unchanged for 31 days keeps its known-session record and its principal, and that once it
// stops its row keeps its subscriptions for 30 days after its last heartbeat. It runs two rows,
// since the server ages a bucket's messages by its own clock and the listener's cutoffs by the
// fake clock it is given.
//
// The listener's row runs 31 fake days on one fake clock shared by the session registry, the
// interest registry, the known-session store and the routes, on buckets whose own ages no test run
// reaches. A session registers in full presenting a person's credential, and then sends one
// heartbeat a day, each taking the unchanged path, under a live window of a day and an hour, so
// it reads live throughout; each day the known-session store's pass touches its record
// (knownTouchSessions) and the interest reaper makes its pass. Each day the store holds the record
// naming the session's principal, recorded, and the bucket holds its interest row with its
// subscriptions, not stopped. After 31 days a successor of the same principal claims a role naming
// the session as the one it replaces, and the claim hands its messages over, which the gate does
// only on reading that principal in the session's record; a claimant of another principal naming
// it is refused for that principal. The session then stops: once it is gone the interest reaper
// stops its row and keeps its subscriptions, the row's life counted from the last heartbeat; it
// keeps them still 30 days after that heartbeat, and the reaper deletes the row only once
// store.StoppedInterestRetention and store.InterestRefreshAge have passed it.
//
// The server's row opens the known-session bucket with an age of seconds, so its messages age out
// within the run, and holds that the interest bucket ages no message at all, so the listener's
// cutoffs are the whole of an interest row's life. A session's record, due the sweep's touch, is
// touched half the bucket's age after it was written - a marker in a bucket of half that age tells
// the server's time - and outlives a record written beside its first write and never again, which
// the server ages out.
func TestALiveSessionUnchangedForThirtyOneDaysKeepsItsRecordAndItsSubscriptions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"TheListenersCutoffsOverThirtyOneFakeDays", retentionRowListener},
		{"TheServersAgeOfTheKnownSessionBucket", retentionRowServerAge},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

func retentionRowListener(t *testing.T) {
	const (
		person = "long-lived@example.com"
		role   = "retention-role"
		days   = 31
	)
	day := 24 * time.Hour
	// The session bucket's age outlasts the row's 31 days, since the copy ends an entry one age past
	// the moment the server stored it (newClockedCase).
	c := newClockedCase(t, testnats.URL(t), session.WithSessionLiveWindow(day+time.Hour), session.WithSessionTTL(40*day))
	topics := []string{"notifications.team.retention", "notifications.team.retention-more"}
	s := personSession(t, "retention", person, topics...)
	principal := s.caller.Principal()
	c.keep(t, s)
	c.requireRecordedPrincipal(t, s, principal, "after the session's first registration")

	window := c.pathWindow(t)
	var last time.Time
	for elapsed := 1; elapsed <= days; elapsed++ {
		c.clock.Advance(day)
		last = c.heartbeat(t, s, fmt.Sprintf("the heartbeat of day %d", elapsed))
		c.knownPass(t)
		c.interestPass(t)
		what := fmt.Sprintf("day %d of the session's unchanged heartbeats", elapsed)
		if _, state := c.a.harness.sessions.Lookup(s.id); state != session.Live {
			t.Fatalf("%s: %s reads %s, want live", what, s.id, state)
		}
		c.requireRecordedPrincipal(t, s, principal, what)
		c.requireKeptSubscriptions(t, s, topics, false, what)
	}
	window.requireUnchanged(t, c, s, days, fmt.Sprintf("%d days of one heartbeat a day", days))

	successor := personSession(t, "retention_successor", person, "notifications.team.retention")
	c.register(t, successor, "the successor's first registration", wantFullPath)
	if warning, refused := refusesHandoverOf(c.claimReplacing(t, successor, role, s), s.id); refused {
		t.Errorf("after %d days the claim of a successor of the session's own principal was refused the handover: %s", days, warning)
	}
	stranger := personSession(t, "retention_stranger", "someone-else@example.com", "notifications.team.retention")
	c.register(t, stranger, "another principal's session's first registration", wantFullPath)
	warning, refused := refusesHandoverOf(c.claimReplacing(t, stranger, role+"-other", s), s.id)
	if !refused || !strings.Contains(warning, "another principal than the one "+s.id+" last registered as") {
		t.Errorf("after %d days the claim of a session of another principal naming %s was answered warnings %q (refused %t), want the handover refused for the principal %s last registered as", days, s.id, warning, refused, s.id)
	}

	live, horizon := c.a.harness.sessions.Windows()
	c.clock.Set(last.Add(live + horizon + time.Millisecond))
	if _, state := c.a.harness.sessions.Lookup(s.id); state != session.Gone {
		t.Fatalf("past the gone horizon %s reads %s, want gone", s.id, state)
	}
	c.interestPass(t)
	stopped := c.requireKeptSubscriptions(t, s, topics, true, "once the session is gone")
	if stopped.UpdatedAt != last.UnixMilli() {
		t.Errorf("the interest reaper stopped the row of %s at %d, want its life counted from the last heartbeat %d", s.id, stopped.UpdatedAt, last.UnixMilli())
	}
	c.clock.Set(last.Add(store.StoppedInterestRetention))
	c.interestPass(t)
	c.requireKeptSubscriptions(t, s, topics, true, "30 days after the last heartbeat")
	c.clock.Set(last.Add(store.InterestReapAllowance(store.StoppedInterestRetention) + time.Millisecond))
	c.interestPass(t)
	if row, held := c.storedInterest(t, s.id); held {
		t.Errorf("past the session's life after its last heartbeat the bucket still holds its interest row %+v, want the reaper to have deleted it", row)
	}
}

func retentionRowServerAge(t *testing.T) {
	const age = 6 * time.Second
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.KnownSessionBucket, TTL: age, Replicas: 1, Storage: natsgo.FileStorage})
	half := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: "known_age_half", TTL: age / 2, Replicas: 1, Storage: natsgo.FileStorage})
	c := newClockedCase(t, url, session.WithSessionLiveWindow(48*time.Hour), session.WithSessionTTL(72*time.Hour))
	interests, err := js.StreamInfo("KV_" + bus.InterestBucket)
	if err != nil {
		t.Fatalf("read the interest bucket's stream: %v", err)
	}
	if interests.Config.MaxAge != 0 {
		t.Errorf("the interest bucket ages its messages after %s on the server's clock; the listener's row proves an interest row's 30 days on the fake clock alone, which holds only where the server ages none", interests.Config.MaxAge)
	}
	known, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	s := newCauseSession(t, "retention_age", "notifications.team.retention")
	c.register(t, s, "the session's registration, which writes its known-session record", wantFullPath)
	control := "ses_retention_age_control_" + id.New()
	value, err := json.Marshal(session.KnownSession{SessionID: control, Topics: []string{"notifications.team.retention"}, LastSeen: c.clock.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := known.Put(control, value); err != nil {
		t.Fatalf("write the control record beside the session's: %v", err)
	}
	if _, err := half.Put("marker", []byte("half the known-session bucket's age")); err != nil {
		t.Fatalf("write the marker of half the bucket's age: %v", err)
	}
	testwait.Until(t, "the server to age out the marker, half the known-session bucket's age after the session's record was written", func() (string, bool) {
		_, err := half.Get("marker")
		return fmt.Sprint(err), errors.Is(err, natsgo.ErrKeyNotFound)
	})
	c.clock.Advance(25 * time.Hour)
	before, _ := storedKnown(t, known, s.id)
	c.knownPass(t)
	after, _ := storedKnown(t, known, s.id)
	if after <= before {
		t.Fatalf("the sweep's pass left the known-session record of %s at revision %d, want it touched: no write has moved it for 25 fake hours", s.id, after)
	}
	testwait.Until(t, "the server to age out the control record, written beside the session's first record and never written since", func() (string, bool) {
		_, err := known.Get(control)
		return fmt.Sprint(err), errors.Is(err, natsgo.ErrKeyNotFound)
	})
	if _, err := known.Get(s.id); err != nil {
		t.Errorf("once the server aged out the control record it had aged out the record of %s too (%v), want the touch to have restarted its age", s.id, err)
	}
}

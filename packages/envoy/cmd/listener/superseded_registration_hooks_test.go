//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type racePoint int

const (
	whileJudged racePoint = iota
	onceJudged
	beforeEntryWrite
	insteadOfEntryWrite
	afterEntryWrite
	beforeRecordWrite
	insteadOfRecordWrite
	beforeRowWrite
	afterRowWrite
)

func (c *accessCase) runAt(t *testing.T, point racePoint, step func()) (arm func()) {
	t.Helper()
	unwrapped := func(kv bus.KeyValue) bus.KeyValue { return kv }
	onEntries, onRecords := unwrapped, unwrapped
	var armed, judged, ran atomic.Bool
	var before atomic.Value
	run := func() {
		if armed.Load() && ran.CompareAndSwap(false, true) {
			step()
		}
	}
	entryReads, recordReads := &knownLeaderReads{}, &knownLeaderReads{}
	switch point {
	case whileJudged:
		onRecords = recordReads.wrap
		recordReads.arm(accessSession, func(context.Context, int) error {
			run()
			return nil
		}, nil)
	case onceJudged:
		onEntries, onRecords = entryReads.wrap, recordReads.wrap
		recordReads.arm(accessSession, func(context.Context, int) error { return nil }, func(int, error) { judged.Store(armed.Load()) })
		entryReads.arm(accessSession, func(context.Context, int) error {
			if judged.Load() {
				run()
			}
			return nil
		}, nil)
	case beforeEntryWrite:
		onEntries = (&bucketWriteProbe{beforeUpdate: func(key string) {
			if key == accessSession {
				run()
			}
		}}).wrap
	case afterEntryWrite:
		onEntries = (&bucketWriteProbe{after: func(write observedBucketWrite) {
			if write.key == accessSession {
				run()
			}
		}}).wrap
	case insteadOfEntryWrite:
		onEntries = (&bucketWriteProbe{beforeSend: func(_, key string) error {
			if key != accessSession || !armed.Load() || ran.Load() {
				return nil
			}
			run()
			return fmt.Errorf("the entry's write: %w", bus.ErrRefused)
		}}).wrap
	case beforeRecordWrite, insteadOfRecordWrite:
		onRecords = (&bucketWriteProbe{beforeSend: func(_, key string) error {
			if key != accessSession || !armed.Load() || ran.Load() {
				return nil
			}
			entry, _, err := c.rig.harness.sessions.StoredByWriter(testwait.Context(t), accessSession)
			if err != nil {
				t.Errorf("read the session's entry: %v", err)
			}
			if entry.AdmissionToken == before.Load() {
				return nil
			}
			run()
			if point == insteadOfRecordWrite {
				return fmt.Errorf("the record's write: %w", bus.ErrRefused)
			}
			return nil
		}}).wrap
	case beforeRowWrite, afterRowWrite:
		reach := func(key string) {
			if key == accessSession {
				run()
			}
		}
		rows := &bucketWriteProbe{after: func(write observedBucketWrite) { reach(write.key) }}
		if point == beforeRowWrite {
			rows = &bucketWriteProbe{beforeUpdate: reach}
		}
		registry, err := store.Open(t.Context(), c.rig.harness.client.Conn, store.WithReplicas(1), store.WithBucketWrap(rows.wrap))
		if err != nil {
			t.Fatalf("open the listener's interest registry: %v", err)
		}
		t.Cleanup(registry.StopWatch)
		c.rig.deps.registry = registry
	}
	conn := c.rig.harness.client.Conn
	c.rig.deps.known = openKnownSessionsOn(t, conn, time.Now, session.WithKnownSessionBucketWrap(onRecords))
	sessions, err := session.OpenSessionRegistry(t.Context(), conn, session.WithSessionReplicas(1), session.WithSessionBucketWrap(onEntries))
	if err != nil {
		t.Fatalf("open the listener's session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	c.rig.deps.sessions = sessions
	if point == whileJudged || point == onceJudged {
		recordReads.open(t, c.rig.url)
	}
	if point == onceJudged {
		entryReads.openBucket(t, c.rig.url, bus.SessionBucket)
	}
	return func() {
		t.Helper()
		entry, found, err := sessions.StoredByWriter(testwait.Context(t), accessSession)
		if err != nil || !found {
			t.Fatalf("read the session's entry: found %t, %v", found, err)
		}
		before.Store(entry.AdmissionToken)
		armed.Store(true)
	}
}

func newPrivateAccessCase(t *testing.T, nakDelay time.Duration) *accessCase {
	t.Helper()
	private := newPrivateRigWith(t, privateRigOptions{nakDelay: nakDelay})
	private.makePrivate(t, "INFRA")
	private.makePrivate(t, "PRIV")
	return &accessCase{private: private, rig: private.edgeRig}
}

func (c *accessCase) registerForProof(t *testing.T, projects ...string) (proof string) {
	t.Helper()
	answer := c.rig.subscribe(t, c.token(projects...), accessSession, c.topics(projects...)...)
	requireStatus(t, answer, http.StatusOK, "the session's registration")
	if err := json.Unmarshal(registrationKeyFields(t, answer.Body.Bytes())["registration_proof"], &proof); err != nil || proof == "" {
		t.Fatalf("the session's registration answered no proof: %v", err)
	}
	return proof
}

func (c *accessCase) registerAnotherPerson(t *testing.T, proof string, projects ...string) *httptest.ResponseRecorder {
	eve := ciphertokentest.NewCaller(t)
	answer := sessionAnswer(accessSession, "eve@example.com", eve.JKT())
	answer.Projects = projects
	c.rig.broker.Says("access-token-of-eve", answer)
	var body map[string]any
	if err := json.Unmarshal([]byte(consumerRegistration(accessSession, "epoch-1", c.topics(projects...)...)), &body); err != nil {
		t.Errorf("decode the other person's registration: %v", err)
	}
	body["registration_proof"] = proof
	recorder := httptest.NewRecorder()
	c.rig.handler.ServeHTTP(recorder, brokerTokenRequest(t, eve, http.MethodPost, "/v1/interests/subscribe", "access-token-of-eve", string(mustJSON(t, body))))
	return recorder
}

func (c *accessCase) requireRecordFollowsPriv(t *testing.T, want bool) {
	t.Helper()
	record, found, err := c.rig.deps.known.Read(testwait.Context(t), accessSession)
	if err != nil || !found {
		t.Fatalf("read the known-session record: found %t, %v", found, err)
	}
	if follows := slices.Contains(record.Topics, c.topics("PRIV")[0]); follows != want {
		t.Errorf("the known-session record holds topics %v; want PRIV's records among them: %t", record.Topics, want)
	}
}

func (c *accessCase) followedAfter(t *testing.T, topic string, sequence uint64) {
	t.Helper()
	if err := c.rig.deps.known.UpdateExpiry(testwait.Context(t), accessSession, func(record *session.KnownSession, _ uint64) error {
		expiry := session.KnownExpiry{StreamID: "stream-followed-after"}
		if record.Expiry != nil {
			expiry = *record.Expiry
		}
		expiry.Follows = []session.ExpiryFollow{{Topic: topic, AfterSequence: sequence}}
		record.Expiry = &expiry
		return nil
	}); err != nil {
		t.Fatalf("record the point from which the session follows %s: %v", topic, err)
	}
	c.requireFollowedAfter(t, topic, sequence)
}

func (c *accessCase) requireFollowedAfter(t *testing.T, topic string, sequence uint64) {
	t.Helper()
	record, found, err := c.rig.deps.known.Read(testwait.Context(t), accessSession)
	if err != nil || !found {
		t.Fatalf("read the known-session record: found %t, %v", found, err)
	}
	if record.Expiry == nil || !slices.Contains(record.Expiry.Follows, session.ExpiryFollow{Topic: topic, AfterSequence: sequence}) {
		t.Errorf("the known-session record holds the evidence %+v; want %s followed after message %d", record.Expiry, topic, sequence)
	}
}

func (c *accessCase) requireStoredProjects(t *testing.T, want ...string) {
	t.Helper()
	entry, found, err := c.rig.deps.sessions.StoredByWriter(testwait.Context(t), accessSession)
	if err != nil || !found || !slices.Equal(slices.Sorted(slices.Values(entry.Projects)), want) {
		t.Fatalf("the session's entry names %v (found %t, %v), want %v", entry.Projects, found, err, want)
	}
}

// TestARefusedRegistrationTakesNothingFromANewerOne: a session's token names INFRA and PRIV. A
// registration of it with a token for INFRA alone, which asks for PRIV's records, is refused beside a
// newer registration or role claim whose token names both. The refused one passes its judgement at a
// point of the newer one at which it would find, and narrow, what the newer one has written or is
// about to. The newer one keeps its projects and its topics, and the session is relayed both
// projects' records with no further registration. Controls: with nothing newer, the refused
// registration takes PRIV from the session.
func TestARefusedRegistrationTakesNothingFromANewerOne(t *testing.T) {
	t.Parallel()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	type request func(t *testing.T, c *accessCase, proof string) *httptest.ResponseRecorder
	samePerson := func(t *testing.T, c *accessCase, _ string) *httptest.ResponseRecorder {
		return c.rig.subscribe(t, c.token(both...), accessSession, c.topics(both...)...)
	}
	anotherPerson := func(t *testing.T, c *accessCase, proof string) *httptest.ResponseRecorder {
		return c.registerAnotherPerson(t, proof, both...)
	}
	roleClaim := func(t *testing.T, c *accessCase, _ string) *httptest.ResponseRecorder {
		return c.claim(t, c.token(both...))
	}
	refusedClaim := func(t *testing.T, c *accessCase, _ string) *httptest.ResponseRecorder {
		return c.rig.call(t, http.MethodPost, c.token(both...), "/v1/roles/set", `{"session_id":"`+accessSession+`","role":"INFRA.access-reviewer","if_claim_revision":7}`)
	}
	for _, row := range []struct {
		name    string
		edge    bool
		point   racePoint
		newer   request
		refused bool
	}{
		{"ordinary, another person's, stored once the refused one is judged", false, onceJudged, anotherPerson, false},
		{"ordinary, another person's, whose record is not written yet", false, beforeRecordWrite, anotherPerson, false},
		{"ordinary, the same person's, stored once the refused one is judged", false, onceJudged, samePerson, false},
		{"ordinary, the same person's, stored once the refused one is about to remove a topic", false, beforeRowWrite, samePerson, false},
		{"ordinary, a role claim with the same projects, stored once the refused one is judged", false, onceJudged, roleClaim, false},
		{"ordinary, a role claim with the same projects, stored once the refused one has removed a topic", false, afterRowWrite, roleClaim, false},
		{"edge, the same person's, stored once the refused one is judged", true, onceJudged, samePerson, false},
		{"edge, the same person's, whose entry is not written yet", true, beforeEntryWrite, samePerson, false},
		{"edge, a role claim, whose entry is not written yet", true, beforeEntryWrite, roleClaim, false},
		{"edge, a role claim, stored once the refused one has narrowed the entry", true, afterEntryWrite, roleClaim, false},
		{"control: ordinary, nothing newer", false, onceJudged, nil, false},
		{"control: edge, nothing newer", true, onceJudged, nil, false},
		{"control: edge, a role claim that is refused, made while the refused registration is judged", true, whileJudged, refusedClaim, true},
		{"control: edge, a role claim that is refused, made once the refused registration is judged", true, onceJudged, refusedClaim, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const nakDelay = 20 * time.Millisecond
			moved := store.Interest{SessionID: accessSession, MachineID: "newer-listener", Dir: "/work/newer"}
			c := &accessCase{}
			if row.edge {
				c.rig = newEdgeRigServing(t, both, func(relays *sessionRelays) { relays.nakDelay = nakDelay })
			} else {
				c = newPrivateAccessCase(t, nakDelay)
			}
			var proof string
			var refused, newer *httptest.ResponseRecorder
			reached := false
			refuse := func() {
				refused = c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)
			}
			proceed := func() {
				if row.newer != nil {
					newer = row.newer(t, c, proof)
				}
				if row.point == beforeRowWrite {
					if _, err := c.rig.deps.registry.Upsert(moved, nil); err != nil {
						t.Errorf("move the session's row to the newer registration's listener: %v", err)
					}
				}
			}
			first, second := refuse, proceed
			if !slices.Contains([]racePoint{whileJudged, onceJudged, afterEntryWrite, beforeRowWrite, afterRowWrite}, row.point) {
				first, second = proceed, refuse
			}
			arm := c.runAt(t, row.point, func() {
				reached = true
				c.rig.harness.sessionClock.Advance(time.Millisecond)
				second()
			})
			c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
			proof = c.registerForProof(t, both...)
			c.requireNone(t)

			arm()
			c.rig.harness.sessionClock.Advance(time.Millisecond)
			first()

			if !reached {
				t.Fatal("the race never reached its point")
			}
			requireStatus(t, refused, http.StatusForbidden, "the registration that asks for a project its token does not name")
			want, keeps := own, row.newer != nil && !row.refused
			switch {
			case keeps:
				requireStatus(t, newer, http.StatusOK, "the newer registration or claim")
				want = both
			case row.refused:
				requireStatus(t, newer, http.StatusConflict, "the claim of the role at a revision it does not have")
			}
			c.requireStoredProjects(t, want...)
			if !row.edge {
				interest, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
				if follows := slices.Contains(interest.Topics, contracts.DispatchRecordTopicPrefix+"PRIV.>"); err != nil || follows != keeps {
					t.Fatalf("the session follows %v (%v); want PRIV's records among them: %t", interest.Topics, err, keeps)
				}
				c.requireRecordFollowsPriv(t, keeps)
				if row.point == beforeRowWrite && (interest.MachineID != moved.MachineID || interest.Dir != moved.Dir) {
					t.Fatalf("the session's row names %s in %q, want the newer registration's %s in %q", interest.MachineID, interest.Dir, moved.MachineID, moved.Dir)
				}
			}
			relayed := []contracts.Envelope{c.record(t, "INFRA", true)}
			if record := c.record(t, "PRIV", true); keeps {
				relayed = append(relayed, record)
			}
			requireFrames(t, c.standIn.receive(t, len(relayed)), relayed...)
			c.requireNone(t)
		})
	}
}

func (c *accessCase) openBuckets(t *testing.T, onRows, onEntries, onRecords func(bus.KeyValue) bus.KeyValue) {
	t.Helper()
	conn := c.rig.harness.client.Conn
	registry, err := store.Open(t.Context(), conn, store.WithReplicas(1), store.WithBucketWrap(onRows))
	if err != nil {
		t.Fatalf("open the listener's interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), conn, session.WithSessionReplicas(1), session.WithSessionBucketWrap(onEntries))
	if err != nil {
		t.Fatalf("open the listener's session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	c.rig.deps.registry, c.rig.deps.sessions = registry, sessions
	c.rig.deps.known = openKnownSessionsOn(t, conn, time.Now, session.WithKnownSessionBucketWrap(onRecords))
}

func (c *accessCase) requireRowFollowsPriv(t *testing.T, want bool) {
	t.Helper()
	row, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
	if follows := slices.Contains(row.Topics, c.topics("PRIV")[0]); err != nil || follows != want {
		t.Fatalf("the session's row names %v (%v); want PRIV's records among them: %t", row.Topics, err, want)
	}
}

// TestATopicStoredAgainReturnsToARecordThatWasCompletedWithoutIt: a refused registration removes
// PRIV's topic from the session's row while a newer registration, whose token names PRIV too, is about
// to write its record. The newer one completes its record from the row without the topic, and the
// refused one then stores the topic again. The record names it again, also where the session stops
// before the refused registration completes the record, since a stopped session sends no heartbeat that
// would repair it, and where another listener stored the newer registration and the stop, and this
// one's copy of the session's entry shows neither. The row keeps the topic where the session stops before
// the refused registration judges the stored topic once more: no entry refuses it then. The topic keeps
// the point from which the session follows it.
func TestATopicStoredAgainReturnsToARecordThatWasCompletedWithoutIt(t *testing.T) {
	t.Parallel()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	for _, row := range []struct {
		name                     string
		stops, unread, elsewhere bool
	}{
		{name: "the session goes on"},
		{name: "the session stops before the topic is judged again", stops: true, unread: true},
		{name: "the session stops once the topic is judged again", stops: true},
		{name: "the session registers and stops on another listener", stops: true, elsewhere: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			newer, projects := c.rig, both
			var armed, started, reached, removed, newerEnded, restored, stopped atomic.Bool
			atRecord, held := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			ended := make(chan *httptest.ResponseRecorder, 1)
			records := &bucketWriteProbe{beforeSend: func(_, key string) error {
				if key == accessSession && started.Load() && reached.CompareAndSwap(false, true) {
					close(atRecord)
					<-held
				}
				return nil
			}}
			copied, entries := &entryCopy{}, &knownLeaderReads{}
			stop := func(read int, _ error) {
				if read != 1 {
					return
				}
				requireStatus(t, newer.call(t, http.MethodDelete, c.token(projects...), "/v1/sessions/"+accessSession, ""), http.StatusOK, "the session's stop")
				if !row.elsewhere {
					testwait.Eventually(t, "the listener's copy to drop the stopped session's entry", func() bool {
						_, err := c.rig.deps.sessions.Get(accessSession)
						return err != nil
					})
				} else if entry, err := c.rig.deps.sessions.Get(accessSession); err != nil || slices.Contains(entry.Projects, "PUB") {
					t.Fatalf("UNKNOWN: the listener's copy of the session's entry names %v (%v), want the earlier registration's projects", entry.Projects, err)
				}
				stopped.Store(true)
			}
			rows := &bucketWriteProbe{beforeUpdate: func(key string) {
				if key != accessSession || !armed.Load() || !started.CompareAndSwap(false, true) {
					return
				}
				if row.elsewhere {
					copied.hold(t)
				}
				c.rig.harness.sessionClock.Advance(time.Millisecond)
				go func() {
					ended <- newer.subscribe(t, c.token(projects...), accessSession, c.topics(both...)...)
				}()
				testwait.Receive(t, "the newer registration to reach the write of its record", atRecord)
			}, after: func(write observedBucketWrite) {
				switch {
				case write.key != accessSession || !reached.Load():
				case removed.CompareAndSwap(false, true):
					release()
					requireStatus(t, testwait.Receive(t, "the newer registration to end", ended), http.StatusOK, "the newer registration")
					c.requireRecordFollowsPriv(t, false)
					newerEnded.Store(true)
				case newerEnded.Load() && restored.CompareAndSwap(false, true) && row.stops:
					if row.unread {
						stop(1, nil)
						return
					}
					entries.arm(accessSession, func(context.Context, int) error { return nil }, stop)
				}
			}}
			c.openBuckets(t, rows.wrap, func(kv bus.KeyValue) bus.KeyValue { return copied.wrap(entries.wrap(kv)) }, records.wrap)
			entries.openBucket(t, c.rig.url, bus.SessionBucket)
			if row.elsewhere {
				sessions, err := session.OpenSessionRegistry(t.Context(), c.rig.harness.client.Conn, session.WithSessionReplicas(1))
				if err != nil {
					t.Fatalf("open the other listener's session registry: %v", err)
				}
				t.Cleanup(sessions.StopWatch)
				waitForSessions(t, sessions)
				newer, projects = c.elsewhere(sessions), append(projects, "PUB")
			}
			c.registerForProof(t, both...)
			c.requireRecordFollowsPriv(t, true)
			c.followedAfter(t, c.topics("PRIV")[0], 41)

			armed.Store(true)
			c.rig.harness.sessionClock.Advance(time.Millisecond)
			refused := c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)

			if !restored.Load() || stopped.Load() != row.stops {
				t.Fatalf("UNKNOWN: the refused registration stored the topic again: %t; the session stopped: %t, want %t", restored.Load(), stopped.Load(), row.stops)
			}
			requireStatus(t, refused, http.StatusForbidden, "the registration that asks for a project its token does not name")
			if !row.stops {
				c.requireStoredProjects(t, both...)
			}
			c.requireRowFollowsPriv(t, true)
			c.requireRecordFollowsPriv(t, true)
			c.requireFollowedAfter(t, c.topics("PRIV")[0], 41)
		})
	}
}

// TestATopicStoredAgainReturnsToTheRecordOfARegistrationThatNoJudgementSaw: a refused registration has
// removed PRIV's topic from the session's row. A newer registration, whose token names PRIV too and
// which does not ask for the topic, ends meanwhile, and a third one, whose token names one more project,
// has stored its row and not yet its entry. The refused one stores the topic again, since the second
// one's entry allows it. The third one then ends too, and its record lacks the topic, which was not on
// the row that it stored. The refused one gives the topic back to that record.
func TestATopicStoredAgainReturnsToTheRecordOfARegistrationThatNoJudgementSaw(t *testing.T) {
	t.Parallel()
	both, own, more := []string{"INFRA", "PRIV"}, []string{"INFRA"}, []string{"INFRA", "PRIV", "PUB"}
	c := newPrivateAccessCase(t, 20*time.Millisecond)
	var armed, removed, started, reached, restored, ended atomic.Bool
	atEntry, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	third := make(chan *httptest.ResponseRecorder, 1)
	writes, entries := &bucketWriteProbe{beforeUpdate: func(key string) {
		if key == accessSession && started.Load() && reached.CompareAndSwap(false, true) {
			close(atEntry)
			<-held
		}
	}}, &knownLeaderReads{}
	endThird := func(read int, _ error) {
		if read != 1 {
			return
		}
		release()
		requireStatus(t, testwait.Receive(t, "the third registration to end", third), http.StatusOK, "the third registration")
		c.requireRecordFollowsPriv(t, false)
		ended.Store(true)
	}
	rows := &bucketWriteProbe{after: func(write observedBucketWrite) {
		switch {
		case write.key != accessSession || !armed.Load():
		case removed.CompareAndSwap(false, true):
			c.register(t, http.StatusOK, c.token(both...), c.topics(own...)...)
			c.rig.harness.sessionClock.Advance(time.Millisecond)
			started.Store(true)
			go func() { third <- c.rig.subscribe(t, c.token(more...), accessSession, c.topics(own...)...) }()
			testwait.Receive(t, "the third registration to reach the write of its entry", atEntry)
		case reached.Load() && restored.CompareAndSwap(false, true):
			entries.arm(accessSession, func(context.Context, int) error { return nil }, endThird)
		}
	}}
	asOpened := func(kv bus.KeyValue) bus.KeyValue { return kv }
	c.openBuckets(t, rows.wrap, func(kv bus.KeyValue) bus.KeyValue { return entries.wrap(writes.wrap(kv)) }, asOpened)
	entries.openBucket(t, c.rig.url, bus.SessionBucket)
	c.registerForProof(t, both...)

	armed.Store(true)
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	refused := c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)

	if !ended.Load() {
		t.Fatal("UNKNOWN: the third registration did not end between the refused one's last judgement and its write of the record")
	}
	requireStatus(t, refused, http.StatusForbidden, "the registration that asks for a project its token does not name")
	c.requireStoredProjects(t, more...)
	c.requireRowFollowsPriv(t, true)
	c.requireRecordFollowsPriv(t, true)
}

// TestATopicKeptByACautiousRuleReturnsOnlyToARecordThatAllowsIt: a refused registration has removed
// topics of PRIV from the session's row, and the session's record was completed without them. The refused
// one stores a topic again that no token's projects decide: the session's newer entry is of a
// registration with no token of its own, or the topic is the lane of a role that the session holds. The
// record names the topic only where its own projects hold PRIV.
func TestATopicKeptByACautiousRuleReturnsOnlyToARecordThatAllowsIt(t *testing.T) {
	t.Parallel()
	const records, lane = contracts.DispatchRecordTopicPrefix + "PRIV.>", contracts.RoleTopicPrefix + accessRole
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	withoutAToken := func(t *testing.T, c *accessCase) {
		sessions, ctx := c.rig.deps.sessions, testwait.Context(t)
		entry, found, err := sessions.StoredByWriter(ctx, accessSession)
		if err != nil || !found {
			t.Fatalf("read the session's entry: found %t, %v", found, err)
		}
		entry.AdmissionToken, entry.BrokerToken, entry.Projects, entry.NarrowedUntil = "newer-admission", false, []string{}, 0
		if _, err := sessions.PutWithin(ctx, accessSession, entry, nil); err != nil {
			t.Fatalf("store the entry of a registration with no token of its own: %v", err)
		}
	}
	holdsTheRole := func(t *testing.T, c *accessCase) {
		if _, _, err := c.rig.deps.registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{SessionID: accessSession, MachineID: "test-machine", Role: accessRole}); err != nil {
			t.Fatalf("write the session's newer claim of %s: %v", accessRole, err)
		}
	}
	for _, row := range []struct {
		name, topic string
		allows      bool
		newer       func(t *testing.T, c *accessCase)
	}{
		{"no token of its own, and the record's projects hold PRIV", records, true, withoutAToken},
		{"no token of its own, and the record's projects do not", records, false, withoutAToken},
		{"a role's lane, and the record's projects hold PRIV", lane, true, holdsTheRole},
		{"a role's lane, and the record's projects do not", lane, false, holdsTheRole},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			follows := func() bool {
				t.Helper()
				record, found, err := c.rig.deps.known.Read(testwait.Context(t), accessSession)
				if err != nil || !found {
					t.Fatalf("read the known-session record: found %t, %v", found, err)
				}
				return slices.Contains(record.Topics, row.topic)
			}
			var armed, removed atomic.Bool
			rows := &bucketWriteProbe{after: func(write observedBucketWrite) {
				if write.key != accessSession || !armed.Load() || !removed.CompareAndSwap(false, true) {
					return
				}
				if !row.allows {
					c.register(t, http.StatusOK, c.token(own...), c.topics(own...)...)
				} else if err := reconcileFollowedTopics(testwait.Context(t), c.rig.deps, accessSession, nil, true, nil); err != nil {
					t.Errorf("complete the record from the row without the topics: %v", err)
				}
				if follows() {
					t.Errorf("UNKNOWN: the record still names %s while the row does not", row.topic)
				}
				row.newer(t, c)
			}}
			asOpened := func(kv bus.KeyValue) bus.KeyValue { return kv }
			c.openBuckets(t, rows.wrap, asOpened, asOpened)
			c.registerForProof(t, both...)
			requireStatus(t, c.claimWith(t, c.rig.caller, c.token(both...), accessSession), http.StatusOK, "the session's claim of a private project's role")
			c.register(t, http.StatusOK, c.token(both...), append(c.topics(both...), lane)...)
			if !follows() {
				t.Fatalf("UNKNOWN: the session's record does not name %s before the refused registration", row.topic)
			}

			armed.Store(true)
			c.register(t, http.StatusForbidden, c.token(own...), c.topics(both...)...)

			if !removed.Load() {
				t.Fatal("UNKNOWN: the refused registration removed no topic")
			}
			interest, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
			if err != nil || !slices.Contains(interest.Topics, row.topic) {
				t.Fatalf("the session's row names %v (%v), want %s among them", interest.Topics, err, row.topic)
			}
			if got := follows(); got != row.allows {
				t.Errorf("the session's record names %s: %t, want %t", row.topic, got, row.allows)
			}
		})
	}
}

// TestARegistrationHeldBehindATopicStoredAgainIsSentAgain: a newer registration, whose token names PRIV
// too, is about to write its record while a refused one takes PRIV's topic out of the session's row and
// stores it again. The newer one has either asked for that topic before the removal, or it names one more
// project, does not ask for the topic and has stored its row without it. It then answers a 503 that it may
// retry, since its record is of a row that has changed since, and its retry records the topic.
func TestARegistrationHeldBehindATopicStoredAgainIsSentAgain(t *testing.T) {
	t.Parallel()
	both, own, more := []string{"INFRA", "PRIV"}, []string{"INFRA"}, []string{"INFRA", "PRIV", "PUB"}
	for _, row := range []struct {
		name             string
		projects, topics []string
		beforeRemoval    bool
	}{
		{"it asked for the topic before the removal", both, both, true},
		{"it stored its row without the topic", more, own, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			var armed, started, reached atomic.Bool
			atRecord, held := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			ended := make(chan *httptest.ResponseRecorder, 1)
			records := &bucketWriteProbe{beforeSend: func(_, key string) error {
				if key == accessSession && started.Load() && reached.CompareAndSwap(false, true) {
					close(atRecord)
					<-held
				}
				return nil
			}}
			register := func() *httptest.ResponseRecorder {
				return c.rig.subscribe(t, c.token(row.projects...), accessSession, c.topics(row.topics...)...)
			}
			start := func(key string) {
				if key != accessSession || !armed.Load() || !started.CompareAndSwap(false, true) {
					return
				}
				c.rig.harness.sessionClock.Advance(time.Millisecond)
				go func() { ended <- register() }()
				testwait.Receive(t, "the newer registration to reach the write of its record", atRecord)
			}
			rows := &bucketWriteProbe{after: func(write observedBucketWrite) { start(write.key) }}
			if row.beforeRemoval {
				rows = &bucketWriteProbe{beforeUpdate: start}
			}
			asOpened := func(kv bus.KeyValue) bus.KeyValue { return kv }
			c.openBuckets(t, rows.wrap, asOpened, records.wrap)
			c.registerForProof(t, both...)

			armed.Store(true)
			c.rig.harness.sessionClock.Advance(time.Millisecond)
			refused := c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)
			if !reached.Load() {
				t.Fatal("UNKNOWN: the newer registration did not reach the write of its record")
			}
			requireStatus(t, refused, http.StatusForbidden, "the registration that asks for a project its token does not name")
			c.requireRowFollowsPriv(t, true)

			release()
			first := testwait.Receive(t, "the newer registration to end", ended)
			requireStatus(t, first, http.StatusServiceUnavailable, "the newer registration")
			if after := first.Header().Get("Retry-After"); after != "1" || !strings.Contains(first.Body.String(), listenerwire.CodeAnswerUnrecorded) {
				t.Errorf("the newer registration is answered %s with Retry-After %q, want %s with Retry-After 1", first.Body.String(), after, listenerwire.CodeAnswerUnrecorded)
			}
			c.rig.harness.sessionClock.Advance(time.Millisecond)
			requireStatus(t, register(), http.StatusOK, "the newer registration's retry")
			c.requireStoredProjects(t, row.projects...)
			c.requireRowFollowsPriv(t, true)
			c.requireRecordFollowsPriv(t, true)
		})
	}
}

// TestACompletionTakesOffNoTopicThatWasStoredAgain: a newer registration, whose token names PRIV too,
// has written its record with PRIV's topic when a refused one takes the topic out of the session's row. The
// newer one reads the row without the topic and is about to take the topic off its record. The refused one
// stores the topic again and answers. The newer one's write then finds the record written since, reads
// the row again and leaves the topic on the record.
func TestACompletionTakesOffNoTopicThatWasStoredAgain(t *testing.T) {
	t.Parallel()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	c := newPrivateAccessCase(t, 20*time.Millisecond)
	var armed, started, recorded, removed, reached atomic.Bool
	atRecord, rowRemoved, atCompletion, held := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	letRead, release := sync.OnceFunc(func() { close(rowRemoved) }), sync.OnceFunc(func() { close(held) })
	t.Cleanup(letRead)
	t.Cleanup(release)
	ended := make(chan *httptest.ResponseRecorder, 1)
	records := &bucketWriteProbe{beforeSend: func(_, key string) error {
		if key == accessSession && removed.Load() && reached.CompareAndSwap(false, true) {
			close(atCompletion)
			<-held
		}
		return nil
	}, after: func(write observedBucketWrite) {
		if write.key == accessSession && started.Load() && recorded.CompareAndSwap(false, true) {
			close(atRecord)
			<-rowRemoved
		}
	}}
	rows := &bucketWriteProbe{beforeUpdate: func(key string) {
		if key != accessSession || !armed.Load() || !started.CompareAndSwap(false, true) {
			return
		}
		c.rig.harness.sessionClock.Advance(time.Millisecond)
		go func() {
			ended <- c.rig.subscribe(t, c.token(both...), accessSession, c.topics(both...)...)
		}()
		testwait.Receive(t, "the newer registration to write its record", atRecord)
	}, after: func(write observedBucketWrite) {
		if write.key == accessSession && recorded.Load() && removed.CompareAndSwap(false, true) {
			letRead()
			testwait.Receive(t, "the newer registration to reach the write that takes the topic off its record", atCompletion)
		}
	}}
	asOpened := func(kv bus.KeyValue) bus.KeyValue { return kv }
	c.openBuckets(t, rows.wrap, asOpened, records.wrap)
	c.registerForProof(t, both...)

	armed.Store(true)
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	refused := c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)
	requireStatus(t, refused, http.StatusForbidden, "the registration that asks for a project its token does not name")
	if !reached.Load() {
		t.Fatal("UNKNOWN: the newer registration did not reach the write that takes the topic off its record")
	}
	c.requireRowFollowsPriv(t, true)

	release()
	requireStatus(t, testwait.Receive(t, "the newer registration to end", ended), http.StatusOK, "the newer registration")
	c.requireStoredProjects(t, both...)
	c.requireRowFollowsPriv(t, true)
	c.requireRecordFollowsPriv(t, true)
}

// TestARefusalThatCannotReadTheEntryLeavesTheRecordAsItsRow: a refused registration has removed PRIV's
// topic and cannot read the session's entry, so it stores the topic again, and the row can refuse that
// write. It answers 503. The session's record names what it named before and the row holds: where a
// newer registration has left PRIV in between, it does not name PRIV's topic.
func TestARefusalThatCannotReadTheEntryLeavesTheRecordAsItsRow(t *testing.T) {
	t.Parallel()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	for _, row := range []struct {
		name                     string
		unread, restores, leaves bool
	}{
		{"control: every read and write is answered", false, false, false},
		{"the topic is stored again", true, true, false},
		{"the row refuses the topic", true, false, false},
		{"a newer registration has left the project, and the topic is stored again", true, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			var armed, removed atomic.Bool
			entries := &knownLeaderReads{}
			rows := &bucketWriteProbe{beforeSend: func(_, key string) error {
				if key == accessSession && removed.Load() && !row.restores {
					return fmt.Errorf("the row's second write: %w", bus.ErrRefused)
				}
				return nil
			}, after: func(write observedBucketWrite) {
				if write.key != accessSession || !armed.Load() || !removed.CompareAndSwap(false, true) || !row.unread {
					return
				}
				if row.leaves {
					c.register(t, http.StatusOK, c.token(own...), c.topics(own...)...)
					c.requireRowFollowsPriv(t, false)
					c.requireRecordFollowsPriv(t, false)
				}
				entries.arm(accessSession, func(_ context.Context, read int) error {
					if read > 1 {
						return nil
					}
					return natsgo.ErrTimeout
				}, nil)
			}}
			c.openBuckets(t, rows.wrap, entries.wrap, func(kv bus.KeyValue) bus.KeyValue { return kv })
			entries.openBucket(t, c.rig.url, bus.SessionBucket)
			c.registerForProof(t, both...)

			armed.Store(true)
			c.rig.harness.sessionClock.Advance(time.Millisecond)
			refused := c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)

			if !removed.Load() {
				t.Fatal("UNKNOWN: the refused registration removed no topic")
			}
			want := http.StatusForbidden
			if row.unread {
				want = http.StatusServiceUnavailable
			}
			requireStatus(t, refused, want, "the registration that asks for a project its token does not name")
			c.requireRowFollowsPriv(t, row.restores)
			c.requireRecordFollowsPriv(t, row.restores && !row.leaves)
		})
	}
}

func stoppedWithPrivOnItsRowAlone(t *testing.T, reaped bool) *accessCase {
	t.Helper()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	c := newPrivateAccessCase(t, 20*time.Millisecond)
	var armed, removed, allowed, stopped atomic.Bool
	rows := &bucketWriteProbe{after: func(write observedBucketWrite) {
		if write.key == accessSession && armed.Load() && removed.CompareAndSwap(false, true) {
			c.register(t, http.StatusOK, c.token(both...), c.topics(own...)...)
			allowed.Store(true)
		}
	}, beforeUpdate: func(key string) {
		if key == accessSession && allowed.Load() && stopped.CompareAndSwap(false, true) {
			c.rig.harness.sessionClock.Advance(time.Millisecond)
			c.register(t, http.StatusOK, c.token(own...), c.topics(own...)...)
			requireStatus(t, c.rig.call(t, http.MethodDelete, c.token(own...), "/v1/sessions/"+accessSession, ""), http.StatusOK, "setup: the session's stop")
		}
	}}
	asOpened := func(kv bus.KeyValue) bus.KeyValue { return kv }
	c.openBuckets(t, rows.wrap, asOpened, asOpened)
	c.registerForProof(t, both...)
	requireRowAlone := func(when string) {
		t.Helper()
		topic := c.topics("PRIV")[0]
		row, _, rowErr := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
		record, recorded, recordErr := c.rig.deps.known.Read(testwait.Context(t), accessSession)
		if rowErr != nil || !slices.Contains(row.Topics, topic) || recordErr != nil || !recorded || slices.Contains(record.Topics, topic) {
			t.Fatalf("setup: %s, the row names %v (%v) and the record %v (found %t, %v); want PRIV's records on the row alone",
				when, row.Topics, rowErr, record.Topics, recorded, recordErr)
		}
	}

	armed.Store(true)
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	refused := c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)

	if !stopped.Load() {
		t.Fatal("setup: the session did not stop before the refused registration stored the topic again")
	}
	requireStatus(t, refused, http.StatusForbidden, "setup: the registration that asks for a project its token does not name")
	requireRowAlone("after the refused registration")
	awaitConsumerDeletes(t, c.rig.deps.consumers, "the session's next message or registration")
	testwait.Eventually(t, "setup: the listener's copies to show the stopped session with INFRA alone on its record", func() bool {
		_, state := c.rig.harness.sessions.Lookup(accessSession)
		row, followed := c.rig.harness.registry.Cached(accessSession)
		record, recorded := c.rig.deps.known.Get(accessSession)
		return state == session.Gone && followed && slices.Contains(row.Topics, c.topics("PRIV")[0]) &&
			recorded && record.ScopeRecorded() && slices.Equal(record.ScopeProjects(), own)
	})
	if reaped {
		reapFollowedSession(t, c.rig.sessionConsumerRig, accessSession)
		requireRowAlone("after the reaper")
	}
	return c
}

// TestAStoppedSessionIsNotWokenForATopicOnItsRowAlone: a message of PRIV on the topic that the row still
// holds wakes nobody, since the wake goes by the projects that the session's record names. One of INFRA
// wakes the session.
func TestAStoppedSessionIsNotWokenForATopicOnItsRowAlone(t *testing.T) {
	t.Parallel()
	for _, reaped := range []bool{false, true} {
		t.Run(fmt.Sprintf("row stopped %t", reaped), func(t *testing.T) {
			t.Parallel()
			c := stoppedWithPrivOnItsRowAlone(t, reaped)
			c.private.read(t)
			wakes := startFollowedWakeRig(t, c.rig.harness, c.rig.deps.known, c.private.private)
			hand := func(project string, woken ...string) {
				t.Helper()
				subject := contracts.DispatchRecordTopicPrefix + project + "." + project + "-1.plan.recorded"
				wakes.hand(t, subject, dispatchEventFrame(t, project, "plan.recorded", map[string]string{"body": "a plan"}, subject, ""), woken...)
			}
			hand("PRIV")
			hand("INFRA", accessSession)
		})
	}
}

// TestTheNextRegistrationJudgesATopicOnTheRowAlone: the stopped session registers again and asks for
// INFRA's records alone. Its row loses PRIV's topic where its token still does not name PRIV, and keeps
// it where the token does.
func TestTheNextRegistrationJudgesATopicOnTheRowAlone(t *testing.T) {
	t.Parallel()
	for _, reaped := range []bool{false, true} {
		for _, projects := range [][]string{{"INFRA"}, {"INFRA", "PRIV"}} {
			t.Run(fmt.Sprintf("row stopped %t, a token for %s", reaped, strings.Join(projects, " and ")), func(t *testing.T) {
				t.Parallel()
				c := stoppedWithPrivOnItsRowAlone(t, reaped)
				c.register(t, http.StatusOK, c.token(projects...), c.topics("INFRA")...)
				c.requireRowFollowsPriv(t, len(projects) == 2)
				c.requireRecordFollowsPriv(t, len(projects) == 2)
			})
		}
	}
}

// TestATopicStoredAgainIsOneThatTheSessionMayRead: a session follows INFRA's and PRIV's records, and a
// registration of it with a token for INFRA alone is refused and removes PRIV's topic. The session
// leaves PRIV with a newer registration before the topic is stored again, or with a role claim right
// after it was, for a claim whose token named both. It follows PRIV no more, and none of PRIV's
// records reach it.
func TestATopicStoredAgainIsOneThatTheSessionMayRead(t *testing.T) {
	t.Parallel()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	private := contracts.DispatchRecordTopicPrefix + "PRIV."
	type request func(t *testing.T, c *accessCase) *httptest.ResponseRecorder
	register := func(t *testing.T, c *accessCase) *httptest.ResponseRecorder {
		return c.rig.subscribe(t, c.token(own...), accessSession, c.topics(own...)...)
	}
	claim := func(projects []string) request {
		return func(t *testing.T, c *accessCase) *httptest.ResponseRecorder { return c.claim(t, c.token(projects...)) }
	}
	for _, row := range []struct {
		name  string
		newer []request
	}{
		{"the session has left the project before the topic is stored again", []request{register}},
		{"the session leaves the project once the topic is stored again", []request{claim(both), claim(own)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			var armed atomic.Bool
			made := 0
			rows := &bucketWriteProbe{after: func(write observedBucketWrite) {
				if !armed.Load() || write.key != accessSession || made == len(row.newer) ||
					strings.Contains(string(write.value), private) != (made == 1) {
					return
				}
				made++
				c.rig.harness.sessionClock.Advance(time.Millisecond)
				requireStatus(t, row.newer[made-1](t, c), http.StatusOK, "the newer registration or claim")
			}}
			registry, err := store.Open(t.Context(), c.rig.harness.client.Conn, store.WithReplicas(1), store.WithBucketWrap(rows.wrap))
			if err != nil {
				t.Fatalf("open the listener's interest registry: %v", err)
			}
			t.Cleanup(registry.StopWatch)
			c.rig.deps.registry = registry
			c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
			c.registerForProof(t, both...)
			c.requireNone(t)

			armed.Store(true)
			c.rig.harness.sessionClock.Advance(time.Millisecond)
			refused := c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)

			requireStatus(t, refused, http.StatusForbidden, "the registration that asks for a project its token does not name")
			if made != len(row.newer) {
				t.Fatalf("the session sent %d of its %d newer requests", made, len(row.newer))
			}
			c.requireStoredProjects(t, own...)
			interest, _, err := registry.FromLeader(testwait.Context(t), accessSession)
			if err != nil || slices.ContainsFunc(interest.Topics, func(topic string) bool { return strings.HasPrefix(topic, private) }) {
				t.Fatalf("the session follows %v (%v), want none of PRIV's topics", interest.Topics, err)
			}
			record := c.record(t, "INFRA", true)
			c.record(t, "PRIV", true)
			requireFrames(t, c.standIn.receive(t, 1), record)
			c.requireNone(t)
		})
	}
}

// TestAClaimThatALaterOneOvertookSaysSo: a session claims its role with a token for INFRA and PRIV, and
// before that claim records its projects, it claims the role again with a token for INFRA. Both are
// answered 200, and the session keeps the later claim's projects. The listener logs the role and the
// times of both claims.
func TestAClaimThatALaterOneOvertookSaysSo(t *testing.T) {
	t.Parallel()
	c := newPrivateAccessCase(t, 20*time.Millisecond)
	entries := &bucketWriteProbe{}
	c.reopenSessions(t, entries.wrap)
	c.register(t, http.StatusOK, c.token("INFRA", "PRIV"), c.topics("INFRA")...)
	var writes atomic.Int64
	entries.set(func() {
		entries.beforeUpdate = func(key string) {
			if key == accessSession && writes.Add(1) == 2 {
				requireStatus(t, c.claim(t, c.token("INFRA")), http.StatusOK, "the later claim")
			}
		}
	})
	requireStatus(t, c.claim(t, c.token("INFRA", "PRIV")), http.StatusOK, "the earlier claim")
	c.requireStoredProjects(t, "INFRA")

	var said []string
	for line := range strings.Lines(c.rig.harness.logs.String()) {
		if strings.Contains(line, "a later claim of the session recorded its credential first") {
			said = append(said, line)
		}
	}
	var line struct {
		Role    string    `json:"role"`
		Session string    `json:"session_id"`
		Claimed time.Time `json:"claimed_at"`
		Later   time.Time `json:"later_claimed_at"`
	}
	if len(said) != 1 {
		t.Fatalf("the listener logged %d lines of a claim that a later one overtook, want 1: %q", len(said), said)
	}
	if err := json.Unmarshal([]byte(said[0]), &line); err != nil || line.Role != "INFRA.access-reviewer" || line.Session != accessSession || line.Claimed.IsZero() || !line.Later.After(line.Claimed) {
		t.Fatalf("the listener logged %s (%v), want the role, the session and the two times in order", said[0], err)
	}
}

// TestARefusedRegistrationStoresNoTopicThatTheSessionUnsubscribed: a registration refused for PRIV's
// topic is about to take that topic out of the session's row, or has just taken it. A newer
// registration with a token for both projects is stored, and the session then unsubscribes from PRIV's
// topic. The refused one does not store the topic again.
func TestARefusedRegistrationStoresNoTopicThatTheSessionUnsubscribed(t *testing.T) {
	t.Parallel()
	both := []string{"INFRA", "PRIV"}
	for _, row := range []struct {
		name  string
		point racePoint
	}{
		{"before the removal", beforeRowWrite},
		{"after the removal", afterRowWrite},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			var newer, unsubscribed *httptest.ResponseRecorder
			arm := c.runAt(t, row.point, func() {
				c.rig.harness.sessionClock.Advance(time.Millisecond)
				newer = c.rig.subscribe(t, c.token(both...), accessSession, c.topics(both...)...)
				unsubscribed = c.rig.call(t, http.MethodPost, c.token(both...), "/v1/interests/unsubscribe",
					fmt.Sprintf(`{"session_id":%q,"topics":[%q]}`, accessSession, c.topics("PRIV")[0]))
			})
			c.register(t, http.StatusOK, c.token(both...), c.topics(both...)...)

			arm()
			c.register(t, http.StatusForbidden, c.token("INFRA"), c.topics(both...)...)

			if newer == nil || unsubscribed == nil {
				t.Fatal("the race never reached its point")
			}
			requireStatus(t, newer, http.StatusOK, "the newer registration")
			requireStatus(t, unsubscribed, http.StatusOK, "the unsubscribe")
			c.requireStoredProjects(t, both...)
			interest, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
			if err != nil || !slices.Contains(interest.Topics, c.topics("INFRA")[0]) || slices.Contains(interest.Topics, c.topics("PRIV")[0]) {
				t.Fatalf("the session follows %v (%v), want INFRA's records and not PRIV's, which it unsubscribed from", interest.Topics, err)
			}
		})
	}
}

// TestARefusedRegistrationFreesOnlyARoleThatNothingNewerHolds: a session holds a role of PRIV and
// follows its lane. A registration with a token for INFRA alone is refused, and as it is about to free
// the role, a newer registration or a newer claim of the role with a token for both is stored. The
// session keeps the claim as the newer one left it, not handed back, and goes on following the lane,
// also where the refusal frees the role before the newer registration renews it, and where the newer
// claim has not reached the session's entry.
func TestARefusedRegistrationFreesOnlyARoleThatNothingNewerHolds(t *testing.T) {
	t.Parallel()
	const role, lane = "PRIV.access-reviewer", contracts.RoleTopicPrefix + "PRIV.access-reviewer"
	followed := func(c *accessCase) []string { return append(c.topics("INFRA", "PRIV"), lane) }
	claim := func(t *testing.T, c *accessCase) {
		requireStatus(t, c.rig.call(t, http.MethodPost, c.token("INFRA", "PRIV"), "/v1/roles/set", `{"session_id":"`+accessSession+`","role":"`+role+`"}`), http.StatusOK, "the claim of a private project's role")
	}
	registered := func(t *testing.T, c *accessCase) {
		requireStatus(t, c.rig.subscribe(t, c.token("INFRA", "PRIV"), accessSession, followed(c)...), http.StatusOK, "the newer registration")
	}
	claimAlone := func(t *testing.T, c *accessCase) {
		if _, _, err := c.rig.deps.registry.SetRoleWithPrevious(testwait.Context(t), store.RoleClaimRequest{SessionID: accessSession, MachineID: "test-machine", Role: role}); err != nil {
			t.Fatalf("write the newer claim of %s: %v", role, err)
		}
	}
	for _, row := range []struct {
		name  string
		newer func(t *testing.T, c *accessCase)
	}{
		{"a newer registration is stored and has renewed the claim", registered},
		{"a newer registration has stored its entry alone", func(t *testing.T, c *accessCase) { c.storeNewerEntry(t, "INFRA", "PRIV") }},
		{"the session has claimed the role again", claim},
		{"the session has claimed the role again and its entry does not say so yet", claimAlone},
		{"control: nothing newer", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
			c.registerForProof(t, "INFRA", "PRIV")
			claim(t, c)
			newest := storedRoleClaim(t, c.rig.deps.registry, role)
			release := &heldRoleDeleteKV{role: role, held: make(chan struct{}), letGo: make(chan struct{})}
			swapRegistryRoleHandle(t, c.rig.deps.registry, func(base bus.KeyValue) bus.KeyValue {
				release.KeyValue, release.base = base.Legacy(), base
				return bus.NewKeyValue(release, watchHandleFor(release, base.WatchHandle()), base.Streams())
			})

			refused := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				refused <- c.rig.subscribe(t, c.token("INFRA"), accessSession, followed(c)...)
			}()
			testwait.Receive(t, "the refusal to free the role", release.held)
			if row.newer != nil {
				c.rig.harness.sessionClock.Advance(time.Millisecond)
				row.newer(t, c)
				newest = storedRoleClaim(t, c.rig.deps.registry, role)
			}
			close(release.letGo)
			requireStatus(t, testwait.Receive(t, "the refused registration's answer", refused), http.StatusForbidden, "the registration that asks for a project its token does not name")

			after, err := c.rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil {
				t.Fatalf("read the role's claim: %v", err)
			}
			interest, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
			if follows := slices.Contains(interest.Topics, lane); err != nil || follows != (row.newer != nil) {
				t.Errorf("the session follows %v (%v); want the role's lane among them: %t", interest.Topics, err, row.newer != nil)
			}
			if row.newer == nil {
				if after.HolderSessionID != "" {
					t.Fatalf("%s still holds the role of a project its token does not name", after.HolderSessionID)
				}
				return
			}
			if after.HolderSessionID != accessSession || after.GrantID != newest.GrantID || after.HolderEpoch() != newest.HolderEpoch() || after.HandedBack {
				t.Fatalf("the role's claim is %q's, grant %q, epoch %d, handed back %t; want it kept by %q with grant %q, epoch %d, not handed back",
					after.HolderSessionID, after.GrantID, after.HolderEpoch(), after.HandedBack, accessSession, newest.GrantID, newest.HolderEpoch())
			}
		})
	}
}

// TestARefusedRegistrationGivesNothingBackThatTheNextOneTookAway: a refused registration takes a role
// or a topic of PRIV from the session, and finds that a newer registration with PRIV has stored its
// entry meanwhile. As it gives back what it took, another refused registration takes PRIV out of that
// entry, and finds nothing left to take. The session has neither the role nor the topic in the end. In
// the control the entry keeps PRIV, and so does the session. The newer registration completes its
// known-session record from the row while the topic is out of it, and the record follows the topic
// again where the session does.
func TestARefusedRegistrationGivesNothingBackThatTheNextOneTookAway(t *testing.T) {
	t.Parallel()
	const role = "PRIV.access-reviewer"
	for _, row := range []struct {
		name            string
		claims, refused bool
	}{
		{"a role", true, true},
		{"control: a role, and no other registration is refused", true, false},
		{"a topic", false, true},
		{"control: a topic, and no other registration is refused", false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			var taking atomic.Int32
			step := func(taken bool) {
				switch {
				case taken && taking.CompareAndSwap(1, 2):
					c.storeNewerEntry(t, "INFRA", "PRIV")
				case !taken && taking.CompareAndSwap(2, 3):
					if !row.claims {
						if err := reconcileFollowedTopics(testwait.Context(t), c.rig.deps, accessSession, nil, true, nil); err != nil {
							t.Errorf("complete the newer registration's record from the row without the topic: %v", err)
						}
						c.requireRecordFollowsPriv(t, false)
					}
					if row.refused {
						narrowStoredProjects(t, c.rig.deps.sessions, accessSession, "INFRA")
					}
				}
			}
			if !row.claims {
				rows := &bucketWriteProbe{beforeUpdate: func(key string) {
					if key == accessSession {
						step(taking.Load() == 1)
					}
				}}
				registry, err := store.Open(t.Context(), c.rig.harness.client.Conn, store.WithReplicas(1), store.WithBucketWrap(rows.wrap))
				if err != nil {
					t.Fatalf("open the listener's interest registry: %v", err)
				}
				t.Cleanup(registry.StopWatch)
				c.rig.deps.registry = registry
			}
			c.registerForProof(t, "INFRA", "PRIV")
			if row.claims {
				requireStatus(t, c.rig.call(t, http.MethodPost, c.token("INFRA", "PRIV"), "/v1/roles/set", `{"session_id":"`+accessSession+`","role":"`+role+`"}`), http.StatusOK, "the claim of a private project's role")
				swapRegistryRoleHandle(t, c.rig.deps.registry, func(base bus.KeyValue) bus.KeyValue {
					claims := &roleWriteKV{KeyValue: base.Legacy(), base: base, role: role, before: step}
					return bus.NewKeyValue(claims, watchHandleFor(claims, base.WatchHandle()), base.Streams())
				})
			}

			taking.Store(1)
			requireStatus(t, c.rig.subscribe(t, c.token("INFRA"), accessSession, c.topics("INFRA", "PRIV")...), http.StatusForbidden, "the registration that asks for a project its token does not name")
			if taking.Load() != 3 {
				t.Fatalf("the refused registration reached step %d, want it to take from the session and to give back", taking.Load())
			}

			interest, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
			if err != nil {
				t.Fatalf("read the session's topics: %v", err)
			}
			if follows := slices.Contains(interest.Topics, c.topics("PRIV")[0]); follows != !row.refused {
				t.Errorf("the session follows %v; want the topic of PRIV among them: %t", interest.Topics, !row.refused)
			}
			if !row.claims {
				c.requireRecordFollowsPriv(t, !row.refused)
				return
			}
			claim, err := c.rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
			if err != nil {
				t.Fatalf("read the role's claim: %v", err)
			}
			if holds := claim.HolderSessionID == accessSession; holds != !row.refused {
				t.Errorf("the role's claim is %q's; want it held by %s: %t", claim.HolderSessionID, accessSession, !row.refused)
			}
		})
	}
}

type roleWriteKV struct {
	natsgo.KeyValue
	base   bus.KeyValue
	role   string
	before func(release bool)
}

func (kv *roleWriteKV) DeleteWithHeader(ctx context.Context, key string, revision uint64, header natsgo.Header) error {
	if key == kv.role {
		kv.before(true)
	}
	return kv.base.DeleteWithHeader(ctx, key, revision, header)
}

func (kv *roleWriteKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &roleWriteJS{KeyValue: inner, kv: kv}
}

type roleWriteJS struct {
	jetstream.KeyValue
	kv *roleWriteKV
}

func (j *roleWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key == j.kv.role {
		j.kv.before(false)
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (c *accessCase) storeNewerEntry(t *testing.T, projects ...string) {
	t.Helper()
	sessions, ctx := c.rig.deps.sessions, testwait.Context(t)
	entry, found, err := sessions.StoredByWriter(ctx, accessSession)
	if err != nil || !found {
		t.Fatalf("read the session's entry: found %t, %v", found, err)
	}
	entry.AdmissionToken, entry.Projects, entry.NarrowedUntil = "newer-admission", projects, 0
	if _, err := sessions.PutWithin(ctx, accessSession, entry, nil); err != nil {
		t.Fatalf("store the newer registration's entry: %v", err)
	}
}

// removesPrivOnAnotherListener returns what a refused registration does on another listener: it takes
// PRIV from the session's entry, and PRIV's topics from its row.
func (c *accessCase) removesPrivOnAnotherListener(t *testing.T) func() {
	t.Helper()
	conn := c.rig.harness.client.Conn
	sessions, err := session.OpenSessionRegistry(t.Context(), conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	registry, err := store.Open(t.Context(), conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	return func() {
		narrowStoredProjects(t, sessions, accessSession, "INFRA")
		if _, err := registry.Remove(testwait.Context(t), accessSession, c.topics("PRIV"), store.RoleReleaseAuthority{}, nil); err != nil {
			t.Errorf("remove the private project's topic: %v", err)
		}
	}
}

type rowBehind struct {
	natsgo.KeyValue
	next *atomic.Pointer[natsgo.KeyValueEntry]
}

func (r rowBehind) Get(key string) (natsgo.KeyValueEntry, error) {
	if behind := r.next.Swap(nil); behind != nil {
		return *behind, nil
	}
	return r.KeyValue.Get(key)
}

// TestARegistrationReadsItsRowFromTheLeaderAfterItsEntry: a refused registration removes a topic
// between the writes of a newer registration's row and of its entry, and the copy that the newer one's
// repair reads the row from is one write behind. The newer registration stores the topic again.
func TestARegistrationReadsItsRowFromTheLeaderAfterItsEntry(t *testing.T) {
	t.Parallel()
	c := newPrivateAccessCase(t, 20*time.Millisecond)
	var next atomic.Pointer[natsgo.KeyValueEntry]
	var bucket natsgo.KeyValue
	rows, err := store.Open(t.Context(), c.rig.harness.client.Conn, store.WithReplicas(1), store.WithBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
		bucket = kv.Legacy()
		return bus.NewKeyValue(rowBehind{KeyValue: bucket, next: &next}, kv.WatchHandle(), kv.Streams())
	}))
	if err != nil {
		t.Fatalf("open the listener's interest registry: %v", err)
	}
	t.Cleanup(rows.StopWatch)
	c.rig.deps.registry = rows
	refuse := c.removesPrivOnAnotherListener(t)
	arm := c.runAt(t, beforeEntryWrite, func() {
		row, err := bucket.Get(accessSession)
		if err != nil {
			t.Errorf("read the newer registration's row: %v", err)
			return
		}
		refuse()
		next.Store(&row)
	})
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.registerForProof(t, "INFRA", "PRIV")

	arm()
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	requireStatus(t, c.rig.call(t, http.MethodPost, c.token("INFRA", "PRIV"), "/v1/interests/subscribe",
		consumerRegistration(accessSession, "epoch-2", c.topics("INFRA", "PRIV")...)), http.StatusOK, "the newer registration")
	if next.Load() != nil {
		t.Fatal("no read of the row was answered by the copy that is one write behind")
	}
	row, _, err := rows.FromLeader(testwait.Context(t), accessSession)
	if err != nil {
		t.Fatalf("read the session's row: %v", err)
	}
	for _, topic := range c.topics("INFRA", "PRIV") {
		if !slices.Contains(row.Topics, topic) {
			t.Errorf("the session's row holds %v, want %s among them", row.Topics, topic)
		}
	}
}

// TestARegistrationKeepsATopicThatARefusalRemovedBeforeItsEntry: another listener's refusal of a
// session's registration takes PRIV and its topic from the session, after a newer registration with a
// token for both found its row already stored and before it stored its entry. While the row cannot be read
// after that, the newer one is answered 503. Sent again, it stores the topic again, and the session is
// relayed both projects' records.
func TestARegistrationKeepsATopicThatARefusalRemovedBeforeItsEntry(t *testing.T) {
	t.Parallel()
	c := newPrivateAccessCase(t, 20*time.Millisecond)
	conn := c.rig.harness.client.Conn
	rowReads := &knownLeaderReads{}
	rows, err := store.Open(t.Context(), conn, store.WithReplicas(1), store.WithBucketWrap(rowReads.wrap))
	if err != nil {
		t.Fatalf("open the listener's interest registry: %v", err)
	}
	t.Cleanup(rows.StopWatch)
	rowReads.openBucket(t, c.rig.url, bus.InterestBucket)
	c.rig.deps.registry = rows
	reached := false
	refuse := c.removesPrivOnAnotherListener(t)
	arm := c.runAt(t, beforeEntryWrite, func() {
		reached = true
		refuse()
		rowReads.arm(accessSession, func(context.Context, int) error { return natsgo.ErrTimeout }, nil)
	})
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	c.registerForProof(t, "INFRA", "PRIV")
	c.requireNone(t)

	arm()
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	newer := func() *httptest.ResponseRecorder {
		return c.rig.call(t, http.MethodPost, c.token("INFRA", "PRIV"), "/v1/interests/subscribe",
			consumerRegistration(accessSession, "epoch-2", c.topics("INFRA", "PRIV")...))
	}
	unread := newer()
	requireStatus(t, unread, http.StatusServiceUnavailable, "the newer registration while its row cannot be read after its entry")
	if !strings.Contains(unread.Body.String(), "after its entry was written") {
		t.Errorf("the answer is %s, want it to name the read of the row after the entry", unread.Body.String())
	}
	if !reached {
		t.Fatal("the race never reached its point")
	}
	rowReads.disarm()
	c.rig.harness.sessionClock.Advance(time.Millisecond)
	requireStatus(t, newer(), http.StatusOK, "the newer registration, sent again")
	c.requireStoredProjects(t, "INFRA", "PRIV")
	c.requireRecordFollowsPriv(t, true)
	relayed := []contracts.Envelope{c.record(t, "INFRA", true), c.record(t, "PRIV", true)}
	requireFrames(t, c.standIn.receive(t, 2), relayed...)
	c.requireNone(t)
}

// TestARegistrationThatFailedStopsNoLaterNarrowing: another person's registration fails and leaves
// the session's record naming no principal. A registration with the session's earlier key and a token
// for INFRA alone is then refused for a topic of PRIV, and takes PRIV from the session where the
// entry is not of the failed registration, or that registration can no longer be under way. An entry
// that a role claim or a gap mark stored again since the failure is still that of the registration
// before it. Control: while the failed registration's own entry may still be of one under way, the
// refused one takes nothing.
func TestARegistrationThatFailedStopsNoLaterNarrowing(t *testing.T) {
	t.Parallel()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	claimed := func(t *testing.T, c *accessCase) {
		requireStatus(t, c.claim(t, c.token(both...)), http.StatusOK, "the session's role claim")
	}
	refreshed := func(t *testing.T, c *accessCase) {
		requireStatus(t, c.claim(t, c.token(both...)), http.StatusServiceUnavailable, "the session's role claim, refused once it stored the entry")
	}
	marked := func(t *testing.T, c *accessCase) {
		if err := c.rig.deps.sessions.SetRepositoryGap(testwait.Context(t), accessSession, "gap-of-the-session", nil); err != nil {
			t.Fatalf("mark a gap on the session's entry: %v", err)
		}
	}
	for _, row := range []struct {
		name  string
		edge  bool
		fails racePoint
		again func(t *testing.T, c *accessCase)
		past  time.Duration
		want  []string
	}{
		{"its entry is stored, and it can no longer be under way", false, insteadOfRecordWrite, nil, listenerSendRequestBudget + knownRecordWriteBound(), own},
		{"its entry is not stored, and a role claim stores the entry again", false, insteadOfEntryWrite, claimed, 0, own},
		{"its entry is not stored, and a gap mark stores the entry again", false, insteadOfEntryWrite, marked, 0, own},
		{"edge, its entry is not stored, and a role claim stores the entry again", true, insteadOfEntryWrite, claimed, 0, own},
		{"control: its entry is stored, and it can still be under way", false, insteadOfRecordWrite, nil, 0, both},
		{"control: its entry is stored and a role claim stores it again, and it can still be under way", false, insteadOfRecordWrite, refreshed, 0, both},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := &accessCase{}
			if row.edge {
				c.rig = newEdgeRigServing(t, both)
			} else {
				c = newPrivateAccessCase(t, 20*time.Millisecond)
			}
			reached := false
			arm := c.runAt(t, row.fails, func() { reached = true })
			proof := c.registerForProof(t, both...)
			arm()
			c.rig.harness.sessionClock.Advance(time.Millisecond)

			requireStatus(t, c.registerAnotherPerson(t, proof, both...), http.StatusBadRequest, "the registration whose write the store refuses")
			if !reached {
				t.Fatal("the registration never came to the write that fails")
			}
			c.requireStoredProjects(t, both...)
			if row.again != nil {
				row.again(t, c)
			}
			if row.past != 0 {
				entry, err := c.rig.deps.sessions.ReadCredential(testwait.Context(t), accessSession)
				if err != nil {
					t.Fatalf("read the session's entry: %v", err)
				}
				c.rig.harness.sessionClock.Set(entry.StoredAt.Add(row.past))
			}

			refused := c.rig.subscribe(t, c.token(own...), accessSession, c.topics(both...)...)

			requireStatus(t, refused, http.StatusForbidden, "the registration that asks for a project its token does not name")
			c.requireStoredProjects(t, row.want...)
		})
	}
}

// TestASupersededRegistrationRenewsNothingInAListOutage: a registration takes a project from the
// session's entry that its token does not name, and is then answered 503 before it is admitted,
// because the list of private projects, which its topic of another project needs, cannot be read.
// Where a newer registration is stored while it takes that project, it renews neither the newer
// entry nor a role of the session, and writes no presence record. Control: with nothing newer it
// renews both roles and writes the record.
func TestASupersededRegistrationRenewsNothingInAListOutage(t *testing.T) {
	t.Parallel()
	for _, superseded := range []bool{true, false} {
		name := "control: nothing newer"
		if superseded {
			name = "a newer registration"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entries := &bucketWriteProbe{}
			holder, blind := newOutageHolder(t, true, session.WithSessionBucketWrap(entries.wrap))
			sessions, registry := holder.deps.sessions, holder.deps.registry
			entry, err := sessions.Get(privIntruder)
			if err != nil {
				t.Fatalf("read the session's entry: %v", err)
			}
			entry.Projects = []string{"INFRA", "OPS"}
			if err := sessions.Put(privIntruder, entry); err != nil {
				t.Fatalf("name a project more in the session's entry: %v", err)
			}
			elsewhere, err := session.OpenSessionRegistry(t.Context(), holder.harness.client.Conn, session.WithSessionReplicas(1))
			if err != nil {
				t.Fatalf("open another listener's session registry: %v", err)
			}
			t.Cleanup(elsewhere.StopWatch)
			var reached atomic.Bool
			var newer session.EntryCredential
			narrowing := func(key string) {
				if key != privIntruder || !reached.CompareAndSwap(false, true) || !superseded {
					return
				}
				entry.AdmissionToken, entry.Projects = "newer", []string{"INFRA"}
				if err := elsewhere.Put(privIntruder, entry); err != nil {
					t.Errorf("store the newer registration: %v", err)
				}
				var err error
				if newer, err = elsewhere.ReadCredential(testwait.Context(t), privIntruder); err != nil {
					t.Errorf("read the newer registration: %v", err)
				}
			}
			entries.set(func() { entries.beforeUpdate = narrowing })
			roles := []string{holder.own, holder.unnamed}
			before := map[string]store.RoleClaim{}
			for _, role := range roles {
				before[role] = epochLeaderClaim(t, registry, role)
			}
			records := keepPresence(t, holder.sessionConsumerRig)
			blind()

			requirePrivateListOutage(t, holder.register(t, holdingProcess, nil, []string{"notifications.dispatch.issue.PUB.PUB-1"}), "the registration")

			if !reached.Load() {
				t.Fatal("the registration narrowed no entry")
			}
			for _, role := range roles {
				if renewed := epochLeaderClaim(t, registry, role).Revision != before[role].Revision; renewed == superseded {
					t.Errorf("%s was renewed: %t, want %t", role, renewed, !superseded)
				}
			}
			if after, err := elsewhere.ReadCredential(testwait.Context(t), privIntruder); superseded && (err != nil || !after.StoredAt.Equal(newer.StoredAt)) {
				t.Errorf("the session's entry was stored at %v (%v), want the newer registration's of %v", after.StoredAt, err, newer.StoredAt)
			}
			records.requireHeld(t, privIntruder, "after the registration", map[string]bool{holdingProcess: !superseded})
		})
	}
}

func TestARegistrationThatCannotReadTheListOfPrivateProjectsAsksAgain(t *testing.T) {
	t.Parallel()
	c := newPrivateAccessCase(t, 20*time.Millisecond)
	counted := countsRefusals(c.rig.deps)
	c.registerForProof(t, "INFRA", "PRIV")
	requireStatus(t, c.claimWith(t, c.rig.caller, c.token("INFRA", "PRIV"), accessSession), http.StatusOK, "the session's claim")
	list := &c.private.private.view
	readable := list.Swap(nil)
	stopKnownRecord(t, c.private, accessSession, func(context.Context, int) error {
		list.Store(readable)
		return nil
	})
	register := func() *httptest.ResponseRecorder {
		return c.rig.subscribe(t, c.token("INFRA"), accessSession, c.topics("INFRA", "PRIV")...)
	}

	requirePrivateListOutage(t, register(), "the registration that could not read the list at first")
	counted(t, refusal.PrivateProjectsUnknown, 1)
	requireStatus(t, register(), http.StatusForbidden, "the registration made again")
	c.requireHolder(t, accessRole, "")
}

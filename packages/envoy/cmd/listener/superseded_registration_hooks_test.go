//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type racePoint int

const (
	onceJudged racePoint = iota
	beforeEntryWrite
	beforeRecordWrite
	insteadOfRecordWrite
)

// runAt opens the listener's session stores again so that step runs once after arm, at point of the
// next registration or role claim of the session: between the read that judges it and its next read
// of the session's entry, before its first write of that entry, or before the write of the record
// that follows a new entry, or in place of that write, which the store then refuses.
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
	}
	conn := c.rig.harness.client.Conn
	c.rig.deps.known = openKnownSessionsOn(t, conn, time.Now, session.WithKnownSessionBucketWrap(onRecords))
	sessions, err := session.OpenSessionRegistry(t.Context(), conn, session.WithSessionReplicas(1), session.WithSessionBucketWrap(onEntries))
	if err != nil {
		t.Fatalf("open the listener's session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	c.rig.deps.sessions = sessions
	if point == onceJudged {
		recordReads.open(t, c.rig.url)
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
	for _, row := range []struct {
		name  string
		edge  bool
		point racePoint
		newer request
	}{
		{"ordinary, another person's, stored once the refused one is judged", false, onceJudged, anotherPerson},
		{"ordinary, another person's, whose record is not written yet", false, beforeRecordWrite, anotherPerson},
		{"ordinary, the same person's, stored once the refused one is judged", false, onceJudged, samePerson},
		{"edge, the same person's, stored once the refused one is judged", true, onceJudged, samePerson},
		{"edge, the same person's, whose entry is not written yet", true, beforeEntryWrite, samePerson},
		{"edge, a role claim, whose entry is not written yet", true, beforeEntryWrite, roleClaim},
		{"control: ordinary, nothing newer", false, onceJudged, nil},
		{"control: edge, nothing newer", true, onceJudged, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const nakDelay = 20 * time.Millisecond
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
			}
			first, second := refuse, proceed
			if row.point != onceJudged {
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
			want := own
			if row.newer != nil {
				requireStatus(t, newer, http.StatusOK, "the newer registration or claim")
				want = both
			}
			c.requireStoredProjects(t, want...)
			if !row.edge {
				interest, _, err := c.rig.deps.registry.FromLeader(testwait.Context(t), accessSession)
				if follows := slices.Contains(interest.Topics, contracts.DispatchRecordTopicPrefix+"PRIV.>"); err != nil || follows != (row.newer != nil) {
					t.Fatalf("the session follows %v (%v); want PRIV's records among them: %t", interest.Topics, err, row.newer != nil)
				}
			}
			relayed := []contracts.Envelope{c.record(t, "INFRA", true)}
			if record := c.record(t, "PRIV", true); row.newer != nil {
				relayed = append(relayed, record)
			}
			requireFrames(t, c.standIn.receive(t, len(relayed)), relayed...)
			c.requireNone(t)
		})
	}
}

// TestARegistrationThatFailedStopsNoLaterNarrowing: another person's registration stores the session's
// entry with both projects, and the store then refuses its record, so the record names no principal
// and the entry stays newer than it. Once that registration can no longer be under way, a refused
// registration with a token for INFRA alone takes PRIV from the session. Control: before that, it
// takes nothing.
func TestARegistrationThatFailedStopsNoLaterNarrowing(t *testing.T) {
	t.Parallel()
	both, own := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	for _, row := range []struct {
		name string
		past time.Duration
		want []string
	}{
		{"once it can no longer be under way", listenerSendRequestBudget + knownRecordWriteBound(), own},
		{"control: while it still can", 0, both},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newPrivateAccessCase(t, 20*time.Millisecond)
			reached := false
			arm := c.runAt(t, insteadOfRecordWrite, func() { reached = true })
			proof := c.registerForProof(t, both...)
			arm()
			c.rig.harness.sessionClock.Advance(time.Millisecond)

			requireStatus(t, c.registerAnotherPerson(t, proof, both...), http.StatusBadRequest, "the registration whose record the store refuses")
			if !reached {
				t.Fatal("the registration never came to write its record")
			}
			c.requireStoredProjects(t, both...)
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

// TestAListOutageRenewsOnlyTheRegistrationItWouldAdmit: a token for a session names projects, and only the
// known-session record says who may register the session. A topic of another project needs the list of private
// projects before the registration is admitted.
func TestAListOutageRenewsOnlyTheRegistrationItWouldAdmit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                       string
		another, unreadable, renew bool
	}{
		{name: "control: the session's own", renew: true},
		{name: "another person's, with another key", another: true},
		{name: "beside a record that nobody can read", unreadable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			holder, blind := newOutageHolder(t, true)
			sessions, registry := holder.deps.sessions, holder.deps.registry
			roles := []string{holder.own, holder.unnamed}
			before := map[string]store.RoleClaim{}
			for _, role := range roles {
				before[role] = epochLeaderClaim(t, registry, role)
			}
			entry, err := sessions.ReadCredential(testwait.Context(t), privIntruder)
			if err != nil {
				t.Fatalf("read the session's entry: %v", err)
			}
			records := keepPresence(t, holder.sessionConsumerRig)
			token := holder.namedToken(privIntruder, "INFRA")
			if row.another {
				holder.caller, token = ciphertokentest.NewCaller(t), "token-of-another-person"
				answer := sessionAnswer(privIntruder, "eve@example.com", holder.caller.JKT())
				answer.ProjectScope, answer.Projects = ciphertoken.ProjectScopeNamed, []string{"INFRA"}
				holder.broker.Says(token, answer)
			}
			if row.unreadable {
				holder.deps.known = openKnownSessionsOn(t, holder.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(withNoLeader))
			}
			blind()

			answer := holder.registerWith(t, token, privIntruder, holdingProcess, nil, []string{"notifications.dispatch.issue.PUB.PUB-1"})

			if row.another {
				requireStatus(t, answer, http.StatusForbidden, "the registration of another person")
			} else {
				requirePrivateListOutage(t, answer, "the registration")
			}
			for _, role := range roles {
				if renewed := epochLeaderClaim(t, registry, role).Revision != before[role].Revision; renewed != row.renew {
					t.Errorf("%s was renewed: %t, want %t", role, renewed, row.renew)
				}
				if _, failed := registry.RenewalFailedWithin(role, privIntruder, time.Hour); failed != row.unreadable {
					t.Errorf("%s has a renewal failure on record: %t, want %t", role, failed, row.unreadable)
				}
			}
			if after, err := sessions.ReadCredential(testwait.Context(t), privIntruder); err != nil || after.StoredAt.Equal(entry.StoredAt) == row.renew {
				t.Errorf("the session's entry was stored at %v (%v), before the registration at %v; want it renewed: %t", after.StoredAt, err, entry.StoredAt, row.renew)
			}
			records.requireHeld(t, privIntruder, "after the registration", map[string]bool{holdingProcess: row.renew})
		})
	}
}

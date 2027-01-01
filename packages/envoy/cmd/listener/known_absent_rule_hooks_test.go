//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// beside answers another listener on c's bus, with its own stores and locks, that takes c's tokens.
func (l storelessListener) beside(t *testing.T, c *accessCase) *accessCase {
	t.Helper()
	if l.edge {
		other := c.anotherEdge(t, "test-machine")
		presenceWithoutBucket(other.rig.sessionConsumerRig, other.rig.harness.client.JS())
		other.openStore(t)
		return other
	}
	private := newPrivateRigWith(t, privateRigOptions{url: c.rig.url, noBucket: true})
	private.read(t)
	private.broker, private.caller, private.brokers = c.rig.broker, c.rig.caller, c.private.brokers
	presenceWithoutBucket(private.sessionConsumerRig, private.harness.client.JS())
	private.rebuildRoutes()
	return &accessCase{private: private, rig: private.edgeRig}
}

func (c *accessCase) reopenSessions(t *testing.T, wrap func(bus.KeyValue) bus.KeyValue) {
	t.Helper()
	sessions, err := session.OpenSessionRegistry(t.Context(), c.rig.harness.client.Conn, session.WithSessionReplicas(1),
		session.WithSessionClock(c.rig.harness.sessionClock.Now), session.WithSessionBucketWrap(wrap))
	if err != nil {
		t.Fatalf("open the listener's session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	waitForSessions(t, sessions)
	c.rig.deps.sessions = sessions
}

// TestAStrangersRequestThatPassedItsCheckChangesNothing: a stranger's request passes its first check
// while the session has no entry that names the session's key. Before the request writes the entry or
// deletes it, the session registers with its own key through another listener. The stranger's request
// is refused, the entry and the presence record stay the session's, and an edge listener's memory
// names what it named before the request.
func TestAStrangersRequestThatPassedItsCheckChangesNothing(t *testing.T) {
	t.Parallel()
	none := func(*testing.T, *accessCase, *accessCase, storelessSession, keyHolder) {}
	withoutAKey := func(t *testing.T, c, _ *accessCase, s storelessSession, _ keyHolder) {
		t.Helper()
		entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Title: s.id, Projects: []string{}, AdmissionToken: session.NewAdmissionToken("", "")}
		if _, err := c.rig.deps.sessions.PutWithin(testwait.Context(t), s.id, entry, nil); err != nil {
			t.Fatalf("store the entry of a registration without a key: %v", err)
		}
		if _, err := c.rig.deps.registry.Upsert(store.Interest{SessionID: s.id, MachineID: "test-machine"}, []string{contracts.LegacyAgentSubject(s.id)}); err != nil {
			t.Fatalf("store the session's topics: %v", err)
		}
	}
	strangersOwn := func(t *testing.T, c, other *accessCase, s storelessSession, stranger keyHolder) {
		t.Helper()
		requireStatus(t, s.registers(t, c, stranger, stranger.token(c, s.id, "INFRA"), "INFRA"), http.StatusOK, "the stranger's registration of a session with no entry")
		c.endEntries()
		other.endEntries()
	}
	for _, listener := range storelessListeners {
		for _, row := range []struct {
			name    string
			start   func(t *testing.T, c, other *accessCase, s storelessSession, stranger keyHolder)
			request sessionRequest
		}{
			{name: "a registration of a session with no entry", start: none, request: registrationRequest},
			{name: "a registration of a session that registered without a key", start: withoutAKey, request: registrationRequest},
			{name: "a role claim for a session that registered without a key", start: withoutAKey, request: claimRequest},
			{name: "a deletion of the stranger's own entry, past its lifetime", start: strangersOwn, request: deletionRequest},
		} {
			t.Run(listener.String()+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				c := listener.start(t)
				other := listener.beside(t, c)
				writes := &bucketWriteProbe{}
				c.reopenSessions(t, writes.wrap)
				listener.lose(t, c, other)
				owner, stranger := ownerOf(c), strangerTo(t)
				s, projects := storelessSession{"ses_storeless_raced", []string{"OSS"}}, []string{"INFRA"}
				row.start(t, c, other, s, stranger)
				ownToken, strangersToken := owner.token(c, s.id, s.projects...), stranger.token(c, s.id, projects...)

				var overtaken atomic.Bool
				var own *httptest.ResponseRecorder
				var registered session.SessionEntry
				var present uint64
				var readErr error
				writes.set(func() {
					writes.beforeSend = func(_, key string) error {
						if key != s.id || !overtaken.CompareAndSwap(false, true) {
							return nil
						}
						own = s.registers(t, other, owner, ownToken, s.projects...)
						registered, _, readErr = other.rig.harness.sessions.StoredByWriter(testwait.Context(t), s.id)
						present = s.presence(t, other)
						return nil
					}
				})
				before, _ := c.rig.relays.delivery.admissions.of(s.id)
				counted := countsRefusals(c.rig.deps)
				answer := row.request.send(t, c, stranger, strangersToken, s, projects)
				if !overtaken.Load() {
					t.Fatalf("UNKNOWN: the stranger's request sent no write of the session's entry, so nothing overtook it: status %d (%s)", answer.Code, answer.Body.String())
				}
				requireStatus(t, own, http.StatusOK, "the session's registration through the other listener")
				if readErr != nil || !slices.Equal(registered.Projects, s.projects) {
					t.Fatalf("UNKNOWN: the session's registration left the entry %+v (%v), want one that names %v", registered, readErr, s.projects)
				}

				requireStoreMissing(t, answer, row.name)
				if row.request.name == registrationRequest.name {
					counted(t, refusal.KnownRecordUnreadable, 1)
				}
				role := s.askedRole(projects)
				after := s.state(t, c, role)
				if !after.Found || !slices.Equal(after.Projects, s.projects) || after.AdmissionToken != registered.AdmissionToken || after.UpdatedAt != registered.UpdatedAt {
					t.Errorf("the entry (found %t) names %v under %q, of %d, want the session's own: %v under %q, of %d",
						after.Found, after.Projects, after.AdmissionToken, after.UpdatedAt, s.projects, registered.AdmissionToken, registered.UpdatedAt)
				}
				if holder := after.Holders[role]; holder != "" {
					t.Errorf("%s is held by %q, want nobody", role, holder)
				}
				if !slices.Equal(after.Admitted, before) {
					t.Errorf("the edge listener's memory names %v, want %v as before the stranger's request", after.Admitted, before)
				}
				if present == 0 || after.Presence != present {
					t.Errorf("the session's presence record is at revision %d, want the %d that its own registration wrote", after.Presence, present)
				}
			})
		}
	}
}

// TestADeletionRemovesNoEntryThatTheLeaderRefusesToRead: a deletion or an unsubscribe that cannot read
// the session's entry cannot tell whose the session is. It is refused, a stranger's and also the
// session's own. In the last row the first look at the entry was answered, and the deletion itself
// could not read it.
func TestADeletionRemovesNoEntryThatTheLeaderRefusesToRead(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		for _, row := range []struct {
			by       string
			own      bool
			request  sessionRequest
			answered int
		}{
			{"a stranger's", false, deletionRequest, 0},
			{"a stranger's", false, interestDeletionRequest, 0},
			{"a stranger's", false, unsubscribeRequest, 0},
			{"the session's own", true, interestDeletionRequest, 0},
			{"the session's own", true, unsubscribeRequest, 0},
			{"the session's own", true, deletionRequest, 1},
		} {
			t.Run(fmt.Sprintf("%s/%s, %s", listener, row.request.name, row.by), func(t *testing.T) {
				t.Parallel()
				removesNothingUnread(t, listener, row.request, row.own, row.answered)
			})
		}
	}
}

func refusedRead(context.Context, int) error {
	return fmt.Errorf("read the session's entry: %w", bus.ErrRefused)
}

func removesNothingUnread(t *testing.T, listener storelessListener, request sessionRequest, own bool, answered int) {
	t.Helper()
	c := listener.start(t)
	owner, by := ownerOf(c), strangerTo(t)
	if own {
		by = owner
	}
	reads := &knownLeaderReads{}
	reads.openBucket(t, c.rig.url, bus.SessionBucket)
	c.reopenSessions(t, reads.wrap)
	s := storelessSession{"ses_storeless_unread", []string{"OSS", "PRIV"}}
	s.startWith(t, c, owner.token(c, s.id, s.projects...))
	listener.lose(t, c)
	token := by.token(c, s.id, s.projects...)

	var refused atomic.Int64
	reads.arm(s.id, func(_ context.Context, n int) error {
		if n <= answered {
			return nil
		}
		refused.Add(1)
		return fmt.Errorf("read the session's entry: %w", bus.ErrRefused)
	}, nil)
	request.requireRefused(t, c, by, token, s, s.projects)
	if refused.Load() == 0 {
		t.Fatal("UNKNOWN: no leader read of the entry was refused")
	}
}

// TestAStrangerNarrowsNoEdgesMemoryWhileTheSessionsEntryCannotBeRead: the store is open and has lost
// the session's record, and the session's entry cannot be read either, so nothing says whose the
// session is. A stranger registers it with a token that leaves out one of its projects, for that
// token's topics alone and for a topic of another project too. An edge listener's memory of the
// session's projects stays as it was, since it would give the session's frames back while the two
// differ.
func TestAStrangerNarrowsNoEdgesMemoryWhileTheSessionsEntryCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, read := range []struct {
		name string
		at   func(context.Context, int) error
	}{
		{"does not answer", func(context.Context, int) error { return errors.New("the leader of the sessions does not answer") }},
		{"refuses the read", refusedRead},
	} {
		for _, asked := range [][]string{{"PRIV"}, {"OSS", "PRIV"}} {
			t.Run(fmt.Sprintf("the leader %s/topics of %v", read.name, asked), func(t *testing.T) {
				t.Parallel()
				c := storelessListener{edge: true}.start(t)
				reads := &knownLeaderReads{}
				reads.openBucket(t, c.rig.url, bus.SessionBucket)
				c.reopenSessions(t, reads.wrap)
				owner, stranger := ownerOf(c), strangerTo(t)
				s := storelessSession{"ses_unread_entry", []string{"OSS", "PRIV"}}
				s.startWith(t, c, owner.token(c, s.id, s.projects...))
				if err := c.knownRecords(t).Delete(s.id); err != nil {
					t.Fatalf("delete the session's known-session record: %v", err)
				}
				before := s.state(t, c)
				if !slices.Equal(before.Admitted, s.projects) {
					t.Fatalf("UNKNOWN: the edge listener's memory names %v before the stranger's registration, want %v", before.Admitted, s.projects)
				}
				token := stranger.token(c, s.id, "PRIV")
				reads.arm(s.id, read.at, nil)
				answer := stranger.call(t, c, token, http.MethodPost, subscribeRoute, consumerRegistration(s.id, "epoch-1", c.topics(asked...)...))
				reads.disarm()
				requireStoreMissing(t, answer, "the stranger's registration")
				requireSameState(t, s.state(t, c), before)
			})
		}
	}
}

// TestAStrangerRenewsNothingThroughAnOutageWhileTheSessionsRecordCannotBeRead: neither the list that a
// registration needs nor the session's known-session record can be read. The session's own
// registration renews its entry, and a stranger's does not, and leaves no missed renewal of the
// session's role either: such a record keeps a new process of the session from taking the role over.
// Where the session's entry cannot be read as well, nobody can be told from the session itself, so the
// missed renewal is recorded. A stranger renews nothing there either, though the renewal can read the
// entry again.
// The session registers once more after its claim: an outage renews no claim that names no process,
// unless a registration without one has renewed it before.
func TestAStrangerRenewsNothingThroughAnOutageWhileTheSessionsRecordCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		edge, silent bool
	}{{false, false}, {false, true}, {true, false}, {true, true}} {
		t.Run(fmt.Sprintf("edge: %t/the read of the record ends with its time: %t", row.edge, row.silent), func(t *testing.T) {
			t.Parallel()
			c := storelessListener{edge: row.edge}.start(t)
			reads := &knownLeaderReads{}
			c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
			reads.open(t, c.rig.url)
			entries := &knownLeaderReads{}
			entries.openBucket(t, c.rig.url, bus.SessionBucket)
			c.reopenSessions(t, entries.wrap)
			c.reroute(t)
			owner, stranger := ownerOf(c), strangerTo(t)
			s := storelessSession{"ses_storeless_outage", []string{"OSS"}}
			ownToken := owner.token(c, s.id, s.projects...)
			s.startWith(t, c, ownToken)
			requireStatus(t, s.registers(t, c, owner, ownToken, s.projects...), http.StatusOK, "the registration that renews the claim")
			asked := c.blind()
			started, fake := make(chan struct{}, 1), clocktest.New(time.Now())
			if row.silent {
				c.rig.deps.clock = fake
			}
			reads.arm(s.id, func(ctx context.Context, _ int) error {
				if row.silent {
					started <- struct{}{}
					<-ctx.Done()
					return ctx.Err()
				}
				return errors.New("the leader of the known sessions does not answer")
			}, nil)

			before := s.state(t, c)
			for _, registration := range []struct {
				name           string
				by             keyHolder
				unread         int
				renews, missed bool
			}{
				{"a stranger's registration", stranger, 0, false, false},
				{"the session's own registration, with its entry unread", owner, math.MaxInt, false, true},
				{"the session's own registration", owner, 0, true, false},
				{"a stranger's registration, with the first read of the entry failed", stranger, 1, false, true},
			} {
				if registration.unread > 0 {
					before = s.state(t, c)
					entries.arm(s.id, func(_ context.Context, read int) error {
						if read > registration.unread {
							return nil
						}
						return errors.New("the leader of the sessions does not answer")
					}, nil)
				}
				token, answered := registration.by.token(c, s.id, s.projects...), make(chan *httptest.ResponseRecorder, 1)
				go func() {
					answered <- registration.by.call(t, c, token, http.MethodPost, subscribeRoute, consumerRegistration(s.id, "epoch-1", asked))
				}()
				if row.silent {
					testwait.Receive(t, "the read of the session's record to start", started)
					fake.Advance(c.rig.deps.registrationBudgetOr() / outageReadShare)
				}
				requireStatus(t, testwait.Receive(t, "the answer to "+registration.name, answered), http.StatusServiceUnavailable, registration.name)
				entries.disarm()
				after := s.state(t, c)
				if renewed := after.UpdatedAt > before.UpdatedAt && after.Presence > before.Presence; renewed != registration.renews {
					t.Errorf("%s moved the entry's time from %d to %d and the presence record from %d to %d, want both renewed: %t",
						registration.name, before.UpdatedAt, after.UpdatedAt, before.Presence, after.Presence, registration.renews)
				}
				if failure, missed := c.rig.deps.registry.RenewalFailedWithin(s.roles()[0], s.id, time.Hour); missed != registration.missed {
					t.Errorf("%s left a missed renewal of the session's role: %t (%v), want %t", registration.name, missed, failure.Err, registration.missed)
				}
			}
		})
	}
}

// TestARefusedRegistrationFreesNoRoleThatANewerOneHolds: a session holds a role of PRIV. A
// registration without PRIV is refused, and a newer one with PRIV is stored before the refused one
// starts to free the role. A third session claims the role whenever it finds it free. The role stays
// with the first session, also where the entry cannot be read from then on. In the
// control the newer one is without PRIV too, and the role is freed.
func TestARefusedRegistrationFreesNoRoleThatANewerOneHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		newer  []string
		unread bool
		answer int
		holder string
	}{
		{"the newer registration names the role's project", []string{"INFRA", "PRIV"}, false, http.StatusForbidden, accessSession},
		{"the leader refuses to read the newer one's entry", []string{"INFRA", "PRIV"}, true, http.StatusServiceUnavailable, accessSession},
		{"control: the newer registration does not name it", []string{"INFRA"}, false, http.StatusForbidden, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			refusedAfterANewerOne(t, row.newer, row.unread, row.answer, row.holder)
		})
	}
}

func refusedAfterANewerOne(t *testing.T, newer []string, unread bool, answer int, holder string) {
	t.Helper()
	const peer = "ses_access_peer"
	c := newPrivateAccessCase(t, 20*time.Millisecond)
	var refusing, stored, claimed atomic.Bool
	entries, reads := &bucketWriteProbe{}, &knownLeaderReads{}
	reads.openBucket(t, c.rig.url, bus.SessionBucket)
	c.reopenSessions(t, func(kv bus.KeyValue) bus.KeyValue { return reads.wrap(entries.wrap(kv)) })
	c.registerForProof(t, "INFRA", "PRIV")
	requireStatus(t, c.claimWith(t, c.rig.caller, c.token("INFRA", "PRIV"), accessSession), http.StatusOK, "the session's claim")
	peerToken := c.rig.personToken(peer, "PRIV")
	requireStatus(t, c.rig.subscribe(t, peerToken, peer), http.StatusOK, "the third session's registration")

	entries.set(func() {
		entries.after = func(write observedBucketWrite) {
			if write.key == accessSession && refusing.Load() && stored.CompareAndSwap(false, true) {
				c.rig.harness.sessionClock.Advance(time.Millisecond)
				c.storeNewerEntry(t, newer...)
				if unread {
					reads.arm(accessSession, refusedRead, nil)
				}
			}
		}
	})
	swapRegistryRoleHandle(t, c.rig.deps.registry, func(base bus.KeyValue) bus.KeyValue {
		claims := &roleWriteKV{KeyValue: base.Legacy(), base: base, role: accessRole, before: func(release bool) {
			if !release && refusing.Load() && claimed.CompareAndSwap(false, true) {
				c.claimWith(t, c.rig.caller, peerToken, peer)
			}
		}}
		return bus.NewKeyValue(claims, watchHandleFor(claims, base.WatchHandle()), base.Streams())
	})

	refusing.Store(true)
	requireStatus(t, c.rig.subscribe(t, c.token("INFRA"), accessSession, c.topics("INFRA", "PRIV")...), answer, "the registration that asks for a project its token does not name")
	refusing.Store(false)
	reads.disarm()
	if !stored.Load() {
		t.Fatal("UNKNOWN: the refused registration did not narrow the entry, so no newer registration was stored before it freed the role")
	}
	c.requireStoredProjects(t, newer...)
	c.requireHolder(t, accessRole, holder)
}

// TestAnEdgePassKeepsATopicThatARegistrationAllowsMeanwhile: acme/two leaves PRIV and is INFRA's now.
// An edge listener's pass judges that it leaves a session of PRIV, and before the pass removes the
// topic, the session registers with INFRA as well. The topic stays, and an event stored before the
// pass ends arrives. Where the entry cannot be read after the removal, the pass stores the topic
// again, and a later one removes it from a session that did not register. In the control no registration
// comes, and the topic leaves. The known-session record is completed from the row while the topic is out
// of it, and names the topic after the pass only where the record's own projects hold the repository,
// with the point from which the session follows it.
func TestAnEdgePassKeepsATopicThatARegistrationAllowsMeanwhile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		registers, unread bool
	}{
		{name: "the session registers with the repository's project", registers: true},
		{name: "the leader refuses to read the entry", unread: true},
		{name: "the session registers with the repository's project, and the leader refuses to read the entry", registers: true, unread: true},
		{name: "control: no registration"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c, _ := newClaimCase(t, true)
			c.rig.repositories.serve("INFRA", "PRIV")
			c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
			rows := &bucketWriteProbe{}
			registry, err := store.Open(t.Context(), c.rig.harness.client.Conn, store.WithReplicas(1), store.WithBucketWrap(rows.wrap))
			if err != nil {
				t.Fatalf("open the listener's interest registry: %v", err)
			}
			t.Cleanup(registry.StopWatch)
			waitForRegistry(t, registry)
			c.rig.deps.registry = registry
			reads := &knownLeaderReads{}
			reads.openBucket(t, c.rig.url, bus.SessionBucket)
			c.reopenSessions(t, reads.wrap)
			c.rig.tick(t)
			c.register(t, http.StatusOK, c.token("PRIV"), append(c.topics("PRIV"), edgeRowTwo)...)
			c.requireNone(t)
			c.rig.repositories.answer("PRIV", "acme/pub")
			c.rig.repositories.answer("INFRA", "acme/priv", "acme/two")
			c.rig.tick(t)
			c.followedAfter(t, edgeRowTwo, 41)

			var held, released, completed atomic.Bool
			removing, letGo := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(letGo) })
			t.Cleanup(release)
			rows.set(func() {
				rows.beforeUpdate = func(key string) {
					if key == accessSession && held.CompareAndSwap(false, true) {
						close(removing)
						<-letGo
					}
				}
				rows.after = func(write observedBucketWrite) {
					if write.key != accessSession || !released.Load() || !completed.CompareAndSwap(false, true) {
						return
					}
					if err := reconcileFollowedTopics(testwait.Context(t), c.rig.deps, accessSession, nil, true, nil); err != nil {
						t.Errorf("complete the session's record from the row without the topic: %v", err)
					}
				}
			})
			passes := c.rig.reader.passes.Load()
			c.rig.ticks <- time.Now()
			testwait.Receive(t, "the pass to remove the topic of acme/two", removing)
			var stored contracts.Envelope
			if row.registers {
				answer := c.rig.subscribe(t, c.token("INFRA", "PRIV"), accessSession, append(c.topics("INFRA", "PRIV"), edgeRowTwo)...)
				requireStatus(t, answer, http.StatusOK, "the registration with INFRA")
				stored = c.rig.storeGithubEvent(t, "acme/two", "pr.1")
			}
			if row.unread {
				reads.arm(accessSession, refusedRead, nil)
			}
			released.Store(true)
			release()
			testwait.Eventually(t, "the pass to end", func() bool { return c.rig.reader.passes.Load() > passes })
			if !completed.Load() {
				t.Fatal("the pass removed no topic")
			}

			if topics := bucketInterestRow(t, c.rig.harness.client, accessSession).Topics; slices.Contains(topics, edgeRowTwo) != (row.registers || row.unread) {
				t.Fatalf("the session follows %v after the pass; want %s among them: %t", topics, edgeRowTwo, row.registers || row.unread)
			}
			record, found, err := c.rig.deps.known.Read(testwait.Context(t), accessSession)
			if err != nil || !found || slices.Contains(record.Topics, edgeRowTwo) != row.registers {
				t.Fatalf("the known-session record holds topics %v after the pass (found %t, %v); want %s among them: %t", record.Topics, found, err, edgeRowTwo, row.registers)
			}
			if row.unread {
				reads.disarm()
				c.rig.tick(t)
				if topics := bucketInterestRow(t, c.rig.harness.client, accessSession).Topics; slices.Contains(topics, edgeRowTwo) != row.registers {
					t.Errorf("the session follows %v once a pass could read its entry; want %s among them: %t", topics, edgeRowTwo, row.registers)
				}
			}
			if row.registers {
				c.requireFollowedAfter(t, edgeRowTwo, 41)
				requireFrames(t, c.standIn.receive(t, 1), stored)
			}
		})
	}
}

// TestARegistrationHeldBehindAnEdgesPassIsSentAgain: acme/two leaves PRIV and is INFRA's now. An edge
// listener's pass has removed the topic from a session of PRIV. The session registers with INFRA as well
// and does not ask for the topic, so it stores its row without it, and is about to write its record. The
// pass stores the topic again. The registration then answers a 503 that it may retry, since its record
// is of a row that has changed since, and its retry records the topic.
func TestARegistrationHeldBehindAnEdgesPassIsSentAgain(t *testing.T) {
	t.Parallel()
	c, _ := newClaimCase(t, true)
	c.rig.repositories.serve("INFRA", "PRIV")
	var armed, started, reached atomic.Bool
	atRecord, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	ended := make(chan *httptest.ResponseRecorder, 1)
	register := func() *httptest.ResponseRecorder {
		return c.rig.subscribe(t, c.token("INFRA", "PRIV"), accessSession, c.topics("INFRA", "PRIV")...)
	}
	records := &bucketWriteProbe{beforeSend: func(_, key string) error {
		if key == accessSession && started.Load() && reached.CompareAndSwap(false, true) {
			close(atRecord)
			<-held
		}
		return nil
	}}
	rows := &bucketWriteProbe{after: func(write observedBucketWrite) {
		if write.key != accessSession || !armed.Load() || !started.CompareAndSwap(false, true) {
			return
		}
		go func() { ended <- register() }()
		testwait.Receive(t, "the registration with INFRA to reach the write of its record", atRecord)
	}}
	c.openBuckets(t, rows.wrap, func(kv bus.KeyValue) bus.KeyValue { return kv }, records.wrap)
	waitForRegistry(t, c.rig.deps.registry)
	waitForSessions(t, c.rig.deps.sessions)
	c.rig.tick(t)
	c.register(t, http.StatusOK, c.token("PRIV"), append(c.topics("PRIV"), edgeRowTwo)...)
	c.rig.repositories.answer("PRIV", "acme/pub")
	c.rig.repositories.answer("INFRA", "acme/priv", "acme/two")
	c.rig.tick(t)

	armed.Store(true)
	c.rig.tick(t)
	if !reached.Load() {
		t.Fatal("UNKNOWN: the registration with INFRA did not reach the write of its record during the pass")
	}
	if topics := bucketInterestRow(t, c.rig.harness.client, accessSession).Topics; !slices.Contains(topics, edgeRowTwo) {
		t.Fatalf("the session follows %v after the pass, want %s among them", topics, edgeRowTwo)
	}

	release()
	first := testwait.Receive(t, "the registration with INFRA to end", ended)
	requireStatus(t, first, http.StatusServiceUnavailable, "the registration with INFRA")
	if after := first.Header().Get("Retry-After"); after != "1" || !strings.Contains(first.Body.String(), listenerwire.CodeAnswerUnrecorded) {
		t.Errorf("the registration with INFRA is answered %s with Retry-After %q, want %s with Retry-After 1", first.Body.String(), after, listenerwire.CodeAnswerUnrecorded)
	}
	requireStatus(t, register(), http.StatusOK, "the retry of the registration with INFRA")
	record, found, err := c.rig.deps.known.Read(testwait.Context(t), accessSession)
	if err != nil || !found || !slices.Contains(record.Topics, edgeRowTwo) {
		t.Errorf("the known-session record holds topics %v after the retry (found %t, %v), want %s among them", record.Topics, found, err, edgeRowTwo)
	}
}

func TestRegistryPreservesAProbeLostBeforeItsBound(t *testing.T) {
	t.Parallel()
	for _, cut := range []bool{true, false} {
		name := "connection_lost_before_probe_bound"
		if !cut {
			name = "published_unanswered_control"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := keyedRig(t)
			const target = "ses_registry_probe_facts"
			rig.register(t, target, deliveryModes(nil))
			rig.stop(t, target)
			probeClient := bustest.HeldClient(t, rig.url)
			receiver := testnats.Connect(t, rig.url)
			requests := make(chan *natsgo.Msg, 1)
			if _, err := receiver.ChanSubscribe(bus.DeliverSubject(target), requests); err != nil {
				t.Fatalf("subscribe the silent probe receiver: %v", err)
			}
			if err := receiver.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatalf("flush the silent receiver: %v", err)
			}
			fake := clocktest.New(time.Now())
			rig.deps.clock = fake
			rig.deps.probeRequest = probeClient.RequestCore
			captured := make(chan context.Context, 1)
			before := func(ctx context.Context) { captured <- ctx }
			beforeField := reflect.ValueOf(probeClient).Elem().FieldByName("beforeConfirmedPublish")
			beforeHook := reflect.NewAt(beforeField.Type(), unsafe.Pointer(beforeField.UnsafeAddr())).Elem().Addr().Interface().(*atomic.Pointer[func(context.Context)])
			previousBefore := beforeHook.Swap(&before)
			waiting, goOn := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(goOn) })
			wait := func() {
				close(waiting)
				<-goOn
			}
			waitField := reflect.ValueOf(probeClient).Elem().FieldByName("replyWaitBegins")
			waitHook := reflect.NewAt(waitField.Type(), unsafe.Pointer(waitField.UnsafeAddr())).Elem().Addr().Interface().(*atomic.Pointer[func()])
			previousWait := waitHook.Swap(&wait)
			requestCtx, cancelRequest := context.WithCancel(testwait.Context(t))
			request := httptest.NewRequest(http.MethodGet, "/v1/registry/"+target+"?include=unresponsive", nil).WithContext(requestCtx)
			answers := serveInBackground(rig.mux, request)
			t.Cleanup(func() {
				release()
				cancelRequest()
				beforeHook.Store(previousBefore)
				waitHook.Store(previousWait)
			})
			watched := testwait.Receive(t, "the probe's connection-bound context", captured)
			testwait.Receive(t, "the confirmed probe to reach its reply wait", waiting)
			testwait.Receive(t, "the silent receiver to receive the probe", requests)
			if cut {
				if err := probeClient.Connection().ForceReconnect(); err != nil {
					t.Fatalf("cut the probe's connection: %v", err)
				}
				testwait.Receive(t, "connection loss to cancel the probe", watched.Done())
				if !errors.Is(context.Cause(watched), bus.ErrRequestLostWithConnection) || requestCtx.Err() != nil {
					t.Fatalf("before the probe's bound: cause %v, route error %v; want connection loss with the route still open", context.Cause(watched), requestCtx.Err())
				}
			}
			fake.Advance(connectionProbeTimeout)
			release()
			answer := testwait.Receive(t, "the registry route to answer", answers)
			if requestCtx.Err() != nil {
				t.Fatalf("the route's own context ended: %v", requestCtx.Err())
			}
			if cut {
				if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" {
					t.Fatalf("the registry read after a lost probe answered %d with Retry-After %q, body %s; want retryable 503, not an absent session", answer.Code, answer.Header().Get("Retry-After"), answer.Body.String())
				}
			} else {
				requireStatus(t, answer, http.StatusNotFound, "the registry read after a published unanswered probe")
			}
		})
	}
}

func TestAStrangerIsJudgedByTheStoredEntryWhileTheListenersCopyIsBehind(t *testing.T) {
	t.Parallel()
	for _, listener := range storelessListeners {
		for _, request := range []sessionRequest{interestDeletionRequest, unsubscribeRequest} {
			t.Run(listener.String()+"/"+request.name, func(t *testing.T) {
				t.Parallel()
				c := listener.start(t)
				other := listener.beside(t, c)
				c.reopenSessions(t, func(kv bus.KeyValue) bus.KeyValue { return kv })
				owner, stranger := ownerOf(c), strangerTo(t)
				s, projects := storelessSession{"ses_storeless_behind", []string{"OSS", "PRIV"}}, []string{"OSS"}
				ownToken := owner.token(c, s.id, s.projects...)
				s.startWith(t, c, ownToken)
				keyless := session.NewAdmissionToken("", "")
				s.admittedAs(t, c, keyless)
				copied := func() string {
					entry, _ := c.rig.deps.sessions.Get(s.id)
					return entry.AdmissionToken
				}
				testwait.Until(t, "the entry without a key to reach the listener's copy", func() (string, bool) { return copied(), copied() == keyless })
				c.rig.deps.sessions.StopWatch()
				listener.lose(t, c, other)
				requireStatus(t, s.registers(t, other, owner, ownToken, s.projects...), http.StatusOK, "the session's registration through the other listener")
				if held := copied(); held != keyless {
					t.Fatalf("UNKNOWN: the listener's copy holds the session's entry under %q, want the earlier one under %q", held, keyless)
				}
				request.requireRefused(t, c, stranger, stranger.token(c, s.id, projects...), s, projects)
			})
		}
	}
}

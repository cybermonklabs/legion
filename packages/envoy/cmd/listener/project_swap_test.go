//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type projectSwap struct {
	answered chan *httptest.ResponseRecorder
	release  func()
}

const sharedEvents = "notifications.github.acme.pub.>"

func newSwapCase(t *testing.T, sessionOptions ...session.SessionRegistryOption) *accessCase {
	t.Helper()
	url := testnats.URL(t)
	c := &accessCase{rig: newEdgeRigServingOn(t, []string{"INFRA", "OSS", "PRIV"},
		newRelayRigUnownedOnAs(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax, nil, sessionOptions...),
		func(relays *sessionRelays) { relays.nakDelay = 20 * time.Millisecond })}
	onStillClock(c.rig.deps, c.rig.harness.sessionClock)
	c.serveSharedRepository()
	c.standIn = startSessionStandIn(t, c.rig.url, accessSession, answerDone)
	return c
}

func (c *accessCase) serveSharedRepository() {
	c.rig.repositories.serve("INFRA", "OSS", "PRIV")
	c.rig.repositories.answer("INFRA", "acme/pub")
	c.rig.repositories.answer("OSS", "acme/oss")
}

func (c *accessCase) registerForSwap(t *testing.T) {
	t.Helper()
	c.register(t, http.StatusOK, c.token("INFRA", "OSS"), append(c.topics("INFRA", "OSS"), sharedEvents)...)
	c.requireNone(t)
}

func (c *accessCase) startSwap(t *testing.T, listener *accessCase) *projectSwap {
	t.Helper()
	swap := &projectSwap{answered: make(chan *httptest.ResponseRecorder, 1), release: listener.rig.repositories.hold()}
	t.Cleanup(swap.release)
	token := c.token("OSS", "PRIV")
	go func() {
		swap.answered <- listener.rig.subscribe(t, token, accessSession, append(c.topics("OSS", "PRIV"), sharedEvents)...)
	}()
	return swap
}

func (c *accessCase) swapThrough(t *testing.T, listener *accessCase) *projectSwap {
	t.Helper()
	swap := c.startSwap(t, listener)
	testwait.Eventually(t, "the registration to narrow the session's projects", func() bool {
		entry, err := c.rig.deps.sessions.Get(accessSession)
		return err == nil && slices.Equal(entry.Projects, []string{"OSS"})
	})
	return swap
}

func (c *accessCase) anotherEdge(t *testing.T, machine string) *accessCase {
	t.Helper()
	other := &accessCase{standIn: c.standIn, rig: newEdgeRigServingOn(t, c.rig.projects,
		newRelayRigUnownedOn(t, relayRigClient(t, c.rig.url), c.rig.url, relayPauseFirst, relayPauseMax),
		func(relays *sessionRelays) { relays.machineID, relays.nakDelay = machine, 20*time.Millisecond })}
	onStillClock(other.rig.deps, other.rig.harness.sessionClock)
	other.serveSharedRepository()
	if machine != c.rig.relays.machineID {
		other.rig.relays.setOwned(endlessTerm())
	} else {
		other.rig.relays.clearOwned(nil)
	}
	other.rig.broker, other.rig.caller = c.rig.broker, c.rig.caller
	routes, logger := http.NewServeMux(), other.rig.harness.config.logger
	registerV1Routes(routes, other.rig.deps, machine, logger)
	other.rig.handler = apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, c.rig.broker), edgeProjects: other.rig.projects, logger: logger}, routes)
	return other
}

func (c *accessCase) consumer(t *testing.T) *jetstream.ConsumerInfo {
	t.Helper()
	info, err := c.rig.deps.consumers.consumers.Info(testwait.Context(t), accessSession)
	if err != nil {
		t.Fatalf("read the session's consumer: %v", err)
	}
	return info
}

func (c *accessCase) observeAcknowledgement(t *testing.T, other *accessCase) func(*testing.T, uint64) {
	t.Helper()
	unlock := c.rig.deps.consumers.locks.lock(accessSession)
	defer unlock()
	unlockOther := other.rig.deps.consumers.locks.lock(accessSession)
	defer unlockOther()
	info := c.consumer(t)
	conn := c.rig.harness.client.Conn
	sub, err := conn.SubscribeSync("$JS.EVENT.METRIC.CONSUMER.ACK." + bus.Stream + "." + info.Name)
	if err != nil {
		t.Fatalf("subscribe to the session consumer's acknowledgements: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the acknowledgement subscription: %v", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream to sample the session consumer's acknowledgements: %v", err)
	}
	cfg := info.Config
	cfg.SampleFrequency = "100%"
	if _, err := js.UpdateConsumer(testwait.Context(t), bus.Stream, cfg); err != nil {
		t.Fatalf("sample every acknowledgement of the session consumer: %v", err)
	}
	return func(t *testing.T, seq uint64) {
		t.Helper()
		msg, err := sub.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("receive the session consumer's acknowledgement of sequence %d: %v", seq, err)
		}
		var acknowledged struct {
			StreamSeq uint64 `json:"stream_seq"`
		}
		if err := json.Unmarshal(msg.Data, &acknowledged); err != nil {
			t.Fatalf("decode the session consumer's acknowledgement: %v", err)
		}
		if acknowledged.StreamSeq != seq {
			t.Fatalf("the session consumer acknowledged sequence %d, want %d", acknowledged.StreamSeq, seq)
		}
	}
}

func (c *accessCase) storeWaiting(t *testing.T) contracts.Envelope {
	t.Helper()
	return c.awaitWaiting(t, func() contracts.Envelope { return c.rig.storeGithubEvent(t, "acme/pub", "pr.9") })
}

func (c *accessCase) awaitWaiting(t *testing.T, store func() contracts.Envelope) contracts.Envelope {
	t.Helper()
	before := c.consumer(t).Delivered.Consumer
	stored := store()
	testwait.Eventually(t, "the event to reach the relay", func() bool { return c.consumer(t).Delivered.Consumer > before })
	c.requireWaiting(t)
	return stored
}

func (c *accessCase) requireWaiting(t *testing.T) {
	t.Helper()
	before := c.consumer(t).Delivered.Consumer
	judged := testwait.Until(t, "the relay to judge the event again", func() (*jetstream.ConsumerInfo, bool) {
		info := c.consumer(t)
		return info, info.NumAckPending == 0 || info.Delivered.Consumer > before+1
	})
	if judged.NumAckPending == 0 {
		t.Fatalf("the relay ended the event while the registration still ran, so the session never gets it")
	}
}

func (c *accessCase) awaitEnded(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the relay to end every message of the session", func() bool {
		info := c.consumer(t)
		return info.NumPending == 0 && info.NumAckPending == 0
	})
}

// TestAnEdgeKeepsAGithubEventWhileARegistrationSwapsAProject: an event of a repository that the
// project a session loses and the one it gains share arrives between the two. It waits until the
// registration has ended. The session then gets it once, and nothing of the session waits longer,
// or, where the registration failed and left it the project it kept alone, not at all. The pass that
// removes the topics of a repository no project of the session works in runs between the two too, and
// the session goes on following the repository they share.
func TestAnEdgeKeepsAGithubEventWhileARegistrationSwapsAProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		fails  int
	}{{"the registration is stored", http.StatusOK, 0}, {"the registration fails", http.StatusServiceUnavailable, http.StatusServiceUnavailable}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newSwapCase(t)
			c.registerForSwap(t)
			swap := c.swapThrough(t, c)
			stored := c.storeWaiting(t)
			c.requireFollows(t, sharedEvents)
			c.rig.repositories.failWith(row.fails)
			swap.release()
			requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), row.status, "the registration that swaps INFRA for PRIV")

			if row.status == http.StatusOK {
				frames := c.standIn.receive(t, 1)
				requireFrames(t, frames, stored)
				requireFrameGap(t, frames[0], false)
				if entry, err := c.rig.deps.sessions.Get(accessSession); err != nil || c.rig.deps.sessions.Narrowing(entry) {
					t.Errorf("after the registration the entry reads as one that a registration still changes, until %d, %v", entry.NarrowedUntil, err)
				}
			} else {
				c.endNarrowing()
				testwait.Eventually(t, "the relay to withhold the event by the project that the session kept", func() bool {
					return c.rig.withheld(t, withheldNotInProject) == 1
				})
			}
			c.requireNone(t)
		})
	}
}

// TestAnEdgeKeepsAWaitingGithubEventWhileARegistrationNarrowsItsAdmission: a refusal through another
// listener left the entry OSS alone, so an event of a repository of INFRA waits at the edge that
// admitted INFRA and OSS. A registration there swaps INFRA for PRIV, which shares the repository. It
// takes no project from the entry, and the event waits on before and after its write of the entry.
// The session gets it once the registration has ended.
func TestAnEdgeKeepsAWaitingGithubEventWhileARegistrationNarrowsItsAdmission(t *testing.T) {
	t.Parallel()
	var swapping atomic.Bool
	writing, write := make(chan struct{}), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(write) })
	entries := &bucketWriteProbe{beforeUpdate: func(key string) {
		if key == accessSession && swapping.CompareAndSwap(true, false) {
			close(writing)
			<-write
		}
	}}
	c := newSwapCase(t, session.WithSessionBucketWrap(entries.wrap))
	t.Cleanup(goOn)
	c.registerForSwap(t)
	narrowStoredProjects(t, c.rig.deps.sessions, accessSession, "OSS")
	stored := c.storeWaiting(t)

	swapping.Store(true)
	asked := c.rig.repositories.calls.Load()
	swap := c.startSwap(t, c)
	testwait.Receive(t, "the registration to write the entry", writing)
	c.requireWaiting(t)
	goOn()
	testwait.Eventually(t, "the registration to wait for a repository answer", func() bool { return c.rig.repositories.calls.Load() > asked })
	c.requireWaiting(t)

	swap.release()
	requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), http.StatusOK, "the registration that swaps INFRA for PRIV")
	requireFrames(t, c.standIn.receive(t, 1), stored)
	c.requireNone(t)
}

// TestAnEdgeKeepsAGithubEventWhileARegistrationRunsThroughAnotherListener: the session once
// registered through an edge listener with OSS, and later through another one with INFRA and OSS. A
// registration through the other swaps INFRA for PRIV, and an event of a repository that INFRA and
// PRIV share reaches the first, which relays the session: as another replica of the same machine, or
// since a claim with the older token moved the relay there. That claim is refused, or it lands and
// the event comes before it has recorded its projects. Once it records them, the first listener
// delivers the event and the server processes its acknowledgement while the registration still
// waits. In the other rows the event waits for the registration to end. The session goes on
// following the repository.
func TestAnEdgeKeepsAGithubEventWhileARegistrationRunsThroughAnotherListener(t *testing.T) {
	t.Parallel()
	const role, peer = "INFRA.access-reviewer", "ses_access_peer"
	for _, row := range []struct {
		name, machine string
		claim         int
	}{
		{"of the same machine", "test-machine", 0},
		{"of another machine, and a claim is refused", "another-machine", http.StatusConflict},
		{"of another machine, and a claim lands", "another-machine", http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c, reads := newSwapCase(t), &knownLeaderReads{}
			c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(reads.wrap))
			reads.open(t, c.rig.url)
			other := c.anotherEdge(t, row.machine)
			other.rig.deps.known = openKnownSessionsOn(t, other.rig.harness.client.Conn, time.Now)
			claims := func(token, sessionID string) *httptest.ResponseRecorder {
				return c.rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, sessionID, role))
			}
			if row.claim == http.StatusConflict {
				token := c.rig.personToken(peer, "INFRA")
				requireStatus(t, c.rig.subscribe(t, token, peer), http.StatusOK, "the peer's registration")
				requireStatus(t, claims(token, peer), http.StatusOK, "the peer's claim")
			}
			c.register(t, http.StatusOK, c.token("OSS"), c.topics("OSS")...)
			older := c.token("INFRA", "OSS")
			other.register(t, http.StatusOK, older, append(c.topics("INFRA", "OSS"), sharedEvents)...)
			c.rig.tick(t)

			swap := c.swapThrough(t, other)
			var stored contracts.Envelope
			var frames []relayedFrame
			if row.claim == http.StatusOK {
				landed, record, claimed := make(chan struct{}), make(chan struct{}), make(chan *httptest.ResponseRecorder, 1)
				goOn := sync.OnceFunc(func() { close(record) })
				t.Cleanup(goOn)
				reads.arm(accessSession, func(_ context.Context, n int) error {
					if n == 2 {
						close(landed)
						<-record
					}
					return nil
				}, nil)
				go func() { claimed <- claims(older, accessSession) }()
				testwait.Receive(t, "the claim to land", landed)
				stored = c.storeWaiting(t)
				acknowledged := c.observeAcknowledgement(t, other)
				goOn()
				requireStatus(t, testwait.Receive(t, "the claim's answer", claimed), row.claim, "the claim with the older token")
				frames = c.standIn.receive(t, 1)
				if got := frames[0].listener(); got != c.rig.relays.inbox {
					t.Fatalf("the event arrived through listener %q, want the claiming listener %q while the registration still waits", got, c.rig.relays.inbox)
				}
				acknowledged(t, frames[0].seq)
			} else {
				if row.claim != 0 {
					requireStatus(t, claims(older, accessSession), row.claim, "the claim with the older token")
				}
				stored = c.storeWaiting(t)
			}
			c.requireFollows(t, sharedEvents)

			swap.release()
			requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), http.StatusOK, "the registration that swaps INFRA for PRIV")
			if row.machine == "test-machine" {
				c.register(t, http.StatusOK, c.token("OSS", "PRIV"), append(c.topics("OSS", "PRIV"), sharedEvents)...)
			}
			if row.claim != http.StatusOK {
				frames = c.standIn.receive(t, 1)
			}
			requireFrames(t, frames, stored)
			requireFrameGap(t, frames[0], false)
			c.requireNone(t)
		})
	}
}

// TestAnEdgeKeepsAnEventOfAProjectThatARegistrationAddsThroughARoleClaim: a registration through an
// edge listener adds PRIV and has not stored the session's entry yet, when the session claims a role
// with its earlier token. An event of PRIV arrives after the claim was refused, or after it landed. It
// waits, and the session gets it once the registration has ended.
func TestAnEdgeKeepsAnEventOfAProjectThatARegistrationAddsThroughARoleClaim(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		claimed, registered int
	}{
		{"the claim is refused", http.StatusConflict, http.StatusOK},
		{"the claim lands, and has written the session's record", http.StatusOK, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var adding atomic.Bool
			writing, write := make(chan struct{}), make(chan struct{})
			goOn := sync.OnceFunc(func() { close(write) })
			entries := &bucketWriteProbe{beforeUpdate: func(key string) {
				if key == accessSession && adding.CompareAndSwap(true, false) {
					close(writing)
					<-write
				}
			}}
			c := newSwapCase(t, session.WithSessionBucketWrap(entries.wrap))
			t.Cleanup(goOn)
			c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now)
			if row.claimed == http.StatusConflict {
				c.peerHoldsRole(t)
			}
			earlier, wider := c.token("INFRA"), c.token("INFRA", "PRIV")
			c.register(t, http.StatusOK, earlier, c.topics("INFRA")...)
			c.requireNone(t)

			adding.Store(true)
			added := make(chan *httptest.ResponseRecorder, 1)
			go func() { added <- c.rig.subscribe(t, wider, accessSession, c.topics("INFRA", "PRIV")...) }()
			testwait.Receive(t, "the registration to write the entry", writing)
			requireStatus(t, c.claimSoftly(t, earlier, accessSession), row.claimed, "the claim with the earlier token")
			stored := c.awaitWaiting(t, func() contracts.Envelope { return c.record(t, "PRIV", true) })

			goOn()
			requireStatus(t, testwait.Receive(t, "the registration's answer", added), row.registered, "the registration that adds PRIV")
			requireFrames(t, c.standIn.receive(t, 1), stored)
			c.requireNone(t)
		})
	}
}

// TestAnEdgesListFollowsARoleClaimMadeDuringARegistration: a registration adds PRIV to a session's
// projects on an edge listener, and a role claim with the session's earlier token, of INFRA, comes
// while it runs. Where the claim lands after the registration's entry, or the registration stores
// none, the session's entry names INFRA alone once both have ended. The edge listener's own list then
// names it too, with no further registration: an event of INFRA reaches the session, and one of PRIV
// is ended rather than held.
func TestAnEdgesListFollowsARoleClaimMadeDuringARegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		at                  racePoint
		claimed, registered int
	}{
		{"the claim lands once the registration has stored its entry", afterEntryWrite, http.StatusOK, http.StatusServiceUnavailable},
		{"the claim lands as the registration writes the session's record", beforeRecordWrite, http.StatusOK, http.StatusServiceUnavailable},
		{"the claim lands and the registration's entry is refused", insteadOfEntryWrite, http.StatusOK, http.StatusBadRequest},
		{"the claim is refused, and so is the registration's entry", insteadOfEntryWrite, http.StatusConflict, http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var adding atomic.Bool
			reached, goOn := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(goOn) })
			waitAt := func(point racePoint, key string) bool {
				if point != row.at || key != accessSession || !adding.CompareAndSwap(true, false) {
					return false
				}
				close(reached)
				<-goOn
				return true
			}
			entries := &bucketWriteProbe{
				beforeSend: func(_, key string) error {
					if waitAt(insteadOfEntryWrite, key) {
						return fmt.Errorf("the entry's write: %w", bus.ErrRefused)
					}
					return nil
				},
				after: func(write observedBucketWrite) { waitAt(afterEntryWrite, write.key) },
			}
			records := &bucketWriteProbe{beforeSend: func(_, key string) error {
				waitAt(beforeRecordWrite, key)
				return nil
			}}
			c := newSwapCase(t, session.WithSessionBucketWrap(entries.wrap))
			t.Cleanup(resume)
			c.rig.deps.known = openKnownSessionsOn(t, c.rig.harness.client.Conn, time.Now, session.WithKnownSessionBucketWrap(records.wrap))
			if row.claimed == http.StatusConflict {
				c.peerHoldsRole(t)
			}
			earlier, wider := c.token("INFRA"), c.token("INFRA", "PRIV")
			c.register(t, http.StatusOK, earlier, c.topics("INFRA")...)
			c.requireNone(t)

			adding.Store(true)
			added := make(chan *httptest.ResponseRecorder, 1)
			go func() { added <- c.rig.subscribe(t, wider, accessSession, c.topics("INFRA", "PRIV")...) }()
			testwait.Receive(t, "the registration to reach the claim's moment", reached)
			requireStatus(t, c.claimSoftly(t, earlier, accessSession), row.claimed, "the claim with the earlier token")
			resume()
			requireStatus(t, testwait.Receive(t, "the registration's answer", added), row.registered, "the registration that adds PRIV")
			c.requireStoredProjects(t, "INFRA")

			stored := c.record(t, "INFRA", true)
			c.record(t, "PRIV", true)
			requireFrames(t, c.standIn.receive(t, 1), stored)
			c.awaitEnded(t)
			c.requireNone(t)
		})
	}
}

// TestAnEdgesListStaysNarrowedAfterAClaimOfTheWiderEntry: a registration with a token of INFRA alone is
// refused for a topic of PRIV, and takes PRIV from the session's entry and from the edge listener's
// own list. A role claim that read the entry before that ends after it, landed or refused. The list
// goes on naming INFRA alone, and an event of INFRA reaches the session.
func TestAnEdgesListStaysNarrowedAfterAClaimOfTheWiderEntry(t *testing.T) {
	t.Parallel()
	for _, landed := range []bool{true, false} {
		t.Run(fmt.Sprintf("landed: %t", landed), func(t *testing.T) {
			t.Parallel()
			c := newSwapCase(t)
			c.register(t, http.StatusOK, c.token("INFRA", "PRIV"), c.topics("INFRA", "PRIV")...)
			c.requireNone(t)
			wider, revision, found := c.rig.deps.sessions.CachedWithRevision(accessSession)
			if !found || len(wider.Projects) != 2 {
				t.Fatalf("the session's entry names %v (found %t), want both projects", wider.Projects, found)
			}

			c.register(t, http.StatusForbidden, c.token("INFRA"), c.topics("INFRA", "PRIV")...)
			c.requireStoredProjects(t, "INFRA")
			admissions := &c.rig.deps.consumers.admissions
			admissions.admitClaim(accessSession, wider.Projects, revision, landed)
			if projects, _ := admissions.of(accessSession); !slices.Equal(projects, []string{"INFRA"}) {
				t.Errorf("the edge listener's list names %v, want INFRA alone", projects)
			}
			stored := c.record(t, "INFRA", true)
			requireFrames(t, c.standIn.receive(t, 1), stored)
		})
	}
}

func (c *accessCase) claimSoftly(t *testing.T, token, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	return c.rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":"INFRA.access-reviewer","soft":true}`, sessionID))
}

func (c *accessCase) peerHoldsRole(t *testing.T) {
	t.Helper()
	const peer = "ses_access_peer"
	token := c.rig.personToken(peer, "INFRA")
	requireStatus(t, c.rig.subscribe(t, token, peer), http.StatusOK, "the peer's registration")
	requireStatus(t, c.claimSoftly(t, token, peer), http.StatusOK, "the peer's claim")
}

// TestAnEdgesClockDecidesOnlyHowLongAnEventWaits: a registration through one edge listener swaps
// INFRA for PRIV while another one relays the session, and their clocks differ by more than the
// registration may take. Where the relay's runs ahead, it ends an event of a repository that the two
// projects share while the registration still runs. Where it runs behind, the event waits longer
// once the registration has failed. A record of INFRA reaches the session in neither, and the
// events after the next registration arrive.
func TestAnEdgesClockDecidesOnlyHowLongAnEventWaits(t *testing.T) {
	t.Parallel()
	const skew = time.Minute
	for _, row := range []struct {
		name          string
		ahead, behind time.Duration
		status        int
	}{
		{"it runs ahead", skew, 0, http.StatusOK},
		{"it runs behind", 0, skew, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newSwapCase(t)
			other := c.anotherEdge(t, "test-machine")
			c.rig.harness.sessionClock.Advance(row.ahead)
			other.rig.harness.sessionClock.Advance(row.behind)
			c.register(t, http.StatusOK, c.token("OSS"), c.topics("OSS")...)
			other.register(t, http.StatusOK, c.token("INFRA", "OSS"), append(c.topics("INFRA", "OSS"), sharedEvents)...)
			c.rig.tick(t)

			swap := c.swapThrough(t, other)
			c.record(t, "INFRA", true)
			c.requireNone(t)
			if row.status == http.StatusOK {
				c.rig.storeGithubEvent(t, "acme/pub", "pr.9")
				c.awaitEnded(t)
				c.requireNone(t)
			} else {
				c.storeWaiting(t)
				other.rig.repositories.failWith(row.status)
			}
			swap.release()
			requireStatus(t, testwait.Receive(t, "the registration's answer", swap.answered), row.status, "the registration that swaps INFRA for PRIV")
			if row.status != http.StatusOK {
				c.endNarrowing()
				c.awaitGivenBack(t, 2)
				c.rig.harness.sessionClock.Advance(2 * skew)
				c.awaitEnded(t)
				c.requireNone(t)
			}

			c.register(t, http.StatusOK, c.token("OSS", "PRIV"), append(c.topics("OSS", "PRIV"), sharedEvents)...)
			later := c.rig.storeGithubEvent(t, "acme/pub", "pr.10")
			requireFrames(t, c.standIn.receive(t, 1), later)
			c.requireNone(t)
		})
	}
}

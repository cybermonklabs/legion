package main

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// lockLetGoBound is how soon a call made under a session's lock, or a role's keep guard, while the
// listener's main connection is down must let that lock go: half of sendRequestBudget (3.5 s), a
// registration's budget (a consumer delete's and a relay restart's are 5 s), and below the 2 s a
// relay probe's read of a role's claim is bounded by (listenerClaimReadTimeout). A path that waits
// for the connection with the lock held keeps it to its budget's end at least, past this bound; one
// that answers the loss at once, unsent, lets it go within bus.ConnLockWait of its call, which the
// bound leaves seventeen times over for a loaded machine.
const lockLetGoBound = sendRequestBudget / 2

// mainHeldRig is a listener's /v1 routes and session consumers whose main client - the one its
// interest registry, its session store and its stored-message reads go through - reaches the hub
// through a hold (testnats.ReplyHold), while its session-consumer connection reaches the hub
// directly: a cut of the hold takes the main connection down and leaves every consumer call
// answered, as a hub that drops one of the listener's two connections does.
func mainHeldRig(t *testing.T, options ...bus.ConnectOption) (*sessionConsumerRig, *testnats.ReplyHold, *bus.Client) {
	t.Helper()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	client := setupPublishTestClientOn(t, hold.URL(), options...)
	return newSessionConsumerRigWithConnections(t, client, url, url, nil, nil), hold, client
}

// cutMainConnection cuts the hold and refuses every reconnect through it until the test ends or
// Restore, and returns once client reads its connection down.
func cutMainConnection(t *testing.T, hold *testnats.ReplyHold, client *bus.Client) {
	t.Helper()
	hold.Cut()
	t.Cleanup(hold.Restore)
	testwait.Until(t, "the listener's main connection to read down once the hub was cut (the last read is whether it still read up)", func() (bool, bool) {
		up := client.Connected()
		return up, !up
	})
}

// cutConnection is a connection a row cuts: a bus client's, or the session consumers'
// (sessionConsumersConnection).
type cutConnection interface{ Connected() bool }

// sessionConsumersConnection reads whether the session consumers' connection is up. Their handle
// shows no caller its client, so it asks a consumer call, which that client answers with the loss
// at once, unsent, while its connection is down (bus.SessionConsumers.ProbeConsumerCalls).
type sessionConsumersConnection struct {
	ctx       context.Context
	consumers *bus.SessionConsumers
}

func (c sessionConsumersConnection) Connected() bool {
	err := c.consumers.ProbeConsumerCalls(c.ctx)
	return !errors.Is(err, bus.ErrRequestLostWithConnection) || !bus.RequestUnsent(err)
}

// sessionLockLetGo takes sessionID's lock ahead of path, starts path on a goroutine of its own,
// waits for path to wait for that lock behind it, and lets it go, so path takes it: path is then the
// lock's one user, and the lock has no user once path lets it go. It requires path to let the lock
// go within lockLetGoBound of that, and another caller to take the lock within bus.ConnLockWait once
// it has, with conn, the connection the row cut, still down. It returns the channel closed once path
// returns.
func sessionLockLetGo(t *testing.T, locks *sessionLocks, conn cutConnection, sessionID string, path func()) <-chan struct{} {
	t.Helper()
	unlock := locks.lock(sessionID)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		path()
	}()
	awaitLockUsers(t, locks, sessionID, 2)
	unlock()
	handed := time.Now()
	for users := lockUsers(locks, sessionID); users != 0; users = lockUsers(locks, sessionID) {
		if time.Since(handed) > lockLetGoBound {
			t.Fatalf("%d callers still held or waited for %s's lock %s after it was handed to the path with the connection down, past %s: the path waits for the connection with the lock held",
				users, sessionID, time.Since(handed).Round(time.Millisecond), lockLetGoBound)
		}
		time.Sleep(time.Millisecond)
	}
	taken := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), bus.ConnLockWait)
		defer cancel()
		other, err := locks.lockWithin(ctx, sessionID)
		if err == nil {
			other()
		}
		taken <- err
	}()
	if err := testwait.Receive(t, "another caller's take of the session's lock", taken); err != nil {
		t.Fatalf("another caller could not take %s's lock within bus.ConnLockWait (%s) once the path had let it go: %v", sessionID, bus.ConnLockWait, err)
	}
	if conn.Connected() {
		t.Fatal("the cut connection read up again while the hold still refused every reconnect, so the row cannot tell a lock let go from a connection back")
	}
	return returned
}

// A call the listener makes while it holds a session's lock, with its connection down, sends
// nothing and answers the loss at once (bus.WithLockHeld): the lock is let go rather than held
// across a wait for the connection, so a registration or a relay restart of the session takes it
// within bus.ConnLockWait. Each path that holds the lock across such a call is driven with that
// connection cut and every reconnect refused. On the main connection: a registration's pass
// (registerPass, whose row write is its first main-client call under the lock), a consumer delete
// (deleteConsumer, whose leader read of the session's record is), a relay restart
// (sessionRelays.restart, whose read of the session's interests is), a write of the filter the
// stored row asks for (storedFilterWrite, whose read of that row is) and a paused relay's probe of a
// role message (probeNATS, whose read of the role's claim is, made once its other reads have
// answered, so the row cuts the connection from that read's seam, takeoverFaultSet.relayClaimRead).
// On the session-consumer connection: the same probe's send of its frame (sessionRelays.sendFrame,
// through bus.SessionConsumers.Publish), its call after that claim read, so the row cuts that
// connection from the same seam. On the main connection again: the same probe's clear of the
// repository gap mark its frame carried (repositoryGapSent's ClearRepositoryGap), its call after the
// send, which the row cuts at the clear's read of its connection (bus.KeyValue.Conn), made before
// the clear waits for that connection (bus.BoundedOn). The row holds the lock first, starts the
// path, which waits for it, and hands it over; the path must let it go within lockLetGoBound, and
// another caller then takes it within bus.ConnLockWait while the connection is still down. The
// registration answers the loss, which its caller waits for holding nothing (registersAgain), and
// the restart answers relayReconnected with the loss, which the relay's loop waits for holding
// nothing. The filter write waits for the connection holding nothing (relockAfterReconnect) and,
// once the connection is back, takes the lock again and filters the consumer on a topic a writer
// that sets no filter stored on the row before the cut. The probe whose claim read lost its
// connection gives the role message back to the server (takeOverFrame) and leaves its probe for the
// full restart, which waits out the give-back's delay holding nothing (settleProbeBeforeRewind). The
// probe whose send found its connection down leaves its probe for the full restart, whose first
// consumer call answers the loss, so the relay's loop waits for the connection holding nothing
// (relayReconnected) and restarts the session's consumer once it is back. The probe whose clear
// found the main connection down leaves the mark on the session's entry, so the frame the relay
// sends the session once the connection is back carries the mark again, and its clear then lands.
//
// The negative control is request_lost.go and kv.go before the mark (no WithLockHeld wait in
// connForRequest nor BoundedOn): each path waits for the connection with the lock held until its
// budget ends, and each subtest fails at its lockLetGoBound check. The filter write's subtest fails
// there too with its own mark taken out (storedFilterWrite's bus.WithLockHeld); the claim read's
// probe with probeNATS handing takeOverFrame its unmarked call context, whose claim read waits for
// the connection until its bound (listenerClaimReadTimeout, 2 s); the send's probe with Publish
// reading no mark (ensureConnWithContext alone) and the probe sending its frame under its unmarked
// call context, which waits for the connection until it is back; and the clear's probe with
// probeNATS handing repositoryGapSent its unmarked context, whose clear waits for the connection
// until its bound (repositoryGapWriteTimeout), on the relay's clock, which the row does not move.
func TestASessionLockIsNotHeldWhileWaitingForTheMainConnection(t *testing.T) {
	t.Parallel()
	t.Run("registerPass", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		const sessionID = "ses_lock_held_register"
		registration := consumerRegistration(sessionID, "epoch-1")
		rig.subscribe(t, registration)
		var body listenerwire.SubscribeRequest
		if err := json.Unmarshal([]byte(registration), &body); err != nil {
			t.Fatalf("decode the registration: %v", err)
		}
		plan, err := rig.deps.registry.PlanInterest(testwait.Context(t), sessionID, body.Topics)
		if err != nil {
			t.Fatalf("plan the session's interests before the cut: %v", err)
		}
		cutMainConnection(t, hold, client)
		budget, cancel := context.WithTimeout(testwait.Context(t), sendRequestBudget)
		defer cancel()
		budgetEnds, _ := budget.Deadline()
		var passErr error
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			_, _, _, passErr = rig.deps.registerPass(budget, budgetEnds, "test-machine", body, plan, nil)
		})
		testwait.Receive(t, "the registration's pass to return", returned)
		if !errors.Is(passErr, bus.ErrRequestLostWithConnection) {
			t.Fatalf("the pass made with the main connection down answered %v, want the loss (bus.ErrRequestLostWithConnection), which its caller waits for holding nothing", passErr)
		}
	})
	t.Run("deleteConsumer", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		const sessionID = "ses_lock_held_delete"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		cutMainConnection(t, hold, client)
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			rig.deps.consumers.deleteConsumer(testwait.Context(t), rig.deps, sessionID, nil)
		})
		hold.Restore()
		testwait.Receive(t, "the consumer delete to return", returned)
	})
	t.Run("storedFilter", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
		if err != nil {
			t.Fatalf("start the session relays: %v", err)
		}
		t.Cleanup(func() { relays.stop(testwait.Context(t)) })
		const sessionID = "ses_lock_held_restart"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		cutMainConnection(t, hold, client)
		run := &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
		var outcome relayOutcome
		var pull *bus.SessionPull
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			_, pull, outcome = relays.restart(testwait.Context(t), run)
		})
		testwait.Receive(t, "the relay restart to return", returned)
		if pull != nil {
			pull.Stop()
		}
		if outcome != relayReconnected || !errors.Is(run.connLost, bus.ErrRequestLostWithConnection) {
			t.Fatalf("the restart made with the main connection down returned outcome %d with %v, want relayReconnected with the loss, which the relay's loop waits for holding nothing", outcome, run.connLost)
		}
	})
	t.Run("storedFilterWrite", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		const sessionID = "ses_lock_held_filter"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		const added = "notifications.dispatch.issue.LOCKHELDFILTER.>"
		if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{added}); err != nil {
			t.Fatalf("store %s on the session's row: %v", added, err)
		}
		cutMainConnection(t, hold, client)
		var writeErr error
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			writeErr = rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.deps.registry, sessionID, "the test's write")
		})
		hold.Restore()
		testwait.Receive(t, "the filter write to return once the connection was back", returned)
		if writeErr != nil {
			t.Fatalf("the filter write made with the main connection down answered %v once the connection was back, want nil: a write of the row it read again on the connection that came back", writeErr)
		}
		requireFilteredOnStoredRow(t, rig, sessionID)
	})
	t.Run("probeNATS", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		const sessionID = "ses_lock_held_probe"
		fake, backoff := pausedOnRoleMessage(t, rig, sessionID, "lock-held-probe")
		cut := cutAtProbeClaimRead(t, rig.harness.config, hold, client, "the listener's main connection")
		// The path is the pause's end, at which the relay probes its frame and waits for the lock.
		sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() { fake.Set(backoff) })
		if err := testwait.Receive(t, "the probe's claim read to cut the main connection", cut); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(edgeSessionLogLines(rig.harness.logs.String(), "WARN", "listener session relay gave a role message back to the server: its role's claim could not be read", sessionID), func(line map[string]any) bool {
			text, _ := line["error"].(string)
			return strings.Contains(text, bus.ErrRequestLostWithConnection.Error())
		}) {
			t.Fatalf("the probe logged no give-back of the role message naming its claim read's loss (%v)", bus.ErrRequestLostWithConnection)
		}
		requireProbeRewound(t, rig, sessionID, relayRewindRoleTakenOver)
	})
	t.Run("probeNATS sendFrame", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		hold := testnats.StartReplyHold(t, url)
		rig := newSessionConsumerRigWithConnections(t, setupPublishTestClientOn(t, url), url, hold.URL(), nil, nil)
		const sessionID = "ses_lock_held_probe_send"
		fake, backoff := pausedOnRoleMessage(t, rig, sessionID, "lock-held-probe-send")
		consumers := sessionConsumersConnection{testwait.Context(t), rig.deps.consumers.consumers}
		// The claim read goes on the main connection, which stays up, so the probe goes on to send
		// its frame.
		cut := cutAtProbeClaimRead(t, rig.harness.config, hold, consumers, "the session-consumer connection")
		sessionLockLetGo(t, &rig.deps.consumers.locks, consumers, sessionID, func() { fake.Set(backoff) })
		if err := testwait.Receive(t, "the probe's claim read to cut the session-consumer connection", cut); err != nil {
			t.Fatal(err)
		}
		requireProbeRewound(t, rig, sessionID, relayRewindSendFailed)
		hold.Restore()
		testwait.Until(t, "the relay to restart the session's consumer once the session-consumer connection was back", func() (int, bool) {
			started := len(edgeSessionLogLines(rig.harness.logs.String(), "INFO", "session relay started", sessionID))
			return started, started >= 2
		})
	})
	t.Run("probeNATS repositoryGapSent", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		hold := testnats.StartReplyHold(t, url)
		client := setupPublishTestClientOn(t, hold.URL())
		rig := newSessionConsumerRigWithConnections(t, client, url, url, nil, nil)
		const sessionID, mark = "ses_lock_held_probe_gap", "lock-held-probe-gap"
		standIn := startSessionStandIn(t, url, sessionID, nil)
		fake, backoff := pausedOnRoleMessage(t, rig, sessionID, "lock-held-probe-gap")
		standIn.receive(t, 1)
		if err := rig.deps.sessions.SetRepositoryGap(testwait.Context(t), sessionID, mark, nil); err != nil {
			t.Fatalf("mark %s's entry with a repository gap: %v", sessionID, err)
		}
		testwait.Until(t, "this listener's copy of the session's entry to carry the gap mark", func() (string, bool) {
			entry, _ := rig.deps.sessions.Lookup(sessionID)
			return entry.RepositoryGap, entry.RepositoryGap == mark
		})
		directJS, err := testnats.Connect(t, url).JetStream()
		if err != nil {
			t.Fatalf("a jetstream context past the hold: %v", err)
		}
		bucket, err := directJS.KeyValue(bus.SessionBucket)
		if err != nil {
			t.Fatalf("open the session bucket past the hold: %v", err)
		}
		var armed atomic.Bool
		cut := make(chan error, 1)
		t.Cleanup(hold.Restore)
		swapSessionHandle(t, rig.deps.consumers, rig.deps.sessions, func(old bus.KeyValue) bus.KeyValue {
			return bus.NewKeyValue(old.Legacy(), old.WatchHandle(), cutOnConnStreams{JetStream: old.Streams(), armed: &armed, cut: func() {
				hold.Cut()
				cut <- testwait.InHelper("the probe's clear of the gap mark", "the listener's main connection to read down once the hub was cut", func() bool { return !client.Connected() })
			}})
		})
		// The claim read is the probe's last main-connection call before its frame's send, so the
		// next read of the session bucket's connection is its clear's.
		var arm sync.Once
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayClaimRead: func(string) error {
			arm.Do(func() { armed.Store(true) })
			return nil
		}})
		sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() { fake.Set(backoff) })
		if err := testwait.Receive(t, "the probe's clear of the gap mark to cut the main connection", cut); err != nil {
			t.Fatal(err)
		}
		carriesMark := func(what string, frame relayedFrame) {
			t.Helper()
			if gap, reason := frame.msg.Header.Get(relayHeaderGap), frame.msg.Header.Get(relayHeaderGapReason); gap != "true" || reason != relayGapRepositoryWithheld {
				t.Fatalf("%s carries %s %q and %s %q, want true and %s: the repository gap the session is owed", what, relayHeaderGap, gap, relayHeaderGapReason, reason, relayGapRepositoryWithheld)
			}
		}
		probe := standIn.receive(t, 1)[0]
		carriesMark("the probe's frame", probe)
		if !slices.ContainsFunc(edgeSessionLogLines(rig.harness.logs.String(), "WARN", "edge listener could not clear the session's repository gap on its entry", sessionID), func(line map[string]any) bool {
			text, _ := line["error"].(string)
			return strings.Contains(text, bus.ErrRequestLostWithConnection.Error())
		}) {
			t.Fatalf("the probe logged no failed clear of the gap mark naming the loss (%v)", bus.ErrRequestLostWithConnection)
		}
		hold.Restore()
		standIn.reply(probe, relayReplyReceived)
		carriesMark("the frame the relay sent once the main connection was back", standIn.receive(t, 1)[0])
		testwait.Until(t, "the session's stored entry to carry no gap mark once a frame on the connection that came back carried it", func() (string, bool) {
			stored, err := bucket.Get(sessionID)
			if err != nil {
				return err.Error(), false
			}
			var entry session.SessionEntry
			if err := json.Unmarshal(stored.Value(), &entry); err != nil {
				return err.Error(), false
			}
			return entry.RepositoryGap, entry.RepositoryGap == ""
		})
	})
}

// pausedOnRoleMessage starts rig's relays on a fake clock, has sessionID claim role and stores a
// role message on the session's agent subject. No session answers the relay's frames, so the
// relay's frame of that message goes unanswered: it returns once the relay has paused on it, with
// the clock and the pause's end, at which the relay probes the frame.
func pausedOnRoleMessage(t *testing.T, rig *sessionConsumerRig, sessionID, role string) (*clocktest.Fake, time.Time) {
	t.Helper()
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	fake := clocktest.New(time.Unix(0, 0))
	relays.clock = fake
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	grantRoleClaim(t, rig.mux, sessionID, role, "", false)
	agent := contracts.LegacyAgentSubject(sessionID)
	message := listenerTestEnvelope(agent, role+"-"+id.New())
	message.Role = role
	if _, err := rig.harness.client.JS().Publish(agent, marshalListenerEnvelope(t, message)); err != nil {
		t.Fatalf("store the role message on %s: %v", agent, err)
	}
	relays.setOwned(true)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the relay's pause on the unanswered role message", backoff)
	return fake, backoff
}

// cutAtProbeClaimRead cuts hold at the relay's next read of a role's claim
// (takeoverFaultSet.relayClaimRead), which a probe makes once its reads of the consumer, the stored
// message and the stored filter have answered and before it sends its frame, and lets that read go
// on once conn, which names which, reads down. The channel it returns carries that wait's failure,
// or nil.
func cutAtProbeClaimRead(t *testing.T, cfg listenerDeliveryHandlerConfig, hold *testnats.ReplyHold, conn cutConnection, which string) <-chan error {
	t.Helper()
	cut := make(chan error, 1)
	var once sync.Once
	t.Cleanup(hold.Restore)
	setTakeoverFaults(t, cfg, takeoverFaultSet{relayClaimRead: func(string) error {
		once.Do(func() {
			hold.Cut()
			cut <- testwait.InHelper("the probe's claim read", which+" to read down once the hub was cut", func() bool { return !conn.Connected() })
		})
		return nil
	}})
	return cut
}

// cutOnConnStreams is a bucket's stream context whose first read of its connection once armed runs
// cut, before it answers that connection: a bucket call reads its connection (bus.KeyValue.Conn)
// before it waits for it (bus.BoundedOn), so a cut made there leaves the call to find the
// connection down.
type cutOnConnStreams struct {
	jetstream.JetStream
	armed *atomic.Bool
	cut   func()
}

func (s cutOnConnStreams) Conn() *natsgo.Conn {
	if s.armed.CompareAndSwap(true, false) {
		s.cut()
	}
	return s.JetStream.Conn()
}

// requireProbeRewound fails t unless the relay logged that sessionID's probe left its pause for the
// full restart, naming cause (logRewind).
func requireProbeRewound(t *testing.T, rig *sessionConsumerRig, sessionID string, cause relayRewindCause) {
	t.Helper()
	if !slices.ContainsFunc(edgeSessionLogLines(rig.harness.logs.String(), "INFO", "session relay ends its pause probe and restarts at the ack floor", sessionID), func(line map[string]any) bool {
		return line["cause"] == cause.String()
	}) {
		t.Fatalf("the probe logged no rewind naming %s", cause)
	}
}

// A handover of a role's kept lane whose read of the lane on the main client lost its connection
// lets the role's keep guard go before it waits for the connection (drainKeptRole,
// runTakenRoleDrain): another handover of the role, or the sweep, takes the guard while the
// connection is down, and once the connection is back the handover takes the guard again and hands
// the kept copy to the role's holder. The hold withholds the reply to the handover's first
// stored-message read, the lane head's, so the handover holds the guard with that read in flight,
// which the row reads as a guard it cannot take (the control); then the hold cuts the connection
// and refuses every reconnect. The row takes the guard within lockLetGoBound while the handover
// still runs and the connection is still down, gives it back, and lets the connection back.
//
// The negative controls restore a wait for reconnect before releasing the guard, separately in
// drainKeptRole and runTakenRoleDrain. Each fails at the guard-acquisition assertion while the
// hold still refuses every reconnect.
func TestARoleKeepGuardIsReleasedBeforeWaitingForReconnect(t *testing.T) {
	t.Parallel()
	for _, handover := range []struct {
		name string
		run  func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) error
	}{
		{"drainKeptRole", func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) error {
			return drainKeptRole(ctx, cfg, role, cfg.now)
		}},
		{"runTakenRoleDrain", func(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string) error {
			runTakenRoleDrain(ctx, cfg, role)
			return nil
		}},
	} {
		t.Run(handover.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			hold := testnats.StartReplyHold(t, url)
			client := setupPublishTestClientOn(t, hold.URL())
			harness, _ := heldSessionHarness(t, client)
			role := "guard-loss-" + strings.ToLower(handover.name)
			holder := "ses_guard_loss_" + strings.ToLower(handover.name)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1")
			if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
				t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
			}
			claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
			cfg := harness.config
			var (
				mu     sync.Mutex
				handed []string
			)
			cfg.forwardRole = inlineForward(func(_ string, forwarded contracts.Envelope, _ string, _ time.Duration) error {
				mu.Lock()
				defer mu.Unlock()
				handed = append(handed, forwarded.DedupeKey)
				return nil
			})

			held := hold.Hold("$JS.API.STREAM.MSG.GET." + bus.Stream)
			ctx := testwait.Context(t)
			ended := make(chan error, 1)
			go func() { ended <- handover.run(ctx, cfg, role) }()
			testwait.Receive(t, "the hold to withhold the reply to the handover's read of the lane head", held.Withheld())
			if release, free := cfg.roleKeepDrains.tryHold(role); free {
				release()
				t.Fatal("control: the role's guard was free while the handover read the lane head under it")
			}
			hold.Cut()
			t.Cleanup(hold.Restore)
			guardCtx, cancelGuard := context.WithTimeout(ctx, lockLetGoBound)
			release, taken := cfg.roleKeepDrains.hold(guardCtx, role)
			cancelGuard()
			if !taken {
				t.Fatalf("the role's guard was not released within %s of the drop while the connection stayed down: the handover waited for reconnect with the guard held", lockLetGoBound)
			}
			select {
			case err := <-ended:
				release()
				t.Fatalf("the handover returned (%v) before another caller took the role's guard: it gave the lane up rather than waiting for the connection with the guard let go", err)
			default:
			}
			// StatusChanged releases the guard synchronously, with nats.go already down;
			// client.Connected() follows asynchronously in DisconnectErrHandler.
			if client.Connection().IsConnected() {
				release()
				t.Fatal("the main connection read up again while the hold still refused every reconnect, so the row cannot tell a guard let go from a connection back")
			}
			release()
			hold.Restore()
			if err := testwait.Receive(t, "the handover to return once the connection was back", ended); err != nil {
				t.Fatalf("the handover once the connection was back: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if key := roleForwardDedupePrefix + item.DedupeKey; !slices.Contains(handed, key) {
				t.Fatalf("the handover forwarded %v once the connection was back, want the kept copy %s: the handover gave the lane up at the loss", handed, key)
			}
		})
	}
}

// A sweep lets a role's keep guard go across every wait for the main client's connection, in both
// places it holds the guard (handOverSweptRole, sweepKeptRoleLanes), so another handover of the role
// takes the guard while the connection is down, and once the connection is back the role's kept
// copies reach its holder. Each subtest cuts the main connection and refuses every reconnect, takes
// the guard within lockLetGoBound while the connection is still down
// (sweptGuardRig.takeGuardWhileDown), gives it back, and lets the connection back.
//
// The sweep's handover of a role that holds a takeover record runs the record's pass first, under
// the guard (sweptRoleHandover). With the connection already down that pass answers the loss at
// once, unsent, and the handover lets the guard go while it waits for the connection; once the
// connection is back it takes the guard again, runs the pass, and hands the role's lane, the copy
// the pass took from the previous holder among it, to the holder.
//
// The sweep reads the head of each lane of a role under the role's guard. The proxy holds back the
// read of the default lane's head, so the sweep holds the guard with that read in flight, which the
// row reads as a guard it cannot take (the control); the cut then loses that read after it was
// sent, and the pass leaves that lane to its next pass. The sweep then reads the head of the role's
// 30-minute lane with the connection down, which sends nothing and answers the loss at once: the
// sweep lets the guard go while it waits for the connection, and once the connection is back takes
// the guard again and reads that lane again, so the same pass hands its copy over. The sweep's next
// pass reads the default lane again and hands it over.
//
// The negative control of each subtest is its mark taken out (bus.WithLockHeld in
// sweptRoleHandover, and the head reads' in sweepKeptRoleLanes): the call made with the connection
// down waits for it with the guard held, and the subtest fails at its take of the guard.
func TestTheSweepLetsARoleKeepGuardGoWhileTheMainConnectionIsDown(t *testing.T) {
	t.Parallel()
	t.Run("handOverSweptRole", func(t *testing.T) {
		t.Parallel()
		rig := newSweptGuardRig(t, testnats.URL(t), "guard-loss-swept-handover", "ses_guard_loss_swept_handover")
		kept := rig.keep(t, bus.Keep{}, "kept")
		ctx := testwait.Context(t)
		const previous = "ses_guard_loss_swept_previous"
		taken := listenerTestEnvelope(contracts.RoleTopicPrefix+rig.role, rig.role+"-taken")
		ack, err := rig.client.PublishStoredAck(ctx, contracts.LegacyAgentSubject(previous), taken, "")
		if err != nil {
			t.Fatalf("store the previous holder's message: %v", err)
		}
		record := bus.TakeoverRecord{Role: rig.role, Previous: previous, ClaimedAt: time.Now().UnixMilli(), Next: ack.Sequence}
		if err := rig.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(rig.role, previous, id.New()), record); err != nil {
			t.Fatalf("write the takeover record: %v", err)
		}
		records, err := rig.client.TakeoverRecords(ctx, rig.role)
		if err != nil || len(records) != 1 {
			t.Fatalf("read the takeover record: got %v, %v; want one record", records, err)
		}
		cutMainConnection(t, rig.hold, rig.client)
		release, free := rig.cfg.roleKeepDrains.tryHold(rig.role)
		if !free {
			t.Fatal("the role's guard was held before the sweep's handover began")
		}
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			handOverSweptRole(ctx, rig.cfg, rig.role, records, []keptLane{{role: rig.role}}, release)
		}()
		other := rig.takeGuardWhileDown(t, "the sweep's handover")
		select {
		case <-ended:
			other()
			t.Fatal("the sweep's handover returned before another caller took the role's guard: it gave the lane up rather than waiting for the connection with the guard let go")
		default:
		}
		other()
		rig.hold.Restore()
		testwait.Receive(t, "the sweep's handover to return once the connection was back", ended)
		rig.requireHanded(t, kept.DedupeKey, takenFrameDedupeKey(taken.DedupeKey, ack.Sequence))
	})
	t.Run("sweepKeptRoleLanes", func(t *testing.T) {
		t.Parallel()
		proxy := testnats.StartProxy(t, testnats.URL(t))
		rig := newSweptGuardRig(t, proxy.URL(), "guard-loss-sweep", "ses_guard_loss_sweep")
		first := rig.keep(t, bus.Keep{}, "default")
		second := rig.keep(t, bus.Keep{For: 30 * time.Minute}, "30m")
		head := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"last_by_subj":"`+bus.KeptRoleSubject(rig.role)+`"`)
		t.Cleanup(head.Release)
		ctx := testwait.Context(t)
		sweep := newKeptRoleSweep()
		passed := make(chan struct{})
		go func() {
			defer close(passed)
			sweepPassEnded(ctx, rig.cfg, sweep)
		}()
		testwait.Receive(t, "the proxy to hold back the sweep's read of the default lane's head", head.Held())
		if release, free := rig.cfg.roleKeepDrains.tryHold(rig.role); free {
			release()
			t.Fatal("control: the role's guard was free while the sweep read the default lane's head under it")
		}
		cutMainConnection(t, rig.hold, rig.client)
		head.Release()
		rig.takeGuardWhileDown(t, "the sweep")()
		rig.hold.Restore()
		testwait.Receive(t, "the sweep's pass, with the handover it started, to end once the connection was back", passed)
		rig.requireHanded(t, second.DedupeKey)
		sweepPassEnded(ctx, rig.cfg, sweep)
		rig.requireHanded(t, first.DedupeKey, second.DedupeKey)
	})
}

// sweptGuardRig is a listener's delivery config whose main client reaches the hub through a hold
// (testnats.ReplyHold) dialed to upstream, with role claimed by a live holder (claimRoleWith), and
// every forward of a kept copy to that holder recorded (handed) rather than sent.
type sweptGuardRig struct {
	harness listenerDeliveryHarness
	cfg     listenerDeliveryHandlerConfig
	client  *bus.Client
	hold    *testnats.ReplyHold
	role    string

	mu     sync.Mutex
	handed []string
}

func newSweptGuardRig(t *testing.T, upstream, role, holder string) *sweptGuardRig {
	t.Helper()
	hold := testnats.StartReplyHold(t, upstream)
	client := setupPublishTestClientOn(t, hold.URL())
	harness, _ := heldSessionHarness(t, client)
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	rig := &sweptGuardRig{harness: harness, cfg: harness.config, client: client, hold: hold, role: role}
	rig.cfg.forwardRole = inlineForward(func(_ string, forwarded contracts.Envelope, _ string, _ time.Duration) error {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.handed = append(rig.handed, forwarded.DedupeKey)
		return nil
	})
	return rig
}

// keep keeps a message to the role, named name, on the lane keep names, and returns it.
func (r *sweptGuardRig) keep(t *testing.T, keep bus.Keep, name string) contracts.Envelope {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+r.role, r.role+"-"+name)
	if _, err := keepRoleMessage(r.cfg, r.role, item, keep); err != nil {
		t.Fatalf("keep the copy %s; the listener log says why:\n%s", name, r.harness.logs.String())
	}
	return item
}

// takeGuardWhileDown takes the role's guard within lockLetGoBound, which holder gives up while the
// hold refuses every reconnect only if it lets the guard go across its wait for the connection, and
// returns the guard's release once it has read the main connection still down.
func (r *sweptGuardRig) takeGuardWhileDown(t *testing.T, holder string) func() {
	t.Helper()
	guardCtx, cancel := context.WithTimeout(testwait.Context(t), lockLetGoBound)
	release, taken := r.cfg.roleKeepDrains.hold(guardCtx, r.role)
	cancel()
	if !taken {
		t.Fatalf("the role's guard was not let go within %s while the main connection stayed down: %s waited for the connection with the guard held", lockLetGoBound, holder)
	}
	if r.client.Connection().IsConnected() {
		release()
		t.Fatal("the main connection read up again while the hold still refused every reconnect, so the row cannot tell a guard let go from a connection back")
	}
	return release
}

// requireHanded fails the test unless the holder was handed a forward of each of keys, the dedupe
// keys of the copies the role's lanes held.
func (r *sweptGuardRig) requireHanded(t *testing.T, keys ...string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, key := range keys {
		if forwarded := roleForwardDedupePrefix + key; !slices.Contains(r.handed, forwarded) {
			t.Fatalf("the holder was handed %v once the connection was back, want %s among them", r.handed, forwarded)
		}
	}
}

// A registration whose interest row write lost its connection while its answer was in flight waits
// for that connection holding nothing, plans again from the row the bucket holds, makes the pass
// again, and answers 200 (registerSession, registersAgain). The hold withholds the reply to the
// registration's first write of the interest bucket and then drops the main connection, which the
// client dials again at once (WithPromptReconnect); the session-consumer connection stays up. The
// row reads the answer and the line the registration logs for the pass it made again.
//
// The negative control is api.go before registersAgain: the lost write is the registration's
// answer, 503, and the row fails at its check of the status.
func TestARegistrationWhoseStoreWriteLostItsConnectionRePlansOnTheNewConnection(t *testing.T) {
	// Not parallel: the registration must answer within sendRequestBudget's 3.5 s of its arrival,
	// and that span holds the main connection's reconnect and a second pass.
	rig, hold, _ := mainHeldRig(t, bus.WithPromptReconnect())
	// The routes are put back on the real clock, which the rig holds: the registration recovers on
	// the new connection within its own budget (sendRequestBudget) or answers 503, and only the
	// clock ends that budget.
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	const sessionID = "ses_register_lost_write"
	held := hold.Hold("$KV." + bus.InterestBucket + ".")
	type answer struct {
		status int
		body   string
	}
	answers := make(chan answer, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
		answers <- answer{recorder.Code, recorder.Body.String()}
	}()
	// A registration that answered before the hold withheld its row's write - refused, say, at its
	// budget before it reached the write on a loaded machine - never sends that write, so the wait
	// ends at its answer, naming it, rather than at the give-up.
	early := testwait.Until(t, "the hold to withhold the answer to the registration's write of its interest row, or the registration to answer first", func() (*answer, bool) {
		select {
		case <-held.Withheld():
			return nil, true
		case got := <-answers:
			return &got, true
		default:
			return nil, false
		}
	})
	if early != nil {
		t.Fatalf("the registration answered %d %s before the hold withheld its interest row's write, so the write never met the dropped connection this row makes", early.status, early.body)
	}
	hold.Drop()
	got := testwait.Receive(t, "the registration's answer", answers)
	if got.status != http.StatusOK {
		t.Fatalf("the registration whose row write lost its connection answered %d %s, want 200 once it planned again on the connection that came back", got.status, got.body)
	}
	const again = "listener registers the session again: a store request lost its NATS connection, which is back"
	if logs := rig.harness.logs.String(); !strings.Contains(logs, again) {
		t.Fatalf("the registration answered 200 without the line %q, so the row did not see the pass made again:\n%s", again, logs)
	}
}

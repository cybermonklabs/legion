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
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const lockLetGoBound = sendRequestBudget / 2

func mainHeldRig(t *testing.T, options ...bus.ConnectOption) (*sessionConsumerRig, *testnats.ReplyHold, *bus.Client) {
	t.Helper()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	client := setupPublishTestClientOn(t, hold.URL(), options...)
	return newSessionConsumerRigWithConnections(t, client, url, url, nil, nil), hold, client
}

func cutMainConnection(t *testing.T, hold *testnats.ReplyHold, client *bus.Client) {
	t.Helper()
	hold.Cut()
	t.Cleanup(hold.Restore)
	testwait.Until(t, "the listener's main connection to read down once the hub was cut (the last read is whether it still read up)", func() (bool, bool) {
		up := client.Connected()
		return up, !up
	})
}

func sessionLockLetGo(t *testing.T, locks *sessionLocks, client *bus.Client, sessionID string, path func()) <-chan struct{} {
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
			t.Fatalf("%d callers still held or waited for %s's lock %s after it was handed to the path with the main connection down, past %s: the path waits for the connection with the lock held",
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
	if client.Connected() {
		t.Fatal("the main connection read up again while the hold still refused every reconnect, so the row cannot tell a lock let go from a connection back")
	}
	return returned
}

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
			_, _, _, passErr = rig.deps.registerPass(budget, budgetEnds, "test-machine", body, plan, session.TokenProjects{}, false, 0, nil, nil, "", "")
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
		relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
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
	t.Run("the stream of a consumer that another process made again", func(t *testing.T) {
		t.Parallel()
		rig, hold, client := mainHeldRig(t)
		relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
		if err != nil {
			t.Fatalf("start the session relays: %v", err)
		}
		t.Cleanup(func() { relays.stop(testwait.Context(t)) })
		const sessionID = "ses_lock_held_identity"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		consumers := rig.deps.consumers.consumers
		before, err := consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the session's consumer: %v", err)
		}
		follows := func(topic string) {
			if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{topic}); err != nil {
				t.Errorf("store %s on the session's row: %v", topic, err)
			}
		}
		follows("notifications.dispatch.issue.LOCKHELDIDENTITY.>")
		consumers.SetUpdateFault(func(string) error {
			consumers.SetUpdateFault(nil)
			if err := client.JS().DeleteConsumer(bus.Stream, before.Name); err != nil {
				t.Errorf("delete the consumer on another process's behalf: %v", err)
			}
			if err := createConsumerOn(t, client.Connection(), before.Name, before.Config, before.Config.OptStartSeq, before.Config.FilterSubjects); err != nil {
				t.Errorf("make the consumer again on another process's behalf: %v", err)
			}
			follows("notifications.dispatch.issue.LOCKHELDIDENTITYLATER.>")
			consumers.SetInfoFault(func(string) error {
				consumers.SetInfoFault(nil)
				cutMainConnection(t, hold, client)
				return bus.ErrSessionConsumerNotFound
			})
			return nil
		})
		run := &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
		var pull *bus.SessionPull
		var start bus.SessionConsumerStart
		returned := sessionLockLetGo(t, &rig.deps.consumers.locks, client, sessionID, func() {
			start, pull, _ = relays.restart(testwait.Context(t), run)
		})
		testwait.Receive(t, "the relay restart to return", returned)
		if pull == nil || !start.MadeAgain || start.StreamID == "" || run.connLost != nil {
			t.Fatalf("the restart whose main connection went after its filter was settled returned %+v with %v, want the start as it was, and a pull", start, run.connLost)
		}
		pull.Stop()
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
			writeErr = rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.deps.registry, rig.deps.sessions, sessionID, "the test's write")
		})
		hold.Restore()
		testwait.Receive(t, "the filter write to return once the connection was back", returned)
		if writeErr != nil {
			t.Fatalf("the filter write made with the main connection down answered %v once the connection was back, want nil: a write of the row it read again on the connection that came back", writeErr)
		}
		requireFilteredOnStoredRow(t, rig, sessionID)
	})
}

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
		rig.requireHanded(t, kept.DedupeKey, takenFrameDedupeKey(taken.DedupeKey, taken.Source, ack.Sequence))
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
		release, free := rig.cfg.roleKeepDrains.tryHold(rig.role)
		if !free {
			t.Fatal("the sweep held the guard while reading the default lane's head")
		}
		release()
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

func (r *sweptGuardRig) keep(t *testing.T, keep bus.Keep, name string) contracts.Envelope {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+r.role, r.role+"-"+name)
	if _, err := keepRoleMessage(r.cfg, r.role, item, keep); err != nil {
		t.Fatalf("keep the copy %s; the listener log says why:\n%s", name, r.harness.logs.String())
	}
	return item
}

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

func registerThroughALostWrite(t *testing.T, rig *sessionConsumerRig, hold *testnats.ReplyHold, bucket, body string, lost func()) *httptest.ResponseRecorder {
	t.Helper()
	held := hold.Hold("$KV." + bucket + ".")
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(body)))
		answers <- recorder
	}()
	early := testwait.Until(t, "the hold to withhold the answer to the registration's write to "+bucket+", or the registration to answer first", func() (*httptest.ResponseRecorder, bool) {
		select {
		case <-held.Withheld():
			return nil, true
		case got := <-answers:
			return got, true
		default:
			return nil, false
		}
	})
	if early != nil {
		t.Fatalf("the registration answered %d %s before the hold withheld its write to %s, so the write never met the dropped connection this row makes", early.Code, early.Body.String(), bucket)
	}
	lost()
	hold.Drop()
	got := testwait.Receive(t, "the registration's answer", answers)
	if got.Code != http.StatusOK {
		t.Fatalf("the registration whose write to %s lost its connection answered %d %s, want 200 once it planned again on the connection that came back", bucket, got.Code, got.Body.String())
	}
	const again = "listener registers the session again: a store request lost its NATS connection, which is back"
	if logs := rig.harness.logs.String(); !strings.Contains(logs, again) {
		t.Fatalf("the registration answered 200 without the line %q, so the row did not see the pass made again:\n%s", again, logs)
	}
	return got
}

//nolint:paralleltest // the registration must answer within sendRequestBudget's 3.5 s of its arrival, and that span holds the main connection's reconnect and a second pass.
func TestARegistrationWhoseStoreWriteLostItsConnectionRePlansOnTheNewConnection(t *testing.T) {
	rig, hold, _ := mainHeldRig(t, bus.WithPromptReconnect())
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	registerThroughALostWrite(t, rig, hold, bus.InterestBucket, consumerRegistration("ses_register_lost_write", "epoch-1"), func() {})
}

// The gap that counts is the one the 200 tells. A pass finds the resume point past the stream's end,
// its entry write loses its connection, and mail for another session brings the end to that point
// before the next pass, which answers no gap. Control: a count of what a pass found counts it.
//
//nolint:paralleltest // the registration must answer within sendRequestBudget's 3.5 s of its arrival, and that span holds the main connection's reconnect and a second pass.
func TestAGapThatOnlyALostPassFoundCountsNothing(t *testing.T) {
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	rig := newSessionConsumerRigWithConnections(t, setupPublishTestClientOn(t, hold.URL(), bus.WithPromptReconnect()), url, url, nil, nil)
	rig.deps.clock, rig.deps.consumers.clock = clock.Real(), clock.Real()
	met := metrics.New()
	rig.deps.consumers.outcomes = newDeliveryOutcomes(met)
	rig.deps.consumers.gaps = &gapNotices{delivery: rig.deps.consumers}
	const sessionID = "ses_gap_lost_pass"
	direct := setupPublishTestClientOn(t, url)
	store := func() uint64 {
		publish(t, direct, newEnvelope("agent", contracts.LegacyAgentSubject("ses_gap_lost_pass_other"), "mail for another session"))
		return streamLastSeq(t, direct)
	}
	last := store()
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	requireAnswerGap(t, rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", rig.streamID(t), last+1)), true)
	requireCounts(t, met, outcomeCounts{gapSeries: 1})
	answer := registerThroughALostWrite(t, rig, hold, bus.SessionBucket, consumerResumeRegistration(sessionID, "epoch-3", rig.streamID(t), last+1), func() {
		if now := store(); now != last+1 {
			t.Errorf("UNKNOWN: the stream ends at %d, want it at the resume point %d", now, last+1)
		}
	})
	requireAnswerGap(t, subscribeAnswerOf(t, answer.Body.String()), false)
	requireCounts(t, met, outcomeCounts{gapSeries: 1})
}

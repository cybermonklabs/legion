package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

type executorRetainedRig struct {
	uri       string
	harness   listenerDeliveryHarness
	cfg       listenerDeliveryHandlerConfig
	clock     *clocktest.Fake
	consumers *bus.SessionConsumers
}

func newExecutorRetainedRig(t *testing.T) *executorRetainedRig {
	t.Helper()
	_, uri := testnats.Start(t)
	client := setupPublishTestClientOn(t, uri)
	listenertest.ProvisionRoleLease(t, uri, 1)
	harness := newListenerDeliveryHarnessOn(t, client)
	clk := clocktest.New(time.Now().Truncate(roleWakeInterval).Add(time.Second))
	cfg := harness.config
	cfg.roleControlCutover = true
	cfg.clock = clk
	cfg.now = clk.Now
	consumers, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil, heldClient(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	return &executorRetainedRig{uri: uri, harness: harness, cfg: cfg, clock: clk, consumers: consumers}
}

func (r *executorRetainedRig) frame(t *testing.T, previous, role, key string, keep bus.Keep) bus.StoredMessage {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+key)
	item.Source = "dispatch"
	item.SourceSession = ""
	item.SourceEventID = "dispatch-post:comment:123e4567-e89b-42d3-a456-426614174000"
	ack, err := r.harness.client.PublishStoredAckKeptFor(testwait.Context(t), contracts.LegacyAgentSubject(previous), item, "executor-retained-"+key, keep)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := r.harness.client.NextStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(previous), ack.Sequence)
	if err != nil || stored.Sequence != ack.Sequence {
		t.Fatalf("read the original frame at %d: sequence=%d, err=%v", ack.Sequence, stored.Sequence, err)
	}
	return stored
}

type executorRetainedAttempt struct {
	client *bus.Client
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

func (r *executorRetainedRig) executor(t *testing.T, change func(listenerDeliveryHandlerConfig) listenerDeliveryHandlerConfig) *executorRetainedAttempt {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	supervisor := newRoleExecutorAttempts("executor-retained", r.cfg)
	configure := supervisor.configure
	configured := make(chan *bus.Client, 1)
	supervisor.configure = func(client *bus.Client) listenerDeliveryHandlerConfig {
		cfg := configure(client)
		if change != nil {
			cfg = change(cfg)
		}
		configured <- client
		return cfg
	}
	attempt := &executorRetainedAttempt{done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(attempt.done)
		_, attempt.err = supervisor.serve(ctx)
	}()
	t.Cleanup(func() { cancel(); <-attempt.done })
	attempt.client = testwait.Receive(t, "the executor's retained-work attempt", configured)
	testwait.Until(t, "the executor's checked execution subscription", func() (bool, bool) {
		ready := attempt.client.CoreSubOK()
		return ready, ready
	})
	if err := attempt.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	return attempt
}

func (r *executorRetainedRig) pulse(t *testing.T) {
	t.Helper()
	testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "the attempt-owned retained sweep to arm its timer", func() bool {
		return len(r.clock.Armed()) != 0
	})
	r.clock.Advance(roleWakeInterval)
}

func executorRetainedCopies(t *testing.T, client *bus.Client, lane keptLane) []bus.StoredMessage {
	t.Helper()
	copies, err := readStored(testwait.Context(t), client, lane.subject())
	if err != nil {
		t.Fatal(err)
	}
	return copies
}

func executorRetainedRecord(t *testing.T, client *bus.Client, role, subject string) bus.StoredTakeoverRecord {
	t.Helper()
	records, err := client.TakeoverRecords(testwait.Context(t), role)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if record.Subject == subject {
			return record
		}
	}
	t.Fatalf("no per-frame takeover record on %s: %+v", subject, records)
	return bus.StoredTakeoverRecord{}
}

func TestExecutorRetainedCutoverRelayWaitsForAttemptCopy(t *testing.T) {
	for _, holder := range []string{"ses_retained_next", ""} {
		t.Run("holder="+holder, func(t *testing.T) {
			r := newExecutorRetainedRig(t)
			const previous, role = "ses_retained_previous", "retained-copy"
			ctx := testwait.Context(t)
			if holder != "" {
				if _, _, err := r.harness.registry.SetRole(holder, "executor-retained", role, false); err != nil {
					t.Fatal(err)
				}
			}
			start, err := r.consumers.Ensure(ctx, previous, []string{contracts.LegacyAgentSubject(previous)}, 1)
			if err != nil {
				t.Fatal(err)
			}
			since := time.Now().Add(-10 * time.Minute).Truncate(time.Millisecond)
			keep := bus.Keep{For: 30 * time.Minute, Key: "publish.retained-unread", Since: since}
			original := r.frame(t, previous, role, "publish.retained-unread", keep)
			alreadyHandled := r.frame(t, previous, role, "publish.retained-already-handled", keep)
			if alreadyHandled.Sequence != original.Sequence+1 {
				t.Fatal("the already-handled control is not the immediately following frame")
			}
			pull, err := r.consumers.Pull(ctx, previous, start.Name)
			if err != nil {
				t.Fatal(err)
			}
			defer pull.Stop()
			msg, err := pull.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			second, err := pull.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if msg.StreamSeq != original.Sequence || second.StreamSeq != alreadyHandled.Sequence {
				t.Fatalf("consumer returned %d and %d, want %d and %d", msg.StreamSeq, second.StreamSeq, original.Sequence, alreadyHandled.Sequence)
			}
			if err := second.Ack(); err != nil {
				t.Fatal(err)
			}
			var relayWrites atomic.Int32
			relayCfg := r.cfg
			relayCfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				relayWrites.Add(1)
				return r.harness.client.PublishStoredAckKeptFor(ctx, subject, item, msgID, keep)
			}
			relay := &sessionRelays{cfg: relayCfg, logger: relayCfg.logger, nakDelay: time.Millisecond}
			result := relay.takeOverFrame(ctx, previous, msg, func() bool { return true })
			if !result.handled || result.ended || result.nakUntil.IsZero() {
				t.Fatalf("before an executor copy the relay returned %+v, want a delayed NAK and no ACK", result)
			}
			if relayWrites.Load() != 0 {
				t.Fatalf("the non-executor relay attempted %d payload copies", relayWrites.Load())
			}
			lane := keptLane{role: role, keepFor: keep.For}
			if copies := executorRetainedCopies(t, r.harness.client, lane); len(copies) != 0 {
				t.Fatalf("before the executor starts the kept lane holds %+v", copies)
			}
			subject := bus.FrameTakeoverSubject(role, previous, original.Sequence)
			record := executorRetainedRecord(t, r.harness.client, role, subject)
			if record.Record.Next != original.Sequence || record.Record.Finished {
				t.Fatalf("the relay's record is %+v, want this unread frame pending", record.Record)
			}
			floor, known, err := r.harness.client.SessionReadFloor(ctx, previous)
			if err != nil || !known || floor >= original.Sequence {
				t.Fatalf("read floor=%d known=%t err=%v, want it below unread sequence %d", floor, known, err, original.Sequence)
			}

			attempt := r.executor(t, nil)
			r.pulse(t)
			testwait.Until(t, "the executor to finish exactly the requested frame", func() (bus.TakeoverRecord, bool) {
				record := executorRetainedRecord(t, r.harness.client, role, subject).Record
				return record, record.Finished
			})
			copies := executorRetainedCopies(t, r.harness.client, lane)
			if len(copies) != 1 || copies[0].MsgID != takenFrameMsgID("publish.retained-unread", role, original.Sequence) || !copies[0].Keep.Since.Equal(since) {
				t.Fatalf("executor copies=%+v, want only the unread frame with Keep.Since=%s", copies, since)
			}
			if copies[0].Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != roleturn.FenceSubject(role) || copies[0].Headers.Get(native.HeaderNatsExpectedLastSubjectSequence) == "" {
				t.Fatalf("the executor's copy has no F(R) turn fence: %+v", copies[0].Headers)
			}
			record = executorRetainedRecord(t, r.harness.client, role, subject)
			if record.Record.Next != original.Sequence+1 {
				t.Fatalf("finished frame record next=%d, want %d", record.Record.Next, original.Sequence+1)
			}
			redelivered, err := pull.Next(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if redelivered.StreamSeq != original.Sequence || redelivered.Delivered < 2 {
				t.Fatalf("redelivery=%+v, want the same unread frame", redelivered)
			}
			if result := relay.takeOverFrame(ctx, previous, redelivered, nil); !result.handled || !result.ended || !result.nakUntil.IsZero() {
				t.Fatalf("after the executor copy the relay returned %+v, want ACK", result)
			}
			awaitAcked(t, r.consumers, previous, alreadyHandled.Sequence)
			if relayWrites.Load() != 0 {
				t.Fatalf("confirming the executor copy attempted %d relay writes", relayWrites.Load())
			}
			attempt.cancel()
			testwait.Receive(t, "the executor attempt to stop", attempt.done)
		})
	}
}

func TestExecutorRetainedCutoverOldFrameExpiresOnceWithoutDelivery(t *testing.T) {
	for _, cutover := range []bool{false, true} {
		t.Run(fmt.Sprintf("cutover=%t", cutover), func(t *testing.T) {
			r := newExecutorRetainedRig(t)
			r.cfg.roleControlCutover = cutover
			const previous, role = "ses_retained_old", "retained-old"
			ctx := testwait.Context(t)
			keep := bus.Keep{Since: time.Now().Add(-15 * time.Minute).Truncate(time.Millisecond)}
			original := r.frame(t, previous, role, "publish.retained-old", keep)
			r.frame(t, previous, role, "publish.retained-old-already-handled", keep)
			if err := r.harness.sessions.Put("ses_retained_next", liveRoleActEntry); err != nil {
				t.Fatal(err)
			}
			if _, _, err := r.harness.registry.SetRole("ses_retained_next", "executor-retained", role, false); err != nil {
				t.Fatal(err)
			}
			r.clock.Advance(2 * time.Hour)
			subject := bus.FrameTakeoverSubject(role, previous, original.Sequence)
			record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: r.clock.Now().UnixMilli(), Next: original.Sequence}
			if err := r.harness.client.EnsureFrameTakeoverRecord(ctx, subject, record); err != nil {
				t.Fatal(err)
			}
			attempt, err := r.harness.client.NewAttempt(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer attempt.Close()
			cfg := r.cfg
			cfg.client = attempt
			cfg.keepPublish = attempt.PublishStoredAckKeptFor
			cfg.publishExpiryNotice = attempt.PublishKeptCopyExpiry
			cfg.publishDeadLetter = attempt.PublishStoredAs
			cfg.forwardRole = startRoleForward(attempt, cfg.clk())
			cfg.roleTurns = listenerRoleTurns(attempt, "executor-retained-old")
			result, err := runTakeoverPass(ctx, cfg, executorRetainedRecord(t, attempt, role, subject))
			if err != nil || !result.done || !result.record.Record.Finished || result.record.Record.Next != original.Sequence+1 {
				t.Fatalf("per-frame pass=%+v err=%v, want just sequence %d finished", result, err, original.Sequence)
			}
			copies := executorRetainedCopies(t, attempt, keptLane{role: role})
			if len(copies) != 1 || !copies[0].Keep.Since.Equal(keep.Since) {
				t.Fatalf("old unread frame copies=%+v, want one retaining %s", copies, keep.Since)
			}
			var copied contracts.Envelope
			if err := json.Unmarshal(copies[0].Data, &copied); err != nil {
				t.Fatal(err)
			}
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)
			notices, err := readStored(ctx, attempt, bus.KeptExpiredSubject(role))
			if err != nil || len(notices) != 1 {
				t.Fatalf("expired unread frame notices=%+v err=%v, want exactly one", notices, err)
			}
			var notice bus.KeptCopyExpiry
			if err := json.Unmarshal(notices[0].Data, &notice); err != nil {
				t.Fatal(err)
			}
			if notice.Role != role || notice.Sequence != copies[0].Sequence || notice.EventID != copied.EventID || notice.SourceEventID != copied.SourceEventID || notice.DedupeKey != copied.DedupeKey || notice.KeptAt != keep.Since.UnixMilli() || notice.DroppedAt != r.clock.Now().UnixMilli() || notice.ForwardUnconfirmed {
				t.Fatalf("expiry notice=%+v, want the exact old copy and its original keep time", notice)
			}
			if notices[0].Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != roleturn.FenceSubject(role) {
				t.Fatalf("expiry notice has no attempt-owned turn fence: %+v", notices[0].Headers)
			}
			if forwards, err := readStored(ctx, attempt, contracts.LegacyAgentSubject("ses_retained_next")); err != nil || len(forwards) != 0 {
				t.Fatalf("the expired frame was delivered: %+v, err=%v", forwards, err)
			}
			if cutover {
				acker := &executorRetainedAcker{}
				relay := &sessionRelays{cfg: r.cfg, logger: r.cfg.logger, nakDelay: time.Millisecond}
				message := bus.SessionMessage{Subject: original.Subject, Data: original.Data, Header: original.Headers, StreamSeq: original.Sequence, StoredAt: original.Time, Delivered: 2, SessionAcker: acker}
				if result := relay.takeOverFrame(ctx, previous, message, nil); !result.ended || acker.acks != 1 || acker.naks != 0 {
					t.Fatalf("expired copied frame result=%+v ack=%d nak=%d, want ACK after its one expiry notice", result, acker.acks, acker.naks)
				}
			}
		})
	}
}

type executorRetainedAcker struct{ acks, naks int }

func (a *executorRetainedAcker) Ack() error {
	a.acks++
	return nil
}

func (*executorRetainedAcker) InProgress() error { return nil }

func (a *executorRetainedAcker) NakWithDelay(time.Duration) error {
	a.naks++
	return nil
}

func TestExecutorRetainedCutoverConfirmsOnlyTheProperLaneAndFrame(t *testing.T) {
	for _, kind := range []string{"another-frame", "wrong-lane", "withdrawal-mark"} {
		t.Run(kind, func(t *testing.T) {
			r := newExecutorRetainedRig(t)
			const previous, role = "ses_retained_lookup", "retained-lookup"
			ctx := testwait.Context(t)
			keep := bus.Keep{For: 30 * time.Minute, Key: "publish.retained-lookup"}
			original := r.frame(t, previous, role, "publish.retained-lookup", keep)
			var item contracts.Envelope
			if err := json.Unmarshal(original.Data, &item); err != nil {
				t.Fatal(err)
			}
			seq := original.Sequence
			lane := keptLane{role: role, keepFor: keep.For}
			if kind == "another-frame" {
				seq++
			}
			if kind == "wrong-lane" {
				lane.keepFor = 0
			}
			if kind == "withdrawal-mark" {
				item = withdrawnFrame(item, "publish.retained-lookup", seq)
			}
			if _, err := r.harness.client.PublishStoredAckKeptFor(ctx, lane.subject(), item, takenFrameMsgID("publish.retained-lookup", role, seq), keep); err != nil {
				t.Fatal(err)
			}
			acker := &executorRetainedAcker{}
			relay := &sessionRelays{cfg: r.cfg, logger: r.cfg.logger, nakDelay: time.Millisecond}
			msg := bus.SessionMessage{Subject: original.Subject, Data: original.Data, Header: original.Headers, StreamSeq: original.Sequence, StoredAt: original.Time, Delivered: 1, SessionAcker: acker}
			result := relay.takeOverFrame(ctx, previous, msg, nil)
			wantACK := kind == "withdrawal-mark"
			if result.ended != wantACK || (acker.acks == 1) != wantACK || (acker.naks == 1) == wantACK {
				t.Fatalf("lookup %s result=%+v ack=%d nak=%d, want ACK=%t", kind, result, acker.acks, acker.naks, wantACK)
			}
			copies := executorRetainedCopies(t, r.harness.client, keptLane{role: role, keepFor: keep.For})
			wantCopies := 1
			if kind == "wrong-lane" {
				wantCopies = 0
			}
			if len(copies) != wantCopies {
				t.Fatalf("relay changed the payload lane: %d copies, want %d", len(copies), wantCopies)
			}
		})
	}
}

func TestExecutorRetainedCutoverFrameWaitsForHolderAndFinishesPurgedFrame(t *testing.T) {
	r := newExecutorRetainedRig(t)
	const previous, role = "ses_retained_wait", "retained-wait"
	ctx := testwait.Context(t)
	original := r.frame(t, previous, role, "publish.retained-wait", bus.Keep{})
	subject := bus.FrameTakeoverSubject(role, previous, original.Sequence)
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: r.clock.Now().Add(-2 * time.Hour).UnixMilli(), Next: original.Sequence}
	if err := r.harness.client.EnsureFrameTakeoverRecord(ctx, subject, record); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.harness.registry.SetRole(previous, "executor-retained", role, false); err != nil {
		t.Fatal(err)
	}
	result, err := runTakeoverPass(ctx, r.cfg, executorRetainedRecord(t, r.harness.client, role, subject))
	if err != nil || result.record.Record.Finished {
		t.Fatalf("a two-hour-old frame record whose holder still holds the role finished: %+v, err=%v", result, err)
	}
	if copies := executorRetainedCopies(t, r.harness.client, keptLane{role: role}); len(copies) != 0 {
		t.Fatalf("the current holder's frame was copied: %+v", copies)
	}
	if _, _, err := r.harness.registry.SetRole("ses_retained_replacement", "executor-retained", role, false); err != nil {
		t.Fatal(err)
	}
	if err := r.harness.client.JS().DeleteMsg(bus.Stream, original.Sequence); err != nil {
		t.Fatal(err)
	}
	result, err = runTakeoverPass(ctx, r.cfg, executorRetainedRecord(t, r.harness.client, role, subject))
	if err != nil || !result.done || !result.record.Record.Finished {
		t.Fatalf("purged frame pass=%+v err=%v, want its record finished", result, err)
	}
}

func TestExecutorRetainedCutoverOrdinaryStartupLeavesCopiesUntouched(t *testing.T) {
	r := newExecutorRetainedRig(t)
	const role = "retained-stopped"
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	item := listenerCopy(role, "", "a copy waiting while no executor runs")
	item.Source = "dispatch"
	item.SourceEventID = "dispatch-post:comment:123e4567-e89b-42d3-a456-426614174000"
	if _, err := r.harness.client.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(role), item, "executor-retained-stopped", bus.Keep{Since: time.Now().Add(-2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	attempt := r.executor(t, nil)
	attempt.cancel()
	testwait.Receive(t, "the executor to stop before the retained pass", attempt.done)
	done := startKeptRoleSweep(ctx, r.cfg, time.Second, 0)
	select {
	case <-done:
	default:
		t.Fatal("a cutover non-executor started the ordinary global retained sweep")
	}
	for _, dispatch := range []bool{false, true} {
		cfg := config.Service{MachineID: "retained-non-executor", NATSURLs: []string{r.uri}, RoleControlCutover: true, DispatchListener: dispatch}
		lane, err := startRoleLane(cfg, nil, coreNATSDeliveryHandler(r.cfg), r.cfg.roleForwards, r.harness.metrics, r.cfg.logger, newNATSStart(0))
		if err != nil {
			t.Fatal(err)
		}
		if lane.client != nil {
			lane.drain(r.cfg.logger, time.Second)
			t.Fatalf("cutover non-executor dispatch=%t started an ordinary role lane", dispatch)
		}
	}
	if cursor, err := r.harness.client.ReadKeptRoleCursor(ctx, role); err != nil || cursor.Sequence != 0 {
		t.Fatalf("a non-executor advanced the waiting copy's cursor: %+v, err=%v", cursor, err)
	}
	if notices, err := readStored(ctx, r.harness.client, bus.KeptExpiredSubject(role)); err != nil || len(notices) != 0 {
		t.Fatalf("a non-executor expired the waiting copy: %+v, err=%v", notices, err)
	}
	if copies := executorRetainedCopies(t, r.harness.client, keptLane{role: role}); len(copies) != 1 {
		t.Fatalf("the stopped executor's waiting copies changed: %+v", copies)
	}
}

func TestExecutorRetainedCutoverAttemptEndCancelsAndJoinsSweep(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		t.Run(fmt.Sprintf("disconnect=%t", disconnect), func(t *testing.T) {
			r := newExecutorRetainedRig(t)
			const previous, role = "ses_retained_cancel", "retained-cancel"
			original := r.frame(t, previous, role, "publish.retained-cancel", bus.Keep{})
			subject := bus.FrameTakeoverSubject(role, previous, original.Sequence)
			record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: r.clock.Now().UnixMilli(), Next: original.Sequence}
			if err := r.harness.client.EnsureFrameTakeoverRecord(testwait.Context(t), subject, record); err != nil {
				t.Fatal(err)
			}
			entered := make(chan context.Context, 1)
			exited := make(chan struct{})
			var once sync.Once
			attempt := r.executor(t, func(cfg listenerDeliveryHandlerConfig) listenerDeliveryHandlerConfig {
				cfg.roleTurns.ReadLease = func(ctx context.Context, _ string) (rolelease.LeaseRead, error) {
					once.Do(func() { entered <- ctx })
					<-ctx.Done()
					close(exited)
					return rolelease.LeaseRead{}, ctx.Err()
				}
				return cfg
			})
			r.pulse(t)
			readCtx := testwait.Receive(t, "the attempt sweep's lease read before its copy", entered)
			if disconnect {
				attempt.client.Connection().Close()
			} else {
				attempt.cancel()
			}
			testwait.Receive(t, "the ended attempt to join its retained work", attempt.done)
			select {
			case <-exited:
			default:
				t.Fatal("executor attempt returned before its retained sweep exited")
			}
			if !errors.Is(readCtx.Err(), context.Canceled) {
				t.Fatalf("retained work ended with %v, want attempt cancellation", readCtx.Err())
			}
			if copies := executorRetainedCopies(t, r.harness.client, keptLane{role: role}); len(copies) != 0 {
				t.Fatalf("an ended executor attempt copied payload: %+v", copies)
			}
			if executorRetainedRecord(t, r.harness.client, role, subject).Record.Finished {
				t.Fatal("an ended attempt finished a record whose copy was never stored")
			}
		})
	}
}

func TestExecutorRetainedCutoverPreCutRelayAndSweepStayOrdinary(t *testing.T) {
	r := newExecutorRetainedRig(t)
	r.cfg.roleControlCutover = false
	const previous, role = "ses_retained_precut", "retained-precut"
	ctx := testwait.Context(t)
	original := r.frame(t, previous, role, "publish.retained-precut", bus.Keep{})
	acker := &executorRetainedAcker{}
	relay := &sessionRelays{cfg: r.cfg, logger: r.cfg.logger, nakDelay: time.Millisecond}
	msg := bus.SessionMessage{Subject: original.Subject, Header: original.Headers, Data: original.Data, StreamSeq: original.Sequence, StoredAt: original.Time, Delivered: 1, SessionAcker: acker}
	if result := relay.takeOverFrame(ctx, previous, msg, nil); !result.ended || acker.acks != 1 || acker.naks != 0 {
		t.Fatalf("pre-cut relay=%+v ack=%d nak=%d, want its ordinary copy-before-ACK", result, acker.acks, acker.naks)
	}
	awaitKeptHandoversIdle(t, &r.cfg, role)
	copies := executorRetainedCopies(t, r.harness.client, keptLane{role: role})
	if len(copies) != 1 || copies[0].Headers.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != "" {
		t.Fatalf("pre-cut copies=%+v, want the ordinary unfenced relay copy", copies)
	}
	if records, err := r.harness.client.TakeoverRecords(ctx, role); err != nil || len(records) != 0 {
		t.Fatalf("pre-cut relay created per-frame bookkeeping: %+v, err=%v", records, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	done := startKeptRoleSweep(ctx, r.cfg, time.Second, 0)
	defer func() { cancel(); <-done }()
	r.clock.AwaitArmed(t, "the unchanged pre-cut ordinary sweep", 1)
	r.clock.Advance(2 * time.Hour)
	testwait.Until(t, "the pre-cut ordinary sweep to expire the relay copy", func() (int, bool) {
		notices, err := readStored(testwait.Context(t), r.harness.client, bus.KeptExpiredSubject(role))
		if err != nil {
			t.Fatal(err)
		}
		return len(notices), len(notices) == 1
	})
	if !strings.HasPrefix(copies[0].MsgID, bus.KeptMsgID("publish.retained-precut", role)) {
		t.Fatalf("pre-cut copy lost its existing frame identity: %q", copies[0].MsgID)
	}
}

func TestExecutorRetainedCutoverNonExecutorClaimAndRenewalLeaveRetainedWork(t *testing.T) {
	for _, claim := range []bool{false, true} {
		t.Run(fmt.Sprintf("claim=%t", claim), func(t *testing.T) {
			r := newExecutorRetainedRig(t)
			const role = "retained-ordinary-route"
			item := listenerCopy(role, "", "retained work is owned by the stopped executor")
			item.Source = "dispatch"
			item.SourceEventID = "dispatch-post:comment:123e4567-e89b-42d3-a456-426614174000"
			ctx := testwait.Context(t)
			if _, err := r.harness.client.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(role), item, "retained-ordinary-route", bus.Keep{Since: time.Now().Add(-2 * time.Hour)}); err != nil {
				t.Fatal(err)
			}
			run := runKeptRoleDrain
			if claim {
				run = runTakenRoleDrain
			}
			startHandover(r.cfg, role, run)
			r.cfg.roleKeepDrains.running.Wait()
			if cursor, err := r.harness.client.ReadKeptRoleCursor(ctx, role); err != nil || cursor.Sequence != 0 {
				t.Fatalf("non-executor route advanced a kept cursor: %+v, err=%v", cursor, err)
			}
			if notices, err := readStored(ctx, r.harness.client, bus.KeptExpiredSubject(role)); err != nil || len(notices) != 0 {
				t.Fatalf("non-executor route expired a retained copy: %+v, err=%v", notices, err)
			}
		})
	}
}

func TestExecutorRetainedCutoverEndedAttemptCannotStartForward(t *testing.T) {
	r := newExecutorRetainedRig(t)
	ctx := testwait.Context(t)
	attempt, err := r.harness.client.NewAttempt(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Close()
	cfg := r.cfg
	cfg.client = attempt
	cfg.roleTurns = listenerRoleTurns(attempt, "executor-retained-ended-forward")
	cfg.forwardRole = startRoleForward(attempt, cfg.clk())
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	const role, holder = "retained-ended-forward", "ses_retained_ended_forward"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "publish.retained-ended-forward")
	subject := contracts.LegacyAgentSubject(holder)
	_, err = cfg.forwardAndWait(ctx, subject, item, "retained-ended-forward", time.Second, bus.Keep{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ended-attempt forward returned %v, want context cancellation before acquiring a turn", err)
	}
	if copies, err := readStored(testwait.Context(t), r.harness.client, subject); err != nil || len(copies) != 0 {
		t.Fatalf("ended attempt stored a forward: %+v, err=%v", copies, err)
	}
	if turns, err := readStored(testwait.Context(t), r.harness.client, roleturn.FenceSubject(role)); err != nil || len(turns) != 0 {
		t.Fatalf("ended attempt acquired a role turn: %+v, err=%v", turns, err)
	}
}

func TestExecutorRetainedCutoverCoreRoleKeepHonorsAttemptCancellation(t *testing.T) {
	r := newExecutorRetainedRig(t)
	attempt, err := r.harness.client.NewAttempt(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Close()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	cfg := r.cfg
	cfg.client = attempt
	cfg.roleContext = ctx
	cfg.roleTurns = listenerRoleTurns(attempt, "executor-retained-ended-keep")
	cfg.keepPublish = attempt.PublishStoredAckKeptFor
	const role = "retained-ended-keep"
	item := listenerCopy(role, "", "this keep belongs to an ended executor attempt")
	if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ended-attempt core-role keep returned %v, want context cancellation before acquiring a turn", err)
	}
	if copies := executorRetainedCopies(t, r.harness.client, keptLane{role: role}); len(copies) != 0 {
		t.Fatalf("ended attempt kept a core-role message: %+v", copies)
	}
	if turns, err := readStored(testwait.Context(t), r.harness.client, roleturn.FenceSubject(role)); err != nil || len(turns) != 0 {
		t.Fatalf("ended attempt acquired a core-role keep turn: %+v, err=%v", turns, err)
	}
}

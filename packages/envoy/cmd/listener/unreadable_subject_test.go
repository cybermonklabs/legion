package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func unreadableHarness(t *testing.T) (*bustest.UnreadableReads, listenerDeliveryHarness) {
	t.Helper()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	return reads, newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, reads.URL()))
}

type unreadableTakeover struct {
	reads    *bustest.UnreadableReads
	harness  listenerDeliveryHarness
	role     string
	previous string
	eventID  string
	first    uint64
}

func newUnreadableTakeover(t *testing.T, name string) *unreadableTakeover {
	t.Helper()
	reads, harness := unreadableHarness(t)
	r := &unreadableTakeover{reads: reads, harness: harness, role: name + "-role", previous: "ses_" + name + "_previous"}
	r.storeRoleMessage(t, r.agent(), name)
	return r
}

func (r *unreadableTakeover) storeRoleMessage(t *testing.T, subject, name string) {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+r.role, name+"."+id.New())
	ack, err := r.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store a role message of %s on %s: %v", r.role, subject, err)
	}
	r.eventID, r.first = item.EventID, ack.Sequence
	if _, _, err := r.harness.registry.SetRole("ses_"+name+"_taker", "test-machine", r.role, false); err != nil {
		t.Fatalf("claim %s: %v", r.role, err)
	}
}

func (r *unreadableTakeover) agent() string { return contracts.LegacyAgentSubject(r.previous) }

func (r *unreadableTakeover) write(t *testing.T, record bus.TakeoverRecord) bus.StoredTakeoverRecord {
	t.Helper()
	record.Role, record.Previous = r.role, r.previous
	if record.ClaimedAt == 0 {
		record.ClaimedAt = time.Now().Add(-takeoverRecordLife - 10*time.Minute).UnixMilli()
	}
	if err := r.harness.client.WriteTakeoverRecord(testwait.Context(t), bus.TakeoverSubject(r.role, r.previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record of %s: %v", r.role, err)
	}
	return r.record(t)
}

func (r *unreadableTakeover) record(t *testing.T) bus.StoredTakeoverRecord {
	t.Helper()
	records, err := r.harness.client.TakeoverRecords(testwait.Context(t), r.role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover records of %s: %d records, %v; want the one this test wrote", r.role, len(records), err)
	}
	return records[0]
}

func (r *unreadableTakeover) requireNotFinishedOnTheMiss(t *testing.T, stored bus.StoredTakeoverRecord) {
	t.Helper()
	_, err := runTakeoverPass(testwait.Context(t), r.harness.config, stored)
	if r.record(t).Record.Finished {
		t.Fatalf("the takeover record of %s is Finished after a pass whose read of %s answered no message while the stream's leader lists message %d there (the pass answered %v); want it unfinished, so a later pass copies the message",
			r.role, r.agent(), r.first, err)
	}
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the pass answered %v; want bus.ErrUnreadableSubject", err)
	}
	if next := r.record(t).Record.Next; next != stored.Record.Next {
		t.Fatalf("the takeover record of %s goes on from %d after the miss; want %d, before the message", r.role, next, stored.Record.Next)
	}
	r.reads.Heal()
	if _, err := runTakeoverPasses(testwait.Context(t), r.harness.config, []bus.StoredTakeoverRecord{r.record(t)}); err != nil {
		t.Fatalf("run the record's passes once the leader reads %s again: %v", r.agent(), err)
	}
	if copies := copiesOf(storedEnvelopes(t, r.harness.client, bus.KeptRoleSubject(r.role)), r.eventID); copies != 1 {
		t.Fatalf("role %s's kept lane holds %d copies of message %s once the leader reads %s again; want 1:\n%s", r.role, copies, r.eventID, r.agent(), r.harness.logs.String())
	}
	past := time.Since(time.UnixMilli(stored.Record.ClaimedAt)) > takeoverRecordLife
	if finished := r.record(t).Record.Finished; finished != past {
		t.Fatalf("the takeover record of %s is finished=%t after the pass that copied its last message; want %t, whether its life is over", r.role, finished, past)
	}
}

func TestATakeoverPassDoesNotFinishOnAMessageItsLeaderListsButCannotRead(t *testing.T) {
	t.Parallel()
	r := newUnreadableTakeover(t, "unread-next")
	stored := r.write(t, bus.TakeoverRecord{Next: r.first})
	r.reads.Fail(bustest.NextRead, r.agent(), -1)
	r.requireNotFinishedOnTheMiss(t, stored)
}

func TestATakeoverPassDoesNotFinishWhenItCannotReadTheEndOfThePreviousSubject(t *testing.T) {
	t.Parallel()
	r := newUnreadableTakeover(t, "unread-end")
	stored := r.write(t, bus.TakeoverRecord{Next: r.first})
	r.reads.Fail(bustest.LastRead, r.agent(), -1)
	r.requireNotFinishedOnTheMiss(t, stored)
}

// TestASweepRunsNoPassOfARecordThatNamesAWildcardAsTheFormerHolder holds a sweep to records that
// name one session: a pass of any other reads the mail of every session from the middle of the log.
func TestASweepRunsNoPassOfARecordThatNamesAWildcardAsTheFormerHolder(t *testing.T) {
	t.Parallel()
	r := newUnreadableTakeover(t, "wildcard-holder")
	ctx, client := testwait.Context(t), r.harness.client
	wild := bus.TakeoverRecord{Role: r.role, Previous: "*", ClaimedAt: time.Now().UnixMilli(), Next: r.first}
	if err := client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(r.role, "*", id.New()), wild); err != nil {
		t.Fatalf("write a takeover record of *: %v", err)
	}
	if err := client.WriteHandoverRecord(ctx, bus.HandoverSubject(r.role, "*", "ses_wildcard_successor"), wild); err != nil {
		t.Fatalf("write a handover record of *: %v", err)
	}
	subject := bus.TakeoverSubject(r.role, r.previous, id.New())
	if err := client.WriteTakeoverRecord(ctx, subject, bus.TakeoverRecord{Role: r.role, Previous: r.previous, ClaimedAt: wild.ClaimedAt, Next: r.first}); err != nil {
		t.Fatalf("write the takeover record of %s: %v", r.previous, err)
	}
	before := len(r.reads.Reads())
	sweepOnce(ctx, r.harness.config)
	for _, read := range r.reads.Reads()[before:] {
		if strings.HasPrefix(read.Subject, contracts.AgentTopicPrefix) && strings.ContainsAny(read.Subject, "*>") {
			t.Errorf("the sweep read the mail of every session: %+v", read)
		}
	}
	if copies := copiesOf(storedEnvelopes(t, client, bus.KeptRoleSubject(r.role)), r.eventID); copies != 1 {
		t.Errorf("role %s's kept lane holds %d copies of message %s, want the one of %s's record", r.role, copies, r.eventID, r.previous)
	}
	if stored := r.record(t); stored.Subject != subject || stored.Record.Next <= r.first {
		t.Errorf("the role's record is %+v, want that of %s, moved past message %d", stored, r.previous, r.first)
	}
}

func TestAFloorMissedTakeoverRecordDoesNotFinishOnAFirstMessageItCannotRead(t *testing.T) {
	t.Parallel()
	r := newUnreadableTakeover(t, "unread-since")
	stored := r.write(t, bus.TakeoverRecord{FloorMissed: true})
	r.reads.Fail(bustest.SinceRead, r.agent(), -1)
	r.requireNotFinishedOnTheMiss(t, stored)
}

// TestATakeoverPassDoesNotFinishOnAFormsMessageItCannotRead holds a pass to the rule of the agent
// subject on a per-session form of the former holder, whose end it reads by a filter and whose
// messages it reads by the form's full name: the record stays unfinished, the ERROR names the former
// holder, and the pass after the leader reads the message again copies it.
func TestATakeoverPassDoesNotFinishOnAFormsMessageItCannotRead(t *testing.T) {
	t.Parallel()
	for _, form := range []struct{ name, stored, filter string }{
		{"Dispatch's form", "notifications.dispatch.agent.INFRA.%s", "notifications.dispatch.agent.*.%s"},
		{"the merge-state form", "notifications.github._._.merge_state.%s.acme.widgets.7", "notifications.github._._.merge_state.%s.>"},
	} {
		for _, miss := range []struct {
			name   string
			kind   bustest.ReadKind
			read   string
			listed bool
			record func(first uint64) bus.TakeoverRecord
		}{
			{"the next message", bustest.NextRead, "next", false, func(first uint64) bus.TakeoverRecord { return bus.TakeoverRecord{Next: first} }},
			{"the next message of a listed form", bustest.NextRead, "next", true, func(first uint64) bus.TakeoverRecord {
				return bus.TakeoverRecord{Next: first, ClaimedAt: time.Now().UnixMilli()}
			}},
			{"the end", bustest.LastRead, "end", false, func(first uint64) bus.TakeoverRecord { return bus.TakeoverRecord{Next: first} }},
			{"the first message since the claim", bustest.SinceRead, "since", false, func(uint64) bus.TakeoverRecord { return bus.TakeoverRecord{FloorMissed: true} }},
		} {
			t.Run(form.name+"/"+miss.name, func(t *testing.T) {
				t.Parallel()
				reads, harness, met, logs := unreadableOwnerHarness(t)
				r := &unreadableTakeover{reads: reads, harness: harness, role: "unread-form-role", previous: "ses_unread_form_previous"}
				stored := fmt.Sprintf(form.stored, r.previous)
				unread := stored
				if miss.kind == bustest.LastRead {
					unread = fmt.Sprintf(form.filter, r.previous)
				}
				r.storeRoleMessage(t, stored, "unread-form")
				record := r.write(t, miss.record(r.first))
				reads.Fail(miss.kind, unread, -1)
				if miss.listed {
					mail, err := listAllMail(testwait.Context(t), harness.client)
					if err != nil || !slices.Equal(mail.bySession[r.previous], []string{stored}) {
						t.Fatalf("UNKNOWN: the list of the mail = %+v, %v; want it to name %s", mail, err, stored)
					}
					r.harness.config.mailList = &mailList{last: mail.last}
					if _, err := runTakeoverPass(testwait.Context(t), r.harness.config, record); err != nil {
						t.Fatalf("UNKNOWN: a pass whose list leaves %s out answered %v; want nil, since it reads no subject that its list leaves out", stored, err)
					}
					r.harness.config.mailList = mail
				}
				r.requireNotFinishedOnTheMiss(t, record)
				lines := linesIn(logs.String(), "envoy nats the stream's leader lists a message on the subject but cannot read it", nil)
				if len(lines) != 1 {
					t.Fatalf("the pass logged %d persistent-miss lines, want one:\n%s", len(lines), logs.String())
				}
				for key, want := range map[string]any{"level": "ERROR", "subject": unread, "kind": "agent", "session_id": r.previous, "read": miss.read, "writer": "listener_session"} {
					if lines[0][key] != want {
						t.Errorf("the persistent-miss ERROR has %s=%v, want %v:\n%s", key, lines[0][key], want, logs.String())
					}
				}
				requireUnreadableOwnerMetrics(t, met, 1, 0)
			})
		}
	}
}

func TestAHeldHandoverRaisesItsAlertWhenItsMailCheckCannotReadTheReplacedSubject(t *testing.T) {
	t.Parallel()
	const previous = "ses_unread_mail_previous"
	for _, row := range []struct{ name, stored string }{
		{"the agent subject", "notifications.agent." + previous},
		{"Dispatch's form", "notifications.dispatch.agent.INFRA." + previous},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireHeldHandoverAlertOnTheMiss(t, previous, row.stored)
		})
	}
}

func requireHeldHandoverAlertOnTheMiss(t *testing.T, previous, stored string) {
	t.Helper()
	reads, harness := unreadableHarness(t)
	countHandoversPending(&harness.config, harness.metrics)
	const role, successor = "unread-mail-role", "ses_unread_mail_successor"
	ctx := testwait.Context(t)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unread-mail."+id.New())
	if _, err := harness.client.JS().Publish(stored, marshalListenerEnvelope(t, item), natsgo.Context(ctx)); err != nil {
		t.Fatalf("store a role message on %s: %v", stored, err)
	}
	now := time.Now()
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: now.UnixMilli()}
	reads.Fail(bustest.NextRead, stored, -1)
	if err := handoverPending(ctx, harness.config, record, successor, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("hold the handover: %v", err)
	}
	held := handoverPendingRecords(t, harness.logs.String())
	if len(held) != 1 || held[0].MailCheck != mailCheckUnfinished {
		t.Fatalf("the held handover logged %+v; want one line %q with mail_check %q, since the check could not read %s:\n%s", held, heldHandoverLine, mailCheckUnfinished, stored, harness.logs.String())
	}
	if n := handoversPendingOn(t, harness); n != 1 {
		t.Fatalf("the held handover counted %d; want 1", n)
	}
	reads.Heal()
	if err := handoverPending(ctx, harness.config, record, successor, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("hold the handover once the leader reads %s again: %v", stored, err)
	}
	if held := handoverPendingRecords(t, harness.logs.String()); len(held) != 2 || held[1].MailCheck != mailFound {
		t.Fatalf("once the leader reads %s again the held handover logged %+v; want a second line with mail_check %q", stored, held, mailFound)
	}
}

type unreadableDrain struct {
	reads    *bustest.UnreadableReads
	harness  listenerDeliveryHarness
	cfg      listenerDeliveryHandlerConfig
	role     string
	item     contracts.Envelope
	kept     uint64
	forwards chan string
}

func newUnreadableDrain(t *testing.T, name string) *unreadableDrain {
	t.Helper()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	d := &unreadableDrain{reads: reads, harness: harness, role: name + "-role", forwards: make(chan string, 8)}
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		d.forwards <- item.EventID
		return nil
	})
	d.cfg = wireTestRoleForwarder(t, cfg)
	claimRoleWith(t, harness, "ses_"+name+"_holder", d.role, liveRoleActEntry)
	d.item = listenerTestEnvelope(contracts.RoleTopicPrefix+d.role, name+"."+id.New())
	kept, err := keepRoleMessage(d.cfg, d.role, d.item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", d.role, err)
	}
	d.kept = kept.sequence
	return d
}

func (d *unreadableDrain) requireForwardedOnceReadable(t *testing.T) {
	t.Helper()
	clk := clocktest.New(time.Now())
	cfg := d.cfg
	cfg.clock = clk
	startHandover(cfg, d.role, runKeptRoleDrain)
	clk.AwaitArmedAt(t, "the next look at the lane NATS cannot read", clk.Now().Add(roleKeepDrainRetryPause))
	release, free := cfg.roleKeepDrains.tryHold(d.role)
	if !free {
		t.Fatalf("role %s's lock is held while its lane waits to be read again", d.role)
	}
	release()
	d.reads.Heal()
	clk.Advance(roleKeepDrainRetryPause)
	if forwarded := testwait.Receive(t, "the copy's forward to the role's holder", d.forwards); forwarded != d.item.EventID {
		t.Fatalf("the drain forwarded event %s, want %s", forwarded, d.item.EventID)
	}
	awaitKeptHandoversIdle(t, &cfg, d.role)
	if errorLine.MatchString(d.harness.logs.String()) {
		t.Fatalf("a lane that was read again is reported at Error:\n%s", d.harness.logs.String())
	}
}

func TestAKeptRoleDrainDoesNotEndDrainedOnACopyItCannotRead(t *testing.T) {
	t.Parallel()
	d := newUnreadableDrain(t, "unread-copy")
	d.reads.Fail(bustest.SequenceRead, "", -1)
	d.requireForwardedOnceReadable(t)
}

func TestALaneThatADrainCannotReadAfterALostAnswerIsReadAgain(t *testing.T) {
	t.Parallel()
	d := newUnreadableDrain(t, "unread-after-loss")
	clk := clocktest.New(time.Now())
	cfg := d.cfg
	cfg.clock = clk
	forward := cfg.forwardRole
	var lost atomic.Bool
	cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		wait, err := forward(ctx, subject, item, msgID, timeout, keep)
		if err != nil || lost.Swap(true) {
			return wait, err
		}
		return func() (bus.StoredAck, error) {
			if ack, err := wait(); err != nil {
				return ack, err
			}
			d.reads.Fail(bustest.LastRead, bus.KeptRoleSubject(d.role), -1)
			return bus.StoredAck{}, errPassAckLost
		}, nil
	}
	startHandover(cfg, d.role, runKeptRoleDrain)
	clk.AwaitArmedAt(t, "the drain's next pass over the lane", clk.Now().Add(roleKeepDrainRetryPause))
	clk.Advance(roleKeepDrainRetryPause)
	clk.AwaitArmedAt(t, "the next look at the lane NATS cannot read", clk.Now().Add(roleKeepDrainRetryPause))
	d.reads.Heal()
	clk.Advance(roleKeepDrainRetryPause)
	for _, what := range []string{"the forward whose answer is lost", "the forward once the lane is read again"} {
		if forwarded := testwait.Receive(t, what, d.forwards); forwarded != d.item.EventID {
			t.Fatalf("%s holds event %s, want %s", what, forwarded, d.item.EventID)
		}
	}
	awaitKeptHandoversIdle(t, &cfg, d.role)
}

func TestTwoListenersHandOverAHealthyLaneBesideOneThatNATSCannotRead(t *testing.T) {
	t.Parallel()
	const role, holder, keepFor = "two-lanes-role", "ses_two_lanes_holder", 3 * time.Hour
	reads, harness := unreadableHarness(t)
	keep := func(name string, keep bus.Keep) (events []string, sequences []uint64) {
		for i := range 3 {
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("%s-%d-%s", name, i, id.New()))
			kept, err := keepRoleMessage(harness.config, role, item, keep)
			if err != nil {
				t.Fatalf("keep a message on the %s lane: %v", name, err)
			}
			events, sequences = append(events, item.EventID), append(sequences, kept.sequence)
		}
		return events, sequences
	}
	healthy, _ := keep("healthy", bus.Keep{})
	damaged, unreadable := keep("damaged", bus.Keep{For: keepFor, Key: "damaged"})
	claimRoleWith(t, harness, holder, role, liveRoleActEntry)
	damagedLane := (keptLane{role: role, keepFor: keepFor}).subject()
	reads.Damage(damagedLane, unreadable...)
	reads.Fail(bustest.LastRead, damagedLane, -1)

	var mu sync.Mutex
	var sent []string
	forwarded := func(of []string) []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.DeleteFunc(slices.Clone(sent), func(event string) bool { return !slices.Contains(of, event) })
	}
	clocks := make([]*clocktest.Fake, 2)
	listeners := make([]listenerDeliveryHandlerConfig, len(clocks))
	for i := range listeners {
		clocks[i] = clocktest.New(time.Now())
		cfg := harness.config
		cfg.clock, cfg.now, cfg.roleKeepDrains = clocktest.TimeoutsAtGiveUp(t, clocks[i]), clocks[i].Now, newRoleKeepGuards()
		cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
			mu.Lock()
			defer mu.Unlock()
			sent = append(sent, item.EventID)
			return nil
		})
		listeners[i] = wireTestRoleForwarder(t, cfg)
		startHandover(listeners[i], role, runKeptRoleDrain)
	}
	runUntil := func(what string, done func() bool) {
		t.Helper()
		testwait.Eventually(t, what, func() bool {
			if done() {
				return true
			}
			for _, clk := range clocks {
				clk.AdvanceWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
					if len(armed) == 0 {
						return time.Time{}, false
					}
					return slices.MinFunc(armed, time.Time.Compare), true
				})
			}
			return false
		})
	}

	runUntil("each listener to hand over the healthy lane and let the role's lock go", func() bool {
		return len(forwarded(healthy)) == len(healthy) && !slices.ContainsFunc(listeners, func(cfg listenerDeliveryHandlerConfig) bool {
			release, free := cfg.roleKeepDrains.tryHold(role)
			if free {
				release()
			}
			return !free
		})
	})
	if early := forwarded(damaged); len(early) != 0 {
		t.Fatalf("the damaged lane's messages %v were forwarded while NATS could not read it", early)
	}
	reads.Heal()
	runUntil("both listeners' handovers to end", func() bool {
		return !slices.ContainsFunc(listeners, func(cfg listenerDeliveryHandlerConfig) bool { return !cfg.roleKeepDrains.idle(role) })
	})
	for name, lane := range map[string][]string{"healthy": healthy, "damaged": damaged} {
		if got := forwarded(lane); !slices.Equal(got, lane) {
			t.Errorf("the listeners forwarded the %s lane's messages %v, want each once in the order %v", name, got, lane)
		}
	}
}

func TestAKeptLaneWhoseHeadCannotBeReadIsNotSkipped(t *testing.T) {
	t.Parallel()
	d := newUnreadableDrain(t, "unread-head")
	lane := keptLane{role: d.role}
	d.reads.Fail(bustest.LastRead, lane.subject(), -1)
	if head, err := readKeptLaneHead(testwait.Context(t), d.harness.client, lane); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("readKeptLaneHead of a lane whose last copy the leader cannot read = %+v, %v; want bus.ErrUnreadableSubject, not an empty lane", head, err)
	}
	var hold keptSweepHold
	walked := []keptIndexCopy{{seq: d.kept, stored: time.Now(), window: roleKeepWindow}}
	laneHasCopiesLeft(testwait.Context(t), d.cfg, lane, walked, keptOpenRange{}, passThroughAll, &hold)
	if hold.kept.seq != d.kept || hold.reason != keptSweepHoldUnread {
		t.Fatalf("the sweep holds its walk at %d for %q; want it held at the lane's copy %d for %q", hold.kept.seq, hold.reason, d.kept, keptSweepHoldUnread)
	}
	d.requireForwardedOnceReadable(t)
}

func TestTheWakeScanOfAKeptLaneAnswersAnErrorForACopyItCannotRead(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	const role = "unread-wake-role"
	kept, err := keepRoleMessage(harness.config, role, listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unread-wake."+id.New()), bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", role, err)
	}
	lane := keptLane{role: role}
	reads.Fail(bustest.SequenceRead, "", -1)
	wakes, err := keptLaneWakesItsRole(testwait.Context(t), harness.config, lane, kept.sequence, time.Now())
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the wake scan of a lane whose copy the leader cannot read = %t, %v; want bus.ErrUnreadableSubject", wakes, err)
	}
	reads.Heal()
	if wakes, err := keptLaneWakesItsRole(testwait.Context(t), harness.config, lane, kept.sequence, time.Now()); err != nil || !wakes {
		t.Fatalf("the wake scan once the leader reads the lane again = %t, %v; want the copy to wake role %s", wakes, err, role)
	}
}

func TestTheKeptRoleSweepDoesNotSkipCopiesWhoseEndItCannotRead(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	const skipped, later = "unread-sweep-role", "unread-sweep-later-role"
	first, err := keepRoleMessage(harness.config, skipped, listenerTestEnvelope(contracts.RoleTopicPrefix+skipped, "unread-sweep."+id.New()), bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", skipped, err)
	}
	if _, err := keepRoleMessage(harness.config, later, listenerTestEnvelope(contracts.RoleTopicPrefix+later, "unread-sweep-later."+id.New()), bus.Keep{For: 90 * time.Minute}); err != nil {
		t.Fatalf("keep a copy on role %s's keep-time lane: %v", later, err)
	}
	reads.Fail(bustest.LastRead, bus.KeptTopicPrefix+">", -1)
	sweep := newKeptRoleSweep()
	sweepAgain(t, harness.config, sweep)
	if sweep.from > first.sequence {
		t.Fatalf("after a pass that could not read where role %s's lane ends, the sweep's next walk starts at %d, past that lane's copy at %d:\n%s", skipped, sweep.from, first.sequence, harness.logs.String())
	}
	reads.Heal()
	sweepAgain(t, harness.config, sweep)
	if sweep.from != first.sequence {
		t.Fatalf("once the leader reads the lanes again the sweep's walk rests at %d; want role %s's copy at %d, which no drain has passed:\n%s", sweep.from, skipped, first.sequence, harness.logs.String())
	}
}

func TestUnreadableSweepStateDoesNotSilenceAnotherRolesPendingHandover(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		mark   bool
		newest bool
		fail   bool
	}{
		{name: "an unreadable takeover record", fail: true},
		{name: "a readable takeover record"},
		{name: "an unreadable walk mark", mark: true, fail: true},
		{name: "an unreadable walk mark that is the newest kept message", mark: true, newest: true, fail: true},
		{name: "a readable walk mark", mark: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			reads := bustest.StartUnreadableReads(t, url)
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, reads.URL()))
			direct := testnats.Connect(t, url)
			t.Cleanup(direct.Close)
			js, err := direct.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream beside the fault: %v", err)
			}
			harness.config.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
			countHandoversPending(&harness.config, harness.metrics)
			ctx := testwait.Context(t)
			const blockedRole, pendingRole = "a-unreadable-sweep", "b-pending-sweep"
			const blockedPrevious, previous, successor = "ses_sweep_blocked", "ses_sweep_pending", "ses_sweep_successor"
			now := time.Now()
			blocked := bus.TakeoverSubject(blockedRole, blockedPrevious, id.New())
			if err := harness.client.WriteTakeoverRecord(ctx, blocked, bus.TakeoverRecord{
				Role: blockedRole, Previous: blockedPrevious, ClaimedAt: now.UnixMilli(),
			}); err != nil {
				t.Fatalf("store the independently unreadable record: %v", err)
			}
			blockedBefore, err := js.GetLastMsg(bus.Stream, blocked)
			if err != nil {
				t.Fatalf("read the original record beside the fault: %v", err)
			}
			agent := contracts.LegacyAgentSubject(previous)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+pendingRole, "pending-sweep."+id.New())
			if _, err := harness.client.JS().Publish(agent, marshalListenerEnvelope(t, item), natsgo.Context(ctx)); err != nil {
				t.Fatalf("store the pending handover's unread mail: %v", err)
			}
			if err := harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(pendingRole, previous, successor),
				bus.TakeoverRecord{Role: pendingRole, Previous: previous, ClaimedAt: now.UnixMilli()}); err != nil {
				t.Fatalf("store the readable pending handover: %v", err)
			}
			pending, err := harness.client.TakeoverRecords(ctx, pendingRole)
			if err != nil || len(pending) != 1 {
				t.Fatalf("read the pending handover: %v, %v", pending, err)
			}
			if _, err := runTakeoverPasses(ctx, harness.config, pending); err != nil {
				t.Fatalf("run the pending handover before the sweep fault: %v", err)
			}
			requirePending := func(want int) {
				t.Helper()
				var found []handoverPendingRecord
				for _, line := range handoverPendingRecords(t, harness.logs.String()) {
					if line.Role == pendingRole {
						found = append(found, line)
					}
				}
				if len(found) != want || handoversPendingOn(t, harness) != int64(want) {
					t.Errorf("readable role %s has %d recurring ERROR events and counter %d; want %d of each:\n%s",
						pendingRole, len(found), handoversPendingOn(t, harness), want, harness.logs.String())
				}
				for _, line := range found {
					if line.Level != "ERROR" || line.Previous != previous || line.SessionID != successor || line.MailCheck != mailFound {
						t.Errorf("the pending handover logged %+v; want ERROR naming its sessions and found mail", line)
					}
				}
			}
			requirePending(1)
			sweep := newKeptRoleSweep()
			kind, subject := bustest.LastRead, blocked
			if row.mark {
				var kept uint64
				if row.newest {
					copied, err := keepRoleMessage(harness.config, blockedRole,
						listenerTestEnvelope(contracts.RoleTopicPrefix+blockedRole, "sweep-mark."+id.New()), bus.Keep{})
					if err != nil {
						t.Fatalf("store the walk mark's kept copy: %v", err)
					}
					kept = copied.sequence
				} else {
					kept = keepUnended(t, harness.client, blockedRole)
					writeCursor(t, harness.client, blockedRole, bus.KeptRoleCursor{Kept: kept}, 0)
				}
				stored, err := js.GetMsg(bus.Stream, kept)
				if err != nil {
					t.Fatalf("read the walk mark beside the fault: %v", err)
				}
				sweep.stream, err = harness.client.StreamID(ctx)
				if err != nil {
					t.Fatalf("read the walk mark's stream identity: %v", err)
				}
				sweep.leader, err = harness.client.StreamLeader(ctx)
				if err != nil {
					t.Fatalf("read the leader the walk mark was read from: %v", err)
				}
				sweep.through, sweep.throughAt, sweep.from = stored.Sequence, stored.Time, stored.Sequence+1
				kind, subject = bustest.SequenceRead, ""
			}
			mark, from, stream := sweep.through, sweep.from, sweep.stream
			if row.fail {
				reads.Fail(kind, subject, -1)
			}
			for pass := 1; pass <= 2; pass++ {
				before := len(reads.Reads())
				sweepAgain(t, harness.config, sweep)
				witnessed := false
				for _, read := range reads.Reads()[before:] {
					if read.Kind == kind && read.Subject == subject && read.Unread == row.fail && (!row.mark || read.Seq == mark) {
						witnessed = true
					}
				}
				if pass == 1 || !row.mark || row.newest {
					if !witnessed {
						t.Errorf("sweep %d sent no matching read of its %s (%s), faulted %t", pass, kind, subject, row.fail)
					}
				}
				requirePending(1 + pass)
				if row.fail && row.newest && (sweep.from != from || sweep.through != mark || sweep.stream != stream) {
					t.Errorf("after a pass that could not read its walk mark at %d, the newest kept message, the sweep rests at from %d through %d on %q; want from %d through %d on %q, unchanged", mark, sweep.from, sweep.through, sweep.stream, from, mark, stream)
				}
				if row.fail && row.mark && !row.newest && (sweep.from != 0 || sweep.through != 0 || !sweep.throughAt.IsZero() || sweep.stream != stream) {
					t.Errorf("with its mark unreadable sweep %d left the start at %d, through %d, in stream %q; want 0, through nothing, in %q, so that the next one lists the kept lanes again",
						pass, sweep.from, sweep.through, sweep.stream, stream)
				}
				if row.fail && !row.mark {
					after, err := js.GetLastMsg(bus.Stream, blocked)
					if err != nil || after == nil || after.Sequence != blockedBefore.Sequence || string(after.Data) != string(blockedBefore.Data) {
						t.Errorf("the unreadable record changed: %+v, %v; want sequence %d and body %s", after, err, blockedBefore.Sequence, blockedBefore.Data)
					}
				}
				records, err := harness.client.TakeoverRecords(ctx, pendingRole)
				if err != nil || len(records) != 1 || records[0].Record.Finished {
					t.Errorf("the pending handover after sweep %d is %+v, %v; want its unfinished record", pass, records, err)
				}
			}
			reads.Heal()
			sweepAgain(t, harness.config, sweep)
			requirePending(4)
		})
	}
}

func TestTheProductionRelaySocketCountsAndLogsAnUnreadableStoredNotice(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	bustest.ProvisionURL(t, url, 1)
	publisher := setupPublishTestClientOn(t, url)
	reads := bustest.StartUnreadableReads(t, url)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	edge := startEdgeListenerProcess(t, cmdtest.Build(t, "envoy-listener"), reads.URL(),
		"unreadable-socket-edge", edgeProject, broker.Server.URL, edgeAccountToken)
	edge.waitHealthy(t)
	const sessionID = "ses_production_unreadable_notice"
	socketToken := "socket-" + id.New()
	broker.Says(socketToken, relaySocketAnswer(sessionID, caller.JKT(), time.Hour, edgeProject))
	origin := "127.0.0.1:" + strconv.Itoa(edge.port)
	signed := caller.Signed(t, http.MethodGet, "http://"+origin+relaySocketPath(sessionID), socketToken)
	header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 5 * time.Second}
	conn, response, err := dialer.Dial("ws://"+origin+relaySocketPath(sessionID), header)
	if err != nil {
		t.Fatalf("open the production relay socket: %v (%s)", err, describeUpgrade(response))
	}
	client := startRelaySocketClient(t, conn)
	client.subscribeOwn(sessionID)
	agent := contracts.LegacyAgentSubject(sessionID)
	streamID, err := publisher.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	item := listenerTestEnvelope(agent, relayNoticeDedupePrefix+id.New())
	item.Source = "envoy"
	data := marshalListenerEnvelope(t, item)
	stored, err := publisher.JS().Publish(agent, data, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the original notice-like message: %v", err)
	}
	requireMetrics := func(want int64) {
		t.Helper()
		status, body := callListener(t, edge.port, http.MethodGet, "/metrics", "")
		if status != http.StatusOK {
			t.Fatalf("the production /metrics answered %d: %s", status, body)
		}
		for name, kind := range map[string]string{
			"envoy_unreadable_subject_total": "counter",
			"envoy_unreadable_subjects":      "gauge",
		} {
			if !strings.Contains(body, "# TYPE "+name+" "+kind+"\n") {
				t.Errorf("the production /metrics has no %s family %s:\n%s", kind, name, body)
			}
			series := name + `{stream="ENVOY_NOTIFICATIONS",writer="listener_session"}`
			if value, declared := bodySeriesValue(body, series); !declared || value != float64(want) {
				t.Errorf("the production /metrics serves %s = %g (declared %t); want %d:\n%s", series, value, declared, want, body)
			}
			roleSeries := name + `{stream="ENVOY_NOTIFICATIONS",writer="listener_role"}`
			if value, declared := bodySeriesValue(body, roleSeries); !declared || value != 0 {
				t.Errorf("the production /metrics serves %s = %g (declared %t); want 0:\n%s", roleSeries, value, declared, body)
			}
		}
	}
	errorLines := func() []string {
		var found []string
		for line := range strings.Lines(edge.Output.String()) {
			if strings.Contains(line, "ERROR ") && strings.Contains(line, "name=envoy-relay-sockets") && strings.Contains(line, "subject="+agent) {
				found = append(found, line)
			}
		}
		return found
	}
	publishFrame := func(seq uint64) *natsgo.Subscription {
		t.Helper()
		reply := bus.SessionReplySubject(bus.RelayReplyPrefix+"stored-notice.test", sessionID)
		answers, err := publisher.Conn.SubscribeSync(reply)
		if err != nil {
			t.Fatalf("subscribe the frame's receipt: %v", err)
		}
		t.Cleanup(func() { _ = answers.Unsubscribe() })
		if err := publisher.Conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the frame's receipt subscription: %v", err)
		}
		frame := &natsgo.Msg{Subject: bus.DeliverSubject(sessionID), Reply: reply, Data: data,
			Header: bus.RelayFrameHeader(agent, seq, streamID, 1, time.Now(), false, bus.RelayGapRetention)}
		if err := publisher.Conn.PublishMsg(frame); err != nil {
			t.Fatalf("publish the claimed notice frame: %v", err)
		}
		return answers
	}
	requireHeld := func(answers *natsgo.Subscription) {
		t.Helper()
		answer, err := answers.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the production socket's withheld answer: %v\n%s", err, edge.Output.String())
		}
		if string(answer.Data) != bus.RelayReplyNak || answer.Header.Get(relayHeaderAnswerReason) != withheldNoticeUnread {
			t.Fatalf("the socket answered %q, headers %+v; want nak, notice_unread", answer.Data, answer.Header)
		}
	}
	requireMetrics(0)
	reads.Fail(bustest.SequenceRead, "", -1)
	before := len(reads.Reads())
	requireHeld(publishFrame(stored.Sequence))
	var faulted int
	for _, read := range reads.Reads()[before:] {
		if read.Kind == bustest.SequenceRead && read.Seq == stored.Sequence && read.Unread {
			faulted++
		}
	}
	if faulted != 2 {
		t.Errorf("the production socket sent %d faulted reads of sequence %d; want its first read and one reread", faulted, stored.Sequence)
	}
	requireMetrics(1)
	lines := errorLines()
	if len(lines) != 1 {
		t.Errorf("the production default sink logged %d socket ERROR lines; want one:\n%s", len(lines), edge.Output.String())
	} else {
		for _, field := range []string{"stream=" + bus.Stream, "kind=agent", "session_id=" + sessionID,
			"read=sequence sequence=" + strconv.FormatUint(stored.Sequence, 10), "writer=listener_session"} {
			if !strings.Contains(lines[0], field) {
				t.Errorf("the production socket ERROR lacks %s: %s", field, lines[0])
			}
		}
	}
	reads.Heal()
	reads.Fail(bustest.SequenceRead, "", 1)
	publishFrame(stored.Sequence)
	frame := client.next(listenerWaitBound(t))
	if envelopeOf(t, frame).EventID != item.EventID {
		t.Fatalf("the recovered read delivered %s; want %s", frame.raw, item.EventID)
	}
	reads.Heal()
	requireMetrics(1)
	if got := len(errorLines()); got != 1 {
		t.Errorf("a recovered socket read moved its ERROR-line count to %d; want 1", got)
	}
	requireHeld(publishFrame(stored.Sequence + 100))
	requireMetrics(1)
	if got := len(errorLines()); got != 1 {
		t.Errorf("a genuine subject end moved the socket ERROR-line count to %d; want 1", got)
	}
}

func TestTheProductionMainClientSeparatesSessionAndRoleUnreadableReads(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := bustest.StartUnreadableReads(t, url)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), reads.URL(), "unreadable-main-client")
	listener.waitHealthy(t)
	publisher := connectPublisher(t, url)
	const holder = "ses_production_unreadable_holder"
	status, body := callListener(t, listener.port, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(holder, "unreadable-main"))
	if status != http.StatusOK {
		t.Fatalf("register the role claimant: %d %s", status, body)
	}
	requireMetrics := func(sessionCount, roleCount int64) {
		t.Helper()
		status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
		if status != http.StatusOK {
			t.Fatalf("the production /metrics answered %d: %s", status, body)
		}
		for _, name := range []string{"envoy_unreadable_subject_total", "envoy_unreadable_subjects"} {
			for writer, want := range map[string]int64{"listener_session": sessionCount, "listener_role": roleCount} {
				series := name + `{stream="ENVOY_NOTIFICATIONS",writer="` + writer + `"}`
				if got, declared := bodySeriesValue(body, series); !declared || got != float64(want) {
					t.Errorf("the production /metrics serves %s = %g (declared %t); want %d:\n%s", series, got, declared, want, body)
				}
			}
		}
	}
	requireMetrics(0, 0)
	for _, row := range []struct {
		role, previous, writer string
		agent                  bool
	}{
		{role: "production-unreadable-record", previous: "ses_production_record_previous", writer: "listener_role"},
		{role: "production-unreadable-agent", previous: "ses_production_agent_previous", writer: "listener_session", agent: true},
	} {
		recordSubject := bus.TakeoverSubject(row.role, row.previous, id.New())
		agent := contracts.LegacyAgentSubject(row.previous)
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+row.role, "production-unreadable."+id.New())
		ack, err := publisher.JS().Publish(agent, marshalListenerEnvelope(t, item))
		if err != nil {
			t.Fatalf("store the previous holder's mail: %v", err)
		}
		record := bus.TakeoverRecord{Role: row.role, Previous: row.previous, Next: ack.Sequence,
			ClaimedAt: time.Now().Add(-takeoverRecordLife - time.Hour).UnixMilli()}
		if err := publisher.WriteTakeoverRecord(testwait.Context(t), recordSubject, record); err != nil {
			t.Fatalf("write the takeover record: %v", err)
		}
		faultSubject := recordSubject
		if row.agent {
			faultSubject = agent
		}
		reads.Fail(bustest.LastRead, faultSubject, -1)
		status, body := callListener(t, listener.port, http.MethodPost, "/v1/roles/set",
			`{"session_id":"`+holder+`","role":"`+row.role+`"}`)
		if status != http.StatusOK {
			t.Fatalf("claim role %s: %d %s", row.role, status, body)
		}
		testwait.Until(t, "the production main client's unreadable ERROR for "+faultSubject, func() (string, bool) {
			output := listener.Output.String()
			for line := range strings.Lines(output) {
				if strings.Contains(line, "ERROR ") && strings.Contains(line, "subject="+faultSubject) {
					return output, true
				}
			}
			return output, false
		})
		var logged []string
		for line := range strings.Lines(listener.Output.String()) {
			if strings.Contains(line, "ERROR ") && strings.Contains(line, "subject="+faultSubject) {
				logged = append(logged, line)
			}
		}
		if len(logged) != 1 || !strings.Contains(logged[0], "writer="+row.writer) || !strings.Contains(logged[0], "name=\"envoy-listener ") {
			t.Errorf("the main client logged %q; want one ERROR on writer %s from the main connection", logged, row.writer)
		}
		if row.agent {
			requireMetrics(1, 1)
		} else {
			requireMetrics(0, 1)
		}
		reads.Heal()
	}
}

func unreadableOwnerHarness(t *testing.T) (*bustest.UnreadableReads, listenerDeliveryHarness, *metrics.Registry, *cmdtest.LockedBuffer) {
	t.Helper()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	met := metrics.New()
	logs := &cmdtest.LockedBuffer{}
	client := setupPublishTestClientOn(t, reads.URL(),
		bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))),
		bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(met), "listener"))
	return reads, newListenerDeliveryHarnessOn(t, client), met, logs
}

func requireUnreadableOwnerMetrics(t *testing.T, met *metrics.Registry, sessions, roles int) {
	t.Helper()
	reply := httptest.NewRecorder()
	met.Handler().ServeHTTP(reply, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := reply.Body.String()
	client := bus.ClientUnreadableSeries("listener")
	counts := map[string]int{"listener_session": sessions, "listener_role": roles}
	for _, name := range []string{"envoy_unreadable_subject_total", "envoy_unreadable_subjects"} {
		series := 0
		for line := range strings.Lines(body) {
			if strings.HasPrefix(line, name+"{") {
				series++
			}
		}
		if series != len(client) {
			t.Errorf("%s exports %d series; want only the client's %d bounded stream/writer series:\n%s", name, series, len(client), body)
		}
		for writer, want := range counts {
			key := name + `{stream="ENVOY_NOTIFICATIONS",writer="` + writer + `"}`
			if got, present := bodySeriesValue(body, key); !present || got != float64(want) {
				t.Errorf("%s = %g (present %t); want %d:\n%s", key, got, present, want, body)
			}
		}
		for _, guarded := range client {
			if _, read := counts[guarded.Writer]; read {
				continue
			}
			key := fmt.Sprintf("%s{stream=%q,writer=%q}", name, guarded.Stream, guarded.Writer)
			if got, present := bodySeriesValue(body, key); !present || got != 0 {
				t.Errorf("%s = %g (present %t); want 0 on a guarded write's series:\n%s", key, got, present, body)
			}
		}
	}
}

func requireUnreadableOwnerLine(t *testing.T, output, subject, kind, ownerKey, owner, writer string, sequence uint64) {
	t.Helper()
	requireUnreadableReadLine(t, output, subject, kind, ownerKey, owner, writer, map[string]any{"read": "sequence", "sequence": float64(sequence)})
}

func requireUnreadableReadLine(t *testing.T, output, subject, kind, ownerKey, owner, writer string, read map[string]any) {
	t.Helper()
	const line = "envoy nats the stream's leader lists a message on the subject but cannot read it"
	lines := linesIn(output, line, nil)
	if len(lines) != 1 {
		t.Errorf("the production caller logged %d persistent-miss lines; want exactly one:\n%s", len(lines), output)
		return
	}
	fields := map[string]any{
		"level": "ERROR", "stream": "ENVOY_NOTIFICATIONS", "subject": subject,
		"kind": kind, ownerKey: owner, "writer": writer,
	}
	maps.Copy(fields, read)
	for key, want := range fields {
		if got := lines[0][key]; got != want {
			t.Errorf("the production caller's persistent-miss ERROR has %s=%v; want %v:\n%s", key, got, want, output)
		}
	}
	otherOwner := "session_id"
	if ownerKey == "session_id" {
		otherOwner = "role"
	}
	if got, present := lines[0][otherOwner]; present {
		t.Errorf("the production caller's persistent-miss ERROR invents %s=%v:\n%s", otherOwner, got, output)
	}
}

func requireNoUnreadableOwnerLine(t *testing.T, output string) {
	t.Helper()
	const line = "envoy nats the stream's leader lists a message on the subject but cannot read it"
	if found := linesIn(output, line, nil); len(found) != 0 {
		t.Errorf("a transient, healed or genuine-end read logged %d persistent-miss lines; want none:\n%s", len(found), output)
	}
}

func TestAKeptCopyReadNamesTheRoleItsCallerKnows(t *testing.T) {
	t.Parallel()
	reads, harness, met, logs := unreadableOwnerHarness(t)
	const role = "caller-known-kept-role"
	filter := bus.KeptTopicPrefix + ">"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "caller-known-keep."+id.New())
	requireUnreadableOwnerMetrics(t, met, 0, 0)

	before := logs.Len()
	reads.Fail(bustest.SequenceRead, "", -1)
	kept, err := keepRoleMessage(harness.config, role, item, bus.Keep{})
	if err != nil || kept.sequence == 0 || kept.repeat || kept.until == 0 {
		t.Fatalf("the first keep whose store-time read fails = %+v, %v; want its acknowledged copy and existing keep-window fallback", kept, err)
	}
	requireUnreadableOwnerLine(t, logs.String()[before:], filter, "kept role lane", "role", role, "listener_role", kept.sequence)
	requireUnreadableOwnerMetrics(t, met, 0, 1)

	before = logs.Len()
	if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("duplicate keep = %v; want the stored-copy validation to remain unfinished", err)
	}
	requireUnreadableOwnerLine(t, logs.String()[before:], filter, "kept role lane", "role", role, "listener_role", kept.sequence)
	requireUnreadableOwnerMetrics(t, met, 0, 2)

	before = logs.Len()
	if _, _, err := keptMarkAt(testwait.Context(t), harness.config, role, kept.sequence); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the late-forward withdrawal mark read = %v; want bus.ErrUnreadableSubject", err)
	}
	requireUnreadableOwnerLine(t, logs.String()[before:], filter, "kept role lane", "role", role, "listener_role", kept.sequence)
	requireUnreadableOwnerMetrics(t, met, 0, 3)

	reads.Heal()
	before = logs.Len()
	reads.Fail(bustest.SequenceRead, "", 1)
	if repeat, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil || !repeat.repeat || repeat.sequence != kept.sequence {
		t.Fatalf("duplicate keep after one transient miss = %+v, %v; want the original acknowledged copy", repeat, err)
	}
	requireNoUnreadableOwnerLine(t, logs.String()[before:])
	requireUnreadableOwnerMetrics(t, met, 0, 3)

	reads.Heal()
	before = logs.Len()
	if repeat, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil || !repeat.repeat || repeat.sequence != kept.sequence {
		t.Fatalf("the healed duplicate keep = %+v, %v; want the original acknowledged copy", repeat, err)
	}
	if mark, reaches, err := keptMarkAt(testwait.Context(t), harness.config, role, kept.sequence); err != nil || mark || !reaches {
		t.Fatalf("the healed ordinary kept-copy mark = %t, a copy that reaches the role %t, %v; want no withdrawal mark on such a copy", mark, reaches, err)
	}
	reads.Fail(bustest.SequenceRead, "", -1)
	if _, _, err := readKeptRoleAt(testwait.Context(t), harness.client, role, kept.sequence+1); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the real end past the kept copy = %v; want nats.ErrMsgNotFound", err)
	}
	requireNoUnreadableOwnerLine(t, logs.String()[before:])
	reads.Heal()
	otherRole := "caller-known-unrelated-kept-role"
	other := listenerTestEnvelope(contracts.RoleTopicPrefix+otherRole, "caller-known-other."+id.New())
	if _, err := keepRoleMessage(harness.config, otherRole, other, bus.Keep{}); err != nil {
		t.Fatalf("keep the other role's copy: %v", err)
	}
	before = logs.Len()
	if _, _, err := readKeptRoleAt(testwait.Context(t), harness.client, otherRole, kept.sequence); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("read the first role's sequence as another role = %v; want nats.ErrMsgNotFound", err)
	}
	requireNoUnreadableOwnerLine(t, logs.String()[before:])
	requireUnreadableOwnerMetrics(t, met, 0, 3)

	before = logs.Len()
	reads.Fail(bustest.SequenceRead, "", -1)
	if repeat, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("a duplicate keep whose copy cannot be read, with a later kept message = %+v, %v; want the validation to remain unfinished and no second copy", repeat, err)
	}
	reads.Heal()
	requireUnreadableOwnerLine(t, logs.String()[before:], filter, "kept role lane", "role", role, "listener_role", kept.sequence)
	requireUnreadableOwnerMetrics(t, met, 0, 4)
	if err := harness.client.JS().DeleteMsg(bus.Stream, kept.sequence, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("remove the first role's copy: %v", err)
	}
	if _, _, err := readKeptRoleAt(testwait.Context(t), harness.client, role, kept.sequence); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("read the removed copy = %v; want nats.ErrMsgNotFound", err)
	}
	reads.RequireNoSearch(t)
}

func TestADuplicateLegionHandoffReadNamesItsTargetSession(t *testing.T) {
	t.Parallel()
	reads, harness, met, logs := unreadableOwnerHarness(t)
	rig := newHandoffRigWithClient(t, 0, harness.client)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
	rig.register(t, handoffArchitect, "INFRA-204", "architect", "2026-10-26T03:00:00Z")
	rig.beat(t, true, time.Now())
	withPublishRoute(t, rig.deps)
	holdDeliveryBounds(rig.deps.delivery)
	rig.deps.delivery.handoff = rig.handoff
	send := func(target, role, key string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"target_session":%q,"role":%q,"source":"dispatch","message":"read the stored handoff","idempotency_key":%q}`, target, role, key)
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(body))
		request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, request)
		return recorder
	}
	for i, row := range []struct {
		name, session, filter, kind string
		request                     func(string) *httptest.ResponseRecorder
	}{
		{"session send", handoffAgent, ">", "agent", func(key string) *httptest.ResponseRecorder {
			return send(handoffAgent, "", key)
		}},
		{"role-marked send", handoffArchitect, ">", "agent", func(key string) *httptest.ResponseRecorder {
			return send(handoffArchitect, handoffRoleToken, key)
		}},
		{"role publish", handoffArchitect, listenerwire.LegionHandoffSubject("infra", handoffArchitect), "legion handoff", func(key string) *httptest.ResponseRecorder {
			recorder, _ := publishThrough(rig.deps, fmt.Sprintf(`{"topic":%q,"source":"agent","source_session":"ses_handoff_owner_sender","message":"read the stored handoff","idempotency_key":%q}`, contracts.RoleTopicPrefix+handoffRoleToken, key))
			return recorder
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads.Heal()
			key := "owner-handoff-" + strconv.Itoa(i) + "-" + id.New()
			requireUnreadableOwnerMetrics(t, met, i, 0)
			answered := func(reply *httptest.ResponseRecorder, duplicate bool) {
				t.Helper()
				var answer struct {
					Recipient string `json:"recipient"`
					EventID   string `json:"event_id"`
					Duplicate bool   `json:"duplicate"`
				}
				if reply.Code != http.StatusOK || json.Unmarshal(reply.Body.Bytes(), &answer) != nil ||
					answer.Recipient != row.session || answer.Duplicate != duplicate || answer.EventID == "" {
					t.Fatalf("the handoff answered %d %s; want 200, recipient %s, duplicate %t", reply.Code, reply.Body.String(), row.session, duplicate)
				}
			}
			before := logs.Len()
			answered(row.request(key), false)
			requireNoUnreadableOwnerLine(t, logs.String()[before:])
			subject := listenerwire.LegionHandoffSubject("infra", row.session)
			stored, err := harness.client.JS().GetLastMsg(bus.Stream, subject, natsgo.Context(testwait.Context(t)))
			if err != nil {
				t.Fatalf("read the first handoff's stored sequence: %v", err)
			}
			before = logs.Len()
			reads.Fail(bustest.SequenceRead, "", -1)
			refused := row.request(key)
			var refusal listenerwire.APIError
			if refused.Code != http.StatusServiceUnavailable || refused.Header().Get("Retry-After") != "1" ||
				json.Unmarshal(refused.Body.Bytes(), &refusal) != nil || !strings.HasPrefix(refusal.Error, storedCopyUnreadablePrefix) {
				t.Fatalf("the unreadable duplicate handoff answered %d, Retry-After %q, %s; want the unchanged retryable stored-copy refusal", refused.Code, refused.Header().Get("Retry-After"), refused.Body.String())
			}
			requireUnreadableOwnerLine(t, logs.String()[before:], row.filter, row.kind, "session_id", row.session, "listener_session", stored.Sequence)
			requireUnreadableOwnerMetrics(t, met, i+1, 0)

			reads.Heal()
			before = logs.Len()
			reads.Fail(bustest.SequenceRead, "", 1)
			answered(row.request(key), true)
			reads.Heal()
			answered(row.request(key), true)
			requireNoUnreadableOwnerLine(t, logs.String()[before:])
			requireUnreadableOwnerMetrics(t, met, i+1, 0)
		})
	}
}

func TestADuplicateSweptWakeReadKeepsItsRoleAndWarningPolicy(t *testing.T) {
	t.Parallel()
	reads, harness, met, logs := unreadableOwnerHarness(t)
	const role = "legion-acme-acme-903-reviewer"
	cfg := harness.config
	now := time.Now().Truncate(roleWakeInterval).Add(time.Second)
	cfg.now = func() time.Time { return now }
	keepWakingCopy(t, cfg, role)
	waiting := []keptLaneWait{{lane: keptLane{role: role}, from: 1}}
	raise := func() { raiseKeptRoleWake(testwait.Context(t), cfg, role, waiting) }
	copies := func() wakeCopy {
		t.Helper()
		return requireOneWakeOnEachSubject(t, "the swept-role wake", storedWakeCopies(t, harness.client, wakeKindRole, role),
			wakeRaised{kind: wakeKindRole, name: role, key: sweptRoleWakeID(role, now)}, wakeRowProjectSubject)
	}
	raise()
	shared := copies()
	requireUnreadableOwnerMetrics(t, met, 0, 0)
	before, policyBefore := logs.Len(), harness.logs.Len()
	reads.FailAt(shared.seq, -1)
	raise()
	requireUnreadableOwnerLine(t, logs.String()[before:], bus.LegionWakeTopic, "legion wake", "role", role, "listener_role", shared.seq)
	requireUnreadableOwnerMetrics(t, met, 0, 1)
	policy := harness.logs.String()[policyBefore:]
	warnings := linesIn(policy, "legion wake report not published", map[string]any{"level": "WARN", "role": role})
	if len(warnings) != 1 || warnings[0]["attempts"] != float64(1) ||
		len(linesIn(policy, reportKeptLine, nil)) != 0 {
		t.Errorf("the duplicate swept wake changed its one-warning/return policy:\n%s", policy)
	}
	if again := copies(); again.seq != shared.seq {
		t.Errorf("the failed duplicate wake replaced shared sequence %d with %d", shared.seq, again.seq)
	}
	reads.Heal()
	before = logs.Len()
	reads.FailAt(shared.seq, 1)
	raise()
	reads.Heal()
	raise()
	requireNoUnreadableOwnerLine(t, logs.String()[before:])
	requireUnreadableOwnerMetrics(t, met, 0, 1)
	if again := copies(); again.seq != shared.seq {
		t.Errorf("the recovered duplicate wake replaced shared sequence %d with %d", shared.seq, again.seq)
	}
}

func TestADuplicateWakeReportReadKeepsItsSessionAndRetries(t *testing.T) {
	t.Parallel()
	reads, harness, met, logs := unreadableOwnerHarness(t)
	const sessionID = "ses_caller_known_wake"
	project := wakeProject{token: wakeRowProject}
	key := agentWakeID(sessionID, bus.MsgIDKey(contracts.Envelope{DedupeKey: id.New()}))
	report := wakeReport{Kind: wakeKindAgent, Session: sessionID}
	reportLogs := &lockedBuffer{}
	logger := logging.NewWithWriter("wake-owner-test", reportLogs)
	reportClock := clocktest.New(time.Now())
	keeper := newTestReportKeeper(t, reportClock)
	publishWakeReport(keeper, harness.client, logger, report, key, project)
	shared := requireOneWakeOnEachSubject(t, "the original agent wake", storedWakeCopies(t, harness.client, wakeKindAgent, sessionID),
		wakeRaised{kind: wakeKindAgent, name: sessionID, key: key}, wakeRowProjectSubject)
	requireUnreadableOwnerMetrics(t, met, 0, 0)
	before, policyBefore := logs.Len(), reportLogs.Len()
	reads.Fail(bustest.SequenceRead, "", -1)
	publishWakeReport(keeper, harness.client, logger, report, key, project)
	reportClock.AwaitArmedAt(t, "the unreadable duplicate report's retry", reportClock.Now().Add(reportRetry))
	requireUnreadableOwnerLine(t, logs.String()[before:], bus.LegionWakeTopic, "legion wake", "session_id", sessionID, "listener_session", shared.seq)
	requireUnreadableOwnerMetrics(t, met, 1, 0)
	policy := reportLogs.String()[policyBefore:]
	if warnings := linesIn(policy, reportKeptLine, map[string]any{"level": "WARN", "session": sessionID}); len(warnings) != 1 {
		t.Errorf("the report did not keep its retry policy after the unreadable copy:\n%s", policy)
	}
	reads.Heal()
	reportClock.Advance(reportRetry)
	awaitNothingUnsent(t, keeper)
	published := linesIn(reportLogs.String()[policyBefore:], "legion wake report was already stored", nil)
	if len(published) != 1 || published[0]["attempts"] != float64(2) {
		t.Errorf("the healed report did not finish on its second attempt:\n%s", reportLogs.String()[policyBefore:])
	}
	requireUnreadableOwnerLine(t, logs.String()[before:], bus.LegionWakeTopic, "legion wake", "session_id", sessionID, "listener_session", shared.seq)
	requireUnreadableOwnerMetrics(t, met, 1, 0)
	before = logs.Len()
	reads.Fail(bustest.SequenceRead, "", 1)
	healed := newTestReportKeeper(t, clock.Real())
	publishWakeReport(healed, harness.client, logger, report, key, project)
	reads.Heal()
	publishWakeReport(healed, harness.client, logger, report, key, project)
	requireNoUnreadableOwnerLine(t, logs.String()[before:])
	requireUnreadableOwnerMetrics(t, met, 1, 0)
	again := requireOneWakeOnEachSubject(t, "the recovered agent wake", storedWakeCopies(t, harness.client, wakeKindAgent, sessionID),
		wakeRaised{kind: wakeKindAgent, name: sessionID, key: key}, wakeRowProjectSubject)
	if again.seq != shared.seq {
		t.Errorf("the recovered duplicate report replaced shared sequence %d with %d", shared.seq, again.seq)
	}
}

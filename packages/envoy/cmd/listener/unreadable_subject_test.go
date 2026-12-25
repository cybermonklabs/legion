package main

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+r.role, name+"."+id.New())
	ack, err := harness.client.JS().Publish(r.agent(), marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store a role message of %s on %s: %v", r.role, r.agent(), err)
	}
	r.eventID, r.first = item.EventID, ack.Sequence
	if _, _, err := harness.registry.SetRole("ses_"+name+"_taker", "test-machine", r.role, false); err != nil {
		t.Fatalf("claim %s: %v", r.role, err)
	}
	return r
}

func (r *unreadableTakeover) agent() string { return contracts.LegacyAgentSubject(r.previous) }

func (r *unreadableTakeover) write(t *testing.T, record bus.TakeoverRecord) bus.StoredTakeoverRecord {
	t.Helper()
	record.Role, record.Previous = r.role, r.previous
	record.ClaimedAt = time.Now().Add(-takeoverRecordLife - 10*time.Minute).UnixMilli()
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
	r.reads.Heal()
	if _, err := runTakeoverPasses(testwait.Context(t), r.harness.config, []bus.StoredTakeoverRecord{r.record(t)}); err != nil {
		t.Fatalf("run the record's passes once the leader reads %s again: %v", r.agent(), err)
	}
	if copies := copiesOf(storedEnvelopes(t, r.harness.client, bus.KeptRoleSubject(r.role)), r.eventID); copies != 1 {
		t.Fatalf("role %s's kept lane holds %d copies of message %s once the leader reads %s again; want 1:\n%s", r.role, copies, r.eventID, r.agent(), r.harness.logs.String())
	}
	if !r.record(t).Record.Finished {
		t.Fatalf("the takeover record of %s is unfinished after the pass that copied its last message", r.role)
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

func TestAFloorMissedTakeoverRecordDoesNotFinishOnAFirstMessageItCannotRead(t *testing.T) {
	t.Parallel()
	r := newUnreadableTakeover(t, "unread-since")
	stored := r.write(t, bus.TakeoverRecord{FloorMissed: true})
	r.reads.Fail(bustest.SinceRead, r.agent(), -1)
	r.requireNotFinishedOnTheMiss(t, stored)
}

func TestAHeldHandoverRaisesItsAlertWhenItsMailCheckCannotReadTheReplacedSubject(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	countHandoversPending(&harness.config, harness.metrics)
	const role, previous, successor = "unread-mail-role", "ses_unread_mail_previous", "ses_unread_mail_successor"
	agent := contracts.LegacyAgentSubject(previous)
	ctx := testwait.Context(t)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unread-mail."+id.New())
	if _, err := harness.client.JS().Publish(agent, marshalListenerEnvelope(t, item), natsgo.Context(ctx)); err != nil {
		t.Fatalf("store a role message on %s: %v", agent, err)
	}
	now := time.Now()
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: now.UnixMilli()}
	reads.Fail(bustest.NextRead, agent, -1)
	if err := handoverPending(ctx, harness.config, record, successor, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("hold the handover: %v", err)
	}
	held := handoverPendingRecords(t, harness.logs.String())
	if len(held) != 1 || held[0].MailCheck != mailCheckUnfinished {
		t.Fatalf("the held handover logged %+v; want one line %q with mail_check %q, since the check could not read %s:\n%s", held, heldHandoverLine, mailCheckUnfinished, agent, harness.logs.String())
	}
	if n := handoversPendingOn(t, harness); n != 1 {
		t.Fatalf("the held handover counted %d; want 1", n)
	}
	reads.Heal()
	if err := handoverPending(ctx, harness.config, record, successor, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("hold the handover once the leader reads %s again: %v", agent, err)
	}
	if held := handoverPendingRecords(t, harness.logs.String()); len(held) != 2 || held[1].MailCheck != mailFound {
		t.Fatalf("once the leader reads %s again the held handover logged %+v; want a second line with mail_check %q", agent, held, mailFound)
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
	ctx, cancel := clk.WithTimeout(testwait.Context(t), 2*roleKeepDrainRetryPause)
	t.Cleanup(cancel)
	ended := startDrain(ctx, cfg, d.role, time.Now)
	if end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended); !end.paused {
		t.Fatalf("the drain of role %s ended (%v) without forwarding the copy at %d its lane read missed; want it to wait %s and read the lane again:\n%s",
			d.role, end.err, d.kept, roleKeepDrainRetryPause, d.harness.logs.String())
	}
	d.reads.Heal()
	clk.Advance(roleKeepDrainRetryPause)
	if forwarded := testwait.Receive(t, "the copy's forward to the role's holder", d.forwards); forwarded != d.item.EventID {
		t.Fatalf("the drain forwarded event %s, want %s", forwarded, d.item.EventID)
	}
	if err := testwait.Receive(t, "the drain's end", ended); err != nil {
		t.Fatalf("the drain ended with %v once the leader read the lane again", err)
	}
}

func TestAKeptRoleDrainDoesNotEndDrainedOnACopyItCannotRead(t *testing.T) {
	t.Parallel()
	d := newUnreadableDrain(t, "unread-copy")
	d.reads.Fail(bustest.NextRead, bus.KeptRoleSubject(d.role), -1)
	d.requireForwardedOnceReadable(t)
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
	walked := []walkedKeptCopy{{seq: d.kept, stored: time.Now(), window: roleKeepWindow}}
	laneHasCopiesLeft(testwait.Context(t), d.cfg, lane, walked, &hold)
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
	reads.Fail(bustest.NextRead, lane.subject(), -1)
	wakes, err := keptLaneWakesItsRole(testwait.Context(t), harness.client, lane, kept.sequence, time.Now(), roleKeepScanMax)
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the wake scan of a lane whose copy the leader cannot read = %t, %v; want bus.ErrUnreadableSubject", wakes, err)
	}
	reads.Heal()
	if wakes, err := keptLaneWakesItsRole(testwait.Context(t), harness.client, lane, kept.sequence, time.Now(), roleKeepScanMax); err != nil || !wakes {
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
	reads.Fail(bustest.LastRead, bus.KeptRoleSubject(">"), -1)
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
		name string
		mark bool
		fail bool
	}{
		{name: "an unreadable takeover record", fail: true},
		{name: "a readable takeover record"},
		{name: "an unreadable walk mark", mark: true, fail: true},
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
				kept, err := keepRoleMessage(harness.config, blockedRole,
					listenerTestEnvelope(contracts.RoleTopicPrefix+blockedRole, "sweep-mark."+id.New()), bus.Keep{})
				if err != nil {
					t.Fatalf("store the walk mark's kept copy: %v", err)
				}
				stored, err := js.GetMsg(bus.Stream, kept.sequence)
				if err != nil {
					t.Fatalf("read the walk mark beside the fault: %v", err)
				}
				sweep.stream, err = harness.client.StreamID(ctx)
				if err != nil {
					t.Fatalf("read the walk mark's stream identity: %v", err)
				}
				sweep.from = stored.Sequence + 1
				sweep.mark = walkedKeptCopy{seq: stored.Sequence, stored: stored.Time, window: keptCopyWindow(bus.StoredMessage{Time: stored.Time})}
				kind, subject = bustest.NextRead, bus.KeptTopicPrefix+">"
			}
			from, mark, stream := sweep.from, sweep.mark, sweep.stream
			if row.fail {
				reads.Fail(kind, subject, -1)
			}
			for pass := 1; pass <= 2; pass++ {
				before := len(reads.Reads())
				sweepAgain(t, harness.config, sweep)
				witnessed := false
				for _, read := range reads.Reads()[before:] {
					if read.Kind == kind && read.Subject == subject && read.Unread == row.fail && (!row.mark || read.Seq == mark.seq) {
						witnessed = true
					}
				}
				if pass == 1 || row.fail || !row.mark {
					if !witnessed {
						t.Errorf("sweep %d sent no matching read of its %s (%s), faulted %t", pass, kind, subject, row.fail)
					}
				}
				requirePending(1 + pass)
				if row.fail && row.mark && (sweep.from != from || sweep.mark != mark || sweep.stream != stream) {
					t.Errorf("the unreadable walk mark moved: from %d, mark %+v, stream %q; want %d, %+v, %q",
						sweep.from, sweep.mark, sweep.stream, from, mark, stream)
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
		if err := publisher.Conn.FlushWithContext(testwait.Context(t)); err != nil {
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
	reads.Fail(bustest.NextRead, agent, -1)
	before := len(reads.Reads())
	requireHeld(publishFrame(stored.Sequence))
	var faulted int
	for _, read := range reads.Reads()[before:] {
		if read.Kind == bustest.NextRead && read.Subject == agent && read.Seq == stored.Sequence && read.Unread {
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
			"read=next", "from_sequence=" + strconv.FormatUint(stored.Sequence, 10), "writer=listener_session"} {
			if !strings.Contains(lines[0], field) {
				t.Errorf("the production socket ERROR lacks %s: %s", field, lines[0])
			}
		}
	}
	reads.Heal()
	reads.Fail(bustest.NextRead, agent, 1)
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

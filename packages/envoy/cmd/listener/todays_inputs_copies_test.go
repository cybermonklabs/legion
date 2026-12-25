package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const todaysPrevious = "ses_corpus_previous"

var todaysLive = session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}

type todaysCopyRig struct {
	harness listenerDeliveryHarness
	writer  *bus.Client
	url     string
}

func newTodaysCopyRig(t *testing.T) todaysCopyRig {
	t.Helper()
	url := testnats.URL(t)
	return todaysCopyRig{
		harness: newListenerDeliveryHarnessOn(t, todaysClient(t, url, bus.WithMaxPayloadCap(todaysCap))),
		writer:  todaysClient(t, url),
		url:     url,
	}
}

const todaysDeliveryBound = 10 * time.Second

func todaysBound(t *testing.T) time.Duration {
	return testwait.Bounded(t, todaysDeliveryBound, testwait.Margin())
}

func todaysClient(t *testing.T, url string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, append(heldClient(t, bus.WithReplicas(1)), options...)...)
	if err != nil {
		t.Fatalf("connect to %s: %v", url, err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(func() {
		closed := make(chan struct{})
		go func() {
			client.Close()
			close(closed)
		}()
		if _, ok := testwait.Within(closed, todaysBound(t)); !ok {
			t.Errorf("the NATS client did not close within %s", todaysDeliveryBound)
		}
	})
	return client
}

func todaysReached(t *testing.T, in *todaysInput, subscriber string, reached func() bool) bool {
	t.Helper()
	began := time.Now()
	if !testwait.Holds(todaysBound(t), testwait.Poll, reached) {
		in.add("no copy reached %s within the bound", subscriber)
		return false
	}
	t.Logf("a copy reached %s after %s", subscriber, time.Since(began))
	return true
}

func todaysEnd(t *testing.T) time.Time {
	return time.Now().Add(todaysBound(t))
}

func todaysReceived[T any](t *testing.T, in *todaysInput, ch <-chan T, subscriber string, end time.Time) (T, bool) {
	t.Helper()
	began := time.Now()
	value, ok := testwait.Within(ch, time.Until(end))
	if !ok {
		in.add("no copy reached %s within the bound", subscriber)
		return value, false
	}
	t.Logf("a copy reached %s after %s", subscriber, time.Since(began))
	return value, true
}

func todaysFrame(t *testing.T, in *todaysInput, standIn *sessionStandIn, subscriber string, end time.Time) (relayedFrame, bool) {
	t.Helper()
	return todaysReceived(t, in, standIn.frames, subscriber, end)
}

func todaysPass(t *testing.T, cfg listenerDeliveryHandlerConfig, stored bus.StoredTakeoverRecord) (takeoverPassResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), todaysBound(t))
	defer cancel()
	return runTakeoverPass(ctx, cfg, stored)
}

func (rig todaysCopyRig) nextSeq(t *testing.T) uint64 {
	t.Helper()
	info, err := rig.writer.JS().StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read the stream before the input: %v", err)
	}
	return info.State.LastSeq + 1
}

func (rig todaysCopyRig) store(t *testing.T, subject string, item contracts.Envelope, msgID string, keep bus.Keep) uint64 {
	t.Helper()
	ack, err := rig.writer.PublishStoredAckKeptFor(testwait.Context(t), subject, item, msgID, keep)
	if err != nil {
		t.Fatalf("store %s on %s: %v", item.PayloadSummary, subject, err)
	}
	return ack.Sequence
}

func (rig todaysCopyRig) record(t *testing.T, in *todaysInput) {
	t.Helper()
	in.stream(t, rig.harness.client, 1)
	in.errorLines(rig.harness.logs.String())
	in.counters(t, rig.harness.metrics, []string{"test_"}, "reason", "kind")
}

func todaysErr(in *todaysInput, err error) string {
	if err == nil {
		return "no error"
	}
	return "error " + strconv.Quote(in.text(err.Error()))
}

func todaysAt(next, input, after uint64) string {
	switch {
	case next == 0:
		return "0"
	case next < input:
		return "before the input"
	case next == input:
		return "at the input"
	case next < after:
		return "between the input and the next copy"
	case next == after:
		return "at the next copy"
	}
	return fmt.Sprintf("the next copy + %d", next-after)
}

func runTodaysCopyRow(t *testing.T, row string, kinds []string, sizes []todaysSize, extra []string, run func(t *testing.T, in *todaysInput, kind string, size todaysSize)) {
	t.Helper()
	tr := newTodaysTranscript(row)
	t.Run("inputs", func(t *testing.T) {
		at := 0
		for _, kind := range kinds {
			for _, size := range sizes {
				in := tr.input(at, fmt.Sprintf("a copy of a %s sender at %s", kind, size.name))
				at++
				t.Run(kind+" at "+size.name, func(t *testing.T) {
					t.Parallel()
					run(t, in, kind, size)
				})
			}
		}
		for _, name := range extra {
			in := tr.input(at, name)
			at++
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				run(t, in, name, todaysSize{})
			})
		}
	})
	tr.check(t)
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsTakeoverPass(t *testing.T) {
	runTodaysCopyRow(t, "6", todaysKinds, todaysSizes, nil, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		todaysTakenRoleCopy(t, in, kind, size, false)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsHandover(t *testing.T) {
	const project = "a hand-over with the replaced session's floor known, of a three-token message and then a direct and a role-marked message on a project agent subject"
	const private = "a direct copy on a private project's agent subject, to a successor whose token lacks the project"
	kinds := append([]string{}, todaysKinds...)
	for _, kind := range todaysKinds {
		kinds = append(kinds, "direct "+kind)
	}
	runTodaysCopyRow(t, "7", kinds, todaysSizes, []string{project, private}, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		switch direct, ok := strings.CutPrefix(kind, "direct "); {
		case kind == project:
			todaysKnownFloorHandover(t, in)
		case kind == private:
			todaysPrivateHandover(t, in, "corpus-handed")
		case ok:
			todaysHandedDirectCopy(t, in, direct, size)
		default:
			todaysTakenRoleCopy(t, in, kind, size, true)
		}
	})
}

func todaysTakenRoleCopy(t *testing.T, in *todaysInput, kind string, size todaysSize, handover bool) {
	t.Helper()
	const role = "corpus-taken"
	rig := newTodaysCopyRig(t)
	ctx := testwait.Context(t)
	cfg := rig.harness.config
	if handover {
		cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
		registerScoped(t, cfg.known, "person:ada@example.com", nil, todaysPrevious, todaysHolder)
	}
	if _, _, err := rig.harness.registry.SetRole(todaysHolder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s for its new holder: %v", role, err)
	}
	agent := contracts.LegacyAgentSubject(todaysPrevious)
	forwardOf := func(item contracts.Envelope) (contracts.Envelope, string) {
		forward := roleForward{item: item, sessionID: todaysPrevious, holderEpoch: 1}
		return forward.forwarded(), forward.msgID(agent)
	}
	seq := rig.nextSeq(t)
	since := strconv.FormatInt(time.Now().UnixMilli(), 10)
	input := sized(t, in.copyOf(kind, contracts.RoleTopicPrefix+role, "the input"), size.target(todaysCap), func(item contracts.Envelope) int {
		body, msgID := forwardOf(item)
		if !size.path {
			return todaysBytes(todaysHeader(kind, msgID), todaysMarshal(t, body))
		}
		key := strings.TrimPrefix(body.DedupeKey, contracts.RoleForwardDedupePrefix)
		kept := body
		kept.DedupeKey, kept.HolderEpoch = takenFrameDedupeKey(key, seq), nil
		header := todaysHeader(kind, takenFrameMsgID(key, role, seq))
		header.Set(bus.KeptSinceHeader, since)
		return todaysBytes(header, todaysMarshal(t, kept))
	})
	body, msgID := forwardOf(input)
	if stored := rig.store(t, agent, body, msgID, todaysKeep(kind)); stored != seq {
		t.Fatalf("the input landed at %d, want %d", stored, seq)
	}
	nextBody, nextID := forwardOf(in.copyOf(kind, contracts.RoleTopicPrefix+role, "the next copy"))
	after := rig.store(t, agent, nextBody, nextID, todaysKeep(kind))
	record := bus.TakeoverRecord{Role: role, Previous: todaysPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if handover {
		if err := rig.harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, todaysPrevious, todaysHolder), record); err != nil {
			t.Fatalf("write the handover record: %v", err)
		}
	} else if err := rig.harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, todaysPrevious, in.id("attempt")), record); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}
	todaysPasses(t, in, rig, cfg, role, seq, after)
	rig.record(t, in)
}

func todaysPasses(t *testing.T, in *todaysInput, rig todaysCopyRig, cfg listenerDeliveryHandlerConfig, role string, input, after uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	records, err := rig.harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record of %s: %v, %v", role, records, err)
	}
	stored := records[0]
	for pass := 1; pass <= 2; pass++ {
		result, err := todaysPass(t, cfg, stored)
		in.add("pass %d: %s, next %s, finished %t", pass, todaysErr(in, err), todaysAt(result.record.Record.Next, input, after), result.record.Record.Finished)
		stored = result.record
	}
	awaitKeptHandoversIdle(t, &cfg, role)
}

func todaysHandedDirectCopy(t *testing.T, in *todaysInput, kind string, size todaysSize) {
	t.Helper()
	const role = "corpus-handed"
	rig := newTodaysCopyRig(t)
	ctx := testwait.Context(t)
	cfg := rig.harness.config
	cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, todaysPrevious, todaysHolder)
	if _, _, err := rig.harness.registry.SetRole(todaysHolder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s for the successor: %v", role, err)
	}
	agent := contracts.LegacyAgentSubject(todaysPrevious)
	seq := rig.nextSeq(t)
	input := in.copyOf(kind, agent, "the input")
	if size.name != "a small copy" {
		input = sized(t, input, size.target(todaysCap), func(item contracts.Envelope) int {
			if !size.path {
				return todaysBytes(natsgo.Header{}, todaysMarshal(t, item))
			}
			handed := item
			handed.Topic = contracts.LegacyAgentSubject(todaysHolder)
			handed.DedupeKey = takenFrameDedupeKey(item.DedupeKey, seq)
			return todaysBytes(natsgo.Header{natsgo.MsgIdHdr: {handedOverMsgID(todaysHolder, item.EventID)}}, todaysMarshal(t, handed))
		})
	}
	if stored := rig.store(t, agent, input, "", bus.Keep{}); stored != seq {
		t.Fatalf("the input landed at %d, want %d", stored, seq)
	}
	after := rig.store(t, agent, in.copyOf(kind, agent, "the next copy"), "", bus.Keep{})
	record := bus.TakeoverRecord{Role: role, Previous: todaysPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if err := rig.harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, todaysPrevious, todaysHolder), record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	todaysPasses(t, in, rig, cfg, role, seq, after)
	rig.record(t, in)
}

func todaysKnownFloorHandover(t *testing.T, in *todaysInput) {
	t.Helper()
	const role = "corpus-handed"
	consumers := newSessionConsumerRig(t)
	consumers.subscribe(t, consumerRegistration(todaysPrevious, "epoch-1"))
	if err := consumers.harness.sessions.Delete(testwait.Context(t), todaysPrevious); err != nil {
		t.Fatalf("delete %s's registration: %v", todaysPrevious, err)
	}
	rig := todaysCopyRig{harness: consumers.harness, writer: consumers.harness.client}
	cfg := rig.harness.config
	cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, todaysPrevious, todaysHolder)
	if _, _, err := rig.harness.registry.SetRole(todaysHolder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s for the successor: %v", role, err)
	}
	agent, project := contracts.LegacyAgentSubject(todaysPrevious), contracts.AgentSubject("ACME", todaysPrevious)
	rig.store(t, agent, in.copyOf("session", agent, "the three-token message"), "", bus.Keep{})
	seq := rig.store(t, project, in.copyOf("session", project, "the input"), "", bus.Keep{})
	roleCopy := roleForward{item: in.copyOf("session", contracts.RoleTopicPrefix+role, "the role copy on the project form"), sessionID: todaysPrevious, holderEpoch: 1}
	rig.store(t, project, roleCopy.forwarded(), roleCopy.msgID(project), bus.Keep{})
	after := rig.store(t, agent, in.copyOf("session", agent, "the next copy"), "", bus.Keep{})
	record := bus.TakeoverRecord{Role: role, Previous: todaysPrevious, ClaimedAt: cfg.now().UnixMilli()}
	if err := rig.harness.client.WriteHandoverRecord(testwait.Context(t), bus.HandoverSubject(role, todaysPrevious, todaysHolder), record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	todaysPasses(t, in, rig, cfg, role, seq, after)
	rig.record(t, in)
}

func todaysPrivateHandover(t *testing.T, in *todaysInput, role string) {
	t.Helper()
	const project, principal = "PRIV", "named:INFRA:fleet@example.com"
	rig := newPrivateRig(t)
	rig.makePrivate(t, project)
	registerScoped(t, rig.deps.known, principal, []string{project}, todaysPrevious)
	registerScoped(t, rig.deps.known, principal, []string{"INFRA"}, todaysHolder)
	standIn := startSessionStandIn(t, rig.url, todaysHolder, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(todaysHolder, "INFRA"), todaysHolder), http.StatusOK, "the successor's registration")
	(&outcomeRig{relayRig: rig.relayRig}).awaitStarted(t, todaysHolder)
	cfg := rig.harness.config
	cfg.known = rig.deps.known
	if _, _, err := rig.harness.registry.SetRole(todaysHolder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s for the successor: %v", role, err)
	}
	copies := todaysCopyRig{harness: rig.harness, writer: rig.harness.client, url: rig.url}
	subject := contracts.AgentSubject(project, todaysPrevious)
	copies.store(t, subject, in.copyOf("session", subject, "the input"), "", bus.Keep{})
	copies.store(t, subject, in.copyOf("session", subject, "the next copy"), "", bus.Keep{})
	record := bus.TakeoverRecord{Role: role, Previous: todaysPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if err := rig.harness.client.WriteHandoverRecord(testwait.Context(t), bus.HandoverSubject(role, todaysPrevious, todaysHolder), record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	records, err := rig.harness.client.TakeoverRecords(testwait.Context(t), role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record of %s: %v, %v", role, records, err)
	}
	stored := records[0]
	for range 2 {
		result, err := todaysPass(t, cfg, stored)
		if err != nil {
			in.add("the handover pass: %s", todaysErr(in, err))
			return
		}
		stored = result.record
	}
	awaitKeptHandoversIdle(t, &cfg, role)
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(todaysHolder))
	in.label(marker.EventID, "the marker")
	end := todaysEnd(t)
	for {
		frame, ok := todaysFrame(t, in, standIn, todaysHolder, end)
		if !ok {
			return
		}
		in.add("relayed to the successor: %s on %s", in.ref(frame.item.EventID), frame.msg.Subject)
		if frame.item.EventID == marker.EventID {
			return
		}
	}
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsLiveHolderForward(t *testing.T) {
	runTodaysCopyRow(t, "8", todaysKinds, todaysSizes, nil, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		const role = "corpus-forward"
		rig := newTodaysCopyRig(t)
		claimRoleWith(t, rig.harness, todaysPrevious, role, todaysLive)
		claimRoleWith(t, rig.harness, todaysHolder, role, todaysLive)
		_, epoch, err := readRoleClaimHolder(testwait.Context(t), rig.harness.config, role)
		if err != nil {
			t.Fatalf("read %s's claim: %v", role, err)
		}
		topic, agent := contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(todaysHolder)
		input := sized(t, in.copyOf(kind, topic, "the input"), size.target(todaysCap), func(item contracts.Envelope) int {
			if !size.path {
				return len(todaysMarshal(t, item))
			}
			forward := roleForward{item: item, sessionID: todaysHolder, holderEpoch: epoch}
			return todaysBytes(natsgo.Header{natsgo.MsgIdHdr: {forward.msgID(agent)}}, todaysMarshal(t, forward.forwarded()))
		})
		next := in.copyOf(kind, topic, "the next copy")
		rig.publishOnLane(t, rig.harness.coreHandler, topic, input, next)
		if todaysReached(t, in, todaysHolder, func() bool { return todaysHolds(sentTo(t, rig.harness.client, todaysHolder), next.EventID) }) {
			rig.harness.config.roleForwards.settled(t)
		}
		rig.record(t, in)
	})
}

func todaysHolds(items []contracts.Envelope, eventID string) bool {
	for _, item := range items {
		if item.EventID == eventID {
			return true
		}
	}
	return false
}

func (rig todaysCopyRig) publishOnLane(t *testing.T, handler natsgo.MsgHandler, topic string, items ...contracts.Envelope) {
	t.Helper()
	subscription, err := rig.harness.client.Conn.Subscribe(topic, handler)
	if err != nil {
		t.Fatalf("subscribe the listener's role lane handler on %s: %v", topic, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := rig.harness.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the role lane subscription: %v", err)
	}
	publisher := testnats.Connect(t, rig.url)
	for _, item := range items {
		if err := publisher.Publish(topic, todaysMarshal(t, item)); err != nil {
			t.Fatalf("publish %s on %s: %v", item.PayloadSummary, topic, err)
		}
	}
	if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the role lane publishes: %v", err)
	}
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsRoleLaneKeep(t *testing.T) {
	runTodaysCopyRow(t, "9", todaysKinds, todaysSizes, nil, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		const role = "corpus-keep"
		rig := newTodaysCopyRig(t)
		topic := contracts.RoleTopicPrefix + role
		input := sized(t, in.copyOf(kind, topic, "the input"), size.target(todaysCap), func(item contracts.Envelope) int {
			if !size.path {
				return len(todaysMarshal(t, item))
			}
			return todaysBytes(natsgo.Header{natsgo.MsgIdHdr: {bus.KeptMsgID(bus.MsgIDKey(item).String(), role)}}, todaysMarshal(t, item))
		})
		next := in.copyOf(kind, topic, "the next copy")
		rig.publishOnLane(t, rig.harness.coreHandler, topic, input, next)
		kept := func() bool {
			for _, message := range storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)) {
				if message.item.EventID == next.EventID {
					return true
				}
			}
			return false
		}
		if todaysReached(t, in, bus.KeptRoleSubject(role), kept) {
			awaitKeptHandoversIdle(t, &rig.harness.config, role)
		}
		rig.record(t, in)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsKeptDrain(t *testing.T) {
	runTodaysCopyRow(t, "14", todaysKinds, todaysSizes, nil, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		const role = "corpus-drain"
		rig := newTodaysCopyRig(t)
		ctx := testwait.Context(t)
		claimRoleWith(t, rig.harness, todaysHolder, role, todaysLive)
		_, epoch, err := readRoleClaimHolder(ctx, rig.harness.config, role)
		if err != nil {
			t.Fatalf("read %s's claim: %v", role, err)
		}
		lane, agent := bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(todaysHolder)
		seq := rig.nextSeq(t)
		keep := todaysKeep(kind)
		at := time.Now()
		input := sized(t, in.copyOf(kind, contracts.RoleTopicPrefix+role, "the input"), size.target(todaysCap), func(item contracts.Envelope) int {
			if !size.path {
				return todaysBytes(todaysHeader(kind, bus.KeptMsgID(bus.MsgIDKey(item).String(), role)), todaysMarshal(t, item))
			}
			handed := roleForward{item: item, sessionID: todaysHolder, holderEpoch: epoch}
			forward := handed.forwarded()
			keptAt := at.UnixMilli()
			forward.KeptAt = &keptAt
			msgID := handed.msgID(agent)
			header := todaysHeader(kind, msgID)
			header.Set(bus.KeptSinceHeader, strconv.FormatInt(keptAt, 10))
			if receipt := keptCopyReceipt(role, msgID, bus.StoredMessage{Sequence: seq, Subject: lane, Time: at, Keep: keep}, item); receipt.ID != "" {
				header.Set(bus.KeptReceiptIDHeader, receipt.ID)
				header.Set(bus.KeptReceiptKeyHeader, receipt.Key)
				header.Set(bus.KeptReceiptRoleHeader, receipt.Role)
			}
			return todaysBytes(header, todaysMarshal(t, forward))
		})
		if stored := rig.store(t, lane, input, bus.KeptMsgID(bus.MsgIDKey(input).String(), role), keep); stored != seq {
			t.Fatalf("the input landed at %d, want %d", stored, seq)
		}
		next := in.copyOf(kind, contracts.RoleTopicPrefix+role, "the next copy")
		rig.store(t, lane, next, bus.KeptMsgID(bus.MsgIDKey(next).String(), role), keep)
		todaysWalks(t, in, rig, role)
		rig.record(t, in)
	})
}

func todaysWalks(t *testing.T, in *todaysInput, rig todaysCopyRig, role string) {
	t.Helper()
	ctx := testwait.Context(t)
	release, held := rig.harness.config.roleKeepDrains.hold(ctx, role)
	if !held {
		t.Fatalf("take role %s's drain guard", role)
	}
	t.Cleanup(func() {
		rig.harness.config.roleKeepDrains.end()
		release()
	})
	for walk := 1; walk <= 2; walk++ {
		head, err := readKeptLaneHead(ctx, rig.harness.client, keptLane{role: role})
		if err != nil {
			t.Fatalf("read %s's kept lane: %v", role, err)
		}
		result, err := walkKeptRole(ctx, rig.harness.config, keptLane{role: role}, todaysHolder, todaysLive, head, time.Now, reportsInline)
		in.add("walk %d: %s, end %d, forwarded %d, ended %d", walk, todaysErr(in, err), result.end, result.forwarded, result.ended)
	}
}

var errTodaysHeld = errors.New("the forward ahead was held and not stored")

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsStaleForwardRefresh(t *testing.T) {
	runTodaysCopyRow(t, "10", todaysKinds, todaysSizes, nil, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		const role, former = "corpus-refresh", "ses_corpus_former"
		rig := newTodaysCopyRig(t)
		claimRoleWith(t, rig.harness, former, role, todaysLive)
		_, epoch, err := readRoleClaimHolder(testwait.Context(t), rig.harness.config, role)
		if err != nil {
			t.Fatalf("read %s's claim: %v", role, err)
		}
		topic := contracts.RoleTopicPrefix + role
		input := sized(t, in.copyOf(kind, topic, "the input"), size.target(todaysCap), func(item contracts.Envelope) int {
			if !size.path {
				return len(todaysMarshal(t, item))
			}
			forward := roleForward{item: item, sessionID: todaysHolder, holderEpoch: epoch}
			return todaysBytes(natsgo.Header{natsgo.MsgIdHdr: {forward.msgID(contracts.LegacyAgentSubject(todaysHolder))}}, todaysMarshal(t, forward.forwarded()))
		})
		ahead := in.copyOf(kind, topic, "the forward ahead")
		var offset atomic.Int64
		cfg := rig.harness.config
		cfg.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		held, release := make(chan struct{}, 1), make(chan struct{})
		bound := todaysBound(t)
		forward := cfg.forwardRole
		cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
			if item.EventID == ahead.EventID {
				held <- struct{}{}
				testwait.Within(release, bound)
				return nil, errTodaysHeld
			}
			return forward(ctx, subject, item, msgID, timeout, keep)
		}
		cfg = wireTestRoleForwarder(t, cfg)
		rig.publishOnLane(t, coreNATSDeliveryHandler(cfg), topic, ahead, input)
		if _, ok := todaysReceived(t, in, held, "the role forwarder", todaysEnd(t)); !ok {
			close(release)
			return
		}
		if !todaysReached(t, in, "the role's forward queue", func() bool { return cfg.roleForwards.outstanding() == 2 }) {
			close(release)
			return
		}
		claimRoleWith(t, rig.harness, todaysHolder, role, todaysLive)
		offset.Store(int64(time.Hour))
		close(release)
		cfg.roleForwards.settled(t)
		awaitKeptHandoversIdle(t, &cfg, role)
		rig.record(t, in)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsLateFrameWithdrawal(t *testing.T) {
	const route = "a publish whose forward was stored late and withdrawn"
	runTodaysCopyRow(t, "13", todaysKinds, todaysSizes, []string{route}, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		if kind == route {
			todaysWithdrawnPublish(t, in)
			return
		}
		todaysLateFrame(t, in, kind, size, false)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsForwardPastLateFrame(t *testing.T) {
	runTodaysCopyRow(t, "15", todaysKinds, todaysSizes, nil, func(t *testing.T, in *todaysInput, kind string, size todaysSize) {
		todaysLateFrame(t, in, kind, size, true)
	})
}

func todaysLateFrame(t *testing.T, in *todaysInput, kind string, size todaysSize, withdrawn bool) {
	t.Helper()
	const role = "corpus-late"
	rig := newTodaysCopyRig(t)
	claimRoleWith(t, rig.harness, todaysHolder, role, todaysLive)
	_, epoch, err := readRoleClaimHolder(testwait.Context(t), rig.harness.config, role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	topic, lane, agent := contracts.RoleTopicPrefix+role, bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(todaysHolder)
	handed := func(item contracts.Envelope) roleForward {
		return roleForward{item: item, sessionID: todaysHolder, holderEpoch: epoch}
	}
	late := func(item contracts.Envelope) contracts.Envelope {
		frame := handed(item).forwarded()
		frame.IssuedAt -= (2 * time.Hour).Milliseconds()
		return frame
	}
	seq := rig.nextSeq(t)
	since := strconv.FormatInt(time.Now().UnixMilli(), 10)
	input := sized(t, in.copyOf(kind, topic, "the input"), size.target(todaysCap), func(item contracts.Envelope) int {
		frame, msgID := late(item), handed(item).msgID(agent)
		switch {
		case !size.path:
			return todaysBytes(todaysHeader(kind, msgID), todaysMarshal(t, frame))
		case withdrawn:
			return todaysBytes(todaysHeader(kind, withdrawnForwardMsgID(msgID, seq)), todaysMarshal(t, frame))
		}
		key := strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
		kept := frame
		kept.DedupeKey, kept.HolderEpoch = takenFrameDedupeKey(key, seq), nil
		header := todaysHeader(kind, takenFrameMsgID(key, role, seq))
		header.Set(bus.KeptSinceHeader, since)
		return todaysBytes(header, todaysMarshal(t, kept))
	})
	frame := late(input)
	if stored := rig.store(t, agent, frame, handed(input).msgID(agent), todaysKeep(kind)); stored != seq {
		t.Fatalf("the late frame landed at %d, want %d", stored, seq)
	}
	if withdrawn {
		key := strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
		rig.store(t, lane, withdrawnFrame(frame, key, seq), takenFrameMsgID(key, role, seq), bus.Keep{})
	}
	current := input
	current.Payload = ""
	rig.store(t, lane, current, bus.KeptMsgID(bus.MsgIDKey(current).String(), role), todaysKeep(kind))
	next := in.copyOf(kind, topic, "the next copy")
	rig.store(t, lane, next, bus.KeptMsgID(bus.MsgIDKey(next).String(), role), todaysKeep(kind))
	todaysWalks(t, in, rig, role)
	rig.record(t, in)
}

func todaysWithdrawnPublish(t *testing.T, in *todaysInput) {
	t.Helper()
	rig, _ := newLateForwardRig(t)
	const a, b, role = "ses_corpus_late_a", "ses_corpus_late_b", "corpus-withdrawn"
	const message = "a publish whose late forward was withdrawn"
	withdrawal := withdrawLateForwardTo(t, rig, a, b, role, message)
	in.label(withdrawal.eventID, "the publish")
	in.add("the held publish's forward to %s was stored late and withdrawn; %s heard it as %s", a, b, in.ref(withdrawal.heard.item.EventID))
	rig.idle(rig.cfg(), role)
	in.stream(t, rig.harness.client, 1)
	in.errorLines(rig.harness.logs.String())
	in.counters(t, rig.harness.metrics, []string{"test_"}, "reason", "kind")
}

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

const transcriptPrevious = "ses_corpus_previous"

var transcriptLive = session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}

type transcriptCopyRig struct {
	harness listenerDeliveryHarness
	writer  *bus.Client
	url     string
}

func newTranscriptCopyRig(t *testing.T) transcriptCopyRig {
	t.Helper()
	url := testnats.URL(t)
	return transcriptCopyRig{
		harness: newListenerDeliveryHarnessOn(t, transcriptClient(t, url, bus.WithMaxPayloadCap(transcriptCap))),
		writer:  transcriptClient(t, url),
		url:     url,
	}
}

const transcriptDeliveryBound = 10 * time.Second

func transcriptBound(t *testing.T) time.Duration {
	return testwait.Bounded(t, transcriptDeliveryBound, testwait.Margin())
}

func transcriptClient(t *testing.T, url string, options ...bus.ConnectOption) *bus.Client {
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
		if _, ok := testwait.Within(closed, transcriptBound(t)); !ok {
			t.Errorf("the NATS client did not close within %s", transcriptDeliveryBound)
		}
	})
	return client
}

func transcriptReached(t *testing.T, in *transcriptInput, subscriber string, reached func() bool) bool {
	t.Helper()
	began := time.Now()
	if !testwait.Holds(transcriptBound(t), testwait.Poll, reached) {
		t.Errorf("input %s: no copy reached %s within the bound", in.name, subscriber)
		return false
	}
	t.Logf("a copy reached %s after %s", subscriber, time.Since(began))
	return true
}

func transcriptEnd(t *testing.T) time.Time {
	return time.Now().Add(transcriptBound(t))
}

func transcriptReceived[T any](t *testing.T, in *transcriptInput, ch <-chan T, subscriber string, end time.Time) (T, bool) {
	t.Helper()
	began := time.Now()
	value, ok := testwait.Within(ch, time.Until(end))
	if !ok {
		t.Errorf("input %s: no copy reached %s within the bound", in.name, subscriber)
		return value, false
	}
	t.Logf("a copy reached %s after %s", subscriber, time.Since(began))
	return value, true
}

func transcriptFrame(t *testing.T, in *transcriptInput, standIn *sessionStandIn, subscriber string, end time.Time) (relayedFrame, bool) {
	t.Helper()
	return transcriptReceived(t, in, standIn.frames, subscriber, end)
}

func transcriptPass(t *testing.T, cfg listenerDeliveryHandlerConfig, stored bus.StoredTakeoverRecord) (takeoverPassResult, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), transcriptBound(t))
	defer cancel()
	return runTakeoverPass(ctx, cfg, stored)
}

func (rig transcriptCopyRig) nextSeq(t *testing.T) uint64 {
	t.Helper()
	info, err := rig.writer.JS().StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read the stream before the input: %v", err)
	}
	return info.State.LastSeq + 1
}

func (rig transcriptCopyRig) store(t *testing.T, subject string, item contracts.Envelope, msgID string, keep bus.Keep) uint64 {
	t.Helper()
	ack, err := rig.writer.PublishStoredAckKeptFor(testwait.Context(t), subject, item, msgID, keep)
	if err != nil {
		t.Fatalf("store %s on %s: %v", item.PayloadSummary, subject, err)
	}
	return ack.Sequence
}

func (rig transcriptCopyRig) record(t *testing.T, in *transcriptInput) {
	t.Helper()
	in.stream(t, rig.harness.client, 1)
	in.errorLines(rig.harness.logs.String())
	in.counters(t, rig.harness.metrics, []string{"test_"}, "reason", "kind")
}

func transcriptErr(in *transcriptInput, err error) string {
	if err == nil {
		return "no error"
	}
	return "error " + strconv.Quote(in.text(err.Error()))
}

func transcriptAt(next, input, after uint64) string {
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

func runTranscriptCopyRow(t *testing.T, row string, kinds []string, sizes []transcriptSize, extra []string, run func(t *testing.T, in *transcriptInput, kind string, size transcriptSize)) {
	t.Helper()
	tr := newDeliveryTranscript(row)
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
				run(t, in, name, transcriptSize{})
			})
		}
	})
	tr.check(t)
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptTakeoverPass(t *testing.T) {
	runTranscriptCopyRow(t, "6", transcriptKinds, transcriptSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		transcriptTakenRoleCopy(t, in, kind, size, false)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptHandover(t *testing.T) {
	const project = "a hand-over with the replaced session's floor known, of a three-token message and then a direct and a role-marked message on a project agent subject"
	const private = "a direct copy on a private project's agent subject, to a successor whose token lacks the project"
	kinds := append([]string{}, transcriptKinds...)
	for _, kind := range transcriptKinds {
		kinds = append(kinds, "direct "+kind)
	}
	runTranscriptCopyRow(t, "7", kinds, transcriptSizes, []string{project, private}, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		switch direct, ok := strings.CutPrefix(kind, "direct "); {
		case kind == project:
			transcriptKnownFloorHandover(t, in)
		case kind == private:
			transcriptPrivateHandover(t, in, "corpus-handed")
		case ok:
			transcriptHandedDirectCopy(t, in, direct, size)
		default:
			transcriptTakenRoleCopy(t, in, kind, size, true)
		}
	})
}

func transcriptTakenRoleCopy(t *testing.T, in *transcriptInput, kind string, size transcriptSize, handover bool) {
	t.Helper()
	const role = "corpus-taken"
	rig := newTranscriptCopyRig(t)
	ctx := testwait.Context(t)
	cfg := rig.harness.config
	if handover {
		cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
		registerScoped(t, cfg.known, "person:ada@example.com", nil, transcriptPrevious, transcriptHolder)
		nameInEntry(t, cfg.sessions, cfg.machineID, transcriptHolder, "person:ada@example.com")
	}
	if _, _, err := rig.harness.registry.SetRole(transcriptHolder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s for its new holder: %v", role, err)
	}
	agent := contracts.LegacyAgentSubject(transcriptPrevious)
	forwardOf := func(item contracts.Envelope) (contracts.Envelope, string) {
		forward := roleForward{item: item, sessionID: transcriptPrevious, holderEpoch: 1}
		return forward.forwarded(), forward.msgID(agent)
	}
	seq := rig.nextSeq(t)
	since := strconv.FormatInt(time.Now().UnixMilli(), 10)
	input := sized(t, in.copyOf(kind, contracts.RoleTopicPrefix+role, "the input"), size.target(transcriptCap), func(item contracts.Envelope) int {
		body, msgID := forwardOf(item)
		if !size.path {
			return storedBytes(transcriptHeader(kind, msgID), transcriptMarshal(t, body))
		}
		key := strings.TrimPrefix(body.DedupeKey, contracts.RoleForwardDedupePrefix)
		kept := body
		kept.DedupeKey, kept.HolderEpoch = takenFrameDedupeKey(key, kept.Source, seq), nil
		header := transcriptHeader(kind, takenFrameMsgID(key, role, seq))
		header.Set(bus.KeptSinceHeader, since)
		return storedBytes(header, transcriptMarshal(t, kept))
	})
	body, msgID := forwardOf(input)
	if stored := rig.store(t, agent, body, msgID, transcriptKeep(kind)); stored != seq {
		t.Fatalf("the input landed at %d, want %d", stored, seq)
	}
	nextBody, nextID := forwardOf(in.copyOf(kind, contracts.RoleTopicPrefix+role, "the next copy"))
	after := rig.store(t, agent, nextBody, nextID, transcriptKeep(kind))
	record := bus.TakeoverRecord{Role: role, Previous: transcriptPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if handover {
		if err := rig.harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, transcriptPrevious, transcriptHolder), record); err != nil {
			t.Fatalf("write the handover record: %v", err)
		}
	} else if err := rig.harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, transcriptPrevious, in.id("attempt")), record); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}
	transcriptPasses(t, in, rig, cfg, role, seq, after)
	rig.record(t, in)
}

func transcriptPasses(t *testing.T, in *transcriptInput, rig transcriptCopyRig, cfg listenerDeliveryHandlerConfig, role string, input, after uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	records, err := rig.harness.client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record of %s: %v, %v", role, records, err)
	}
	stored := records[0]
	for pass := 1; pass <= 2; pass++ {
		result, err := transcriptPass(t, cfg, stored)
		in.add("pass %d: %s, next %s, finished %t", pass, transcriptErr(in, err), transcriptAt(result.record.Record.Next, input, after), result.record.Record.Finished)
		stored = result.record
	}
	awaitKeptHandoversIdle(t, &cfg, role)
}

func transcriptHandedDirectCopy(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
	t.Helper()
	const role = "corpus-handed"
	rig := newTranscriptCopyRig(t)
	ctx := testwait.Context(t)
	cfg := rig.harness.config
	cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, transcriptPrevious, transcriptHolder)
	nameInEntry(t, cfg.sessions, cfg.machineID, transcriptHolder, "person:ada@example.com")
	if _, _, err := rig.harness.registry.SetRole(transcriptHolder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s for the successor: %v", role, err)
	}
	agent := contracts.LegacyAgentSubject(transcriptPrevious)
	seq := rig.nextSeq(t)
	input := in.copyOf(kind, agent, "the input")
	if size.name != "a small copy" {
		input = sized(t, input, size.target(transcriptCap), func(item contracts.Envelope) int {
			if !size.path {
				return storedBytes(natsgo.Header{}, transcriptMarshal(t, item))
			}
			handed := item
			handed.Topic = contracts.LegacyAgentSubject(transcriptHolder)
			handed.DedupeKey = takenFrameDedupeKey(item.DedupeKey, item.Source, seq)
			return storedBytes(natsgo.Header{natsgo.MsgIdHdr: {handedOverMsgID(transcriptHolder, item.EventID)}}, transcriptMarshal(t, handed))
		})
	}
	if stored := rig.store(t, agent, input, "", bus.Keep{}); stored != seq {
		t.Fatalf("the input landed at %d, want %d", stored, seq)
	}
	after := rig.store(t, agent, in.copyOf(kind, agent, "the next copy"), "", bus.Keep{})
	record := bus.TakeoverRecord{Role: role, Previous: transcriptPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if err := rig.harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, transcriptPrevious, transcriptHolder), record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	transcriptPasses(t, in, rig, cfg, role, seq, after)
	rig.record(t, in)
}

func transcriptKnownFloorHandover(t *testing.T, in *transcriptInput) {
	t.Helper()
	const role = "corpus-handed"
	consumers := newSessionConsumerRig(t)
	consumers.subscribe(t, consumerRegistration(transcriptPrevious, "epoch-1"))
	if err := consumers.harness.sessions.Delete(testwait.Context(t), transcriptPrevious); err != nil {
		t.Fatalf("delete %s's registration: %v", transcriptPrevious, err)
	}
	rig := transcriptCopyRig{harness: consumers.harness, writer: consumers.harness.client}
	cfg := rig.harness.config
	cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	registerScoped(t, cfg.known, "person:ada@example.com", nil, transcriptPrevious, transcriptHolder)
	nameInEntry(t, cfg.sessions, cfg.machineID, transcriptHolder, "person:ada@example.com")
	if _, _, err := rig.harness.registry.SetRole(transcriptHolder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s for the successor: %v", role, err)
	}
	agent, project := contracts.LegacyAgentSubject(transcriptPrevious), contracts.AgentSubject("ACME", transcriptPrevious)
	rig.store(t, agent, in.copyOf("session", agent, "the three-token message"), "", bus.Keep{})
	seq := rig.store(t, project, in.copyOf("session", project, "the input"), "", bus.Keep{})
	roleCopy := roleForward{item: in.copyOf("session", contracts.RoleTopicPrefix+role, "the role copy on the project form"), sessionID: transcriptPrevious, holderEpoch: 1}
	rig.store(t, project, roleCopy.forwarded(), roleCopy.msgID(project), bus.Keep{})
	after := rig.store(t, agent, in.copyOf("session", agent, "the next copy"), "", bus.Keep{})
	record := bus.TakeoverRecord{Role: role, Previous: transcriptPrevious, ClaimedAt: cfg.now().UnixMilli()}
	if err := rig.harness.client.WriteHandoverRecord(testwait.Context(t), bus.HandoverSubject(role, transcriptPrevious, transcriptHolder), record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	transcriptPasses(t, in, rig, cfg, role, seq, after)
	rig.record(t, in)
}

func transcriptPrivateHandover(t *testing.T, in *transcriptInput, role string) {
	t.Helper()
	const project, principal = "PRIV", "named:INFRA:fleet@example.com"
	rig := newPrivateRig(t)
	rig.makePrivate(t, project)
	registerScoped(t, rig.deps.known, principal, []string{project}, transcriptPrevious)
	registerScoped(t, rig.deps.known, principal, []string{"INFRA"}, transcriptHolder)
	standIn := startSessionStandIn(t, rig.url, transcriptHolder, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(transcriptHolder, "INFRA"), transcriptHolder), http.StatusOK, "the successor's registration")
	(&outcomeRig{relayRig: rig.relayRig}).awaitStarted(t, transcriptHolder)
	cfg := rig.harness.config
	cfg.known = rig.deps.known
	if _, _, err := rig.harness.registry.SetRole(transcriptHolder, cfg.machineID, role, false); err != nil {
		t.Fatalf("claim %s for the successor: %v", role, err)
	}
	copies := transcriptCopyRig{harness: rig.harness, writer: rig.harness.client, url: rig.url}
	subject := contracts.AgentSubject(project, transcriptPrevious)
	copies.store(t, subject, in.copyOf("session", subject, "the input"), "", bus.Keep{})
	copies.store(t, subject, in.copyOf("session", subject, "the next copy"), "", bus.Keep{})
	record := bus.TakeoverRecord{Role: role, Previous: transcriptPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
	if err := rig.harness.client.WriteHandoverRecord(testwait.Context(t), bus.HandoverSubject(role, transcriptPrevious, transcriptHolder), record); err != nil {
		t.Fatalf("write the handover record: %v", err)
	}
	records, err := rig.harness.client.TakeoverRecords(testwait.Context(t), role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record of %s: %v, %v", role, records, err)
	}
	stored := records[0]
	for range 2 {
		result, err := transcriptPass(t, cfg, stored)
		if err != nil {
			in.add("the handover pass: %s", transcriptErr(in, err))
			return
		}
		stored = result.record
	}
	awaitKeptHandoversIdle(t, &cfg, role)
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(transcriptHolder))
	in.label(marker.EventID, "the marker")
	end := transcriptEnd(t)
	for {
		frame, ok := transcriptFrame(t, in, standIn, transcriptHolder, end)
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
func TestDeliveryTranscriptLiveHolderForward(t *testing.T) {
	runTranscriptCopyRow(t, "8", transcriptKinds, transcriptSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		const role = "corpus-forward"
		rig := newTranscriptCopyRig(t)
		claimRoleWith(t, rig.harness, transcriptPrevious, role, transcriptLive)
		claimRoleWith(t, rig.harness, transcriptHolder, role, transcriptLive)
		_, epoch, err := readRoleClaimHolder(testwait.Context(t), rig.harness.config, role)
		if err != nil {
			t.Fatalf("read %s's claim: %v", role, err)
		}
		topic, agent := contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(transcriptHolder)
		input := sized(t, in.copyOf(kind, topic, "the input"), size.target(transcriptCap), func(item contracts.Envelope) int {
			if !size.path {
				return len(transcriptMarshal(t, item))
			}
			forward := roleForward{item: item, sessionID: transcriptHolder, holderEpoch: epoch}
			return storedBytes(natsgo.Header{natsgo.MsgIdHdr: {forward.msgID(agent)}}, transcriptMarshal(t, forward.forwarded()))
		})
		next := in.copyOf(kind, topic, "the next copy")
		rig.publishOnLane(t, rig.harness.coreHandler, topic, input, next)
		if transcriptReached(t, in, transcriptHolder, func() bool { return transcriptHolds(sentTo(t, rig.harness.client, transcriptHolder), next.EventID) }) {
			rig.harness.config.roleForwards.settled(t)
		}
		rig.record(t, in)
	})
}

func transcriptHolds(items []contracts.Envelope, eventID string) bool {
	for _, item := range items {
		if item.EventID == eventID {
			return true
		}
	}
	return false
}

func (rig transcriptCopyRig) publishOnLane(t *testing.T, handler natsgo.MsgHandler, topic string, items ...contracts.Envelope) {
	t.Helper()
	subscription, err := rig.harness.client.Conn.Subscribe(topic, handler)
	if err != nil {
		t.Fatalf("subscribe the listener's role lane handler on %s: %v", topic, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := rig.harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the role lane subscription: %v", err)
	}
	publisher := testnats.Connect(t, rig.url)
	for _, item := range items {
		if err := publisher.Publish(topic, transcriptMarshal(t, item)); err != nil {
			t.Fatalf("publish %s on %s: %v", item.PayloadSummary, topic, err)
		}
	}
	if err := publisher.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the role lane publishes: %v", err)
	}
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptRoleLaneKeep(t *testing.T) {
	runTranscriptCopyRow(t, "9", transcriptKinds, transcriptSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		const role = "corpus-keep"
		rig := newTranscriptCopyRig(t)
		topic := contracts.RoleTopicPrefix + role
		input := sized(t, in.copyOf(kind, topic, "the input"), size.target(transcriptCap), func(item contracts.Envelope) int {
			if !size.path {
				return len(transcriptMarshal(t, item))
			}
			return storedBytes(natsgo.Header{natsgo.MsgIdHdr: {bus.KeptMsgID(bus.MsgIDKey(item).String(), role)}}, transcriptMarshal(t, item))
		})
		next := in.copyOf(kind, topic, "the next copy")
		rig.publishOnLane(t, rig.harness.coreHandler, topic, input, next)
		keptAndCounted := func() bool {
			stored := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role))
			counted, _ := bodySeriesValue(metricsBody(t, rig.harness), `test_messages_delivered{delivery_status="kept"}`)
			return int(counted) == len(stored) && copiesOf(stored, next.EventID) == 1
		}
		if transcriptReached(t, in, bus.KeptRoleSubject(role), keptAndCounted) {
			awaitKeptHandoversIdle(t, &rig.harness.config, role)
		}
		rig.record(t, in)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptKeptDrain(t *testing.T) {
	runTranscriptCopyRow(t, "14", transcriptKinds, transcriptSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		const role = "corpus-drain"
		rig := newTranscriptCopyRig(t)
		ctx := testwait.Context(t)
		claimRoleWith(t, rig.harness, transcriptHolder, role, transcriptLive)
		_, epoch, err := readRoleClaimHolder(ctx, rig.harness.config, role)
		if err != nil {
			t.Fatalf("read %s's claim: %v", role, err)
		}
		lane, agent := bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(transcriptHolder)
		seq := rig.nextSeq(t)
		keep := transcriptKeep(kind)
		at := time.Now()
		input := sized(t, in.copyOf(kind, contracts.RoleTopicPrefix+role, "the input"), size.target(transcriptCap), func(item contracts.Envelope) int {
			if !size.path {
				return storedBytes(transcriptHeader(kind, bus.KeptMsgID(bus.MsgIDKey(item).String(), role)), transcriptMarshal(t, item))
			}
			handed := roleForward{item: item, sessionID: transcriptHolder, holderEpoch: epoch}
			forward := handed.forwarded()
			keptAt := at.UnixMilli()
			forward.KeptAt = &keptAt
			msgID := handed.msgID(agent)
			header := transcriptHeader(kind, msgID)
			header.Set(bus.KeptSinceHeader, strconv.FormatInt(keptAt, 10))
			if receipt := keptCopyReceipt(role, msgID, bus.StoredMessage{Sequence: seq, Subject: lane, Time: at, Keep: keep}, item); receipt.ID != "" {
				header.Set(bus.KeptReceiptIDHeader, receipt.ID)
				header.Set(bus.KeptReceiptKeyHeader, receipt.Key)
				header.Set(bus.KeptReceiptRoleHeader, receipt.Role)
			}
			return storedBytes(header, transcriptMarshal(t, forward))
		})
		if stored := rig.store(t, lane, input, bus.KeptMsgID(bus.MsgIDKey(input).String(), role), keep); stored != seq {
			t.Fatalf("the input landed at %d, want %d", stored, seq)
		}
		next := in.copyOf(kind, contracts.RoleTopicPrefix+role, "the next copy")
		rig.store(t, lane, next, bus.KeptMsgID(bus.MsgIDKey(next).String(), role), keep)
		transcriptWalks(t, in, rig, role)
		rig.record(t, in)
	})
}

func transcriptWalks(t *testing.T, in *transcriptInput, rig transcriptCopyRig, role string) {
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
		result, err := walkKeptRole(ctx, rig.harness.config, keptLane{role: role}, transcriptHolder, transcriptLive, head, time.Now, reportsInline)
		in.add("walk %d: %s, end %d, forwarded %d, ended %d", walk, transcriptErr(in, err), result.end, result.forwarded, result.ended)
	}
}

var errTranscriptHeld = errors.New("the forward ahead was held and not stored")

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptStaleForwardRefresh(t *testing.T) {
	const small = "a small copy of a session sender"
	runTranscriptCopyRow(t, "10", transcriptKinds, transcriptSizes, []string{small}, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		const role, former = "corpus-refresh", "ses_corpus_former"
		fits := kind == small
		if fits {
			kind = "session"
		}
		rig := newTranscriptCopyRig(t)
		claimRoleWith(t, rig.harness, former, role, transcriptLive)
		_, epoch, err := readRoleClaimHolder(testwait.Context(t), rig.harness.config, role)
		if err != nil {
			t.Fatalf("read %s's claim: %v", role, err)
		}
		topic := contracts.RoleTopicPrefix + role
		input := sized(t, in.copyOf(kind, topic, "the input"), size.target(transcriptCap), func(item contracts.Envelope) int {
			if !size.path {
				return len(transcriptMarshal(t, item))
			}
			forward := roleForward{item: item, sessionID: transcriptHolder, holderEpoch: epoch}
			return storedBytes(natsgo.Header{natsgo.MsgIdHdr: {forward.msgID(contracts.LegacyAgentSubject(transcriptHolder))}}, transcriptMarshal(t, forward.forwarded()))
		})
		if fits {
			input.Payload = ""
		}
		ahead := in.copyOf(kind, topic, "the forward ahead")
		var offset atomic.Int64
		cfg := rig.harness.config
		cfg.now = func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }
		held, release := make(chan struct{}, 1), make(chan struct{})
		bound := transcriptBound(t)
		forward := cfg.forwardRole
		cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
			if item.EventID == ahead.EventID {
				held <- struct{}{}
				testwait.Within(release, bound)
				return nil, errTranscriptHeld
			}
			return forward(ctx, subject, item, msgID, timeout, keep)
		}
		cfg = wireTestRoleForwarder(t, cfg)
		rig.publishOnLane(t, coreNATSDeliveryHandler(cfg), topic, ahead, input)
		if _, ok := transcriptReceived(t, in, held, "the role forwarder", transcriptEnd(t)); !ok {
			close(release)
			return
		}
		if !transcriptReached(t, in, "the role's forward queue", func() bool { return cfg.roleForwards.outstanding() == 2 }) {
			close(release)
			return
		}
		claimRoleWith(t, rig.harness, transcriptHolder, role, transcriptLive)
		offset.Store(int64(time.Hour))
		close(release)
		cfg.roleForwards.settled(t)
		awaitKeptHandoversIdle(t, &cfg, role)
		rig.record(t, in)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptLateFrameWithdrawal(t *testing.T) {
	const route = "a publish whose forward was stored late and withdrawn"
	runTranscriptCopyRow(t, "13", transcriptKinds, transcriptSizes, []string{route}, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		if kind == route {
			transcriptWithdrawnPublish(t, in)
			return
		}
		transcriptLateFrame(t, in, kind, size, false)
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptForwardPastLateFrame(t *testing.T) {
	runTranscriptCopyRow(t, "15", transcriptKinds, transcriptSizes, nil, func(t *testing.T, in *transcriptInput, kind string, size transcriptSize) {
		transcriptLateFrame(t, in, kind, size, true)
	})
}

func transcriptLateFrame(t *testing.T, in *transcriptInput, kind string, size transcriptSize, withdrawn bool) {
	t.Helper()
	const role = "corpus-late"
	rig := newTranscriptCopyRig(t)
	claimRoleWith(t, rig.harness, transcriptHolder, role, transcriptLive)
	_, epoch, err := readRoleClaimHolder(testwait.Context(t), rig.harness.config, role)
	if err != nil {
		t.Fatalf("read %s's claim: %v", role, err)
	}
	topic, lane, agent := contracts.RoleTopicPrefix+role, bus.KeptRoleSubject(role), contracts.LegacyAgentSubject(transcriptHolder)
	handed := func(item contracts.Envelope) roleForward {
		return roleForward{item: item, sessionID: transcriptHolder, holderEpoch: epoch}
	}
	late := func(item contracts.Envelope) contracts.Envelope {
		frame := handed(item).forwarded()
		frame.IssuedAt -= (2 * time.Hour).Milliseconds()
		return frame
	}
	seq := rig.nextSeq(t)
	since := strconv.FormatInt(time.Now().UnixMilli(), 10)
	input := sized(t, in.copyOf(kind, topic, "the input"), size.target(transcriptCap), func(item contracts.Envelope) int {
		frame, msgID := late(item), handed(item).msgID(agent)
		switch {
		case !size.path:
			return storedBytes(transcriptHeader(kind, msgID), transcriptMarshal(t, frame))
		case withdrawn:
			return storedBytes(transcriptHeader(kind, withdrawnForwardMsgID(msgID, seq)), transcriptMarshal(t, frame))
		}
		key := strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
		kept := frame
		kept.DedupeKey, kept.HolderEpoch = takenFrameDedupeKey(key, kept.Source, seq), nil
		header := transcriptHeader(kind, takenFrameMsgID(key, role, seq))
		header.Set(bus.KeptSinceHeader, since)
		return storedBytes(header, transcriptMarshal(t, kept))
	})
	frame := late(input)
	if stored := rig.store(t, agent, frame, handed(input).msgID(agent), transcriptKeep(kind)); stored != seq {
		t.Fatalf("the late frame landed at %d, want %d", stored, seq)
	}
	if withdrawn {
		key := strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
		rig.store(t, lane, withdrawnFrame(frame, key, seq), takenFrameMsgID(key, role, seq), bus.Keep{})
	}
	current := input
	current.Payload = ""
	rig.store(t, lane, current, bus.KeptMsgID(bus.MsgIDKey(current).String(), role), transcriptKeep(kind))
	next := in.copyOf(kind, topic, "the next copy")
	rig.store(t, lane, next, bus.KeptMsgID(bus.MsgIDKey(next).String(), role), transcriptKeep(kind))
	transcriptWalks(t, in, rig, role)
	rig.record(t, in)
}

func transcriptWithdrawnPublish(t *testing.T, in *transcriptInput) {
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

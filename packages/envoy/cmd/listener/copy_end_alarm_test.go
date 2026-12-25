package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheUnaccountedEndsAreTheLinesTheAlarmCounts reads the lines the listener writes with the
// terms of the AWS listener's kept-copy-unaccounted filter, which infra/aws/rendering builds from
// the same bus constants: each end of a copy too large to store that nobody is told of writes one
// counted line, and an end that a dead letter or the holder's current copy accounts for, a
// key-conflict end, the hour-end drop and a delivery-mode refusal write none.
func TestTheUnaccountedEndsAreTheLinesTheAlarmCounts(t *testing.T) {
	t.Parallel()
	type ending func(t *testing.T) (logs func() string, event string)
	drained := func(in copyEndInput, copyOf func(role, summary string) contracts.Envelope) ending {
		return func(t *testing.T) (func() string, string) {
			const role = "copy-end-alarm-drain"
			rig, input, _ := copyEndDrain(t, in, copyOf(role, "the input"), bus.KeptRoleSubject(role), bus.Keep{})
			return func() string { return rig.harness.logs.String() }, input.EventID
		}
	}
	handedOver := func(in copyEndInput) ending {
		return func(t *testing.T) (func() string, string) {
			input := listenerTestEnvelope("", "dispatch-"+id.New())
			input.Source, input.SourceEventID = "dispatch", "4242"
			rig, input, _ := copyEndDirect(t, in, input, copyEndHolder)
			return func() string { return rig.harness.logs.String() }, input.EventID
		}
	}
	unsent := func(in copyEndInput) ending {
		return func(t *testing.T) (func() string, string) {
			rig := newCopyEndRig(t)
			const role = "copy-end-alarm-unsent"
			topic, agent := contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(copyEndHolder)
			claimRoleWith(t, rig.harness, copyEndHolder, role, copyEndLive)
			heldLetters(t, rig, copyEndSender, true)
			_, epoch, err := readRoleClaimHolder(testwait.Context(t), rig.cfg, role)
			if err != nil {
				t.Fatal(err)
			}
			forwarded := func(withOrigin bool) func(contracts.Envelope) int {
				return func(item contracts.Envelope) int {
					handed := roleForward{item: item, sessionID: copyEndHolder, holderEpoch: epoch}
					header := natsgo.Header{natsgo.MsgIdHdr: {handed.msgID(agent)}}
					if withOrigin {
						originHeader(header, topic)
					}
					return storedBytes(header, marshalListenerEnvelope(t, handed.forwarded()))
				}
			}
			input := in.size(t, listenerCopy(role, copyEndSender, "the input"), forwarded(true), forwarded(false))
			rig.deliver(t, topic, input)
			return func() string { return rig.harness.logs.String() }, input.EventID
		}
	}
	keyConflict := func(t *testing.T) (func() string, string) {
		const role, event = "copy-end-alarm-conflict", "evt_copy_end_alarm_conflict"
		body, err := json.Marshal(contracts.Envelope{EventID: event, Topic: contracts.RoleTopicPrefix + role, DedupeKey: "copy-end-alarm-conflict"})
		if err != nil {
			t.Fatal(err)
		}
		stored := bus.StoredMessage{Sequence: 7, Data: body, Time: time.Unix(60, 0)}
		cursor := bus.KeptRoleCursor{Kept: 6, Claiming: 7, DeadLetter: string(deadLetterKeyConflict)}
		var logs strings.Builder
		counts := metrics.New()
		cfg := listenerDeliveryHandlerConfig{
			logger:                     logging.NewWithWriter("test", &logs),
			messagesDelivered:          counts.NewCounter("test_messages_delivered", "test"),
			roleKeptExpiredUnaccounted: counts.NewCounter(hourExpiredUnaccounted, "test"),
		}
		verdict := judgeKeptRoleCopy(cfg, role, "", session.SessionEntry{}, stored,
			keptCopyClaimOf(cursor, stored.Sequence), func() time.Time { return stored.Time.Add(time.Minute) }, nil)
		if verdict.report == nil {
			t.Fatal("the key-conflict end of a copy with no sender reports nothing")
		}
		verdict.report(nil)
		return logs.String, event
	}
	hourLogs := func(rig *hourRig) func() string {
		return func() string {
			var all strings.Builder
			for _, l := range rig.listeners {
				all.WriteString(l.harness.logs.String())
				all.WriteString("\n")
			}
			return all.String()
		}
	}
	errorLineNaming := func(t *testing.T, logs func() string, event string) {
		t.Helper()
		testwait.Eventually(t, "an ERROR line naming event "+event, func() bool {
			for _, record := range jsonRecordsIn(logs()) {
				if record["level"] == "ERROR" && record["event_id"] == event {
					return true
				}
			}
			return false
		})
	}
	hourEnd := func(t *testing.T) (func() string, string) {
		rig := unaccountedRig(t)
		const role = "copy-end-alarm-hour"
		unanswered, _, _, _ := keptCopyOfEachKind(role)
		held := keepAll(rig, role, unanswered)
		rig.moveClock(time.Hour + time.Minute)
		rig.settle(role)
		rig.sweep()
		rig.waitPassed(role, held[0].sequence)
		errorLineNaming(t, hourLogs(rig), held[0].item.EventID)
		return hourLogs(rig), held[0].item.EventID
	}
	modeRefused := func(t *testing.T) (func() string, string) {
		rig := unaccountedRig(t)
		const role = "copy-end-alarm-mode"
		unanswered, _, _, _ := keptCopyOfEachKind(role)
		unanswered.Payload = `{"delivery":{"mode":"steer"}}`
		held := keepAll(rig, role, unanswered)
		rig.claim(rig.listeners[1], "ses_copy_end_alarm_mode_holder", role,
			session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"}})
		rig.waitPassed(role, held[0].sequence)
		errorLineNaming(t, hourLogs(rig), held[0].item.EventID)
		rig.settle(role)
		return hourLogs(rig), held[0].item.EventID
	}
	tooLarge, originTooLarge := copyEndInputs[2], copyEndInputs[1]
	tokenlessCopy := func(role, summary string) contracts.Envelope { return listenerCopy(role, "ses.two.tokens", summary) }
	for _, row := range []struct {
		name, kind string
		end        ending
	}{
		{"no_sender, too_large: the kept drain of a copy with no sender session", bus.KeptCopyUntoldNoSender, drained(tooLarge, unansweredCopy)},
		{"no_sender, origin_too_large: the kept drain of a copy with no sender session", bus.KeptCopyUntoldNoSender, drained(originTooLarge, unansweredCopy)},
		{"dispatch_no_notice, too_large: the hand-over of a direct Dispatch copy", bus.KeptCopyUntoldDispatchNoNotice, handedOver(tooLarge)},
		{"dispatch_no_notice, origin_too_large: the hand-over of a direct Dispatch copy", bus.KeptCopyUntoldDispatchNoNotice, handedOver(originTooLarge)},
		{"end_unsent, too_large: the role lane's forward whose dead letter never stores", bus.KeptCopyUntoldEndUnsent, unsent(tooLarge)},
		{"end_unsent, origin_too_large: the role lane's forward whose dead letter never stores", bus.KeptCopyUntoldEndUnsent, unsent(originTooLarge)},
		{"letter_refused, too_large: the kept drain of a copy whose sender's id is no subject token", bus.KeptCopyUntoldLetterRefused, drained(tooLarge, tokenlessCopy)},
		{"letter_refused, origin_too_large: the kept drain of a copy whose sender's id is no subject token", bus.KeptCopyUntoldLetterRefused, drained(originTooLarge, tokenlessCopy)},
		{name: "the kept drain of a copy whose sender gets a dead letter", end: drained(tooLarge, func(role, summary string) contracts.Envelope {
			return listenerCopy(role, copyEndSender, summary)
		})},
		{name: "the key-conflict end of a copy with no sender session", end: keyConflict},
		{name: "the hour-end drop of a copy with no sender session", end: hourEnd},
		{name: "a delivery-mode refusal of a copy with no sender session", end: modeRefused},
		{name: "the late frame's duplicate copy, whose holder gets the message through its current copy", end: func(t *testing.T) (func() string, string) {
			rig, input, _, _ := copyEndLateFrame(t, tooLarge, listenerCopy("copy-end-alarm-late", copyEndSender, "the input"), false)
			return func() string { return rig.harness.logs.String() }, input.EventID
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs, event := row.end(t)
			var counted []map[string]any
			for _, record := range jsonRecordsIn(logs()) {
				if countedByTheUnaccountedAlarm(record) {
					counted = append(counted, record)
				}
			}
			if row.kind == "" && len(counted) != 0 {
				t.Fatalf("the end writes %d lines the alarm counts, want none: %v", len(counted), counted)
			}
			if row.kind != "" && (len(counted) != 1 || counted[0]["event_id"] != event || counted[0][bus.KeptCopyUntoldKey] != row.kind) {
				t.Fatalf("the alarm counts %v, want the one ERROR line of the end of %s under kind %s:\n%s", counted, event, row.kind, logs())
			}
		})
	}
}

func jsonRecordsIn(logs string) []map[string]any {
	var records []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil {
			records = append(records, record)
		}
	}
	return records
}

func countedByTheUnaccountedAlarm(record map[string]any) bool {
	if record["level"] != "ERROR" || record["msg"] != bus.KeptCopyEndedLine {
		return false
	}
	return record[bus.KeptCopyReasonKey] == bus.KeptCopyReasonTooLarge || record[bus.KeptCopyReasonKey] == bus.KeptCopyReasonOriginTooLarge
}

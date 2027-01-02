//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAKeyedSendBoundsRetainedWarningsAndRecoversLookup(t *testing.T) {
	t.Parallel()
	rereads := clocktest.New(time.Now())
	rereads.MoveAtEachArm(t)
	rig := newNotDeployedRigReading(t, time.Hour, bus.WithSubjectsRereadClock(rereads))
	rig.limit(1, 8)
	rig.deps.lookupLaneWarnings = &lookupLaneWarnings{}
	client := rig.harness.client
	const sender = "ses_bounded_lookup_sender"
	const key = "bounded-lookup-request"
	const adhoc = "notifications.lxspec.fresh-read"
	target := func(i int) string { return fmt.Sprintf("ses_bounded_lookup_missing_%d", i) }
	lane := bus.ExceptionTopicPrefix + contracts.LegacyAgentSubject(target(0))
	original := bustest.NarrowStream(t, rig.js, func(captured string) bool {
		return !bus.SubjectContains(captured, lane)
	})
	if !client.AskDeployedSubjects().Uncaptured(t.Context(), adhoc) {
		t.Fatalf("the read made for %s found it captured, want a successful read of the narrowed subjects", adhoc)
	}
	if client.DeployedStreamCaptures(lane) {
		t.Fatalf("the client's list still captures %s after reading the narrowed stream", lane)
	}
	warningCount := func(logs, lookup string) int {
		return len(linesIn(logs, "listener skipped a keyed send lookup because the deployed stream does not capture its lane",
			map[string]any{"lane": lookup, "level": "WARN"}))
	}
	exceptions := exceptionProbe(t, client)
	before := len(rig.harness.logs.String())
	invalid := rig.sendFrom(t, sender, target(0), map[string]any{"idempotency_key": key, "message": ""})
	invalid.requireStatus(t, "an invalid send before lookup", http.StatusBadRequest)
	invalid.requireOutcome(t, "an invalid send before lookup", outcomeInvalidRequest)
	if count := warningCount(rig.harness.logs.String()[before:], lane); count != 0 {
		t.Fatalf("an invalid send logged %d lookup-lane warnings before admission", count)
	}
	before = len(rig.harness.logs.String())
	unkeyed := rig.sendFrom(t, sender, target(0), nil)
	unkeyed.requireStatus(t, "an unkeyed send to the unknown target", http.StatusNotFound)
	unkeyed.requireOutcome(t, "an unkeyed send to the unknown target", outcomeNoLiveSession)
	if count := warningCount(rig.harness.logs.String()[before:], lane); count != 0 {
		t.Fatalf("an unkeyed send logged %d lookup-lane warnings", count)
	}
	unknown := func(i, wantWarnings int) {
		t.Helper()
		name := target(i)
		lookup := bus.ExceptionTopicPrefix + contracts.LegacyAgentSubject(name)
		if client.DeployedStreamCaptures(lookup) {
			t.Fatalf("the deployed subjects still capture %s", lookup)
		}
		readBefore := client.SubjectsRereadEnded()
		before := len(rig.harness.logs.String())
		answer := rig.sendFrom(t, sender, name, map[string]any{"idempotency_key": key})
		answer.requireStatus(t, name, http.StatusNotFound)
		answer.requireOutcome(t, name, outcomeNoLiveSession)
		answer.requireNamed(t, name, sender)
		if readAfter := client.SubjectsRereadEnded(); !readAfter.After(readBefore) {
			t.Fatalf("%s answered without a new completed read of the deployed subjects: before %s, after %s", name, readBefore, readAfter)
		}
		if count := warningCount(rig.harness.logs.String()[before:], lookup); count != wantWarnings {
			t.Errorf("%s logged %d lookup-lane warnings, want %d", name, count, wantWarnings)
		}
	}
	unknown(0, 1)
	unknown(0, 0)
	for i := range 4095 {
		fill := bus.ExceptionTopicPrefix + contracts.LegacyAgentSubject(fmt.Sprintf("ses_bounded_lookup_fill_%d", i))
		if !rig.deps.lookupLaneWarnings.first(fill) {
			t.Fatalf("distinct fill lane %s was suppressed", fill)
		}
	}
	unknown(1, 1)
	unknown(1, 0)
	unknown(0, 1)
	noException(t, exceptions)

	bustest.RestoreStream(t, rig.js, original)
	if !client.AskDeployedSubjects().Uncaptured(t.Context(), adhoc) {
		t.Fatalf("the read made for %s found it captured, want a successful read of the restored subjects", adhoc)
	}
	if !client.DeployedStreamCaptures(lane) {
		t.Fatalf("the client's list does not capture %s after reading the restored stream", lane)
	}
	rig.live(t, target(0), nil)
	const recoverySender = "ses_bounded_lookup_recovery_sender"
	rig.limit(1, 2)
	var first limitedAnswer
	var lookupID string
	for i, message := range []string{"stored after capture recovers", "stored after capture recovers", "a repeat must not replace the stored message"} {
		before := len(rig.harness.logs.String())
		answer := rig.sendFrom(t, recoverySender, target(0), map[string]any{"idempotency_key": key, "message": message})
		answer.requireStatus(t, "the keyed send after capture recovers", http.StatusOK)
		answer.requireOutcome(t, "the keyed send after capture recovers", outcomeAccepted)
		var response listenerwire.SendResponse
		if err := json.Unmarshal([]byte(answer.raw), &response); err != nil || response.Recipient != target(0) {
			t.Fatalf("the recovered send answered %s (%v), want recipient %s", answer.raw, err, target(0))
		}
		if answer.Duplicate != (i > 0) {
			t.Errorf("recovered send %d answered duplicate=%t, want %t", i, answer.Duplicate, i > 0)
		}
		switch i {
		case 0:
			answer.requireNamed(t, "the first recovered keyed send", recoverySender)
			first = answer
		case 1:
			answer.requireUnnamed(t, "the recovered keyed duplicate")
			if answer.EventID != first.EventID {
				t.Errorf("the recovered keyed repeat answered event %s, want the stored event %s", answer.EventID, first.EventID)
			}
		default:
			answer.requireUnnamed(t, "the recovered keyed repeat with other words")
			if answer.EventID == first.EventID || strings.Contains(answer.raw, "stored after capture recovers") {
				t.Errorf("the recovered keyed repeat with other words answered %s, want the key taken and nothing of the stored event %s", answer.raw, first.EventID)
			}
		}
		if count := warningCount(rig.harness.logs.String()[before:], lane); count != 0 {
			t.Errorf("a captured lookup lane logged %d uncaptured-lane warnings", count)
		}
		lookup, err := exceptions.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read recovered keyed lookup %d: %v", i, err)
		}
		if lookup.Subject != lane || len(lookup.Data) != 0 || lookup.Header.Get(natsgo.MsgRollup) == "" || lookup.Header.Get(natsgo.MsgIdHdr) == "" {
			t.Fatalf("recovered lookup %d: subject %s, body %q, headers %v; want the body-free keyed lookup on %s", i, lookup.Subject, lookup.Data, lookup.Header, lane)
		}
		if i == 0 {
			lookupID = lookup.Header.Get(natsgo.MsgIdHdr)
		} else if lookup.Header.Get(natsgo.MsgIdHdr) != lookupID {
			t.Errorf("the recovered repeat looked up a different message id: %q, want %q", lookup.Header.Get(natsgo.MsgIdHdr), lookupID)
		}
	}
	noException(t, exceptions)
	rig.requireCount(t, recoverySender, true)
	rig.requireCount(t, recoverySender, false)
	subject := contracts.LegacyAgentSubject(target(0))
	if count := rig.storedOn(t, subject); count != 1 {
		t.Fatalf("the recovered keyed sends stored %d session copies, want one", count)
	}
	stored, err := rig.js.GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("read the session copy after capture recovers: %v", err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(stored.Data, &envelope); err != nil {
		t.Fatalf("decode the recovered session copy: %v", err)
	}
	if envelope.EventID != first.EventID || envelope.PayloadSummary != "stored after capture recovers" || stored.Header.Get(natsgo.MsgIdHdr) != lookupID {
		t.Errorf("the recovered copy has event %s, message %q, id %q; want event %s, the first message and looked-up id %q", envelope.EventID, envelope.PayloadSummary, stored.Header.Get(natsgo.MsgIdHdr), first.EventID, lookupID)
	}
	requireBoundedLookupWarningStorage(t, rig.deps.lookupLaneWarnings)
}

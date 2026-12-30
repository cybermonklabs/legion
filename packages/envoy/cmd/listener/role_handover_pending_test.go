package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/stretchr/testify/require"
)

const heldHandoverLine = "listener held a handover: the replaced session has no known-session record"

const (
	replacedProcess     = "process-of-" + gateReplaced
	replacedStoppedFor  = 25 * time.Minute
	mailFound           = "found mail"
	mailCheckUnfinished = "did not finish"
)

type handoverPendingRecord struct {
	Level        string `json:"level"`
	Msg          string `json:"msg"`
	Role         string `json:"role"`
	Previous     string `json:"previous_session_id"`
	SessionID    string `json:"session_id"`
	RecordEndsAt string `json:"record_ends_at"`
	MailCheck    string `json:"mail_check"`
}

func handoverPendingRecords(t *testing.T, logs string) []handoverPendingRecord {
	t.Helper()
	var found []handoverPendingRecord
	for _, line := range strings.Split(logs, "\n") {
		if !strings.Contains(line, heldHandoverLine) {
			continue
		}
		var record handoverPendingRecord
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line %q is not JSON: %v", line, err)
		}
		if record.Msg == heldHandoverLine {
			found = append(found, record)
		}
	}
	return found
}

func (rig *gateRig) handoverRecordOf(t *testing.T, role string) (bus.TakeoverRecord, bool) {
	t.Helper()
	records, err := rig.harness.client.TakeoverRecords(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read role %s's takeover records: %v", role, err)
	}
	for _, stored := range records {
		if successor, ok := bus.TakeoverSuccessor(stored.Subject); ok && successor == gateClaimant && stored.Record.Previous == gateReplaced {
			return stored.Record, true
		}
	}
	return bus.TakeoverRecord{}, false
}

func (rig *gateRig) handoverRecordEnds(t *testing.T, role string) string {
	t.Helper()
	record, ok := rig.handoverRecordOf(t, role)
	if !ok {
		return ""
	}
	return time.UnixMilli(max(record.ClaimedAt, record.HolderSeenAt)).Add(contracts.DeliveryDuplicateWindow).UTC().Format(time.RFC3339)
}

func (rig *gateRig) requireHandoverPendingLines(t *testing.T, listener listenerDeliveryHarness, name, role string, want int) {
	t.Helper()
	rig.requireHandoverPendingLinesSaying(t, listener, name, role, mailFound, want)
}

func (rig *gateRig) requireHandoverPendingLinesSaying(t *testing.T, listener listenerDeliveryHarness, name, role, mailCheck string, want int) {
	t.Helper()
	records := handoverPendingRecords(t, listener.logs.String())
	if len(records) != want {
		t.Errorf("%s logged %d lines %q; want %d", name, len(records), heldHandoverLine, want)
	}
	ends := rig.handoverRecordEnds(t, role)
	for _, record := range records {
		if record.Level != "ERROR" || record.Role != role || record.Previous != gateReplaced || record.SessionID != gateClaimant || record.RecordEndsAt != ends || record.MailCheck != mailCheck {
			t.Errorf("%s logged %+v; want it at ERROR naming role %s, previous session %s, session %s, the record's end %s and mail_check %q", name, record, role, gateReplaced, gateClaimant, ends, mailCheck)
		}
	}
	if n := handoversPendingOn(t, listener); n != int64(want) {
		t.Errorf("%s counts %d held handovers; want %d", name, n, want)
	}
}

func (rig *gateRig) secondListener(t *testing.T) listenerDeliveryHarness {
	t.Helper()
	listener := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url), session.WithSessionTTL(2*session.GoneHorizon))
	listener.config.known = openKnownSessionsOn(t, listener.client.Conn, time.Now)
	countHandoversPending(&listener.config, listener.metrics)
	return listener
}

type replacedMail struct {
	read    string
	directs []string
	roles   map[string]string
	seqs    map[string]uint64
}

func (m replacedMail) unread() []string {
	unread := slices.Clone(m.directs)
	for _, eventID := range m.roles {
		unread = append(unread, eventID)
	}
	return unread
}

func (rig *gateRig) registerReplaced(t *testing.T) *sessionStandIn {
	t.Helper()
	standIn := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
	registration, err := json.Marshal(map[string]any{
		"session_id":         gateReplaced,
		"self_subscribed":    true,
		"title":              "a checked session",
		"topics":             []string{},
		"client_instance_id": replacedProcess,
		"delivery":           map[string]any{"consumer": true, "epoch": "epoch-" + gateReplaced},
	})
	if err != nil {
		t.Fatal(err)
	}
	if recorder := rig.postOn(t, rig.personToken(gateReplaced, gatePerson), "/v1/interests/subscribe", string(registration)); recorder.Code != http.StatusOK {
		t.Fatalf("register %s: status %d %s; want 200", gateReplaced, recorder.Code, recorder.Body.String())
	}
	return standIn
}

func (rig *gateRig) stopRegistered(t *testing.T, standIn *sessionStandIn, others ...listenerDeliveryHarness) {
	t.Helper()
	rig.crash(t, gateReplaced, standIn)
	rig.sessionClock.advance(replacedStoppedFor)
	if _, state := rig.harness.sessions.Lookup(gateReplaced); state != session.Unresponsive {
		t.Fatalf("%s reads %s %s after its last registration; want %s", gateReplaced, state, replacedStoppedFor, session.Unresponsive)
	}
	for _, other := range others {
		other.sessionClock.Advance(replacedStoppedFor)
		testwait.Eventually(t, "the second listener to hold "+gateReplaced+"'s session entry as unresponsive", func() bool {
			_, state := other.sessions.Lookup(gateReplaced)
			return state == session.Unresponsive
		})
	}
}

func (rig *gateRig) stopReplaced(t *testing.T, roles []string, others ...listenerDeliveryHarness) replacedMail {
	t.Helper()
	standIn := rig.registerReplaced(t)
	for _, role := range roles {
		grantRoleClaim(t, rig.mux, gateReplaced, role, replacedProcess, false)
	}
	mail := replacedMail{roles: map[string]string{}}
	mail.read = rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"a message to "+gateReplaced+" it read")
	for range 2 {
		mail.directs = append(mail.directs, rig.sendDirect(t, gateReplaced, "dispatch", "an unread message to "+gateReplaced))
	}
	for _, role := range roles {
		mail.roles[role] = rig.publish(t, role, "", "an unread role message of "+role, gateReplaced)
	}
	all := append([]string{mail.read}, mail.unread()...)
	mail.seqs = copiesSeqs(t, receiveFrames(t, standIn, len(all)), all...)
	awaitAckState(t, rig.consumers, gateReplaced, len(all)-1, mail.seqs[mail.read])
	rig.stopRegistered(t, standIn, others...)
	return mail
}

func (rig *gateRig) forgetKnownRecord(t *testing.T, sessionID string) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if err := kv.Delete(sessionID); err != nil {
		t.Fatalf("delete %s's known-session record: %v", sessionID, err)
	}
	if rig.knownRecordFound(t, sessionID) {
		t.Fatalf("the bucket's leader holds a record of %s after its delete; want none", sessionID)
	}
}

func (rig *gateRig) loseKnownRecord(t *testing.T, sessionID string) {
	t.Helper()
	subject := "$KV." + bus.KnownSessionBucket + "." + sessionID
	if err := rig.harness.client.JS().PurgeStream("KV_"+bus.KnownSessionBucket, &nats.StreamPurgeRequest{Subject: subject}); err != nil {
		t.Fatalf("purge %s's known-session record (%s) from the bucket's stream: %v", sessionID, subject, err)
	}
	if rig.knownRecordFound(t, sessionID) {
		t.Fatalf("the bucket's leader holds a record of %s after its subject was purged; want none", sessionID)
	}
	if _, cached := rig.deps.known.Get(sessionID); !cached {
		t.Fatalf("the listener's copy holds no record of %s after its subject was purged with no marker; the row needs the copy to hold it", sessionID)
	}
}

func (rig *gateRig) knownRecordFound(t *testing.T, sessionID string) bool {
	t.Helper()
	_, found, err := rig.deps.known.Read(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read %s's known-session record from the bucket's leader: %v", sessionID, err)
	}
	return found
}

func (rig *gateRig) storeUncopied(t *testing.T, sessionID string) {
	t.Helper()
	item := listenerTestEnvelope("notifications.github.owner.repo.push", "followed-"+id.New())
	if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(sessionID), marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a forward of a followed topic on %s's own subject: %v", sessionID, err)
	}
}

func (rig *gateRig) storeOn(t *testing.T, subject string) {
	t.Helper()
	item := listenerTestEnvelope(subject, "stored-on-"+id.New())
	if _, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
}

func (rig *gateRig) storeOnBrokerLane(t *testing.T, sessionID, msgID string) {
	t.Helper()
	js := rig.harness.client.JS()
	addStreamSubject(t, js, native.BrokerWakePrefix+">")
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(sessionID), "on-the-lane-"+id.New())
	item.Source = "envoy"
	msg := nats.NewMsg(brokerWakeOf(t, sessionID))
	msg.Data = marshalListenerEnvelope(t, item)
	if msgID != "" {
		msg.Header.Set(nats.MsgIdHdr, msgID)
	}
	if _, err := js.PublishMsg(msg); err != nil {
		t.Fatalf("store a message on the broker's lane for %s: %v", sessionID, err)
	}
}

func (rig *gateRig) claimNaming(t *testing.T, token, claimant, role, replaced string) []string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": claimant, "role": role, "previous_session_id": replaced})
	if err != nil {
		t.Fatal(err)
	}
	recorder := rig.postOn(t, token, "/v1/roles/set", string(body))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s claims %s naming %s: status %d %s; want 200", claimant, role, replaced, recorder.Code, recorder.Body.String())
	}
	var answer roleSetResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the claim's answer %s: %v", recorder.Body.String(), err)
	}
	return answer.Warnings
}

func (rig *gateRig) envoyNotices(t *testing.T, sessionID string) []contracts.Envelope {
	t.Helper()
	var notices []contracts.Envelope
	for _, stored := range rig.stored(t, contracts.LegacyAgentSubject(sessionID)) {
		if stored.item.Source == "envoy" {
			notices = append(notices, stored.item)
		}
	}
	return notices
}

func (rig *gateRig) requireOneNotice(t *testing.T) string {
	t.Helper()
	return rig.requireOneNoticeOf(t, gateClaimant, gateReplaced)
}

func (rig *gateRig) requireOneNoticeOf(t *testing.T, successor, replaced string) string {
	t.Helper()
	notices := rig.envoyNotices(t, successor)
	if len(notices) != 1 {
		t.Fatalf("%s's own subject holds %d messages from envoy, %v; want exactly one", successor, len(notices), notices)
	}
	text := notices[0].PayloadSummary + "\n" + notices[0].Payload
	if !strings.Contains(text, replaced) {
		t.Errorf("the message from envoy %q does not name %s", text, replaced)
	}
	return text
}

func gatePendingWarning(warnings []string) bool {
	if _, refused := gateWarning(warnings); refused {
		return false
	}
	return slices.ContainsFunc(warnings, func(warning string) bool { return strings.Contains(warning, gateReplaced) })
}

func (rig *gateRig) requirePendingClaim(t *testing.T, warnings []string, role string) {
	t.Helper()
	if !gatePendingWarning(warnings) {
		t.Errorf("the claim's warnings are %q; want one naming %s that does not refuse its handover", warnings, gateReplaced)
	}
	if n := rig.handoverRecords(t, role, gateReplaced, gateClaimant); n != 1 {
		t.Errorf("role %s holds %d handover records from %s to %s; want exactly one", role, n, gateReplaced, gateClaimant)
	}
}

var utcTimes = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z`)

// A claim that names the session it replaces while the known-session bucket holds no record of
// that session - its record expired, lost to a delete race or a restore, or damaged and read as
// absent - keeps that session's unread messages waiting, tells the claimant, and pages, until a
// record shows the two sessions register as one principal; an absent record gives the claimant no
// access to those messages. The replaced session registers as a person, P, through a process of
// its own, is sent direct messages and a message of a role it holds that it does not read, and
// stops with no clean stop, more than 20 minutes before the claim and inside the gone horizon
// (stopReplaced); its claim of the role is freed and its record deleted from the bucket.
//
// Each case fails where an absent record refuses the claim: the claim warns that no message is
// handed over and writes no handover record, so nothing is copied once the record comes back, and
// the successor gets no message. The main case fails as well where a pending pass on either
// listener copies anything, where the successor is told more than once, is told anything of the
// messages that wait or is told another end than the handover record's, where a pending pass with
// mail does not log the page at ERROR, naming when the handover record ends, and count it, and
// where a record naming P that comes back does not hand every unread message over, or the count
// goes on rising after it. The controller-role case fails where the claim's narrowing of the
// former holder writes a record that names no principal, which turns the handover into a refusal
// that pages nobody. The other principal's record fails where it is handed over; the claim with
// another principal's credential is the rule's control, and is refused; and a claim naming an id
// with no record and no message, or one whose subject holds only a message no pass copies, fails
// where it pages or counts, and one whose only unread message is on Dispatch's form for it, or on
// its agent subject under a project, fails where the check for mail reads its three-token agent
// subject alone. A broker's wake for it pages under its writer's id, and fails where it pages
// without one, as it does where the check for mail skips the lanes' rule. Of the two subjects that
// hold more messages no pass copies than a pass's scan bound, the one with mail behind them fails
// where the check for mail stops at that bound, or pages once and then passes the mail by, and the
// one with none fails where a check that reaches the bound counts that as mail. The clean stop of
// the replaced session after its record is
// removed with no delete marker, which the listener's copy still holds, fails where the stop
// writes a record for it, which ends the handover's page. The case whose waiting pass moves the
// record's end fails where the line or the message names another end than the moved one: the
// claim's alone, or the pass's own time plus the retention. The stalled mail check fails where a
// check that runs out of time neither logs the line nor counts. The pass after the record's life
// fails where the pass that finishes the record pages or tells the successor. The last case reads
// only its own successors' messages, and fails where the message reads otherwise than where
// messages wait.
func TestAMissingPrincipalRecordKeepsTheHandoverPendingUntilAVerifiedLink(t *testing.T) {
	t.Parallel()
	t.Run("case: the handover waits, tells the successor once and pages on both listeners until a record names the successor's principal", func(t *testing.T) {
		rig := newGateRig(t)
		countHandoversPending(rig.deps.delivery, rig.harness.metrics)
		other := rig.secondListener(t)
		for name, listener := range map[string]listenerDeliveryHarness{"the first listener": rig.harness, "the second listener": other} {
			if n := handoversPendingOn(t, listener); n != 0 {
				t.Errorf("%s counts %d held handovers before any claim; want the series at 0", name, n)
			}
		}
		mail := rig.stopReplaced(t, []string{gateHeldRole}, other)
		releaseRoleThrough(t, rig.mux, rig.harness.registry, gateReplaced, gateHeldRole, replacedProcess)
		rig.forgetKnownRecord(t, gateReplaced)

		taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
		token := rig.personToken(gateClaimant, gatePerson)
		rig.registerOn(t, token, gateClaimant)
		warnings := rig.claimOn(t, token)
		received := rig.watch(t, taker, gateClaimant, gateRole)
		claimLines, claimCount := len(handoverPendingRecords(t, rig.harness.logs.String())), handoversPendingOn(t, rig.harness)
		rig.sweepPass()
		sweepOnce(rig.ctx, other.config)
		for eventID, n := range rig.watch(t, taker, gateClaimant, gateRole) {
			received[eventID] += n
		}
		records := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant)
		successors, recorder := readSuccessors(t, rig.mux, gateReplaced)
		requireStatus(t, recorder, http.StatusOK, "the successors of "+gateReplaced)

		t.Run("the claim is answered 200 with a warning that the handover is pending, and its record is stored", func(t *testing.T) {
			rig.requirePendingClaim(t, warnings, gateRole)
		})
		t.Run("passes on both listeners copy nothing to the successor or to any role's lane", func(t *testing.T) {
			copiesRequireNone(t, received, gateClaimant, append([]string{mail.read}, mail.unread()...)...)
			for _, eventID := range mail.directs {
				if n := rig.handedOverCopies(t, gateClaimant, eventID); n != 0 {
					t.Errorf("%s's own subject holds %d copies of %s; want none", gateClaimant, n, eventID)
				}
			}
			if n := rig.keptCopiesOf(t, gateHeldRole, mail.roles[gateHeldRole]); n != 0 {
				t.Errorf("role %s's kept lane holds %d copies of %s; want none", gateHeldRole, n, mail.roles[gateHeldRole])
			}
			rig.requireUnacknowledged(t, gateReplaced, mail.seqs, mail.unread()...)
		})
		t.Run("the successor is sent one message from envoy naming the replaced session and when the handover record ends, and no count, sender, topic or summary of its messages", func(t *testing.T) {
			text := rig.requireOneNotice(t)
			notice := rig.envoyNotices(t, gateClaimant)[0]
			if received[notice.EventID] != 1 {
				t.Errorf("ordinary successor received pending notice %s %d times; want one", notice.EventID, received[notice.EventID])
			}
			if ends := rig.handoverRecordEnds(t, gateRole); ends == "" || !strings.Contains(text, ends) {
				t.Errorf("the message %q does not name %q, when the handover record ends", text, ends)
			}
			if strings.ContainsAny(utcTimes.ReplaceAllString(text, ""), "0123456789") {
				t.Errorf("the message %q holds a number beside its time; want no count", text)
			}
			for _, secret := range append(mail.unread(), mail.read, "dispatch", "notifications.", gateHeldRole, "an unread message to", "an unread role message of", copiesReadMark) {
				if strings.Contains(text, secret) {
					t.Errorf("the message %q names %q, of the messages the replaced session was sent", text, secret)
				}
			}
		})
		t.Run("each pending pass with mail logs the page at ERROR and counts it, and the next sweep does so again", func(t *testing.T) {
			if claimLines != 1 || claimCount != 1 {
				t.Errorf("after the claim's pass the first listener logged %d lines %q and counted %d held handovers; want 1 and 1", claimLines, heldHandoverLine, claimCount)
			}
			rig.requireHandoverPendingLines(t, rig.harness, "the first listener", gateRole, 2)
			rig.requireHandoverPendingLines(t, other, "the second listener", gateRole, 1)
		})
		t.Run("the successors route names no successor of the replaced session", func(t *testing.T) {
			if len(successors.Successors) != 0 {
				t.Errorf("the successors of %s = %v for %q; want none", gateReplaced, successors.Successors, successors.Principal)
			}
		})
		if records != 1 {
			t.Fatalf("the claim stored %d handover records; no later pass can copy anything", records)
		}

		registerAs(t, rig.deps.known, "person:"+gatePerson, gateReplaced)
		rig.sweepPass()
		sweepOnce(rig.ctx, other.config)
		after := rig.watch(t, taker, gateClaimant, gateRole, mail.directs...)

		t.Run("once the record names the successor's principal, the next pass hands every unread message over", func(t *testing.T) {
			copiesRequireEach(t, after, gateClaimant, mail.directs...)
			copiesRequireNone(t, after, gateClaimant, mail.read)
			if n := rig.keptCopiesOf(t, gateHeldRole, mail.roles[gateHeldRole]); n != 1 {
				t.Errorf("role %s's kept lane holds %d copies of %s; want exactly one", gateHeldRole, n, mail.roles[gateHeldRole])
			}
		})
		t.Run("once the record names the successor's principal, the count stops rising and no second message is sent", func(t *testing.T) {
			rig.requireHandoverPendingLines(t, rig.harness, "the first listener", gateRole, 2)
			rig.requireHandoverPendingLines(t, other, "the second listener", gateRole, 1)
			if n := len(rig.envoyNotices(t, gateClaimant)); n != 1 {
				t.Errorf("%s's own subject holds %d messages from envoy; want it to stay one", gateClaimant, n)
			}
		})
	})

	t.Run("case: a claim that takes a controller role from the stopped replaced session while it holds that role", func(t *testing.T) {
		rig := newGateRig(t)
		countHandoversPending(rig.deps.delivery, rig.harness.metrics)
		controller := contracts.ControllerRoleToken("acme")
		mail := rig.stopReplaced(t, []string{controller, gateHeldRole})
		legacy := rig.sendDirect(t, gateReplaced, "agent", "unread direct mail from the older listener")
		legacyStored, ok := copiesStoredEvent(rig.stored(t, contracts.LegacyAgentSubject(gateReplaced)), legacy)
		if !ok || legacyStored.item.Source != "agent" || legacyStored.item.DispatchDeliveryClass() != "" {
			t.Fatalf("legacy fixture did not store unmarked agent mail: %+v", legacyStored.item)
		}
		at := rig.listenerClock.Now()
		oldNotice, oldNoticeKey := handoverPendingNotice(gateHeldRole, "ses_before_the_replaced", gateReplaced, at, at.Add(time.Hour))
		if err := rig.harness.config.publishDeadLetter(t.Context(), oldNotice.Topic, oldNotice, oldNoticeKey); err != nil {
			t.Fatalf("store the predecessor's historical pending notice: %v", err)
		}
		if stored, ok := copiesStoredEvent(rig.stored(t, oldNotice.Topic), oldNotice.EventID); !ok || stored.item.DispatchDeliveryClass() != "" {
			t.Fatalf("the predecessor does not hold the unmarked pending notice: %+v", stored.item)
		}
		rekeyed, rekeyedSource := handoverPendingNotice(gateRole, "ses_first_previous", "ses_first_successor", at, at.Add(time.Hour))
		rekeyed.Topic = oldNotice.Topic
		rekeyed.DedupeKey = takenFrameDedupeKey(rekeyedSource, rekeyed.Source, 1)
		if err := rig.harness.config.publishDeadLetter(t.Context(), rekeyed.Topic, rekeyed, handedOverMsgID(gateReplaced, rekeyed.EventID)); err != nil {
			t.Fatalf("store a historical pending notice that a handover already copied: %v", err)
		}
		if _, ok := copiesStoredEvent(rig.stored(t, rekeyed.Topic), rekeyed.EventID); !ok {
			t.Fatal("the predecessor does not hold the already re-keyed pending notice")
		}
		rig.forgetKnownRecord(t, gateReplaced)

		taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
		token := rig.personToken(gateClaimant, gatePerson)
		rig.registerOn(t, token, gateClaimant)
		warnings := rig.claimNaming(t, token, gateClaimant, controller, gateReplaced)
		received := rig.watch(t, taker, gateClaimant, controller, mail.roles[controller])
		rig.sweepPass()
		for eventID, n := range rig.watch(t, taker, gateClaimant, controller) {
			received[eventID] += n
		}

		t.Run("the claim's handover is pending, and its record is stored", func(t *testing.T) {
			rig.requirePendingClaim(t, warnings, controller)
		})
		t.Run("the claim's takeover hands the role's unread message to the role's new holder", func(t *testing.T) {
			copiesRequireEach(t, received, gateClaimant, mail.roles[controller])
		})
		t.Run("the claim's narrowing of the former holder writes no known-session record", func(t *testing.T) {
			if rig.knownRecordFound(t, gateReplaced) {
				t.Errorf("the bucket's leader holds a record of %s after the claim narrowed it; want none", gateReplaced)
			}
		})
		t.Run("the pending handover records each pass without sending a notice", func(t *testing.T) {
			directs := append(slices.Clone(mail.directs), legacy)
			copiesRequireNone(t, received, gateClaimant, append([]string{mail.read}, directs...)...)
			for _, eventID := range directs {
				if n := rig.handedOverCopies(t, gateClaimant, eventID); n != 0 {
					t.Errorf("%s's own subject holds %d copies of %s; want none", gateClaimant, n, eventID)
				}
			}
			notice, _ := handoverPendingNotice(controller, gateReplaced, gateClaimant, time.Time{}, time.Time{})
			copiesRequireNone(t, received, gateClaimant, notice.EventID)
			if n := len(rig.envoyNotices(t, gateClaimant)); n != 0 {
				t.Errorf("controller successor received %d stored Envoy notices; want zero", n)
			}
			rig.requireHandoverPendingLines(t, rig.harness, "the listener", controller, 2)
		})

		t.Run("a controller that takes an ordinary role still receives no pending notice", func(t *testing.T) {
			warnings := rig.claimNaming(t, token, gateClaimant, gateHeldRole, gateReplaced)
			received := rig.watch(t, taker, gateClaimant, gateHeldRole, mail.roles[gateHeldRole])
			rig.requirePendingClaim(t, warnings, gateHeldRole)
			notice, _ := handoverPendingNotice(gateHeldRole, gateReplaced, gateClaimant, time.Time{}, time.Time{})
			copiesRequireNone(t, received, gateClaimant, notice.EventID)
			if n := len(rig.envoyNotices(t, gateClaimant)); n != 0 {
				t.Errorf("controller taking an ordinary role received %d stored Envoy notices; want zero", n)
			}
			if !slices.ContainsFunc(handoverPendingRecords(t, rig.harness.logs.String()), func(record handoverPendingRecord) bool {
				return record.Role == gateHeldRole && record.Previous == gateReplaced && record.SessionID == gateClaimant && record.MailCheck == mailFound
			}) {
				t.Errorf("the listener recorded no pending mail for the ordinary role %s", gateHeldRole)
			}
		})

		t.Run("the controller receives legacy direct mail after a verified handover", func(t *testing.T) {
			registerAs(t, rig.deps.known, "person:"+gatePerson, gateReplaced)
			rig.sweepPass()
			received := rig.watch(t, taker, gateClaimant, controller, legacy)
			if received[legacy] != 1 {
				t.Errorf("the verified handover relayed legacy event %s %d times; want exactly once", legacy, received[legacy])
			}
			for _, unwanted := range []contracts.Envelope{oldNotice, rekeyed} {
				copiesRequireNone(t, received, gateClaimant, unwanted.EventID)
				if n := rig.handedOverCopies(t, gateClaimant, unwanted.EventID); n != 0 {
					t.Errorf("the controller mailbox holds %d copies of the older pending notice %s; want zero", n, unwanted.EventID)
				}
			}
		})

		t.Run("the successor receives the authenticated role publish as deliberate", func(t *testing.T) {
			const sender = "ses_gate_publisher"
			token := rig.personToken(sender, gatePerson)
			rig.registerOn(t, token, sender)
			body, err := json.Marshal(roleMessage(controller, sender, "a deliberate message to the successor"))
			if err != nil {
				t.Fatal(err)
			}
			recorder := rig.postOn(t, token, "/v1/messages/publish", string(body))
			var reply keptPublishAnswer
			if err := json.Unmarshal(recorder.Body.Bytes(), &reply); err != nil || recorder.Code != http.StatusOK ||
				reply.EventID == "" || reply.Holder != gateClaimant {
				t.Fatalf("publish to the claimed controller role: status %d, response %s", recorder.Code, recorder.Body)
			}
			frame := receiveFrames(t, taker, 1)[0]
			class := frame.item.DispatchDeliveryClass()
			if frame.item.EventID != reply.EventID || class != contracts.ControllerDeliveryDeliberate {
				t.Errorf("controller relay event %q has class %q; want event %q with deliberate class",
					frame.item.EventID, class, reply.EventID)
			}
			after := rig.watch(t, taker, gateClaimant, controller)
			copiesRequireNone(t, after, gateClaimant, reply.EventID)
		})
	})

	t.Run("case: a record that comes back naming another principal is handed nothing", func(t *testing.T) {
		rig := newGateRig(t)
		countHandoversPending(rig.deps.delivery, rig.harness.metrics)
		mail := rig.stopReplaced(t, []string{gateHeldRole})
		releaseRoleThrough(t, rig.mux, rig.harness.registry, gateReplaced, gateHeldRole, replacedProcess)
		rig.forgetKnownRecord(t, gateReplaced)

		taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
		token := rig.personToken(gateClaimant, gatePerson)
		rig.registerOn(t, token, gateClaimant)
		rig.claimOn(t, token)
		received := rig.watch(t, taker, gateClaimant, gateRole)
		if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 1 {
			t.Fatalf("the claim stored %d handover records; the case needs the pending one", n)
		}

		registerAs(t, rig.deps.known, "person:"+gateOther, gateReplaced)
		rig.sweepPass()
		for eventID, n := range rig.watch(t, taker, gateClaimant, gateRole) {
			received[eventID] += n
		}
		copiesRequireNone(t, received, gateClaimant, append([]string{mail.read}, mail.unread()...)...)
		for _, eventID := range mail.directs {
			if n := rig.handedOverCopies(t, gateClaimant, eventID); n != 0 {
				t.Errorf("%s's own subject holds %d copies of %s; want none", gateClaimant, n, eventID)
			}
		}
		if n := rig.keptCopiesOf(t, gateHeldRole, mail.roles[gateHeldRole]); n != 0 {
			t.Errorf("role %s's kept lane holds %d copies of %s; want none", gateHeldRole, n, mail.roles[gateHeldRole])
		}
		rig.requireUnacknowledged(t, gateReplaced, mail.seqs, mail.unread()...)
	})

	t.Run("control: a claim whose credential acts for another principal than the claimant's record is refused its handover and writes no handover record", func(t *testing.T) {
		rig := newGateRig(t)
		countHandoversPending(rig.deps.delivery, rig.harness.metrics)
		rig.stopReplaced(t, []string{gateHeldRole})
		releaseRoleThrough(t, rig.mux, rig.harness.registry, gateReplaced, gateHeldRole, replacedProcess)
		rig.forgetKnownRecord(t, gateReplaced)

		rig.registerOn(t, rig.personToken(gateClaimant, gatePerson), gateClaimant)
		if warning, refused := gateWarning(rig.claimOn(t, rig.personToken(gateClaimant, gateOther))); !refused || !strings.Contains(warning, gateClaimant) {
			t.Errorf("the claim's warning is %q; want one that refuses the handover of %s, naming %s", warning, gateReplaced, gateClaimant)
		}
		if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 0 {
			t.Errorf("role %s holds %d handover records from %s to %s; want none", gateRole, n, gateReplaced, gateClaimant)
		}
	})

	for _, row := range []struct {
		name   string
		stores func(t *testing.T, rig *gateRig)
		pages  int
	}{
		{name: "case: a claim naming an id with no record and no message stores a record and sends the one message, and counts nothing", stores: func(*testing.T, *gateRig) {}},
		{name: "case: a claim naming an id whose subject holds only a message no pass copies sends the one message, and counts nothing", stores: func(t *testing.T, rig *gateRig) { rig.storeUncopied(t, gateReplaced) }},
		{name: "case: a claim naming an id whose only unread message is on Dispatch's form for it pages at each pass", stores: func(t *testing.T, rig *gateRig) {
			rig.storeOn(t, formSubject(t, contracts.NoProject, gateReplaced))
		}, pages: 2},
		{name: "case: a claim naming an id whose only unread message is on its agent subject of a project pages at each pass", stores: func(t *testing.T, rig *gateRig) {
			rig.storeOn(t, contracts.AgentSubject("ACME", gateReplaced))
		}, pages: 2},
		{name: "case: a claim naming an id whose only unread message is a broker's wake under its writer's id pages at each pass", stores: func(t *testing.T, rig *gateRig) {
			rig.storeOnBrokerLane(t, gateReplaced, writersID(t, native.BrokerWakeMessageID))
		}, pages: 2},
		{name: "case: a claim naming an id whose only unread message is one the lanes' rule refuses sends the one message, and counts nothing", stores: func(t *testing.T, rig *gateRig) { rig.storeOnBrokerLane(t, gateReplaced, "") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newGateRig(t)
			countHandoversPending(rig.deps.delivery, rig.harness.metrics)
			row.stores(t, rig)
			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			warnings := rig.claimOn(t, token)
			rig.watch(t, taker, gateClaimant, gateRole)
			rig.sweepPass()
			rig.watch(t, taker, gateClaimant, gateRole)

			rig.requirePendingClaim(t, warnings, gateRole)
			rig.requireOneNotice(t)
			rig.requireHandoverPendingLines(t, rig.harness, "the listener", gateRole, row.pages)
		})
	}

	for _, row := range []struct {
		name string
		mail bool
	}{
		{name: "case: unread mail behind more messages no pass copies than a pass's scan bound pages at each pass while it waits", mail: true},
		{name: "case: more messages no pass copies than a pass's scan bound, and no mail behind them, page nobody"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newGateRig(t)
			countHandoversPending(rig.deps.delivery, rig.harness.metrics)
			rig.deps.delivery.keptScanMax = 3
			standIn := rig.registerReplaced(t)
			read := rig.sendDirect(t, gateReplaced, "dispatch", copiesReadMark+"a message to "+gateReplaced+" it read")
			for range 4 {
				rig.storeUncopied(t, gateReplaced)
			}
			frames, held := 5, []string{read}
			var unread string
			if row.mail {
				unread = rig.sendDirect(t, gateReplaced, "dispatch", "an unread message to "+gateReplaced)
				frames, held = 6, append(held, unread)
			}
			seqs := copiesSeqs(t, receiveFrames(t, standIn, frames), held...)
			awaitAckState(t, rig.consumers, gateReplaced, frames-1, seqs[read])
			rig.stopRegistered(t, standIn)
			rig.forgetKnownRecord(t, gateReplaced)

			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			warnings := rig.claimOn(t, token)
			received := rig.watch(t, taker, gateClaimant, gateRole)
			claimCount := handoversPendingOn(t, rig.harness)
			for range 2 {
				rig.sweepPass()
			}
			for eventID, n := range rig.watch(t, taker, gateClaimant, gateRole) {
				received[eventID] += n
			}

			rig.requirePendingClaim(t, warnings, gateRole)
			rig.requireOneNotice(t)
			if !row.mail {
				rig.requireHandoverPendingLines(t, rig.harness, "the listener", gateRole, 0)
				return
			}
			copiesRequireNone(t, received, gateClaimant, read, unread)
			if claimCount != 1 {
				t.Errorf("the claim's pass, which read past the scan bound to the unread message, counted %d held handovers; want 1", claimCount)
			}
			rig.requireHandoverPendingLines(t, rig.harness, "the listener", gateRole, 3)

			registerAs(t, rig.deps.known, "person:"+gatePerson, gateReplaced)
			for range 4 {
				rig.sweepPass()
			}
			copiesRequireEach(t, rig.watch(t, taker, gateClaimant, gateRole, unread), gateClaimant, unread)
		})
	}

	t.Run("case: a clean stop of the replaced session after its record is removed with no delete marker creates no record, so the handover stays pending", func(t *testing.T) {
		rig := newGateRig(t)
		countHandoversPending(rig.deps.delivery, rig.harness.metrics)
		mail := rig.stopReplaced(t, []string{gateHeldRole})
		releaseRoleThrough(t, rig.mux, rig.harness.registry, gateReplaced, gateHeldRole, replacedProcess)
		rig.loseKnownRecord(t, gateReplaced)

		taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
		token := rig.personToken(gateClaimant, gatePerson)
		rig.registerOn(t, token, gateClaimant)
		warnings := rig.claimOn(t, token)
		received := rig.watch(t, taker, gateClaimant, gateRole)
		rig.deregister(t, gateReplaced, "")
		recorded := rig.knownRecordFound(t, gateReplaced)
		rig.sweepPass()
		for eventID, n := range rig.watch(t, taker, gateClaimant, gateRole) {
			received[eventID] += n
		}

		rig.requirePendingClaim(t, warnings, gateRole)
		if recorded {
			t.Errorf("the bucket's leader holds a record of %s after its clean stop; want none", gateReplaced)
		}
		copiesRequireNone(t, received, gateClaimant, append([]string{mail.read}, mail.unread()...)...)
		for _, eventID := range mail.directs {
			if n := rig.handedOverCopies(t, gateClaimant, eventID); n != 0 {
				t.Errorf("%s's own subject holds %d copies of %s; want none", gateClaimant, n, eventID)
			}
		}
		if n := rig.keptCopiesOf(t, gateHeldRole, mail.roles[gateHeldRole]); n != 0 {
			t.Errorf("role %s's kept lane holds %d copies of %s; want none", gateHeldRole, n, mail.roles[gateHeldRole])
		}
		rig.requireOneNotice(t)
		rig.requireHandoverPendingLines(t, rig.harness, "the listener", gateRole, 2)
	})

	t.Run("case: a waiting pass moves the record's end, and the first pending pass's line and message name the moved end", func(t *testing.T) {
		rig := newGateRig(t)
		countHandoversPending(rig.deps.delivery, rig.harness.metrics)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld})
		standIn := rig.registerReplaced(t)
		unread := rig.sendDirect(t, gateReplaced, "dispatch", "an unread message to "+gateReplaced)
		copiesSeqs(t, receiveFrames(t, standIn, 1), unread)
		rig.forgetKnownRecord(t, gateReplaced)

		token := rig.personToken(gateClaimant, gatePerson)
		rig.registerOn(t, token, gateClaimant)
		claimed := time.Now()
		t.Cleanup(rig.listenerClock.unpin)
		rig.listenerClock.pin(claimed)
		rig.requirePendingClaim(t, rig.claimOn(t, token), gateRole)
		grantRoleClaim(t, rig.mux, gateReplaced, gateRole, replacedProcess, false)

		waited := claimed.Add(20 * time.Minute)
		rig.listenerClock.pin(waited)
		rig.sweepPass()
		record, ok := rig.handoverRecordOf(t, gateRole)
		if !ok || record.HolderSeenAt != waited.UnixMilli() {
			t.Fatalf("role %s's handover record after the waiting pass = %+v (found %t); the row needs the pass at %s to have moved its end", gateRole, record, ok, waited.UTC().Format(time.RFC3339))
		}
		if len(rig.envoyNotices(t, gateClaimant)) != 0 || len(handoverPendingRecords(t, rig.harness.logs.String())) != 0 {
			t.Fatalf("the successor was told, or the listener paged, before the replaced session stopped; the row needs the first pending pass after the waiting one")
		}

		rig.stopRegistered(t, standIn)
		releaseRoleThrough(t, rig.mux, rig.harness.registry, gateReplaced, gateRole, replacedProcess)
		if rig.knownRecordFound(t, gateReplaced) {
			t.Fatalf("the bucket's leader holds a record of %s; the row needs it absent", gateReplaced)
		}
		rig.listenerClock.pin(waited.Add(10 * time.Minute))
		rig.sweepPass()

		moved := time.UnixMilli(max(record.ClaimedAt, record.HolderSeenAt)).Add(contracts.DeliveryDuplicateWindow).UTC().Format(time.RFC3339)
		if text := rig.requireOneNotice(t); !strings.Contains(text, moved) {
			t.Errorf("the message %q does not name %s, the record's moved end", text, moved)
		}
		if ends := rig.handoverRecordEnds(t, gateRole); ends != moved {
			t.Errorf("role %s's handover record ends at %s after the pending pass; want the moved end %s", gateRole, ends, moved)
		}
		rig.requireHandoverPendingLines(t, rig.harness, "the listener", gateRole, 1)
	})

	t.Run("case: a mail check whose read stalls past its time limit counts and logs the pending line, which says the check did not finish", func(t *testing.T) {
		rig := newGateRig(t)
		countHandoversPending(rig.deps.delivery, rig.harness.metrics)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld})
		rig.stopReplaced(t, []string{gateHeldRole})
		releaseRoleThrough(t, rig.mux, rig.harness.registry, gateReplaced, gateHeldRole, replacedProcess)
		rig.forgetKnownRecord(t, gateReplaced)
		token := rig.personToken(gateClaimant, gatePerson)
		rig.registerOn(t, token, gateClaimant)
		rig.requirePendingClaim(t, rig.claimOn(t, token), gateRole)

		cfg := *rig.deps.delivery
		bounds := newHeldBounds()
		cfg.clock = bounds
		cfg.takeoverFaults = &takeoverFaultHooks{}
		stalled := make(chan struct{}, 1)
		setTakeoverFaults(t, cfg, takeoverFaultSet{mailCheckRead: func(ctx context.Context, _ string) error {
			copiesSignal(stalled)
			<-ctx.Done()
			return ctx.Err()
		}})
		swept := make(chan struct{})
		go func() {
			defer close(swept)
			sweepOnce(rig.ctx, cfg)
		}()
		testwait.Receive(t, "the pending pass's mail check to stall in its read", stalled)
		bounds.Advance(handoverMailCheckWindow)
		testwait.Receive(t, "the sweep to end once the mail check's time limit passed", swept)

		rig.requireHandoverPendingLinesSaying(t, rig.harness, "the listener", gateRole, mailCheckUnfinished, 1)
	})

	t.Run("case: a pending pass after the record's life finishes the record, and pages and tells nobody", func(t *testing.T) {
		rig := newGateRig(t)
		countHandoversPending(rig.deps.delivery, rig.harness.metrics)
		setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: gateClaimDrainHeld})
		rig.stopReplaced(t, []string{gateHeldRole})
		releaseRoleThrough(t, rig.mux, rig.harness.registry, gateReplaced, gateHeldRole, replacedProcess)
		rig.forgetKnownRecord(t, gateReplaced)
		token := rig.personToken(gateClaimant, gatePerson)
		rig.registerOn(t, token, gateClaimant)
		claimed := time.Now()
		t.Cleanup(rig.listenerClock.unpin)
		rig.listenerClock.pin(claimed)
		rig.requirePendingClaim(t, rig.claimOn(t, token), gateRole)

		rig.listenerClock.pin(claimed.Add(handoverRecordLife + time.Minute))
		rig.sweepPass()

		if record, ok := rig.handoverRecordOf(t, gateRole); !ok || !record.Finished {
			t.Errorf("role %s's handover record after the pass past its life = %+v (found %t); want it finished", gateRole, record, ok)
		}
		rig.requireHandoverPendingLines(t, rig.harness, "the listener", gateRole, 0)
		if notices := rig.envoyNotices(t, gateClaimant); len(notices) != 0 {
			t.Errorf("%s's own subject holds %d messages from envoy, %v, after the pass that finished the record; want none", gateClaimant, len(notices), notices)
		}
	})

	t.Run("case: the successor is sent the same one message whatever the replaced session's subject holds, but for its time and that session's id", func(t *testing.T) {
		rig := newGateRig(t)
		rows := []struct {
			replaced, successor, role string
			stores                    func(t *testing.T, replaced string)
		}{
			{replaced: "ses_gate_told_mail", successor: "ses_gate_told_mail_successor", role: "gate-told-mail", stores: func(t *testing.T, replaced string) {
				rig.sendDirect(t, replaced, "dispatch", "an unread message to "+replaced)
			}},
			{replaced: "ses_gate_told_empty", successor: "ses_gate_told_empty_successor", role: "gate-told-empty", stores: func(*testing.T, string) {}},
			{replaced: "ses_gate_told_uncopied", successor: "ses_gate_told_uncopied_successor", role: "gate-told-uncopied", stores: func(t *testing.T, replaced string) {
				rig.storeUncopied(t, replaced)
			}},
		}
		for _, row := range rows {
			row.stores(t, row.replaced)
			token := rig.personToken(row.successor, gatePerson)
			rig.registerOn(t, token, row.successor)
			if warnings := rig.claimNaming(t, token, row.successor, row.role, row.replaced); !slices.ContainsFunc(warnings, func(warning string) bool { return strings.Contains(warning, row.replaced) }) {
				t.Fatalf("the claim of %s naming %s was answered %q; want a warning that its handover is pending", row.role, row.replaced, warnings)
			}
			rig.awaitHandoverIdle(t, row.role)
		}
		rig.sweepPass()

		var first string
		for _, row := range rows {
			text := strings.ReplaceAll(utcTimes.ReplaceAllString(rig.requireOneNoticeOf(t, row.successor, row.replaced), "<time>"), row.replaced, "<replaced>")
			if first == "" {
				first = text
			}
			if text != first {
				t.Errorf("the message to %s, whose replaced session %s's subject holds what its row stored, is %q; want %q, the same for every row", row.successor, row.replaced, text, first)
			}
		}
	})
}

func TestControllerReceivesServingDispatchMail(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"takeover", "relay", "duplicate replay"} {
		t.Run(route, func(t *testing.T) {
			rig := newGateRig(t)
			role := contracts.ControllerRoleToken("acme")
			recipient, previous := gateClaimant, ""
			takeover := strings.HasSuffix(route, "takeover")
			if takeover {
				old := rig.registerReplaced(t)
				grantRoleClaim(t, rig.mux, gateReplaced, role, replacedProcess, false)
				rig.stopRegistered(t, old)
				recipient, previous = gateReplaced, gateReplaced
			}
			standIn := startCopiesStandIn(t, rig.url, gateClaimant, func(frame relayedFrame) []string {
				if frame.item.Source == "dispatch" {
					var wire map[string]json.RawMessage
					if err := json.Unmarshal(frame.msg.Data, &wire); err != nil || string(wire["dispatch_deliberate"]) != "true" ||
						wire["controller_delivery"] != nil || frame.msg.Header.Get(bus.ControllerDeliveryEpochHeader) != "" {
						t.Errorf("historical event %s reached the session without the deliberate wire marker or with an admission epoch", frame.item.EventID)
						return nil
					}
				}
				return answerDone(frame)
			})
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			if !takeover {
				rig.claimNaming(t, token, gateClaimant, role, "")
			}

			payload, key := servingDispatchAside(t, recipient, "")
			body := contracts.Message{Source: "dispatch", Text: "Please take this manuscript.", Payload: payload}
			item := contracts.AgentSendEnvelope(recipient, key, body)
			client := rig.harness.client
			ctx := testwait.Context(t)
			ack, err := storeServingDispatchSend(t, client, item)
			if err != nil || ack.Duplicate || ack.Sequence == 0 {
				t.Fatalf("store serving Dispatch send: acknowledgement %+v, error %v", ack, err)
			}
			if stored, err := client.NextStoredMessage(ctx, item.Topic, ack.Sequence); err != nil ||
				stored.Sequence != ack.Sequence || stored.MsgID != bus.KeyedMsgID(item, item.Topic) ||
				!slices.Equal(stored.Data, marshalListenerEnvelope(t, item)) {
				t.Fatalf("read serving Dispatch send at %d: sequence %d, message ID %q, error %v", ack.Sequence, stored.Sequence, stored.MsgID, err)
			}

			var duplicateID string
			switch route {
			case "takeover":
				rig.claimNaming(t, token, gateClaimant, role, previous)
				rig.sweepPass()
			case "duplicate replay":
				retry := contracts.AgentSendEnvelope(recipient, key, body)
				duplicateID = retry.EventID
				duplicate, err := storeServingDispatchSend(t, client, retry)
				if err != nil || !duplicate.Duplicate || duplicate.Sequence != ack.Sequence {
					t.Fatalf("replay serving Dispatch send: acknowledgement %+v, error %v, original sequence %d", duplicate, err, ack.Sequence)
				}
			}
			received := rig.watch(t, standIn, gateClaimant, role)
			rig.sweepPass()
			for eventID, count := range rig.watch(t, standIn, gateClaimant, role) {
				received[eventID] += count
			}
			if got := received[item.EventID]; got != 1 {
				t.Errorf("controller received serving Dispatch event %s %d times, want one; all received: %v", item.EventID, got, received)
			}
			if got := rig.handedOverCopies(t, gateClaimant, item.EventID); got != 1 {
				t.Errorf("controller subject holds %d copies of %s, want one", got, item.EventID)
			}
			if duplicateID != "" && received[duplicateID] != 0 {
				t.Errorf("controller received the duplicate Dispatch event %s", duplicateID)
			}
		})
	}
}

func storeServingDispatchSend(t *testing.T, client *bus.Client, item contracts.Envelope) (*nats.PubAck, error) {
	t.Helper()
	return client.JS().PublishMsg(&nats.Msg{
		Subject: item.Topic,
		Data:    marshalListenerEnvelope(t, item),
		Header:  nats.Header{nats.MsgIdHdr: {bus.KeyedMsgID(item, item.Topic)}, nats.ExpectedStreamHdr: {bus.Stream}},
	}, nats.Context(testwait.Context(t)))
}

func servingDispatchAside(t *testing.T, recipient, issue string) (*string, string) {
	t.Helper()
	messageID := uuid.NewString()
	event := map[string]any{
		"type":    "message.created",
		"actor":   map[string]string{"kind": "user", "id": "test-author"},
		"payload": map[string]string{"id": messageID, "target": "session:" + recipient, "body": "Please take this manuscript."},
	}
	if issue != "" {
		event["issue_key"] = issue
	}
	frame, err := json.Marshal(map[string]any{
		"event": event, "delivery": map[string]any{"attempt": 1, "mode": "aside"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return new(string(frame)), messageID + ":aside"
}

func TestControllerRecordsAnAmbiguousServingDispatchCopy(t *testing.T) {
	t.Parallel()
	for _, treatment := range []struct {
		name          string
		takeover      bool
		fail          bool
		shape         string
		deletedReader bool
	}{
		{"takeover", true, false, "issue", false},
		{"takeover without original reader", true, false, "issue", true},
		{"relay", false, false, "issue", false},
		{"re-keyed relay", false, false, "re-keyed", false},
		{"bare relay", false, false, "bare", false},
		{"takeover write failure", true, true, "issue", false},
		{"relay write failure", false, true, "issue", false},
	} {
		t.Run(treatment.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			rig := newGateRig(t)
			client := rig.harness.client
			db := migratedDispatchDatabase(t)
			positionHTTP, tokenFile := historicalPositionHTTPFixture(t, client)
			position := dispatchenvoy.New(positionHTTP.URL, dispatchenvoy.WithAccountTokenFile(tokenFile))
			serveKeptControllerDelivery(t, client, dispatchstore.NewControllerDeliveryGate(db.Pool).WithHistoricalMailPosition(position))
			if treatment.fail {
				_, err := db.Pool.Exec(ctx, `alter table public.historical_dispatch_mail add constraint custody_fixture_refusal check (false)`)
				require.NoError(t, err)
			}
			role := contracts.ControllerRoleToken("acme")
			recipient := gateClaimant
			if treatment.takeover {
				recipient = gateReplaced
				old := rig.registerReplaced(t)
				grantRoleClaim(t, rig.mux, gateReplaced, role, replacedProcess, false)
				rig.stopRegistered(t, old)
			}
			standIn := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personToken(gateClaimant, gatePerson)
			rig.registerOn(t, token, gateClaimant)
			if !treatment.takeover {
				rig.claimNaming(t, token, gateClaimant, role, "")
			}

			issue, author := "ACME-41", "test-author"
			payload, key := servingDispatchAside(t, recipient, issue)
			switch treatment.shape {
			case "re-keyed":
				issue = ""
				payload, key = servingDispatchAside(t, gateReplaced, "")
				key = "handover-" + key
			case "bare":
				issue, author, payload = "", "", nil
			}
			item := contracts.AgentSendEnvelope(recipient, key, contracts.Message{
				Source: "dispatch", Text: "Please take this manuscript.", Payload: payload,
			})
			ack, err := storeServingDispatchSend(t, client, item)
			require.NoError(t, err)
			require.False(t, ack.Duplicate)
			stored, err := client.NextStoredMessage(ctx, item.Topic, ack.Sequence)
			require.NoError(t, err)
			require.Equal(t, ack.Sequence, stored.Sequence)
			stream, err := client.HistoricalMailStreamFromLeader(ctx)
			require.NoError(t, err)
			var later contracts.Envelope
			if treatment.takeover {
				if treatment.deletedReader {
					name, valid := bus.SessionConsumerName(gateReplaced)
					require.True(t, valid)
					require.NoError(t, client.JS().DeleteConsumer(bus.Stream, name, nats.Context(ctx)))
					resume, err := json.Marshal(bus.SessionResumeRecord{StreamID: stream.ID, Floor: stored.Sequence - 1})
					require.NoError(t, err)
					resumed, err := client.JS().Publish(bus.SessionResumeSubject(gateReplaced), resume, nats.Context(ctx))
					require.NoError(t, err)
					floor, err := client.ReadHistoricalMailboxFloor(ctx, stream.ID, gateReplaced, resumed.Sequence)
					require.NoError(t, err)
					require.Equal(t, "resume", floor.Source)
					require.Less(t, floor.AckFloor, stored.Sequence)
				}
				if !treatment.fail {
					payload, key := servingDispatchAside(t, gateReplaced, "")
					later = contracts.AgentSendEnvelope(gateReplaced, key, contracts.Message{
						Source: "dispatch", Text: "Continue with the next manuscript.", Payload: payload,
					})
					_, err = storeServingDispatchSend(t, client, later)
					require.NoError(t, err)
				}
				rig.claimNaming(t, token, gateClaimant, role, gateReplaced)
			}
			rig.sweepPass()
			if treatment.fail {
				testwait.Eventually(t, "Dispatch reaches the rejected custody table write", func() bool {
					return strings.Contains(rig.harness.logs.String(), "custody_fixture_refusal")
				})
			} else if treatment.deletedReader {
				testwait.Eventually(t, "the missing-reader refusal to reach takeover", func() bool {
					return strings.Contains(rig.harness.logs.String(), "UNKNOWN: historical mail")
				})
			} else {
				testwait.Eventually(t, "Dispatch records the exact ambiguous message", func() bool {
					var exists bool
					return db.Pool.QueryRow(ctx, `select exists (select from public.historical_dispatch_mail where stream_id = $1 and stream_sequence = $2)`,
						stream.ID, stored.Sequence).Scan(&exists) == nil && exists
				})
			}
			seen := rig.watch(t, standIn, gateClaimant, role)
			require.Zero(t, seen[item.EventID])
			if treatment.deletedReader {
				require.Zero(t, seen[later.EventID], "takeover must hold the cursor at the unconfirmed original")
			} else if later.EventID != "" {
				require.Equal(t, 1, seen[later.EventID], "takeover must continue past the durably quarantined copy")
				takeover, _, err := client.ReadHistoricalTakeover(ctx, bus.HandoverSubject(role, gateReplaced, gateClaimant))
				require.NoError(t, err)
				require.Greater(t, takeover.Record.Next, stored.Sequence)
				require.Zero(t, takeover.Record.RefusedDirectFrom, "the live reader proved the original was pending")
				var quarantined bool
				require.NoError(t, db.Pool.QueryRow(ctx, `
					select quarantined_at is not null from public.historical_dispatch_mail
					where stream_id = $1 and stream_sequence = $2`, stream.ID, stored.Sequence).Scan(&quarantined))
				require.True(t, quarantined)
			}
			wantStoredAtClaimant := 1
			if treatment.takeover {
				wantStoredAtClaimant = 0
			}
			require.Equal(t, wantStoredAtClaimant, rig.handedOverCopies(t, gateClaimant, item.EventID))
			retained, err := client.StoredCopyAt(ctx, stored.Sequence)
			require.NoError(t, err)
			require.Equal(t, stored.Subject, retained.Subject)
			require.Equal(t, stored.Data, retained.Data)
			require.Equal(t, stored.HeaderBlock, retained.HeaderBlock)
			var eventID, savedIssue, savedAuthor, subject string
			var storedAt time.Time
			var epoch, nanos int64
			var body, header []byte
			err = db.Pool.QueryRow(ctx, `
				select event_id, issue_key, author, subject, stream_epoch, stored_at, stored_at_nanos, data, header_block
				from public.historical_dispatch_mail where stream_id = $1 and stream_sequence = $2`,
				stream.ID, stored.Sequence).Scan(&eventID, &savedIssue, &savedAuthor, &subject, &epoch, &storedAt, &nanos, &body, &header)
			if treatment.fail || treatment.deletedReader {
				require.ErrorIs(t, err, pgx.ErrNoRows)
				if treatment.takeover {
					takeover, _, err := client.ReadHistoricalTakeover(ctx, bus.HandoverSubject(role, gateReplaced, gateClaimant))
					require.NoError(t, err)
					require.False(t, takeover.Record.Finished)
					require.LessOrEqual(t, takeover.Record.Next, stored.Sequence)
					require.LessOrEqual(t, takeover.Record.AutomaticNext, stored.Sequence)
				} else {
					state, err := rig.consumers.Info(ctx, recipient)
					require.NoError(t, err)
					require.Less(t, state.AckFloor.Stream, stored.Sequence)
					require.Positive(t, state.NumAckPending)
					_, err = db.Pool.Exec(ctx, `alter table public.historical_dispatch_mail drop constraint custody_fixture_refusal`)
					require.NoError(t, err)
					testwait.Eventually(t, "the relay to quarantine and acknowledge the redelivered historical copy", func() bool {
						current, err := rig.consumers.Info(ctx, recipient)
						if err != nil || current.AckFloor.Stream < stored.Sequence {
							return false
						}
						var quarantined bool
						return db.Pool.QueryRow(ctx, `
							select quarantined_at is not null from historical_dispatch_mail
							where stream_id = $1 and stream_sequence = $2`, stream.ID, stored.Sequence).Scan(&quarantined) == nil && quarantined
					})
					require.Zero(t, rig.watch(t, standIn, gateClaimant, role)[item.EventID])
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, []string{item.EventID, issue, author, item.Topic}, []string{eventID, savedIssue, savedAuthor, subject})
			require.Equal(t, stream.Epoch, epoch)
			require.True(t, stored.Time.Equal(storedAt.Add(time.Duration(nanos))))
			require.Equal(t, stored.Data, body)
			require.Equal(t, stored.HeaderBlock, header)
		})
	}
}

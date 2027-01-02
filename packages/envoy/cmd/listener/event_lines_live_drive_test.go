package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *linesRun) drive(t *testing.T) {
	t.Helper()
	var kept linesKept
	r.gap(t, func() { kept = r.keptWithNoHolder(t) })
	r.sessionOutcomes(t)
	r.handoverReceipt(t)
	r.keptCopies(t, kept)
	r.roleRecipients(t)
	r.limited(t)
	r.releasedClaim(t)
	r.webhooks(t)
	r.deregistrations(t)
	r.handoff(t)
	r.settle(t)
}

func (r *linesRun) gap(t *testing.T, meanwhile func()) {
	t.Helper()
	const id = "ses_lines_gap"
	var answer atomic.Bool
	control := r.listener.Control
	stand := r.standIn(t, id, sessionRecipient(id), func(f listenertest.Frame) []string {
		if answer.Load() {
			return listenertest.Done(f)
		}
		return nil
	})
	hold := control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	subject := contracts.LegacyAgentSubject(id)
	m0 := storeFor(t, r.publisher, subject, linesBody+"gap m0")
	nextOf(t, stand, "gap m0")
	nextOf(t, stand, "gap m0")
	m1 := storeFor(t, r.publisher, subject, linesBody+"gap m1")
	m2 := r.store(t, subject, "gap m2", sessionRecipient(id))
	first := streamFirstSeq(t, r.publisher)
	awaitDurableDelivered(t, r.publisher, m1)
	durable, err := r.publisher.JS().ConsumerInfo(bus.Stream, bus.ListenerDurable(linesMachine), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the listener's durable: %v", err)
	}
	r.ledger.mu.Lock()
	r.ledger.deletedAcked = map[string]int{}
	for seq := first; seq <= m1; seq++ {
		if seq == m0 || seq == m1 {
			continue
		}
		if m, err := r.publisher.JS().GetMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err == nil && m.Time.After(durable.Created) {
			r.ledger.deletedAcked[eventline.SubjectFamily(m.Subject)]++
		}
	}
	r.ledger.deleted = append(r.ledger.deleted, m0, m1)
	r.ledger.mu.Unlock()
	for seq := first; seq <= m1; seq++ {
		if err := r.publisher.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete sequence %d: %v", seq, err)
		}
	}
	meanwhile()
	control.AwaitReached(t, 0, hold)
	answer.Store(true)
	control.Release(t, hold.ID)
	if frame := nextOf(t, stand, "gap m2"); frame.Msg.Header.Get(bus.RelayHeaderGap) != "true" {
		t.Fatalf("m2 carries Envoy-Gap %q, want true", frame.Msg.Header.Get(bus.RelayHeaderGap))
	}
	awaitConsumerFloor(t, r.publisher, id, m2)
	stepPresence(t, control)
	r.many(linesMany{session: id, outcome: "gap", messages: 1})
	r.many(linesMany{session: id, outcome: "expired", reason: "stream_removed", messages: 1})
}

func awaitDurableDelivered(t *testing.T, publisher *bus.Client, seq uint64) {
	t.Helper()
	testwait.Until(t, "the listener's durable to take every message through "+strconv.FormatUint(seq, 10), func() (string, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.ListenerDurable(linesMachine), natsgo.Context(testwait.Context(t)))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivered %d", info.Delivered.Stream), info.Delivered.Stream >= seq
	})
}

func awaitConsumerFloor(t *testing.T, publisher *bus.Client, session string, seq uint64) {
	t.Helper()
	testwait.Until(t, session+"'s consumer to acknowledge through "+strconv.FormatUint(seq, 10), func() (string, bool) {
		info := sessionConsumerInfo(t, publisher, session)
		return fmt.Sprintf("floor %d, pending acks %d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= seq && info.NumAckPending == 0
	})
}

func (r *linesRun) sessionOutcomes(t *testing.T) {
	t.Helper()
	const id = "ses_lines_session"
	recipient := sessionRecipient(id)
	nakked := map[uint64]bool{}
	var mu sync.Mutex
	stand := r.standIn(t, id, recipient, func(f listenertest.Frame) []string {
		data := string(f.Msg.Data)
		switch {
		case strings.Contains(data, "session silent"):
			return nil
		case strings.Contains(data, "session nak"):
			seq, _ := strconv.ParseUint(f.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
			mu.Lock()
			defer mu.Unlock()
			if !nakked[seq] {
				nakked[seq] = true
				return []string{bus.RelayReplyNak}
			}
		}
		return listenertest.Done(f)
	}, linesTeam)
	subject := contracts.LegacyAgentSubject(id)
	done := r.store(t, subject, "session done", recipient)
	nextOf(t, stand, "session done")
	r.ledger.mu.Lock()
	r.ledger.durableAcked = done
	r.ledger.mu.Unlock()
	nak := r.store(t, subject, "session nak", recipient)
	nextOf(t, stand, "session nak")
	nextOf(t, stand, "session nak")
	awaitConsumerFloor(t, r.publisher, id, nak)
	r.tooLarge(t, subject, recipient)
	marker := r.store(t, subject, "session after the refused frame", recipient)
	nextOf(t, stand, "session after the refused frame")
	awaitConsumerFloor(t, r.publisher, id, marker)
	r.publish(t, sharedToken(), linesTeam, "agent", id, "session team", http.StatusOK, nil)
	own := nextOf(t, stand, "session team")
	seq, _ := strconv.ParseUint(own.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	r.ledger.caused(seq, recipient)
	r.ledger.mu.Lock()
	r.ledger.ownPublish = seq
	r.ledger.mu.Unlock()
	awaitConsumerFloor(t, r.publisher, id, seq)
	silent := r.store(t, subject, "session silent", recipient)
	nextOf(t, stand, "session silent")
	nextOf(t, stand, "session silent")
	awaitMinuteSegment(t)
	second := r.store(t, subject, "session silent 2", recipient)
	third := r.store(t, subject, "session silent 3", recipient)
	r.ledger.mu.Lock()
	r.ledger.unconfirmed = []uint64{silent, second, third}
	r.ledger.mu.Unlock()
	testwait.Until(t, "the session's consumer to owe three messages before its clean stop", func() (string, bool) {
		info := sessionConsumerInfo(t, r.publisher, id)
		return fmt.Sprintf("pending %d, pending acks %d", info.NumPending, info.NumAckPending),
			info.NumPending+uint64(info.NumAckPending) == 3
	})
	pair := r.minutePair(t, id, second, third)
	r.deregister(t, sharedToken(), id, "", http.StatusOK, "deleted", "session", true)
	r.many(linesMany{session: id, outcome: "expired", reason: "session_gone", messages: 3})
	awaitLinesConsumerGone(t, r.publisher, id)
	r.deregister(t, sharedToken(), id, "", http.StatusOK, "deleted", "session", false)
	r.endPair(t, pair)
}

const linesMinuteSegment = 5 * time.Second

func awaitMinuteSegment(t *testing.T) {
	t.Helper()
	if left := time.Until(time.Now().UTC().Truncate(time.Minute).Add(time.Minute)); left < linesMinuteSegment {
		timer := time.NewTimer(left)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-testwait.Context(t).Done():
			t.Fatal("the test ended before the next minute began")
		}
	}
}

type linesPair struct {
	a, b         string
	holdA, holdB listenertest.Hold
}

func (r *linesRun) minutePair(t *testing.T, silent string, silentSeqs ...uint64) linesPair {
	t.Helper()
	p := linesPair{a: "ses_lines_minute_a", b: "ses_lines_minute_b"}
	p.holdA = r.heldSession(t, p.a)
	read := r.selectRead(t)
	p.holdB = r.heldSession(t, p.b)
	seq := storeFor(t, r.publisher, linesMinuteTeam, linesBody+"minute pair")
	r.ledger.caused(seq, sessionRecipient(p.a))
	r.ledger.mu.Lock()
	r.ledger.unconfirmed = append(r.ledger.unconfirmed, seq)
	r.ledger.mu.Unlock()

	created := map[string]time.Time{}
	for _, c := range read.rows {
		created[c.Name] = c.Created
	}
	consumerOf := func(session string) string {
		name, _ := bus.SessionConsumerName(session)
		return name
	}
	if _, ok := created[consumerOf(silent)]; !ok {
		t.Fatalf("UNKNOWN: the selected read holds no consumer of %s, whose owed messages it must count", silent)
	}
	madeA, ok := created[consumerOf(p.a)]
	if !ok {
		t.Fatalf("UNKNOWN: the selected read holds no consumer of %s", p.a)
	}
	if _, ok := created[consumerOf(p.b)]; ok {
		t.Fatalf("UNKNOWN: the selected read already holds %s's consumer", p.b)
	}
	storedAt := func(seq uint64) time.Time {
		stored, err := r.publisher.JS().GetMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read message %d back: %v", seq, err)
		}
		return stored.Time
	}
	minute := read.at.Truncate(time.Minute)
	times := map[string]time.Time{"A's consumer": madeA, "B's consumer": sessionConsumerInfo(t, r.publisher, p.b).Created,
		"the message": storedAt(seq)}
	for _, silentSeq := range silentSeqs {
		times[fmt.Sprintf("%s's message %d", silent, silentSeq)] = storedAt(silentSeq)
	}
	for what, at := range times {
		if !at.UTC().Truncate(time.Minute).Equal(minute) {
			t.Fatalf("UNKNOWN: %s at %s is not in the selected read's minute %s", what, at.UTC(), minute)
		}
	}
	return p
}

func (r *linesRun) heldSession(t *testing.T, session string) listenertest.Hold {
	t.Helper()
	hold := r.listener.Control.Arm(t, barrierRelayBeforePull, listenertest.Selector{SessionID: session})
	r.recordingStandIn(t, session, sessionRecipient(session), func(listenertest.Frame) []string { return nil })
	mark := r.listener.Control.Seq(t)
	r.register(t, session, consumerRegistration(session, "epoch-1", linesMinuteTeam))
	r.listener.Control.AwaitReached(t, mark, hold)
	return hold
}

func (r *linesRun) endPair(t *testing.T, p linesPair) {
	t.Helper()
	for _, session := range []string{p.a, p.b} {
		r.deregister(t, sharedToken(), session, "", http.StatusOK, "deleted", "session", true)
		r.many(linesMany{session: session, outcome: "expired", reason: "session_gone", messages: 1})
		awaitLinesConsumerGone(t, r.publisher, session)
	}
	r.listener.Control.Release(t, p.holdA.ID)
	r.listener.Control.Release(t, p.holdB.ID)
}

func (r *linesRun) handoverReceipt(t *testing.T) {
	t.Helper()
	const id = "ses_lines_handover"
	recipient := sessionRecipient(id)
	control := r.listener.Control
	var answer atomic.Bool
	stand := r.standIn(t, id, recipient, func(f listenertest.Frame) []string {
		if answer.Load() {
			return listenertest.Done(f)
		}
		return nil
	})
	hold := control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	seq := r.store(t, contracts.LegacyAgentSubject(id), "handover", recipient)
	nextOf(t, stand, "handover")
	newStart := control.Arm(t, barrierRelayAfterRestartBeforePull, listenertest.Selector{SessionID: id})
	mark := control.Seq(t)
	registerAnswer(t, r.listener.Port, consumerRegistration(id, "epoch-2"))
	control.AwaitReached(t, mark, hold)
	control.Release(t, hold.ID)
	started := control.AwaitReached(t, mark, newStart)
	if started.Boundary == nil || started.Boundary.Created || started.Boundary.LastSeq < seq {
		t.Fatalf("UNKNOWN: %s's new run reported %+v, want the consumer kept and a boundary at or above %d", id, started.Boundary, seq)
	}
	answer.Store(true)
	control.Release(t, newStart.ID)
	if got := nextOf(t, stand, "handover").Msg.Header.Get(bus.RelayHeaderStreamSeq); got != strconv.FormatUint(seq, 10) {
		t.Fatalf("UNKNOWN: %s's new run framed stream sequence %s, want the handed-over %d", id, got, seq)
	}
	r.ledger.mu.Lock()
	r.ledger.handovers = append(r.ledger.handovers, linesReceipt{recipient, seq})
	r.ledger.mu.Unlock()
	awaitConsumerFloor(t, r.publisher, id, seq)
}

func awaitLinesConsumerGone(t *testing.T, publisher *bus.Client, session string) {
	t.Helper()
	testwait.Until(t, session+"'s consumer to be deleted", func() (string, bool) {
		name, _ := bus.SessionConsumerName(session)
		_, err := publisher.JS().ConsumerInfo(bus.Stream, name, natsgo.Context(testwait.Context(t)))
		return fmt.Sprint(err), err != nil
	})
}

func (r *linesRun) roleRecipients(t *testing.T) {
	t.Helper()
	const holder, silent = "ses_lines_holder", "ses_lines_silent_holder"
	nakked := atomic.Bool{}
	stand := r.standIn(t, holder, roleRecipient(linesRole), func(f listenertest.Frame) []string {
		if strings.Contains(string(f.Msg.Data), "role nak") && nakked.CompareAndSwap(false, true) {
			return []string{bus.RelayReplyNak}
		}
		return listenertest.Done(f)
	})
	r.claim(t, holder, linesRole)
	forward := func(text string) {
		frame := nextOf(t, stand, text)
		seq, _ := strconv.ParseUint(frame.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
		r.ledger.caused(seq, roleRecipient(linesRole))
		awaitConsumerFloor(t, r.publisher, holder, seq)
	}
	const sender, shared, core = "ses_lines_role_sender", "ses_lines_shared_sender", "ses_lines_core_sender"
	r.publish(t, r.sessionToken(sender), contracts.RoleTopicPrefix+linesRole, "agent", sender, "role from a session", http.StatusOK,
		&linesRoleSend{"publish", linesRole, "session", sender})
	forward("role from a session")
	r.publish(t, r.daemonToken(), contracts.RoleTopicPrefix+linesRole, "agent", "", "role from the daemon", http.StatusOK,
		&linesRoleSend{"publish", linesRole, "daemon", ciphertoken.LegionDaemonSessionPrefix + linesProject})
	forward("role from the daemon")
	r.publish(t, projectedToken(r.dispatch), contracts.RoleTopicPrefix+linesRole, "agent", "", "role from dispatch", http.StatusOK,
		&linesRoleSend{"publish", linesRole, "dispatch", linesDispatch})
	forward("role from dispatch")
	r.publish(t, projectedToken(r.service), contracts.RoleTopicPrefix+linesRole, "agent", "", "role from a service", http.StatusOK,
		&linesRoleSend{"publish", linesRole, "service", linesService})
	forward("role from a service")
	r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesRole, "agent", shared, "role under the shared token", http.StatusOK,
		&linesRoleSend{"publish", linesRole, "shared_token", shared})
	forward("role under the shared token")
	item := newEnvelope("agent", contracts.RoleTopicPrefix+linesRole, linesBody+"role on the core lane")
	item.SourceSession = core
	publish(t, r.publisher, item)
	r.roleSent(linesRoleSend{"core_lane", linesRole, "core_unverified", core})
	forward("role on the core lane")
	r.must(t, projectedToken(r.dispatch), http.MethodPost, "/v1/messages/send", map[string]any{
		"target_session": "ses_lines_not_the_holder", "role": linesRole, "source": "dispatch", "message": linesBody + "role marked send",
	}, http.StatusAccepted)
	r.roleSent(linesRoleSend{"send", linesRole, "dispatch", linesDispatch})
	forward("role marked send")
	r.must(t, projectedToken(r.dispatch), http.MethodPost, "/v1/messages/send", map[string]any{
		"target_session": holder, "role": linesRole, "source": "dispatch", "message": linesBody + "role marked send to its holder",
	}, http.StatusOK)
	forward("role marked send to its holder")
	for _, refused := range []struct {
		method  string
		message any
		want    int
	}{
		{http.MethodGet, linesBody + "role by a wrong method", http.StatusMethodNotAllowed},
		{http.MethodPost, 7, http.StatusBadRequest},
	} {
		r.must(t, sharedToken(), refused.method, "/v1/messages/publish", map[string]any{
			"topic": contracts.RoleTopicPrefix + linesRole, "source": "agent", "source_session": shared, "message": refused.message,
		}, refused.want)
	}
	nak := r.storeRoleMarked(t, holder, linesRole, "role nak", 0)
	nextOf(t, stand, "role nak")
	nextOf(t, stand, "role nak")
	awaitConsumerFloor(t, r.publisher, holder, nak)
	r.storeRoleMarked(t, holder, linesRole, "role too large", int(r.publisher.Conn.MaxPayload())-64)
	marker := r.storeRoleMarked(t, holder, linesRole, "role after the refused frame", 0)
	nextOf(t, stand, "role after the refused frame")
	awaitConsumerFloor(t, r.publisher, holder, marker)

	silentStand := r.standIn(t, silent, roleRecipient(linesSilentRole), listenertest.Nothing)
	r.claim(t, silent, linesSilentRole)
	r.storeRoleMarked(t, silent, linesSilentRole, "role silent", 0)
	nextOf(t, silentStand, "role silent")
	nextOf(t, silentStand, "role silent")
	r.deregister(t, sharedToken(), silent, "", http.StatusOK, "deleted", "session", true)
	r.many(linesMany{session: silent, outcome: "expired", reason: "session_gone", messages: 1})
	awaitLinesConsumerGone(t, r.publisher, silent)
}

type linesKept struct {
	sender string
	stand  *listenertest.StandIn
	until  time.Time
}

func (r *linesRun) keptWithNoHolder(t *testing.T) linesKept {
	t.Helper()
	const sender = "ses_lines_kept_sender"
	stand := r.standIn(t, sender, sessionRecipient(sender), listenertest.Done)
	var kept struct {
		Kept      bool  `json:"kept"`
		KeptUntil int64 `json:"kept_until"`
	}
	answer := r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesUnheldRole, "agent", sender, "kept with no holder", http.StatusAccepted,
		&linesRoleSend{"publish", linesUnheldRole, "shared_token", sender})
	if err := json.Unmarshal([]byte(answer), &kept); err != nil || !kept.Kept {
		t.Fatalf("the publish to a role with no holder was not kept: %s (%v)", answer, err)
	}
	return linesKept{sender: sender, stand: stand, until: time.UnixMilli(kept.KeptUntil)}
}

func (r *linesRun) keptCopies(t *testing.T, kept linesKept) {
	t.Helper()
	const keptSender, lateHolder, keptHolder = "ses_lines_kept_forward_sender", "ses_lines_late_holder", "ses_lines_kept_holder"
	lateStand := r.standIn(t, lateHolder, roleRecipient(linesUnheldRole), listenertest.Done)
	keptStand := r.standIn(t, keptHolder, roleRecipient(linesKeptRole), listenertest.Done)
	r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesKeptRole, "agent", keptSender, "kept then forwarded", http.StatusAccepted,
		&linesRoleSend{"publish", linesKeptRole, "shared_token", keptSender})
	r.claim(t, keptHolder, linesKeptRole)
	frame := nextOf(t, keptStand, "kept then forwarded")
	seq, _ := strconv.ParseUint(frame.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	r.ledger.caused(seq, roleRecipient(linesKeptRole))
	awaitConsumerFloor(t, r.publisher, keptHolder, seq)
	timer := time.NewTimer(time.Until(kept.until.Add(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-testwait.Context(t).Done():
		t.Fatal("the kept copy's window outlasted the test")
	}
	r.claim(t, lateHolder, linesUnheldRole)
	dead := nextOf(t, kept.stand, "")
	deadSeq, _ := strconv.ParseUint(dead.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	r.ledger.caused(deadSeq, sessionRecipient(kept.sender))
	awaitConsumerFloor(t, r.publisher, kept.sender, deadSeq)
	copySeq := keptCopySeq(t, r.publisher, linesUnheldRole)
	r.ledger.caused(copySeq, roleRecipient(linesUnheldRole))
	r.ledger.mu.Lock()
	r.ledger.keptExpired, r.ledger.deadLetter = copySeq, deadSeq
	r.ledger.mu.Unlock()
	if got := lateStand.Frames(); got != 0 {
		t.Errorf("the role's late holder received %d frames of the expired copy, want none", got)
	}
}

func keptCopySeq(t *testing.T, publisher *bus.Client, role string) uint64 {
	t.Helper()
	var seqs []uint64
	for _, m := range readStream(t, publisher) {
		if eventline.SubjectFamily(m.Subject) != "envoy_kept" || !strings.Contains(string(m.Data), contracts.RoleTopicPrefix+role) {
			continue
		}
		seqs = append(seqs, m.Sequence)
	}
	if len(seqs) != 1 {
		t.Fatalf("UNKNOWN: role %s's kept lane holds copies at %v, want one", role, seqs)
	}
	return seqs[0]
}

func readStream(t *testing.T, publisher *bus.Client) []*natsgo.RawStreamMsg {
	t.Helper()
	info, err := publisher.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	var messages []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq && info.State.Msgs > 0; seq++ {
		m, err := publisher.JS().GetMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t)))
		if err != nil {
			continue
		}
		messages = append(messages, m)
	}
	return messages
}

func (r *linesRun) limited(t *testing.T) {
	t.Helper()
	const sender = "ses_lines_limited"
	r.publish(t, sharedToken(), linesUnfollowed, "agent", sender, "limited first", http.StatusOK, nil)
	r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesRole, "agent", sender, "limited role", http.StatusTooManyRequests,
		&linesRoleSend{"publish", linesRole, "shared_token", sender})
}

func (r *linesRun) releasedClaim(t *testing.T) {
	t.Helper()
	const id = "ses_lines_released"
	r.standIn(t, id, sessionRecipient(id), listenertest.Done)
	r.claim(t, id, linesReleasedRole)
	sent := time.Now().UTC()
	r.must(t, sharedToken(), http.MethodDelete, "/v1/interests/"+id, nil, http.StatusNoContent)
	r.ledger.heldChanged(sent, -1)
}

func (r *linesRun) webhook(t *testing.T, route string, headers map[string]string, body string, want int, line *linesWebhook) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.listener.URL+"/webhook/"+route, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	if status, answer := do(t, request); status != want {
		t.Fatalf("the %s delivery %s answered %d %s, want %d", route, body, status, answer, want)
	}
	if line != nil {
		line.bodyBytes = len(body)
		r.ledger.mu.Lock()
		r.ledger.webhooks = append(r.ledger.webhooks, *line)
		r.ledger.mu.Unlock()
	}
}

func (r *linesRun) github(t *testing.T, delivery, event, secret, body string, want int, line *linesWebhook) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	signature := hex.EncodeToString(mac.Sum(nil))
	r.ledger.mu.Lock()
	r.ledger.secrets = append(r.ledger.secrets, delivery, signature)
	r.ledger.mu.Unlock()
	r.webhook(t, "github", map[string]string{
		"X-GitHub-Delivery": delivery, "X-GitHub-Event": event, "X-GitHub-Hook-ID": linesHook,
		"X-Hub-Signature-256": "sha256=" + signature,
	}, body, want, line)
}

func (r *linesRun) webhooks(t *testing.T) {
	t.Helper()
	comment := `{"action":"created","issue":{"number":7,"title":"` + linesBody + `issue"},"comment":{"id":70,"body":"` + linesBody +
		`comment","user":{"login":"lines-user","type":"User"}},"repository":{"name":"lines","full_name":"acme/lines","owner":{"login":"acme"}},` +
		`"sender":{"login":"lines-user","type":"User"}}`
	r.github(t, "11111111-1111-4111-8111-111111111111", "issue_comment", linesGitHubSecret, comment, http.StatusOK,
		&linesWebhook{route: "github", event: "issue_comment", action: "created", hook: linesHook, result: "stored"})
	r.github(t, "11111111-1111-4111-8111-111111111111", "issue_comment", linesGitHubSecret, comment, http.StatusOK,
		&linesWebhook{route: "github", event: "issue_comment", action: "created", hook: linesHook, result: "duplicate"})
	r.github(t, "22222222-2222-4222-8222-222222222222", "issue_comment", linesGitHubSecret, "{"+linesBody, http.StatusBadRequest,
		&linesWebhook{route: "github", event: "issue_comment", hook: linesHook, result: "refused"})
	ping := `{"zen":"` + linesBody + `ping","hook_id":1,"hook":{"type":"Repository","id":1,"config":{"content_type":"json","url":"` + linesHookURL + `"}}}`
	r.github(t, "33333333-3333-4333-8333-333333333333", "ping", linesGitHubSecret, ping, http.StatusOK,
		&linesWebhook{route: "github", event: "ping", hook: linesHook, result: "ignored"})
	r.github(t, "44444444-4444-4444-8444-444444444444", "issue_comment", "not-the-secret", comment, http.StatusUnauthorized, nil)
	checkRun := func(action, status, conclusion, stamp string) string {
		return `{"action":"` + action + `","check_run":{"id":600,"name":"build","status":"` + status + `","conclusion":` + conclusion +
			`,"started_at":"2026-12-22T00:00:00Z","completed_at":` + stamp + `,"head_sha":"` + strings.Repeat("a", 40) + `","app":{"id":15368},` +
			`"pull_requests":[{"number":42}]},"repository":{"name":"lines","full_name":"acme/lines","owner":{"login":"acme"}}}`
	}
	r.github(t, "55555555-5555-4555-8555-555555555555", "check_run", linesGitHubSecret, checkRun("created", "in_progress", "null", "null"), http.StatusOK,
		&linesWebhook{route: "github", event: "check_run", action: "created", hook: linesHook, result: "stored", observation: "new"})
	completed := checkRun("completed", "completed", `"success"`, `"2026-12-22T00:01:00Z"`)
	r.github(t, "66666666-6666-4666-8666-666666666666", "check_run", linesGitHubSecret, completed, http.StatusOK,
		&linesWebhook{route: "github", event: "check_run", action: "completed", hook: linesHook, result: "stored", observation: "change"})
	r.github(t, "77777777-7777-4777-8777-777777777777", "check_run", linesGitHubSecret, completed, http.StatusOK,
		&linesWebhook{route: "github", event: "check_run", action: "completed", hook: linesHook, result: "duplicate", observation: "redelivery"})

	slack := `{"type":"event_callback","event_id":"EvLINES1","team_id":"TLINES","event":{"type":"message","channel":"CLINES","user":"ULINES",` +
		`"text":"` + linesBody + `slack","ts":"1766361600.000100"}}`
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(linesSlackSecret))
	mac.Write([]byte("v0:" + stamp + ":" + slack))
	r.webhook(t, "slack", map[string]string{"X-Slack-Request-Timestamp": stamp, "X-Slack-Signature": "v0=" + hex.EncodeToString(mac.Sum(nil))},
		slack, http.StatusOK, &linesWebhook{route: "slack", event: "message", result: "stored"})
}

func (r *linesRun) deregistrations(t *testing.T) {
	t.Helper()
	const stopped, instance = "ses_lines_daemon_stopped", "ses_lines_instance"
	r.standIn(t, stopped, sessionRecipient(stopped), listenertest.Done)
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)
	r.deregister(t, r.daemonToken(), stopped, "if_not_registered_after="+now, http.StatusOK, "deleted", "daemon_clean_stop", true)
	awaitLinesConsumerGone(t, r.publisher, stopped)

	before := strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)
	body := map[string]any{"session_id": instance, "self_subscribed": true, "topics": []string{}, "client_instance_id": "instance-a",
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	listenertest.StartStandIn(t, testnats.Connect(t, r.uri), instance, listenertest.Done)
	r.register(t, instance, string(data))
	r.deregister(t, sharedToken(), instance, "client_instance_id=instance-b", http.StatusOK, "kept_another_instance", "session", false)
	r.deregister(t, sharedToken(), instance, "if_not_registered_after="+before, http.StatusOK, "kept_later_registration", "session", false)
	r.deregister(t, sharedToken(), instance, "if_not_registered_after=yesterday", http.StatusBadRequest, "refused", "session", false)
	r.deregister(t, r.sessionToken("ses_lines_other"), instance, "", http.StatusForbidden, "refused", "session", false)
}

func (r *linesRun) handoff(t *testing.T) {
	t.Helper()
	seq := storeFor(t, r.publisher, legionHandoffPrefix+linesProject+legionHandoffAgents+"ses_lines_handed", linesBody+"hand-off")
	r.ledger.mu.Lock()
	r.ledger.handoff = seq
	r.ledger.mu.Unlock()
}

func (r *linesRun) settle(t *testing.T) {
	t.Helper()
	r.listener.WaitForOutput(t, `"msg":"checks settlement published"`)
	durable := bus.ListenerDurable(linesMachine)
	checksSubject := contracts.GithubSubject("acme", "lines", "pr.42.checks")
	ctx := testwait.ReadingContext(t)
	var checksSeq uint64
	testwait.Until(t, "the GitHub checks settlement to be stored on "+checksSubject, func() (string, bool) {
		msg, err := r.publisher.JS().GetLastMsg(bus.Stream, checksSubject, natsgo.Context(ctx))
		if err != nil {
			return err.Error(), false
		}
		checksSeq = msg.Sequence
		return fmt.Sprintf("stored at stream sequence %d", checksSeq), true
	})
	ack := map[string]any{"durable": durable, "stream_seq": float64(checksSeq), "subject_family": "github", "outcome": "ack"}
	testwait.Until(t, fmt.Sprintf("the acknowledgment of GitHub checks settlement at stream sequence %d", checksSeq), func() (int, bool) {
		output := r.listener.Output.String()
		lines := listenerEventLines(t, output[:strings.LastIndexByte(output, '\n')+1])
		n := len(linesOf(lines, "envoy.durable_ack", ack))
		return n, n > 0
	})
	testwait.Until(t, "the listener's durable to acknowledge every message", func() (string, bool) {
		info, err := r.publisher.JS().ConsumerInfo(bus.Stream, durable, natsgo.Context(testwait.Context(t)))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("pending %d, pending acks %d, delivered %d", info.NumPending, info.NumAckPending, info.Delivered.Stream),
			info.NumPending == 0 && info.NumAckPending == 0
	})
	from := r.listener.Output.Len()
	testwait.Until(t, "the listener to write two marks after its durable acknowledged every message", func() (int, bool) {
		marks := strings.Count(r.listener.Output.String()[from:], `"event":"envoy.mark"`)
		return marks, marks >= 2
	})
}

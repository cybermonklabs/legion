package main

// The events l-v-listener-lines drives (event_lines_live_test.go), each of a kind of line, in the
// order the run drives them.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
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

// drive drives every event of the run, in order: the frame gap first, on the stream as the server
// made it.
func (r *linesRun) drive(t *testing.T) {
	t.Helper()
	r.gap(t)
	r.sessionOutcomes(t)
	r.roleRecipients(t)
	r.keptCopies(t)
	r.limited(t)
	r.releasedClaim(t)
	r.webhooks(t)
	r.deregistrations(t)
	r.handoff(t)
	r.settle(t)
}

// gap: the relay of session G pauses on m0 and its probe sends m0 again; m1 and m2 are stored and
// the stream's first messages through m1 are deleted, as l-v-delivery-outcomes' O6 does. The
// restart at the ack floor marks m2 with a gap, and the presence observer expires m0, a framed
// copy the stream removed: one gap line and one stream_removed line for G, of one message each.
func (r *linesRun) gap(t *testing.T) {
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
	// The listener stores messages of its own, its ready wake report first: once the durable has
	// taken each before the prefix through m1 goes, each has its one acknowledgement line, which
	// the stream read no longer shows.
	first := streamFirstSeq(t, r.publisher)
	awaitDurableDelivered(t, r.publisher, m1)
	r.ledger.mu.Lock()
	r.ledger.deletedAcked = map[string]int{}
	for seq := first; seq <= m1; seq++ {
		if seq == m0 || seq == m1 {
			continue
		}
		if m, err := r.publisher.JS().GetMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err == nil {
			if family := eventline.SubjectFamily(m.Subject); !slices.Contains(linesOwnLanes, family) {
				r.ledger.deletedAcked[family]++
			}
		}
	}
	r.ledger.deleted = append(r.ledger.deleted, m0, m1)
	r.ledger.mu.Unlock()
	for seq := first; seq <= m1; seq++ {
		if err := r.publisher.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete sequence %d: %v", seq, err)
		}
	}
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

// awaitDurableDelivered waits for the listener's durable to have taken every message through seq.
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

// awaitConsumerFloor waits for session's consumer to have every message through seq acknowledged.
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
	// The paused relay probes only the unanswered frame, so the other two messages stay owed
	// whether or not the relay frames them before the clean stop.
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
	r.readConsumerList(t)
	r.deregister(t, sharedToken(), id, "", http.StatusOK, "deleted", "session", true)
	r.many(linesMany{session: id, outcome: "expired", reason: "session_gone", messages: 3})
	awaitLinesConsumerGone(t, r.publisher, id)
	r.deregister(t, sharedToken(), id, "", http.StatusOK, "deleted", "session", false)
}

// awaitLinesConsumerGone waits for session's consumer to be deleted, which the clean stop does after
// its answer.
func awaitLinesConsumerGone(t *testing.T, publisher *bus.Client, session string) {
	t.Helper()
	testwait.Until(t, session+"'s consumer to be deleted", func() (string, bool) {
		name, _ := bus.SessionConsumerName(session)
		_, err := publisher.JS().ConsumerInfo(bus.Stream, name, natsgo.Context(testwait.Context(t)))
		return fmt.Sprint(err), err != nil
	})
}

// roleRecipients: session H holds linesRole and confirms each of its messages but one it naks
// once; the role's messages are sent through the publish route by a session, by the daemon, by
// Dispatch and under the shared token, on the role lane of core NATS, and through the send route
// marked with the role to a session that does not hold it, which the role's kept lane walk then
// forwards; a role-marked message too large to relay is refused. Session H4 holds linesSilentRole
// and never confirms its role message, which its relay sends again as its pause's probe; its
// clean stop expires it.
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
	r.claim(t, holder, linesRole, 1)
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
	nak := r.storeRoleMarked(t, holder, linesRole, "role nak", 0)
	nextOf(t, stand, "role nak")
	nextOf(t, stand, "role nak")
	awaitConsumerFloor(t, r.publisher, holder, nak)
	r.storeRoleMarked(t, holder, linesRole, "role too large", int(r.publisher.Conn.MaxPayload())-64)
	marker := r.storeRoleMarked(t, holder, linesRole, "role after the refused frame", 0)
	nextOf(t, stand, "role after the refused frame")
	awaitConsumerFloor(t, r.publisher, holder, marker)

	silentStand := r.standIn(t, silent, roleRecipient(linesSilentRole), listenertest.Nothing)
	r.claim(t, silent, linesSilentRole, 2)
	r.storeRoleMarked(t, silent, linesSilentRole, "role silent", 0)
	nextOf(t, silentStand, "role silent")
	nextOf(t, silentStand, "role silent")
	r.deregister(t, sharedToken(), silent, "", http.StatusOK, "deleted", "session", true)
	r.many(linesMany{session: silent, outcome: "expired", reason: "session_gone", messages: 1})
	awaitLinesConsumerGone(t, r.publisher, silent)
}

// keptCopies: a role publish to linesUnheld with no holder is kept, and expires once its window has
// passed before H3 claims the role: its kept copy expires (kept_hour) and its dead letter is
// stored for its sender K. A role publish to linesKept with no holder is kept and forwarded to H2
// once H2 claims the role, by the kept lane's walk, which writes no role send of its own.
func (r *linesRun) keptCopies(t *testing.T) {
	t.Helper()
	const sender, keptSender, lateHolder, keptHolder = "ses_lines_kept_sender", "ses_lines_kept_forward_sender", "ses_lines_late_holder", "ses_lines_kept_holder"
	senderStand := r.standIn(t, sender, sessionRecipient(sender), listenertest.Done)
	lateStand := r.standIn(t, lateHolder, roleRecipient(linesUnheldRole), listenertest.Done)
	keptStand := r.standIn(t, keptHolder, roleRecipient(linesKeptRole), listenertest.Done)
	var kept struct {
		Kept      bool  `json:"kept"`
		KeptUntil int64 `json:"kept_until"`
	}
	answer := r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesUnheldRole, "agent", sender, "kept with no holder", http.StatusAccepted,
		&linesRoleSend{"publish", linesUnheldRole, "shared_token", sender})
	if err := json.Unmarshal([]byte(answer), &kept); err != nil || !kept.Kept {
		t.Fatalf("the publish to a role with no holder was not kept: %s (%v)", answer, err)
	}
	r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesKeptRole, "agent", keptSender, "kept then forwarded", http.StatusAccepted,
		&linesRoleSend{"publish", linesKeptRole, "shared_token", keptSender})
	r.claim(t, keptHolder, linesKeptRole, 3)
	frame := nextOf(t, keptStand, "kept then forwarded")
	seq, _ := strconv.ParseUint(frame.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	r.ledger.caused(seq, roleRecipient(linesKeptRole))
	awaitConsumerFloor(t, r.publisher, keptHolder, seq)
	// This timer measures the keep window being proved; it is not synchronization with a worker.
	deadline := time.UnixMilli(kept.KeptUntil)
	timer := time.NewTimer(time.Until(deadline.Add(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-testwait.Context(t).Done():
		t.Fatal("the kept copy's window outlasted the test")
	}
	r.claim(t, lateHolder, linesUnheldRole, 4)
	dead := nextOf(t, senderStand, "")
	deadSeq, _ := strconv.ParseUint(dead.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	r.ledger.caused(deadSeq, sessionRecipient(sender))
	awaitConsumerFloor(t, r.publisher, sender, deadSeq)
	copySeq := keptCopySeq(t, r.publisher, linesUnheldRole)
	r.ledger.caused(copySeq, roleRecipient(linesUnheldRole))
	r.ledger.mu.Lock()
	r.ledger.keptExpired, r.ledger.deadLetter = copySeq, deadSeq
	r.ledger.mu.Unlock()
	if got := lateStand.Frames(); got != 0 {
		t.Errorf("the role's late holder received %d frames of the expired copy, want none", got)
	}
}

// keptCopySeq is the stream sequence of the one copy role's kept lane holds, as the test's own read
// of the stream finds it: the stored message on the lane whose envelope names the role's topic.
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

// readStream reads every message the stream holds, oldest first.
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

// limited: session V's publish to a topic nobody follows takes its one message of the minute, and
// its role publish after it is refused past the sender's limit, with its role send all the same.
func (r *linesRun) limited(t *testing.T) {
	t.Helper()
	const sender = "ses_lines_limited"
	r.publish(t, sharedToken(), linesUnfollowed, "agent", sender, "limited first", http.StatusOK, nil)
	r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesRole, "agent", sender, "limited role", http.StatusTooManyRequests,
		&linesRoleSend{"publish", linesRole, "shared_token", sender})
}

// releasedClaim: session X claims linesReleasedRole and its claim is deleted, before a mark. The
// claim names no client instance, so the hand-back route, which frees only a named process's
// claims, cannot free it; the administrator's removal of X's interests does.
func (r *linesRun) releasedClaim(t *testing.T) {
	t.Helper()
	const id = "ses_lines_released"
	r.standIn(t, id, sessionRecipient(id), listenertest.Done)
	r.claim(t, id, linesReleasedRole, 5)
	sent := time.Now().UTC()
	r.must(t, sharedToken(), http.MethodDelete, "/v1/interests/"+id, nil, http.StatusNoContent)
	r.ledger.mu.Lock()
	r.ledger.held = append(r.ledger.held, linesHeld{sent: sent, answered: time.Now().UTC(), held: 4})
	r.ledger.mu.Unlock()
}

// webhook sends body to the route with its headers, expects want, and records the delivery's line
// where it has one.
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

// github is a GitHub delivery of event, signed with secret.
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

// webhooks: GitHub deliveries stored, a duplicate, refused, ignored, a bad signature, and a check
// run new, then changed, then delivered again; and a Slack message stored.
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

// deregistrations: the daemon's clean stop of a session, a stop of another client instance's
// registration, a stop of a registration written after the stop's moment, a stop whose moment is
// no number, and a session's token acting as another session.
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

// handoff stores a Legion hand-off, which every listener's durable acknowledges unread.
func (r *linesRun) handoff(t *testing.T) {
	t.Helper()
	seq := storeFor(t, r.publisher, legionHandoffPrefix+linesProject+legionHandoffAgents+"ses_lines_handed", linesBody+"hand-off")
	r.ledger.mu.Lock()
	r.ledger.handoff = seq
	r.ledger.mu.Unlock()
}

// settle waits for the listener's durable to have acknowledged every message the stream holds for
// it, and then two of the build's mark intervals, so a mark follows every event.
func (r *linesRun) settle(t *testing.T) {
	t.Helper()
	durable := bus.ListenerDurable(linesMachine)
	testwait.Until(t, "the listener's durable to acknowledge every message", func() (string, bool) {
		info, err := r.publisher.JS().ConsumerInfo(bus.Stream, durable, natsgo.Context(testwait.Context(t)))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("pending %d, pending acks %d, delivered %d", info.NumPending, info.NumAckPending, info.Delivered.Stream),
			info.NumPending == 0 && info.NumAckPending == 0
	})
	// This timer measures the marks being proved; it is not synchronization with a worker.
	timer := time.NewTimer(2*linesMarkEvery + time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-testwait.Context(t).Done():
		t.Fatal("the run's last marks outlasted the test")
	}
}

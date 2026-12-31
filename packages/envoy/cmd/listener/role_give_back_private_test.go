package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// These tests hold the relay's rule for a role message that the private check would drop as
// private_project_not_named (judgeFrame, session_relay.go): while the session still holds the
// message's role and that role's project is private and not named by the session, the relay gives
// the message back to the server, with its give-back delay, rather than acknowledge it. The
// session's next registration, within a heartbeat, releases the role (releaseRefusedRoles), and
// takeOverFrame then copies the message to the role's kept lane. A message of a private project
// to a role of a public project is still dropped, once.
//
// Each runs on a shared listener that reads the private projects (newPrivateRig), with PRIV
// private and INFRA public.

const (
	roleGiveBackHolder        = "ses_role_give_back_holder"
	roleGiveBackSender        = "ses_role_give_back_sender"
	roleGiveBackRole          = "legion-priv-priv-1-tester"
	roleGiveBackPublicRole    = "legion-infra-infra-1-tester"
	roleGiveBackHolderProcess = "process-of-the-holder"
	roleGiveBackWithheldLine  = "listener withheld a frame from a session"
	roleGiveBackReleasedLine  = "listener released a role claim of a private project the session's token does not name"
	// roleGiveBackDeliveries is how many deliveries of the session's consumer after the session's
	// projects narrowed show the relay judging the message again and giving it back.
	roleGiveBackDeliveries = 3
)

// TestAPrivateRolesMessageIsGivenBackUntilAClaimThatNarrowedTheSessionIsReleased: the session
// holds PRIV's role, and a message forwarded to it on that role is unread. The session then claims
// a role of INFRA with a token that names INFRA alone: the claim route records that token's
// projects on the session's entry and releases no claim, so the session holds PRIV's role while
// it no longer reads PRIV. The relay gives the message back, not delivered and not acknowledged,
// until the session's next registration releases PRIV's role; the message is then on the role's
// kept lane once and was never delivered to the session.
func TestAPrivateRolesMessageIsGivenBackUntilAClaimThatNarrowedTheSessionIsReleased(t *testing.T) {
	t.Parallel()
	g := newRoleGiveBackRig(t)
	forward := g.unreadForward(t, g.token(roleGiveBackHolder, "PRIV"))
	infra := g.token(roleGiveBackHolder, "INFRA")
	g.claim(t, infra, roleGiveBackPublicRole)
	g.step("the holder claimed %s with a token of INFRA alone", roleGiveBackPublicRole)
	g.requireHolder(t, roleGiveBackHolder)
	g.awaitScope(t, "the claim with a token of INFRA alone")
	standIn := startSessionStandIn(t, g.rig.url, roleGiveBackHolder, answerDone)
	g.step("a stand-in that answers attached for the holder, with no registration")

	g.requireGivenBack(t, standIn, forward)
	g.register(t, infra, roleGiveBackHolder, "epoch-1", roleGiveBackLane("INFRA"))
	g.requireReleased(t, "its next registration, with a token of INFRA alone")
	g.step("the holder's next registration, with a token of INFRA alone, released %s", roleGiveBackRole)
	g.requireKeptOnce(t, standIn, forward)
}

// TestARoleMessageJudgedWhileARegistrationsReleaseFailsReachesTheKeptLane: the session, registered
// with a token of INFRA and PRIV, holds PRIV's role, and a message forwarded to it on that role is
// unread. The session registers with a token of INFRA alone. That registration narrows the
// session's projects to INFRA, and its release of PRIV's role fails, so it is answered 503 with
// the claim standing. The relay gives the message back while the claim stands; the session's next
// registration releases the role, and the message is then on the role's kept lane once and was
// never delivered to the session.
func TestARoleMessageJudgedWhileARegistrationsReleaseFailsReachesTheKeptLane(t *testing.T) {
	t.Parallel()
	g := newRoleGiveBackRig(t)
	forward := g.unreadForward(t, g.token(roleGiveBackHolder, "INFRA", "PRIV"))
	deletes := g.refuseRoleDeletes(t)
	infra := g.token(roleGiveBackHolder, "INFRA")

	deletes.refusing.Store(true)
	answer := g.registration(t, infra, roleGiveBackHolder, "epoch-1", roleGiveBackLane("INFRA"))
	deletes.refusing.Store(false)
	if answer.Code != http.StatusServiceUnavailable || deletes.refused.Load() == 0 {
		t.Fatalf("UNKNOWN: the registration with a token of INFRA alone, whose deletes of %s's claim were refused %d times, answered %d %s, want the 503 of a release that failed",
			roleGiveBackRole, deletes.refused.Load(), answer.Code, strings.TrimSpace(answer.Body.String()))
	}
	g.step("the holder's registration with a token of INFRA alone answered 503: its release of %s failed (%d refused deletes)", roleGiveBackRole, deletes.refused.Load())
	g.requireHolder(t, roleGiveBackHolder)
	g.awaitScope(t, "the registration whose release failed")
	standIn := startSessionStandIn(t, g.rig.url, roleGiveBackHolder, answerDone)
	g.step("a stand-in that answers attached for the holder, with no registration")

	g.requireGivenBack(t, standIn, forward)
	g.register(t, infra, roleGiveBackHolder, "epoch-1", roleGiveBackLane("INFRA"))
	g.requireReleased(t, "its next registration, with a token of INFRA alone")
	g.step("the holder's next registration, with a token of INFRA alone, released %s", roleGiveBackRole)
	g.requireKeptOnce(t, standIn, forward)
}

// TestAPrivateProjectsMessageToAPublicRoleIsDroppedOnce: the session, registered with a token of
// INFRA alone, holds a role of INFRA, which is public. A Dispatch comment of an issue of PRIV
// addressed to that role reaches the session's agent subject. The session may keep its role, so
// the relay drops the message as private_project_not_named and acknowledges it, once: it is not
// delivered, not kept, and not given back.
func TestAPrivateProjectsMessageToAPublicRoleIsDroppedOnce(t *testing.T) {
	t.Parallel()
	g := newRoleGiveBackRig(t)
	infra := g.token(roleGiveBackHolder, "INFRA")
	standIn := startSessionStandIn(t, g.rig.url, roleGiveBackHolder, answerDone)
	g.register(t, infra, roleGiveBackHolder, "epoch-1", roleGiveBackLane("INFRA"))
	g.claim(t, infra, roleGiveBackPublicRole)
	g.requireRoleHolder(t, roleGiveBackPublicRole, roleGiveBackHolder)

	data := dispatchComment(t, "PRIV", "for INFRA's tester", contracts.RoleSubject("INFRA", roleGiveBackPublicRole), "")
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatalf("UNKNOWN: decode the Dispatch comment of PRIV: %v", err)
	}
	stored, err := g.rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(roleGiveBackHolder), data)
	if err != nil {
		t.Fatalf("UNKNOWN: store the Dispatch comment of PRIV on the holder's agent subject: %v", err)
	}
	message := roleGiveBackForward{eventID: item.EventID, seq: stored.Sequence}
	g.step("a Dispatch comment of PRIV-1 to INFRA's role %s stored on the holder's agent subject at %d", roleGiveBackPublicRole, message.seq)
	marker, _ := g.rig.storeEvent(t, roleGiveBackEvent("INFRA"))

	deadline := time.Now().Add(listenerWaitBound(t))
	for !slices.Contains(g.frames, marker.EventID) || !g.settled(t, message.seq) || g.rig.withheld(t, withheldPrivateProject) < 1 {
		g.requireNotDelivered(t, standIn, message, "the relay judged a message of PRIV to a role of INFRA")
		if time.Now().After(deadline) {
			t.Fatalf("the message of PRIV to INFRA's role at %d was not dropped: the closing event arrived %t, the message was acknowledged %t, frames withheld as %s: %d (a message given back stays unacknowledged). In order:\n%s",
				message.seq, slices.Contains(g.frames, marker.EventID), g.settled(t, message.seq), withheldPrivateProject, g.rig.withheld(t, withheldPrivateProject), g.order(message.eventID))
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.drain(t, standIn, message, 2*time.Second)
	if withheld := g.rig.withheld(t, withheldPrivateProject); withheld != 1 {
		t.Errorf("frames withheld as %s: %d, want the message of PRIV to INFRA's role dropped once. In order:\n%s", withheldPrivateProject, withheld, g.order(message.eventID))
	}
	if kept := g.keptCopies(t, bus.KeptFilter(), message.eventID); len(kept) != 0 {
		t.Errorf("the message of PRIV to INFRA's role has kept copies %v, want none: the session holds that role", roleGiveBackPlaces(kept))
	}
}

type roleGiveBackForward struct {
	eventID string
	seq     uint64
}

type roleGiveBackRig struct {
	rig     *privateRig
	session string
	key     string
	began   time.Time
	steps   []string
	frames  []string
}

func newRoleGiveBackRig(t *testing.T) *roleGiveBackRig {
	t.Helper()
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond})
	if rig.edgeOn() || rig.relays.private == nil {
		t.Fatalf("UNKNOWN: the rig is an edge listener (%t) or its relay reads no private projects (%t)", rig.edgeOn(), rig.relays.private == nil)
	}
	rig.makePrivate(t, "PRIV")
	return newRoleGiveBackOn(t, rig, roleGiveBackHolder, roleGiveBackRole)
}

// newRoleGiveBackOn holds session, the holder of role on rig, to the give-back rule.
func newRoleGiveBackOn(t *testing.T, rig *privateRig, session, role string) *roleGiveBackRig {
	t.Helper()
	return &roleGiveBackRig{rig: rig, session: session, key: contracts.RoleClaimKey(mustClaimProject(t, role, ""), role), began: time.Now()}
}

// forwardOf answers the copy of eventID forwarded to the holder's agent subject.
func (g *roleGiveBackRig) forwardOf(t *testing.T, eventID string) roleGiveBackForward {
	t.Helper()
	forwards := g.copies(t, contracts.LegacyAgentSubject(g.session), eventID)
	if len(forwards) == 0 {
		t.Fatalf("UNKNOWN: the publish to role %s stored no copy of %s on its holder %s's agent subject", g.key, eventID, g.session)
	}
	return roleGiveBackForward{eventID: eventID, seq: forwards[0].Sequence}
}

func roleGiveBackLane(project string) string {
	return contracts.DispatchIssueTopicPrefix + project + ".>"
}

func roleGiveBackEvent(project string) string {
	return contracts.DispatchIssueTopicPrefix + project + "." + project + "-1.comment.created"
}

func (g *roleGiveBackRig) step(format string, args ...any) {
	g.steps = append(g.steps, fmt.Sprintf("test +%s: ", time.Since(g.began).Round(time.Millisecond))+fmt.Sprintf(format, args...))
}

// unreadForward has the holder register with holderToken and claim PRIV's role, closes its
// stand-in, and has a sender of PRIV publish to the role: it answers the copy forwarded to the
// holder's agent subject, which the holder's consumer has not acknowledged.
func (g *roleGiveBackRig) unreadForward(t *testing.T, holderToken string) roleGiveBackForward {
	t.Helper()
	senderToken := g.token(roleGiveBackSender, "PRIV")
	first := startSessionStandIn(t, g.rig.url, g.session, answerDone)
	g.register(t, holderToken, g.session, "epoch-1", roleGiveBackLane("PRIV"))
	g.register(t, senderToken, roleGiveBackSender, "epoch-1")
	g.claim(t, holderToken, roleGiveBackRole)
	g.requireHolder(t, g.session)
	first.close()
	g.step("%s holds %s (PRIV private); its stand-in closed", g.session, g.key)

	body := fmt.Sprintf(`{"topic":%q,"message":"for the role's holder","source":"agent","source_session":%q}`, contracts.RoleSubject("PRIV", roleGiveBackRole), roleGiveBackSender)
	answer := g.rig.call(t, http.MethodPost, senderToken, "/v1/messages/publish", body)
	if answer.Code != http.StatusOK {
		t.Fatalf("UNKNOWN: the publish to role %s answered %d %s, want 200", roleGiveBackRole, answer.Code, strings.TrimSpace(answer.Body.String()))
	}
	var published listenerwire.PublishResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &published); err != nil || published.Envelope.EventID == "" {
		t.Fatalf("UNKNOWN: decode the publish answer %s: %v", answer.Body.String(), err)
	}
	forward := g.forwardOf(t, published.Envelope.EventID)
	if g.settled(t, forward.seq) {
		t.Fatalf("UNKNOWN: the holder's consumer acknowledged the forward at %d, though no stand-in answered it", forward.seq)
	}
	g.step("the publish of %s forwarded it to the holder's agent subject at %d, unread", forward.eventID, forward.seq)
	return forward
}

// requireGivenBack holds the relay to giving the forward back while the holder holds the role: the
// holder's consumer delivers it roleGiveBackDeliveries more times, and it is neither acknowledged
// nor delivered to the holder. A forward acknowledged meanwhile was dropped: the role's claim still
// names the holder, so no takeOverFrame copies it to the kept lane, and it is lost.
func (g *roleGiveBackRig) requireGivenBack(t *testing.T, standIn *sessionStandIn, forward roleGiveBackForward) {
	t.Helper()
	deadline := time.Now().Add(listenerWaitBound(t))
	var base, delivered uint64
	based := false
	for {
		g.requireNotDelivered(t, standIn, forward, "the holder still holds the role")
		info, err := g.rig.consumers.Info(testwait.Context(t), g.session)
		if err != nil && !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Fatalf("UNKNOWN: read the holder's consumer: %v", err)
		}
		if err == nil {
			if info.AckFloor.Stream >= forward.seq {
				t.Fatalf("the relay acknowledged the forward %s at %d while %s still holds role %s, whose project is private and not named by the session: it was dropped, not given back, and with the claim standing nothing copies it to the role's kept lane; frames withheld as %s: %d. In order:\n%s",
					forward.eventID, forward.seq, g.session, g.key, withheldPrivateProject, g.rig.withheld(t, withheldPrivateProject), g.order(forward.eventID))
			}
			delivered = info.Delivered.Consumer
			if !based || delivered < base {
				base, based = delivered, true
			}
			if info.NumAckPending >= 1 && delivered >= base+roleGiveBackDeliveries {
				g.step("the holder's consumer delivered the forward %d more times, unacknowledged and undelivered, while the holder holds the role", delivered-base)
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("UNKNOWN: the relay judged the forward at %d no more while the holder held the role (the consumer delivered %d since the check began), so the row saw no give-back. In order:\n%s",
				forward.seq, delivered-base, g.order(forward.eventID))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// requireKeptOnce holds the forward to one copy on the role's kept lane once the role is released,
// acknowledged on the holder's consumer, and never delivered to the holder.
func (g *roleGiveBackRig) requireKeptOnce(t *testing.T, standIn *sessionStandIn, forward roleGiveBackForward) {
	t.Helper()
	lane := bus.KeptRoleSubject(g.key)
	deadline := time.Now().Add(listenerWaitBound(t))
	for len(g.keptCopies(t, lane, forward.eventID)) == 0 || !g.settled(t, forward.seq) {
		g.requireNotDelivered(t, standIn, forward, "the role was released")
		if time.Now().After(deadline) {
			t.Fatalf("once the role was released the forward %s at %d is on %s %d times (acknowledged %t; every kept lane holds %v), want once: the message reached no kept lane. In order:\n%s",
				forward.eventID, forward.seq, lane, len(g.keptCopies(t, lane, forward.eventID)), g.settled(t, forward.seq),
				roleGiveBackPlaces(g.keptCopies(t, bus.KeptFilter(), forward.eventID)), g.order(forward.eventID))
		}
		time.Sleep(50 * time.Millisecond)
	}
	g.drain(t, standIn, forward, 2*time.Second)
	if kept := g.keptCopies(t, lane, forward.eventID); len(kept) != 1 {
		t.Errorf("the forward %s is on %s at %v, want exactly one copy. In order:\n%s", forward.eventID, lane, roleGiveBackPlaces(kept), g.order(forward.eventID))
	}
	g.step("the forward is on %s once, acknowledged, never delivered to the holder", lane)
}

// awaitScope waits until the relay's reading of the holder's projects (privateScope, what the
// private check reads) is known and names INFRA alone.
func (g *roleGiveBackRig) awaitScope(t *testing.T, after string) {
	t.Helper()
	deadline := time.Now().Add(listenerWaitBound(t))
	for {
		scope := g.rig.relays.privateScope(g.session)
		if scope.known && slices.Equal(scope.receives, []string{"INFRA"}) {
			g.step("after %s the relay reads the holder's projects as %v", after, scope.receives)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("UNKNOWN: after %s the relay reads the holder's projects as %v (known %t, stale %t), not INFRA alone, so the private check would not drop a message of PRIV", after, scope.receives, scope.known, scope.stale)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (g *roleGiveBackRig) requireNotDelivered(t *testing.T, standIn *sessionStandIn, message roleGiveBackForward, while string) {
	t.Helper()
	for {
		select {
		case frame := <-standIn.frames:
			g.frames = append(g.frames, frame.item.EventID)
			if frame.item.EventID == message.eventID {
				t.Fatalf("the holder received %s (stream sequence %d) after %s, want it not delivered. In order:\n%s", message.eventID, frame.seq, while, g.order(message.eventID))
			}
		default:
			return
		}
	}
}

func (g *roleGiveBackRig) drain(t *testing.T, standIn *sessionStandIn, message roleGiveBackForward, window time.Duration) {
	t.Helper()
	for end := time.Now().Add(window); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		g.requireNotDelivered(t, standIn, message, "it was settled")
	}
}

func (g *roleGiveBackRig) settled(t *testing.T, seq uint64) bool {
	t.Helper()
	info, err := g.rig.consumers.Info(testwait.Context(t), g.session)
	if errors.Is(err, bus.ErrSessionConsumerNotFound) {
		return false
	}
	if err != nil {
		t.Fatalf("UNKNOWN: read the holder's consumer: %v", err)
	}
	return info.AckFloor.Stream >= seq
}

// order lists the test's steps and the listener's log lines of the holder's claim release, of the
// relay's copy to a kept lane (takeOverFrame), of the private check's withholding, and of any other
// line naming the message, in the order logged.
func (g *roleGiveBackRig) order(eventID string) string {
	lines := slices.Clone(g.steps)
	for line := range strings.SplitSeq(strings.TrimSpace(g.rig.harness.logs.String()), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		msg, _ := record["msg"].(string)
		var what string
		switch {
		case record["session_id"] == g.session && msg == roleGiveBackReleasedLine:
			what = fmt.Sprintf("claim release: role %v", record["role"])
		case record["session_id"] == g.session && (msg == relayCopiedLine || msg == relayNotCopiedLine || msg == relayUnacknowledgedLine):
			what = fmt.Sprintf("takeOverFrame: %s (role holder %v, stream_seq %v, event %v)", msg, record["holder"], record["stream_seq"], record["event_id"])
		case record["session_id"] == g.session && msg == roleGiveBackWithheldLine:
			what = fmt.Sprintf("private check: %s (subject %v, reason %v)", msg, record["subject"], record["reason"])
		case record["event_id"] == eventID:
			what = fmt.Sprintf("%s (session %v, holder %v)", msg, record["session_id"], record["holder"])
		default:
			continue
		}
		lines = append(lines, fmt.Sprintf("listener %v %v: %s", record["time"], record["level"], what))
	}
	return strings.Join(lines, "\n")
}

func (g *roleGiveBackRig) token(sessionID string, projects ...string) string {
	projects = slices.Sorted(slices.Values(projects))
	token := "role-give-back-token-of-" + sessionID + "-" + strings.Join(projects, "-")
	answer := sessionAnswer(sessionID, "outside@example.com", g.rig.caller.JKT())
	answer.Projects = projects
	g.rig.broker.Says(token, answer)
	return token
}

func (g *roleGiveBackRig) registration(t *testing.T, token, sessionID, epoch string, topics ...string) *httptest.ResponseRecorder {
	t.Helper()
	g.rig.harness.sessionClock.Advance(time.Millisecond)
	return g.rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", consumerRegistration(sessionID, epoch, topics...))
}

func (g *roleGiveBackRig) register(t *testing.T, token, sessionID, epoch string, topics ...string) {
	t.Helper()
	if answer := g.registration(t, token, sessionID, epoch, topics...); answer.Code != http.StatusOK {
		t.Fatalf("UNKNOWN: %s's registration (%s, topics %v) answered %d %s, want 200", sessionID, epoch, topics, answer.Code, strings.TrimSpace(answer.Body.String()))
	}
}

func (g *roleGiveBackRig) claim(t *testing.T, token, role string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"session_id": g.session, "role": role, "client_instance_id": roleGiveBackHolderProcess, "soft": true})
	if err != nil {
		t.Fatal(err)
	}
	if answer := g.rig.call(t, http.MethodPost, token, "/v1/roles/set", string(body)); answer.Code != http.StatusOK {
		t.Fatalf("UNKNOWN: the holder's claim of %s answered %d %s, want 200", role, answer.Code, strings.TrimSpace(answer.Body.String()))
	}
}

func (g *roleGiveBackRig) requireHolder(t *testing.T, want string) {
	t.Helper()
	g.requireRoleHolder(t, g.key, want)
}

func (g *roleGiveBackRig) requireRoleHolder(t *testing.T, key, want string) {
	t.Helper()
	claim, err := g.rig.deps.registry.RoleClaim(testwait.Context(t), key)
	if err != nil || claim.HolderSessionID != want {
		t.Fatalf("UNKNOWN: the claim keyed %s names %q (%v), want %s", key, claim.HolderSessionID, err, want)
	}
}

func (g *roleGiveBackRig) requireReleased(t *testing.T, by string) {
	t.Helper()
	claim, err := g.rig.deps.registry.RoleClaim(testwait.Context(t), g.key)
	if err != nil || claim.HolderSessionID == g.session {
		t.Fatalf("UNKNOWN: after %s the claim keyed %s reads %+v (%v): %s still holds the role", by, g.key, claim, err, g.session)
	}
}

func (g *roleGiveBackRig) keptCopies(t *testing.T, filter, eventID string) []bus.StoredMessage {
	t.Helper()
	return slices.DeleteFunc(g.copies(t, filter, eventID), func(stored bus.StoredMessage) bool {
		var item contracts.Envelope
		return json.Unmarshal(stored.Data, &item) == nil && strings.HasPrefix(item.DedupeKey, withdrawnFrameKeyPrefix)
	})
}

func (g *roleGiveBackRig) copies(t *testing.T, filter, eventID string) []bus.StoredMessage {
	t.Helper()
	ctx := testwait.Context(t)
	var copies []bus.StoredMessage
	for seq := uint64(1); ; {
		stored, err := g.rig.harness.client.NextStoredMessage(ctx, filter, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return copies
		}
		if err != nil {
			t.Fatalf("UNKNOWN: read %s after %d: %v", filter, seq, err)
		}
		var item contracts.Envelope
		if json.Unmarshal(stored.Data, &item) == nil && item.EventID == eventID {
			copies = append(copies, stored)
		}
		seq = stored.Sequence + 1
	}
}

func roleGiveBackPlaces(copies []bus.StoredMessage) []string {
	places := make([]string, len(copies))
	for i, stored := range copies {
		places[i] = fmt.Sprintf("%s@%d", stored.Subject, stored.Sequence)
	}
	return places
}

// roleDeleteRefusal refuses the role bucket's deletes of one role's claim while refusing is set,
// counting each one it refuses, and passes every other call through.
type roleDeleteRefusal struct {
	natsgo.KeyValue
	base     bus.KeyValue
	role     string
	refusing atomic.Bool
	refused  atomic.Int64
}

var errRoleDeleteRefused = errors.New("the role bucket refused the delete of the claim (test fault)")

func (kv *roleDeleteRefusal) DeleteWithHeader(ctx context.Context, key string, revision uint64, header natsgo.Header) error {
	if key == kv.role && kv.refusing.Load() {
		kv.refused.Add(1)
		return errRoleDeleteRefused
	}
	return kv.base.DeleteWithHeader(ctx, key, revision, header)
}

func (kv *roleDeleteRefusal) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if key == kv.role && kv.refusing.Load() {
		kv.refused.Add(1)
		return errRoleDeleteRefused
	}
	return kv.KeyValue.Delete(key, opts...)
}

// refuseRoleDeletes puts a roleDeleteRefusal of PRIV's role in front of the listener's role bucket
// for the rest of the test.
func (g *roleGiveBackRig) refuseRoleDeletes(t *testing.T) *roleDeleteRefusal {
	t.Helper()
	var previous bus.KeyValue
	refusal := &roleDeleteRefusal{role: g.key}
	swapRegistryRoleHandle(t, g.rig.deps.registry, func(base bus.KeyValue) bus.KeyValue {
		previous = base
		refusal.KeyValue, refusal.base = base.Legacy(), base
		return bus.NewKeyValue(refusal, base.WatchHandle(), base.Streams())
	})
	t.Cleanup(func() {
		swapRegistryRoleHandle(t, g.rig.deps.registry, func(bus.KeyValue) bus.KeyValue { return previous })
	})
	return refusal
}

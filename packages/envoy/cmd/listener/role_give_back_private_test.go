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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	roleGiveBackHolder        = "ses_role_give_back_holder"
	roleGiveBackSender        = "ses_role_give_back_sender"
	roleGiveBackRole          = "legion-priv-priv-1-tester"
	roleGiveBackPublicRole    = "legion-infra-infra-1-tester"
	roleGiveBackHolderProcess = "process-of-the-holder"
	roleGiveBackWithheldLine  = "listener withheld a frame from a session"
	roleGiveBackReleasedLine  = "listener released a role claim of a private project the session's token does not name"
	roleGiveBackDeliveries    = 3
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
	g.awaitScope(t, "the claim with a token of INFRA alone", "INFRA")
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
	g.awaitScope(t, "the registration whose release failed", "INFRA")
	standIn := startSessionStandIn(t, g.rig.url, roleGiveBackHolder, answerDone)
	g.step("a stand-in that answers attached for the holder, with no registration")

	g.requireGivenBack(t, standIn, forward)
	g.register(t, infra, roleGiveBackHolder, "epoch-1", roleGiveBackLane("INFRA"))
	g.requireReleased(t, "its next registration, with a token of INFRA alone")
	g.step("the holder's next registration, with a token of INFRA alone, released %s", roleGiveBackRole)
	g.requireKeptOnce(t, standIn, forward)
}

// TestAPrivateProjectsMessageToAPublicRoleIsDroppedOnce: the session, registered with a token of
// INFRA alone, holds a role of a public project, of INFRA or of one that its token does not name. A
// Dispatch comment of an issue of PRIV addressed to that role reaches the session's agent subject.
// The session may keep its role, so the relay drops the message as private_project_not_named and
// acknowledges it, once: it is not delivered, not kept, and not given back.
func TestAPrivateProjectsMessageToAPublicRoleIsDroppedOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, role string }{
		{"of a project the session receives", roleGiveBackPublicRole},
		{"of a project its token does not name", "legion-other-other-1-tester"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := newRoleGiveBackRig(t)
			infra := g.token(roleGiveBackHolder, "INFRA")
			standIn := startSessionStandIn(t, g.rig.url, roleGiveBackHolder, answerDone)
			g.register(t, infra, roleGiveBackHolder, "epoch-1", roleGiveBackLane("INFRA"))
			g.claim(t, infra, row.role)
			g.requireRoleHolder(t, row.role, roleGiveBackHolder)

<<<<<<< HEAD
	data := deliberateFrame(t, dispatchComment(t, "PRIV", "for INFRA's tester", contracts.RoleSubject("INFRA", roleGiveBackPublicRole), ""))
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
=======
			data := dispatchComment(t, "PRIV", "for the public role's holder", contracts.RoleSubject(contracts.RoleProject(row.role), row.role), "")
			var item contracts.Envelope
			if err := json.Unmarshal(data, &item); err != nil {
				t.Fatalf("UNKNOWN: decode the Dispatch comment of PRIV: %v", err)
			}
			stored, err := g.rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(roleGiveBackHolder), data)
			if err != nil {
				t.Fatalf("UNKNOWN: store the Dispatch comment of PRIV on the holder's agent subject: %v", err)
			}
			message := roleGiveBackForward{eventID: item.EventID, seq: stored.Sequence}
			g.step("a Dispatch comment of PRIV-1 to the public role %s stored on the holder's agent subject at %d", row.role, message.seq)
			marker, _ := g.rig.storeEvent(t, roleGiveBackEvent("INFRA"))
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993

			deadline := time.Now().Add(listenerWaitBound(t))
			for !slices.Contains(g.frames, marker.EventID) || !g.settled(t, message.seq) || g.rig.withheld(t, withheldPrivateProject) < 1 {
				g.requireNotDelivered(t, standIn, message, "the relay judged a message of PRIV to a public role")
				if time.Now().After(deadline) {
					t.Fatalf("the message of PRIV to the public role %s at %d was not dropped: the closing event arrived %t, the message was acknowledged %t, frames withheld as %s: %d (a message given back stays unacknowledged). In order:\n%s",
						row.role, message.seq, slices.Contains(g.frames, marker.EventID), g.settled(t, message.seq), withheldPrivateProject, g.rig.withheld(t, withheldPrivateProject), g.order(message.eventID))
				}
				time.Sleep(20 * time.Millisecond)
			}
			g.drain(t, standIn, message, 2*time.Second)
			if withheld := g.rig.withheld(t, withheldPrivateProject); withheld != 1 {
				t.Errorf("frames withheld as %s: %d, want the message of PRIV to the public role %s dropped once. In order:\n%s", withheldPrivateProject, withheld, row.role, g.order(message.eventID))
			}
			if kept := g.keptCopies(t, bus.KeptFilter(), message.eventID); len(kept) != 0 {
				t.Errorf("the message of PRIV to the public role %s has kept copies %v, want none: the session holds that role", row.role, roleGiveBackPlaces(kept))
			}
		})
	}
}

// TestAPrivateProjectsMessageToAPrivateRoleTheSessionReceivesIsDroppedOnce: the session,
// registered with a token of INFRA and PRIV, holds PRIV's role. PRIV is private, but the session
// receives it, so it may keep the role and no registration releases it. A Dispatch comment of an
// issue of OTHER, which is private too and which the session's token does not name, addressed to
// that role reaches the session's agent subject. The private check judges the message's own
// project, OTHER, so the relay drops the message as private_project_not_named and acknowledges it,
// once: it is not delivered, not kept, not given back, and not judged again after the relay's
// give-back delay. Given back, it would come back on every delivery for as long as the session
// holds PRIV's role.
func TestAPrivateProjectsMessageToAPrivateRoleTheSessionReceivesIsDroppedOnce(t *testing.T) {
	t.Parallel()
	g := newRoleGiveBackRig(t)
	g.rig.makePrivate(t, "OTHER")
	if private, readable := g.rig.private.current(); !readable || !slices.Contains(private, "PRIV") || !slices.Contains(private, "OTHER") {
		t.Fatalf("UNKNOWN: the relay reads the private projects as %v (readable %t), want PRIV and OTHER among them", private, readable)
	}
	token := g.token(roleGiveBackHolder, "INFRA", "PRIV")
	standIn := startSessionStandIn(t, g.rig.url, roleGiveBackHolder, answerDone)
	g.register(t, token, roleGiveBackHolder, "epoch-1", roleGiveBackLane("INFRA"), roleGiveBackLane("PRIV"))
	g.claim(t, token, roleGiveBackRole)
	g.requireHolder(t, roleGiveBackHolder)
	g.awaitScope(t, "the claim with a token of INFRA and PRIV", "INFRA", "PRIV")
	g.step("%s holds %s (PRIV private, received by the session; OTHER private, not named by its token)", g.session, g.key)

	data := deliberateFrame(t, dispatchComment(t, "OTHER", "for PRIV's tester", contracts.RoleSubject("PRIV", roleGiveBackRole), ""))
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatalf("UNKNOWN: decode the Dispatch comment of OTHER: %v", err)
	}
	dropped := func() int64 { return max(g.rig.withheld(t, withheldPrivateProject), 0) }
	if before := dropped(); before != 0 {
		t.Fatalf("UNKNOWN: %d frames were withheld as %s before the message was stored", before, withheldPrivateProject)
	}
	var base uint64
	if info, err := g.rig.consumers.Info(testwait.Context(t), g.session); err == nil {
		base = info.Delivered.Consumer
	} else if !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("UNKNOWN: read the holder's consumer: %v", err)
	}
	stored, err := g.rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(roleGiveBackHolder), data)
	if err != nil {
		t.Fatalf("UNKNOWN: store the Dispatch comment of OTHER on the holder's agent subject: %v", err)
	}
	message := roleGiveBackForward{eventID: item.EventID, seq: stored.Sequence}
	g.step("a Dispatch comment of OTHER-1 to PRIV's role %s stored on the holder's agent subject at %d", roleGiveBackRole, message.seq)
	marker, _ := g.rig.storeEvent(t, roleGiveBackEvent("INFRA"))

	deadline := time.Now().Add(listenerWaitBound(t))
	reached := false
	for !slices.Contains(g.frames, marker.EventID) || !g.settled(t, message.seq) || dropped() < 1 {
		g.requireNotDelivered(t, standIn, message, "the relay judged a message of OTHER to PRIV's role")
		info, err := g.rig.consumers.Info(testwait.Context(t), g.session)
		if err != nil && !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Fatalf("UNKNOWN: read the holder's consumer: %v", err)
		}
		if err == nil {
			base = min(base, info.Delivered.Consumer)
			reached = reached || info.Delivered.Stream >= message.seq
			if info.AckFloor.Stream < message.seq && info.NumAckPending >= 1 && info.Delivered.Consumer >= base+2+roleGiveBackDeliveries {
				t.Fatalf("the relay gave back the message of OTHER to PRIV's role at %d, not dropped: the holder's consumer made %d deliveries since it was stored, the message unacknowledged, frames withheld as %s: %d. The session receives PRIV, so it may keep the role and nothing releases it: the message comes back for as long as the session holds the role. In order:\n%s",
					message.seq, info.Delivered.Consumer-base, withheldPrivateProject, dropped(), g.order(message.eventID))
			}
		}
		if time.Now().After(deadline) {
			if !reached {
				t.Fatalf("UNKNOWN: the holder's consumer delivered nothing at or past the message's stream sequence %d, so the relay never judged it. In order:\n%s", message.seq, g.order(message.eventID))
			}
			t.Fatalf("the message of OTHER to PRIV's role at %d was not dropped: the event stored after it arrived %t, the message was acknowledged %t, frames withheld as %s: %d. In order:\n%s",
				message.seq, slices.Contains(g.frames, marker.EventID), g.settled(t, message.seq), withheldPrivateProject, dropped(), g.order(message.eventID))
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.requireHolder(t, roleGiveBackHolder)
	g.step("the relay dropped the message at %d as %s and acknowledged it, the holder holding %s", message.seq, withheldPrivateProject, g.key)

	g.drain(t, standIn, message, 2*time.Second)
	closing, _ := g.rig.storeEvent(t, roleGiveBackEvent("INFRA"))
	deadline = time.Now().Add(listenerWaitBound(t))
	for !slices.Contains(g.frames, closing.EventID) {
		g.requireNotDelivered(t, standIn, message, "it was dropped")
		if time.Now().After(deadline) {
			t.Fatalf("UNKNOWN: the event %s, stored after the relay's give-back delay had passed, did not reach the holder, so the row cannot tell whether the message came back. In order:\n%s", closing.EventID, g.order(message.eventID))
		}
		time.Sleep(20 * time.Millisecond)
	}
	g.step("an event stored past the relay's give-back delay reached the holder")
	if got := dropped(); got != 1 {
		t.Errorf("frames withheld as %s: %d, want the message of OTHER to PRIV's role dropped once and not judged again after the relay's give-back delay. In order:\n%s", withheldPrivateProject, got, g.order(message.eventID))
	}
	if kept := g.keptCopies(t, bus.KeptFilter(), message.eventID); len(kept) != 0 {
		t.Errorf("the message of OTHER to PRIV's role has kept copies %v, want none: the session holds that role", roleGiveBackPlaces(kept))
	}
}

// TestOneReadingWithholdsARoleMessageAndGivesItBack: the session holds PRIV's role with a scope of
// INFRA alone. What the relay judges by changes at one of its reads of the clock: the session's
// registration names PRIV again, or the list of private projects can no longer be read. The
// message is given back whichever read that is, never dropped, since the reading that withholds it
// also decides that it is given back.
func TestOneReadingWithholdsARoleMessageAndGivesItBack(t *testing.T) {
	t.Parallel()
	g := newRoleGiveBackRig(t)
	forward := g.unreadForward(t, g.token(roleGiveBackHolder, "PRIV"))
	g.claim(t, g.token(roleGiveBackHolder, "INFRA"), roleGiveBackPublicRole)
	g.requireHolder(t, roleGiveBackHolder)
	g.awaitScope(t, "the claim with a token of INFRA alone", "INFRA")
	sessions := g.rig.deps.sessions
	narrowed, err := sessions.Get(g.session)
	if err != nil {
		t.Fatalf("UNKNOWN: read the holder's entry: %v", err)
	}
	widened := narrowed
	widened.Projects = []string{"INFRA", "PRIV"}
	put := func(t *testing.T, entry session.SessionEntry) {
		t.Helper()
		if err := sessions.Put(g.session, entry); err != nil {
			t.Fatalf("UNKNOWN: store the holder's entry with the projects %v: %v", entry.Projects, err)
		}
	}
	stored := g.copies(t, contracts.LegacyAgentSubject(g.session), forward.eventID)[0]
	header, err := natsgo.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil {
		t.Fatalf("UNKNOWN: read the header of the stored forward: %v", err)
	}
	message := bus.SessionMessage{Subject: stored.Subject, Header: header, Data: stored.Data, StreamSeq: stored.Sequence}
	for _, row := range []struct {
		name   string
		change func(*testing.T, *privateProjects)
	}{
		{"the registration names PRIV", func(t *testing.T, _ *privateProjects) { put(t, widened) }},
		{"the list cannot be read", func(_ *testing.T, private *privateProjects) { private.view.Store(nil) }},
	} {
		for changedAt := 1; changedAt <= 4; changedAt++ {
			t.Run(fmt.Sprintf("%s from read %d on", row.name, changedAt), func(t *testing.T) {
				put(t, narrowed)
				private := listedCopy("PRIV")
				now, reads := private.now, 0
				private.now = func() time.Time {
					if reads++; reads == changedAt {
						row.change(t, private)
					}
					return now()
				}
				relays := &sessionRelays{cfg: g.rig.relays.cfg, sessions: sessions, private: private, logger: g.rig.relays.logger, term: endlessTerm()}
				verdict, taken := relays.judgeCheckedFrame(testwait.Context(t), g.session, "", message, checkedStoredFrame(t, message.Subject, message.Data), framePasses(), nil, nil)
				if taken.handled || verdict.action != frameGiveBack {
					t.Errorf("the relay took the message over: %t, action %d, reason %q; want it given back", taken.handled, verdict.action, verdict.reason)
				}
			})
		}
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

func newRoleGiveBackOn(t *testing.T, rig *privateRig, session, role string) *roleGiveBackRig {
	t.Helper()
	return &roleGiveBackRig{rig: rig, session: session, key: contracts.RoleClaimKey(mustClaimProject(t, role, ""), role), began: time.Now()}
}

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

func (g *roleGiveBackRig) awaitScope(t *testing.T, after string, receives ...string) {
	t.Helper()
	deadline := time.Now().Add(listenerWaitBound(t))
	for {
		scope := g.rig.relays.privateScope(g.session)
		if scope.known && slices.Equal(slices.Sorted(slices.Values(scope.receives)), receives) {
			g.step("after %s the relay reads the holder's projects as %v", after, scope.receives)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("UNKNOWN: after %s the relay reads the holder's projects as %v (known %t, stale %t), not %v alone, the projects the row's private check rests on", after, scope.receives, scope.known, scope.stale, receives)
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
			what = fmt.Sprintf("takeOverCheckedFrame: %s (role holder %v, stream_seq %v, event %v)", msg, record["holder"], record["stream_seq"], record["event_id"])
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
		return json.Unmarshal(stored.Data, &item) == nil && strings.HasPrefix(item.DedupeKey, bus.WithdrawnCopyPrefix)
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

func (g *roleGiveBackRig) refuseRoleDeletes(t *testing.T) *roleDeleteRefusal {
	t.Helper()
	return refuseRoleDeletesOf(t, g.rig.deps.registry, g.key)
}

func refuseRoleDeletesOf(t *testing.T, registry *store.Registry, role string) *roleDeleteRefusal {
	t.Helper()
	var previous bus.KeyValue
	refusal := &roleDeleteRefusal{role: role}
	swapRegistryRoleHandle(t, registry, func(base bus.KeyValue) bus.KeyValue {
		previous = base
		refusal.KeyValue, refusal.base = base.Legacy(), base
		return bus.NewKeyValue(refusal, base.WatchHandle(), base.Streams())
	})
	t.Cleanup(func() {
		swapRegistryRoleHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return previous })
	})
	return refusal
}

//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cdRegistration is the body of a registration of sessionID at order that asks for a session
// consumer of epoch, or for none.
func cdRegistration(t *testing.T, sessionID, epoch string, order uint64, consumer bool, topics ...string) string {
	t.Helper()
	delivery := map[string]any{"consumer": consumer}
	if consumer {
		delivery["epoch"] = epoch
	}
	body, err := json.Marshal(map[string]any{"session_id": sessionID, "self_subscribed": true, "title": "a checked session",
		"topics": append([]string{}, topics...), "delivery": delivery, "interest_order": order})
	if err != nil {
		t.Fatalf("encode the registration of %s at order %d: %v", sessionID, order, err)
	}
	return string(body)
}

// cdFailEntryWrites installs rowWriteFault on the session bucket's handle of rig's session
// registry, disarmed: while armed, each write of sessionID's entry whose value names order fails with
// a server error, through the handle a registration's entry write takes (SessionRegistry.PutWithin,
// UpdateWithin). It answers the switch and the count of writes it failed.
func cdFailEntryWrites(t *testing.T, rig *edgeRig, sessionID string, order uint64) (*atomic.Bool, *atomic.Int32) {
	t.Helper()
	armed, hits := new(atomic.Bool), new(atomic.Int32)
	swapSessionHandle(t, rig.deps.consumers, rig.deps.sessions, func(current bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(current.Legacy(), rowWriteFault{KeyValue: current.WatchHandle(), key: sessionID,
			order: []byte(fmt.Sprintf(`"interest_order":%d`, order)), fault: errors.New("the server failed the write of the session's entry"),
			armed: armed, hits: hits}, current.Streams())
	})
	return armed, hits
}

// relayAnswers counts, for each stream sequence of a session's consumer, the deliveries the
// session's relay gave back to the server (-NAK) and the deliveries it acknowledged (+ACK), read off
// the consumer's acknowledgment subjects as watchEdgeNaks reads them. Main's edge rule (#14291)
// gives a frame back while the session's admission differs from its entry, and the consumer, which
// has no delivery cap, delivers it again.
type relayAnswers struct {
	mu           sync.Mutex
	givenBack    map[uint64]map[uint64]bool
	acknowledged map[uint64]map[uint64]bool
	unread       string
}

// watchRelayAnswers starts counting the answers of sessionID's relay on rig.
func watchRelayAnswers(t *testing.T, rig *edgeRig, sessionID string) *relayAnswers {
	t.Helper()
	answers := &relayAnswers{givenBack: map[uint64]map[uint64]bool{}, acknowledged: map[uint64]map[uint64]bool{}}
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("UNKNOWN: %s names no session consumer", sessionID)
	}
	conn := rig.harness.client.Conn
	watch, err := conn.Subscribe("$JS.ACK."+bus.Stream+"."+name+".>", func(msg *natsgo.Msg) {
		word := string(msg.Data)
		nak := strings.HasPrefix(word, "-NAK")
		if !nak && word != "+ACK" {
			return
		}
		ack := *msg
		ack.Reply = msg.Subject
		meta, err := ack.Metadata()
		answers.mu.Lock()
		defer answers.mu.Unlock()
		if err != nil {
			if answers.unread == "" {
				answers.unread = fmt.Sprintf("%s: %v", msg.Subject, err)
			}
			return
		}
		seen := answers.acknowledged
		if nak {
			seen = answers.givenBack
		}
		if seen[meta.Sequence.Stream] == nil {
			seen[meta.Sequence.Stream] = map[uint64]bool{}
		}
		seen[meta.Sequence.Stream][meta.NumDelivered] = true
	})
	if err != nil {
		t.Fatalf("watch %s's consumer acknowledgments: %v", sessionID, err)
	}
	t.Cleanup(func() { _ = watch.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("start watching %s's consumer acknowledgments: %v", sessionID, err)
	}
	return answers
}

// of answers at how many deliveries the relay gave the message at seq back and at how many it
// acknowledged it. It ends t where an acknowledgment subject named no delivery it could read.
func (a *relayAnswers) of(t *testing.T, seq uint64) (givenBack, acknowledged int) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.unread != "" {
		t.Fatalf("UNKNOWN: an acknowledgment of the session's consumer named no delivery the test could read (%s)", a.unread)
	}
	return len(a.givenBack[seq]), len(a.acknowledged[seq])
}

// watchedFrame is a message a witness stored for its session: what it is, its event id and its
// stream sequence.
type watchedFrame struct {
	what    string
	eventID string
	seq     uint64
}

// framesNow answers the frames the session's stand-in received that no wait has taken yet.
func framesNow(standIn *sessionStandIn) []relayedFrame {
	var frames []relayedFrame
	for {
		select {
		case frame := <-standIn.frames:
			frames = append(frames, frame)
		default:
			return frames
		}
	}
}

// awaitFramesGivenBack waits, within the listener's wait bound, until the relay gave each of frames
// back to the server at two deliveries or more, so the server delivered it again after a give-back,
// and acknowledged none of them, or until one of them was acknowledged or a frame reached the
// session. It answers the frames that reached the session and a line for each of frames not given
// back that way.
func awaitFramesGivenBack(t *testing.T, answers *relayAnswers, standIn *sessionStandIn, frames ...watchedFrame) (reached []relayedFrame, notGivenBack []string) {
	t.Helper()
	testwait.Holds(listenerWaitBound(t), testwait.Poll, func() bool {
		reached = append(reached, framesNow(standIn)...)
		if len(reached) > 0 {
			return true
		}
		all := true
		for _, frame := range frames {
			back, acknowledged := answers.of(t, frame.seq)
			if acknowledged > 0 {
				return true
			}
			all = all && back >= 2
		}
		return all
	})
	for _, frame := range frames {
		back, acknowledged := answers.of(t, frame.seq)
		if came := framesCarry(reached, frame.eventID); back < 2 || acknowledged > 0 || came {
			notGivenBack = append(notGivenBack, fmt.Sprintf("%s (stream seq %d) was given back at %d deliveries and acknowledged at %d, and reached the session: %t",
				frame.what, frame.seq, back, acknowledged, came))
		}
	}
	return reached, notGivenBack
}

// awaitFramesDeliveredOnce waits, within the listener's wait bound, until each of frames reached the
// session and the relay acknowledged it. It answers the frames that reached the session meanwhile
// and a line for each of frames that did not reach it once, at one acknowledged delivery.
func awaitFramesDeliveredOnce(t *testing.T, answers *relayAnswers, standIn *sessionStandIn, frames ...watchedFrame) (got []relayedFrame, notOnce []string) {
	t.Helper()
	testwait.Holds(listenerWaitBound(t), testwait.Poll, func() bool {
		got = append(got, framesNow(standIn)...)
		for _, frame := range frames {
			if _, acknowledged := answers.of(t, frame.seq); acknowledged == 0 || !framesCarry(got, frame.eventID) {
				return false
			}
		}
		return true
	})
	for _, frame := range frames {
		came := 0
		for _, delivered := range got {
			if delivered.item.EventID == frame.eventID {
				came++
			}
		}
		if back, acknowledged := answers.of(t, frame.seq); came != 1 || acknowledged != 1 {
			notOnce = append(notOnce, fmt.Sprintf("%s (stream seq %d) reached the session %d times; the relay gave it back at %d deliveries and acknowledged it at %d",
				frame.what, frame.seq, came, back, acknowledged))
		}
	}
	return got, notOnce
}

// thenRegistration names the registration a witness row runs after a failed registration at order
// failed: the client's retry of the same registration, at once and at the same order, or, with no
// retry, the session's next registration at order then.
func thenRegistration(failed, then uint64) string {
	if then == failed {
		return fmt.Sprintf("the client's retry of the registration at order %d", then)
	}
	return fmt.Sprintf("the session's next registration, at order %d, with no retry before it", then)
}

// Witness for finding C of the reviewer's joint pass at aef8ccfb (effect table S8b and section 3 item
// 4: the principal's clear runs at the win; api.go releaseWon answers 503 before ClearOwedPrincipal).
// Schedule: on a shared listener, a replaced session P registers as a person p, is sent two direct
// messages it does not read, and stops; its known-session record is then deleted, so the handover a
// claim names waits. Its successor S registers at order 1 as p under a token naming PRIV, claims
// PRIV's role, and claims a role naming P, which writes a pending handover record. PRIV is then made
// private, and S registers at order 2 as another person under a token naming no project: its row wins,
// its entry is written, and the release of its PRIV claim fails (roleDeleteFault). After that 503 the
// record of P comes back naming p, and a handover pass runs. S now registers as the other person, so
// the pass must hand S none of P's mail, the successors route must not name S as P's successor, and
// S's record must no longer name p. At aef8ccfb the 503 skips the owed clear, S's record still names
// p, so the pass copies P's mail to S and the route names S. Controls: the same registration as the
// other person whose release succeeds (its clear runs; nothing is handed over); and the failing
// registration as p itself, whose handover stands and copies P's mail (the rig's copy path works
// across the 503).
func TestASuccessorThatRegistersAsAnotherPrincipalAndFailsItsReleaseIsHandedNoMailOfTheSessionItReplaced(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		person string
		fails  bool
		copies bool
	}{
		{name: "the successor registers as another person and its release of a private project's claim fails after its win", person: gateOther, fails: true},
		{name: "control: the successor registers as another person and its release succeeds", person: gateOther},
		{name: "control: the successor registers as the same person and its release fails after its win", person: gatePerson, fails: true, copies: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			rig.deps.registrationBudget = listenerWaitBound(t)
			private := newPrivateProjects(rig.harness.client.Connection, rig.harness.config.logger)
			private.stale = time.Hour
			bucket := createSyncedBucket(t, rig.harness.client.JS())
			private.refresh(t.Context())
			if listed, known := private.current(); !known || len(listed) != 0 {
				t.Fatalf("UNKNOWN: the copy of the private projects reads %v (known %t) before any project is private, want an empty list it may act on", listed, known)
			}
			rig.deps.privateProjects = private

			mail := rig.stopReplaced(t, nil)
			rig.forgetKnownRecord(t, gateReplaced)
			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			first := rig.personPodToken(gateClaimant, gatePerson, "PRIV")
			requireStatus(t, rig.postOn(t, first, "/v1/interests/subscribe", cdRegistration(t, gateClaimant, "epoch-"+gateClaimant, 1, true)),
				http.StatusOK, "the successor's registration at order 1 as "+gatePerson+" under a PRIV token")
			requireStatus(t, rig.postOn(t, first, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, gateClaimant, privRole)),
				http.StatusOK, "the successor's claim of "+privRole)
			rig.claimOn(t, first)
			received := rig.watch(t, taker, gateClaimant, gateRole)
			if n := rig.handoverRecords(t, gateRole, gateReplaced, gateClaimant); n != 1 {
				t.Fatalf("UNKNOWN: the claim naming %s stored %d handover records from it to %s, want the pending one", gateReplaced, n, gateClaimant)
			}
			for _, eventID := range mail.directs {
				if received[eventID] != 0 || rig.handedOverCopies(t, gateClaimant, eventID) != 0 {
					t.Fatalf("UNKNOWN: %s's unread message %s was handed to %s while %s's record was missing, so no handover waits", gateReplaced, eventID, gateClaimant, gateReplaced)
				}
			}
			ctx := testwait.Context(t)
			recorded, found, err := rig.deps.known.Read(ctx, gateClaimant)
			if err != nil || !found || !recorded.PrincipalRecorded || recorded.Principal == "" {
				t.Fatalf("UNKNOWN: after its registration as %s %s's known-session record reads %+v (found %t, %v), want a recorded principal", gatePerson, gateClaimant, recorded, found, err)
			}
			principal := recorded.Principal

			if _, err := bucket.Put("PRIV", []byte("private")); err != nil {
				t.Fatalf("make PRIV private: %v", err)
			}
			private.refresh(t.Context())
			if listed, _ := private.current(); !slices.Contains(listed, "PRIV") {
				t.Fatalf("UNKNOWN: the copy of the private projects reads %v after PRIV was made private", listed)
			}
			armed, hits := failRoleDeletes(t, rig.deps.registry, privRole)
			armed.Store(tc.fails)
			second := rig.postOn(t, rig.personToken(gateClaimant, tc.person), "/v1/interests/subscribe", cdRegistration(t, gateClaimant, "epoch-"+gateClaimant, 2, true))
			armed.Store(false)
			outcome := fmt.Sprintf("%d %s", second.Code, strings.TrimSpace(second.Body.String()))
			if row, _, err := rig.deps.registry.FromLeader(ctx, gateClaimant); err != nil || row.InterestOrder != 2 {
				t.Fatalf("UNKNOWN: after the registration at order 2 as %s (answered %s) the leader holds %s's row at order %d (%v), want 2: its row did not win", tc.person, outcome, gateClaimant, row.InterestOrder, err)
			}
			claim, err := rig.deps.registry.RoleClaimFromLeader(ctx, privRole)
			if err != nil {
				t.Fatalf("UNKNOWN: read %s's claim after the registration at order 2: %v", privRole, err)
			}
			switch {
			case tc.fails && (hits.Load() == 0 || claim.HolderSessionID != gateClaimant):
				t.Fatalf("UNKNOWN: the registration at order 2 as %s (answered %s) made %d refused deletes of %s's claim, which reads %+v: its release did not fail on that claim", tc.person, outcome, hits.Load(), privRole, claim)
			case tc.fails && second.Code != http.StatusServiceUnavailable:
				t.Fatalf("UNKNOWN: the registration at order 2 as %s whose release failed after its win answered %s, want a 503", tc.person, outcome)
			case !tc.fails && (second.Code != http.StatusOK || claim.HolderSessionID == gateClaimant):
				t.Fatalf("UNKNOWN: the registration at order 2 as %s answered %s and %s's claim reads %+v, want 200 and the claim released", tc.person, outcome, privRole, claim)
			}

			registerAs(t, rig.deps.known, principal, gateReplaced)
			successors, listed := readSuccessors(t, rig.mux, gateReplaced)
			requireStatus(t, listed, http.StatusOK, "the successors of "+gateReplaced)
			named := slices.Contains(successors.Successors, gateClaimant)
			after, found, err := rig.deps.known.Read(ctx, gateClaimant)
			if err != nil {
				t.Fatalf("read %s's known-session record after the registration at order 2: %v", gateClaimant, err)
			}
			rig.sweepPass()
			handed := rig.watch(t, taker, gateClaimant, gateRole, wantIf(tc.copies, mail.directs...)...)
			copies := map[string]int{}
			for _, eventID := range mail.directs {
				copies[eventID] = handed[eventID] + rig.handedOverCopies(t, gateClaimant, eventID)
			}
			if tc.copies {
				for _, eventID := range mail.directs {
					if copies[eventID] == 0 {
						t.Errorf("control: after the registration at order 2 as %s answered %s and %s's record came back naming %s, the handover pass handed %s none of %s's unread message %s",
							tc.person, outcome, gateReplaced, principal, gateClaimant, gateReplaced, eventID)
					}
				}
				if !named {
					t.Errorf("control: the successors of %s are %v, want %s among them: both sessions last registered as %s", gateReplaced, successors.Successors, gateClaimant, principal)
				}
				return
			}
			for _, eventID := range mail.directs {
				if copies[eventID] != 0 {
					t.Errorf("after %s registered as %s (answered %s), the handover pass handed it %s's unread message %s (%d copies received or stored): the old principal %s still authorized the handover to a session of another principal",
						gateClaimant, tc.person, outcome, gateReplaced, eventID, copies[eventID], principal)
				}
			}
			if named {
				t.Errorf("after %s registered as %s (answered %s), the successors of %s name it (%v) for the principal %q: the old principal %s still links the two sessions",
					gateClaimant, tc.person, outcome, gateReplaced, successors.Successors, successors.Principal, principal)
			}
			if found && after.PrincipalRecorded && after.Principal == principal {
				t.Errorf("after %s registered as %s (answered %s), its known-session record still names the principal %s it registered as before: the clear its admission owed did not run",
					gateClaimant, tc.person, outcome, principal)
			}
		})
	}
}

// Witness for finding D-1 of the reviewer's joint pass at aef8ccfb (the post-win failure rule of plan
// v313 and effect table section 1: once the row's compare-and-swap won, a failure leaves the found
// admission joined with the token's projects; api.go registerPass returns no registration with its
// entry-write error, so the failure path narrows as if the row had not won), under main's edge rule
// (#14291: an edge gives a frame back while the session's admission differs from its entry).
// Schedule: on an edge listener serving PRIV, SECOND and THIRD, a session registered at order 6 under
// a PRIV and SECOND token is admitted to PRIV and SECOND (checked by outcome: a message on its SECOND
// agent subject reaches it before a marker). A registration at order 7 under a PRIV and THIRD token,
// which follows PRIV-1's comments and THIRD's issues, wins its row's compare-and-swap, and its entry
// write then fails with a server error (the write of the entry at order 7 is refused at the session
// bucket's handle); in the claim cases the release of the session's SECOND claim fails as well. After
// its error the edge must admit the found admission joined with the token, PRIV, SECOND and THIRD.
// That admission differs from the entry at order 6 (PRIV and SECOND), so a THIRD issue event (a topic
// of the row that won), a message on the session's THIRD agent subject, one on its SECOND agent
// subject and a marker, stored after the answer, must each be given back to the server, at two
// deliveries or more, and none withheld and acknowledged or relayed. Then the client retries the same
// registration at once, or, with no retry, the session's next registration (order 8) runs; after its
// 200 the THIRD frames and the marker must each reach the session once. The SECOND message is that
// registration's to decide: its token lists no SECOND. At aef8ccfb the failure path narrows the
// admission to PRIV, which is not the found one joined with the token, or leaves it PRIV and SECOND
// where the release fails, which equals the entry, so THIRD's frames are withheld and acknowledged
// though the row that follows THIRD stands. Control: the entry write succeeds, the call answers 200,
// and the THIRD frames reach the session.
func TestANumberedRegistrationWhoseEntryWriteFailsAfterItsRowWonKeepsTheFoundAndTheTokensProjects(t *testing.T) {
	t.Parallel()
	const (
		role        = "legion-second-second-1-reviewer"
		own         = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
		thirdIssues = "notifications.dispatch.issue.THIRD.>"
		thirdEvent  = "notifications.dispatch.issue.THIRD.THIRD-1.comment.created"
	)
	for _, tc := range []struct {
		name       string
		session    string
		entryFails bool
		claim      bool
		then       uint64
	}{
		{name: "the entry write fails after the row's compare-and-swap, and the client retries at once", session: "ses_entry_fails_after_win", entryFails: true, then: 7},
		{name: "the entry write fails after the row's compare-and-swap, and the next registration follows with no retry", session: "ses_entry_fails_after_win_next", entryFails: true, then: 8},
		{name: "the entry write and the release of the SECOND claim fail after the row's compare-and-swap, and the client retries at once", session: "ses_entry_release_fail_after_win", entryFails: true, claim: true, then: 7},
		{name: "the entry write and the release of the SECOND claim fail after the row's compare-and-swap, and the next registration follows with no retry", session: "ses_entry_release_fail_after_win_next", entryFails: true, claim: true, then: 8},
		{name: "control: the entry write succeeds", session: "ses_entry_lands_after_win"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newOrderEdgeSession(t, tc.session)
			s.rig.deps.registrationBudget = listenerWaitBound(t)
			wide := s.token("wide", "PRIV", "SECOND")
			requireStatus(t, s.register(t, wide, 6, own), http.StatusOK, "the registration at order 6 under a PRIV and SECOND token")
			roleArmed := new(atomic.Bool)
			if tc.claim {
				requireStatus(t, s.rig.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, role)),
					http.StatusOK, "the session's claim of "+role)
				roleArmed, _ = failRoleDeletes(t, s.rig.deps.registry, role)
			}
			warmSession(t, s.rig, s.standIn, tc.session)
			if reached, frames := secondFrameFirst(t, s.rig, s.standIn, tc.session); !reached {
				t.Fatalf("UNKNOWN: before the registration at order 7 a message on the session's SECOND agent subject did not reach it before the marker stored after it (frames %v), want the edge to admit SECOND", frameEvents(frames))
			}
			answers := watchRelayAnswers(t, s.rig, tc.session)
			entryArmed, entryHits := cdFailEntryWrites(t, s.rig, tc.session, 7)
			entryArmed.Store(tc.entryFails)
			roleArmed.Store(tc.claim)
			narrow := s.token("narrow", "PRIV", "THIRD")
			answer := s.register(t, narrow, 7, own, thirdIssues)
			entryArmed.Store(false)
			roleArmed.Store(false)
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			if row, _, err := s.rig.deps.registry.FromLeader(testwait.Context(t), tc.session); err != nil || row.InterestOrder != 7 || !slices.Contains(row.Topics, thirdIssues) {
				t.Fatalf("UNKNOWN: after the registration at order 7 (answered %s) the leader holds %s's row %v at order %d (%v), want order 7 with %s: its row did not win",
					outcome, tc.session, row.Topics, row.InterestOrder, err, thirdIssues)
			}
			switch {
			case tc.entryFails && entryHits.Load() == 0:
				t.Fatalf("UNKNOWN: the registration at order 7 (answered %s) wrote no entry at order 7 through the session bucket's handle, so no entry write failed", outcome)
			case tc.entryFails && (answer.Code == http.StatusOK || answer.Code == http.StatusConflict):
				t.Fatalf("UNKNOWN: the registration at order 7 whose entry write failed answered %s, want a failure other than 200 or 409", outcome)
			case !tc.entryFails && answer.Code != http.StatusOK:
				t.Fatalf("UNKNOWN: the registration at order 7 answered %s, want 200", outcome)
			}
			admitted, _ := s.rig.deps.consumers.admissions.of(tc.session)
			if tc.entryFails && !sameProjects(admitted, []string{"PRIV", "SECOND", "THIRD"}) {
				t.Errorf("after the registration at order 7 under a PRIV and THIRD token, whose entry write failed after its row won, answered %s, the edge admits %v, want the found admission joined with the token, [PRIV SECOND THIRD]: the admission is not the found one joined with the token",
					outcome, admitted)
			}
			issue, issueSeq := s.rig.storeEvent(t, thirdEvent)
			third, thirdSeq := s.rig.storeEvent(t, contracts.AgentSubject("THIRD", tc.session))
			second, secondSeq := s.rig.storeEvent(t, contracts.AgentSubject("SECOND", tc.session))
			marker, markerSeq := s.rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			filters := func() string {
				if info, err := s.rig.consumers.Info(testwait.Context(t), tc.session); err == nil {
					return fmt.Sprint(info.Config.FilterSubjects)
				}
				return "unread"
			}
			thirdFrames := []watchedFrame{
				{what: "THIRD's issue event " + issue.EventID + ", on a topic of the row that won", eventID: issue.EventID, seq: issueSeq},
				{what: "the message " + third.EventID + " on the session's THIRD agent subject", eventID: third.EventID, seq: thirdSeq},
			}
			if !tc.entryFails {
				frames := receiveThrough(t, s.standIn, marker.EventID)
				for _, want := range thirdFrames {
					if !framesCarry(frames, want.eventID) {
						t.Errorf("after the registration at order 7 under a PRIV and THIRD token answered %s, %s did not reach the session before the marker stored after it (frames %v; the consumer filters on %s): THIRD, a project of the token whose row won, is not admitted",
							outcome, want.what, frameEvents(frames), filters())
					}
				}
				return
			}
			markerFrame := watchedFrame{what: "the marker " + marker.EventID + " on the session's agent subject", eventID: marker.EventID, seq: markerSeq}
			secondFrame := watchedFrame{what: "the message " + second.EventID + " on the session's SECOND agent subject", eventID: second.EventID, seq: secondSeq}
			if reached, notGivenBack := awaitFramesGivenBack(t, answers, s.standIn, append(slices.Clone(thirdFrames), secondFrame, markerFrame)...); len(reached) > 0 || len(notGivenBack) > 0 {
				t.Errorf("after the registration at order 7, whose entry write failed after its row won, answered %s, the edge must give back each frame stored after the answer while its admission (%v), the found one joined with the token, differs from the entry at order 6, and withhold none: %s; the session received %v (the consumer filters on %s)",
					outcome, admitted, strings.Join(notGivenBack, "; "), frameEvents(reached), filters())
				return
			}
			then := s.register(t, narrow, tc.then, own, thirdIssues)
			if then.Code != http.StatusOK {
				t.Fatalf("UNKNOWN: %s answered %d %s, want 200", thenRegistration(7, tc.then), then.Code, strings.TrimSpace(then.Body.String()))
			}
			if frames, notOnce := awaitFramesDeliveredOnce(t, answers, s.standIn, append(slices.Clone(thirdFrames), markerFrame)...); len(notOnce) > 0 {
				t.Errorf("after the registration at order 7, whose entry write failed after its row won, answered %s, and %s answered 200, each frame given back must reach the session once: %s (frames %v; the consumer filters on %s): THIRD, a project of the token whose row won, is not admitted",
					outcome, thenRegistration(7, tc.then), strings.Join(notOnce, "; "), frameEvents(frames), filters())
			}
		})
	}
}

// Witness for finding D-2 of the reviewer's joint pass at aef8ccfb (effect table S21: a consumer
// refusal comes before the row's compare-and-swap and writes nothing shared; plan v313: a 409 only
// undoes the widening; api.go answers the refusal without marking the call finished, so the
// destructive failure path runs). Schedule: on an edge listener serving PRIV, SECOND and THIRD, a
// session registered at order 6 under a PRIV and SECOND token holds SECOND's role and is admitted to
// PRIV and SECOND. A registration at order 7 under a PRIV token passes its decision read, so its
// release snapshot names the SECOND claim, and asks for no session consumer: it is refused 409
// not_requested before any consumer call or row write. It must leave the row, the admission, the
// filter, the SECOND claim and the known record as it found them, and a message on the session's
// SECOND agent subject stored after the 409 must reach the session before a marker. At aef8ccfb the
// failure path releases the SECOND claim and narrows the admission to PRIV, so the SECOND message is
// withheld and acknowledged. Controls: a stale registration at order 5 that asks for no consumer is
// refused 409, for its order or as not_requested (the plan places the consumer refusal before the
// row's compare-and-swap, not after the order check), and leaves the same stores; and the
// registration at order 7 under the PRIV token with a consumer wins and releases the SECOND claim
// (the claim is the snapshot's to release).
// The invalid_session_id refusal takes the same exit at aef8ccfb and is not driven here: a session id
// that names no consumer cannot register at order 6 to hold the admission and claim first.
func TestANumberedRegistrationRefusedForItsDeliveryLeavesTheClaimAndTheAdmissionItFound(t *testing.T) {
	t.Parallel()
	const role, own = "legion-second-second-1-reviewer", "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	for _, tc := range []struct {
		name     string
		session  string
		order    uint64
		consumer bool
		reasons  []string
	}{
		{name: "a registration at order 7 under a PRIV token that asks for no session consumer is refused 409 not_requested", session: "ses_unrequested_after_decision", order: 7, reasons: []string{string(refusedNotRequested)}},
		{name: "control: a stale registration at order 5 that asks for no session consumer is refused 409", session: "ses_unrequested_stale", order: 5, reasons: []string{orderSupersededReason, string(refusedNotRequested)}},
		{name: "control: the registration at order 7 under a PRIV token with a session consumer wins and releases the SECOND claim", session: "ses_unrequested_control_win", order: 7, consumer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newOrderEdgeSession(t, tc.session)
			s.rig.deps.registrationBudget = listenerWaitBound(t)
			wide := s.token("wide", "PRIV", "SECOND")
			requireStatus(t, s.register(t, wide, 6, own), http.StatusOK, "the registration at order 6 under a PRIV and SECOND token")
			requireStatus(t, s.rig.call(t, http.MethodPost, wide, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, tc.session, role)),
				http.StatusOK, "the session's claim of "+role)
			warmSession(t, s.rig, s.standIn, tc.session)
			before := registrationStoresOf(t, s.rig, tc.session, role)
			if before.Holders[role] != tc.session || before.Order != 6 || !before.Admitted || !slices.Equal(before.Projects, []string{"PRIV", "SECOND"}) {
				t.Fatalf("UNKNOWN: before the registration at order %d the session's stores read %+v, want the row at order 6, %s held by %s and the edge admitting PRIV and SECOND",
					tc.order, before, role, tc.session)
			}
			answer := s.rig.call(t, http.MethodPost, s.token("narrow", "PRIV"), "/v1/interests/subscribe",
				cdRegistration(t, tc.session, "epoch-1", tc.order, tc.consumer, own))
			outcome := fmt.Sprintf("%d %s", answer.Code, strings.TrimSpace(answer.Body.String()))
			if tc.consumer {
				claim, err := s.rig.deps.registry.RoleClaimFromLeader(testwait.Context(t), role)
				if answer.Code != http.StatusOK || err != nil || claim.HolderSessionID == tc.session {
					t.Errorf("control: the registration at order 7 under a PRIV token with a session consumer answered %s and %s's claim reads %+v (%v), want 200 and the claim released",
						outcome, role, claim, err)
				}
				return
			}
			var refusal struct {
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(answer.Body.Bytes(), &refusal)
			if answer.Code != http.StatusConflict || !slices.Contains(tc.reasons, refusal.Reason) {
				t.Fatalf("UNKNOWN: the registration at order %d asking for no session consumer answered %s, want 409 with a reason among %v", tc.order, outcome, tc.reasons)
			}
			requireSameStores(t, fmt.Sprintf("after the registration at order %d under a PRIV token, asking for no session consumer, was refused %s before any row write (it must leave %s's claim and the PRIV and SECOND admission it found)",
				tc.order, outcome, role), before, registrationStoresOf(t, s.rig, tc.session, role))
			second, _ := s.rig.storeEvent(t, contracts.AgentSubject("SECOND", tc.session))
			marker, _ := s.rig.storeEvent(t, contracts.LegacyAgentSubject(tc.session))
			frames := receiveThrough(t, s.standIn, marker.EventID)
			if !framesCarry(frames, second.EventID) {
				t.Errorf("after the registration at order %d asking for no session consumer was refused %s, the message %s on the session's SECOND agent subject did not reach the session before the marker stored after it (frames %v): the refusal narrowed the admission it found",
					tc.order, outcome, second.EventID, frameEvents(frames))
			}
		})
	}
}

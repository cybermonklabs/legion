package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// UNSURE is the project whose answer the rows below turn unknown; unsureMember is the person its
// value names in the rows that put its key, and the person of every token.
const (
	unsureProject = "UNSURE"
	unsureMember  = "member@example.com"
	unsureSender  = "ses_unsure_sender"
	// unsureQuiet is how long a row watches for a copy that must not be made while the view
	// cannot tell UNSURE. Each such copy follows the call that would make it within one publish.
	unsureQuiet = time.Second
)

// unsureValue is UNSURE's value in the rows that put its key: a private project that names
// unsureMember.
var unsureValue = privatebucket.NewProject(unsureProject, nil, []string{unsureMember})

// newUnsureRig is a listener (privateRig) whose hub grants it the bucket and the private form, its
// view started and answering UNSURE public, or private when private is set (unsureValue).
func newUnsureRig(t *testing.T, options privateRigOptions, private bool) *privateRig {
	t.Helper()
	options.grant, options.bucket = listenerPrivateGrant, true
	rig := newPrivateRig(t, options)
	want := projectPublic
	if private {
		want = projectPrivate
		revision := rig.putValue(t, unsureValue)
		rig.startView(t)
		rig.awaitApplied(t, revision)
	} else {
		rig.startView(t)
	}
	requireAnswer(t, rig, unsureProject, want, "at the row's start")
	return rig
}

// failClosed holds the view's confirmations and moves its clock past privatebucket.FailClosedAfter,
// so the view answers every project unknown until the returned release, after which its next probe
// confirms it again.
func failClosed(t *testing.T, rig *privateRig) (release func()) {
	t.Helper()
	release = rig.holdConfirmations(t)
	t.Cleanup(release)
	rig.clock.advance(privatebucket.FailClosedAfter + time.Second)
	testwait.Eventually(t, "the view to fail closed", func() bool { return !rig.viewCurrent() })
	requireAnswer(t, rig, unsureProject, projectUnknown, "once the view has failed closed")
	return release
}

// answerAgain releases the view's confirmations and waits for it to answer UNSURE want.
func answerAgain(t *testing.T, rig *privateRig, release func(), want projectState) {
	t.Helper()
	release()
	rig.awaitCurrent(t)
	requireAnswer(t, rig, unsureProject, want, "once the view is confirmed again")
}

// onAgentSubject is each message the stream holds past after on session's agent subject, in
// either form, that match takes.
func onAgentSubject(t *testing.T, rig *privateRig, after uint64, session string, match func(privateRigStored) bool) []privateRigStored {
	t.Helper()
	var found []privateRigStored
	for _, message := range rig.storedSince(t, after) {
		if contracts.PublicForm(message.subject) == contracts.LegacyAgentSubject(session) && match(message) {
			found = append(found, message)
		}
	}
	return found
}

// A role message whose project the view cannot tell is kept on the role's kept lane, never
// forwarded, and the kept lane's walk forwards it to the role's holder once the view answers, in
// the form of that answer. Each row is a fresh listener (newUnsureRig) whose view answers UNSURE
// public, a live holder of a role of UNSURE, and one message to that role taken while UNSURE is
// public, which meets the view failed closed (failClosed) at one of the two places that forward a
// role message to its holder:
//
//   - forward_*: the role lane resolved the message's holder while UNSURE was public
//     (resolveRoleForward), and its forward's publish starts once the view cannot tell UNSURE
//     (roleForwarder.publish): the message is kept in UNSURE's private form and no forward is
//     made;
//   - walk_*: the publish route kept the message while no session held the role, the holder's
//     claim started no handover (skipClaimHandover, a listener that ended after the claim write),
//     and the sweep's next pass walks the lane once the view cannot tell UNSURE: the walk stops at
//     the copy.
//
// While the view cannot tell UNSURE the stream holds nothing of the message on the holder's agent
// subject in either form, and the holder takes no frame of it. Once the view is confirmed again the
// holder takes the message once, with no claim and no sweep pass after it: stored in the public
// form where UNSURE answers public (*_answers_public), and in UNSURE's private form where UNSURE's
// key, naming the holder's person, was put meanwhile (*_key_arrives). In
// forward_holder_lists_no_project the holder presents no broker token, so its record lists no
// project: the copy kept in UNSURE's private form is its own all the same once UNSURE answers
// public.
//
// Negative controls, each run with the listener's rule removed: with the forward made whatever the
// view answers (roleForwarder.publish) the forward_* rows fail, the forward stored in UNSURE's
// private form; with no handover started at the view's answer (handOverWhenAnswered) every row
// fails, the holder taking nothing; and with the walk judging a copy's stored project by the
// holder's record whatever the view answers (judgeKeptRoleCopy) forward_holder_lists_no_project
// fails.
func TestARoleMessageOfAProjectTheViewCannotTellIsKeptUntilItCan(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// walk has the message reach the kept lane's walk while the view cannot tell UNSURE; it
		// reaches the role lane's forward otherwise.
		walk bool
		// keyArrives puts UNSURE's key while the view cannot tell UNSURE, so UNSURE answers private
		// once the view is confirmed again.
		keyArrives bool
		// bare has the holder present no broker token.
		bare bool
	}{
		{name: "forward_answers_public"},
		{name: "forward_key_arrives", keyArrives: true},
		{name: "forward_holder_lists_no_project", bare: true},
		{name: "walk_answers_public", walk: true},
		{name: "walk_key_arrives", walk: true, keyArrives: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const holderID, role = "ses_unsure_holder", "legion-unsure-unsure-71-reviewer"
			if project := roleProject(role); project != unsureProject {
				t.Fatalf("role %s works for %q, want %s", role, project, unsureProject)
			}
			topic := contracts.RoleTopicPrefix + role
			rig := newUnsureRig(t, privateRigOptions{}, false)
			start := rig.lastSeq(t)
			holderToken := rig.token(holderID, unsureMember, unsureProject)
			var holder *privateSession
			claim := func() { rig.claim(t, holderToken, holderID, role, "") }
			if row.bare {
				holder = rig.startOpenSession(t, holderID)
				claim = func() {
					requireStatus(t, rig.callOpen(t, http.MethodPost, "/v1/roles/set", `{"session_id":"`+holderID+`","role":"`+role+`"}`),
						http.StatusOK, holderID+"'s claim of "+role+" with no credential")
				}
			} else {
				holder = rig.startSession(t, holderToken, holderID)
			}

			var event string
			var release func()
			if row.walk {
				answer := rig.post(t, rig.token(unsureSender, unsureMember, unsureProject), "/v1/messages/publish",
					publishFields(unsureSender, topic, "a role message kept while "+unsureProject+" is public"))
				requireStatus(t, answer, http.StatusAccepted, "a message to "+role+", which no session holds")
				event = eventOf(t, answer)
				requireStoredOn(t, rig, start, "the copy kept while "+unsureProject+" is public", func(message privateRigStored) bool {
					return message.item.EventID == event
				}, bus.KeptRoleSubject(role))
				awaitKeptHandoversIdle(t, rig.deps.delivery, role)
				rig.deps.delivery.takeoverFaults = &takeoverFaultHooks{}
				setTakeoverFaults(t, *rig.deps.delivery, takeoverFaultSet{skipClaimHandover: func(claimed string) bool { return claimed == role }})
				claim()
				release = failClosed(t, rig)
				sweepOnce(testwait.Context(t), rig.harness.config)
			} else {
				claim()
				item := newEnvelope("agent", topic, "a role message whose forward starts once the view cannot tell "+unsureProject)
				event = item.EventID
				cfg := rig.harness.config
				forward, ok := resolveRoleForward(cfg, item, "")
				if !ok || forward.sessionID != holderID {
					t.Fatalf("the role lane resolved %+v (%t) for %s while %s is public, want a forward to %s", forward, ok, role, unsureProject, holderID)
				}
				release = failClosed(t, rig)
				cfg.roleForwards.enqueue(forward)
				first := rig.awaitStored(t, start, "the message kept or forwarded once the view cannot tell "+unsureProject, func(message privateRigStored) bool {
					return message.item.EventID == event
				})
				if want := contracts.PrivateSubject(unsureProject, bus.KeptRoleSubject(role)); first.subject != want {
					t.Fatalf("the message whose forward started while the view cannot tell %s is stored on %s, want it kept on %s", unsureProject, first.subject, want)
				}
				awaitKeptHandoversIdle(t, &cfg, role)
			}

			holder.requireNoFrame(t, event, unsureQuiet)
			if forwarded := onAgentSubject(t, rig, start, holderID, func(message privateRigStored) bool { return message.item.EventID == event }); len(forwarded) != 0 {
				t.Fatalf("the message is stored on %v while the view cannot tell %s, want nothing of it on %s's agent subject in either form", subjectsOf(forwarded), unsureProject, holderID)
			}

			want, answers := contracts.LegacyAgentSubject(holderID), projectPublic
			if row.keyArrives {
				rig.awaitApplied(t, rig.putValue(t, unsureValue))
				want, answers = agentIn(unsureProject, holderID), projectPrivate
			}
			answerAgain(t, rig, release, answers)
			requireForwardStored(t, rig, start, "the message's forward once the view answers "+unsureProject, event, want, topic)
			if subject := envoySubject(holder.awaitFrame(t, event)); subject != contracts.LegacyAgentSubject(holderID) {
				t.Fatalf("the holder's frame of the message names %q in Envoy-Subject, want the public %s", subject, contracts.LegacyAgentSubject(holderID))
			}
			if took := holder.framesOf(event, unsureQuiet); took != 1 {
				t.Fatalf("%s took %d frames of the message once the view answered %s, want 1", holderID, took, unsureProject)
			}
		})
	}
}

// Each other copy of a message whose reader reads one form only is made in neither form while the
// view cannot tell the message's project, and is made once the view answers, in the form of that
// answer. Each row is a fresh listener (newUnsureRig) whose view fails closed (failClosed) before
// the copy is due:
//
//   - route_wake: the wake report a route raises for a role of UNSURE (reportRoleWake) is stored
//     on no form of the wake topic, and on the public one once UNSURE answers public; the Legion
//     daemon's wake durable filters on the public form alone;
//   - sweep_wake: the sweep raises no wake report for a role of UNSURE whose kept copy waits
//     (raiseKeptRoleWake), and its next pass raises it on the public topic;
//   - delivery_exception: the exception of a role lane's message (applyDeliveryOutcome) and of a
//     publish refused 404 (publishRefusalException) travel on no form of the exception lane, and
//     on the public lane once UNSURE answers public; the exception a fan-out refusal owes for a
//     message the stream delivers again is not made, and the outcome asks for the message back
//     with no attempt recorded;
//   - handoff: a message of UNSURE, stored in UNSURE's private form on the agent subject of a
//     stopped Legion agent while UNSURE's key stood, is handed to no daemon while the view cannot
//     tell UNSURE: the hand-off is stored on no form of the hand-off subject, the durable keeps
//     the message unacknowledged and reports no wake, and a role publish's hand-off answers that
//     nothing was handed off. UNSURE's key is deleted meanwhile, and once UNSURE answers public
//     the durable's next delivery hands the message off on the public subject and acknowledges it;
//   - handover_direct_copy: a send naming UNSURE that a replaced session never read is copied to
//     no form of its successor's agent subject by a handover pass run while the view cannot tell
//     UNSURE, and with UNSURE's key deleted meanwhile the pass the view's answer starts copies it
//     to the successor's public agent subject, where the successor takes it;
//   - dead_letter: a kept copy of UNSURE whose hour ended is sent as a dead letter on no form of
//     its sender's agent subject by a walk made while the view cannot tell UNSURE, and the
//     handover the view's answer starts sends it on the public one, where the sender takes it.
//
// Negative control: with each writer making its copy whatever the view answers, in the form
// projectAnswer.form gives, every row fails, its copy stored or published in UNSURE's private form.
func TestACopyReadInOneFormWaitsForTheViewToTellItsProject(t *testing.T) {
	t.Parallel()

	t.Run("route_wake", func(t *testing.T) {
		const role = "legion-unsure-unsure-81-architect"
		rig := newUnsureRig(t, privateRigOptions{}, false)
		wakes := rig.watchCore(t, bus.LegionWakeTopic, contracts.PrivateSubject("*", bus.LegionWakeTopic))
		release := failClosed(t, rig)
		before := rig.lastSeq(t)
		reportRoleWake(rig.deps, rig.harness.config.logger, role)
		if heard := wakes.heard(unsureQuiet); len(heard) != 0 {
			t.Fatalf("the wake of %s travelled on %v while the view cannot tell %s, want it held", role, subjectsOfMsgs(heard), unsureProject)
		}
		answerAgain(t, rig, release, projectPublic)
		requireWakeStoredOnce(t, rig, before, "the wake of a role of "+unsureProject+" once the view answers", `"kind":"role_message","role":"`+role+`"`, bus.LegionWakeTopic)
	})

	t.Run("sweep_wake", func(t *testing.T) {
		const role = "legion-unsure-unsure-82-architect"
		rig := newUnsureRig(t, privateRigOptions{}, false)
		payload := `"kind":"role_message","role":"` + role + `"`
		start := rig.lastSeq(t)
		answer := rig.post(t, rig.token(unsureSender, unsureMember, unsureProject), "/v1/messages/publish",
			publishFields(unsureSender, contracts.RoleTopicPrefix+role, "a role message of "+unsureProject+" nobody holds"))
		requireStatus(t, answer, http.StatusAccepted, "a message to "+role+", which no session holds")
		requireWakeStoredOnce(t, rig, start, "the route's wake of "+role, payload, bus.LegionWakeTopic)
		awaitKeptHandoversIdle(t, rig.deps.delivery, role)

		release := failClosed(t, rig)
		before := rig.lastSeq(t)
		ctx := testwait.Context(t)
		raiseKeptRoleWake(ctx, rig.harness.config, role, 1)
		if subjects := rig.subjectsOf(t, before, func(item contracts.Envelope) bool { return strings.Contains(item.Payload, payload) }); len(subjects) != 0 {
			t.Fatalf("the sweep's wake of %s is stored on %v while the view cannot tell %s, want none raised", role, subjects, unsureProject)
		}
		answerAgain(t, rig, release, projectPublic)
		raiseKeptRoleWake(ctx, rig.harness.config, role, 1)
		requireWakeStoredOnce(t, rig, before, "the sweep's wake of a role of "+unsureProject+" once the view answers", payload, bus.LegionWakeTopic)
	})

	t.Run("delivery_exception", func(t *testing.T) {
		const recipient = "ses_unsure_exception_recipient"
		rig := newUnsureRig(t, privateRigOptions{}, false)
		cfg := rig.harness.config
		exceptions := rig.watchCore(t, bus.ExceptionTopicPrefix+">", contracts.PrivateSubject("*", bus.ExceptionTopicPrefix+">"))
		lane := newEnvelope("agent", contracts.RoleTopicPrefix+"legion-unsure-unsure-83-reviewer", "a role lane message whose forward failed")
		refused := newEnvelope("agent", contracts.RoleTopicPrefix+"legion-unsure-unsure-84-reviewer", "a role publish refused 404")
		fanned := newEnvelope("agent", "notifications.legion.unsure.UNSURE-85", "a message of "+unsureProject+" a follower refuses")
		if project := topicProject(fanned.Topic); project != unsureProject {
			t.Fatalf("topic %s names project %q, want %s", fanned.Topic, project, unsureProject)
		}
		refusal := fanoutRefusalOutcome(recipient, fanned, followedTopicModeUnreadable, "", true)
		refusal.redelivers = true

		release := failClosed(t, rig)
		applyDeliveryOutcome(cfg, lane, deliveryOutcome{sessionID: recipient, exceptionReason: "delivery_failed"})
		publishRefusalException(cfg.client, cfg.logger, nil, rig.view, refused, roles.Resolution{State: roles.Unclaimed})
		if !applyDeliveryOutcome(cfg, fanned, refusal) {
			t.Fatalf("a fan-out refusal of a message the stream delivers again asked for no retry while the view cannot tell %s, want the message given back", unsureProject)
		}
		if cfg.attemptCache.Seen(fanned.DedupeKey, recipient) {
			t.Fatalf("the fan-out refusal given back recorded an attempt for %s, so the message's next delivery would be skipped as one already made", recipient)
		}
		if heard := exceptions.heard(unsureQuiet); len(heard) != 0 {
			t.Fatalf("delivery exceptions travelled on %v while the view cannot tell %s, want none in either form", subjectsOfMsgs(heard), unsureProject)
		}

		answerAgain(t, rig, release, projectPublic)
		if applyDeliveryOutcome(cfg, fanned, refusal) {
			t.Fatalf("the fan-out refusal asked for a retry once the view answers %s, want its exception published", unsureProject)
		}
		want := map[string]bool{
			bus.ExceptionTopicPrefix + lane.Topic:    true,
			bus.ExceptionTopicPrefix + refused.Topic: true,
			bus.ExceptionTopicPrefix + fanned.Topic:  true,
		}
		var heard []*natsgo.Msg
		testwait.Eventually(t, "the three held exceptions once the view answers "+unsureProject, func() bool {
			heard = append(heard, exceptions.heard(100*time.Millisecond)...)
			return len(heard) >= len(want)
		})
		heard = append(heard, exceptions.heard(unsureQuiet)...)
		if len(heard) != len(want) {
			t.Fatalf("the exceptions travelled on %v once the view answered %s, want once on each of the three public lanes", subjectsOfMsgs(heard), unsureProject)
		}
		for _, message := range heard {
			if !want[message.Subject] {
				t.Fatalf("an exception travelled on %s once the view answered %s public, want the public lanes %v", message.Subject, unsureProject, subjectsOfMsgs(heard))
			}
			delete(want, message.Subject)
		}
	})

	t.Run("handoff", func(t *testing.T) {
		const stopped, issue, durable = "ses_unsure_stopped_agent", "UNSURE-86", "unsure-handoff"
		rig := newUnsureRig(t, privateRigOptions{}, true)
		token := legionagents.RoleToken("unsure", issue, "implementer")
		rig.withLegionAgent(t, legionagents.Entry{
			SessionID: stopped, LegionProject: "unsure", Issue: issue, Role: "implementer",
			RoleToken: token, Title: "Legion implementer · " + issue, Harness: "omp", StartedAt: "2026-11-28T03:00:00Z",
		})
		public := listenerwire.LegionHandoffSubject("unsure", stopped)
		handoffs := rig.watchCore(t, public, contracts.PrivateSubject("*", public))
		handedOff := func(event string) func(privateRigStored) bool {
			return func(message privateRigStored) bool {
				var wire listenerwire.LegionHandoff
				return json.Unmarshal(message.data, &wire) == nil && wire.Envelope.EventID == event
			}
		}

		release := failClosed(t, rig)
		// UNSURE's owner makes it public while the view cannot tell.
		rig.awaitApplied(t, rig.deleteKey(t, unsureProject))
		before := rig.lastSeq(t)
		ctx := testwait.Context(t)
		roleMessage := newEnvelope("agent", contracts.RoleTopicPrefix+token, "a message to the stopped agent's role")
		if handed, err := rig.deps.handoff.handOffToLegion(ctx, legionHandoffTarget{envelope: roleMessage, roleToken: token}); handed != nil || !errors.Is(err, errProjectUnconfirmed) {
			t.Fatalf("the hand-off of a role message answered (%+v, %v) while the view cannot tell %s, want nothing handed off and errProjectUnconfirmed", handed, err, unsureProject)
		}
		queued := newEnvelope("agent", contracts.LegacyAgentSubject(stopped), "a message of "+unsureProject+" to a stopped Legion agent")
		rig.bindDurable(t, durable, agentIn(unsureProject, stopped), contracts.LegacyAgentSubject(stopped))
		seq := storeAsDispatch(t, rig, agentIn(unsureProject, stopped), queued)
		if heard := handoffs.heard(unsureQuiet); len(heard) != 0 {
			t.Fatalf("a hand-off travelled on %v while the view cannot tell %s, want none in either form", subjectsOfMsgs(heard), unsureProject)
		}
		if info, err := rig.harness.client.JS().ConsumerInfo(bus.Stream, durable); err != nil || info.AckFloor.Stream >= seq {
			t.Fatalf("the durable's floor is %+v (%v) while the view cannot tell %s, want the message at %d kept unacknowledged", info, err, unsureProject, seq)
		}
		if subjects := rig.subjectsOf(t, before, func(item contracts.Envelope) bool { return strings.Contains(item.Payload, `"session":"`+stopped+`"`) }); len(subjects) != 0 {
			t.Fatalf("a wake of %s is stored on %v while its message waits for the view, want none: its daemon is to answer", stopped, subjects)
		}

		answerAgain(t, rig, release, projectPublic)
		requireStoredOn(t, rig, before, "the hand-off of the queued message once the view answers "+unsureProject, handedOff(queued.EventID), public)
		awaitDurableState(t, rig.harness.client, durable, 0, seq)
		handed, err := rig.deps.handoff.handOffToLegion(ctx, legionHandoffTarget{envelope: roleMessage, roleToken: token})
		if err != nil || handed == nil || handed.subject != public {
			t.Fatalf("the hand-off of a role message answered (%+v, %v) once the view answers %s public, want it stored on %s", handed, err, unsureProject, public)
		}
	})

	t.Run("handover_direct_copy", func(t *testing.T) {
		const replaced, successor, role = "ses_unsure_replaced", "ses_unsure_successor", "legion-unsure-unsure-87-reviewer"
		rig := newUnsureRig(t, privateRigOptions{knownSessions: true}, true)
		senderToken := rig.token(unsureSender, unsureMember, unsureProject)
		replacedToken := rig.token(replaced, unsureMember, unsureProject)
		rig.register(t, replacedToken, replaced)
		rig.claim(t, replacedToken, replaced, role, "")
		start := rig.lastSeq(t)
		send := rig.post(t, senderToken, "/v1/messages/send", sendFields(unsureSender, replaced, "a send naming "+unsureProject+" its session never reads", unsureProject))
		requireStatus(t, send, http.StatusOK, "a send naming "+unsureProject+" to "+replaced)
		event := eventOf(t, send)
		requireStoredOnce(t, rig, start, "the send naming "+unsureProject, event, agentIn(unsureProject, replaced))
		rig.stop(t, replacedToken, replaced, role)

		successorToken := rig.token(successor, unsureMember, unsureProject)
		heir := rig.startSession(t, successorToken, successor)
		// The claim's own handover is stopped, as on a listener that ended after the claim write,
		// so the record's first pass runs once the view cannot tell UNSURE.
		rig.deps.delivery.takeoverFaults = &takeoverFaultHooks{}
		setTakeoverFaults(t, *rig.deps.delivery, takeoverFaultSet{skipClaimHandover: func(claimed string) bool { return claimed == role }})
		rig.claim(t, successorToken, successor, role, replaced)

		release := failClosed(t, rig)
		// UNSURE's owner makes it public while the view cannot tell.
		rig.awaitApplied(t, rig.deleteKey(t, unsureProject))
		before := rig.lastSeq(t)
		runTakenRoleDrain(rig.harness.config, role)
		heir.requireNoFrame(t, event, unsureQuiet)
		if copied := onAgentSubject(t, rig, before, successor, func(message privateRigStored) bool { return message.item.EventID == event }); len(copied) != 0 {
			t.Fatalf("the replaced session's send is copied to %v while the view cannot tell %s, want nothing of it on %s's agent subject in either form", subjectsOf(copied), unsureProject, successor)
		}

		answerAgain(t, rig, release, projectPublic)
		requireForwardStored(t, rig, before, "the replaced session's send handed to its successor once the view answers "+unsureProject, event,
			contracts.LegacyAgentSubject(successor), contracts.LegacyAgentSubject(successor))
		heir.awaitFrame(t, event)
	})

	t.Run("dead_letter", func(t *testing.T) {
		const role = "legion-unsure-unsure-88-architect"
		rig := newUnsureRig(t, privateRigOptions{}, false)
		senderToken := rig.token(unsureSender, unsureMember, unsureProject)
		sender := rig.startSession(t, senderToken, unsureSender)
		answer := rig.post(t, senderToken, "/v1/messages/publish", publishFields(unsureSender, contracts.RoleTopicPrefix+role, "a role message of "+unsureProject+" nobody takes within its hour"))
		requireStatus(t, answer, http.StatusAccepted, "a message to "+role+", which no session holds")
		awaitKeptHandoversIdle(t, rig.deps.delivery, role)
		deadLetter := func(message privateRigStored) bool {
			return strings.HasPrefix(message.item.DedupeKey, "envoy.dead-letter."+role+".")
		}

		release := failClosed(t, rig)
		before := rig.lastSeq(t)
		// The walk's clock is past the copy's hour, so the copy is owed its dead letter.
		cfg := rig.harness.config
		cfg.now = func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }
		ctx, cancel := context.WithTimeout(testwait.Context(t), roleKeepHandoverWindow)
		defer cancel()
		if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
			t.Fatalf("walk %s's kept lane past the copy's hour while the view cannot tell %s: %v", role, unsureProject, err)
		}
		if letters := onAgentSubject(t, rig, before, unsureSender, deadLetter); len(letters) != 0 {
			t.Fatalf("the copy's dead letter is stored on %v while the view cannot tell %s, want none on %s's agent subject in either form", subjectsOf(letters), unsureProject, unsureSender)
		}

		answerAgain(t, rig, release, projectPublic)
		letter := requireStoredOn(t, rig, before, "the copy's dead letter once the view answers "+unsureProject, deadLetter, contracts.LegacyAgentSubject(unsureSender))
		sender.awaitFrame(t, letter.item.EventID)
	})
}

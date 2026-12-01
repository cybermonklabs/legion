package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	limitedPub   = "PUB"
	limitedPriv  = "PRIV"
	limitedOther = "OTHER"

	limitedPerson  = "limited@example.com"
	limitedPubOnly = "pubonly@example.com"
	limitedFull    = "full@example.com"
	limitedTurning = "turning@example.com"
	limitedWitness = "witness@example.com"

	limitedChannelPriv  = "C01LIMPRIV"
	limitedChannelOther = "C02LIMOTHER"

	limitedPubRole   = "legion-pub-pub-3-reviewer"
	limitedOtherRole = "legion-other-other-3-reviewer"
)

// TestLimitedMemberListenerIsolation holds every row for a limited member's session (D6, D9 of
// dispatch://INFRA-6179): the person in limited-members with PUB and PRIV, the token listing PUB
// only (no private project); and the person limited-members gives PUB alone, whose token lists
// PRIV and whom PRIV's value names.
func TestLimitedMemberListenerIsolation(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, roleLane: true})
	rig.putValue(t, privatebucket.NewProject(limitedPriv, []string{limitedChannelPriv}, []string{limitedPerson, limitedWitness, limitedPubOnly}))
	rig.putValue(t, privatebucket.NewLimitedMembers(map[string][]string{
		limitedPerson:  {limitedPriv, limitedPub},
		limitedPubOnly: {limitedPub},
	}))
	rig.startView(t)
	rig.awaitCurrent(t)

	const (
		senderSession  = "ses_lim_sender"
		limitedSession = "ses_lim_main"
		wideSession    = "ses_lim_wide"
		privWitness    = "ses_lim_witness"
		slackSession   = "ses_lim_slack"
		failLimSession = "ses_lim_fail_limited"
		failFulSession = "ses_lim_fail_full"
		turningSession = "ses_lim_turning"
		pubOnlySession = "ses_lim_pub_only"
	)

	senderToken := rig.token(senderSession, limitedFull, limitedPub, limitedPriv, limitedOther)
	limitedToken := rig.token(limitedSession, limitedPerson, limitedPub)
	wideToken := rig.token(wideSession, limitedPerson, limitedPub)
	witnessToken := rig.token(privWitness, limitedWitness, limitedPriv)

	dispatchComment := func(t *testing.T, project string, issue int, body string) contracts.Envelope {
		t.Helper()
		key := fmt.Sprintf("%s-%d", project, issue)
		ev := model.Event{
			ID: 41, IssueKey: &key, Project: project, Seq: 7, Type: "comment.created",
			Actor: payloadPerson, Notify: true, CreatedAt: payloadCreated,
			Payload: comment(key, body),
		}
		topic := fmt.Sprintf("notifications.dispatch.issue.%s.%s.comment.created", project, key)
		return contracts.Envelope{
			EventID:        "evt-" + id.New(),
			Source:         "dispatch",
			SourceEventID:  "ev-" + id.New(),
			Topic:          topic,
			DedupeKey:      "dispatch." + id.New(),
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: body,
			Payload:        payloadJSON(t, ev),
			TraceID:        "trace-" + id.New(),
		}
	}

	storeGithub := func(t *testing.T, owner, repo, kind string) contracts.Envelope {
		t.Helper()
		subject := contracts.GithubRepositoryPrefix(owner, repo) + "." + kind
		item := contracts.Envelope{
			EventID:        "evt-" + id.New(),
			Source:         "github",
			SourceEventID:  "gh-" + id.New(),
			Topic:          subject,
			DedupeKey:      "github." + id.New(),
			IssuedAt:       contracts.NowMillis(),
			PayloadSummary: "github event " + owner + "/" + repo,
			Payload:        fmt.Sprintf(`{"repo":%q}`, owner+"/"+repo),
			TraceID:        "trace-" + id.New(),
		}
		storeAsDispatch(t, rig, subject, item)
		return item
	}

	subscribe := func(t *testing.T, token, session string, topics ...string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.post(t, token, "/v1/interests/subscribe", map[string]any{
			"session_id": session,
			"machine_id": privateRigMachine,
			"dir":        "/tmp/" + session,
			"topics":     topics,
			"delivery":   map[string]any{"consumer": true, "epoch": "epoch-" + session},
		})
	}

	pubTopic := "notifications.dispatch.issue.PUB.PUB-1.>"
	exactGH := "notifications.github.acme.widgets.pr.42"
	wildGH := "notifications.github.>"
	limited := rig.startSession(t, limitedToken, limitedSession, pubTopic, exactGH, wildGH)

	t.Run("seen_project_frames", func(t *testing.T) {
		item := dispatchComment(t, limitedPub, 1, "comment on PUB")
		storeAsDispatch(t, rig, item.Topic, item)
		requireEnvoySubject(t, limited, "PUB dispatch event", item.EventID, item.Topic)
	})

	t.Run("own_inbox", func(t *testing.T) {
		recorder := rig.post(t, senderToken, "/v1/messages/send", sendFields(senderSession, limitedSession, "direct inbox message", ""))
		requireStatus(t, recorder, http.StatusOK, "send to limited session's inbox")
		requireEnvoySubject(t, limited, "own inbox message", eventOf(t, recorder), contracts.LegacyAgentSubject(limitedSession))
	})

	t.Run("own_roles", func(t *testing.T) {
		rig.claim(t, limitedToken, limitedSession, limitedPubRole, "")
		recorder := rig.post(t, senderToken, "/v1/messages/publish", publishFields(senderSession, contracts.RoleTopicPrefix+limitedPub+"."+limitedPubRole, "message for PUB role"))
		requireStatus(t, recorder, http.StatusOK, "publish to limited member's PUB role")
		limited.awaitFrame(t, eventOf(t, recorder))
	})

	t.Run("github_events", func(t *testing.T) {
		exact := storeGithub(t, "acme", "widgets", "pr.42")
		requireEnvoySubject(t, limited, "exact GitHub event", exact.EventID, exact.Topic)

		wild := storeGithub(t, "otherorg", "otherrepo", "issue.99")
		requireEnvoySubject(t, limited, "wildcard GitHub event", wild.EventID, wild.Topic)
	})

	// wide starts registered on PUB (admitted with limitedPerson, token PUB only), and then gets
	// notifications.dispatch.> in its interest row and consumer filter to prove the relay itself
	// withholds OTHER and unlisted PRIV frames even when the consumer carries a broad interest.
	wide := rig.startSession(t, wideToken, wideSession, pubTopic)
	if _, err := rig.deps.registry.Upsert(store.Interest{
		SessionID: wideSession, MachineID: privateRigMachine, Dir: "/tmp/" + wideSession,
	}, []string{contracts.LegacyAgentSubject(wideSession), "notifications.dispatch.>"}); err != nil {
		t.Fatalf("widen stored interest of %s to notifications.dispatch.>: %v", wideSession, err)
	}
	if _, err := rig.consumers.Ensure(context.Background(), wideSession, []string{
		contracts.LegacyAgentSubject(wideSession),
		"notifications.dispatch.>",
	}, 0); err != nil {
		t.Fatalf("widen consumer of %s to notifications.dispatch.>: %v", wideSession, err)
	}

	t.Run("other_project_withheld", func(t *testing.T) {
		other := dispatchComment(t, limitedOther, 2, "comment on OTHER")
		storeAsDispatch(t, rig, other.Topic, other)
		sentinel := dispatchComment(t, limitedPub, 1, "PUB sentinel after OTHER")
		storeAsDispatch(t, rig, sentinel.Topic, sentinel)

		wide.awaitFrame(t, sentinel.EventID)
		wide.requireNoFrame(t, other.EventID, gateQuiet)

		// The limited member's session that this replica has not admitted (a restart forgets
		// every admission) takes no public frame of PUB: while limited-members names anyone the
		// relay cannot tell the session's person, so it holds the frame unacknowledged and relays
		// it once the session registers here again, once.
		rig.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(sessionID string) bool { return sessionID == limitedSession })
		unadmitted := dispatchComment(t, limitedPub, 1, "PUB event to the limited session this replica has not admitted")
		storeAsDispatch(t, rig, unadmitted.Topic, unadmitted)
		limited.requireNoFrame(t, unadmitted.EventID, gateQuiet)
		rig.register(t, limitedToken, limitedSession, pubTopic, exactGH, wildGH)
		requireEnvoySubject(t, limited, "held PUB event once the session registers again", unadmitted.EventID, unadmitted.Topic)
		after := dispatchComment(t, limitedPub, 1, "PUB sentinel after the limited session registers again")
		storeAsDispatch(t, rig, after.Topic, after)
		limited.awaitFrame(t, after.EventID)
		if took := limited.framesOf(unadmitted.EventID, 0); took != 1 {
			t.Fatalf("session %s took %d frames of the PUB event held while unadmitted, want 1", limitedSession, took)
		}
	})

	t.Run("unlisted_private_project", func(t *testing.T) {
		witness := rig.startSession(t, witnessToken, privWitness, "notifications.dispatch.issue.PRIV.PRIV-2.>")
		// wide's consumer filters on PRIV's form of notifications.dispatch.> too while the row
		// holds it (holdPrivateFilter), so the frame of PRIV in either form reaches the relay,
		// whose limited-member rule withholds it.
		release := rig.holdPrivateFilter(t, wideSession, limitedPriv, "notifications.dispatch.>")
		from := rig.harness.logs.Len()
		priv := dispatchComment(t, limitedPriv, 2, "comment on PRIV")
		storeAsDispatch(t, rig, contracts.PrivateSubject(limitedPriv, priv.Topic), priv)
		pubCopyPriv := dispatchComment(t, limitedPriv, 2, "public-subject event of PRIV")
		storeAsDispatch(t, rig, pubCopyPriv.Topic, pubCopyPriv)

		witness.awaitFrame(t, priv.EventID)
		rig.requireWithheld(t, wide, relayWithheldLine, from, contracts.PrivateSubject(limitedPriv, priv.Topic), priv.EventID)
		rig.requireWithheld(t, wide, relayWithheldLine, from, pubCopyPriv.Topic, pubCopyPriv.EventID)
		release()
	})

	t.Run("private_project_outside_limited_members", func(t *testing.T) {
		// A limited member whose token lists PRIV and whom PRIV's value names, while limited-members
		// gives the member PUB alone: its admission gives its consumer PRIV's form of its own agent
		// subject, so a message of PRIV sent to the session reaches the relay. The limited-member
		// rule's private branch alone withholds it (limitedFrameVerdict): its subject wraps the
		// session's own agent subject, which every other rule passes.
		pubOnly := rig.startSession(t, rig.token(pubOnlySession, limitedPubOnly, limitedPriv, limitedPub), pubOnlySession, pubTopic)
		subject := contracts.PrivateSubject(limitedPriv, contracts.LegacyAgentSubject(pubOnlySession))
		if filters := rig.filters(t, pubOnlySession); !slices.Contains(filters, subject) {
			t.Fatalf("consumer filters of %s = %v, want %s, which its admission gives it", pubOnlySession, filters, subject)
		}
		from := rig.harness.logs.Len()
		item := newEnvelope("agent", contracts.LegacyAgentSubject(pubOnlySession), "a message of PRIV to a limited member whom limited-members does not give PRIV")
		storeAsDispatch(t, rig, subject, item)
		rig.requireWithheld(t, pubOnly, relayWithheldLine, from, subject, item.EventID)
	})

	t.Run("subscription_refused", func(t *testing.T) {
		otherTopic := "notifications.dispatch.issue.OTHER.OTHER-5.>"
		requireTopicRefusal(t, subscribe(t, limitedToken, limitedSession, otherTopic), edgeTopicNotInProject, otherTopic)
		requireTopicRefusal(t, subscribe(t, limitedToken, limitedSession, "notifications.dispatch.>"), edgeTopicNotInProject, "notifications.dispatch.>")
	})

	t.Run("role_claim_refused", func(t *testing.T) {
		recorder := rig.post(t, limitedToken, "/v1/roles/set", map[string]any{
			"session_id": limitedSession,
			"role":       limitedOtherRole,
		})
		requireEdgeRefusal(t, recorder, http.StatusForbidden, edgeRoleNotInProject, "claim of OTHER role by limited member")
	})

	t.Run("slack_channels", func(t *testing.T) {
		privChannelTopic := fmt.Sprintf("notifications.slack.%s.%s.>", privateRigSlackTeam, limitedChannelPriv)
		otherChannelTopic := fmt.Sprintf("notifications.slack.%s.%s.>", privateRigSlackTeam, limitedChannelOther)

		// Token lists PUB only: PRIV is not in E, so PRIV's channel is refused.
		pubOnlyToken := rig.token(slackSession, limitedPerson, limitedPub)
		requireTopicRefusal(t, subscribe(t, pubOnlyToken, slackSession, privChannelTopic), edgeTopicNotInProject, privChannelTopic)
		requireTopicRefusal(t, subscribe(t, pubOnlyToken, slackSession, otherChannelTopic), edgeTopicNotInProject, otherChannelTopic)
		requireTopicRefusal(t, subscribe(t, pubOnlyToken, slackSession, "notifications.slack.>"), edgeTopicNotInProject, "notifications.slack.>")

		// Once the token also lists PRIV, PRIV's channel passes and any other channel is still refused.
		withPrivAnswer := sessionAnswer(slackSession, limitedPerson, rig.caller.JKT())
		withPrivAnswer.Projects = []string{limitedPriv, limitedPub}
		withPrivToken := "access-token-of-" + slackSession + "-with-priv"
		rig.broker.Says(withPrivToken, withPrivAnswer)
		requireStatus(t, subscribe(t, withPrivToken, slackSession, privChannelTopic), http.StatusOK, "limited member with PRIV token following PRIV's Slack channel")
		requireTopicRefusal(t, subscribe(t, withPrivToken, slackSession, otherChannelTopic), edgeTopicNotInProject, otherChannelTopic)
		requireTopicRefusal(t, subscribe(t, withPrivToken, slackSession, "notifications.slack.>"), edgeTopicNotInProject, "notifications.slack.>")
	})

	t.Run("fail_closed", func(t *testing.T) {
		topic := "notifications.dispatch.issue.PUB.PUB-10.>"
		lim := rig.startSession(t, rig.token(failLimSession, limitedPerson, limitedPub), failLimSession, topic)
		full := rig.startSession(t, rig.token(failFulSession, limitedFull, limitedPub), failFulSession, topic)

		release := rig.holdConfirmations(t)
		t.Cleanup(release)
		rig.clock.advance(privatebucket.FailClosedAfter + time.Second)
		testwait.Eventually(t, "the view to fail closed", func() bool { return !rig.viewCurrent() })

		ev := dispatchComment(t, limitedPub, 10, "PUB event while failed closed")
		seq := storeAsDispatch(t, rig, ev.Topic, ev)

		// While the view has failed closed it cannot tell who is limited, so the frames of every
		// session whose token names a person, a full member's as a limited member's, are held
		// unacknowledged in S4: each consumer delivers the message again (requireHeld).
		rig.requireHeld(t, full, seq, ev.EventID)
		rig.requireHeld(t, lim, seq, ev.EventID)

		release()
		rig.awaitCurrent(t)
		requireEnvoySubject(t, lim, "held PUB event once confirmed again", ev.EventID, ev.Topic)
		requireEnvoySubject(t, full, "held PUB event to full member once confirmed again", ev.EventID, ev.Topic)
	})

	t.Run("becomes_limited", func(t *testing.T) {
		turningToken := rig.token(turningSession, limitedTurning, limitedPub)
		turning := rig.startSession(t, turningToken, turningSession, "notifications.dispatch.>")

		// While still a full member, OTHER's frame arrives.
		before := dispatchComment(t, limitedOther, 11, "OTHER before becoming limited")
		storeAsDispatch(t, rig, before.Topic, before)
		requireEnvoySubject(t, turning, "OTHER frame while still full member", before.EventID, before.Topic)

		// Put limited-members naming limitedTurning with PUB only: the next OTHER frame is withheld at once.
		rev := rig.putValue(t, privatebucket.NewLimitedMembers(map[string][]string{
			limitedPerson:  {limitedPriv, limitedPub},
			limitedTurning: {limitedPub},
		}))
		rig.awaitApplied(t, rev)

		after := dispatchComment(t, limitedOther, 11, "OTHER after becoming limited")
		storeAsDispatch(t, rig, after.Topic, after)
		sentinel := dispatchComment(t, limitedPub, 11, "PUB sentinel after becoming limited")
		storeAsDispatch(t, rig, sentinel.Topic, sentinel)

		turning.awaitFrame(t, sentinel.EventID)
		turning.requireNoFrame(t, after.EventID, gateQuiet)
	})

	t.Run("forged_limited_members_value", func(t *testing.T) {
		rig.awaitApplied(t, rig.forgeValue(t, privatebucket.LimitedMembersKey, []byte(forgedValue)))

		other := dispatchComment(t, limitedOther, 12, "OTHER after forged limited-members")
		storeAsDispatch(t, rig, other.Topic, other)
		pub := dispatchComment(t, limitedPub, 12, "PUB after forged limited-members")
		storeAsDispatch(t, rig, pub.Topic, pub)

		wide.awaitFrame(t, pub.EventID)
		wide.requireNoFrame(t, other.EventID, gateQuiet)
	})

	t.Run("forged_limited_members_on_new_listener", func(t *testing.T) {
		fresh := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, roleLane: true})
		fresh.forgeValue(t, privatebucket.LimitedMembersKey, []byte(forgedValue))
		fresh.startView(t)
		fresh.awaitCurrent(t)

		const (
			personSession  = "ses_s6_person"
			serviceSession = "ses_s6_service"
			topic          = "notifications.dispatch.issue.PUB.PUB-30.>"
			role           = "legion-pub-pub-30-reviewer"
		)
		personToken := fresh.token(personSession, limitedFull, limitedPub)
		serviceToken := fresh.token(serviceSession, "", limitedPub)
		person := fresh.startSession(t, personToken, personSession, topic)
		service := fresh.startSession(t, serviceToken, serviceSession, topic)

		claim := fresh.post(t, personToken, "/v1/roles/set", map[string]any{
			"session_id": personSession,
			"role":       role,
		})
		requireStatus(t, claim, http.StatusServiceUnavailable, "person role claim while limited-members holds only a forged value")
		if code := answerCode(claim); code != privateProjectsUnconfirmedCode {
			t.Fatalf("role claim error code = %q, want %q", code, privateProjectsUnconfirmedCode)
		}

		ev := dispatchComment(t, limitedPub, 30, "PUB event during S6")
		seq := storeAsDispatch(t, fresh, ev.Topic, ev)

		// Service token (names no person) is served as usual.
		requireEnvoySubject(t, service, "PUB event to service token in S6", ev.EventID, ev.Topic)
		// Person session has its frame held unacknowledged: its consumer delivers it again.
		fresh.requireHeld(t, person, seq, ev.EventID)

		// A valid limited-members value releases the held frame and allows the role claim.
		rev := fresh.putValue(t, privatebucket.NewLimitedMembers(map[string][]string{}))
		fresh.awaitApplied(t, rev)
		requireEnvoySubject(t, person, "held PUB event once valid limited-members arrives", ev.EventID, ev.Topic)
		fresh.claim(t, personToken, personSession, role, "")
	})

	t.Run("absent_limited_members_holds_nothing", func(t *testing.T) {
		fresh := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
		fresh.startView(t)
		fresh.awaitCurrent(t)

		const (
			personSession = "ses_absent_person"
			topic         = "notifications.dispatch.issue.PUB.PUB-40.>"
		)
		person := fresh.startSession(t, fresh.token(personSession, limitedFull, limitedPub), personSession, topic)
		ev := dispatchComment(t, limitedPub, 40, "PUB event with no limited-members key")
		storeAsDispatch(t, fresh, ev.Topic, ev)
		requireEnvoySubject(t, person, "PUB event with absent limited-members", ev.EventID, ev.Topic)
		if filters := fresh.filters(t, personSession); !slices.Contains(filters, topic) {
			t.Fatalf("consumer filters of %s = %v, want %s", personSession, filters, topic)
		}

		// With no limited-members key, a public frame of a session this replica has not admitted
		// passes as it always has.
		fresh.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(sessionID string) bool { return sessionID == personSession })
		unadmitted := dispatchComment(t, limitedPub, 40, "PUB event to a session this replica has not admitted, with no limited-members key")
		storeAsDispatch(t, fresh, unadmitted.Topic, unadmitted)
		requireEnvoySubject(t, person, "PUB event to an unadmitted session with absent limited-members", unadmitted.EventID, unadmitted.Topic)
		if _, admitted := fresh.deps.consumers.admissions.admission(personSession); admitted {
			t.Fatalf("%s is admitted again; the row needs it unadmitted when its frame is relayed", personSession)
		}
	})
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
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

// TestLimitedMemberListenerIsolation holds every row for a limited member's session: the person
// in limited-members with PUB and PRIV, the token listing PUB
// only (no private project); and the person limited-members gives PUB alone, whose token lists
// PRIV and whom PRIV's value names.
func TestLimitedMemberListenerIsolation(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, roleLane: true})
	rig.putValue(t, rig.projectValue(limitedPriv, []string{limitedChannelPriv}, []string{limitedPerson, limitedWitness, limitedPubOnly}))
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
		failOthSession = "ses_lim_fail_other"
		turningSession = "ses_lim_turning"
		pubOnlySession = "ses_lim_pub_only"
		failSlkSession = "ses_lim_fail_slack"
		unconfSlkSess  = "ses_lim_unconfirmed_slack"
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

	subscribeOn := func(t *testing.T, on *privateRig, token, session string, topics ...string) *httptest.ResponseRecorder {
		t.Helper()
		return on.post(t, token, "/v1/interests/subscribe", map[string]any{
			"session_id": session,
			"machine_id": privateRigMachine,
			"dir":        "/tmp/" + session,
			"topics":     topics,
			"delivery":   map[string]any{"consumer": true, "epoch": "epoch-" + session},
		})
	}
	subscribe := func(t *testing.T, token, session string, topics ...string) *httptest.ResponseRecorder {
		t.Helper()
		return subscribeOn(t, rig, token, session, topics...)
	}

	// listedSessionsOn is the session of each row GET /v1/sessions answers token on the rig on.
	listedSessionsOn := func(t *testing.T, on *privateRig, token string) []string {
		t.Helper()
		recorder := on.call(t, http.MethodGet, token, "/v1/sessions", "")
		requireStatus(t, recorder, http.StatusOK, "GET /v1/sessions")
		var rows []listenerwire.SessionInfo
		if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode the session list %s: %v", recorder.Body.String(), err)
		}
		listed := make([]string, 0, len(rows))
		for _, row := range rows {
			listed = append(listed, row.SessionID)
		}
		return listed
	}
	listedSessions := func(t *testing.T, token string) []string {
		t.Helper()
		return listedSessionsOn(t, rig, token)
	}

	// requireUnconfirmed fails the test unless recorder is the 503 private_projects_unconfirmed.
	requireUnconfirmed := func(t *testing.T, recorder *httptest.ResponseRecorder, what string) {
		t.Helper()
		requireStatus(t, recorder, http.StatusServiceUnavailable, what)
		if code := answerCode(recorder); code != privateProjectsUnconfirmedCode {
			t.Fatalf("%s answered code %q, want %q", what, code, privateProjectsUnconfirmedCode)
		}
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
		// subject, so a message of PRIV sent to the session reaches the relay, and privateVerdict
		// passes it, since the admission sees PRIV. The row proves that the relay weighs a limited
		// member's frame by the projects limited-members gives the member and not by its token's
		// (edgeWithholds, limitedFrameVerdict): PRIV is none of them, so the frame is withheld,
		// though it is on the session's own agent subject.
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

		release := rig.failClosed(t)

		ev := dispatchComment(t, limitedPub, 10, "PUB event while failed closed")
		seq := storeAsDispatch(t, rig, ev.Topic, ev)

		// While the view has failed closed it follows the last valid limited-members value, which
		// does not name the full member: its session takes the public frame. The limited member's
		// frame is held unacknowledged meanwhile: its consumer delivers the message again
		// (requireHeld), and the session takes it once the view is confirmed again.
		requireEnvoySubject(t, full, "PUB event to the full member while failed closed", ev.EventID, ev.Topic)
		rig.requireHeld(t, lim, seq, ev.EventID)

		release()
		rig.awaitCurrent(t)
		requireEnvoySubject(t, lim, "held PUB event once confirmed again", ev.EventID, ev.Topic)
	})

	t.Run("fail_closed_requests", func(t *testing.T) {
		ownTopic := "notifications.dispatch.issue.PUB.PUB-10.>"
		otherTopic := "notifications.dispatch.issue.OTHER.OTHER-10.>"
		limToken := rig.token(failLimSession, limitedPerson, limitedPub)
		fullToken := rig.token(failFulSession, limitedFull, limitedPub)
		rig.awaitCurrent(t)
		rig.startSession(t, rig.token(failOthSession, limitedFull, limitedOther), failOthSession, otherTopic)

		release := rig.failClosed(t)

		// The limited member's requests are held to every project the last valid limited-members
		// value names for it, and the full member's to none. So the limited member's registration
		// of PUB's topic is served, its registration of OTHER's topic is refused as the edge
		// refuses one, and its session list shows no session of OTHER alone, which the full
		// member's shows.
		requireStatus(t, subscribe(t, limToken, failLimSession, ownTopic), http.StatusOK, "the limited member's registration of PUB's topic while the view has failed closed")
		requireTopicRefusal(t, subscribe(t, limToken, failLimSession, otherTopic), edgeTopicNotInProject, otherTopic)
		if listed := listedSessions(t, limToken); slices.Contains(listed, failOthSession) {
			t.Fatalf("GET /v1/sessions of the limited member while the view has failed closed lists %s, a session of OTHER alone: %v", failOthSession, listed)
		}
		if listed := listedSessions(t, fullToken); !slices.Contains(listed, failOthSession) {
			t.Fatalf("GET /v1/sessions of the full member while the view has failed closed lists no %s: %v", failOthSession, listed)
		}

		release()
		rig.awaitCurrent(t)
	})

	t.Run("fail_closed_unseen_private_project", func(t *testing.T) {
		// HUSH is a private project that limited-members gives the limited member, whose value
		// does not name the member though its token lists HUSH. While the view has failed closed,
		// the member's requests are held to the projects whose last record in the view it sees:
		// PUB, which never held a key, and not HUSH. So its registration of PUB's topic is served,
		// its registration of HUSH's topic is refused as the edge refuses one, and its session
		// list shows no session of HUSH alone.
		const (
			hush        = "HUSH"
			limSession  = "ses_lim_unseen_limited"
			hushSession = "ses_lim_unseen_hush"
			ownTopic    = "notifications.dispatch.issue.PUB.PUB-50.>"
			hushTopic   = "notifications.dispatch.issue.HUSH.HUSH-50.>"
		)
		fresh := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
		fresh.putValue(t, fresh.projectValue(hush, nil, []string{limitedWitness}))
		fresh.putValue(t, privatebucket.NewLimitedMembers(map[string][]string{limitedPerson: {hush, limitedPub}}))
		fresh.startView(t)
		fresh.awaitCurrent(t)
		limToken := fresh.token(limSession, limitedPerson, hush, limitedPub)
		fresh.startSession(t, limToken, limSession, ownTopic)
		fresh.startSession(t, fresh.token(hushSession, limitedWitness, hush), hushSession, hushTopic)

		release := fresh.failClosed(t)

		requireStatus(t, subscribeOn(t, fresh, limToken, limSession, ownTopic), http.StatusOK, "the limited member's registration of PUB's topic while the view has failed closed")
		requireTopicRefusal(t, subscribeOn(t, fresh, limToken, limSession, hushTopic), edgeTopicNotInProject, hushTopic)
		if listed := listedSessionsOn(t, fresh, limToken); slices.Contains(listed, hushSession) {
			t.Fatalf("GET /v1/sessions of the limited member while the view has failed closed lists %s, a session of HUSH alone, whose value does not name the member: %v", hushSession, listed)
		}

		release()
		fresh.awaitCurrent(t)
	})

	// requireRowFollows fails the test unless session's stored interest row holds topic.
	requireRowFollows := func(t *testing.T, session, topic, when string) {
		t.Helper()
		row, err := rig.harness.registry.Get(context.Background(), session)
		if err != nil {
			t.Fatalf("read the interest row of %s %s: %v", session, when, err)
		}
		if !slices.Contains(row.Topics, topic) {
			t.Fatalf("the interest row of %s %s holds %v, want %s still", session, when, row.Topics, topic)
		}
	}
	privSlackTopic := fmt.Sprintf("notifications.slack.%s.%s.>", privateRigSlackTeam, limitedChannelPriv)

	t.Run("fail_closed_slack_follow", func(t *testing.T) {
		// The limited member follows PRIV's Slack channel; its limitation holds it to PRIV, whose
		// value names the channel. While the view has failed closed, the member's limitation is
		// read from the last valid values, and so is the project of the channel its topic names
		// (privateProjects.limitedSlackChannel): its heartbeat naming the topic is served, and so is
		// a registration of PUB's topic alone, whose plan holds the stored row's topics, and the
		// stored row still holds the Slack topic after each. Once the view is confirmed again, the
		// member's heartbeat is served and its row still holds the topic.
		pubTopic := "notifications.dispatch.issue.PUB.PUB-60.>"
		token := rig.token(failSlkSession, limitedPerson, limitedPriv, limitedPub)
		rig.awaitCurrent(t)
		requireStatus(t, subscribe(t, token, failSlkSession, privSlackTopic), http.StatusOK, "the limited member's registration of PRIV's Slack channel")

		release := rig.failClosed(t)
		requireStatus(t, subscribe(t, token, failSlkSession, privSlackTopic), http.StatusOK, "the limited member's heartbeat naming PRIV's Slack channel while the view has failed closed")
		requireRowFollows(t, failSlkSession, privSlackTopic, "after its heartbeat while the view has failed closed")
		requireStatus(t, subscribe(t, token, failSlkSession, pubTopic), http.StatusOK, "the limited member's registration of PUB's topic while the view has failed closed")
		requireRowFollows(t, failSlkSession, privSlackTopic, "after its registration of PUB's topic while the view has failed closed")

		release()
		rig.awaitCurrent(t)
		requireStatus(t, subscribe(t, token, failSlkSession, privSlackTopic), http.StatusOK, "the limited member's heartbeat naming PRIV's Slack channel once the view is confirmed again")
		requireRowFollows(t, failSlkSession, privSlackTopic, "once the view is confirmed again")
	})

	t.Run("unconfirmed_key_slack_follow", func(t *testing.T) {
		// While the view is current, another project's key holds a value that is no record, so that
		// project answers unknown and the view cannot tell each channel's project. The project of
		// the channel a limited member's Slack topic names is then read from the last valid values
		// (privateProjects.limitedSlackChannel): the member's registration of PRIV's Slack channel
		// and its heartbeat naming it are each served, and its stored row holds the topic after each.
		const broken = "BROKE"
		token := rig.token(unconfSlkSess, limitedPerson, limitedPriv, limitedPub)
		rig.awaitCurrent(t)
		rig.awaitApplied(t, rig.forgeValue(t, broken, []byte(forgedValue)))
		t.Cleanup(func() { rig.awaitApplied(t, rig.deleteKey(t, broken)) })
		requireViewAnswer(t, rig.view, broken, projectUnknown, "once its key holds a value that is no record")
		if !rig.viewCurrent() {
			t.Fatal("the view is not current once BROKE's key holds a value that is no record, want it current")
		}

		requireStatus(t, subscribe(t, token, unconfSlkSess, privSlackTopic), http.StatusOK, "the limited member's registration of PRIV's Slack channel while BROKE answers unknown")
		requireRowFollows(t, unconfSlkSess, privSlackTopic, "after its registration while BROKE answers unknown")
		requireStatus(t, subscribe(t, token, unconfSlkSess, privSlackTopic), http.StatusOK, "the limited member's heartbeat naming PRIV's Slack channel while BROKE answers unknown")
		requireRowFollows(t, unconfSlkSess, privSlackTopic, "after its heartbeat while BROKE answers unknown")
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
		fresh.startView(t)
		fresh.awaitCurrent(t)

		const (
			personSession     = "ses_forged_person"
			serviceSession    = "ses_forged_service"
			unadmittedSession = "ses_forged_unadmitted"
			topic             = "notifications.dispatch.issue.PUB.PUB-30.>"
			otherTopic        = "notifications.dispatch.issue.OTHER.OTHER-30.>"
			role              = "legion-pub-pub-30-reviewer"
		)
		personToken := fresh.token(personSession, limitedFull, limitedPub)
		serviceToken := fresh.token(serviceSession, "", limitedPub)
		person := fresh.startSession(t, personToken, personSession, topic)
		service := fresh.startSession(t, serviceToken, serviceSession, topic)
		// Start unadmittedSession on a service token before forging limited-members, then drop
		// its in-memory admission as a listener restart does: its consumer exists and receives
		// PUB-30 frames, and the relay must hold them unacknowledged while limitation is unknown.
		unadmitted := fresh.startSession(t, fresh.token(unadmittedSession, "", limitedPub), unadmittedSession, topic)
		fresh.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(sessionID string) bool { return sessionID == unadmittedSession })
		// The first value of limited-members this listener reads is no record, so it has seen no
		// valid value of the key and cannot tell who is limited.
		fresh.awaitApplied(t, fresh.forgeValue(t, privatebucket.LimitedMembersKey, []byte(forgedValue)))

		// Every request of a token that names a person is 503: a registration of another
		// project's topic, the session list and a role claim.
		requireUnconfirmed(t, subscribeOn(t, fresh, personToken, personSession, otherTopic),
			"person registration of OTHER's topic while limited-members holds only a forged value")
		requireUnconfirmed(t, fresh.call(t, http.MethodGet, personToken, "/v1/sessions", ""),
			"person session list while limited-members holds only a forged value")
		requireUnconfirmed(t, fresh.post(t, personToken, "/v1/roles/set", map[string]any{
			"session_id": personSession,
			"role":       role,
		}), "person role claim while limited-members holds only a forged value")

		ev := dispatchComment(t, limitedPub, 30, "PUB event while limited-members holds only a forged value")
		seq := storeAsDispatch(t, fresh, ev.Topic, ev)

		// Service token (names no person) is served as usual.
		requireEnvoySubject(t, service, "PUB event to a service token while limited-members holds only a forged value", ev.EventID, ev.Topic)
		// Person session and unadmitted session each have their frame held unacknowledged: their
		// consumers deliver it again.
		fresh.requireHeld(t, person, seq, ev.EventID)
		fresh.requireHeld(t, unadmitted, seq, ev.EventID)

		// A valid limited-members value releases the held frames and allows the role claim.
		rev := fresh.putValue(t, privatebucket.NewLimitedMembers(map[string][]string{}))
		fresh.awaitApplied(t, rev)
		requireEnvoySubject(t, person, "held PUB event once valid limited-members arrives", ev.EventID, ev.Topic)
		requireEnvoySubject(t, unadmitted, "held PUB event to unadmitted session once valid limited-members arrives", ev.EventID, ev.Topic)
		fresh.claim(t, personToken, personSession, role, "")
	})

	t.Run("held_limited_members_after_carry_ends_before_drop", func(t *testing.T) {
		// A recreated empty bucket carries limited-members for one reconcile period; once that
		// carry has ended and before endCarry removes the key from v.held, getLocked returns
		// !ok while v.held still contains limited-members. limitationLocked must answer
		// limitUnknown rather than limitNone, so a person's /v1 request is answered 503.
		// Drive the view without starting its probe loop so endCarry does not race the check.
		fresh := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
		data, err := privatebucket.Encode(privatebucket.NewLimitedMembers(map[string][]string{limitedPerson: {limitedPub}}), 1<<20)
		if err != nil {
			t.Fatalf("encode limited-members: %v", err)
		}
		fresh.view.mu.Lock()
		fresh.view.state = privateProjectsWatched
		fresh.view.confirmedAt = fresh.view.now()
		fresh.view.mu.Unlock()
		cache := privateProjectsCopy{v: fresh.view}
		cache.BeginRead(kvwatch.Read{Epoch: 1})
		cache.Apply(kvwatch.Entry{Key: privatebucket.LimitedMembersKey, Revision: 1, Value: data, Op: kvwatch.OpPut}, kvwatch.Read{Epoch: 1})
		cache.CompleteRead(kvwatch.Read{Epoch: 1, LastSeq: 1})
		// A recreated empty read carries limited-members; advance past carryUntil without calling
		// endCarry so getLocked returns !ok while limited-members stays in v.held.
		cache.BeginRead(kvwatch.Read{Epoch: 2, Recreated: true})
		cache.CompleteRead(kvwatch.Read{Epoch: 2, Recreated: true})
		fresh.clock.advance(privatebucket.ReconcileEvery + time.Second)
		fresh.view.mu.Lock()
		fresh.view.confirmedAt = fresh.view.now()
		fresh.view.mu.Unlock()

		v1 := apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, fresh.broker), privateProjects: fresh.view, logger: fresh.harness.config.logger}, fresh.mux)
		personToken := fresh.token("ses_held_lim_person", limitedFull, limitedPub)
		recorder := httptest.NewRecorder()
		v1.ServeHTTP(recorder, brokerTokenRequest(t, fresh.caller, http.MethodGet, "/v1/sessions", personToken, ""))
		requireUnconfirmed(t, recorder, "person session list while limited-members is in the held set alone")
	})
	t.Run("start_no_answer_yet", func(t *testing.T) {
		// The view has had no answer, so it cannot tell who is limited. main mounts /v1 behind a
		// starting gate that answers "service starting" until the view's first answer, so this
		// row asks apiAuth on its own, over the view at its start: a limited member's
		// registration of another project's topic and its session list are each 503.
		fresh := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
		v1 := apiAuth(listenerAPIAuth{brokers: listenerBrokerTokens(t, fresh.broker), privateProjects: fresh.view, logger: fresh.harness.config.logger}, fresh.mux)
		const session = "ses_start_limited"
		token := fresh.token(session, limitedPerson, limitedPub)
		call := func(method, path string, body any) *httptest.ResponseRecorder {
			t.Helper()
			encoded := ""
			if body != nil {
				data, err := json.Marshal(body)
				if err != nil {
					t.Fatalf("encode the body of %s: %v", path, err)
				}
				encoded = string(data)
			}
			recorder := httptest.NewRecorder()
			v1.ServeHTTP(recorder, brokerTokenRequest(t, fresh.caller, method, path, token, encoded))
			return recorder
		}
		otherTopic := "notifications.dispatch.issue.OTHER.OTHER-40.>"
		requireUnconfirmed(t, call(http.MethodPost, "/v1/interests/subscribe", map[string]any{
			"session_id": session,
			"machine_id": privateRigMachine,
			"dir":        "/tmp/" + session,
			"topics":     []string{otherTopic},
			"delivery":   map[string]any{"consumer": true, "epoch": "epoch-" + session},
		}), "limited member registration of OTHER's topic before the view's first answer")
		requireUnconfirmed(t, call(http.MethodGet, "/v1/sessions", nil), "limited member session list before the view's first answer")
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
		// passes.
		fresh.deps.consumers.admissions.prune(time.Now().Add(time.Hour), func(sessionID string) bool { return sessionID == personSession })
		unadmitted := dispatchComment(t, limitedPub, 40, "PUB event to a session this replica has not admitted, with no limited-members key")
		storeAsDispatch(t, fresh, unadmitted.Topic, unadmitted)
		requireEnvoySubject(t, person, "PUB event to an unadmitted session with absent limited-members", unadmitted.EventID, unadmitted.Topic)
		if _, admitted := fresh.deps.consumers.admissions.admission(personSession); admitted {
			t.Fatalf("%s is admitted again; the row needs it unadmitted when its frame is relayed", personSession)
		}
	})
}

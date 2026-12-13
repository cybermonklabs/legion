package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/privatebucket"
)

// The projects of the rows: PRIV, whose key the bucket holds; PUB, which no key names; NEW, whose
// key a row puts. Each session that must see PRIV holds a token listing PRIV for a person PRIV's
// value names (privateFormPerson). Who is refused is the delivery gate's to assert
// (TestListenerDeliversPrivatePrefixOnlyToAllowedTokens), so no row here asserts it.
const (
	privateFormPrivate = "PRIV"
	privateFormPublic  = "PUB"
	privateFormNew     = "NEW"
	privateFormPerson  = "member@example.com"
	// privateFormHeir is the person of a session that replaces another of that same person.
	privateFormHeir = "heir@example.com"

	privateFormSender    = "ses_pf_sender"
	privateFormNamed     = "ses_pf_named"
	privateFormHolder    = "ses_pf_holder"
	privateFormPubHolder = "ses_pf_pub_holder"
	privateFormTarget    = "ses_pf_target"
	privateFormGone      = "ses_pf_gone"
	privateFormStopped   = "ses_pf_stopped_agent"
	privateFormPrevious  = "ses_pf_taken_from"
	privateFormTaker     = "ses_pf_taker"
	privateFormReplaced  = "ses_pf_replaced"
	privateFormSuccessor = "ses_pf_successor"
	privateFormDrainer   = "ses_pf_drainer"
	// privateFormLead holds privateFormLeadRole and privateFormOrphanDrainer drains
	// privateFormOrphanRole: two roles whose claim key gives no project (_.<role>).
	privateFormLead          = "ses_pf_lead"
	privateFormOrphanDrainer = "ses_pf_orphan_drainer"
	privateFormLeadRole      = "pf-lead"
	privateFormOrphanRole    = "pf-orphan"
	// privateFormOrphanPrevious holds privateFormOrphanTakenRole, a third role whose claim key
	// gives no project, until privateFormOrphanTaker takes it over.
	privateFormOrphanPrevious  = "ses_pf_orphan_taken_from"
	privateFormOrphanTaker     = "ses_pf_orphan_taker"
	privateFormOrphanTakenRole = "pf-orphan-taken"

	privateFormHeldRole     = "legion-priv-priv-1-reviewer"
	privateFormPubHeldRole  = "legion-pub-pub-1-reviewer"
	privateFormTakenRole    = "legion-priv-priv-2-reviewer"
	privateFormHandedRole   = "legion-priv-priv-3-reviewer"
	privateFormWakeRole     = "legion-priv-priv-4-architect"
	privateFormKeptRole     = "legion-priv-priv-5-architect"
	privateFormExpiredRole  = "legion-priv-priv-6-architect"
	privateFormRefusedRole  = "legion-priv-priv-7-architect"
	privateFormPubRefused   = "legion-pub-pub-7-architect"
	privateFormStoppedIssue = "PRIV-9"
)

// A listener with no mode flag and no Dispatch stores a closing or private project's messages, and
// every copy of them, only in the private form private.<P>.<S>, on a
// hub that grants the listener the bucket and the private form (listenerPrivateGrant). PRIV's key
// is in the bucket, so PRIV is private, and PUB's is not. Each row asserts the subject the stream
// stored each message on, and that the envelope's topic stays S:
//
//   - stream_carries_private_families: the deployed stream holds private.*.<S> for each subject it
//     carries, and no private form of either role lane;
//   - role_message_and_forward: a message to a role of PRIV with a live holder is forwarded on
//     private.PRIV.notifications.agent.<holder>, PUB's on notifications.agent.<holder>. The listener
//     sends no role message on the core role lane itself; a PRIV role message that Dispatch sends
//     there, on private.PRIV.notifications.role.<role>, or that an older sender sends on the
//     public lane, is forwarded in PRIV's form, a core subscriber reads it only where its sender
//     sent it, and the stream holds no message on a private role lane;
//   - takeover_of_private_role: a takeover of a role of PRIV writes its record in PRIV's form, and
//     the previous holder's unread role message reaches the role's kept lane and the new holder
//     in PRIV's form; a takeover of a role of no project copies the previous holder's unread
//     message of PRIV to the role's kept lane in PRIV's form, and an exception about that copy
//     names the message's own key (takenFrameOriginal), read from the copy's message id against
//     the subject the copy is stored on;
//   - handover_to_successor: a PRIV role message and a send naming PRIV, stored for a session that
//     hands over to a successor of its person, are copied to private.PRIV.notifications.agent.
//     <successor>, the handover record in PRIV's form;
//   - daemon_notice and state_lane: notifications.legion.priv.PRIV-1 and notifications.legion.priv.
//     state are stored as private.PRIV.…; PUB's keep their subjects;
//   - send_names_project: a send with project PRIV is stored on private.PRIV.notifications.agent.
//     <target>, with project PUB and with no project field on notifications.agent.<target>;
//   - send_from_token_held_to_project: a send from a token held to PRIV alone, naming no project,
//     is stored in PRIV's form; one from a token listing PRIV and PUB is not;
//   - role_wake: both copies of a PRIV role wake take PRIV's private form; an agent
//     wake whose registry entry names no project stays on the shared public subject;
//   - kept_copy: a message to a role of PRIV with no holder is kept on private.PRIV.notifications.
//     envoy.kept.role.<role> under bus.KeptMsgID of that subject, drained to a new holder in PRIV's
//     form, its cursor written there and read back, a second compare-and-swap of the same cursor
//     refused (bus.ErrCursorMoved), as is one opened on a head read before that write; the expiry
//     notice of an outbox copy whose hour ended is stored in PRIV's form too;
//   - exception_report: the refusal exception of a PRIV role message travels on private.PRIV.
//     notifications.envoy.exceptions.notifications.role.<role>, never on the public lane. It
//     travels over core NATS, as its public lane does: no stream captures a role lane's exception
//     lane in either form (bus.RoleLane), so "stored" for this row reads as "published";
//   - handoff: the hand-off of a send naming PRIV to a stopped Legion agent is stored on private.
//     PRIV.notifications.legion.priv.agents.<session>, and the listener's own durable acknowledges
//     it unread and relays it to no session, as it does the public hand-off of a send naming none,
//     while a session that sees PRIV follows the hand-off's subject with a consumer that holds
//     neither, so only the hand-off rule (isLegionHandoffSubject) keeps the durable from reading it;
//   - closing_key_arrives: a publish of NEW is stored public until NEW's key is put, then private;
//   - watch_silent_fails_closed: with the probe's answers held and the view's clock moved past
//     privatebucket.FailClosedAfter, a publish of a project and a send naming a project, PRIV's
//     and PUB's alike, are 503 private_projects_unconfirmed and the stream stores nothing of them,
//     and a team publish is 200;
//   - project_made_public: once PRIV's key is deleted, the next publish of PRIV is stored public;
//   - bucket_created_with_key: on a hub with no bucket, a publish of NEW is stored public; once
//     the bucket is created holding NEW's key, the view applies the key within
//     privatebucket.ProbeEvery of the creation (beyond the time this process was held up, and
//     testwait.LateSlack for the view's read), and a publish of NEW made then is stored private.
//
// The negative control is the writers' one decision, projectAnswer.form, made to keep every
// subject public: every row but stream_carries_private_families (the stream's own subjects) and
// watch_silent_fails_closed (the view's fail-closed answer) fails.
func TestPrivateProjectPublishesOnPrivatePrefixWithNoModeFlag(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true, roleLane: true, knownSessions: true})
	privateValue := rig.projectValue(privateFormPrivate, nil, []string{privateFormPerson, privateFormHeir})
	revision := rig.putValue(t, privateValue)
	rig.startView(t)
	rig.awaitApplied(t, revision)

	senderToken := rig.token(privateFormSender, privateFormPerson, privateFormPrivate, privateFormPublic)
	holderToken := rig.token(privateFormHolder, privateFormPerson, privateFormPrivate)
	pubHolderToken := rig.token(privateFormPubHolder, privateFormPerson, privateFormPublic)
	targetToken := rig.token(privateFormTarget, privateFormPerson, privateFormPrivate, privateFormPublic)
	rig.startSession(t, holderToken, privateFormHolder)
	rig.startSession(t, pubHolderToken, privateFormPubHolder)
	rig.startSession(t, targetToken, privateFormTarget)
	rig.claim(t, holderToken, privateFormHolder, privateFormHeldRole, "")
	rig.claim(t, pubHolderToken, privateFormPubHolder, privateFormPubHeldRole, "")

	publish := func(t *testing.T, topic, message string, extra map[string]any) string {
		t.Helper()
		body := publishFields(privateFormSender, topic, message)
		for field, value := range extra {
			body[field] = value
		}
		answer := rig.post(t, senderToken, "/v1/messages/publish", body)
		requireStatus(t, answer, http.StatusOK, "a publish to "+topic)
		return eventOf(t, answer)
	}

	t.Run("stream_carries_private_families", func(t *testing.T) {
		info, err := rig.adminJS.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read the stream %s: %v", bus.Stream, err)
		}
		deployed := info.Config.Subjects
		privateForm := contracts.PrivateSubject("*", "")
		for _, subject := range bus.StreamCarriedSubjects() {
			if strings.HasPrefix(subject, privateForm) {
				continue
			}
			if want := privateForm + subject; !slices.Contains(deployed, want) {
				t.Errorf("the deployed stream holds no %s beside %s: %v", want, subject, deployed)
			}
		}
		for _, subject := range deployed {
			if bus.RoleLane(strings.TrimPrefix(subject, privateForm)) {
				t.Errorf("the deployed stream holds %s, a role lane's subject", subject)
			}
		}
	})

	t.Run("role_message_and_forward", func(t *testing.T) {
		roleLanes := rig.watchCore(t, contracts.RoleTopicPrefix+">", contracts.PrivateSubject("*", contracts.RoleTopicPrefix+">"))
		before := rig.lastSeq(t)
		private := publish(t, contracts.RoleTopicPrefix+privateFormHeldRole, "a role message of PRIV", nil)
		requireForwardStored(t, rig, before, "the forward of a role message of PRIV", private, agentIn(privateFormPrivate, privateFormHolder), contracts.RoleTopicPrefix+privateFormHeldRole)
		public := publish(t, contracts.RoleTopicPrefix+privateFormPubHeldRole, "a role message of PUB", nil)
		requireForwardStored(t, rig, before, "the forward of a role message of PUB", public, contracts.LegacyAgentSubject(privateFormPubHolder), contracts.RoleTopicPrefix+privateFormPubHeldRole)
		if heard := roleLanes.heard(time.Second); len(heard) != 0 {
			t.Fatalf("the publish route's role sends were heard on the core role lane %s; want none: it forwards to the holder itself", heard[0].Subject)
		}

		lane := contracts.PrivateSubject(privateFormPrivate, contracts.RoleTopicPrefix+privateFormHeldRole)
		for _, sent := range []struct{ what, subject string }{
			{"a role message of PRIV Dispatch sends on the private role lane", lane},
			{"a role message of PRIV an older sender sends on the public role lane", contracts.RoleTopicPrefix + privateFormHeldRole},
		} {
			before := rig.lastSeq(t)
			item := newEnvelope("agent", contracts.RoleTopicPrefix+privateFormHeldRole, sent.what)
			if err := rig.admin.Publish(sent.subject, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatalf("publish %s on %s: %v", sent.what, sent.subject, err)
			}
			requireForwardStored(t, rig, before, "the role lane's forward of "+sent.what, item.EventID, agentIn(privateFormPrivate, privateFormHolder), item.Topic)
			heard := roleLanes.heard(time.Second)
			if len(heard) != 1 || heard[0].Subject != sent.subject {
				t.Fatalf("a core subscriber of both role lanes heard %s on %v; want it once, on %s, where its sender sent it", sent.what, subjectsOfMsgs(heard), sent.subject)
			}
		}
		for _, message := range rig.storedSince(t, 0) {
			if _, wrapped, private := contracts.SplitPrivate(message.subject); private && bus.RoleLane(wrapped) {
				t.Fatalf("the stream holds message %d on %s, a private role lane", message.seq, message.subject)
			}
		}

		// A role whose claim key gives no project (_.<role>) takes the form of the message, not its
		// own: a message of PRIV Dispatch sends it on the private role lane is forwarded in PRIV's
		// form, and nothing of it is stored on a public subject.
		leadToken := rig.token(privateFormLead, privateFormPerson, privateFormPrivate)
		rig.startSession(t, leadToken, privateFormLead)
		rig.claim(t, leadToken, privateFormLead, privateFormLeadRole, "")
		before = rig.lastSeq(t)
		item := sendOnPrivateRoleLane(t, rig, privateFormLeadRole, "a message of PRIV to a role of no project")
		requireForwardStored(t, rig, before, "the forward of a message of PRIV to a role of no project", item.EventID, agentIn(privateFormPrivate, privateFormLead), item.Topic)
		requireNothingPublic(t, rig, before, "a message of PRIV to a role of no project", item.EventID)
	})

	t.Run("takeover_of_private_role", func(t *testing.T) {
		previousToken := rig.token(privateFormPrevious, privateFormPerson, privateFormPrivate)
		rig.register(t, previousToken, privateFormPrevious)
		rig.claim(t, previousToken, privateFormPrevious, privateFormTakenRole, "")
		before := rig.lastSeq(t)
		event := publish(t, contracts.RoleTopicPrefix+privateFormTakenRole, "a role message its holder never reads", nil)
		forward := requireForwardStored(t, rig, before, "the forward to the role's holder", event, agentIn(privateFormPrivate, privateFormPrevious), contracts.RoleTopicPrefix+privateFormTakenRole)

		takerToken := rig.token(privateFormTaker, privateFormPerson, privateFormPrivate)
		rig.startSession(t, takerToken, privateFormTaker)
		before = rig.lastSeq(t)
		rig.claim(t, takerToken, privateFormTaker, privateFormTakenRole, "")
		recordPrefix := bus.TakeoverSubjectPrefix + privateFormTakenRole + "." + privateFormPrevious + "."
		record := rig.awaitStored(t, before, "the takeover record", func(message privateRigStored) bool {
			return strings.HasPrefix(contracts.PublicForm(message.subject), recordPrefix)
		})
		if want := contracts.PrivateSubject(privateFormPrivate, recordPrefix); !strings.HasPrefix(record.subject, want) {
			t.Fatalf("the takeover record of %s is stored on %s, want a subject under %s", privateFormTakenRole, record.subject, want)
		}
		keptSubject := contracts.PrivateSubject(privateFormPrivate, bus.KeptRoleSubject(privateFormTakenRole))
		kept := requireStoredOn(t, rig, before, "the previous holder's unread role message on the role's kept lane", func(message privateRigStored) bool {
			return message.item.EventID == event && strings.HasPrefix(contracts.PublicForm(message.subject), bus.KeptTopicPrefix+"role.")
		}, keptSubject)
		if want := takenFrameMsgID(strings.TrimPrefix(forward.item.DedupeKey, contracts.RoleForwardDedupePrefix), keptSubject, forward.seq); kept.msgID != want {
			t.Fatalf("the kept copy is stored under message id %q, want %q, which names its private subject", kept.msgID, want)
		}
		requireForwardStored(t, rig, before, "the kept copy's forward to the new holder", event, agentIn(privateFormPrivate, privateFormTaker), contracts.RoleTopicPrefix+privateFormTakenRole)

		// A role whose claim key gives no project takes the form of the message: the takeover
		// copies a message of PRIV in PRIV's form, under a message id that names that subject, and
		// an exception about the copy names the message by its own key.
		orphanPreviousToken := rig.token(privateFormOrphanPrevious, privateFormPerson, privateFormPrivate)
		rig.register(t, orphanPreviousToken, privateFormOrphanPrevious)
		rig.claim(t, orphanPreviousToken, privateFormOrphanPrevious, privateFormOrphanTakenRole, "")
		before = rig.lastSeq(t)
		orphan := sendOnPrivateRoleLane(t, rig, privateFormOrphanTakenRole, "a message of PRIV to a role of no project its holder never reads")
		orphanForward := requireForwardStored(t, rig, before, "the forward of a message of PRIV to a role of no project", orphan.EventID, agentIn(privateFormPrivate, privateFormOrphanPrevious), orphan.Topic)
		orphanTakerToken := rig.token(privateFormOrphanTaker, privateFormPerson, privateFormPrivate)
		rig.startSession(t, orphanTakerToken, privateFormOrphanTaker)
		before = rig.lastSeq(t)
		rig.claim(t, orphanTakerToken, privateFormOrphanTaker, privateFormOrphanTakenRole, "")
		orphanKey, _ := roleOfLaneTopic(orphan.Topic)
		orphanKept := requireStoredOn(t, rig, before, "the takeover copy of a message of PRIV to a role of no project", func(message privateRigStored) bool {
			return message.item.EventID == orphan.EventID && strings.HasPrefix(contracts.PublicForm(message.subject), bus.KeptTopicPrefix+"role.")
		}, contracts.PrivateSubject(privateFormPrivate, bus.KeptRoleSubject(orphanKey)))
		original := strings.TrimPrefix(orphanForward.item.DedupeKey, contracts.RoleForwardDedupePrefix)
		if got := takenFrameOriginal(orphanKept.item, orphanKept.msgID, orphanKept.subject); got.DedupeKey != original {
			t.Fatalf("an exception about the takeover copy of a message of PRIV to a role of no project names key %q, want the message's own key %q", got.DedupeKey, original)
		}
	})

	t.Run("handover_to_successor", func(t *testing.T) {
		replacedToken := rig.token(privateFormReplaced, privateFormHeir, privateFormPrivate)
		rig.register(t, replacedToken, privateFormReplaced)
		rig.claim(t, replacedToken, privateFormReplaced, privateFormHandedRole, "")
		before := rig.lastSeq(t)
		roleEvent := publish(t, contracts.RoleTopicPrefix+privateFormHandedRole, "a role message of PRIV its holder never reads", nil)
		requireForwardStored(t, rig, before, "the forward to the replaced session", roleEvent, agentIn(privateFormPrivate, privateFormReplaced), contracts.RoleTopicPrefix+privateFormHandedRole)
		send := rig.post(t, senderToken, "/v1/messages/send", sendFields(privateFormSender, privateFormReplaced, "a send naming PRIV its session never reads", privateFormPrivate))
		requireStatus(t, send, http.StatusOK, "a send naming PRIV to "+privateFormReplaced)
		directEvent := eventOf(t, send)
		requireStoredOnce(t, rig, before, "the send naming PRIV", directEvent, agentIn(privateFormPrivate, privateFormReplaced))
		rig.stop(t, replacedToken, privateFormReplaced, privateFormHandedRole)

		successorToken := rig.token(privateFormSuccessor, privateFormHeir, privateFormPrivate)
		rig.startSession(t, successorToken, privateFormSuccessor)
		before = rig.lastSeq(t)
		rig.claim(t, successorToken, privateFormSuccessor, privateFormHandedRole, privateFormReplaced)
		record := bus.HandoverSubject(privateFormHandedRole, privateFormReplaced, privateFormSuccessor)
		requireStoredOn(t, rig, before, "the handover record", func(message privateRigStored) bool {
			return contracts.PublicForm(message.subject) == record
		}, contracts.PrivateSubject(privateFormPrivate, record))
		requireForwardStored(t, rig, before, "the replaced session's role message handed to the successor", roleEvent, agentIn(privateFormPrivate, privateFormSuccessor), contracts.RoleTopicPrefix+privateFormHandedRole)
		requireForwardStored(t, rig, before, "the replaced session's send handed to the successor", directEvent, agentIn(privateFormPrivate, privateFormSuccessor), contracts.LegacyAgentSubject(privateFormSuccessor))
	})

	for _, row := range []struct{ name, private, public string }{
		{"daemon_notice", "notifications.legion.priv.PRIV-1", "notifications.legion.pub.PUB-1"},
		{"state_lane", "notifications.legion.priv.state", "notifications.legion.pub.state"},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := rig.lastSeq(t)
			event := publish(t, row.private, "a publish of PRIV", nil)
			requireTopicStoredOnce(t, rig, before, "a publish to "+row.private, event, contracts.PrivateSubject(privateFormPrivate, row.private), row.private)
			event = publish(t, row.public, "a publish of PUB", nil)
			requireTopicStoredOnce(t, rig, before, "a publish to "+row.public, event, row.public, row.public)
		})
	}

	t.Run("send_names_project", func(t *testing.T) {
		for _, send := range []struct{ what, project, stored string }{
			{"a send naming PRIV", privateFormPrivate, agentIn(privateFormPrivate, privateFormTarget)},
			{"a send naming PUB", privateFormPublic, contracts.LegacyAgentSubject(privateFormTarget)},
			{"a send with no project field", "", contracts.LegacyAgentSubject(privateFormTarget)},
		} {
			before := rig.lastSeq(t)
			answer := rig.post(t, senderToken, "/v1/messages/send", sendFields(privateFormSender, privateFormTarget, send.what, send.project))
			requireStatus(t, answer, http.StatusOK, send.what)
			requireTopicStoredOnce(t, rig, before, send.what, eventOf(t, answer), send.stored, contracts.LegacyAgentSubject(privateFormTarget))
		}
	})

	t.Run("send_from_token_held_to_project", func(t *testing.T) {
		for _, send := range []struct{ what, sender, token, stored string }{
			{"a send naming no project from a token held to PRIV", privateFormNamed, rig.namedToken(privateFormNamed, privateFormPerson, privateFormPrivate), agentIn(privateFormPrivate, privateFormTarget)},
			{"a send naming no project from a token listing PRIV and PUB", privateFormSender, senderToken, contracts.LegacyAgentSubject(privateFormTarget)},
		} {
			before := rig.lastSeq(t)
			answer := rig.post(t, send.token, "/v1/messages/send", sendFields(send.sender, privateFormTarget, send.what, ""))
			requireStatus(t, answer, http.StatusOK, send.what)
			requireTopicStoredOnce(t, rig, before, send.what, eventOf(t, answer), send.stored, contracts.LegacyAgentSubject(privateFormTarget))
		}
	})

	t.Run("role_wake", func(t *testing.T) {
		before := rig.lastSeq(t)
		kept := rig.post(t, senderToken, "/v1/messages/publish", publishFields(privateFormSender, contracts.RoleTopicPrefix+privateFormWakeRole, "a role message of PRIV nobody holds"))
		requireStatus(t, kept, http.StatusAccepted, "a role message to "+privateFormWakeRole+", which no session holds")
		requireWakeStoredOnce(t, rig, before, "the wake of a role of PRIV", `"kind":"role_message","role":"`+privateFormWakeRole+`"`, contracts.PrivateSubject(privateFormPrivate, bus.LegionWakeTopic), "private.PRIV.notifications.legion.priv.wake")

		before = rig.lastSeq(t)
		gone := rig.post(t, senderToken, "/v1/messages/send", sendFields(privateFormSender, privateFormGone, "a send naming PRIV to a session with no record", privateFormPrivate))
		requireStatus(t, gone, http.StatusNotFound, "a send naming PRIV to "+privateFormGone+", which has no record")
		requireWakeStoredOnce(t, rig, before, "an agent wake", `"kind":"agent_message","session":"`+privateFormGone+`"`, bus.LegionWakeTopic)
	})

	t.Run("kept_copy", func(t *testing.T) {
		keptSubject := contracts.PrivateSubject(privateFormPrivate, bus.KeptRoleSubject(privateFormKeptRole))
		cursorSubject := contracts.PrivateSubject(privateFormPrivate, bus.KeptRoleCursorSubject(privateFormKeptRole))
		before := rig.lastSeq(t)
		answer := rig.post(t, senderToken, "/v1/messages/publish", publishFields(privateFormSender, contracts.RoleTopicPrefix+privateFormKeptRole, "a role message of PRIV kept for its next holder"))
		requireStatus(t, answer, http.StatusAccepted, "a role message to "+privateFormKeptRole+", which no session holds")
		event := eventOf(t, answer)
		kept := requireStoredOn(t, rig, before, "the kept copy", func(message privateRigStored) bool {
			return message.item.EventID == event && strings.HasPrefix(contracts.PublicForm(message.subject), bus.KeptTopicPrefix+"role.")
		}, keptSubject)
		if want := bus.KeptMsgID(kept.item.DedupeKey, keptSubject); kept.msgID != want {
			t.Fatalf("the kept copy is stored under message id %q, want %q (bus.KeptMsgID of its private subject)", kept.msgID, want)
		}
		if kept.item.Topic != contracts.RoleTopicPrefix+privateFormKeptRole {
			t.Fatalf("the kept copy's envelope names topic %s, want the role topic %s", kept.item.Topic, contracts.RoleTopicPrefix+privateFormKeptRole)
		}

		drainerToken := rig.token(privateFormDrainer, privateFormPerson, privateFormPrivate)
		rig.startSession(t, drainerToken, privateFormDrainer)
		rig.claim(t, drainerToken, privateFormDrainer, privateFormKeptRole, "")
		requireForwardStored(t, rig, before, "the kept copy drained to the new holder", event, agentIn(privateFormPrivate, privateFormDrainer), contracts.RoleTopicPrefix+privateFormKeptRole)
		requireEachStoredOn(t, rig, before, "the kept lane's cursor", func(message privateRigStored) bool {
			return contracts.PublicForm(message.subject) == bus.KeptRoleCursorSubject(privateFormKeptRole)
		}, cursorSubject)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		read, err := rig.harness.client.ReadKeptRoleCursor(ctx, privateFormKeptRole)
		if err != nil || read.Cursor.Kept < kept.seq {
			t.Fatalf("the kept lane's cursor reads back %+v (%v), want one past the copy at %d", read, err, kept.seq)
		}

		cfg := rig.harness.config
		// The default lane, the one a keep with no keep time stores on.
		keptDefault := keptLane{role: privateFormKeptRole}
		head, err := readKeptLaneHead(ctx, rig.harness.client, keptDefault)
		if err != nil {
			t.Fatalf("read %s's lane head: %v", privateFormKeptRole, err)
		}
		first, err := openLaneCursor(ctx, cfg, keptDefault, "", head)
		if err != nil {
			t.Fatalf("open a hold of %s's cursor: %v", privateFormKeptRole, err)
		}
		second, err := openLaneCursor(ctx, cfg, keptDefault, "", head)
		if err != nil {
			t.Fatalf("open a second hold of %s's cursor: %v", privateFormKeptRole, err)
		}
		if err := first.write(ctx, head.cursor); err != nil {
			t.Fatalf("the first hold's write of the cursor read back from the private form: %v", err)
		}
		written, err := rig.harness.client.LastStoredMessage(ctx, cursorSubject)
		if err != nil || written.Sequence != first.seq {
			t.Fatalf("the newest cursor on %s is at %d (%v), want the first hold's write at %d", cursorSubject, written.Sequence, err, first.seq)
		}
		if err := second.write(ctx, head.cursor); !errors.Is(err, bus.ErrCursorMoved) {
			t.Fatalf("a concurrent hold's write of the cursor answered %v, want bus.ErrCursorMoved", err)
		}
		stale, err := openLaneCursor(ctx, cfg, keptDefault, "", head)
		if err != nil {
			t.Fatalf("open a hold of %s's cursor on the head read before the write: %v", privateFormKeptRole, err)
		}
		if err := stale.write(ctx, head.cursor); !errors.Is(err, bus.ErrCursorMoved) {
			t.Fatalf("a hold opened on a head read before another hold's write wrote the cursor (%v), want bus.ErrCursorMoved", err)
		}

		// A role of no project keeps a message of PRIV in PRIV's form, and its walk forwards that
		// copy in PRIV's form: nothing of the message is stored on a public subject.
		orphanKey, _ := roleOfLaneTopic(contracts.RoleTopicPrefix + privateFormOrphanRole)
		before = rig.lastSeq(t)
		orphan := sendOnPrivateRoleLane(t, rig, privateFormOrphanRole, "a message of PRIV to a role of no project nobody holds")
		requireStoredOn(t, rig, before, "the kept copy of a message of PRIV to a role of no project", func(message privateRigStored) bool {
			return message.item.EventID == orphan.EventID && strings.HasPrefix(contracts.PublicForm(message.subject), bus.KeptTopicPrefix+"role.")
		}, contracts.PrivateSubject(privateFormPrivate, bus.KeptRoleSubject(orphanKey)))
		orphanToken := rig.token(privateFormOrphanDrainer, privateFormPerson, privateFormPrivate)
		rig.startSession(t, orphanToken, privateFormOrphanDrainer)
		rig.claim(t, orphanToken, privateFormOrphanDrainer, privateFormOrphanRole, "")
		requireForwardStored(t, rig, before, "the kept copy of a role of no project drained to its new holder", orphan.EventID, agentIn(privateFormPrivate, privateFormOrphanDrainer), orphan.Topic)
		requireNothingPublic(t, rig, before, "a message of PRIV to a role of no project", orphan.EventID)

		// An outbox copy, kept by Dispatch on the private lane for the second time, whose hour
		// ends with no holder: its expiry notice and the cursor that ends it take PRIV's form.
		expiredLane := contracts.PrivateSubject(privateFormPrivate, bus.KeptRoleSubject(privateFormExpiredRole))
		outbox := outboxCopy(privateFormExpiredRole, privateFormSender, "a Dispatch event of PRIV kept for the role")
		before = rig.lastSeq(t)
		if err := rig.harness.client.PublishStoredAs(ctx, expiredLane, outbox, bus.KeptAttemptMsgID(outbox.DedupeKey, expiredLane, 2)); err != nil {
			t.Fatalf("keep an outbox copy on %s: %v", expiredLane, err)
		}
		planted := rig.awaitStored(t, before, "the outbox copy", func(message privateRigStored) bool { return message.item.EventID == outbox.EventID })
		expiredDefault := keptLane{role: privateFormExpiredRole}
		head, err = readKeptLaneHead(ctx, rig.harness.client, expiredDefault)
		if err != nil || !head.left {
			t.Fatalf("read %s's lane head: %+v (%v); want copies left", privateFormExpiredRole, head, err)
		}
		if _, err := walkKeptRole(ctx, cfg, expiredDefault, "", liveRoleActEntry, head, func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }); err != nil {
			t.Fatalf("walk %s's lane past the copy's hour: %v", privateFormExpiredRole, err)
		}
		noticeSubject := contracts.PrivateSubject(privateFormPrivate, bus.KeptExpiredSubject(privateFormExpiredRole))
		notice := requireStoredOn(t, rig, before, "the expiry notice", func(message privateRigStored) bool {
			return contracts.PublicForm(message.subject) == bus.KeptExpiredSubject(privateFormExpiredRole)
		}, noticeSubject)
		var told bus.KeptCopyExpiry
		if err := json.Unmarshal(notice.data, &told); err != nil {
			t.Fatalf("decode the expiry notice: %v", err)
		}
		if told.Sequence != planted.seq || told.Attempt != 2 || notice.msgID != bus.KeptExpiryMsgID(privateFormExpiredRole, planted.seq) {
			t.Fatalf("the expiry notice is %+v under %q, want copy %d, attempt 2 (read from its private message id), under %q",
				told, notice.msgID, planted.seq, bus.KeptExpiryMsgID(privateFormExpiredRole, planted.seq))
		}
		requireEachStoredOn(t, rig, before, "the cursor that ends the outbox copy", func(message privateRigStored) bool {
			return contracts.PublicForm(message.subject) == bus.KeptRoleCursorSubject(privateFormExpiredRole)
		}, contracts.PrivateSubject(privateFormPrivate, bus.KeptRoleCursorSubject(privateFormExpiredRole)))
	})

	t.Run("exception_report", func(t *testing.T) {
		exceptions := rig.watchCore(t, bus.ExceptionTopicPrefix+">", contracts.PrivateSubject("*", bus.ExceptionTopicPrefix+">"))
		for _, refused := range []struct{ what, role, lane string }{
			{"a role message of PRIV nobody holds, not kept", privateFormRefusedRole,
				contracts.PrivateSubject(privateFormPrivate, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+privateFormRefusedRole)},
			{"a role message of PUB nobody holds, not kept", privateFormPubRefused, bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + privateFormPubRefused},
		} {
			body := publishFields(privateFormSender, contracts.RoleTopicPrefix+refused.role, refused.what)
			body["keep"] = false
			answer := rig.post(t, senderToken, "/v1/messages/publish", body)
			requireStatus(t, answer, http.StatusNotFound, refused.what)
			var heard []*natsgo.Msg
			testwait.Eventually(t, "the refusal exception of "+refused.what, func() bool {
				heard = append(heard, exceptions.heard(100*time.Millisecond)...)
				return len(heard) > 0
			})
			heard = append(heard, exceptions.heard(time.Second)...)
			if len(heard) != 1 {
				t.Fatalf("the exception of %s travelled on %v; want once", refused.what, subjectsOfMsgs(heard))
			}
			var item contracts.Envelope
			if err := json.Unmarshal(heard[0].Data, &item); err != nil {
				t.Fatalf("decode the exception heard on %s: %v", heard[0].Subject, err)
			}
			if heard[0].Subject != refused.lane || item.Topic != bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+refused.role {
				t.Fatalf("the exception of %s travelled on %s naming topic %s; want %s naming the public lane %s",
					refused.what, heard[0].Subject, item.Topic, refused.lane, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+refused.role)
			}
		}
	})

	t.Run("handoff", func(t *testing.T) {
		rig.withLegionAgent(t, legionagents.Entry{
			SessionID: privateFormStopped, LegionProject: "priv", Issue: privateFormStoppedIssue, Role: "implementer",
			RoleToken: legionclaim.RoleToken("priv", privateFormStoppedIssue, "implementer"), Title: "Legion implementer · " + privateFormStoppedIssue,
			Harness: "omp", StartedAt: "2026-11-28T03:00:00Z",
		})
		public := listenerwire.LegionHandoffSubject("priv", privateFormStopped)
		private := contracts.PrivateSubject(privateFormPrivate, public)
		before := rig.lastSeq(t)
		var last uint64
		for _, send := range []struct{ what, project, stored string }{
			{"a send naming PRIV to a stopped Legion agent", privateFormPrivate, private},
			{"a send naming no project to a stopped Legion agent", "", public},
		} {
			answer := rig.post(t, senderToken, "/v1/messages/send", sendFields(privateFormSender, privateFormStopped, send.what, send.project))
			requireStatus(t, answer, http.StatusOK, send.what)
			event := eventOf(t, answer)
			handed := requireStoredOn(t, rig, before, "the hand-off of "+send.what, func(message privateRigStored) bool {
				var wire listenerwire.LegionHandoff
				return json.Unmarshal(message.data, &wire) == nil && wire.Envelope.EventID == event
			}, send.stored)
			var wire listenerwire.LegionHandoff
			if err := json.Unmarshal(handed.data, &wire); err != nil || wire.TargetSession != privateFormStopped || wire.OriginalTopic != contracts.LegacyAgentSubject(privateFormStopped) {
				t.Fatalf("the hand-off of %s is %+v (%v), want the send's public topic handed to %s", send.what, wire, err, privateFormStopped)
			}
			last = handed.seq
		}
		// A session that sees PRIV follows the hand-off's subject, in a row stored straight into the
		// bucket as an earlier build's write left one (storeRawRow: no write of this build stores
		// such a topic), and its record names a consumer start past every message the stream will
		// hold: the durable's read of who needs a message (durableNeedsDelivery) would hand each
		// hand-off on to be read, so only the hand-off rule, in each form, keeps the durable from
		// reading it.
		follower := "ses_pf_handoff_follower"
		rig.register(t, rig.token(follower, privateFormPerson, privateFormPrivate), follower)
		storeRawRow(t, rig.deps.registry, rig.harness.client, follower, public)
		entry, err := rig.harness.sessions.Get(follower)
		if err != nil {
			t.Fatalf("read the record of %s: %v", follower, err)
		}
		entry.ConsumerStart = 1 << 40
		if err := rig.harness.sessions.Put(follower, entry); err != nil {
			t.Fatalf("write the record of %s: %v", follower, err)
		}
		testwait.Eventually(t, "the listener's copies to read "+follower+" as following the hand-off with a consumer that holds none of it", func() bool {
			cached, err := rig.harness.sessions.Get(follower)
			followers := rig.deps.registry.Match(privateRigMachine, public)
			return err == nil && cached.ConsumerStart == 1<<40 && slices.ContainsFunc(followers, func(interest store.Interest) bool { return interest.SessionID == follower })
		})
		logs := rig.bindDurable(t, "private-form-handoff", private, public)
		awaitDurableState(t, rig.harness.client, "private-form-handoff", 0, last)
		for _, line := range []string{"listener received", "listener decode failed"} {
			if strings.Contains(logs.String(), line) {
				t.Fatalf("the listener's durable read a hand-off (%q):\n%s", line, logs.String())
			}
		}
	})

	t.Run("closing_key_arrives", func(t *testing.T) {
		const notice = "notifications.legion.new.NEW-1"
		before := rig.lastSeq(t)
		event := publish(t, notice, "a publish of NEW before its key", nil)
		requireTopicStoredOnce(t, rig, before, "a publish of NEW with no key", event, notice, notice)
		rig.awaitApplied(t, rig.putValue(t, rig.projectValue(privateFormNew, nil, nil)))
		event = publish(t, notice, "a publish of NEW once its key is put", nil)
		requireTopicStoredOnce(t, rig, before, "a publish of NEW once its key is put", event, contracts.PrivateSubject(privateFormNew, notice), notice)
	})

	t.Run("watch_silent_fails_closed", func(t *testing.T) {
		release := rig.failClosed(t)
		before := rig.lastSeq(t)
		for _, request := range []struct {
			what   string
			path   string
			body   map[string]any
			status int
			code   string
		}{
			{"a publish of PRIV", "/v1/messages/publish", publishFields(privateFormSender, "notifications.legion.priv.PRIV-1", "past the bound"), http.StatusServiceUnavailable, "private_projects_unconfirmed"},
			{"a send naming PRIV", "/v1/messages/send", sendFields(privateFormSender, privateFormTarget, "past the bound", privateFormPrivate), http.StatusServiceUnavailable, "private_projects_unconfirmed"},
			{"a publish of PUB", "/v1/messages/publish", publishFields(privateFormSender, "notifications.legion.pub.PUB-1", "past the bound"), http.StatusServiceUnavailable, "private_projects_unconfirmed"},
			{"a send naming PUB", "/v1/messages/send", sendFields(privateFormSender, privateFormTarget, "past the bound", privateFormPublic), http.StatusServiceUnavailable, "private_projects_unconfirmed"},
		} {
			answer := rig.post(t, senderToken, request.path, request.body)
			requireStatus(t, answer, request.status, request.what+" with the view failed closed")
			if code := answerCode(answer); code != request.code {
				t.Fatalf("%s with the view failed closed answered code %q, want %q", request.what, code, request.code)
			}
		}
		if stored := rig.storedSince(t, before); len(stored) != 0 {
			t.Fatalf("the stream stored %v while the view had failed closed, want nothing of the refused publishes and sends", subjectsOf(stored))
		}
		team := rig.post(t, senderToken, "/v1/messages/publish", publishFields(privateFormSender, "notifications.team.pf-alpha", "past the bound"))
		requireStatus(t, team, http.StatusOK, "a team publish with the view failed closed")
		release()
		rig.awaitCurrent(t)
	})

	t.Run("project_made_public", func(t *testing.T) {
		const notice = "notifications.legion.priv.PRIV-2"
		before := rig.lastSeq(t)
		event := publish(t, notice, "a publish of PRIV while its key stands", nil)
		requireTopicStoredOnce(t, rig, before, "a publish of PRIV while its key stands", event, contracts.PrivateSubject(privateFormPrivate, notice), notice)
		rig.awaitApplied(t, rig.deleteKey(t, privateFormPrivate))
		event = publish(t, notice, "a publish of PRIV once its key is deleted", nil)
		requireTopicStoredOnce(t, rig, before, "a publish of PRIV once its key is deleted", event, notice, notice)
	})

	t.Run("bucket_created_with_key", func(t *testing.T) {
		fresh := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant})
		fresh.startView(t)
		if state, err := fresh.firstAnswer(); state != privateProjectsMissing {
			t.Fatalf("the view's first answer on a hub with no bucket is %s (%v), want %s", state, err, privateProjectsMissing)
		}
		freshToken := fresh.token(privateFormSender, privateFormPerson, privateFormNew)
		const notice = "notifications.legion.new.NEW-1"
		freshPublish := func(message string) string {
			t.Helper()
			answer := fresh.post(t, freshToken, "/v1/messages/publish", publishFields(privateFormSender, notice, message))
			requireStatus(t, answer, http.StatusOK, "a publish of NEW")
			return eventOf(t, answer)
		}
		before := fresh.lastSeq(t)
		requireTopicStoredOnce(t, fresh, before, "a publish of NEW with no bucket", freshPublish("before the bucket"), notice, notice)

		meter := testwait.StartStallMeter(t)
		created := time.Now()
		fresh.createBucket(t)
		revision := fresh.putValue(t, fresh.projectValue(privateFormNew, nil, nil))
		fresh.awaitApplied(t, revision)
		// The view asks a missing bucket again every privatebucket.ProbeEvery, so it opens the new
		// bucket within that, and its read of the bucket, from a hub in this process, takes far less
		// than testwait.LateSlack.
		testwait.OnTimeWithin(t, meter, "the view's apply of NEW's key after the bucket was created", created, privatebucket.ProbeEvery, testwait.LateSlack)
		requireTopicStoredOnce(t, fresh, before, "a publish of NEW made once the view applied NEW's key", freshPublish("after the bucket"),
			contracts.PrivateSubject(privateFormNew, notice), notice)
	})
}

// agentIn is session's agent subject in project's private form.
func agentIn(project, session string) string {
	return contracts.PrivateSubject(project, contracts.LegacyAgentSubject(session))
}

// requireStoredOn waits for the stream to hold, past sequence before, a message match takes, and
// fails the test unless every such message is one, stored on want. It returns that message.
func requireStoredOn(t *testing.T, rig *privateRig, before uint64, what string, match func(privateRigStored) bool, want string) privateRigStored {
	t.Helper()
	found := storedMatches(t, rig, before, what, match)
	if len(found) != 1 || found[0].subject != want {
		t.Fatalf("%s is stored on %v, want once on %s", what, subjectsOf(found), want)
	}
	return found[0]
}

// requireEachStoredOn is requireStoredOn of a message a walk writes more than once, the kept
// lane's cursor: each message match takes past sequence before is stored on want.
func requireEachStoredOn(t *testing.T, rig *privateRig, before uint64, what string, match func(privateRigStored) bool, want string) {
	t.Helper()
	found := storedMatches(t, rig, before, what, match)
	for _, message := range found {
		if message.subject != want {
			t.Fatalf("%s is stored on %v, want each on %s", what, subjectsOf(found), want)
		}
	}
}

// storedMatches waits for the stream to hold, past sequence before, a message match takes, and
// returns each such message.
func storedMatches(t *testing.T, rig *privateRig, before uint64, what string, match func(privateRigStored) bool) []privateRigStored {
	t.Helper()
	rig.awaitStored(t, before, what+" stored", match)
	var found []privateRigStored
	for _, message := range rig.storedSince(t, before) {
		if match(message) {
			found = append(found, message)
		}
	}
	return found
}

// sendOnPrivateRoleLane sends a message of PRIV to role over core NATS on the private role lane,
// private.PRIV.notifications.role.<role>, as Dispatch's outbox sends one, the envelope's topic the
// public role lane, and returns it.
func sendOnPrivateRoleLane(t *testing.T, rig *privateRig, role, message string) contracts.Envelope {
	t.Helper()
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	lane := contracts.PrivateSubject(privateFormPrivate, item.Topic)
	if err := rig.admin.Publish(lane, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("send %s on %s: %v", message, lane, err)
	}
	if err := rig.admin.Flush(); err != nil {
		t.Fatalf("flush the send on %s: %v", lane, err)
	}
	return item
}

// requireNothingPublic fails the test unless every message the stream holds past sequence before
// whose envelope is event's is stored on a private subject.
func requireNothingPublic(t *testing.T, rig *privateRig, before uint64, what, event string) {
	t.Helper()
	for _, message := range rig.storedSince(t, before) {
		if _, _, private := contracts.SplitPrivate(message.subject); message.item.EventID == event && !private {
			t.Fatalf("%s is stored on the public subject %s (message %d)", what, message.subject, message.seq)
		}
	}
}

// subjectsOf is the subject each of messages was stored on, for a row's failure.
func subjectsOf(messages []privateRigStored) []string {
	subjects := make([]string, len(messages))
	for i, message := range messages {
		subjects[i] = message.subject
	}
	return subjects
}

// requireForwardStored is requireStoredOn of the copy of event on an agent subject in either form,
// whose envelope names topic: a role message's forward, a kept copy's drain or a handed-over copy.
func requireForwardStored(t *testing.T, rig *privateRig, before uint64, what, event, want, topic string) privateRigStored {
	t.Helper()
	stored := requireStoredOn(t, rig, before, what, func(message privateRigStored) bool {
		return message.item.EventID == event && strings.HasPrefix(contracts.PublicForm(message.subject), contracts.AgentTopicPrefix)
	}, want)
	if stored.item.Topic != topic {
		t.Fatalf("%s's envelope names topic %s, want %s", what, stored.item.Topic, topic)
	}
	return stored
}

// requireTopicStoredOnce is requireStoredOn of the message of event, whose envelope names topic:
// a publish or a send the route stored before it answered.
func requireTopicStoredOnce(t *testing.T, rig *privateRig, before uint64, what, event, want, topic string) {
	t.Helper()
	stored := requireStoredOn(t, rig, before, what, func(message privateRigStored) bool { return message.item.EventID == event }, want)
	if stored.item.Topic != topic {
		t.Fatalf("%s's envelope names topic %s, want %s", what, stored.item.Topic, topic)
	}
}

// subjectsOfMsgs is the subject of each core message, for a row's failure.
func subjectsOfMsgs(messages []*natsgo.Msg) []string {
	subjects := make([]string, len(messages))
	for i, message := range messages {
		subjects[i] = message.Subject + " (" + strconv.Itoa(len(message.Data)) + " bytes)"
	}
	return subjects
}

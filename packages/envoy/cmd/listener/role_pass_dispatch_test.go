package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func passPost(role string) contracts.Envelope {
	item := passEnvelope(role, "dispatch", "", bus.PublishDedupePrefix+"post-"+id.New(), "a person's comment")
	item.SourceEventID, item.ControllerDelivery = bus.DispatchPostEventID(deliveredPost), contracts.ControllerDeliveryDeliberate
	return item
}

func passEvent(role string) contracts.Envelope {
	item := passEnvelope(role, "dispatch", "", "dispatch.event."+id.New(), "an issue's event")
	item.SourceEventID, item.ControllerDelivery = "4711", contracts.ControllerDeliveryRoutine
	return item
}

func TestDispatchsEnvelopeIsStoredAsItWasSent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		item    func(role string) contracts.Envelope
		mention string
	}{
		{"a post", passPost, ""},
		{"an event under its own key", passEvent, ""},
		{"an event under another session's mention", func(role string) contracts.Envelope {
			item := passEvent(role)
			item.DedupeKey = contracts.AgentSendDedupeKey(passOther, id.New())
			return item
		}, ""},
		{"an event that mentions the holder", passEvent, "dispatch.mention." + id.New()},
		{"a post that mentions the holder", passPost, "dispatch.mention." + id.New()},
		{"an event whose author is a subagent", func(role string) contracts.Envelope {
			item := passEvent(role)
			item.SourceSession = contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(passOther)) + "~reader"
			return item
		}, ""},
	} {
		for _, held := range []bool{true, false} {
			name := row.name + " for a role without a holder"
			if held {
				name = row.name + " for a live holder"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newPassRig(t)
				item := row.item(passRole)
				item.IssuedAt -= (3 * time.Hour).Milliseconds()
				item.Payload, item.InReplyTo, item.Urgency = `{"quiet":false}`, "an-earlier-event", "high"
				if row.mention != "" {
					item.MentionDedupeKeys = map[string]string{passHolder: row.mention, passOther: "another-mention"}
				}
				want, subject, status := item.ForBroker(), bus.KeptRoleSubject(passRole), http.StatusAccepted
				if held {
					rig.claimed(t, passHolder, passRole, "INFRA")
					subject, status = contracts.LegacyAgentSubject(passHolder), http.StatusOK
					want.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
					if row.mention != "" {
						want.DedupeKey = row.mention
					}
				}
				first := rig.send(t, passOf(t, passDispatch(), item)).require(t, "the first send", status)
				stored := rig.one(t, subject)
				want.HolderEpoch = stored.HolderEpoch
				if held != (stored.HolderEpoch != nil) || !reflect.DeepEqual(stored, want) {
					t.Fatalf("the stream holds %+v, want Dispatch's envelope %+v", stored, want)
				}
				if first.taken.EventID != item.EventID {
					t.Fatalf("the answer names event %s, want Dispatch's %s", first.taken.EventID, item.EventID)
				}
				rig.send(t, passOf(t, passDispatch(), item)).requireOwnRepeat(t, "the same send again, hours after its issued_at", item.EventID)
				if kept, forwards := rig.keptCopies(t, passRole), rig.forwards(t, passHolder); len(kept)+len(forwards) != 1 {
					t.Fatalf("after the repeat the kept lane holds %+v and the holder was sent %+v, want one copy in all", kept, forwards)
				}
			})
		}
	}
}

func TestACopyThatDispatchStoredItselfIsNotStoredAgain(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	hoursOld := func(role string) contracts.Envelope {
		item := passEvent(role)
		item.IssuedAt -= (3 * time.Hour).Milliseconds()
		return item
	}
	kept := hoursOld(passRole)
	if err := rig.harness.client.PublishStoredAs(testwait.Context(t), bus.KeptRoleSubject(passRole), kept, bus.KeptAttemptMsgID(kept.DedupeKey, passRole, 1)); err != nil {
		t.Fatalf("keep the event as Dispatch's outbox does: %v", err)
	}
	rig.send(t, passOf(t, passDispatch(), kept)).requireOwnRepeat(t, "the kept event", kept.EventID)
	rig.one(t, bus.KeptRoleSubject(passRole))

	const heldRole = "legion-infra-infra-10-reviewer"
	rig.claimed(t, passHolder, heldRole, "INFRA")
	forwarded := hoursOld(heldRole)
	sent, subject := forwarded, contracts.LegacyAgentSubject(passHolder)
	sent.DedupeKey = contracts.RoleForwardDedupeKey(forwarded, passHolder)
	if err := rig.publishCopy(testwait.Context(t), passHolder, subject, sent, bus.ForwardMsgID(sent.DedupeKey, subject)); err != nil {
		t.Fatalf("forward the event as Dispatch's outbox does: %v", err)
	}
	rig.send(t, passOf(t, passDispatch(), forwarded)).requireOwnRepeat(t, "the forwarded event", forwarded.EventID)
	rig.one(t, subject)
	if again := rig.keptCopies(t, heldRole); len(again) != 0 {
		t.Fatalf("the listener stored the forwarded event again, on the role's kept lane: %+v", again)
	}
}

func TestAnEventUnderAMentionsKeyIsAnsweredWithTheMentionThatIsStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
	}{{"the holder has the mention", http.StatusOK}, {"the mention is kept for the next holder", http.StatusAccepted}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			mention := passEvent(passRole)
			mention.DedupeKey, mention.SourceEventID, mention.PayloadSummary = contracts.AgentSendDedupeKey(passHolder, id.New()), "4710", "the mention"
			event := passEvent(passRole)
			event.DedupeKey = mention.DedupeKey
			subject := bus.KeptRoleSubject(passRole)
			msgID := bus.KeptAttemptMsgID(mention.DedupeKey, passRole, 1)
			if row.status == http.StatusOK {
				rig.claimed(t, passHolder, passRole, "INFRA")
				subject = contracts.LegacyAgentSubject(passHolder)
				mention.Topic, msgID = subject, bus.ForwardMsgID(mention.DedupeKey, subject)
			}
			if err := rig.publishCopy(testwait.Context(t), passHolder, subject, mention, msgID); err != nil {
				t.Fatalf("store the mention as Dispatch's outbox does: %v", err)
			}
			rig.send(t, passOf(t, passDispatch(), event)).require(t, "the event", row.status).requireOwnRepeat(t, "the event", mention.EventID)
			rig.one(t, subject)
		})
	}
	t.Run("an agent's message holds the key", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		key := contracts.AgentSendDedupeKey(passHolder, id.New())
		rig.claimed(t, passHolder, passRole, "INFRA")
		subject := contracts.LegacyAgentSubject(passHolder)
		agents := passEnvelope(passRole, "agent", passOther, key, "an agent's words")
		agents.Topic = subject
		if err := rig.harness.client.PublishStoredAs(testwait.Context(t), subject, agents, bus.ForwardMsgID(key, subject)); err != nil {
			t.Fatalf("store the agent's message: %v", err)
		}
		event := passEvent(passRole)
		event.DedupeKey = key
		rig.send(t, passOf(t, passDispatch(), event)).requireKeyTaken(t, "the event", "an agent's words")
	})
}

func registrationAfter(t *testing.T, rig *passRig, sessionID string, sequence uint64) string {
	t.Helper()
	streamID, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	return payloadJSON(t, map[string]any{"session_id": sessionID, "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"stream_id": streamID, "seq": sequence}}})
}

func TestAnAgentThatIsMentionedAndHoldsTheRoleSeesTheMessageOnce(t *testing.T) {
	t.Parallel()
	for name, sent := range map[string]struct {
		item    contracts.Envelope
		mention string
		ago     time.Duration
	}{
		"a comment": {passPost(passRole), "4709", 0},
		"an event":  {passEvent(passRole), "4709", 0},
		"a comment whose mention was stored late": {passPost(passRole), bus.DispatchPostEventID(deliveredPost), 2 * lateFrameAge},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			subject, item := contracts.LegacyAgentSubject(passHolder), sent.item
			mention := item
			mention.EventID, mention.SourceEventID, mention.Topic = id.New(), sent.mention, subject
			mention.IssuedAt = time.Now().Add(-sent.ago).UnixMilli()
			mention.DedupeKey = contracts.AgentSendDedupeKey(passHolder, id.New())
			item.MentionDedupeKeys = map[string]string{passHolder: mention.DedupeKey}
			if err := rig.publishCopy(testwait.Context(t), passHolder, subject, mention, bus.ForwardMsgID(mention.DedupeKey, subject)); err != nil {
				t.Fatalf("store the mention as Dispatch's outbox does: %v", err)
			}
			rig.send(t, passOf(t, passDispatch(), item)).requireOwnRepeat(t, name+" for the role", mention.EventID)
			rig.one(t, subject)
			if kept := rig.keptCopies(t, passRole); len(kept) != 0 {
				t.Fatalf("the role's kept lane holds %+v, want nothing: its holder has the comment", kept)
			}
		})
	}
	const mentionedRole = "legion-infra-infra-10-reviewer"
	mentioned := func(t *testing.T, rig *passRig) (comment, event contracts.Envelope) {
		t.Helper()
		rig.claimed(t, passHolder, mentionedRole, "INFRA")
		comment, event = passPost(mentionedRole), passEvent(passRole)
		rig.send(t, passOf(t, passDispatch(), comment)).require(t, "the comment for the mentioned role", http.StatusOK)
		key := rig.one(t, contracts.LegacyAgentSubject(passHolder)).DedupeKey
		if key != contracts.RoleForwardDedupePrefix+comment.DedupeKey || !strings.HasPrefix(comment.DedupeKey, bus.PublishDedupePrefix) {
			t.Fatalf("the agent has the comment under %q, want its key %q as a forward to a role", key, comment.DedupeKey)
		}
		event.MentionDedupeKeys = map[string]string{passHolder: key}
		return comment, event
	}
	t.Run("an event of a comment that mentions the agent's other role", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		comment, event := mentioned(t, rig)
		rig.claimed(t, passHolder, passRole, "INFRA")
		rig.send(t, passOf(t, passDispatch(), event)).require(t, "the event", http.StatusOK).requireOwnRepeat(t, "the event", comment.EventID)
		rig.one(t, contracts.LegacyAgentSubject(passHolder))
	})
	t.Run("an event that is kept until the mentioned agent takes the role", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		comment, event := mentioned(t, rig)
		rig.send(t, passOf(t, passDispatch(), event)).require(t, "the event", http.StatusAccepted).requireOwnRepeat(t, "the event", event.EventID)
		rig.claimed(t, passHolder, passRole, "INFRA")
		testwait.Eventually(t, "the role's kept lane to end", func() bool {
			cursor, err := rig.harness.client.ReadKeptRoleCursorAt(testwait.Context(t), passRole, (keptLane{role: passRole}).cursorSubject())
			return err == nil && cursor.Cursor.Kept != 0
		})
		if held := rig.one(t, contracts.LegacyAgentSubject(passHolder)); held.EventID != comment.EventID {
			t.Fatalf("the agent has event %s, want only the comment %s", held.EventID, comment.EventID)
		}
		if notices := rig.copies(t, bus.KeptExpiredSubject(passRole)); len(notices) != 0 {
			t.Fatalf("Dispatch was told %+v, want no notice: the agent has the comment", notices)
		}
		if parked := rig.copies(t, bus.KeptRoleOrdinarySubject(passRole)); len(parked) != 0 {
			t.Fatalf("the role's lane for an ordinary holder holds %+v, want nothing: the agent has the comment", parked)
		}
		if parked := linesIn(rig.harness.logs.String(), "listener parked a routine role copy for an eligible holder", nil); len(parked) != 0 {
			t.Fatalf("the walk parked the event %v, want it taken as the comment the agent has", parked)
		}
	})
	t.Run("an event that is kept until the agent that has its routine mention takes the role", func(t *testing.T) {
		t.Parallel()
		rig := newPassRig(t)
		rig.claimed(t, passHolder, mentionedRole, "INFRA")
		subject, event := contracts.LegacyAgentSubject(passHolder), passEvent(passRole)
		mention := event
		mention.EventID, mention.SourceEventID, mention.Topic = id.New(), "4709", subject
		mention.DedupeKey = contracts.AgentSendDedupeKey(passHolder, id.New())
		event.MentionDedupeKeys = map[string]string{passHolder: mention.DedupeKey}
		if err := rig.publishCopy(testwait.Context(t), passHolder, subject, mention, bus.ForwardMsgID(mention.DedupeKey, subject)); err != nil {
			t.Fatalf("store the mention as Dispatch's outbox does: %v", err)
		}
		rig.send(t, passOf(t, passDispatch(), event)).require(t, "the event", http.StatusAccepted).requireOwnRepeat(t, "the event", event.EventID)
		rig.claimed(t, passHolder, passRole, "INFRA")
		const parkedLine = "listener parked a routine role copy for an eligible holder"
		testwait.Eventually(t, "the role's kept lane to end or to park the event", func() bool {
			cursor, err := rig.harness.client.ReadKeptRoleCursorAt(testwait.Context(t), passRole, (keptLane{role: passRole}).cursorSubject())
			return err == nil && cursor.Cursor.Kept != 0 || len(linesIn(rig.harness.logs.String(), parkedLine, nil)) != 0
		})
		if parked := linesIn(rig.harness.logs.String(), parkedLine, nil); len(parked) != 0 {
			t.Fatalf("the walk parked the event %v, want it taken as the mention the agent has", parked)
		}
		if parked := rig.copies(t, bus.KeptRoleOrdinarySubject(passRole)); len(parked) != 0 {
			t.Fatalf("the role's lane for an ordinary holder holds %+v, want nothing: the agent has the mention", parked)
		}
		if held := rig.one(t, subject); held.EventID != mention.EventID {
			t.Fatalf("the agent has event %s, want only the mention %s", held.EventID, mention.EventID)
		}
		if notices := rig.copies(t, bus.KeptExpiredSubject(passRole)); len(notices) != 0 {
			t.Fatalf("Dispatch was told %+v, want no notice: the agent has the mention", notices)
		}
	})
}

func TestAnEventForASilentHolderIsKeptAtOnceAndReachesTheNextHolder(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	rig.harness.sessionClock.Advance(session.LiveWindow + time.Second)
	item := passEvent(passRole)
	if kept := rig.send(t, passOf(t, passDispatch(), item)).require(t, "the event for the silent holder", http.StatusAccepted); !kept.taken.Kept || kept.taken.HolderState == session.Live {
		t.Fatalf("the event was answered %s, want it kept past a holder that is not live", kept.body)
	}
	rig.one(t, bus.KeptRoleSubject(passRole))
	if copies := rig.forwards(t, passHolder); len(copies) != 0 {
		t.Fatalf("the silent holder was sent %+v, want nothing", copies)
	}
	const next = "ses_pass_next_holder"
	rig.claimed(t, next, passRole, "INFRA")
	testwait.Eventually(t, "the next holder to be sent the event", func() bool {
		copies := rig.forwards(t, next)
		return len(copies) == 1 && copies[0].EventID == item.EventID
	})
}

func TestAnEnvelopeThatIsNeitherAPostNorAnEventOfDispatchsIsRefused(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	post, event := passPost(passRole), passEvent(passRole)
	eventUnderAPostsKey, postUnderAnEventsKey, agents, marked, badPost, words := event, post, event, event, event, event
	eventUnderAPostsKey.DedupeKey, postUnderAnEventsKey.DedupeKey = post.DedupeKey, event.DedupeKey
	agents.Source, marked.Role = "agent", passRole
	badPost.SourceEventID, words.SourceEventID = "dispatch-post:bad", "an event"
	for name, item := range map[string]contracts.Envelope{
		"an event under a post's key": eventUnderAPostsKey, "a post under an event's key": postUnderAnEventsKey,
		"an agent's message": agents, "a role-marked message": marked,
		"an event named as a post that is none": badPost, "an event named by words": words,
	} {
		rig.send(t, passOf(t, passDispatch(), item)).require(t, name+", from Dispatch", http.StatusBadRequest)
	}
	for name, item := range map[string]contracts.Envelope{"Dispatch's post": post, "Dispatch's event": event} {
		rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, name+", from a session", http.StatusBadRequest)
		rig.send(t, passOf(t, passDaemon("INFRA"), item)).require(t, name+", from the daemon", http.StatusBadRequest)
	}
	if copies := rig.keptCopies(t, passRole); len(copies) != 0 {
		t.Fatalf("the lane holds %+v, want nothing", copies)
	}
}

func TestDispatchSendsToARoleOfAPrivateProject(t *testing.T) {
	t.Parallel()
	const role = "legion-priv-priv-9-reviewer"
	rig := newPassRig(t)
	rig.makePrivate(t, "PRIV")
	rig.send(t, passOf(t, passSession(passSender, "INFRA"), passEnvelope(role, "agent", passSender, "private-"+id.New(), "not its project"))).
		require(t, "a session of another project", http.StatusForbidden)
	event := passEvent(role)
	event.Payload = payloadOf(t, dispatchFrame(t, "role forward: PRIV's issue event on the token's role's lane"))
	for _, item := range []contracts.Envelope{passPost(role), event} {
		rig.send(t, passOf(t, passDispatch(), item)).require(t, item.PayloadSummary+" of Dispatch's", http.StatusAccepted)
	}
	kept := rig.stored(t, bus.KeptRoleSubject(role))
	rig.claimed(t, privOwner, role, "PRIV")
	rig.send(t, passOf(t, passDispatch(), passEvent(role))).require(t, "an event for the live holder", http.StatusOK)
	testwait.Eventually(t, "the holder to be sent both kept messages and the event", func() bool { return len(rig.forwards(t, privOwner)) == 3 })
	private := visible.PrivateList{State: visible.ListWhole, Projects: []string{"PRIV"}}
	for _, stored := range append(kept, rig.stored(t, contracts.LegacyAgentSubject(privOwner))...) {
		scope := copyScopeOf(privOwner, stored.Subject, stored.Keep.Origin, stored.Data)
		for _, reader := range []struct {
			project string
			sees    bool
		}{{"PRIV", true}, {"INFRA", false}} {
			for rule, read := range map[string]struct {
				verdict frameVerdict
				sees    bool
			}{
				"the private-project rule": {privateFrameVerdict(sessionScope{known: true, projects: []string{reader.project}}.mail(), private, scope), reader.sees},
				"the edge rule":            {edgeFrameVerdict(nil, []string{reader.project}, scope), reader.sees && scope.text.Event != nil},
			} {
				if (read.verdict.action != frameDrop) != read.sees {
					t.Errorf("by %s a reader of %s gets %s on %s from %s as %+v, want it seen %t", rule, reader.project, stored.Data, stored.Subject, stored.Keep.Origin, read.verdict, read.sees)
				}
			}
		}
	}
}

func TestDispatchsRepeatFindsACopyThatNamesTheRolesTopicAsItsOrigin(t *testing.T) {
	t.Parallel()
	for name, item := range map[string]contracts.Envelope{"a post": passPost(passRole), "an event": passEvent(passRole)} {
		for _, held := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, held %t", name, held), func(t *testing.T) {
				t.Parallel()
				rig := newPassRig(t)
				subject, status := bus.KeptRoleSubject(passRole), http.StatusAccepted
				if held {
					subject, status = contracts.LegacyAgentSubject(passHolder), http.StatusOK
					rig.claimed(t, passHolder, passRole, "INFRA")
				}
				now := rig.deps.delivery
				before := *now
				before.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
					return now.keepPublish(ctx, subject, item, msgID, bus.ForwardKeep(contracts.RoleTopicPrefix+passRole, keep))
				}
				before.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
					return now.forwardRole(ctx, subject, item, msgID, timeout, bus.ForwardKeep(contracts.RoleTopicPrefix+passRole, keep))
				}
				before.publishAutomatic = func(ctx context.Context, session, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
					return now.publishAutomaticEnvelope(ctx, session, subject, item, msgID, bus.ForwardKeep(contracts.RoleTopicPrefix+passRole, keep))
				}
				rig.deps.delivery = &before
				rig.send(t, passOf(t, passDispatch(), item)).require(t, "the first send", status)
				rig.deps.delivery = now
				rig.send(t, passOf(t, passDispatch(), item)).requireOwnRepeat(t, "the same send again", item.EventID)
				if stored := rig.stored(t, subject); len(stored) != 1 || stored[0].Keep.Origin != item.Topic {
					t.Fatalf("%s holds %+v, want the first send's copy alone, from the origin %s", subject, stored, item.Topic)
				}
			})
		}
	}
}

func TestAnIssuesEventIsKeptAndNeverHandedToADaemonInPlaceOfItsAgent(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	const agent = "ses_pass_stopped_agent"
	rig.legionAnswers(t, "infra", "INFRA-9", "reviewer", passRole, agent)
	item := passEvent(passRole)
	if kept := rig.send(t, passOf(t, passDispatch(), item)).require(t, "the event", http.StatusAccepted); !kept.taken.Kept {
		t.Fatalf("the event was answered %s, want it kept", kept.body)
	}
	rig.one(t, bus.KeptRoleSubject(passRole))
	if handed := rig.send(t, passOf(t, passDispatch(), passPost(passRole))).require(t, "the post", http.StatusOK); handed.taken.Recipient != agent {
		t.Fatalf("the post was answered %s, want it handed off for the stopped agent %s, which the answer names", handed.body, agent)
	}
}

func TestAConnectedOnlySendOfDispatchsKeepsNothing(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	const lapsedRole, liveRole, lapsed = "legion-infra-infra-10-reviewer", "legion-infra-infra-11-reviewer", "ses_pass_lapsed"
	rig.claimed(t, lapsed, lapsedRole, "INFRA")
	rig.deregister(t, lapsed, "")
	rig.claimed(t, passHolder, liveRole, "INFRA")
	for _, row := range []struct {
		role   string
		status int
	}{{passRole, http.StatusConflict}, {lapsedRole, http.StatusConflict}, {liveRole, http.StatusOK}} {
		for _, item := range []contracts.Envelope{passEvent(row.role), passPost(row.role)} {
			request := passOf(t, passDispatch(), item)
			request.DeliveryMode = native.RoleDeliveryConnectedOnly
			rig.send(t, request).require(t, item.PayloadSummary+" for "+row.role, row.status)
		}
		if copies := rig.keptCopies(t, row.role); len(copies) != 0 {
			t.Fatalf("role %s's lane holds %+v, want nothing", row.role, copies)
		}
	}
	if copies := rig.forwards(t, passHolder); len(copies) != 2 {
		t.Fatalf("the live holder was sent %d messages, want both", len(copies))
	}
}

func TestALaterAttemptIsKeptUnderItsOwnID(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testALaterAttemptIsKeptUnderItsOwnID)
}

func testALaterAttemptIsKeptUnderItsOwnID(t *testing.T, options ...bus.ConnectOption) {
	hours := newHourRigOn(t, testnats.URL(t), options...)
	hours.admitRoutineForwards()
	l := hours.listeners[0]
	const role = "pass-attempts"
	met := metrics.New()
	rig := &passRig{pass: newRolePass(l.route, newRolePassGauge(met), newListenerRequests(met), logging.New("test"))}
	if err := rig.pass.subscribe(); err != nil {
		t.Fatalf("subscribe to the hand-overs: %v", err)
	}
	rig.service = testnats.Connect(t, hours.uri, natsgo.CustomInboxPrefix(natsgrant.RoleServiceInbox))
	t.Cleanup(rig.service.Close)

	item := passEvent(role)
	attempt := func(n int) native.RolePassRequest {
		request := passOf(t, passDispatch(), item)
		if n > 1 {
			request.PublicationID = bus.KeptAttemptMsgID(item.DedupeKey, role, n)
		}
		return request
	}
	expire := func(n int) {
		t.Helper()
		hours.driveClocks()
		hours.moveClock(time.Hour + time.Minute)
		hours.sweepTogether()
		hours.waitReported(role, expiryNoticeLine, n)
		hours.moveClock(0)
	}
	for n := range 3 {
		rig.send(t, attempt(n+1)).require(t, fmt.Sprintf("attempt %d", n+1), http.StatusAccepted)
		hours.settle(role)
		expire(n + 1)
	}
	copies := hours.laneCopies(role)
	if len(copies) != 3 || !reflect.DeepEqual(copies[0].item, copies[1].item) || !reflect.DeepEqual(copies[0].item, copies[2].item) {
		t.Fatalf("the lane holds %+v, want the event three times", copies)
	}
	var attempts []int
	for _, notice := range hours.expiryNotices(role) {
		attempts = append(attempts, notice.notice.Attempt)
	}
	if !slices.Equal(attempts, []int{1, 2, 3}) {
		t.Fatalf("the notices name the attempts %v, want 1, 2 and 3", attempts)
	}

	const holder = "ses_pass_attempts"
	hours.claim(l, holder, role, liveRoleActEntry)
	rig.send(t, attempt(4)).require(t, "the fourth attempt, to a live holder", http.StatusOK)
	rig.send(t, attempt(5)).requireOwnRepeat(t, "the fifth attempt, to the same holder", item.EventID)
	const unheld = "pass-attempts-unheld"
	var taken contracts.Envelope
	for to, status := range map[string]int{role: http.StatusOK, unheld: http.StatusAccepted} {
		item := passEvent(to)
		item.DedupeKey = bus.TakenFrameDedupeKey(item.DedupeKey, item.Source, 7)
		again := passOf(t, passDispatch(), item)
		again.PublicationID = bus.KeptAttemptMsgID(item.DedupeKey, to, 2)
		rig.send(t, again).require(t, "the second attempt of an event that a takeover gave its key", status)
		if to == role {
			taken = item
		} else if kept := hours.laneCopies(to); len(kept) != 1 || kept[0].item.DedupeKey != item.DedupeKey {
			t.Fatalf("the lane of a role that nobody holds has %+v, want the event that a takeover gave its key", kept)
		}
	}
	if forwards := hours.envelopesOn(contracts.LegacyAgentSubject(holder)); len(forwards) != 2 || forwards[0].DedupeKey != roleForwardDedupePrefix+item.DedupeKey || forwards[1].EventID != taken.EventID {
		t.Fatalf("the holder was sent %+v, want the event once, under the forward's usual key, and the one taken over", forwards)
	}

	for name, publicationID := range map[string]string{
		"a first attempt's message id": bus.KeptAttemptMsgID(item.DedupeKey, role, 1), "another role's attempt": bus.KeptAttemptMsgID(item.DedupeKey, "another-role", 2),
		"another key's attempt": bus.KeptAttemptMsgID("another-key", role, 2), "any other id": "another-id",
	} {
		request := attempt(1)
		request.PublicationID = publicationID
		rig.send(t, request).require(t, name, http.StatusBadRequest)
	}
	sessions := passEnvelope(role, "agent", passSender, "own-"+id.New(), "a session's second attempt")
	request := passOf(t, passSession(passSender, "INFRA"), sessions)
	request.PublicationID = bus.KeptAttemptMsgID(sessions.DedupeKey, role, 2)
	rig.send(t, request).require(t, "a session's attempt", http.StatusBadRequest)
}

func (r *passRig) claimedBeforeTheKeep(t *testing.T, then ...func()) (claim func()) {
	t.Helper()
	keeping, claimed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	delivery := *r.deps.delivery
	publish := delivery.keepPublish
	delivery.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		once.Do(func() {
			close(keeping)
			<-claimed
		})
		return publish(ctx, subject, item, msgID, keep)
	}
	r.deps.delivery = &delivery
	release := sync.OnceFunc(func() { close(claimed) })
	t.Cleanup(release)
	return func() {
		testwait.Receive(t, "the event's keep, after the lookup found no holder", keeping)
		r.claimed(t, passHolder, passRole, "INFRA")
		for _, act := range then {
			act()
		}
		release()
	}
}

func TestAnEventKeptWhileItsRoleWasClaimedReachesTheHolderBeforeTheNext(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	first, second := passEvent(passRole), passEvent(passRole)
	first.PayloadSummary, second.PayloadSummary = "the first event", "the second event"
	held, release := rig.holdForwards(t, func(item contracts.Envelope) bool { return item.PayloadSummary == first.PayloadSummary })
	claim := rig.claimedBeforeTheKeep(t)
	answered := rig.start(t, passOf(t, passDispatch(), first))
	claim()
	testwait.Receive(t, "the kept event's forward to the new holder", held)
	testwait.Quiet(t, "the first event's answer", answered, 100*time.Millisecond, "the holder does not have the event yet")
	release()
	receivePassed(t, "the first event", answered).require(t, "the first event", http.StatusAccepted)
	rig.send(t, passOf(t, passDispatch(), second)).require(t, "the second event", http.StatusOK)
	var order []string
	for _, item := range rig.forwards(t, passHolder) {
		order = append(order, item.PayloadSummary)
	}
	if !slices.Equal(order, []string{first.PayloadSummary, second.PayloadSummary}) {
		t.Fatalf("the holder was sent %v, want the first event before the second", order)
	}
}

func (r *passRig) keptForASilentHolder(t *testing.T) (first, second contracts.Envelope) {
	t.Helper()
	return r.keptOfClassForASilentHolder(t, contracts.ControllerDeliveryRoutine)
}

func (r *passRig) keptOfClassForASilentHolder(t *testing.T, class string) (first, second contracts.Envelope) {
	t.Helper()
	first, second = passEvent(passRole), passEvent(passRole)
	first.PayloadSummary, second.PayloadSummary = "the first event", "the second event"
	first.ControllerDelivery, second.ControllerDelivery = class, class
	return r.keepForASilentHolder(t, passDispatch(), first), second
}

func (r *passRig) keepForASilentHolder(t *testing.T, caller native.VerifiedDelegatedCaller, item contracts.Envelope) contracts.Envelope {
	t.Helper()
	r.claimed(t, passHolder, passRole, "INFRA")
	r.goesSilent()
	delivery := *r.deps.delivery
	delivery.clock = clocktest.TimeoutsAtGiveUp(t, clock.Real())
	r.deps.delivery = &delivery
	item.EventID = r.send(t, passOf(t, caller, item)).require(t, "a message for a silent holder", http.StatusAccepted).taken.EventID
	awaitKeptHandoversIdle(t, r.deps.delivery, passRole)
	r.holdSendClock()
	return item
}

func (r *passRig) holdSendClock() {
	r.sends = clocktest.New(r.harness.sessionClock.Now())
	onStillClock(r.deps, r.sends)
}

func (r *passRig) goesSilent() { r.harness.sessionClock.Advance(session.LiveWindow + time.Second) }

func (r *passRig) isLiveAgain() {
	clk := r.harness.sessionClock
	clk.Set(clk.Now().Add(-session.LiveWindow - time.Second))
}

func (r *passRig) comesBack(t *testing.T) {
	t.Helper()
	requireStatus(t, r.subscribe(t, r.namedToken(passHolder, "INFRA"), passHolder), http.StatusOK, "the holder's next registration")
}

func (r *passRig) holdDrains(t *testing.T) (release func()) {
	t.Helper()
	release, held := r.deps.delivery.roleKeepDrains.hold(testwait.Context(t), passRole)
	if !held {
		t.Fatal("another drain holds the role's lane")
	}
	release = sync.OnceFunc(release)
	t.Cleanup(release)
	return release
}

func (r *passRig) looksTwice(t *testing.T, request native.RolePassRequest) (answered <-chan passedResult) {
	t.Helper()
	r.awaitSecondLook(t, func() { answered = r.start(t, request) })
	return answered
}

func (r *passRig) awaitSecondLook(t *testing.T, after func()) {
	t.Helper()
	const readsOfOneLook = 2
	reads := keptLaneHeadReads(t, r.harness.client, passRole)
	after()
	testwait.Eventually(t, "the send's second look at the role's kept lane", func() bool { return reads() > readsOfOneLook })
}

type countedClaims struct {
	natsgo.KeyValue
	reads *atomic.Int64
}

func (kv countedClaims) Get(key string) (natsgo.KeyValueEntry, error) {
	kv.reads.Add(1)
	return kv.KeyValue.Get(key)
}

func (kv countedClaims) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return kv.Get(passRole)
}

func (r *passRig) requireDrains(t *testing.T, starters string, count int64) {
	t.Helper()
	var underWay int64
	if started, begun := r.deps.delivery.roleKeepDrains.started.Load(passRole); begun {
		underWay = started.(*atomic.Int64).Load()
	}
	if underWay != count {
		t.Fatalf("%d drains of the lane are under way, want %d: %s", underWay, count, starters)
	}
}

func (r *passRig) awaitLaneDrained(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the role's kept lane to be drained", func() bool {
		head, err := readKeptLaneHead(testwait.Context(t), r.harness.client, keptLane{role: passRole})
		return err == nil && head.last != 0 && !head.left
	})
	awaitKeptHandoversIdle(t, r.deps.delivery, passRole)
}

func (r *passRig) failRead(t *testing.T, reads *bustest.UnreadableReads, kind bustest.ReadKind, subject string) {
	t.Helper()
	if kind != bustest.SequenceRead {
		reads.Fail(kind, subject, -1)
		return
	}
	stored := r.stored(t, subject)
	if len(stored) != 1 {
		t.Fatalf("the stream holds %d messages on %s, want the one to fail the reads of", len(stored), subject)
	}
	reads.FailAt(stored[0].Sequence, -1)
}

func requireRefusedRead(t *testing.T, reads *bustest.UnreadableReads) {
	t.Helper()
	if sent := reads.Reads(); !slices.ContainsFunc(sent, func(read bustest.StoredRead) bool { return read.Unread }) {
		t.Fatalf("NATS answered every read, so this case tried nothing: %+v", sent)
	}
}

func (r *passRig) requireWindowEnds(t *testing.T, what string, answered <-chan passedResult) {
	t.Helper()
	r.sends.Advance(publishDeliveryWindow)
	if answer := receivePassed(t, what, answered).require(t, what, http.StatusGatewayTimeout); answer.refusal.Code == listenerwire.CodeMaybeStored {
		t.Fatalf("%s was answered %s, want nothing of it stored", what, answer.body)
	}
}

func (r *passRig) requireWindowEndsMaybeStored(t *testing.T, what string, answered <-chan passedResult) {
	t.Helper()
	r.sends.Advance(publishDeliveryWindow)
	if answer := receivePassed(t, what, answered).require(t, what, http.StatusServiceUnavailable); answer.refusal.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("%s was answered %s, want the code %s", what, answer.body, listenerwire.CodeMaybeStored)
	}
}

func (r *passRig) writeKeptCursor(t *testing.T, next func(copyAt uint64) bus.KeptRoleCursor) {
	t.Helper()
	ctx, client := testwait.Context(t), r.harness.client
	kept, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(passRole), 1)
	if err != nil {
		t.Fatalf("read the kept event: %v", err)
	}
	stored, err := client.ReadKeptRoleCursor(ctx, passRole)
	if err != nil {
		t.Fatalf("read the lane's cursor: %v", err)
	}
	body, err := json.Marshal(next(kept.Sequence))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(passRole), body, stored.Sequence); err != nil {
		t.Fatalf("write the lane's cursor as another listener: %v", err)
	}
}

func (r *passRig) otherListenerClaims(t *testing.T) {
	t.Helper()
	r.writeKeptCursor(t, func(copyAt uint64) bus.KeptRoleCursor { return bus.KeptRoleCursor{Claiming: copyAt} })
}

func (r *passRig) otherListenerHandsOver(t *testing.T, item contracts.Envelope) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(passHolder)
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, passHolder)
	if err := r.publishCopy(testwait.Context(t), passHolder, subject, item, bus.ForwardMsgID(item.DedupeKey, subject)); err != nil {
		t.Fatalf("forward the kept event as another listener: %v", err)
	}
	r.writeKeptCursor(t, func(copyAt uint64) bus.KeptRoleCursor { return bus.KeptRoleCursor{Kept: copyAt} })
}

func requireInOrder(t *testing.T, what string, copies []contracts.Envelope, want ...contracts.Envelope) {
	t.Helper()
	if !slices.EqualFunc(copies, want, func(got, want contracts.Envelope) bool { return got.EventID == want.EventID }) {
		t.Fatalf("%s holds %+v, want %+v", what, copies, want)
	}
}

func TestACommentWaitsForAnOlderMessageThatIsKeptForItsRole(t *testing.T) {
	t.Parallel()
	for name, kept := range map[string]struct {
		caller native.VerifiedDelegatedCaller
		item   contracts.Envelope
	}{
		"an issue's event":   {passDispatch(), passEvent(passRole)},
		"an agent's message": {passSession(passSender, "INFRA"), passEnvelope(passRole, "agent", passSender, "older-"+id.New(), "an agent's message")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			older, comment := rig.keepForASilentHolder(t, kept.caller, kept.item), passPost(passRole)
			release := rig.holdDrains(t)
			rig.comesBack(t)
			request := passOf(t, passDispatch(), comment)
			rig.requireWindowEnds(t, "the comment", rig.looksTwice(t, request))
			requireInOrder(t, "the holder, while the older message is kept", rig.forwards(t, passHolder))
			requireInOrder(t, "the lane, which keeps no comment", rig.keptCopies(t, passRole), older)
			release()
			rig.send(t, request).require(t, "the comment again", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), older, comment)
		})
	}
}

func TestAnEventKeptForASilentHolderReachesItBeforeTheNext(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]func(t *testing.T, rig *passRig, first, second contracts.Envelope){
		"the holder comes back": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			held, release := rig.holdForwards(t, func(item contracts.Envelope) bool { return item.EventID == first.EventID })
			rig.comesBack(t)
			testwait.Receive(t, "the kept event's forward", held)
			agents := passEnvelope(passRole, "agent", passSender, "agents-"+id.New(), "an agent's message")
			sent := rig.send(t, passOf(t, passSession(passSender, "INFRA"), agents)).require(t, "an agent's message, which waits for no event", http.StatusOK)
			agents.EventID = sent.taken.EventID
			answered := rig.looksTwice(t, passOf(t, passDispatch(), second))
			rig.requireDrains(t, "the holder's registration alone", 1)
			release()
			receivePassed(t, "the second event", answered).require(t, "the second event", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), agents, first, second)
		},
		"another listener hands the first event over": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			rig.otherListenerClaims(t)
			release := rig.holdDrains(t)
			rig.comesBack(t)
			answered := rig.looksTwice(t, passOf(t, passDispatch(), second))
			rig.requireDrains(t, "the holder's registration alone", 1)
			release()
			rig.otherListenerHandsOver(t, first)
			receivePassed(t, "the second event", answered).require(t, "the second event", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second)
		},
		"another listener hands the first event over, and no drain of this one runs": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			rig.otherListenerClaims(t)
			rig.isLiveAgain()
			answered := rig.looksTwice(t, passOf(t, passDispatch(), second))
			rig.requireDrains(t, "none", 0)
			rig.otherListenerHandsOver(t, first)
			receivePassed(t, "the second event", answered).require(t, "the second event", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second)
		},
		"another listener hands the first event over, and the next kept one can lie far past it": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			rig.otherListenerClaims(t)
			delivery := *rig.deps.delivery
			delivery.keptSearchMax = 1
			rig.deps.delivery = &delivery
			far := passEvent(passRole)
			if _, err := keepRoleMessage(delivery, passRole, far, bus.KeepFor(0, far.DedupeKey)); err != nil {
				t.Fatalf("keep an event as a listener that then stopped: %v", err)
			}
			startWalksThatOnlyClaimsWake(t, delivery)
			rig.isLiveAgain()
			answered := rig.looksTwice(t, passOf(t, passDispatch(), second))
			rig.requireDrains(t, "none", 0)
			rig.otherListenerHandsOver(t, first)
			receivePassed(t, "the second event", answered).require(t, "the second event", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, far, second)
		},
		"another listener holds the lane past the delivery window": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			rig.otherListenerClaims(t)
			release := rig.holdDrains(t)
			rig.comesBack(t)
			request := passOf(t, passDispatch(), second)
			answered := rig.looksTwice(t, request)
			release()
			rig.requireWindowEnds(t, "the second event", answered)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder))
			requireInOrder(t, "the lane", rig.keptCopies(t, passRole), first)
			rig.otherListenerHandsOver(t, first)
			rig.send(t, request).require(t, "the second event again", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second)
		},
		"the second event is sent again while the lane's drain cannot run": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			release := rig.holdDrains(t)
			rig.comesBack(t)
			request := passOf(t, passDispatch(), second)
			rig.requireWindowEnds(t, "the second event", rig.looksTwice(t, request))
			rig.requireWindowEnds(t, "the second event again", rig.looksTwice(t, request))
			rig.requireDrains(t, "the holder's registration alone", 1)
			release()
			rig.send(t, request).require(t, "the second event once more", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second)
		},
		"nothing else hands the first event over": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			rig.isLiveAgain()
			rig.requireDrains(t, "none", 0)
			rig.send(t, passOf(t, passDispatch(), second)).require(t, "the second event", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second)
		},
		"the first event is sent again before the lane's drain can run": func(t *testing.T, rig *passRig, first, _ contracts.Envelope) {
			release := rig.holdDrains(t)
			rig.comesBack(t)
			rig.send(t, passOf(t, passDispatch(), first)).requireOwnRepeat(t, "the first event again", first.EventID)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first)
			release()
			rig.awaitLaneDrained(t)
			requireInOrder(t, "the holder, once the lane's drain has run", rig.forwards(t, passHolder), first)
		},
		"every forward of the first event fails until its hour is over": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			js := rig.harness.client.JS()
			marked := provisionDeclaredMarkedExpiries(t, js)
			delivery := *rig.deps.delivery
			publish, now := delivery.publishAutomaticEnvelope, delivery.now
			tried := make(chan struct{})
			try := sync.OnceFunc(func() { close(tried) })
			delivery.publishAutomatic = func(ctx context.Context, session, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				if item.EventID == first.EventID {
					try()
					return bus.StoredAck{}, errors.New("this event's forward fails")
				}
				return publish(ctx, session, subject, item, msgID, keep)
			}
			var later atomic.Int64
			delivery.now = func() time.Time { return now().Add(time.Duration(later.Load())) }
			drains := clocktest.New(time.Now())
			delivery.clock = drains
			rig.deps.delivery = &delivery
			release := rig.holdDrains(t)
			rig.comesBack(t)
			request := passOf(t, passDispatch(), second)
			answered := rig.looksTwice(t, request)
			release()
			testwait.Receive(t, "the first event's forward, which fails", tried)
			rig.requireWindowEnds(t, "the second event", answered)
			var line struct {
				Role    string `json:"role"`
				EventID string `json:"event_id"`
				Older   string `json:"older_event_id"`
				Age     int64  `json:"older_age"`
			}
			logged := logLines(rig.harness.logs.String(), "listener role send ended behind an older message that is kept for its role")
			if len(logged) != 1 {
				t.Fatalf("the listener logged %d lines that name the event in the way, want 1: %v", len(logged), logged)
			}
			if err := json.Unmarshal([]byte(logged[0]), &line); err != nil {
				t.Fatal(err)
			}
			if line.Role != passRole || line.EventID != second.EventID || line.Older != first.EventID || line.Age <= 0 {
				t.Fatalf("the listener logged %s, want the role, both events and the first one's age", logged[0])
			}
			requireInOrder(t, "the holder", rig.forwards(t, passHolder))
			requireInOrder(t, "the lane", rig.keptCopies(t, passRole), first)
			later.Store(int64(2 * roleKeepWindow))
			sweep := newKeptRoleSweep()
			testwait.Eventually(t, "the first event to end with its marked expiry", func() bool {
				drains.Advance(roleKeepDrainRetryPause)
				sweepKeptRoleLanes(testwait.Context(t), delivery, sweep)
				info, err := js.StreamInfo(marked.Name(), &natsgo.StreamInfoRequest{SubjectsFilter: topology.MarkedExpirySubject})
				return err == nil && info.State.Subjects[topology.MarkedExpirySubject] == 1
			})
			last, err := js.GetLastMsg(marked.Name(), topology.MarkedExpirySubject)
			if err != nil {
				t.Fatalf("read the first event's marked expiry: %v", err)
			}
			var notice bus.KeptCopyExpiry
			if err := json.Unmarshal(last.Data, &notice); err != nil || notice.Role != passRole || notice.EventID != first.EventID || !notice.DeferredForOrdinaryHolder {
				t.Fatalf("Dispatch was told %s (%v), want the marked expiry of role %s's parked copy of %s", last.Data, err, passRole, first.EventID)
			}
			rig.send(t, request).require(t, "the second event again", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), second)
		},
		"the role's kept lane cannot be read": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			release := rig.holdDrains(t)
			rig.comesBack(t)
			unread, err := bus.Connect([]string{rig.url}, bustest.Answered(t)...)
			if err != nil {
				t.Fatal(err)
			}
			bustest.Close(t, unread)
			readable := rig.deps.delivery
			delivery := *readable
			delivery.client = unread
			rig.deps.delivery = &delivery
			request := passOf(t, passDispatch(), second)
			claims := countedClaims{KeyValue: registryRoleKV(t, rig.deps.registry), reads: &atomic.Int64{}}
			setRegistryRoleKV(t, rig.deps.registry, claims)
			answered := rig.start(t, request)
			testwait.Eventually(t, "the send's second try", func() bool { return claims.reads.Load() >= 2 })
			rig.requireWindowEnds(t, "the second event", answered)
			if logged := logLines(rig.harness.logs.String(), "listener role send ended because it could not read its role's kept messages"); len(logged) != 1 {
				t.Fatalf("the log has %d lines that say why the second event was not sent, want 1: %v", len(logged), logged)
			}
			requireInOrder(t, "the holder", rig.forwards(t, passHolder))
			rig.deps.delivery = readable
			release()
			rig.send(t, request).require(t, "the second event again", http.StatusOK)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second)
		},
		"the holder goes silent again": func(t *testing.T, rig *passRig, first, second contracts.Envelope) {
			release := rig.holdDrains(t)
			rig.comesBack(t)
			answered := rig.looksTwice(t, passOf(t, passDispatch(), second))
			rig.goesSilent()
			testwait.Eventually(t, "the second event to be kept", func() bool { return len(rig.keptCopies(t, passRole)) == 2 })
			release()
			receivePassed(t, "the second event", answered).require(t, "the second event", http.StatusAccepted)
			requireInOrder(t, "the lane", rig.keptCopies(t, passRole), first, second)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			first, second := rig.keptForASilentHolder(t)
			row(t, rig, first, second)
		})
	}
}

func TestAnEventHasItsRolesKeptMessagesFarPastTheCursorHandedOverFirst(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	delivery := *rig.deps.delivery
	delivery.clock, delivery.keptSearchMax = clocktest.TimeoutsAtGiveUp(t, clock.Real()), 1
	rig.deps.delivery = &delivery
	startWalksThatOnlyClaimsWake(t, delivery)
	rig.claimed(t, passHolder, passRole, "INFRA")
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	far := []contracts.Envelope{passEvent(passRole), passEvent(passRole)}
	for _, item := range far {
		if _, err := keepRoleMessage(delivery, passRole, item, bus.KeepFor(0, item.DedupeKey)); err != nil {
			t.Fatalf("keep an event as a listener that then stopped: %v", err)
		}
	}
	rig.holdSendClock()
	next := passEvent(passRole)
	rig.send(t, passOf(t, passDispatch(), next)).require(t, "the event after the kept ones", http.StatusOK)
	requireInOrder(t, "the holder", rig.forwards(t, passHolder), far[0], far[1], next)
}

func TestAnEventSentAgainFindsItsOwnFarKeptMessageUnderAnotherListenersClaim(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	delivery := *rig.deps.delivery
	now := delivery.now
	var later atomic.Int64
	delivery.now = func() time.Time { return now().Add(time.Duration(later.Load())) }
	delivery.clock, delivery.keptSearchMax = clocktest.TimeoutsAtGiveUp(t, clock.Real()), 1
	rig.deps.delivery = &delivery
	first, second, next := passEvent(passRole), passEvent(passRole), passEvent(passRole)
	var last uint64
	for _, item := range []contracts.Envelope{first, second} {
		kept, err := keepRoleMessage(delivery, passRole, item, bus.KeepFor(0, item.DedupeKey))
		if err != nil {
			t.Fatalf("keep an event as a listener that then stopped: %v", err)
		}
		last = kept.sequence
	}
	rig.otherListenerClaims(t)
	rig.holdSendClock()
	wire := watchTakeoverWire(t, rig.url)

	answered := rig.looksTwice(t, passOf(t, passDispatch(), first))

	rig.requireDrains(t, "none, during the claim of the listener that stopped", 0)
	if len(delivery.roleKeepDrains.walks.asked) == 0 {
		rig.sends.Advance(publishDeliveryWindow)
	}
	startWalksThatOnlyClaimsWake(t, delivery)
	receivePassed(t, "the first event again", answered).require(t, "the first event again", http.StatusOK)
	requireInOrder(t, "the holder, during the claim", rig.forwards(t, passHolder), first)

	later.Store(int64(2 * bus.KeptRoleClaimWindow))
	rig.send(t, passOf(t, passDispatch(), next)).require(t, "the next event, after the claim", http.StatusOK)
	requireInOrder(t, "the holder, after the claim", rig.forwards(t, passHolder), first, second, next)
	starts := keptSearchStarts(wire.count(rig.harness.client).nexts)
	if twice := searchedTwice(starts, last); len(starts) == 0 || twice != nil {
		t.Errorf("the server searched the kept messages from %v, from %v more than once; want one walk for both sends and the hand-over", starts, twice)
	}
}

func TestASendThatRanOutOfTimeNamesTheOlderMessageThatIsInTheWay(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	older, item := rig.keptForASilentHolder(t)
	delivery := *rig.deps.delivery
	delivery.keptSearchMax = 1
	rig.deps.delivery = &delivery
	rig.otherListenerClaims(t)
	rig.isLiveAgain()
	answered := rig.looksTwice(t, passOf(t, passDispatch(), item))

	far := passEvent(passRole)
	if _, err := keepRoleMessage(delivery, passRole, far, bus.KeepFor(0, far.DedupeKey)); err != nil {
		t.Fatalf("keep an event far past the older one: %v", err)
	}
	for range 2 {
		rig.awaitSecondLook(t, func() {})
	}
	rig.requireWindowEnds(t, "the event", answered)

	behind := logLines(rig.harness.logs.String(), "listener role send ended behind an older message that is kept for its role")
	if len(behind) != 1 || !strings.Contains(behind[0], older.EventID) {
		t.Errorf("the log has the lines %v on an older message in the way, want one, on event %s", behind, older.EventID)
	}
	if unread := logLines(rig.harness.logs.String(), "listener role send ended because it could not read its role's kept messages"); len(unread) != 0 {
		t.Errorf("the log has the lines %v on a next kept message that was not found, want none", unread)
	}
}

func TestAnEventDoesNotWaitForAKeptMessageThatNATSCannotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		read    bustest.ReadKind
		subject string
		waits   bool
	}{
		{"the last one, which the holder has already", bustest.LastRead, bus.KeptRoleSubject(passRole), false},
		{"the next one, where the last one can be read", bustest.SequenceRead, bus.KeptRoleSubject(passRole), true},
		{"the lane's cursor", bustest.LastRead, bus.KeptRoleCursorSubject(passRole), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
			first, second := rig.keptForASilentHolder(t)
			release := func() {}
			if row.waits {
				release = rig.holdDrains(t)
			}
			rig.comesBack(t)
			want := []contracts.Envelope{second, first}
			if !row.waits {
				rig.awaitLaneDrained(t)
				want = []contracts.Envelope{first, second}
			}
			rig.failRead(t, reads, row.read, row.subject)
			receivePassed(t, "the second event", rig.start(t, passOf(t, passDispatch(), second))).require(t, "the second event", http.StatusOK)
			requireRefusedRead(t, reads)
			if logged := logLines(rig.harness.logs.String(), "listener role send does not wait for its role's kept messages: NATS lists a kept message, of this role or another, and cannot read it"); len(logged) != 1 {
				t.Fatalf("the log has %d lines on the message that NATS cannot read, want 1: %v", len(logged), logged)
			}
			reads.Heal()
			release()
			rig.awaitLaneDrained(t)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), want...)
		})
	}
}

func TestAnEventGoesOnWhereNATSCannotReadTheKeptMessageThatItWaitsFor(t *testing.T) {
	t.Parallel()
	for _, forward := range []struct {
		name  string
		class string
		fault error
		ends  func(r *passRig, t *testing.T, what string, answered <-chan passedResult)
	}{
		{"a deliberate event that is not sent", contracts.ControllerDeliveryDeliberate, bus.ErrReconnecting, (*passRig).requireWindowEnds},
		{"a routine event that is not acknowledged", contracts.ControllerDeliveryRoutine, bus.ErrUnacknowledged, (*passRig).requireWindowEndsMaybeStored},
	} {
		for _, row := range []struct {
			name    string
			read    bustest.ReadKind
			subject string
		}{
			{"the last one", bustest.LastRead, bus.KeptRoleSubject(passRole)},
			{"the next one, where the last one can be read", bustest.SequenceRead, bus.KeptRoleSubject(passRole)},
		} {
			t.Run(forward.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				reads := bustest.StartUnreadableReads(t, testnats.URL(t))
				rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
				first, second := rig.keptOfClassForASilentHolder(t, forward.class)
				readable := rig.deps.delivery
				delivery := *readable
				var tries atomic.Int64
				secondTry := make(chan struct{})
				fail := func() error {
					if tries.Add(1) == 2 {
						close(secondTry)
					}
					return forward.fault
				}
				if forward.class == contracts.ControllerDeliveryRoutine {
					delivery.publishAutomatic = func(ctx context.Context, session, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
						if item.EventID != second.EventID {
							return readable.publishAutomaticEnvelope(ctx, session, subject, item, msgID, keep)
						}
						return bus.StoredAck{}, fail()
					}
				} else {
					delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
						if item.EventID != second.EventID {
							return readable.forwardRole(ctx, subject, item, msgID, timeout, keep)
						}
						return nil, fail()
					}
				}
				rig.deps.delivery = &delivery
				release := rig.holdDrains(t)
				rig.comesBack(t)
				request := passOf(t, passDispatch(), second)
				answered := rig.looksTwice(t, request)
				rig.failRead(t, reads, row.read, row.subject)
				testwait.Receive(t, "the second event's second forward", secondTry)
				requireRefusedRead(t, reads)
				forward.ends(rig, t, "the second event", answered)
				for line, want := range map[string]int{
					"listener role send does not wait for its role's kept messages: NATS lists a kept message, of this role or another, and cannot read it": 1,
					"listener role send ended behind an older message that is kept for its role":                                                            0,
				} {
					if logged := logLines(rig.harness.logs.String(), line); len(logged) != want {
						t.Fatalf("the log has %d lines %q, want %d: %v", len(logged), line, want, logged)
					}
				}
				reads.Heal()
				rig.deps.delivery = readable
				release()
				rig.send(t, request).require(t, "the second event again", http.StatusOK)
				requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second)
			})
		}
	}
}

func TestAnEventForASilentHolderIsKeptAtOnceWhereNATSCannotReadTheKeptLane(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		read    bustest.ReadKind
		subject string
		drained bool
	}{
		{"the lane's cursor", bustest.LastRead, bus.KeptRoleCursorSubject(passRole), true},
		{"the next kept message", bustest.NextRead, bus.KeptTopicPrefix + ">", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
			first, second := rig.keptForASilentHolder(t)
			if row.drained {
				rig.comesBack(t)
				rig.awaitLaneDrained(t)
				rig.goesSilent()
			}
			rig.failRead(t, reads, row.read, row.subject)
			receivePassed(t, "the second event", rig.start(t, passOf(t, passDispatch(), second))).require(t, "the second event", http.StatusAccepted)
			testwait.Eventually(t, "NATS to refuse a read of the lane", func() bool {
				return slices.ContainsFunc(reads.Reads(), func(read bustest.StoredRead) bool { return read.Unread })
			})
			reads.Heal()
			requireInOrder(t, "the lane", rig.keptCopies(t, passRole), first, second)
			rig.comesBack(t)
			rig.awaitLaneDrained(t)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), first, second)
		})
	}
}

func TestAKeptEventWhoseHandOverEndsWithTheListenerIsAnsweredMaybeStored(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	delivery := *rig.deps.delivery
	delivery.clock = clocktest.New(time.Now())
	rig.deps.delivery = &delivery
	release, held := delivery.roleKeepDrains.hold(testwait.Context(t), passRole)
	if !held {
		t.Fatal("another drain holds the role's lane")
	}
	defer release()
	answered := rig.start(t, passOf(t, passDispatch(), passEvent(passRole)))
	drains := &delivery.roleKeepDrains.running
	testwait.Eventually(t, "the lane's hand-over to start", func() bool {
		drains.mu.Lock()
		defer drains.mu.Unlock()
		return drains.n > 0
	})
	delivery.roleKeepDrains.end()
	if answer := receivePassed(t, "the event", answered).require(t, "the event", http.StatusServiceUnavailable); answer.refusal.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("the event was answered %s, want the code %s", answer.body, listenerwire.CodeMaybeStored)
	}
	rig.one(t, bus.KeptRoleSubject(passRole))
}

func TestAKeptEventWhoseHandOverOutlastsItsWaitIsAnsweredMaybeStored(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	held, release := rig.holdForwards(t, func(contracts.Envelope) bool { return true })
	fake := clocktest.New(time.Now())
	delivery := *rig.deps.delivery
	delivery.clock = fake
	rig.deps.delivery = &delivery
	claim := rig.claimedBeforeTheKeep(t)
	item := passEvent(passRole)
	item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	answered := rig.start(t, passOf(t, passDispatch(), item))
	claim()
	testwait.Receive(t, "the kept event's forward to the new holder", held)
	fake.AwaitArmedAt(t, "the wait for the lane's hand-over", fake.Now().Add(keptHandOverWait))
	fake.Advance(keptHandOverWait)
	answer := receivePassed(t, "the event", answered).require(t, "the event", http.StatusServiceUnavailable)
	if answer.refusal.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("the event was answered %s, want the code %s", answer.body, listenerwire.CodeMaybeStored)
	}
	release()
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.send(t, passOf(t, passDispatch(), item)).requireOwnRepeat(t, "the event again", item.EventID)
	rig.one(t, contracts.LegacyAgentSubject(passHolder))
}

func TestAKeptRoutineEventsForwardOutlastsTheWaitThatAnswersItMaybeStored(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	held, release := rig.holdForwards(t, func(contracts.Envelope) bool { return true })
	fake := clocktest.New(time.Now())
	delivery := *rig.deps.delivery
	delivery.clock = fake
	rig.deps.delivery = &delivery
	claim := rig.claimedBeforeTheKeep(t)
	draining := rig.holdDrains(t)
	item := passEvent(passRole)
	answered := rig.start(t, passOf(t, passDispatch(), item))
	claim()
	waitEnds := fake.Now().Add(keptHandOverWait)
	testwait.Eventually(t, "the kept event's send to wait for the lane's hand-over", func() bool {
		return len(rig.keptCopies(t, passRole)) == 1 && slices.ContainsFunc(fake.Armed(), waitEnds.Equal)
	})
	fake.Advance(keptHandOverWait / 2)
	draining()
	testwait.Receive(t, "the kept event's forward to the new holder", held)
	forwardEnds := fake.Now().Add(roleForwardBound())
	fake.AwaitArmedAt(t, "the bound of the kept event's forward", forwardEnds)
	if !forwardEnds.After(waitEnds) {
		t.Fatalf("the kept event's forward is bound to %v, no later than the end of the hand-over's wait at %v", forwardEnds, waitEnds)
	}
	fake.Advance(waitEnds.Sub(fake.Now()))
	answer := receivePassed(t, "the event", answered).require(t, "the event", http.StatusServiceUnavailable)
	if answer.refusal.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("the event was answered %s, want the code %s", answer.body, listenerwire.CodeMaybeStored)
	}
	if armed := fake.Armed(); !slices.ContainsFunc(armed, forwardEnds.Equal) {
		t.Fatalf("the bound of the kept event's forward at %v is not armed when the hand-over's wait ends: %v", forwardEnds, armed)
	}
	release()
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.send(t, passOf(t, passDispatch(), item)).requireOwnRepeat(t, "the event again", item.EventID)
	rig.one(t, contracts.LegacyAgentSubject(passHolder))
}

type bucketOfTwoClaims struct {
	natsgo.KeyValue
	claims [2]natsgo.KeyValueEntry
	reads  *atomic.Int64
}

func (kv bucketOfTwoClaims) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return kv.claims[kv.reads.Add(1)%2], nil
}

func TestAKeptEventWhoseHolderIsNotSettledIsAnsweredMaybeStored(t *testing.T) {
	t.Parallel()
	storedClaim := func(t *testing.T, bucket natsgo.KeyValue) natsgo.KeyValueEntry {
		t.Helper()
		keys, err := bucket.Keys()
		if err != nil || len(keys) != 1 {
			t.Fatalf("the claims' bucket holds the keys %v (%v), want the role's alone", keys, err)
		}
		claim, err := bucket.Get(keys[0])
		if err != nil {
			t.Fatalf("read the role's claim: %v", err)
		}
		return claim
	}
	for _, row := range []struct {
		name, holder, line string
		unsettle           func(t *testing.T, rig *passRig, bucket natsgo.KeyValue)
	}{
		{"no read of the claim succeeds", passHolder, "listener kept role drain left the lane to the role's next claim",
			func(t *testing.T, rig *passRig, _ natsgo.KeyValue) { failRoleClaimReads(t, rig.deps.registry) }},
		{"each read of the claim names another holder than the last", passOther, "listener kept role drain left the lane: the role's claim no longer names its holder",
			func(t *testing.T, rig *passRig, bucket natsgo.KeyValue) {
				first := storedClaim(t, bucket)
				rig.released(t, passHolder, passRole)
				rig.claimed(t, passOther, passRole, "INFRA")
				setRegistryRoleKV(t, rig.deps.registry, bucketOfTwoClaims{KeyValue: bucket,
					claims: [2]natsgo.KeyValueEntry{storedClaim(t, bucket), first}, reads: &atomic.Int64{}})
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			delivery := *rig.deps.delivery
			delivery.clock = clocktest.New(time.Now())
			rig.deps.delivery = &delivery
			bucket := registryRoleKV(t, rig.deps.registry)
			claim := rig.claimedBeforeTheKeep(t, func() { row.unsettle(t, rig, bucket) })
			item := passEvent(passRole)
			answered := rig.start(t, passOf(t, passDispatch(), item))
			claim()
			answer := receivePassed(t, "the event", answered).require(t, "the event", http.StatusServiceUnavailable)
			if answer.refusal.Code != listenerwire.CodeMaybeStored {
				t.Fatalf("the event was answered %s, want the code %s", answer.body, listenerwire.CodeMaybeStored)
			}
			if !strings.Contains(rig.harness.logs.String(), row.line) {
				t.Fatalf("the listener did not log %q, so the row proves another end of the hand-over", row.line)
			}
			rig.one(t, bus.KeptRoleSubject(passRole))
			setRegistryRoleKV(t, rig.deps.registry, bucket)
			rig.send(t, passOf(t, passDispatch(), item)).requireOwnRepeat(t, "the event again", item.EventID)
			rig.one(t, contracts.LegacyAgentSubject(row.holder))
		})
	}
}

func TestAPostKeptWithItsAnswerLostReachesTheNextHolderOnce(t *testing.T) {
	t.Parallel()
	for name, again := range map[string]func(request *native.RolePassRequest){
		"sent again under its own id": func(*native.RolePassRequest) {},
		"sent again as a second attempt": func(request *native.RolePassRequest) {
			request.PublicationID = bus.KeptAttemptMsgID(request.PublicationID, passRole, 2)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.loseAKeepsAck(t)
			post := passPost(passRole)
			request := passOf(t, passDispatch(), post)
			if answer := rig.send(t, request).require(t, "the post whose answer is lost", http.StatusServiceUnavailable); answer.refusal.Code != listenerwire.CodeMaybeStored {
				t.Fatalf("the post was answered %s, want one that says it may be stored", answer.body)
			}
			rig.one(t, bus.KeptRoleSubject(passRole))
			rig.claimed(t, passHolder, passRole, "INFRA")
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			rig.one(t, contracts.LegacyAgentSubject(passHolder))
			again(&request)
			rig.send(t, request).require(t, "the post sent again", http.StatusOK)
			if held := rig.one(t, contracts.LegacyAgentSubject(passHolder)); held.PayloadSummary != post.PayloadSummary {
				t.Fatalf("the holder has %q, want the post", held.PayloadSummary)
			}
			rig.one(t, bus.KeptRoleSubject(passRole))
		})
	}
}

func TestAPostHandedOverAgainGoesPastItsWithdrawnForward(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	const a, b, role = "ses_pass_late_a", "ses_pass_late_b", "pass-late"
	const message = "a post whose late forward was withdrawn"
	post := passPost(role)
	post.PayloadSummary = message
	asDispatch := http.NewServeMux()
	asDispatch.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		rig.mux.ServeHTTP(w, r.WithContext(withVerifiedPrincipal(r.Context(), rigDispatchPrincipal)))
	})
	withdrawn := withdrawLateForwardOf(t, rig, asDispatch, routedBody(t, post, map[string]any{"dispatch_post": deliveredPost}), a, b, role, message)
	back := comeBack(t, rig, a, role, message, withdrawn.seq, true)

	answer := rig.send(rig.handOvers(rig.deps, nil), http.MethodPost, publishRoute, string(encodedPass(t, passOf(t, passDispatch(), post))))
	read, err := readPassed(answer.Code, 0, answer.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	read.require(t, "the post handed over again", http.StatusOK).requireOwnRepeat(t, "the post handed over again", withdrawn.eventID)
	heardOnce(t, back, a+", after the hand-over", message, withdrawn.eventID)
}

func declaredMarkedExpiries(t *testing.T) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if slices.Contains(store.Config().Subjects, topology.MarkedExpirySubject) {
			return store
		}
	}
	t.Fatalf("the topology declares no store for %s", topology.MarkedExpirySubject)
	return topology.Store{}
}

func provisionDeclaredMarkedExpiries(t *testing.T, js natsgo.JetStreamContext) topology.Store {
	t.Helper()
	store := declaredMarkedExpiries(t)
	config := store.Config()
	config.Replicas = 1
	if _, err := js.AddStream(&config); err != nil {
		t.Fatalf("provision the declared store %s: %v", store.Name(), err)
	}
	for _, consumer := range store.Consumers {
		if _, err := js.AddConsumer(store.Name(), &consumer.Config); err != nil {
			t.Fatalf("provision the declared consumer %s on %s: %v", consumer.Config.Durable, store.Name(), err)
		}
	}
	return store
}

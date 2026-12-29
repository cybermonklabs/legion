package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentframetest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const hiddenAgent = "ses_hidden_agent"

var hiddenAgentScene = agentframetest.Scene{Issue: "INFRA-1", IssueProject: "INFRA", AgentProject: "PRIV", Person: "member@example.com",
	Limited: "outside@example.com", Agent: agentframetest.Agent{ID: hiddenAgent, Title: "Night watch of the vault"}}

// wholeFrame is every byte of a relayed message that its session reads.
func wholeFrame(frame relayedFrame) []byte {
	whole := []byte(frame.msg.Subject + "\n" + frame.msg.Reply + "\n")
	for name, values := range frame.msg.Header {
		whole = fmt.Appendf(whole, "%s: %s\n", name, strings.Join(values, ","))
	}
	return append(whole, frame.msg.Data...)
}

// followedEvent is event as the outbox publishes it for whoever follows its issue, and its subject. A kind that no topic
// carries has no subject.
func followedEvent(t *testing.T, database *dispatchstore.Store, broker *events.Broker, issue string, event model.Event) (contracts.Envelope, string) {
	t.Helper()
	stored := outboxEvent(t, database, broker, event)
	var payload map[string]any
	if err := json.Unmarshal([]byte(payloadJSON(t, stored.Payload)), &payload); err != nil {
		t.Fatal(err)
	}
	stored.IssueKey, stored.Payload = &issue, payload
	stored.Project, _ = contracts.IssueProject(issue)
	item, subjects, err := outbox.Envelope(stored, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(subjects) == 0 {
		return item, ""
	}
	item.Topic = subjects[len(subjects)-1]
	return item, item.Topic
}

// sentByHiddenAgent is Dispatch's send to receiver of a post that the hidden agent wrote on INFRA-1, with a credential
// that names both projects.
func sentByHiddenAgent(t *testing.T, database *dispatchstore.Store, receiver, kind string) contracts.Envelope {
	t.Helper()
	author, target := hiddenAgentScene.Agent.Actor("PRIV"), "session:"+receiver
	event, delivery := apiEvent("INFRA-1", kind, nil), map[string]any{"attempt": 1, "mode": "btw"}
	event.Actor = author
	var id string
	insert := func(query string, arguments ...any) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), query, append([]any{payloadJSON(t, author)}, arguments...)...).Scan(&id); err != nil {
			t.Fatal(err)
		}
	}
	post := model.IntentPostMessage
	if kind == "comment.created" {
		post = model.IntentPostComment
		insert(`insert into comments(issue_key, author, body) values ('INFRA-1', $1::jsonb, 'Read this') returning id::text`)
		written := comment("INFRA-1", "Read this")
		written.ID, written.Author = id, author
		event.Payload, delivery["comment_id"], delivery["target"] = written, id, target
	} else {
		insert(`insert into messages(issue_key, author, body, target) values ('INFRA-1', $1::jsonb, 'Read this', $2) returning id::text`, target)
		written := message("INFRA-1", "Read this", target)
		written.ID, written.Author = id, author
		event.Payload = written
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state, writer_projects)
		values ($1, $2::uuid, $3, 1, $4, 'direct', 'btw', 'post-' || $2::text, 'queued', array['INFRA', 'PRIV'])
	`, post, id, target, receiver); err != nil {
		t.Fatal(err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(edgeDispatchPayloadTo(t, receiver, event, delivery, id+":btw", ""), &item); err != nil {
		t.Fatal(err)
	}
	return item
}

// ownSessionAlone are the fields in which the listener, while something is private, names a session to that session
// alone. The control of these fields is the run in which everything is public.
var ownSessionAlone = []string{
	"deliveries[]", "mentions[].session_id", "ask_sessions[]", "suppressed_route_session_id", "session_id", "session_id and error", "session_id, title and error",
}

// TestNoDeliveredFrameNamesAHiddenAgent searches the whole bytes, the envelope and its headers included, of each frame
// that the listener relays to a session of a reader outside the agent's project. The control in each case is the
// session of a reader who sees the agent.
func TestNoDeliveredFrameNamesAHiddenAgent(t *testing.T) {
	t.Parallel()
	for _, way := range []struct {
		name, answer string
		listed       bool
	}{
		{"Dispatch alone hides the project", bus.PrivacyAnswerRestricted, false},
		{"the listener holds the project as private too", bus.PrivacyAnswerRestricted, true},
		{"everything is public", bus.PrivacyAnswerOpen, false},
	} {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
			database := seedPostWriters(t, hiddenAgent)
			scene := hiddenAgentScene
			if err := database.Pool.QueryRow(t.Context(), `insert into asks (issue_key, author, question)
				values ('INFRA-1', '{"kind":"user","id":"alice"}', 'Which way?') returning id::text`).Scan(&scene.Question); err != nil {
				t.Fatal(err)
			}
			scene.Seed(t, database)
			// An event of a repository that no project names is for a reader of every project.
			if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public' where key = 'OTHR'`); err != nil {
				t.Fatal(err)
			}
			serveListenerAccess(t, rig.url, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
			useListenerAccess(t, rig, way.answer)
			if way.listed {
				rig.makePrivate(t, "PRIV")
			}
			type receiver struct {
				session string
				reader  agentframetest.Reader
				standIn *sessionStandIn
				frames  map[string][]byte
			}
			var receivers []*receiver
			for _, follows := range []struct {
				reader   agentframetest.Reader
				person   string
				projects []string
			}{
				{agentframetest.Inside, hiddenAgentScene.Person, []string{"INFRA", "PRIV", "OTHR"}},
				{agentframetest.Outside, "outsider@example.com", []string{"INFRA"}},
				{agentframetest.Limited, hiddenAgentScene.Limited, []string{"INFRA"}},
			} {
				to := &receiver{session: "ses_reader_" + string(follows.reader), reader: follows.reader, frames: map[string][]byte{}}
				to.standIn = startSessionStandIn(t, rig.url, to.session, answerDone)
				token := listenerCredentialToken(t, rig, to.session, follows.person, follows.projects...)
				requireStatus(t, rig.subscribe(t, token, to.session, contracts.DispatchIssueSubject("INFRA", "INFRA-1", ">"),
					contracts.DispatchRecordSubject("INFRA", "INFRA-1", ">")), http.StatusOK, "the registration of "+to.session)
				receivers = append(receivers, to)
			}

			broker := events.NewBroker()
			framed := scene.Cases(t)
			eventIDs := make([]string, len(framed))
			for index, event := range framed {
				item, subject := followedEvent(t, database, broker, "INFRA-1", event.Event)
				eventIDs[index] = item.EventID
				if subject != "" {
					publishItem(t, rig, subject, item)
					continue
				}
				for _, to := range receivers {
					own := contracts.LegacyAgentSubject(to.session)
					item.Topic = own
					publishItem(t, rig, own, item)
				}
			}
			sent := map[string]map[string]string{}
			for _, kind := range []string{"message.created", "comment.created"} {
				sent[kind] = map[string]string{}
				for _, to := range receivers {
					item := sentByHiddenAgent(t, database, to.session, kind)
					sent[kind][to.session] = item.EventID
					publishItem(t, rig, item.Topic, item)
				}
			}
			marker, _ := rig.storeEvent(t, infraEvent)
			for _, to := range receivers {
				for {
					frame := testwait.Receive(t, "a frame of "+to.session, to.standIn.frames)
					if frame.item.EventID == marker.EventID {
						break
					}
					to.frames[frame.item.EventID] = wholeFrame(frame)
				}
			}

			for _, to := range receivers {
				sight, public := to.reader, way.answer == bus.PrivacyAnswerOpen
				if public {
					sight = agentframetest.Inside
				}
				for index, event := range framed {
					if !public && sight == agentframetest.Inside && slices.Contains(ownSessionAlone, event.Field) {
						continue
					}
					t.Run(string(to.reader)+"/"+event.Name, func(t *testing.T) { event.Check(t, sight, to.frames[eventIDs[index]]) })
				}
				for kind, name := range map[string]string{"message.created": "a message sent to it", "comment.created": "a mention sent to it"} {
					t.Run(string(to.reader)+"/"+name, func(t *testing.T) {
						frame := to.frames[sent[kind][to.session]]
						want := []string{}
						if sight == agentframetest.Inside {
							want = []string{hiddenAgent, hiddenAgentScene.Agent.Title}
						}
						if named := hiddenAgentScene.Agent.NamedIn(frame); frame == nil || !slices.Equal(named, want) {
							t.Errorf("the frame holds %q of the agent that wrote the post, want %q: %s", named, want, frame)
						}
					})
				}
			}
		})
	}
}

// keptRoleComment has the outbox keep a comment for role, which nobody holds. The comment mentions two roles: the hidden
// agent took one mention, whose send failed, and mentioned the other, whose send arrived. It answers the kept copy.
func keptRoleComment(t *testing.T, rig *privateRig, database *dispatchstore.Store, broker *events.Broker, number int, role, mentioned string) contracts.Envelope {
	t.Helper()
	issue := fmt.Sprintf("INFRA-%d", number)
	if _, err := database.Pool.Exec(t.Context(), `insert into issues(key, project_key, number, title, route, created_by, rank)
		values ($1, 'INFRA', $2, 'Routed to a role nobody holds', $3, '{"kind":"user","id":"alice"}', 'V' || $2::int)`, issue, number, "role:"+role); err != nil {
		t.Fatal(err)
	}
	var comment string
	if err := database.Pool.QueryRow(t.Context(), `insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', 'Is somebody there?') returning id::text`, issue).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	var mentions []model.Mention
	for _, mention := range []struct{ target, session, state string }{
		{"role:night-watch", hiddenAgent, "failed"}, {"role:day-watch", mentioned, "sent"},
	} {
		if _, err := database.Pool.Exec(t.Context(), `insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`,
			comment, mention.target); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, created_at)
			values ($1, $2, 1, 'steer', $3, $4, case $4::text when 'failed' then 'the listener did not answer within the send window' end, now() - interval '2 minutes')
		`, comment, mention.target, mention.session, mention.state); err != nil {
			t.Fatal(err)
		}
		mentions = append(mentions, model.Mention{Target: mention.target, Delivery: "steer", SessionID: new(mention.session)})
	}
	event := outboxEvent(t, database, broker, model.Event{
		IssueKey: &issue, Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: comment, IssueKey: &issue, Body: "Is somebody there?", Mentions: mentions}},
	})
	kept := waitForKeptRoleMessage(t, rig.harness.client, role, fmt.Sprintf("dispatch-%d", event.ID))
	key := func(session, target string) string {
		return contracts.AgentSendDedupeKey(session, model.CommentMentionIdempotencyKey(comment, target, "steer"))
	}
	if own := kept.MentionDedupeKeys[hiddenAgent]; own != key(hiddenAgent, "role:night-watch") || kept.DedupeKey != own ||
		kept.MentionDedupeKeys[mentioned] != key(mentioned, "role:day-watch") {
		t.Fatalf("control: the kept copy is keyed %q with the mentions %v, want the hidden agent's key and the key of each mention", kept.DedupeKey, kept.MentionDedupeKeys)
	}
	return kept
}

func TestAFrameOfAKeptRoleCopyNamesNoOtherMentionedSession(t *testing.T) {
	t.Parallel()
	const mentioned = "ses_mentioned_agent"
	setUp := func(t *testing.T, answer string) (*privateRig, *dispatchstore.Store, *events.Broker) {
		t.Helper()
		rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
		database := seedPostWriters(t, hiddenAgent)
		serveListenerAccess(t, rig.url, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
		useListenerAccess(t, rig, answer)
		broker := events.NewBroker()
		runOutboxThrough(t, rig.harness, database, broker, rig.harness.client, nil)
		return rig, database, broker
	}
	type holder struct {
		standIn *sessionStandIn
		subject string
		frame   relayedFrame
		stored  []byte
	}
	takes := func(t *testing.T, rig *privateRig, role, session, person string, projects ...string) holder {
		t.Helper()
		took := holder{standIn: startSessionStandIn(t, rig.url, session, answerDone), subject: contracts.LegacyAgentSubject(session)}
		token := listenerCredentialToken(t, rig, session, person, projects...)
		requireStatus(t, rig.subscribe(t, token, session), http.StatusOK, "the registration of "+session)
		requireStatus(t, rig.claimAs(t, token, session, role), http.StatusOK, "the claim of "+role+" by "+session)
		cfg := *rig.deps.delivery
		awaitKeptHandoversIdle(t, &cfg, role)
		if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
			t.Fatal(err)
		}
		took.frame = receiveFrames(t, took.standIn, 1)[0]
		stored, err := readStoredAt(testwait.Context(t), rig.harness.client, took.subject, took.frame.seq)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(stored.Data, []byte(`"mention_dedupe_keys":{"`+hiddenAgent)) {
			t.Fatalf("control: the copy that %s was forwarded names no other mentioned session, so its frame shows nothing: %s", session, stored.Data)
		}
		took.stored = stored.Data
		return took
	}

	t.Run("while a project is private", func(t *testing.T) {
		t.Parallel()
		rig, database, broker := setUp(t, bus.PrivacyAnswerRestricted)
		keptRoleComment(t, rig, database, broker, 10, "vacant-for-a-stranger", mentioned)
		stranger := takes(t, rig, "vacant-for-a-stranger", "ses_stranger", "outsider@example.com", "INFRA")
		if whole := wholeFrame(stranger.frame); bytes.Contains(whole, []byte(hiddenAgent)) || stranger.frame.item.MentionDedupeKeys != nil {
			t.Errorf("the frame of a holder whom the comment does not mention names the others: %s", whole)
		}

		// A post that is sent again is another event under its first key, so only the key tells its receiver of the repeat.
		var copies [3]contracts.Envelope
		for index, key := range []string{"a-message:btw", "a-message:btw", "another-message:btw"} {
			copies[index] = sentByHiddenAgent(t, database, "ses_stranger", "message.created")
			copies[index].DedupeKey = contracts.RoleForwardDedupePrefix + contracts.AgentSendDedupeKey(hiddenAgent, key)
			publishItem(t, rig, stranger.subject, copies[index])
		}
		var keys [3]string
		for index, frame := range receiveFrames(t, stranger.standIn, len(copies)) {
			if keys[index] = frame.item.DedupeKey; bytes.Contains(wholeFrame(frame), []byte(hiddenAgent)) {
				t.Errorf("the frame of a post that was sent to the agent first names it: %s", wholeFrame(frame))
			}
		}
		if keys[0] == "" || keys[0] != keys[1] || keys[2] == keys[0] {
			t.Errorf("a post, its repeat and another post are keyed %q, want one key for the first two alone", keys)
		}

		role := "vacant-for-the-mentioned"
		kept := keptRoleComment(t, rig, database, broker, 11, role, mentioned)
		own := takes(t, rig, role, mentioned, "outsider@example.com", "INFRA").frame
		if whole := wholeFrame(own); bytes.Contains(whole, []byte(hiddenAgent)) || own.item.DedupeKey != kept.MentionDedupeKeys[mentioned] {
			t.Errorf("the frame of a holder whom the comment mentions is keyed %q, want its own mention's key %q and no other session: %s",
				own.item.DedupeKey, kept.MentionDedupeKeys[mentioned], whole)
		}
	})

	t.Run("while everything is public", func(t *testing.T) {
		t.Parallel()
		rig, database, broker := setUp(t, bus.PrivacyAnswerOpen)
		keptRoleComment(t, rig, database, broker, 10, "vacant-in-public", mentioned)
		if took := takes(t, rig, "vacant-in-public", "ses_stranger", "outsider@example.com", "INFRA"); !bytes.Equal(took.frame.msg.Data, took.stored) {
			t.Errorf("the public frame = %s, want the stored bytes %s", took.frame.msg.Data, took.stored)
		}
	})
}

func TestTheNoticeOfATooLargeFrameNamesNoHiddenWriter(t *testing.T) {
	t.Parallel()
	const written, projected = `{"type":"issue.updated","actor":{"kind":"session","id":"` + hiddenAgent + `"},"payload":{}}`,
		`{"type":"issue.updated","actor":{"kind":"system","id":"dispatch"},"payload":{}}`
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
	listenerAccessService(t, rig, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		answer := bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true}
		if request.Item != nil && request.Session == privIntruder {
			answer.Payload = projected
		}
		return answer, nil
	})
	item := listenerTestEnvelope(infraEvent, "too-large")
	item.Source, item.SourceSession, item.Payload = "dispatch", hiddenAgent, written
	// Dispatch is asked about the envelope alone, so a member that no envelope has makes a frame that is too large and
	// a question that is not.
	head := strings.TrimSuffix(string(marshalListenerEnvelope(t, item)), "}") + `,"padding":"`
	stored := head + strings.Repeat("p", int(rig.harness.client.Conn.MaxPayload())-64-len(head)-len(`"}`)) + `"}`
	for _, reader := range []struct {
		session, person string
		projects        []string
		sees            bool
	}{
		{privOwner, "alice", []string{"INFRA", "PRIV"}, true},
		{privIntruder, "outside@example.com", []string{"INFRA"}, false},
	} {
		standIn := startSessionStandIn(t, rig.url, reader.session, answerDone)
		token := listenerCredentialToken(t, rig, reader.session, reader.person, reader.projects...)
		requireStatus(t, rig.subscribe(t, token, reader.session, infraEvent), http.StatusOK, "the registration of "+reader.session)
		if _, err := rig.harness.client.JS().Publish(infraEvent, []byte(stored)); err != nil {
			t.Fatal(err)
		}
		frame := receiveFrames(t, standIn, 1)[0]
		notice, about := decodeNotice(t, frame.msg.Data)
		if notice.Source != "envoy" || about.EventID != item.EventID {
			t.Fatalf("%s received %s, want the notice of %s", reader.session, frame.msg.Data, item.EventID)
		}
		if named := bytes.Contains(wholeFrame(frame), []byte(hiddenAgent)); named != reader.sees {
			t.Errorf("the notice to %s names the writer: %t, want %t: %s", reader.session, named, reader.sees, frame.msg.Data)
		}
	}
}

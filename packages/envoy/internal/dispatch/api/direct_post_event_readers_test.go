package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// directPostReader is one caller of the event log and of the live socket: how it reads a path, the
// headers it opens the socket with, and whether main gives it a direct message's events.
type directPostReader struct {
	name   string
	read   func(t *testing.T, path string) *httptest.ResponseRecorder
	socket func(t *testing.T) http.Header
	given  bool
}

// appendMessageEvents appends the events main's message routes append of a person's direct message
// to S, its receipt, S's take of it and S's answer, which quotes it.
func (rig *directPostRig) appendMessageEvents(t *testing.T, message, text, answer, answerText string) {
	t.Helper()
	ctx := context.Background()
	alice, session, target := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: directSession}, "session:"+directSession
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		for _, event := range []model.Event{
			{Type: "message.created", Actor: alice, Payload: model.MessageEventPayload{
				Message: model.Message{ID: message, Author: alice, Body: text, Target: &target},
			}},
			{Type: "message.delivery", Actor: alice, Payload: model.MessageDeliveryEventPayload{
				MessageID: message, Attempt: 1, Delivery: "steer", SessionID: directSession, Target: target, State: model.DeliveryStateSent,
			}},
			{Type: "message.accepted", Actor: session, Payload: model.MessageAcceptedEventPayload{
				MessageID: message, Attempt: 1, SessionID: directSession, AcceptedAs: "user_turn", Target: target,
			}},
			{Type: "message.answered", Actor: session, Payload: model.MessageEventPayload{
				Message: model.Message{ID: answer, Author: session, Body: answerText, Target: &target, InReplyTo: &message,
					ReplyBlock: &model.ReplyBlock{Node: "message/" + message + "#b1", BlockID: "b1", Text: text}},
			}},
		} {
			if _, err := rig.served.deps.Events.Append(ctx, tx, event); err != nil {
				return fmt.Errorf("%s: %w", event.Type, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append main's events of the message %s: %v", message, err)
	}
}

// TestTheEventLogAndTheLiveSocketGiveADirectPostsEventsAsADirectMessages: a direct post, S's take of
// it and S's answer, which quotes it, each append events. GET /api/v1/events/log, GET /api/v2/events
// and the events view of GET /ws/live give those events, their texts whole, to exactly the callers
// that main gives a direct message's events to, with and without a private project. Beside them the
// log holds the four events main appends of such a message, so each caller's reads show both.
//
// Main holds neither surface to the message it names. Each signed-in caller is given every event but
// a step's or a plan's record of a project it does not see, message.* events are redacted for nobody
// (contracts.ProjectableDispatchEvent), and only a restricted member is refused, 403
// RESTRICTED_MEMBER (sightUntilPrivate; testdata/access_cases.tsv, row 7). So the person who cannot
// read the private project, whose read of the post by id is refused there, and the sessions outside
// the conversation are given the events too.
//
// Production changes that fail it: an event log or a live socket that leaves a direct post's events
// out, or that takes the text of the post that an answer quotes out of comment.answered, for a
// caller outside the conversation; and a surface that answers the restricted member.
func TestTheEventLogAndTheLiveSocketGiveADirectPostsEventsAsADirectMessages(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newDirectPostRig(t)
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	socketURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/live?web_build=dev"
	seedMember(t, rig.database, rig.served.deps, accessRestricted, string(model.MemberRestricted), "")

	browser := func(name, login string, given bool) directPostReader {
		return directPostReader{name: name, given: given,
			read: func(t *testing.T, path string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			},
			socket: func(*testing.T) http.Header { return asUser(login) },
		}
	}
	bearer := func(name, token string) directPostReader {
		return directPostReader{name: name, given: true,
			read: func(t *testing.T, path string) *httptest.ResponseRecorder {
				return rig.asSession(t, token, http.MethodGet, path, nil)
			},
			socket: func(t *testing.T) http.Header {
				return presentedHeaders(rig.caller.presenting(t, http.MethodGet, "/ws/live", token, nil))
			},
		}
	}
	const bobsToken = "named-session-of-bob"
	bobs := liveNamedToken(rig.caller.jkt)
	bobs.Session, bobs.Person = "s-of-bob", "bob"
	rig.broker.Says(bobsToken, bobs)
	sToken := rig.sessionToken(directSession, false)
	bob := browser("a person who cannot read the private project", "bob", true)
	readers := []directPostReader{
		browser("the person who wrote the post", "alice", true),
		bob,
		browser("a restricted member", accessRestricted, false),
		bearer("the session of the conversation", sToken),
		bearer("another session of the same person", rig.sessionToken(strangerSession, false)),
		bearer("another person's session", bobsToken),
		{name: "a credential with no session", given: true,
			read: func(t *testing.T, path string) *httptest.ResponseRecorder {
				return bearerRequest(t, rig.handler, http.MethodGet, path, nil)
			},
			socket: func(*testing.T) http.Header { return withBearer("agent-token") },
		},
	}

	for _, when := range []string{"with no private project", "with a private project"} {
		t.Run(when, func(t *testing.T) {
			private := when == "with a private project"
			if private {
				hidden := rig.privateProject(t, "PREV")
				requireDirectRefusal(t, "bob's read of the private project's comment", bob.read(t, "/api/v2/comments/"+hidden), http.StatusNotFound, "COMMENT_NOT_FOUND", "")
				seedExec(t, rig.database, "the filled session pairs", `insert into session_projects_filled default values`)
				seedExec(t, rig.database, "S's act in the private project", `insert into session_projects (session_id, project_key) values ($1, 'PREV')`, directSession)
				if err := access.TieSession(ctx, rig.database.Pool, directSession, brokerTestPerson); err != nil {
					t.Fatalf("tie S to alice: %v", err)
				}
			}
			sockets := map[string]*socketClient{}
			for _, reader := range readers {
				if reader.given {
					sockets[reader.name] = openLiveSocketAt(t, gws.DefaultDialer, socketURL, reader.socket(t)).servedBy(rig.database).read()
					subscribeEvents(t, sockets[reader.name], "events", nil)
					continue
				}
				conn, response, err := dialLive(t, gws.DefaultDialer, socketURL, reader.socket(t))
				if err == nil {
					_ = conn.Close()
				}
				if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
					t.Errorf("%s opened the live socket (%v), want the upgrade refused 403", reader.name, err)
				}
			}
			since := eventHead(t, rig.database)

			const quoted = "whose events are read"
			text, answerText := directText("A direct post "+quoted), directText("S's answer to the direct post")
			post := rig.post(t, "v1", directSession, text)
			if private {
				requireDirectRefusal(t, "bob's read of the post by id", bob.read(t, "/api/v2/comments/"+post), http.StatusNotFound, "COMMENT_NOT_FOUND", text)
			}
			requireTaken(t, "S's take", rig.asSession(t, sToken, http.MethodPut, "/api/v2/comments/"+post+"/deliveries/1/state",
				map[string]any{"state": "accepted", "actor": sessionActorOf(directSession)}), http.StatusOK)
			requireTaken(t, "S's write receipt", rig.asSession(t, sToken, http.MethodPut, "/api/v2/comments/"+post+"/deliveries/1/state",
				map[string]any{"state": "written", "actor": sessionActorOf(directSession)}), http.StatusOK)
			answered := rig.asSession(t, sToken, http.MethodPost, "/api/v2/comments/"+post+"/direct-replies",
				map[string]any{"attempt": 1, "body": answerText, "reply_to_block": "b1", "quote": quoted})
			requireTaken(t, "S's answer", answered, http.StatusCreated)
			message, messageText, messageAnswer, messageAnswerText := rig.baseShapedPost(t)
			rig.appendMessageEvents(t, message, messageText, messageAnswer, messageAnswerText)
			marker := "The last event " + when
			renameIssue(t, rig.handler, rig.issue, marker)
			isMarker := func(event feedEvent) bool { return strings.Contains(string(event.Payload), marker) }

			rows, err := rig.database.Pool.Query(ctx, `
				select id, type from events
				where id > $1 and (payload->>'id' = any($2) or payload->>'comment_id' = any($2) or payload->>'message_id' = any($2))
				order by id`, since, []string{post, postID(t, answered), message, messageAnswer})
			if err != nil {
				t.Fatalf("read the events of both posts: %v", err)
			}
			written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (feedEvent, error) {
				var event feedEvent
				err := row.Scan(&event.ID, &event.Type)
				return event, err
			})
			if err != nil {
				t.Fatalf("read the events of both posts: %v", err)
			}
			holds := map[string][]string{
				"comment.created": {text}, "comment.delivery": nil, "comment.accepted": nil, "comment.written": nil, "comment.answered": {answerText, quoted},
				"message.created": {messageText}, "message.delivery": nil, "message.accepted": nil, "message.answered": {messageAnswerText, messageText},
			}
			for kind := range holds {
				if !slices.ContainsFunc(written, func(event feedEvent) bool { return event.Type == kind }) {
					t.Fatalf("the log holds no %s of the two posts, so the row shows nothing of it: %+v", kind, written)
				}
			}
			requireGiven := func(t *testing.T, surface string, given []feedEvent) {
				t.Helper()
				for _, event := range written {
					at := slices.IndexFunc(given, func(one feedEvent) bool { return one.ID == event.ID })
					if at < 0 {
						t.Errorf("%s leaves out the %s (event %d)", surface, event.Type, event.ID)
						continue
					}
					for _, want := range holds[event.Type] {
						if !strings.Contains(string(given[at].Payload), want) {
							t.Errorf("%s gives the %s without %q: %s", surface, event.Type, want, given[at].Payload)
						}
					}
				}
			}

			for _, reader := range readers {
				t.Run(reader.name, func(t *testing.T) {
					for _, log := range []string{"/api/v1/events/log", "/api/v2/events"} {
						path := fmt.Sprintf("%s?after=%d", log, since)
						if !reader.given {
							requireDirectRefusal(t, "GET "+log, reader.read(t, path), http.StatusForbidden, "RESTRICTED_MEMBER", text)
							continue
						}
						requireGiven(t, "GET "+log, awaitHorizonRead(t, rig.database, path, func() []feedEvent {
							response := reader.read(t, path)
							requireTaken(t, "GET "+path, response, http.StatusOK)
							if log == "/api/v2/events" {
								return decodeBody[logPage[feedEvent]](t, response).Items
							}
							return decodeBody[[]feedEvent](t, response)
						}, func(page []feedEvent) bool { return slices.ContainsFunc(page, isMarker) },
							func(page []feedEvent) string { return fmt.Sprintf("%d events", len(page)) }))
					}
					client, open := sockets[reader.name]
					if !open {
						return
					}
					var fed []feedEvent
					for !slices.ContainsFunc(fed, isMarker) {
						_, event := nextEvent(t, client, "events")
						fed = append(fed, event)
					}
					requireGiven(t, "the live socket", fed)
				})
			}
		})
	}
}

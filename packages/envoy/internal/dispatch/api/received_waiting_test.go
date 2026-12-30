package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	unsealedSender = "0f000000-0000-4000-8000-000000000101"
	closedSender   = "0f000000-0000-4000-8000-000000000102"
	unknownSender  = "0f000000-0000-4000-8000-000000000103"

	handedWords = "The capture names the violet door."
	threadWords = "This thread began before the mention."
	handedReply = "The session has looked at it."

	receivedByAddressAlone = `select exists (select from messages m where m.id = $1 and m.target = 'session:' || $2::text
		and (m.issue_key is null or not $3)
		and (exists (select from message_deliveries d where d.message_id = m.id and d.session_id = $2)
			or exists (select from delivery_intents i where i.post_kind in ('message', 'broadcast')
				and i.post_id = m.id and i.target = m.target and i.addressee = $2)))`
)

type handedCall struct {
	method, path string
	body         map[string]any
	status       int
}

func (call handedCall) bodyOf(session string) map[string]any {
	body := maps.Clone(call.body)
	body["actor"] = model.Actor{Kind: "session", ID: session}
	return body
}

func (call handedCall) send(t *testing.T, rig *privateProjectRig, handler http.Handler, token, session, id string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, rig.caller.presenting(t, call.method, fmt.Sprintf(call.path, id), token, call.bodyOf(session)))
	return response
}

// A handedItem is one item that Dispatch addressed to sharedReceiver. The last of its calls stores the session's answer.
type handedItem struct {
	id     string
	kind   receivedKind
	calls  []handedCall
	settle string
	stored string
	hidden []string
}

func (item handedItem) answer() handedCall { return item.calls[len(item.calls)-1] }

type handedSeed struct {
	message, comment model.Actor
	file, state      string
	pinned           bool
}

func provenActor(session string) model.Actor {
	return model.Actor{Kind: "session", ID: session, Owner: new(brokerTestPerson), Proven: true}
}

func insertedID(t *testing.T, database *store.Store, statement string, args ...any) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), statement+` returning id::text`, args...).Scan(&id); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return id
}

func seedSessionFile(t *testing.T, database *store.Store, session string) string {
	t.Helper()
	return insertedID(t, database, `insert into artifacts (session_id, slug, name, kind, created_by) values ($1, 'capture', 'capture', 'file', $2)`,
		session, mustSessionUseJSON(t, provenActor(session)))
}

func sealSessionUses(t *testing.T, database *store.Store, session string, originUnknown bool) {
	t.Helper()
	seedExec(t, database, "seal "+session, `insert into session_use_sessions (session_id, session_sha256, broker_sealed, ever_registered, origin_unknown)
		values ($1::text, encode(sha256(convert_to($1::text, 'UTF8')), 'hex'), true, true, $2)
		on conflict (session_id) do update set broker_sealed = true, ever_registered = true, origin_unknown = excluded.origin_unknown`, session, originUnknown)
}

func closeSessionUses(t *testing.T, database *store.Store, session string) {
	t.Helper()
	seedExec(t, database, "close "+session, `insert into session_use_closures (session_sha256, session_id, project_keys)
		values (encode(sha256(convert_to($1::text, 'UTF8')), 'hex'), $1::text, '{}')
		on conflict (session_sha256) do update set closed_at = clock_timestamp()`, session)
}

func endSessionUseTakeover(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "end the broker's takeover", `update session_use_state set broker_configured = true, takeover_end = now(),
		takeover_activation = (select turned_on_at::text from row_security_switch)`)
	seedExec(t, database, "finish the census", `update session_use_census set completed_at = now(),
		completed_activation = (select turned_on_at::text from row_security_switch)`)
}

func newHandedRig(t *testing.T) *privateProjectRig {
	t.Helper()
	rig := newReceiverRig(t)
	rig.makePrivate(t)
	endSessionUseTakeover(t, rig.database)
	return rig
}

func seedHandedMessage(t *testing.T, rig *privateProjectRig, version string, seed handedSeed) handedItem {
	t.Helper()
	author, target := mustSessionUseJSON(t, seed.message), "session:"+sharedReceiver
	id := insertedID(t, rig.database, `insert into messages (author, body, target) values ($1, $2, $3)`, author, handedWords, target)
	seedHandedIntent(t, rig, model.IntentPostMessage, model.IntentReasonDirect, id, seed.state)
	seedExec(t, rig.database, "the message's delivery", `insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'aside', case when $2 then $3 else '' end, $4, $5)`, id, seed.pinned, sharedReceiver, seed.state, author)
	calls := receiverCalls(version)
	accept, reply := calls["accept"], calls["reply"]
	return handedItem{
		id: id, kind: receivedKinds[0],
		calls: []handedCall{
			{accept.method, accept.path(version, "%s"), accept.body, http.StatusConflict},
			{reply.method, reply.path(version, "%s"), map[string]any{
				"attempt": 1, "body": handedReply, "in_reply_to_block": "b1", "quote": "violet",
			}, http.StatusCreated},
		},
		settle: `update message_deliveries set state = 'sent', session_id = $2 where message_id = $1`,
		stored: `select r.body from message_deliveries d join messages r on r.id = d.reply_id where d.message_id = $1`,
		hidden: []string{handedWords, id},
	}
}

func seedHandedQuestion(t *testing.T, rig *privateProjectRig, seed handedSeed) handedItem {
	t.Helper()
	id := insertedID(t, rig.database, `insert into definitions (id, person, artifact_id, words, writer, agent_question, side_question_claimed_at)
		values (gen_random_uuid(), $1, $2, array['violet'], $3, $4, case when $5 then null else now() + interval '1 day' end)`,
		brokerTestPerson, seed.file, sharedReceiver, handedWords, seed.state == model.DeliveryStateSent)
	return handedItem{
		id: id, kind: receivedKinds[1],
		calls: []handedCall{
			{http.MethodPost, "/api/v1/messages/%s/reply", map[string]any{"attempt": 1, "body": handedReply}, http.StatusAccepted},
		},
		settle: `update definitions set side_question_claimed_at = null where id = $1 and writer = $2`,
		stored: `select agent_answer from definitions where id = $1`,
		hidden: []string{handedWords},
	}
}

func seedHandedMention(t *testing.T, rig *privateProjectRig, version string, seed handedSeed) handedItem {
	t.Helper()
	author, target := mustSessionUseJSON(t, seed.comment), "session:"+sharedReceiver
	root := insertedID(t, rig.database, `insert into comments (artifact_id, author, body) values ($1, $2, $3)`, seed.file, author, threadWords)
	id := insertedID(t, rig.database, `insert into comments (artifact_id, author, body, reply_to) values ($1, $2, $3, $4)`, seed.file, author, handedWords, root)
	seedHandedIntent(t, rig, model.IntentPostComment, model.IntentReasonMention, id, seed.state)
	seedExec(t, rig.database, "the comment's mention", `insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'aside')`, id, target)
	seedExec(t, rig.database, "the mention's delivery", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ($1, $2, 1, 'aside', case when $3 then $4::text end, $5)`, id, target, seed.pinned, sharedReceiver, seed.state)
	suffix := "/reply"
	if version == "v2" {
		suffix = "/replies"
	}
	return handedItem{
		id: id, kind: receivedKinds[2],
		calls: []handedCall{
			{http.MethodPost, "/api/" + version + "/comments/%s" + suffix, map[string]any{
				"attempt": 1, "body": handedReply, "reply_to_block": "b1",
			}, http.StatusCreated},
		},
		settle: `update comment_deliveries set state = 'sent', session_id = $2 where comment_id = $1`,
		stored: `select r.body from comment_deliveries d join comments r on r.id = d.reply_id where d.comment_id = $1`,
		hidden: []string{handedWords, threadWords, root},
	}
}

func seedHandedIntent(t *testing.T, rig *privateProjectRig, kind, reason, post, state string) {
	t.Helper()
	seedExec(t, rig.database, "the "+kind+"'s intent", `insert into delivery_intents
			(post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, state, writer_projects, next_attempt_at)
		values ($1, $2, 'session:' || $3::text, 1, $3, $4, 'aside', $5, $6, '{}', now() + interval '1 day')`,
		kind, post, sharedReceiver, reason, kind+":"+post, state)
}

func seedHandedItems(t *testing.T, rig *privateProjectRig, version string, seed handedSeed) []handedItem {
	t.Helper()
	items := []handedItem{seedHandedMessage(t, rig, version, seed), seedHandedMention(t, rig, version, seed)}
	if version == "v1" {
		items = append(items, seedHandedQuestion(t, rig, seed))
	}
	return items
}

func handedItemWaitsFor(t *testing.T, database *store.Store, item handedItem) string {
	t.Helper()
	wait, err := store.SessionUseWaitSQL(item.kind.table, "item")
	if err != nil {
		t.Fatal(err)
	}
	var cause string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(`+wait+`, '') from public.`+item.kind.table+` item where item.id = $1`, item.id).Scan(&cause); err != nil {
		t.Fatal(err)
	}
	return cause
}

func requireAnswerStored(t *testing.T, rig *privateProjectRig, what string, item handedItem) {
	t.Helper()
	answered := item.answer().send(t, rig, rig.handler, bobAsShared, sharedReceiver, item.id)
	requireTaken(t, what, answered, item.answer().status)
	requireNoneOf(t, what, answered.Body.String(), item.hidden...)
	var stored *string
	if err := rig.database.Pool.QueryRow(t.Context(), item.stored, item.id).Scan(&stored); err != nil || deref(stored) != handedReply {
		t.Errorf("%s stored %q (%v), want %q", what, deref(stored), err, handedReply)
	}
}

// TestASessionAnswersWhatItWasHandedWithItsOwnCredentialAlone holds the answer to a message, to a definition's side
// question and to a mention on a session's file to the credential that proves the session that Dispatch handed it to.
func TestASessionAnswersWhatItWasHandedWithItsOwnCredentialAlone(t *testing.T) {
	t.Parallel()
	rig := newHandedRig(t)
	sealSessionUses(t, rig.database, unknownSender, true)
	named := mintPersonalToken(t, rig.handler, "bob", "names-the-session-in-its-body", nil, brokerTestProject).Token
	without := map[store.OwnerRule]http.Handler{}
	for _, kind := range receivedKinds {
		without[kind.rule] = handlerWithoutRule(rig.served, kind.rule)
	}
	person := model.Actor{Kind: "user", ID: brokerTestPerson, Proven: true}
	own, unknown := seedSessionFile(t, rig.database, sharedReceiver), seedSessionFile(t, rig.database, unknownSender)
	for _, handed := range []struct {
		name   string
		sealed bool
		seed   handedSeed
	}{
		{"to an unsealed session", false, handedSeed{message: person, comment: provenActor(unknownSender), file: own}},
		{"from a sealed sender of unknown origin", true, handedSeed{message: provenActor(unknownSender), comment: provenActor(unknownSender), file: unknown}},
	} {
		t.Run(handed.name, func(t *testing.T) {
			if handed.sealed {
				sealSessionUses(t, rig.database, sharedReceiver, false)
			}
			handed.seed.state, handed.seed.pinned = model.DeliveryStateSent, true
			for _, version := range []string{"v1", "v2"} {
				for _, item := range seedHandedItems(t, rig, version, handed.seed) {
					what, call := "over "+version+", the answer to a row of "+item.kind.table, item.answer()
					if cause := handedItemWaitsFor(t, rig.database, item); cause == "" {
						t.Errorf("%s: the row waits for nothing, so this shows no answer before a seal", what)
					}
					for who, send := range map[string]func(id string) *httptest.ResponseRecorder{
						"its own session, without the rule": func(id string) *httptest.ResponseRecorder {
							return call.send(t, rig, without[item.kind.rule], bobAsShared, sharedReceiver, id)
						},
						"another session": func(id string) *httptest.ResponseRecorder {
							return call.send(t, rig, rig.handler, bobAsOther, bobsOtherSession, id)
						},
						"a personal token that names the session": func(id string) *httptest.ResponseRecorder {
							return agentRequest(t, rig.handler, call.method, fmt.Sprintf(call.path, id), call.bodyOf(sharedReceiver), named)
						},
					} {
						requireAnsweredAsMissing(t, what+" from "+who, item.id, send)
					}
					requireAnswerStored(t, rig, what, item)
				}
			}
		})
	}
}

// TestAnItemIsAnsweredOnlyOnceItsSessionMayHaveIt answers items whose send is not recorded: an item that waits for a
// decision or was refused answers as an id that nothing has, and one that was judged with yes takes its answer at once.
func TestAnItemIsAnsweredOnlyOnceItsSessionMayHaveIt(t *testing.T) {
	t.Parallel()
	rig := newHandedRig(t)
	sealSessionUses(t, rig.database, closedSender, true)
	sealSessionUses(t, rig.database, unknownSender, true)
	missing := func(t *testing.T, what string, item handedItem, call handedCall) {
		t.Helper()
		requireAnsweredAsMissing(t, what, item.id, func(id string) *httptest.ResponseRecorder {
			return call.send(t, rig, rig.handler, bobAsShared, sharedReceiver, id)
		})
	}
	requireTriedAlone := func(t *testing.T, what string, item handedItem) {
		t.Helper()
		var handed, tried bool
		if err := rig.database.Pool.QueryRow(t.Context(), item.kind.statement, item.id, sharedReceiver, false).Scan(&handed, &tried); err != nil || handed || !tried {
			t.Errorf("%s: handed=%t tried=%t (%v), want an attempt with no recorded yes", what, handed, tried, err)
		}
		if item.kind.table != "messages" {
			return
		}
		var received bool
		if err := rig.database.Pool.QueryRow(t.Context(), receivedByAddressAlone, item.id, sharedReceiver, false).Scan(&received); err != nil || !received {
			t.Errorf("%s: the address alone admits its session: %t (%v), want true", what, received, err)
		}
	}
	for _, sender := range []struct {
		name, session, cause string
		judged               bool
	}{
		{"an item that waits for its sender's uses", unsealedSender, "uses", false},
		{"an item that was refused since a restore closed its sender", closedSender, "origin", false},
		{"an item that was judged with yes", unknownSender, "origin", true},
	} {
		t.Run(sender.name, func(t *testing.T) {
			author := provenActor(sender.session)
			file := seedSessionFile(t, rig.database, sender.session)
			for _, version := range []string{"v1", "v2"} {
				items := seedHandedItems(t, rig, version, handedSeed{
					message: author, comment: author, file: file, state: model.DeliveryStatePending, pinned: sender.judged || version == "v2",
				})
				if sender.session == closedSender {
					closeSessionUses(t, rig.database, closedSender)
				}
				for _, item := range items {
					what := "over " + version + ", a row of " + item.kind.table
					if cause := handedItemWaitsFor(t, rig.database, item); cause != sender.cause {
						t.Errorf("%s waits for %q, want %q", what, cause, sender.cause)
					}
					requireTriedAlone(t, what, item)
					if !sender.judged {
						for _, call := range item.calls {
							missing(t, what+", "+call.method+" "+call.path, item, call)
						}
						seedExec(t, rig.database, "record the yes", item.settle, item.id, sharedReceiver)
					}
					for _, call := range item.calls[:len(item.calls)-1] {
						accepted := call.send(t, rig, rig.handler, bobAsShared, sharedReceiver, item.id)
						if accepted.Code != call.status || responseCode(t, accepted) != "ACCEPT_NOT_WRITTEN_BY_PERSON" {
							t.Errorf("%s: accept = %d %s, want the refusal of a session's own words", what, accepted.Code, accepted.Body)
						}
					}
					requireAnswerStored(t, rig, what, item)
				}
			}
		})
	}
	t.Run("the accept of a person's words that were refused", func(t *testing.T) {
		person := handedSeed{message: model.Actor{Kind: "user", ID: brokerTestPerson, Proven: true}, state: model.DeliveryStatePending, pinned: true}
		items := map[string]handedItem{"v1": seedHandedMessage(t, rig, "v1", person), "v2": seedHandedMessage(t, rig, "v2", person)}
		closeSessionUses(t, rig.database, sharedReceiver)
		for version, item := range items {
			what, accept := "over "+version+", the accept", item.calls[0]
			requireTriedAlone(t, what, item)
			missing(t, what, item, accept)
			seedExec(t, rig.database, "record the yes", item.settle, item.id, sharedReceiver)
			accepted := accept.send(t, rig, rig.handler, bobAsShared, sharedReceiver, item.id)
			requireTaken(t, what+" after the yes", accepted, http.StatusOK)
			if attempt := decodeBody[acceptedAttempt](t, accepted); attempt.AcceptedAt == nil || attempt.SessionID != sharedReceiver || attempt.Body != handedWords {
				t.Errorf("%s after the yes = %+v, want it accepted by %s with the words it was sent", what, attempt, sharedReceiver)
			}
		}
	})
}

// onePass ends a background loop at its first pause.
type onePass struct{ clock.Clock }

func (onePass) Sleep(context.Context, time.Duration) error { return context.Canceled }

func decideWaitingEntries(t *testing.T, database *store.Store) {
	t.Helper()
	database.RunSessionUseWaitingInBackground(t.Context(), slog.Default(), onePass{}, true, func(context.Context) (bool, error) { return true, nil })
}

// TestWhatAPersonSendsToAWaitingSessionIsStored: a file and a message are both taken while a use of the session can be
// missing. The file holds the mark of the session, so its uploader reads it in the answer to the upload and then only
// once the session is judged.
func TestWhatAPersonSendsToAWaitingSessionIsStored(t *testing.T) {
	t.Parallel()
	rig := newHandedRig(t)
	const words = "What the person sends."
	dave := store.Viewer{Person: "dave", Open: true, Sees: []string{brokerTestProject}}
	var files []string
	for _, version := range []string{"v1", "v2"} {
		name := version + "-notes.txt"
		file, answer := uploadToConversation(t, rig, version, sharedReceiver, "dave", name, words)
		var sent artifactUploadResponse
		if err := json.Unmarshal([]byte(answer), &sent); err != nil {
			t.Fatal(err)
		}
		if sent.Artifact.Name != name || sent.Version.Number != 1 || sent.Version.Size == nil || *sent.Version.Size != len(words) {
			t.Errorf("the upload at %s answered %s, want version 1 of %s with %d bytes", version, answer, name, len(words))
		}
		requireFileReads(t, rig, dave, file, false)
		requireTaken(t, "the session reads "+name, rig.send(t, daveAsShared, http.MethodGet, "/api/v1/artifacts/"+file+"/versions/1", nil), http.StatusOK)
		files = append(files, file)
	}
	message := createdID(t, postAgentMessage(t, rig.handler, sharedReceiver, map[string]any{"body": words, "delivery": "aside"}, "dave"))
	if cause := handedItemWaitsFor(t, rig.database, handedItem{id: message, kind: receivedKinds[0]}); cause != "origin" {
		t.Errorf("the message waits for %q, want origin", cause)
	}

	sealSessionUses(t, rig.database, sharedReceiver, false)
	decideWaitingEntries(t, rig.database)
	for _, file := range files {
		requireFileReads(t, rig, dave, file, true)
	}
}

// TestAPostThatWaitsForTheUsesOfItsWriterIsStored: nobody can say yet whether the receiver may have the words of a
// session that can have used any project. That refuses no post.
func TestAPostThatWaitsForTheUsesOfItsWriterIsStored(t *testing.T) {
	t.Parallel()
	rig := newHandedRig(t)
	useSession(t, rig.database, copyReceiver, brokerTestPerson, brokerTestProject)
	seedExec(t, rig.database, "the receiver's project", `update agent_sessions set project_key = $2, placed_by_broker = true where id = $1`,
		copyReceiver, brokerTestProject)
	const token = "a-token-of-the-unsealed-sender"
	answer := personScopedTokenAnswer(rig.caller.jkt)
	answer.Session = unsealedSender
	rig.broker.Says(token, answer)
	posted := rig.send(t, token, http.MethodPost, "/api/v1/agents/"+copyReceiver+"/messages", map[string]any{
		"actor": model.Actor{Kind: "session", ID: unsealedSender}, "body": handedWords, "delivery": "aside",
	})
	requireTaken(t, "a post by a session whose uses are not known", posted, http.StatusCreated)
	message := createdID(t, posted)
	if cause := handedItemWaitsFor(t, rig.database, handedItem{id: message, kind: receivedKinds[0]}); cause != "uses" {
		t.Errorf("the message waits for %q, want uses", cause)
	}
	var project, state string
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(m.project_key, ''), d.state from messages m
		join message_deliveries d on d.message_id = m.id where m.id = $1`, message).Scan(&project, &state); err != nil {
		t.Fatal(err)
	}
	if project != brokerTestProject || state != model.DeliveryStatePending {
		t.Errorf("the message has the project %q and its delivery is %s, want %s and %s", project, state, brokerTestProject, model.DeliveryStatePending)
	}
}

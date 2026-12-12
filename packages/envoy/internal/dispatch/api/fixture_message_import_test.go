package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var fixtureMessagePaths = []string{"/api/v1/messages/_test/import", "/api/v2/_test/messages/import"}

// fixtureMessageBody is a root message of issue as bob's source created it, under fresh source and
// copy ids, its map holding its own entry.
func fixtureMessageBody(issue, body string) fixtureMessageInput {
	source, target := uuid.NewString(), uuid.NewString()
	return fixtureMessageInput{
		Issue: issue,
		Message: fixtureMessageRecord{
			SourceID: source, ID: target, Author: fixtureBob, CreatedAt: importTime(4, 0),
			SourceBody: &body, SourceSHA256: fixtureDigest([]byte(body)),
		},
		IDs: []fixtureImportIdentity{{Kind: "message", Source: source, Target: target}},
	}
}

// fixtureMessageReply is a reply to parent, created at at, under fresh source and copy ids, its map
// holding parent's whole map beside its own entry.
func fixtureMessageReply(parent fixtureMessageInput, body string, at time.Time) fixtureMessageInput {
	reply := fixtureMessageBody(parent.Issue, body)
	reply.Message.InReplyTo = &parent.Message.SourceID
	reply.Message.CreatedAt = at
	reply.IDs = append(reply.IDs, parent.IDs...)
	return reply
}

func requireFixtureMessage(t *testing.T, handler http.Handler, path string, input fixtureMessageInput) fixtureMessageReceipt {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("import the mapped message at %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	return decodeBody[fixtureMessageReceipt](t, response)
}

// fixtureMessageState counts every table a message's write, its delivery, its block index and
// references, the Inbox rows its insert files and a keyed request's recovery can change, beside the
// store's nodes and tuples and the event log (issueCreateRowCounts).
func fixtureMessageState(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	state := issueCreateRowCounts(t, database)
	for _, table := range []string{
		"messages", "message_deliveries", "message_blocks", "message_block_state", "message_block_refs",
		"message_send_request_keys", "refs", "user_threads", "request_keys",
	} {
		var count int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		state[table] = count
	}
	return state
}

// requireFixtureMessageRefusal holds the import of input, a fixtureMessageInput or its JSON as a
// map, to the refusal status and code with every table fixtureMessageState counts unchanged.
func requireFixtureMessageRefusal(t *testing.T, handler http.Handler, database *store.Store, input any, status int, code apicode.Code) {
	t.Helper()
	before := fixtureMessageState(t, database)
	response := dispatchRequest(t, handler, http.MethodPost, fixtureMessagePaths[0], input, "alice")
	requireRefused(t, response, status, code.Name())
	if after := fixtureMessageState(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("refusal changed facts from %v to %v", before, after)
	}
}

// fixtureThread is one conversation as a consumer reads it.
type fixtureThread struct {
	Message model.Message   `json:"message"`
	Replies []model.Message `json:"replies"`
}

// issueMessageThreads is every thread of the issue key, as GET /api/v1/issues/{key}/messages
// answers a consumer.
func issueMessageThreads(t *testing.T, handler http.Handler, key string) []fixtureThread {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/messages", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue's threads: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[[]fixtureThread](t, response)
}

// fixtureMessageRecoveries is how many request keys hold a recovery point naming one of ids, the
// keyed sends the delivery sweep opens a first attempt for once their holder is gone
// (owedKeyedSend).
func fixtureMessageRecoveries(t *testing.T, database *store.Store, ids []string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) from request_keys where recovery ->> 'message_id' = any($1::text[])
	`, ids).Scan(&count); err != nil {
		t.Fatalf("count the recovery points naming %v: %v", ids, err)
	}
	return count
}

// The rejecting triggers observe the first writes of the node and the row, and every later write of
// the row's identity, author, time or body, so a later provenance or body patch cannot pass; the
// node is caused at the sentinel, which no event the import appended could have caused.
// Control: mint an id or read now() in writeFixtureMessage, write the row before planMessageNode's
// node, or cause the node at LatestEvent.
func TestFixtureMessageImportUsesChosenIdentityAuthorAndTimeBeforeItsFirstWrites(t *testing.T) {
	t.Parallel()
	for _, path := range fixtureMessagePaths {
		t.Run(path, func(t *testing.T) {
			handler, database, _ := fixtureImportServer(t)
			issue := createInteractionIssue(t, handler, "COPY", "Mapped messages", "The spec.\n")
			input := fixtureMessageBody(issue.Key, "The original message body.\n\nIts second paragraph.")
			author, err := json.Marshal(input.Message.Author)
			if err != nil {
				t.Fatal(err)
			}
			seedExec(t, database, "the expected initial message", `
				create table test_fixture_message (id text, author jsonb, made_at timestamptz, body text, inserted integer default 0)
			`)
			seedExec(t, database, "the message's expected provenance", `
				insert into test_fixture_message (id, author, made_at, body) values ($1, $2, $3, $4)
			`, input.Message.ID, author, input.Message.CreatedAt, *input.Message.SourceBody)
			seedExec(t, database, "rejecting first-insertion and later-patch triggers", `
				create function test_fixture_message_node() returns trigger language plpgsql as $$
				declare wanted test_fixture_message%rowtype;
				begin
				  select * into strict wanted from test_fixture_message;
				  if new.kind = 'message' then
				    if new.id <> wanted.id or new.made_by <> wanted.author or new.made_at <> wanted.made_at
				       or new.project_key <> 'COPY' or exists(select 1 from messages where id::text = wanted.id) then
				      raise exception 'wrong initial message node provenance or order';
				    end if;
				    update test_fixture_message set inserted = inserted + 1;
				  end if;
				  return new;
				end $$;
				create trigger test_fixture_message_node after insert on graph_nodes
				  for each row execute function test_fixture_message_node();
				create function test_fixture_message_row() returns trigger language plpgsql as $$
				declare wanted test_fixture_message%rowtype;
				begin
				  select * into strict wanted from test_fixture_message;
				  if new.id::text <> wanted.id or new.author <> wanted.author or new.created_at <> wanted.made_at
				     or new.body <> wanted.body or not exists(select 1 from graph_nodes where kind = 'message'
				       and id = wanted.id and made_by = wanted.author and made_at = wanted.made_at) then
				    raise exception 'wrong initial message row identity, body, provenance or node order';
				  end if;
				  return new;
				end $$;
				create trigger zz_fixture_message_row before insert or update of id, author, created_at, body on messages
				  for each row execute function test_fixture_message_row()
			`)
			receipt := requireFixtureMessage(t, handler, path, input)
			if receipt.SourceID != input.Message.SourceID || receipt.ID != input.Message.ID || receipt.Message.ID != input.Message.ID ||
				!slices.Equal(receipt.Created, []string{input.Message.ID}) || len(receipt.AllocatedNotCreated) != 0 ||
				receipt.SourceSHA256 != input.Message.SourceSHA256 || receipt.StoredSHA256 != input.Message.SourceSHA256 {
				t.Errorf("creation receipt = %+v, want the chosen identity and the checked and stored digests", receipt)
			}
			threads := issueMessageThreads(t, handler, issue.Key)
			if len(threads) != 1 {
				t.Fatalf("consumer threads = %+v, want the one imported root", threads)
			}
			message := threads[0].Message
			if message.ID != input.Message.ID || !message.Author.SameAs(input.Message.Author) || !message.CreatedAt.Equal(input.Message.CreatedAt) ||
				message.Body != *input.Message.SourceBody || deref(message.IssueKey) != issue.Key || message.InReplyTo != nil ||
				message.Target != nil || len(message.Deliveries) != 0 || len(threads[0].Replies) != 0 {
				t.Fatalf("consumer message = %+v, want the mapped root with source provenance and no attempt", message)
			}
			issueRef := "dispatch://" + issue.Key
			messageRef := issueRef + "/message/" + message.ID
			bob := []string{"user:bob"}
			requireMessageFacts(t, "the imported message", readNode(t, handler, messageRef), nodeFacts{
				MadeBy: bob, MadeAt: &input.Message.CreatedAt, ChangedBy: bob, ChangedAt: &input.Message.CreatedAt,
				Parent: &model.NodeParent{Kind: "issue", ID: issue.Key, Ref: issueRef},
			})
			requireObjectNode(t, database, graphstore.KindMessage, message.ID, graphstore.SupertagMessage, "COPY", nil, graphstore.NoEvent)
			for _, tuple := range tuplesTheWriteAppended(t, database, graphstore.KindMessage, message.ID) {
				if tuple.SourceEvent != graphstore.NoEvent || (tuple.FromKind == graphstore.KindMessage && !tuple.At.Equal(input.Message.CreatedAt)) {
					t.Errorf("tuple = %+v, want the historical creation time at the sentinel", tuple)
				}
			}
			blocks := dispatchRequest(t, handler, http.MethodGet, "/api/v1/messages/"+message.ID+"/blocks", nil, "alice")
			indexed := decodeBody[model.ItemBlocks](t, blocks)
			if blocks.Code != http.StatusOK || !indexed.Indexed || len(indexed.Blocks) != 2 {
				t.Fatalf("mapped message blocks = %d %s, want its two blocks indexed", blocks.Code, blocks.Body.String())
			}
			requireMessageFacts(t, "a block of the imported message", readNode(t, handler, indexed.Blocks[1].Ref), nodeFacts{
				MadeBy: bob, MadeAt: &input.Message.CreatedAt, ChangedBy: bob, ChangedAt: &input.Message.CreatedAt,
				Parent: &model.NodeParent{Kind: "message", ID: message.ID, Ref: messageRef},
			})
			var inserted int
			if err := database.Pool.QueryRow(t.Context(), `select inserted from test_fixture_message`).Scan(&inserted); err != nil || inserted != 1 {
				t.Fatalf("initial chosen-node insertions = %d (%v), want one", inserted, err)
			}
		})
	}
}

// A root a source sent to a session, a person's reply and a session's reply under it, imported
// through both versions, read back as one conversation: each at its chosen id under the parent the
// map names, the person's reply holding its root's target as an ordinary person's reply stores it
// and the session's none.
// Control: take a reply's target from the request rather than its thread root, give a session's
// reply the root's target too, or store in_reply_to without the map's copy of the parent.
func TestFixtureMessageImportStoresRootsAndRepliesConsumersRead(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Mapped conversations", "A spec.\n")
	root := fixtureMessageBody(issue.Key, "Can you take the copied work?")
	root.Message.Target = new("session:s1")
	requireFixtureMessage(t, handler, fixtureMessagePaths[0], root)
	person := fixtureMessageReply(root, "A person's historical follow-up.", importTime(4, 1))
	person.Message.Author = fixtureAlice
	requireFixtureMessage(t, handler, fixtureMessagePaths[1], person)
	sessionAuthor := model.Actor{Kind: "session", ID: "fixture-source-session"}
	session := fixtureMessageReply(person, "The session's historical answer.", importTime(4, 2))
	session.Message.Author = sessionAuthor
	requireFixtureMessage(t, handler, fixtureMessagePaths[0], session)

	threads := issueMessageThreads(t, handler, issue.Key)
	if len(threads) != 1 || len(threads[0].Replies) != 2 {
		t.Fatalf("consumer threads = %+v, want one root with both replies", threads)
	}
	read, replies := threads[0].Message, threads[0].Replies
	if read.ID != root.Message.ID || deref(read.Target) != "session:s1" || read.InReplyTo != nil ||
		!read.Author.SameAs(fixtureBob) || !read.CreatedAt.Equal(root.Message.CreatedAt) || len(read.Deliveries) != 0 {
		t.Fatalf("consumer root = %+v, want the chosen root keeping its target with no attempt", read)
	}
	if replies[0].ID != person.Message.ID || deref(replies[0].InReplyTo) != root.Message.ID || deref(replies[0].Target) != "session:s1" ||
		!replies[0].Author.SameAs(fixtureAlice) || !replies[0].CreatedAt.Equal(person.Message.CreatedAt) || len(replies[0].Deliveries) != 0 {
		t.Fatalf("consumer person reply = %+v, want the chosen reply under the root, holding its target", replies[0])
	}
	if replies[1].ID != session.Message.ID || deref(replies[1].InReplyTo) != person.Message.ID || replies[1].Target != nil ||
		!replies[1].Author.SameAs(sessionAuthor) || !replies[1].CreatedAt.Equal(session.Message.CreatedAt) || len(replies[1].Deliveries) != 0 {
		t.Fatalf("consumer session reply = %+v, want the chosen reply under the person's, holding no target", replies[1])
	}
	byReply := dispatchRequest(t, handler, http.MethodGet, "/api/v1/messages/"+session.Message.ID, nil, "alice")
	conversation := decodeBody[fixtureThread](t, byReply)
	if byReply.Code != http.StatusOK || conversation.Message.ID != root.Message.ID || len(conversation.Replies) != 2 {
		t.Fatalf("conversation read by its nested reply = %d %s, want the imported root and both replies", byReply.Code, byReply.Body.String())
	}
}

// The copier's ordinary route sends a targeted root and a person's reply under it and opens their
// attempts; the import records what the source sent and sends nothing and owes nothing, a body's
// mention of the session and a keyed request included. The ordinary message after it, to the same
// session through the same listener, is sent and recorded, which is what the counts here see of a
// send.
// Control: queue createStoredMessage's attempt, event or recovery point in writeFixtureMessage, or
// call deliverMessageResuming after its commit.
func TestFixtureMessageImportNeverDeliversAHistoricalMessage(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, database, _ := newTestServer(t, testServerOptions{
		envoyURL: listener.URL, testHooks: true, documentTestHooks: true, settle: time.Hour,
	})
	issue := createInteractionIssue(t, handler, "COPY", "Historical sends", "A spec.\n")
	root := fixtureMessageBody(issue.Key, "[@Planner](dispatch://agent/s1) please take the copied work.")
	root.Message.Target = new("session:s1")
	person := fixtureMessageReply(root, "Any news, [@Planner](dispatch://agent/s1)?", importTime(4, 1))
	person.Message.Author = fixtureAlice
	session := fixtureMessageReply(person, "Done.", importTime(4, 2))
	session.Message.Author = model.Actor{Kind: "session", ID: "s1"}
	ids := []string{root.Message.ID, person.Message.ID, session.Message.ID}

	before := fixtureMessageState(t, database)
	keyed := pressedAs(t, handler, http.MethodPost, fixtureMessagePaths[0], root, "alice", nil, uuid.NewString())
	if keyed.Code != http.StatusCreated {
		t.Fatalf("keyed import of the targeted root: status=%d body=%s", keyed.Code, keyed.Body.String())
	}
	requireFixtureMessage(t, handler, fixtureMessagePaths[1], person)
	requireFixtureMessage(t, handler, fixtureMessagePaths[0], session)
	imported := fixtureMessageState(t, database)
	if imported["messages"] != before["messages"]+3 || imported["events"] != before["events"] ||
		imported["message_deliveries"] != before["message_deliveries"] || imported["request_keys"] != before["request_keys"]+1 {
		t.Fatalf("historical imports moved %v to %v, want three messages, the one key, and no event or attempt", before, imported)
	}
	if recovered := fixtureMessageRecoveries(t, database, ids); recovered != 0 {
		t.Fatalf("%d request keys hold a recovery point naming an imported message, which the delivery sweep would send", recovered)
	}
	if sent := sends(); len(sent) != 0 {
		t.Fatalf("the historical import reached the listener: %v", sent)
	}
	threads := issueMessageThreads(t, handler, issue.Key)
	if len(threads) != 1 || deref(threads[0].Message.Target) != "session:s1" || len(threads[0].Message.Deliveries) != 0 ||
		len(threads[0].Replies) != 2 || deref(threads[0].Replies[0].Target) != "session:s1" || len(threads[0].Replies[0].Deliveries) != 0 {
		t.Fatalf("consumer threads = %+v, want the targets kept as facts with no attempt", threads)
	}

	ordinary := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Over to you.", "target": "session:s1", "delivery": "steer",
	}, "alice")
	sent := fixtureMessageState(t, database)
	if len(ordinary.Deliveries) != 1 || ordinary.Deliveries[0].Attempt != 1 || ordinary.Deliveries[0].State != model.DeliveryStateSent ||
		len(sends()) != 1 || sent["events"] <= imported["events"] || sent["message_deliveries"] != imported["message_deliveries"]+1 {
		t.Fatalf("the ordinary send = %+v with %d sends, moving %v to %v: the counts would not see a delivery", ordinary, len(sends()), imported, sent)
	}
}

// Control: drop DeriveFixtureItemBody's digest comparison, or hold the body to
// validateCreateMessage before it: the empty source would be refused as an empty message, and the
// others would reach their reference derivation and creation, instead of each being refused as
// unverified bytes.
func TestFixtureMessageImportChecksSourceBytesBeforeParsingOrWriting(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Source checks", "A spec.\n")
	mapped := uuid.NewString()
	for _, source := range []string{"A verified ordinary body.", "", "See dispatch://" + issue.Key + "/message/" + mapped + "."} {
		input := fixtureMessageBody(issue.Key, source)
		input.IDs = append(input.IDs, fixtureImportIdentity{Kind: "message", Source: mapped, Target: uuid.NewString()})
		input.Message.SourceSHA256 = strings.Repeat("0", 64)
		before := fixtureMessageState(t, database)
		response := dispatchRequest(t, handler, http.MethodPost, fixtureMessagePaths[0], input, "alice")
		expectRefusal(t, "unverified source "+strconv.Quote(source), response, http.StatusBadRequest, apicode.ArtifactInput.Name(), "SHA-256")
		if after := fixtureMessageState(t, database); !reflect.DeepEqual(after, before) {
			t.Fatalf("an unverified source changed facts from %v to %v", before, after)
		}
	}
	requireFixtureMessageRefusal(t, handler, database, fixtureMessageBody(issue.Key, ""), http.StatusBadRequest, apicode.InvalidMessage)
	requireFixtureMessage(t, handler, fixtureMessagePaths[0], fixtureMessageBody(issue.Key, "A verified ordinary body."))
}

// The document is imported before the messages its text cites, and the first message before the
// message its body cites: each text is derived once from the whole map, and creating the cited
// records later rewrites none of them.
// Control: derive only from ids already created, skip the source digest, or derive a document again
// once its messages are created.
func TestFixtureMessageImportConsumesTheWholeMapWithoutRewritingEarlierDocuments(t *testing.T) {
	t.Parallel()
	handler, _, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	input := fixtureMessageBody(issue.Key, "")
	futureSource, futureTarget, outside := uuid.NewString(), uuid.NewString(), uuid.NewString()
	input.IDs = append(input.IDs, fixtureImportIdentity{Kind: "message", Source: futureSource, Target: futureTarget})
	source := "Answered by dispatch://" + issue.Key + "/message/" + futureSource + "#b-b1\r\n\r\nOutside dispatch://" + issue.Key + "/message/" + outside + "."
	input.Message.SourceBody, input.Message.SourceSHA256 = &source, fixtureDigest([]byte(source))
	markdown := storedSource(t, handler, "# Earlier document\n\nSee dispatch://"+issue.Key+"/message/"+input.Message.SourceID+".\n")
	document := fixtureArtifact(issue.Key, "doc", "earlier.md", "earlier-md", selectedText(3, markdown, importTime(2, 0), fixtureAlice))
	document.IDs = input.IDs
	requireImported(t, handler, document)
	before := documentVersions(t, handler, document.Artifact.ID)

	receipt := requireFixtureMessage(t, handler, fixtureMessagePaths[0], input)
	wantBody := strings.ReplaceAll(strings.ReplaceAll(source, futureSource, futureTarget), "\r\n", "\n")
	if receipt.Message.Body != wantBody || receipt.SourceSHA256 != fixtureDigest([]byte(source)) ||
		receipt.StoredSHA256 != fixtureDigest([]byte(wantBody)) || receipt.StoredSHA256 == receipt.SourceSHA256 ||
		len(receipt.Unresolved) != 1 || receipt.Unresolved[0].Source != outside || len(receipt.Protected) != 0 ||
		!slices.Equal(receipt.AllocatedNotCreated, []string{futureTarget}) {
		t.Fatalf("whole-map receipt = %+v, want the future reference derived, the digests apart and the outside reference kept", receipt)
	}
	future := fixtureMessageBody(issue.Key, "The cited message is created later at its preassigned id.")
	future.Message.SourceID, future.Message.ID, future.IDs = futureSource, futureTarget, input.IDs
	future.Message.CreatedAt = importTime(4, 1)
	requireFixtureMessage(t, handler, fixtureMessagePaths[1], future)

	if after := documentVersions(t, handler, document.Artifact.ID); !reflect.DeepEqual(after, before) {
		t.Fatalf("creating mapped messages rewrote earlier document versions from %+v to %+v", before, after)
	}
	requireVersionMarkdown(t, handler, document.Artifact.ID, 3, strings.ReplaceAll(markdown, input.Message.SourceID, input.Message.ID))
	links := graphEdges(t, handler, url.Values{"to": {"dispatch://" + issue.Key + "/message/" + input.Message.ID}, "kind": {"mentions"}})
	if len(links.Edges) == 0 {
		t.Fatal("the earlier document's reference does not resolve to the message created after it")
	}
	threads := issueMessageThreads(t, handler, issue.Key)
	if len(threads) != 2 || threads[0].Message.ID != input.Message.ID || threads[0].Message.Body != wantBody {
		t.Fatalf("consumer threads = %+v, want the first message's derived body read back as stored", threads)
	}
}

// Control: remove the strict nested decoder or a check of fixtureMessageInput.request. None of
// these refusals leaves a node, a row, a block, a reference, an event or an attempt behind.
func TestFixtureMessageImportRefusesInvalidMetadataAndUnknownMembersAtomically(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Strict message imports", "A spec.\n")
	message := func(b map[string]any) map[string]any { return b["message"].(map[string]any) }
	for _, row := range []struct {
		name   string
		change func(map[string]any)
		code   apicode.Code
	}{
		{"chosen id", func(b map[string]any) { message(b)["id"] = "bad" }, apicode.ArtifactInput},
		{"source author", func(b map[string]any) { message(b)["author"] = map[string]any{"kind": "user", "id": " "} }, apicode.ArtifactInput},
		{"source author kind", func(b map[string]any) { message(b)["author"].(map[string]any)["kind"] = "nobody" }, apicode.ArtifactInput},
		{"source time", func(b map[string]any) { delete(message(b), "created_at") }, apicode.ArtifactInput},
		{"source time past microseconds", func(b map[string]any) { message(b)["created_at"] = "2026-03-04T09:30:00.1234567Z" }, apicode.ArtifactInput},
		{"source body", func(b map[string]any) { delete(message(b), "source_body") }, apicode.ArtifactInput},
		{"source digest", func(b map[string]any) { delete(message(b), "source_sha256") }, apicode.ArtifactInput},
		{"issue", func(b map[string]any) { delete(b, "issue") }, apicode.ArtifactInput},
		{"map missing", func(b map[string]any) { b["ids"] = []any{} }, apicode.ArtifactInput},
		{"map mismatch", func(b map[string]any) { message(b)["id"] = uuid.NewString() }, apicode.ArtifactInput},
		{"map repeated", func(b map[string]any) { b["ids"] = append(b["ids"].([]any), b["ids"].([]any)[0]) }, apicode.ArtifactInput},
		{"map kind", func(b map[string]any) {
			b["ids"] = append(b["ids"].([]any), map[string]any{"kind": "question", "source": uuid.NewString(), "target": uuid.NewString()})
		}, apicode.ArtifactInput},
		{"target", func(b map[string]any) { message(b)["target"] = "agent:s1" }, apicode.ArtifactInput},
		{"reply and target", func(b map[string]any) {
			parent := uuid.NewString()
			b["ids"] = append(b["ids"].([]any), map[string]any{"kind": "message", "source": parent, "target": uuid.NewString()})
			message(b)["in_reply_to"], message(b)["target"] = parent, "session:s1"
		}, apicode.ArtifactInput},
		{"unmapped parent", func(b map[string]any) { message(b)["in_reply_to"] = uuid.NewString() }, apicode.ArtifactInput},
		{"own parent", func(b map[string]any) { message(b)["in_reply_to"] = message(b)["source_id"] }, apicode.ArtifactInput},
		{"top target body", func(b map[string]any) { b["body"] = "Caller target text" }, apicode.InvalidJSON},
		{"nested target body", func(b map[string]any) { message(b)["body"] = "Caller target text" }, apicode.InvalidJSON},
		{"delivery mode", func(b map[string]any) { message(b)["delivery"] = "steer" }, apicode.InvalidJSON},
		{"urgency", func(b map[string]any) { message(b)["urgency"] = "high" }, apicode.InvalidJSON},
		{"quoted block", func(b map[string]any) { message(b)["in_reply_to_block"] = "b1" }, apicode.InvalidJSON},
		{"edit", func(b map[string]any) { message(b)["edited_at"] = "2026-03-05T09:30:00Z" }, apicode.InvalidJSON},
		{"nested actor", func(b map[string]any) { message(b)["author"].(map[string]any)["unexpected"] = true }, apicode.InvalidJSON},
		{"nested map", func(b map[string]any) { b["ids"].([]any)[0].(map[string]any)["unexpected"] = true }, apicode.InvalidJSON},
	} {
		t.Run(row.name, func(t *testing.T) {
			wire, err := json.Marshal(fixtureMessageBody(issue.Key, "Strict source text."))
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(wire, &body); err != nil {
				t.Fatal(err)
			}
			row.change(body)
			requireFixtureMessageRefusal(t, handler, database, body, http.StatusBadRequest, row.code)
		})
	}
}

// Control: skip fixtureMessageWrite.validate, or store a parent without loadMessageReplyParent's
// issue check. The occupied message and the retained node stay as they were, and no source takes
// another's id, another issue's parent or a parent not yet created.
func TestFixtureMessageImportRefusesCollisionsRetainedNodesOwnersAndMissingParents(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Message boundaries", "A spec.\n")
	other := decodeBody[model.Issue](t, created(t, "create the other owner", dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues", map[string]any{"project": "COPY", "title": "The other message owner"}, "alice")))
	root := fixtureMessageBody(issue.Key, "The first mapped root.")
	requireFixtureMessage(t, handler, fixtureMessagePaths[0], root)
	original := issueMessageThreads(t, handler, issue.Key)

	collision := fixtureMessageBody(other.Key, "A different source must not take the copy's id.")
	collision.Message.ID, collision.IDs[0].Target = root.Message.ID, root.Message.ID
	requireFixtureMessageRefusal(t, handler, database, collision, http.StatusBadRequest, apicode.ArtifactInput)
	if threads := issueMessageThreads(t, handler, issue.Key); !reflect.DeepEqual(threads, original) {
		t.Fatalf("the collision changed the occupied message from %+v to %+v", original, threads)
	}
	cross := fixtureMessageReply(root, "A reply on another issue.", importTime(4, 1))
	cross.Issue = other.Key
	requireFixtureMessageRefusal(t, handler, database, cross, http.StatusBadRequest, apicode.MessageInput)
	missing := fixtureMessageBody(issue.Key, "A reply to a message not yet created.")
	missingSource := uuid.NewString()
	missing.Message.InReplyTo = &missingSource
	missing.IDs = append(missing.IDs, fixtureImportIdentity{Kind: "message", Source: missingSource, Target: uuid.NewString()})
	requireFixtureMessageRefusal(t, handler, database, missing, http.StatusBadRequest, apicode.MessageInput)
	unknown := fixtureMessageBody(issue.Key+"0", "No issue holds this message.")
	requireFixtureMessageRefusal(t, handler, database, unknown, http.StatusNotFound, apicode.NotFound)

	retained := fixtureMessageBody(issue.Key, "The source cannot restate a retained node.")
	seedExec(t, database, "a retained message node", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ('message', $1, 'message', 'project', 'gone', '{}', $2, '{"kind":"user","id":"alice"}', 0, 'COPY')
	`, retained.Message.ID, importTime(2, 0))
	node, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, graphstore.KindMessage, retained.Message.ID)
	if err != nil || !found {
		t.Fatalf("read the retained node: found=%t err=%v", found, err)
	}
	requireFixtureMessageRefusal(t, handler, database, retained, http.StatusBadRequest, apicode.ArtifactInput)
	after, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, graphstore.KindMessage, retained.Message.ID)
	if err != nil || !found || !reflect.DeepEqual(after, node) {
		t.Fatalf("the retained node changed: before %+v after %+v (%v)", node, after, err)
	}
	clock := fixtureMessageBody(issue.Key, "The source predates a retained statement.")
	seedExec(t, database, "a retained message statement without a node", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('message', $1, 'state', 'value', 'gone', $2, '{"kind":"user","id":"alice"}', 0, true)
	`, clock.Message.ID, importTime(5, 0))
	requireFixtureMessageRefusal(t, handler, database, clock, http.StatusBadRequest, apicode.ArtifactInput)
	clock.Message.CreatedAt = importTime(6, 0)
	requireFixtureMessage(t, handler, fixtureMessagePaths[0], clock)
}

// Control: remove TestHook, RequireTestHooks or the authentication check. Invalid JSON must not win
// over any of these guards, and a historical author authorizes nobody.
func TestFixtureMessageImportKeepsBothHookGuardsAndAuthenticationBeforeDecoding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                           string
		global, service, authenticated bool
		status                         int
		code                           string
	}{
		{"global off", false, true, true, http.StatusNotFound, ""},
		{"service off", true, false, true, http.StatusNotFound, apicode.TestHooksOff.Name()},
		{"unauthenticated", true, true, false, http.StatusUnauthorized, apicode.NoIdentity.Name()},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{testHooks: row.global, documentTestHooks: row.service, settle: time.Hour})
			before := fixtureMessageState(t, database)
			for _, path := range fixtureMessagePaths {
				request := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{"))
				request.Header.Set("Content-Type", "application/json")
				if row.authenticated {
					request.Header.Set("X-Dispatch-User", "alice")
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if response.Code != row.status || row.code != "" && !strings.Contains(response.Body.String(), row.code) ||
					row.code == "" && strings.Contains(response.Body.String(), apicode.TestHooksOff.Name()) {
					t.Fatalf("guard at %s = %d %s, want %d %s", path, response.Code, response.Body.String(), row.status, row.code)
				}
			}
			if after := fixtureMessageState(t, database); !reflect.DeepEqual(after, before) {
				t.Fatalf("guard refusal changed facts from %v to %v", before, after)
			}
		})
	}
}

// The deferred trigger refuses the commit once the node, the row, the block index, the references
// and the node's tuples have all been written in the import's transaction, inside the real route.
// Control: run any of those writes outside writeFixtureMessage's transaction, or commit before the
// write phase ends.
func TestFixtureMessageImportRollsBackEveryWriteWhenItsCommitFails(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createInteractionIssue(t, handler, "COPY", "Atomic historical messages", "A spec.\n")
	root := fixtureMessageBody(issue.Key, "The root the failed reply answers.")
	requireFixtureMessage(t, handler, fixtureMessagePaths[0], root)
	input := fixtureMessageReply(root, fmt.Sprintf("See dispatch://%s/message/%s.", issue.Key, root.Message.SourceID), importTime(4, 1))
	input.Message.Author = fixtureAlice
	seedExec(t, database, "a commit-time refusal", `
		create function test_fixture_message_commit() returns trigger language plpgsql as $$
		begin
		  raise exception 'the rollback control refuses the commit';
		end $$;
		create constraint trigger test_fixture_message_commit after insert on messages
		  deferrable initially deferred for each row execute function test_fixture_message_commit()
	`)
	before := fixtureMessageState(t, database)
	response := dispatchRequest(t, handler, http.MethodPost, fixtureMessagePaths[0], input, "alice")
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("refused commit = %d %s, want 500", response.Code, response.Body.String())
	}
	if after := fixtureMessageState(t, database); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused commit left facts: before %v after %v", before, after)
	}
	seedExec(t, database, "lift the commit-time refusal", `drop trigger test_fixture_message_commit on messages`)
	requireFixtureMessage(t, handler, fixtureMessagePaths[0], input)
}

// Control: give createStoredMessage a fixture's id, author or clock, or add a source field to
// createMessageInput. Both ordinary versions still mint the id, record the caller at the current
// clock, and open and send a targeted root's attempt 1 through the listener.
func TestFixtureMessageImportLeavesOrdinaryMessagesUnchanged(t *testing.T) {
	t.Parallel()
	listener, sends := partyListener(t)
	defer listener.Close()
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, testHooks: true, documentTestHooks: true, settle: time.Hour})
	issue := createInteractionIssue(t, handler, "COPY", "Ordinary messages stay ordinary", "A spec.\n")
	for index, prefix := range []string{"/api/v1", "/api/v2"} {
		fixture := fixtureMessageBody(issue.Key, "Ordinary input cannot choose fixture provenance.")
		before := time.Now().UTC()
		response := pressedAs(t, handler, http.MethodPost, prefix+"/issues/"+issue.Key+"/messages", map[string]any{
			"body": "Ordinary\r\ntext.", "target": "session:s1", "delivery": "steer",
			"id": fixture.Message.ID, "source_id": fixture.Message.SourceID, "created_at": fixture.Message.CreatedAt,
			"author": fixture.Message.Author, "source_body": *fixture.Message.SourceBody,
		}, "alice", nil, uuid.NewString())
		if response.Code != http.StatusCreated {
			t.Fatalf("ordinary send at %s = %d %s", prefix, response.Code, response.Body.String())
		}
		written := decodeBody[model.Message](t, response)
		if _, err := uuid.Parse(written.ID); err != nil || written.ID == fixture.Message.ID || !written.Author.SameAs(fixtureAlice) ||
			written.CreatedAt.Before(before) || written.Body != "Ordinary\ntext." || deref(written.Target) != "session:s1" {
			t.Fatalf("ordinary message at %s = %+v (%v), want a minted id, the caller, the current clock and its target", prefix, written, err)
		}
		if len(written.Deliveries) != 1 || written.Deliveries[0].Attempt != 1 || written.Deliveries[0].State != model.DeliveryStateSent ||
			len(sends()) != index+1 {
			t.Fatalf("ordinary send at %s = %+v with %d sends, want attempt 1 sent through the listener", prefix, written.Deliveries, len(sends()))
		}
	}
}

// Control: queue the ordinary messageRecovery point, whose replayer answers a message rather than
// this hook's receipt, or write the row again on a repeat.
func TestFixtureMessageImportKeepsItsReceiptOnAKeyedRepeat(t *testing.T) {
	t.Parallel()
	handler, database, _ := fixtureImportServer(t)
	issue := createArtifactIssue(t, handler)
	for _, path := range fixtureMessagePaths {
		input := fixtureMessageBody(issue.Key, "A keyed mapped creation.")
		key := uuid.NewString()
		first := pressedAs(t, handler, http.MethodPost, path, input, "alice", nil, key)
		repeated := pressedAs(t, handler, http.MethodPost, path, input, "alice", nil, key)
		if first.Code != http.StatusCreated || repeated.Code != http.StatusCreated || first.Body.String() != repeated.Body.String() {
			t.Fatalf("keyed receipt at %s: first %d %s, repeat %d %s", path, first.Code, first.Body.String(), repeated.Code, repeated.Body.String())
		}
		receipt := decodeBody[fixtureMessageReceipt](t, repeated)
		if receipt.ID != input.Message.ID || receipt.SourceID != input.Message.SourceID || receipt.Message.Body != *input.Message.SourceBody {
			t.Fatalf("keyed repeat at %s lost its mapped receipt: %+v", path, receipt)
		}
		var rows int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from messages where id = $1::uuid`, input.Message.ID).Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("keyed message rows at %s = %d (%v), want one", path, rows, err)
		}
		if recovered := fixtureMessageRecoveries(t, database, []string{input.Message.ID}); recovered != 0 {
			t.Fatalf("the keyed import at %s keeps %d recovery points naming its message", path, recovered)
		}
	}
}

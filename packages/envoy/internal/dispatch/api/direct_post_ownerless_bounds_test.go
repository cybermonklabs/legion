package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// TestADirectPostNamesNoOwnedItem: a direct post names no item an issue or a document owns. At
// POST /agents/{session_id}/comments, at each version, a reply_to naming an issue's comment, a
// document's comment or a post of another session's direct conversation is refused 400
// INVALID_COMMENT, and a body that carries ask_id, naming an ask of the issue, stores a post whose
// ask_id is null; at POST /comments/{id}/direct-replies an issue's comment and a document's comment
// are refused 400 COMMENT_NOT_DIRECT. Each refusal stores no row. A create that took a reply_to of
// any comment stores the post the issue comment's row names; one that stored the body's ask_id
// fails the ask_id row.
func TestADirectPostNamesNoOwnedItem(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	issueComment := postID(t, rig.answeredComment(t, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": directText("An issue's comment")}))
	document := createProjectDocument(t, rig.handler, "REL", "Owned notes", "# Owned notes\n").ID
	documentComment := postID(t, rig.answeredComment(t, "/api/v1/artifacts/"+document+"/comments", map[string]any{"body": directText("A document's comment")}))
	otherConversation := rig.post(t, "v1", strangerSession, directText("A post of T's direct conversation"))
	ask := createAnswerListAsk(t, rig.handler, rig.issue, "Which store keeps the drafts?").ID
	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct{ what, replyTo string }{
			{"an issue's comment", issueComment},
			{"a document's comment", documentComment},
			{"a post of another session's direct conversation", otherConversation},
		} {
			t.Run(version+" reply_to "+row.what, func(t *testing.T) {
				text := directText("A direct post answering " + row.what)
				before := directPostCount(t, rig)
				response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/"+directSession+"/comments",
					map[string]any{"body": text, "delivery": "steer", "reply_to": row.replyTo}, "alice")
				requireDirectRefusal(t, "a direct post whose reply_to names "+row.what, response, http.StatusBadRequest, "INVALID_COMMENT", text)
				if after := directPostCount(t, rig); after != before {
					t.Errorf("the refused direct post stored rows: %s, then %s", before, after)
				}
			})
		}
		t.Run(version+" ask_id", func(t *testing.T) {
			response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/"+directSession+"/comments",
				map[string]any{"body": directText("A direct post carrying an ask's id"), "delivery": "steer", "ask_id": ask}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("a direct post carrying ask_id: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
			post := postID(t, response)
			awaitIntentsSettled(t, rig.database, post)
			var stored *string
			if err := rig.database.Pool.QueryRow(context.Background(), `select ask_id::text from comments where id = $1`, post).Scan(&stored); err != nil {
				t.Fatalf("read the stored ask_id of %s: %v", post, err)
			}
			if stored != nil {
				t.Errorf("the direct post %s is stored with ask_id %s, the body's ask; want none", post, *stored)
			}
		})
		for _, row := range []struct{ what, id string }{
			{"an issue's comment", issueComment},
			{"a document's comment", documentComment},
		} {
			t.Run(version+" direct-replies to "+row.what, func(t *testing.T) {
				before := directPostCount(t, rig)
				response := bearerRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/comments/"+row.id+"/direct-replies",
					map[string]any{"actor": sessionActorOf(directSession), "attempt": 1, "body": "An answer."})
				requireDirectRefusal(t, "an answer at direct-replies to "+row.what, response, http.StatusBadRequest, "COMMENT_NOT_DIRECT", "")
				if after := directPostCount(t, rig); after != before {
					t.Errorf("the refused answer stored rows: %s, then %s", before, after)
				}
			})
		}
	}
}

// privateProject makes the project key, owned by alice and private, holding an issue with one
// comment, whose id it answers: with it in the deployment every caller that does not see every row
// is held to main's sight gate (access.SeesEveryRow).
func (rig *directPostRig) privateProject(t *testing.T, key string) string {
	t.Helper()
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", key, created.Code, created.Body.String())
	}
	issue := createdIssue(t, "an issue of "+key, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": key, "title": "A private issue", "force": true}, "alice")).Key
	comment := postID(t, rig.answeredComment(t, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": directText("A private issue's comment")}))
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, rig.served.deps.Events, key, "alice", by); err != nil {
		t.Fatalf("give %s to alice: %v", key, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.served.deps.Events, key, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
	return comment
}

// privateConversations makes the project PRSG private, as privateProject does, with S tied to alice
// alone and S having acted in the project, and answers the comment privateProject answers: from then
// on S and alice read S's direct posts, and no other session or person does.
func (rig *directPostRig) privateConversations(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	private := rig.privateProject(t, "PRSG")
	for _, statement := range []string{
		`insert into session_projects_filled default values`,
		`insert into session_projects (session_id, project_key) values ('` + directSession + `', 'PRSG')`,
	} {
		if _, err := rig.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the private project's session rows (%s): %v", statement, err)
		}
	}
	if err := access.TieSession(ctx, rig.database.Pool, directSession, brokerTestPerson); err != nil {
		t.Fatalf("tie S to alice: %v", err)
	}
	return private
}

// sightReader is one caller a read of a direct post is made as.
type sightReader struct {
	name string
	read func(t *testing.T, path string) *httptest.ResponseRecorder
}

// directPostRead is one read of a direct post: its path, the text its 200 holds ("" for a read that
// answers none of the post's words), and the code of the 404 its route answers for a comment it
// does not hold, the gate's answer to a caller it refuses: v1's NOT_FOUND, v2's COMMENT_NOT_FOUND.
type directPostRead struct{ path, holds, notFound string }

// directPostReads are the reads by id of the direct post post, whose text is text (v1 GET
// /comments/{id}, its blocks and its history; v2 GET /comments/{id}, its body, its corrections and
// its followers), the thread read by the id of reply, whose text is replyText, at each version, and
// the read of the post through the id-prefix answer at each version.
func directPostReads(post, text, reply, replyText string) []directPostRead {
	return []directPostRead{
		{"/api/v1/comments/" + post, text, "NOT_FOUND"},
		{"/api/v1/comments/" + post + "/blocks", "", "NOT_FOUND"},
		{"/api/v1/comments/" + post + "/history", "", "NOT_FOUND"},
		{"/api/v2/comments/" + post, text, "COMMENT_NOT_FOUND"},
		{"/api/v2/comments/" + post + "/body", text, "COMMENT_NOT_FOUND"},
		{"/api/v2/comments/" + post + "/corrections", "", "COMMENT_NOT_FOUND"},
		{"/api/v2/comments/" + post + "/followers", "", "COMMENT_NOT_FOUND"},
		{"/api/v1/comments/" + reply, replyText, "NOT_FOUND"},
		{"/api/v2/comments/" + reply, replyText, "COMMENT_NOT_FOUND"},
		{"/api/v1/comments/" + post[:13], text, "NOT_FOUND"},
		{"/api/v2/comments/" + post[:13], text, "COMMENT_NOT_FOUND"},
	}
}

// requireDirectPostReads holds each of reads, made as reader, to want, a 404 to the code its route
// answers (directPostRead.notFound): a refusal holds none of secrets, the words of the
// conversation, and a 200 holds the text its read answers.
func requireDirectPostReads(t *testing.T, reader sightReader, reads []directPostRead, want directAnswer, secrets ...string) {
	t.Helper()
	for _, read := range reads {
		expected := want
		if want.status == http.StatusNotFound {
			expected.code = read.notFound
		}
		response := reader.read(t, read.path)
		if !expected.holds(response) {
			t.Errorf("GET %s as %s: status=%d body=%s, want %d %s", read.path, reader.name, response.Code, response.Body.String(), expected.status, expected.code)
		}
		if response.Code >= 400 {
			for _, secret := range secrets {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("GET %s as %s: the refusal holds the conversation's text: %s", read.path, reader.name, response.Body.String())
				}
			}
		}
		if response.Code == http.StatusOK && read.holds != "" && !strings.Contains(response.Body.String(), read.holds) {
			t.Errorf("GET %s as %s: the read answers 200 without the post's text: %s", read.path, reader.name, response.Body.String())
		}
	}
}

// requireReferenceRead holds the reads by reference of the comment reference names (v1 and v2 GET
// /references, and v2 GET /reference-reads naming the v1 read), made as reader, to 200 where
// resolves is set and to the route's 404 where it is not.
func requireReferenceRead(t *testing.T, reader sightReader, reference string, resolves bool) {
	t.Helper()
	want := http.StatusNotFound
	if resolves {
		want = http.StatusOK
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/references?" + url.Values{"to": {reference}}.Encode()
		if response := reader.read(t, path); response.Code != want {
			t.Errorf("GET %s as %s: status=%d body=%s, want %d", path, reader.name, response.Code, response.Body.String(), want)
		}
	}
	member := "/api/v1/references?" + url.Values{"to": {reference}}.Encode()
	path := "/api/v2/reference-reads?" + url.Values{"read": {member}}.Encode()
	response := reader.read(t, path)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: status=%d body=%s, want 200", path, reader.name, response.Code, response.Body.String())
	}
	var page struct {
		Items []referenceRead `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode the read of several records: %v: %s", err, response.Body.String())
	}
	if len(page.Items) != 1 || page.Items[0].Status != want {
		t.Errorf("GET %s as %s answers the member %+v, want one member of status %d", path, reader.name, page.Items, want)
	}
}

// requireNoReferenceTarget holds GET /reference-targets at each version, made as reader, to name
// each of references gone: the batched read resolves its prefixes through refs.ResolvePrefixes.
func requireNoReferenceTarget(t *testing.T, reader sightReader, references ...string) {
	t.Helper()
	targeted := url.Values{"ref": references}.Encode()
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/reference-targets?" + targeted
		response := reader.read(t, path)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s, want 200", path, reader.name, response.Code, response.Body.String())
		}
		var answer struct {
			Targets []struct {
				Gone bool   `json:"gone"`
				Name string `json:"name"`
			} `json:"targets"`
			Items []struct {
				Gone bool   `json:"gone"`
				Name string `json:"name"`
			} `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode GET %s: %v", path, err)
		}
		targets := answer.Targets
		if version == "v2" {
			targets = answer.Items
		}
		if len(targets) != len(references) {
			t.Fatalf("GET %s as %s answers %d targets, want one for each ref: %+v", path, reader.name, len(targets), targets)
		}
		for _, target := range targets {
			if !target.Gone || strings.TrimSpace(target.Name) != "" {
				t.Errorf("GET %s as %s names the direct post %+v, want it gone", path, reader.name, targets)
			}
		}
	}
}

// frozenMessagePartiesSQL and frozenMessageClause are main's MessagePartiesSQL and MessageClause
// (access/items.go at aaa0a38a), which the merge of main removed: main's sight rule of a message
// (sightMessageStatement), which a direct post's conversation held as a message is read by, and
// which this test holds the rule under test to.
func frozenMessagePartiesSQL(idExpr string) string {
	return `(select message_node.parties from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = ` + idExpr + `)::text[]`
}

func frozenMessageClause(alias, viewerParam string) string {
	return `coalesce((case when ` + alias + `.issue_key is not null then ` + access.IssueProjectClause(alias+`.issue_key`, viewerParam) + `
		else ` + access.PartyClause(frozenMessagePartiesSQL(alias+`.id::text`), viewerParam) + ` end), false)`
}

// baseShapedPost writes, by SQL as a base process writes them, alice's direct message to S and S's
// answer to it, which the bridge makes comments of S's conversation with the same ids, and
// the root's graph node as a base process's block-index tick writes it, naming no project and no
// parties. It answers both ids and both texts.
func (rig *directPostRig) baseShapedPost(t *testing.T) (post, text, reply, replyText string) {
	t.Helper()
	ctx := context.Background()
	text, replyText = directText("A base direct message to S"), directText("S's answer the base wrote")
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', $1, $2) returning id::text`,
		text, "session:"+directSession).Scan(&post); err != nil {
		t.Fatalf("write the base's direct message to S: %v", err)
	}
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target, in_reply_to) values ($1::jsonb, $2, $3, $4) returning id::text`,
		`{"kind":"session","id":"`+directSession+`"}`, replyText, "session:"+directSession, post).Scan(&reply); err != nil {
		t.Fatalf("write S's answer the base wrote: %v", err)
	}
	for _, id := range []string{post, reply} {
		var owner *string
		if err := rig.database.Pool.QueryRow(ctx, `select direct_session_id from comments where id = $1`, id).Scan(&owner); err != nil {
			t.Fatalf("read the comment the bridge made of message %s: %v", id, err)
		}
		if owner == nil || *owner != directSession {
			t.Fatalf("the bridge made message %s as a post owned by %v, want %s", id, owner, directSession)
		}
	}
	node, tuples := graphstore.CommentFacts(nil, post, model.Actor{Kind: "user", ID: "alice"}, time.Now(), graphstore.NoEvent, "", "", "", nil)
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, tuples); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update comments set node_kind = 'comment', node_address = $1::text where id = $1::uuid`, post)
		return err
	}); err != nil {
		t.Fatalf("write the base's node of the post %s: %v", post, err)
	}
	requireBaseShapedNode(t, rig, post)
	return post, text, reply, replyText
}

// requireBaseShapedNode fails t unless the graph node of the comment post names no project and no
// parties, as a base process wrote it and before the comment pass restates it.
func requireBaseShapedNode(t *testing.T, rig *directPostRig, post string) {
	t.Helper()
	var shaped bool
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce(project_key, '') = '' and parties is null from graph_nodes where kind = 'comment' and id = $1`, post).Scan(&shaped); err != nil {
		t.Fatalf("read the node of the post %s: %v", post, err)
	}
	if !shaped {
		t.Fatalf("the node of the post %s names a project or parties, want the base's shape", post)
	}
}

// TestTheSessionRuleReadsADirectPostPastTheSightGate: every read of a direct post to S first
// passes main's sight rule for its conversation held as a message (access.PartyClause over the
// parties its root row gives, access.DirectPostPartiesSQL), then the session rule. A direct post to
// S is read by id (v1 GET /comments/{id}, its blocks and its history; v2 GET /comments/{id}, its
// body, its corrections and its followers; the thread read by its reply's id), through the
// id-prefix answer (GET /comments/{prefix} at each version), and by reference (v1 and v2 GET
// /references, and v2 GET /reference-reads naming the v1 read).
//
// (a) With no private project: S, W (a session that wrote in the conversation), S's successor the
// listener confirms and a person read it by id and through the id-prefix answer, S and the
// successor also as the shared agent token names them, and the person also through a token of theirs
// that holds the person scope, one that proves T among them; T is refused 403 THREAD_FORBIDDEN and a
// credential without the person scope that names no session, a person's own among them, 400
// SESSION_REQUIRED, each refusal holding none of the conversation's text. By reference it resolves
// for the person and those tokens, S, W and the successor, and for neither T nor a credential
// without the person scope that proves no session. Where a prefix S's post shares with another post
// is ambiguous, the answer names the post's first line to the same readers, and not to T, nor to the
// successor while the listener cannot answer, whose 409 then lists the post with its line left out;
// T that names S in its session parameter is 403 ACTOR_SESSION_MISMATCH. A prefix that a post of the
// conversation shares with an ordinary comment of an issue is ambiguous in the same way, and names
// the comment's first line to every reader. No read by the person scope asks the listener.
//
// (b) With a private project, in c-direct-post's fixture: the session pairs are filled, S is tied
// to alice alone, S acted in the private project, which alice owns, and main's message rule admits
// alice and refuses bob for a message between the same parties (the precheck). S and alice's
// person scope read the post by id, through the id-prefix answer and by reference; bob's person
// scope, W, the successor, T, the shared agent token and alice's tokens, which list no private
// project, each get the route's not-found answer, as main's gate gives each of them for the message.
// A prefix that a post of the conversation shares with an ordinary comment of an issue is ambiguous
// to S and alice's person scope, and to each of the others it is the ordinary comment's alone, with
// nothing of the post.
// In the same fixture a direct post to S whose node
// has the base's shape (no project and no parties) is read, before the comment pass restates it,
// by S and alice by id, by its reply's id, through the id-prefix answer and by reference.
//
// In both, GET /reference-targets at each version names the post gone to every reader.
//
// Controls: the gate reading a direct post by access.ItemOwnerClause answers S 404 in (b); the
// person scope passing every direct post answers bob 200 in (b); a session credential passing the
// gate answers W and the successor 200 in (b); a reference rule that drops the confirmed successor
// refuses the successor by reference in (a), and one that knows the person scope on a browser alone
// refuses alice's tokens; a prefix read that drops the credential leaves the line out for them; one
// that passes every direct post by the private project's rule lists the post beside the ordinary
// comment to bob in (b), which a prefix of the post alone does not show, since the gate then refuses
// its whole id; the rule over the parties the node stores refuses S the base-shaped post in (b).
func TestTheSessionRuleReadsADirectPostPastTheSightGate(t *testing.T) {
	t.Parallel()
	rig := newDirectPostRig(t)
	ctx := context.Background()
	const writer = "s-delta"
	text := directText("A direct post past the sight gate")
	post := rig.post(t, "v1", directSession, text)
	rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{successors: []string{writer}})
	replyText := directText("W answers while the listener names it S's successor")
	answered := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies",
		map[string]any{"actor": sessionActorOf(writer), "attempt": 1, "body": replyText})
	if answered.Code != http.StatusCreated {
		t.Fatalf("W's answer in the conversation: status=%d body=%s, want 201", answered.Code, answered.Body.String())
	}
	reply := decodeBody[model.Comment](t, answered).ID
	// W stays in the conversation by its post alone: the listener now names another successor,
	// under the principal the successor's token acts for.
	named := ciphertoken.Caller{Person: brokerTestPerson, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{brokerTestProject}}.Principal()
	rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{successors: []string{successorSession}, principal: named})

	byToken := func(session string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return rig.asSession(t, rig.sessionToken(session, false), http.MethodGet, path, nil)
		}
	}
	bySharedToken := func(session string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			if session != "" {
				path += "?session=" + session
			}
			return bearerRequest(t, rig.handler, http.MethodGet, path, nil)
		}
	}
	byBrowser := func(login string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		}
	}
	byPersonalToken := func(name string, scopes []string) func(t *testing.T, path string) *httptest.ResponseRecorder {
		token := mintPersonalToken(t, rig.handler, "alice", name, scopes).Token
		return func(t *testing.T, path string) *httptest.ResponseRecorder {
			return bearerTokenRequest(t, rig.handler, http.MethodGet, path, token, nil)
		}
	}
	const agentToken = "a-person-scoped-token-that-proves-t"
	agentAnswer := personScopedTokenAnswer(rig.caller.jkt)
	agentAnswer.Session = strangerSession
	rig.broker.Says(agentToken, agentAnswer)
	alice := sightReader{"alice's person scope", byBrowser("alice")}
	bob := sightReader{"bob's person scope", byBrowser("bob")}
	s := sightReader{"S by its own token", byToken(directSession)}
	sShared := sightReader{"S as the shared agent token names it", bySharedToken(directSession)}
	w := sightReader{"W, a session that wrote in the conversation, by its own token", byToken(writer)}
	successor := sightReader{"S's successor the listener confirms by its own token", byToken(successorSession)}
	successorShared := sightReader{"S's successor the listener confirms as the shared agent token names it", bySharedToken(successorSession)}
	outside := sightReader{"T by its own token", byToken(strangerSession)}
	outsideShared := sightReader{"T as the shared agent token names it", bySharedToken(strangerSession)}
	shared := sightReader{"a credential without the person scope that names no session", bySharedToken("")}
	aliceToken := sightReader{"alice's personal token that holds the person scope", byPersonalToken("direct-post-person", nil)}
	aliceAgent := sightReader{"alice's person-scoped token that proves T", func(t *testing.T, path string) *httptest.ResponseRecorder {
		return rig.asSession(t, agentToken, http.MethodGet, path, nil)
	}}
	unscoped := sightReader{"alice's personal token without the person scope", byPersonalToken("direct-post-settings", []string{model.ScopeSettings})}
	// Each reader that names no session in a query parameter, which a reference read takes none of.
	referenceReaders := []sightReader{alice, bob, aliceToken, aliceAgent, unscoped, s, w, successor, outside, shared}

	reads := directPostReads(post, text, reply, replyText)
	reference := "dispatch://" + rig.issue + "/comment/" + post
	targeted := []string{reference, "dispatch://" + rig.issue + "/comment/" + post[:13]}
	ok := directAnswer{http.StatusOK, ""}
	notFound := directAnswer{http.StatusNotFound, ""}

	mixed := reply[:13]
	ordinary, ordinaryText := mixed+"-4000-8000-000000000000", directText("An ordinary comment on the issue")
	seedExec(t, rig.database, "write an ordinary comment whose id starts as W's answer's",
		`insert into comments (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)`,
		ordinary, rig.issue, ordinaryText)
	requireMixedPrefixLists := func(t *testing.T, reader sightReader, named bool) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/comments/" + mixed
			response := reader.read(t, path)
			if response.Code != http.StatusConflict || refusalCode(response.Body.Bytes()) != "ID_AMBIGUOUS" {
				t.Errorf("GET %s as %s: status=%d body=%s, want 409 ID_AMBIGUOUS", path, reader.name, response.Code, response.Body.String())
				continue
			}
			lines := map[string]bool{}
			for _, candidate := range decodeBody[ambiguousIDError](t, response).Candidates {
				lines[candidate.ID] = candidate.FirstLine != ""
			}
			if want := map[string]bool{ordinary: true, reply: named}; !maps.Equal(lines, want) {
				t.Errorf("GET %s as %s lists %v (true with a first line), want %v", path, reader.name, lines, want)
			}
			if !named && strings.Contains(response.Body.String(), replyText) {
				t.Errorf("GET %s as %s: the refusal holds the conversation's text: %s", path, reader.name, response.Body.String())
			}
		}
	}
	requireMixedPrefixIsOrdinary := func(t *testing.T, reader sightReader) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/comments/" + mixed
			response := reader.read(t, path)
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, ordinary) || !strings.Contains(body, ordinaryText) {
				t.Errorf("GET %s as %s: status=%d body=%s, want 200 the ordinary comment %s", path, reader.name, response.Code, body, ordinary)
			}
			if strings.Contains(body, reply) || strings.Contains(body, replyText) {
				t.Errorf("GET %s as %s names the direct post %s: %s", path, reader.name, reply, body)
			}
		}
	}

	t.Run("(a) with no private project", func(t *testing.T) {
		for _, row := range []struct {
			reader sightReader
			want   directAnswer
		}{
			{bob, ok},
			{aliceToken, ok},
			{aliceAgent, ok},
			{unscoped, directAnswer{http.StatusBadRequest, "SESSION_REQUIRED"}},
			{s, ok},
			{sShared, ok},
			{w, ok},
			{successor, ok},
			{successorShared, ok},
			{outside, directAnswer{http.StatusForbidden, "THREAD_FORBIDDEN"}},
			{outsideShared, directAnswer{http.StatusForbidden, "THREAD_FORBIDDEN"}},
			{shared, directAnswer{http.StatusBadRequest, "SESSION_REQUIRED"}},
		} {
			t.Run("by id/"+row.reader.name, func(t *testing.T) {
				requireDirectPostReads(t, row.reader, reads, row.want, text, replyText)
			})
		}
		for _, row := range []struct {
			reader   sightReader
			resolves bool
		}{
			{bob, true}, {aliceToken, true}, {aliceAgent, true}, {s, true}, {w, true}, {successor, true},
			{outside, false}, {shared, false}, {unscoped, false},
		} {
			t.Run("by reference/"+row.reader.name, func(t *testing.T) {
				requireReferenceRead(t, row.reader, reference, row.resolves)
			})
		}
		t.Run("by reference while the listener cannot answer/"+aliceAgent.name, func(t *testing.T) {
			rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{unavailable: true})
			defer rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{successors: []string{successorSession}, principal: named})
			requireReferenceRead(t, aliceAgent, reference, true)
		})
		t.Run("an ambiguous id-prefix answer", func(t *testing.T) {
			// A post of S's conversation whose id shares post's first eight digits.
			digits := "0000"
			if post[9:13] == digits {
				digits = "ffff"
			}
			twin := post[:8] + "-" + digits + "-4000-8000-000000000000"
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into comments (id, direct_session_id, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', $3)`,
				twin, directSession, directText("Another direct post to S")); err != nil {
				t.Fatalf("write the post %s beside %s: %v", twin, post, err)
			}
			// The successor while the listener cannot answer is answered the list as refs reads it,
			// the post's line left out: the answer fails closed.
			for _, row := range []struct {
				reader sightReader
				down   bool
				named  bool
			}{
				{s, false, true}, {w, false, true}, {successor, false, true}, {outside, false, false}, {successor, true, false},
				{aliceToken, false, true}, {aliceAgent, true, true}, {unscoped, false, false},
			} {
				path := "/api/v1/comments/" + post[:8]
				if row.down {
					rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{unavailable: true})
				}
				response := row.reader.read(t, path)
				if row.down {
					rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{successors: []string{successorSession}, principal: named})
				}
				if response.Code != http.StatusConflict || refusalCode(response.Body.Bytes()) != "ID_AMBIGUOUS" {
					t.Fatalf("GET %s as %s: status=%d body=%s, want 409 ID_AMBIGUOUS", path, row.reader.name, response.Code, response.Body.String())
				}
				var answer struct {
					Candidates []refs.Candidate `json:"candidates"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
					t.Fatalf("decode GET %s: %v", path, err)
				}
				listed := false
				for _, candidate := range answer.Candidates {
					if candidate.ID != post {
						continue
					}
					listed = true
					if named := candidate.FirstLine != ""; named != row.named {
						t.Errorf("GET %s as %s lists the post with the first line %q, want it named: %t", path, row.reader.name, candidate.FirstLine, row.named)
					}
				}
				if !listed {
					t.Errorf("GET %s as %s lists %+v, want the post %s among them", path, row.reader.name, answer.Candidates, post)
				}
			}
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/comments/" + post[:8] + "?session=" + directSession
				requireDirectRefusal(t, "GET "+path+" by T's own token", outside.read(t, path), http.StatusForbidden, "ACTOR_SESSION_MISMATCH", text)
			}
		})
		for _, row := range []struct {
			reader sightReader
			down   bool
			named  bool
		}{
			{s, false, true}, {sShared, false, true}, {w, false, true}, {successor, false, true}, {successorShared, false, true},
			{alice, true, true}, {aliceToken, true, true}, {aliceAgent, true, true},
			{outside, false, false}, {outsideShared, false, false}, {unscoped, false, false}, {shared, false, false}, {successor, true, false},
		} {
			name := "a prefix an ordinary comment shares/" + row.reader.name
			if row.down {
				name += ", while the listener cannot answer"
			}
			t.Run(name, func(t *testing.T) {
				if row.down {
					rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{unavailable: true})
					defer rig.listener.nameSuccessors(directSession, readAsBeforeSuccessors{successors: []string{successorSession}, principal: named})
				}
				requireMixedPrefixLists(t, row.reader, row.named)
			})
		}
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/comments/" + mixed + "?session=" + directSession
			requireDirectRefusal(t, "GET "+path+" by T's own token", outside.read(t, path), http.StatusForbidden, "ACTOR_SESSION_MISMATCH", replyText)
		}
		for _, reader := range referenceReaders {
			t.Run("reference-targets/"+reader.name, func(t *testing.T) {
				requireNoReferenceTarget(t, reader, targeted...)
			})
		}
	})

	private := rig.privateConversations(t)
	var root []byte
	if err := rig.database.Pool.QueryRow(ctx, `select author from comments where id = $1`, post).Scan(&root); err != nil {
		t.Fatalf("read the post's author: %v", err)
	}
	var author model.Actor
	if err := json.Unmarshal(root, &author); err != nil {
		t.Fatalf("decode the post's author: %v", err)
	}
	parties := graphstore.ThreadParties(author, new(graphstore.PartySession(directSession)))
	message := uuid.NewString()
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{graphstore.MessageNode(message, "", parties, author, time.Now())}, nil)
	}); err != nil {
		t.Fatalf("write the node of a message between %q: %v", parties, err)
	}
	for _, row := range []struct {
		login  string
		admits bool
	}{
		{"alice", true}, {"bob", false},
	} {
		viewer, err := access.Resolve(ctx, rig.database.Pool, model.BrowserActor(row.login))
		if err != nil {
			t.Fatalf("resolve %s: %v", row.login, err)
		}
		var admits bool
		if err := rig.database.Pool.QueryRow(ctx, `select `+frozenMessageClause("m", "$2")+` from (values ($1::uuid, null::text)) as m (id, issue_key)`,
			message, access.VisibilityArgument(viewer)).Scan(&admits); err != nil {
			t.Fatalf("read main's message rule for %s: %v", row.login, err)
		}
		if admits != row.admits {
			t.Fatalf("precheck: main's message rule admits %s to a message between %q: %t, want %t", row.login, parties, admits, row.admits)
		}
	}
	base, baseText, baseReply, baseReplyText := rig.baseShapedPost(t)
	baseReference := "dispatch://" + rig.issue + "/comment/" + base

	t.Run("(b) with a private project", func(t *testing.T) {
		t.Run("the gate holds the private project's comment", func(t *testing.T) {
			for _, reader := range []sightReader{bob, shared} {
				requireDirectRefusal(t, reader.name+" reading the private project's comment", reader.read(t, "/api/v2/comments/"+private), http.StatusNotFound, "COMMENT_NOT_FOUND", "")
			}
		})
		for _, row := range []struct {
			reader    sightReader
			reads     bool
			reference bool
		}{
			{s, true, true},
			{alice, true, true},
			{bob, false, true},
			{aliceToken, false, true},
			{aliceAgent, false, true},
			{unscoped, false, true},
			{w, false, true},
			{successor, false, true},
			{outside, false, true},
			{shared, false, true},
			{sShared, false, false},
			{successorShared, false, false},
			{outsideShared, false, false},
		} {
			want := notFound
			if row.reads {
				want = ok
			}
			t.Run("by id/"+row.reader.name, func(t *testing.T) {
				requireDirectPostReads(t, row.reader, reads, want, text, replyText)
			})
			t.Run("by a prefix an ordinary comment shares/"+row.reader.name, func(t *testing.T) {
				if row.reads {
					requireMixedPrefixLists(t, row.reader, true)
					return
				}
				requireMixedPrefixIsOrdinary(t, row.reader)
			})
			if row.reference {
				t.Run("by reference/"+row.reader.name, func(t *testing.T) {
					requireReferenceRead(t, row.reader, reference, row.reads)
				})
			}
		}
		for _, reader := range []sightReader{s, alice} {
			t.Run("the base-shaped post/"+reader.name, func(t *testing.T) {
				requireDirectPostReads(t, reader, directPostReads(base, baseText, baseReply, baseReplyText), ok)
				requireReferenceRead(t, reader, baseReference, true)
			})
		}
		requireBaseShapedNode(t, rig, base)
		for _, reader := range referenceReaders {
			t.Run("reference-targets/"+reader.name, func(t *testing.T) {
				requireNoReferenceTarget(t, reader, append(targeted, baseReference, "dispatch://"+rig.issue+"/comment/"+base[:13])...)
			})
		}
	})
}

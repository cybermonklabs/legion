package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type conditionalQuestionMapServer struct {
	handler  http.Handler
	database *store.Store
	served   *server
	sent     *storetest.SentStatements
}

func newConditionalQuestionMapServer(t *testing.T, opts testServerOptions) conditionalQuestionMapServer {
	t.Helper()
	database := opts.store
	if database == nil {
		database = storetest.Open(t)
	}
	sent := &storetest.SentStatements{}
	recorded := storetest.SentStore(t, database, sent)
	traced := &store.Store{Pool: storetest.Traced(t, recorded.Pool, &questionMapTracer{}, nil)}
	opts.store = traced
	if opts.identity == nil {
		opts.identity = headerIdentity(database)
	}
	handler, _, _, served := newRegisteredTestServer(t, opts)
	return conditionalQuestionMapServer{
		handler:  handler,
		database: database,
		served:   served,
		sent:     sent,
	}
}

func (s conditionalQuestionMapServer) poll(t *testing.T, login, kind, id string, ifNoneMatch ...string) (*httptest.ResponseRecorder, []storetest.SentStatement) {
	t.Helper()
	return s.pollPath(t, login, "/api/v1/references/questions?kind="+url.QueryEscape(kind)+"&id="+url.QueryEscape(id), ifNoneMatch...)
}

func (s conditionalQuestionMapServer) pollPath(t *testing.T, login, target string, ifNoneMatch ...string) (*httptest.ResponseRecorder, []storetest.SentStatement) {
	t.Helper()
	before := len(s.sent.Statements())
	rec, read := countedMapRequest(context.Background(), s.handler, login, target, ifNoneMatch...)
	var statements []storetest.SentStatement
	for _, statement := range ranStatements(t, s.sent, before, read) {
		if !transactionControl(statement.SQL) {
			statements = append(statements, statement)
		}
	}
	return rec, statements
}

func (s conditionalQuestionMapServer) pollAsAgent(t *testing.T, kind, id string, ifNoneMatch ...string) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/references/questions?kind=" + url.QueryEscape(kind) + "&id=" + url.QueryEscape(id)
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Authorization", "Bearer agent-token")
	for _, value := range ifNoneMatch {
		req.Header.Add("If-None-Match", value)
	}
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}

func require304(t *testing.T, s conditionalQuestionMapServer, login, kind, id, tag, what string) {
	t.Helper()
	res, statements := s.poll(t, login, kind, id, tag)
	if res.Code != http.StatusNotModified {
		t.Fatalf("%s: status=%d body=%s, want 304", what, res.Code, res.Body.String())
	}
	if res.Body.Len() != 0 {
		t.Errorf("%s: 304 body=%q, want empty", what, res.Body.String())
	}
	if got := res.Header().Get("ETag"); got != tag {
		t.Errorf("%s: 304 ETag=%q, want %q", what, got, tag)
	}
	statements = withoutViewerResolves(t, statements, 1)
	if len(statements) != 1 {
		t.Fatalf("%s: 304 ran %d statements beside access, want one revision read: %+v", what, len(statements), statements)
	}
	requireRevisionOnlySQL(t, s.database, statements[0].SQL, what)
	if kind != "artifact" {
		if got := res.Header().Get("Cache-Control"); got != sourceQuestionsCacheControl {
			t.Errorf("%s: 304 Cache-Control=%q, want %q", what, got, sourceQuestionsCacheControl)
		}
		if !variesOnCookie(res.Header()) {
			t.Errorf("%s: 304 Vary=%q missing Cookie", what, res.Header().Values("Vary"))
		}
	} else {
		if got := res.Header().Get("Cache-Control"); got != "" {
			t.Errorf("%s: artifact 304 Cache-Control=%q, want empty", what, got)
		}
		if variesOnCookie(res.Header()) {
			t.Errorf("%s: artifact 304 Vary=%q should not name Cookie", what, res.Header().Values("Vary"))
		}
	}
}

func requireRevisionOnlySQL(t *testing.T, db *store.Store, sql, what string) {
	t.Helper()
	conn, err := db.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("%s: acquire connection to explain 304 SQL: %v", what, err)
	}
	defer conn.Release()
	results, err := conn.Conn().PgConn().Exec(context.Background(), "explain (generic_plan, format json) "+sql).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("%s: explain 304 SQL: %d results, error %v\n%s", what, len(results), err, sql)
	}
	scans := explaintest.Scans(t, explaintest.OnePlan(t, results[0].Rows[0][0]))
	want := map[string]bool{
		"question_document_revisions": false,
		"question_owner_revisions":    false,
		"question_project_revisions":  false,
	}
	for _, scan := range scans {
		if _, allowed := want[scan.Relation]; !allowed {
			t.Errorf("%s: 304 SQL scanned relation %q, want only question_document_revisions, question_owner_revisions or question_project_revisions: %s",
				what, scan.Relation, strings.Join(strings.Fields(sql), " "))
		} else {
			want[scan.Relation] = true
		}
	}
	for relation, scanned := range want {
		if !scanned {
			t.Errorf("%s: 304 SQL did not read revision relation %q: %s", what, relation, strings.Join(strings.Fields(sql), " "))
		}
	}
}

func requireFreshTag(t *testing.T, s conditionalQuestionMapServer, login, kind, id, what string) (string, questionMapAnswer) {
	t.Helper()
	res, _ := s.poll(t, login, kind, id)
	if res.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s, want 200", what, res.Code, res.Body.String())
	}
	etag := res.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("%s: no ETag, want one", what)
	}
	return etag, decodeBody[questionMapAnswer](t, res)
}

func requireInvalidatedMatchesNoTag(t *testing.T, s conditionalQuestionMapServer, login, kind, id, oldTag, what string, wantStatus int, want questionMapAnswer, before *questionMapAnswer, wantETag bool) string {
	t.Helper()
	if before != nil && before.Document == want.Document && slices.Equal(before.Questions, want.Questions) {
		t.Fatalf("%s: expected map %+v must differ from the retained before-map %+v", what, want, *before)
	}
	withTag, _ := s.poll(t, login, kind, id, oldTag)
	noTag, _ := s.poll(t, login, kind, id)
	for _, read := range []struct {
		name string
		res  *httptest.ResponseRecorder
	}{{"with old tag", withTag}, {"without tag", noTag}} {
		if read.res.Code != wantStatus {
			t.Fatalf("%s %s: status=%d body=%s, want %d", what, read.name, read.res.Code, read.res.Body.String(), wantStatus)
		}
		switch wantStatus {
		case http.StatusOK:
			requireQuestionMap(t, decodeBody[questionMapAnswer](t, read.res), want, what+" "+read.name)
		case http.StatusNotFound:
			if code := responseCode(t, read.res); code != "NOT_FOUND" {
				t.Fatalf("%s %s: code=%q body=%s, want NOT_FOUND", what, read.name, code, read.res.Body.String())
			}
		}
		if tag := read.res.Header().Get("ETag"); (tag != "") != wantETag {
			t.Fatalf("%s %s: ETag=%q, want ETag present=%t", what, read.name, tag, wantETag)
		}
	}
	if withTag.Body.String() != noTag.Body.String() {
		t.Fatalf("%s: with old tag body=%s, without tag body=%s", what, withTag.Body.String(), noTag.Body.String())
	}
	newTag := withTag.Header().Get("ETag")
	if wantETag {
		require304(t, s, login, kind, id, newTag, what+" (re-poll with new tag)")
	}
	return newTag
}

func requireQuestionMap(t *testing.T, got, want questionMapAnswer, what string) {
	t.Helper()
	if got.Document != want.Document || !slices.Equal(got.Questions, want.Questions) {
		t.Fatalf("%s: map=%+v, want %+v", what, got, want)
	}
}

func qmIssueMap(document, issue string, blockAsks ...string) questionMapAnswer {
	answer := questionMapAnswer{Document: document, Questions: []questionMapEntry{}}
	for index := 0; index < len(blockAsks); index += 2 {
		answer.Questions = append(answer.Questions, questionMapEntry{
			BlockID: blockAsks[index], Ask: blockAsks[index+1], Reference: "dispatch://" + issue + "/ask/" + blockAsks[index+1],
		})
	}
	slices.SortFunc(answer.Questions, func(left, right questionMapEntry) int {
		return strings.Compare(left.BlockID, right.BlockID)
	})
	return answer
}

func qmInsertVersion(t *testing.T, db *store.Store, artifactID, markdown string) int {
	t.Helper()
	var num int
	if err := db.Pool.QueryRow(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown)
		values ($1::uuid, (select coalesce(max(number), 0) + 1 from artifact_versions where artifact_id = $1::uuid), $2)
		returning number
	`, artifactID, markdown).Scan(&num); err != nil {
		t.Fatalf("insert version for %s: %v", artifactID, err)
	}
	return num
}

func qmSeedBlockAndCopyTuple(t *testing.T, db *store.Store, artifactID, blockID, blockType, nodeAddr, sourceAskID string, asserted bool) {
	t.Helper()
	seedExec(t, db, "block graph_node "+nodeAddr, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('block', $1, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0)
		on conflict (kind, id) do nothing
	`, nodeAddr)
	seedExec(t, db, "document_blocks "+blockID, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
		values ($1::uuid, $2, $3, $4, 'sha', 'excerpt', 1, now(), 'block', $5)
		on conflict (artifact_id, block_id) do update
		set type = excluded.type, node_kind = excluded.node_kind, node_address = excluded.node_address
	`, artifactID, blockID, artifactID+"/"+blockID, blockType, nodeAddr)
	seedExec(t, db, "copied_from tuple "+nodeAddr, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, $3)
	`, nodeAddr, sourceAskID, asserted)
}

func qmSetNodeVisibility(t *testing.T, db *store.Store, kind, id, vis, madeByJSON string) {
	t.Helper()
	seedExec(t, db, "set node visibility "+kind+"/"+id, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ($1, $2, $1, $3, 'live', now(), $4::jsonb, 0)
		on conflict (kind, id) do update
		set visibility = excluded.visibility, made_by = excluded.made_by
	`, kind, id, vis, madeByJSON)
}

func qmArtifactRefKey(t *testing.T, db *store.Store, artifactID string) string {
	t.Helper()
	var refKey string
	if err := db.Pool.QueryRow(context.Background(), `select ref_key from artifacts where id = $1::uuid`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read ref_key for %s: %v", artifactID, err)
	}
	return refKey
}

func qmCreateIssue(t *testing.T, handler http.Handler, db *store.Store, project, title, spec string) struct {
	Key               string `json:"key"`
	PrimaryArtifactID string `json:"primary_artifact_id"`
} {
	t.Helper()
	projRes := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project + " project",
	}, "alice")
	if projRes.Code != http.StatusCreated && projRes.Code != http.StatusConflict {
		t.Fatalf("create project %s: status=%d body=%s", project, projRes.Code, projRes.Body.String())
	}
	issRes := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "force": true,
	}, "alice")
	if issRes.Code != http.StatusCreated {
		t.Fatalf("create issue in %s: status=%d body=%s", project, issRes.Code, issRes.Body.String())
	}
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, issRes)
	awaitSettled(t, db, issue.PrimaryArtifactID)
	return issue
}

func qmNewDocument(t *testing.T, handler http.Handler, db *store.Store, issueKey, label string) string {
	t.Helper()
	name := fmt.Sprintf("%s-%s.md", label, uuid.NewString()[:8])
	upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]any{
		"content": "# " + label + "\n", "name": name,
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload document %s on %s: status=%d body=%s", name, issueKey, upload.Code, upload.Body.String())
	}
	docID := decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, upload).Artifact.ID
	awaitSettled(t, db, docID)
	return docID
}

func TestAQuestionMapPollAnswers304UntilAnInputChanges(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{buildCommit: "build-v1"})
	db := srv.database
	handler := srv.handler

	issue := qmCreateIssue(t, handler, db, "QMC1", "Conditional map primary", "# Spec\n\n"+questionBlockText("q1", "First question?"))
	specID := issue.PrimaryArtifactID
	awaitIndexedAskBlock(t, handler, specID, "q1", "First question?")
	askQ1 := blockAskID(t, handler, issue.Key, "q1")

	copyDoc := qmNewDocument(t, handler, db, issue.Key, "copy")
	qmInsertVersion(t, db, copyDoc, "# Copy\n\n"+questionBlockText("cq1", "First question?"))
	copyDocRef := qmArtifactRefKey(t, db, copyDoc)
	copyBlockAddr := copyDocRef + "#cq1"
	qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq1", "ask", copyBlockAddr, askQ1, true)

	chain := replyChain(t, db, issue.Key, "", 3)
	askReplyComment := uuid.NewString()
	seedExec(t, db, "comment replying to ask", `
		insert into comments (id, issue_key, author, body, ask_id)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'About #q1', $3::uuid)
	`, askReplyComment, issue.Key, askQ1)
	issueMsg := uuid.NewString()
	seedExec(t, db, "issue message", `
		insert into messages (id, issue_key, author, body)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Message noting #q1')
	`, issueMsg, issue.Key)

	t.Run("all source shapes answer 304 from one revision statement", func(t *testing.T) {
		shapes := []struct{ name, kind, id string }{
			{"artifact", "artifact", specID},
			{"artifact with copy", "artifact", copyDoc},
			{"ask", "ask", askQ1},
			{"comment depth 0", "comment", chain[0]},
			{"comment depth 3", "comment", chain[3]},
			{"comment replying to ask", "comment", askReplyComment},
			{"issue message", "message", issueMsg},
		}
		for _, sh := range shapes {
			tag, _ := requireFreshTag(t, srv, "alice", sh.kind, sh.id, sh.name)
			require304(t, srv, "alice", sh.kind, sh.id, tag, sh.name)
		}
	})

	t.Run("changed inputs invalidate the tag to match a tagless read", func(t *testing.T) {
		wantQ1 := qmIssueMap(specID, issue.Key, "q1", askQ1)
		askQ2 := uuid.NewString()
		seedExec(t, db, "block ask q2", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Second question?', $3::uuid, 'q2')
		`, askQ2, issue.Key, specID)
		seedAskOpenedEvent(t, db, issue.Key, askQ2)
		tag, before := requireFreshTag(t, srv, "alice", "artifact", specID, "before new version")
		requireQuestionMap(t, before, wantQ1, "before new version")
		qmInsertVersion(t, db, specID, "# Spec\n\n"+questionBlockText("q1", "First question?")+"\n"+questionBlockText("q2", "Second question?"))
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "new version of document", http.StatusOK, qmIssueMap(specID, issue.Key, "q1", askQ1, "q2", askQ2), &before, true)

		tag, before = requireFreshTag(t, srv, "alice", "artifact", specID, "before question text version")
		qmInsertVersion(t, db, specID, "# Spec\n\n"+questionBlockText("q1", "Reworded via version?"))
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "question text via new version", http.StatusOK, wantQ1, &before, true)

		tag, _ = requireFreshTag(t, srv, "alice", "artifact", specID, "before PATCH ask question")
		patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askQ1, map[string]any{"question": "Reworded via PATCH?"}, "alice")
		if patched.Code != http.StatusOK {
			t.Fatalf("PATCH ask question: status=%d body=%s", patched.Code, patched.Body.String())
		}
		awaitSettledDocuments(t, db)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "PATCH ask question", http.StatusOK, wantQ1, nil, true)

		tag, _ = requireFreshTag(t, srv, "alice", "artifact", specID, "before answer block ask")
		readAsk := readBlockAsk(t, handler, askQ1)
		ans := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askQ1+"/answer", map[string]any{
			"text": "Option A.", "expected_edited_at": readAsk.EditedAt,
		}, "alice")
		if ans.Code != http.StatusOK {
			t.Fatalf("answer block ask: status=%d body=%s", ans.Code, ans.Body.String())
		}
		awaitSettledDocuments(t, db)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "block ask answered", http.StatusOK, wantQ1, nil, true)

		askQRes := uuid.NewString()
		qmInsertVersion(t, db, specID, "# Spec\n\n"+questionBlockText("q1", "Reworded via PATCH?")+"\n"+questionBlockText("qres", "Resolve me?"))
		seedExec(t, db, "block ask qres", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Resolve me?', $3::uuid, 'qres')
		`, askQRes, issue.Key, specID)
		seedAskOpenedEvent(t, db, issue.Key, askQRes)
		tag, _ = requireFreshTag(t, srv, "alice", "artifact", specID, "before resolve block ask")
		resAsk := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askQRes+"/resolve", map[string]any{
			"kind": "resolved", "reason": "No longer needed.",
		}, "alice")
		if resAsk.Code != http.StatusOK {
			t.Fatalf("resolve block ask: status=%d body=%s", resAsk.Code, resAsk.Body.String())
		}
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "block ask resolved", http.StatusOK, qmIssueMap(specID, issue.Key, "q1", askQ1, "qres", askQRes), nil, true)

		freeAsk := uuid.NewString()
		seedExec(t, db, "free ask", `
			insert into asks (id, issue_key, author, question)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Moved?')
		`, freeAsk, issue.Key)
		seedAskOpenedEvent(t, db, issue.Key, freeAsk)
		qmInsertVersion(t, db, specID, "# Spec\n\n"+questionBlockText("q1", "Reworded via PATCH?")+"\n"+questionBlockText("qmove", "Moved?"))
		tag, before = requireFreshTag(t, srv, "alice", "artifact", specID, "before ask moved into block")
		seedExec(t, db, "move ask into block", `update asks set block_artifact_id = $1::uuid, block_id = 'qmove' where id = $2::uuid`, specID, freeAsk)
		withMoved := qmIssueMap(specID, issue.Key, "q1", askQ1, "qmove", freeAsk)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "ask moved into block", http.StatusOK, withMoved, &before, true)
		seedExec(t, db, "move ask out of block", `update asks set block_artifact_id = null, block_id = null where id = $1::uuid`, freeAsk)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "ask moved out of block", http.StatusOK, wantQ1, &withMoved, true)

		qmInsertVersion(t, db, copyDoc, "# Copy\n\n"+questionBlockText("cq1", "First?")+"\n"+questionBlockText("cq2", "Second?"))
		copyAddr2 := copyDocRef + "#cq2"
		tag, before = requireFreshTag(t, srv, "alice", "artifact", copyDoc, "before copy tuple asserted")
		qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq2", "ask", copyAddr2, askQ1, true)
		withCopies := qmIssueMap(copyDoc, issue.Key, "cq1", askQ1, "cq2", askQ1)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", copyDoc, tag, "copy tuple asserted", http.StatusOK, withCopies, &before, true)
		seedExec(t, db, "retract cq2 tuple", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, false)
		`, copyAddr2, askQ1)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", copyDoc, tag, "copy tuple retracted", http.StatusOK, qmIssueMap(copyDoc, issue.Key, "cq1", askQ1), &withCopies, true)

		renDoc := qmNewDocument(t, handler, db, issue.Key, "ren")
		qmInsertVersion(t, db, renDoc, "# RenCopy\n\n"+questionBlockText("rc1", "Copied ask?"))
		renAddr := qmArtifactRefKey(t, db, renDoc) + "#rc1"
		qmSeedBlockAndCopyTuple(t, db, renDoc, "rc1", "ask", renAddr, askQ1, true)
		tag, _ = requireFreshTag(t, srv, "alice", "artifact", renDoc, "before raw rename copying doc")
		seedExec(t, db, "raw rename copying doc", `update artifacts set slug = 'ren-copy-after' where id = $1::uuid`, renDoc)
		renamedCopy := qmIssueMap(renDoc, issue.Key, "rc1", askQ1)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", renDoc, tag, "copying doc raw renamed", http.StatusOK, renamedCopy, nil, true)
		seedExec(t, db, "retract tuple at stored address after rename", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, false)
		`, renAddr, askQ1)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", renDoc, tag, "tuple retracted at stored address after rename", http.StatusOK, qmIssueMap(renDoc, issue.Key), &renamedCopy, true)

		bidDoc := qmNewDocument(t, handler, db, issue.Key, "bid")
		qmInsertVersion(t, db, bidDoc, "# BidCopy\n\n"+questionBlockText("cb1", "Copied?"))
		bidAddr := qmArtifactRefKey(t, db, bidDoc) + "#cb1"
		qmSeedBlockAndCopyTuple(t, db, bidDoc, "cb1", "ask", bidAddr, askQ1, true)
		tag, before = requireFreshTag(t, srv, "alice", "artifact", bidDoc, "before block_id changed")
		seedExec(t, db, "change copy block_id", `update document_blocks set block_id = 'cb1_renamed' where artifact_id = $1::uuid and block_id = 'cb1'`, bidDoc)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", bidDoc, tag, "copy block_id changed", http.StatusOK, qmIssueMap(bidDoc, issue.Key), &before, true)

		ntDoc := qmNewDocument(t, handler, db, issue.Key, "nonask")
		qmInsertVersion(t, db, ntDoc, "# NonAskType\n\n"+questionBlockText("nt1", "Copied?"))
		ntAddr := qmArtifactRefKey(t, db, ntDoc) + "#nt1"
		qmSeedBlockAndCopyTuple(t, db, ntDoc, "nt1", "paragraph", ntAddr, askQ1, true)
		tag, beforeNT := requireFreshTag(t, srv, "alice", "artifact", ntDoc, "non-ask document_blocks row")
		requireQuestionMap(t, beforeNT, qmIssueMap(ntDoc, issue.Key, "nt1", askQ1), "non-ask document_blocks row")
		seedExec(t, db, "delete non-ask document_blocks row", `delete from document_blocks where artifact_id = $1::uuid and block_id = 'nt1'`, ntDoc)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", ntDoc, tag, "non-ask document_blocks row deleted", http.StatusOK, qmIssueMap(ntDoc, issue.Key), &beforeNT, true)

		srcDoc := qmNewDocument(t, handler, db, issue.Key, "src")
		qmInsertVersion(t, db, srcDoc, "# Src\n\n"+questionBlockText("sq1", "Source ask?"))
		srcAsk := uuid.NewString()
		seedExec(t, db, "source ask", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Source ask?', $3::uuid, 'sq1')
		`, srcAsk, issue.Key, srcDoc)
		seedAskOpenedEvent(t, db, issue.Key, srcAsk)
		dstDoc := qmNewDocument(t, handler, db, issue.Key, "dst")
		qmInsertVersion(t, db, dstDoc, "# Dst\n\n"+questionBlockText("dq1", "Source ask?"))
		qmSeedBlockAndCopyTuple(t, db, dstDoc, "dq1", "ask", qmArtifactRefKey(t, db, dstDoc)+"#dq1", srcAsk, true)
		awaitSettledDocuments(t, db)
		tag, _ = requireFreshTag(t, srv, "alice", "artifact", dstDoc, "before source ask answered")
		srcAskRead := readBlockAsk(t, handler, srcAsk)
		if r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+srcAsk+"/answer", map[string]any{
			"text": "Yes.", "expected_edited_at": srcAskRead.EditedAt,
		}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("answer source ask: status=%d body=%s", r.Code, r.Body.String())
		}
		wantDestination := qmIssueMap(dstDoc, issue.Key, "dq1", srcAsk)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", dstDoc, tag, "copied ask source answered", http.StatusOK, wantDestination, nil, true)
		seedExec(t, db, "raw rename source doc", `update artifacts set slug = 'src-doc-renamed' where id = $1::uuid`, srcDoc)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", dstDoc, tag, "copied ask source document renamed", http.StatusOK, wantDestination, nil, true)

		altDoc := qmNewDocument(t, handler, db, issue.Key, "alt")
		qmInsertVersion(t, db, altDoc, "# Alt\n\n"+questionBlockText("aq1", "Alt?"))
		altChain := replyChain(t, db, issue.Key, altDoc, 1)
		movableReply := uuid.NewString()
		seedExec(t, db, "movable reply", `
			insert into comments (id, issue_key, author, body, reply_to)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Reply', $3::uuid)
		`, movableReply, issue.Key, chain[0])
		tag, before = requireFreshTag(t, srv, "alice", "comment", movableReply, "before reply_to changed")
		seedExec(t, db, "change reply_to", `update comments set reply_to = $1::uuid where id = $2::uuid`, altChain[0], movableReply)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", movableReply, tag, "comment reply_to changed", http.StatusOK, qmIssueMap(altDoc, issue.Key), &before, true)

		tag, _ = requireFreshTag(t, srv, "alice", "artifact", specID, "before project_access insert")
		seedExec(t, db, "insert project_access", `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ('QMC1', 'person', 'bob', '{"kind":"user","id":"alice"}'::jsonb)
		`)
		tag = requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "project_access inserted", http.StatusOK, wantQ1, nil, true)
		seedExec(t, db, "change project visibility", `update projects set visibility = 'private', owner = 'alice' where key = 'QMC1'`)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", specID, tag, "project visibility changed", http.StatusOK, wantQ1, nil, true)
		seedExec(t, db, "restore project visibility", `update projects set visibility = 'public' where key = 'QMC1'`)

		bobChainTag, _ := requireFreshTag(t, srv, "bob", "comment", chain[3], "bob comment depth 3 before middle reserved")
		qmSetNodeVisibility(t, db, graphstore.KindComment, chain[1], graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
		requireInvalidatedMatchesNoTag(t, srv, "bob", "comment", chain[3], bobChainTag, "middle comment reserved for author", http.StatusNotFound, questionMapAnswer{}, nil, false)
		qmSetNodeVisibility(t, db, graphstore.KindComment, chain[1], graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)

		issueSwap := qmCreateIssue(t, handler, db, "QMC1", "Swap primary", "# Spec A")
		otherSpec := qmNewDocument(t, handler, db, issueSwap.Key, "other-spec")
		qmInsertVersion(t, db, otherSpec, "# Spec B\n\n"+questionBlockText("sb1", "Spec B?"))
		swapBlockAsk := uuid.NewString()
		seedExec(t, db, "ask on replacement spec", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Spec B?', $3::uuid, 'sb1')`, swapBlockAsk, issueSwap.Key, otherSpec)
		seedAskOpenedEvent(t, db, issueSwap.Key, swapBlockAsk)
		swapMsg := uuid.NewString()
		seedExec(t, db, "swap msg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, swapMsg, issueSwap.Key)
		swapAsk := uuid.NewString()
		seedExec(t, db, "swap docless ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'No doc?')`, swapAsk, issueSwap.Key)
		seedAskOpenedEvent(t, db, issueSwap.Key, swapAsk)
		swapComment := uuid.NewString()
		seedExec(t, db, "swap docless comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'c')`, swapComment, issueSwap.Key)
		tagMsg, beforeMsg := requireFreshTag(t, srv, "alice", "message", swapMsg, "swap msg before")
		tagAsk, beforeAsk := requireFreshTag(t, srv, "alice", "ask", swapAsk, "swap ask before")
		tagCmt, beforeCmt := requireFreshTag(t, srv, "alice", "comment", swapComment, "swap comment before")
		seedExec(t, db, "unset old primary", `update artifacts set is_primary = false where id = $1::uuid`, issueSwap.PrimaryArtifactID)
		seedExec(t, db, "set new primary", `update artifacts set is_primary = true where id = $1::uuid`, otherSpec)
		wantSwapped := qmIssueMap(otherSpec, issueSwap.Key, "sb1", swapBlockAsk)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "message", swapMsg, tagMsg, "primary spec swapped (message)", http.StatusOK, wantSwapped, &beforeMsg, true)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "ask", swapAsk, tagAsk, "primary spec swapped (doc-less ask)", http.StatusOK, wantSwapped, &beforeAsk, true)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", swapComment, tagCmt, "primary spec swapped (doc-less comment)", http.StatusOK, wantSwapped, &beforeCmt, true)

		issueMoveFrom := qmCreateIssue(t, handler, db, "QMC1", "Move spec from", "# MoveFrom")
		issueMoveTo := qmCreateIssue(t, handler, db, "QMC1", "Move spec to", "# MoveTo")
		moveMsg := uuid.NewString()
		seedExec(t, db, "moveMsg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, moveMsg, issueMoveFrom.Key)
		tagMoveMsg, _ := requireFreshTag(t, srv, "alice", "message", moveMsg, "move primary spec before")
		seedExec(t, db, "unset target primary", `update artifacts set is_primary = false where id = $1::uuid`, issueMoveTo.PrimaryArtifactID)
		seedExec(t, db, "move primary spec to other issue", `update artifacts set slug = 'moved-spec', issue_key = $1 where id = $2::uuid`, issueMoveTo.Key, issueMoveFrom.PrimaryArtifactID)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "message", moveMsg, tagMoveMsg, "primary spec moved to another issue", http.StatusNotFound, questionMapAnswer{}, nil, false)

		issueA := qmCreateIssue(t, handler, db, "QMC1", "Issue A", "# Spec A")
		issueB := qmCreateIssue(t, handler, db, "QMC1", "Issue B", "# Spec B")
		doclessAsk := uuid.NewString()
		seedExec(t, db, "docless ask on A", `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Which issue?')`, doclessAsk, issueA.Key)
		seedAskOpenedEvent(t, db, issueA.Key, doclessAsk)
		tagDocless, beforeDocless := requireFreshTag(t, srv, "alice", "ask", doclessAsk, "docless ask on A")
		requireQuestionMap(t, beforeDocless, qmIssueMap(issueA.PrimaryArtifactID, issueA.Key), "docless ask on A")
		seedExec(t, db, "move docless ask A->B", `update asks set issue_key = $1 where id = $2::uuid`, issueB.Key, doclessAsk)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "ask", doclessAsk, tagDocless, "docless ask moved A->B", http.StatusOK, qmIssueMap(issueB.PrimaryArtifactID, issueB.Key), &beforeDocless, true)

		issueDel := qmCreateIssue(t, handler, db, "QMC1", "Del spec", "# Del")
		delMsg := uuid.NewString()
		seedExec(t, db, "delMsg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, delMsg, issueDel.Key)
		tagDelMsg, _ := requireFreshTag(t, srv, "alice", "message", delMsg, "before spec deleted")
		seedExec(t, db, "delete spec doc_updates", `delete from doc_updates where artifact_id = $1::uuid`, issueDel.PrimaryArtifactID)
		seedExec(t, db, "delete spec doc_snapshots", `delete from doc_snapshots where artifact_id = $1::uuid`, issueDel.PrimaryArtifactID)
		seedExec(t, db, "delete spec blocks", `delete from document_blocks where artifact_id = $1::uuid`, issueDel.PrimaryArtifactID)
		seedExec(t, db, "delete spec versions", `delete from artifact_versions where artifact_id = $1::uuid`, issueDel.PrimaryArtifactID)
		seedExec(t, db, "delete spec artifact", `delete from artifacts where id = $1::uuid`, issueDel.PrimaryArtifactID)
		requireInvalidatedMatchesNoTag(t, srv, "alice", "message", delMsg, tagDelMsg, "spec deleted under message", http.StatusNotFound, questionMapAnswer{}, nil, false)

		visDoc := qmNewDocument(t, handler, db, issue.Key, "vis")
		qmInsertVersion(t, db, visDoc, "# Vis\n\n"+questionBlockText("vq1", "Visible?"))
		visAsk := uuid.NewString()
		seedExec(t, db, "vis ask", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Visible?', $3::uuid, 'vq1')`, visAsk, issue.Key, visDoc)
		seedAskOpenedEvent(t, db, issue.Key, visAsk)
		bobVisTag, beforeVis := requireFreshTag(t, srv, "bob", "artifact", visDoc, "bob before doc reserved")
		qmSetNodeVisibility(t, db, graphstore.KindArtifact, qmArtifactRefKey(t, db, visDoc), graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
		requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", visDoc, bobVisTag, "document reserved for author", http.StatusOK, qmIssueMap(visDoc, issue.Key), &beforeVis, false)

		resDoc := qmNewDocument(t, handler, db, issue.Key, "res")
		qmInsertVersion(t, db, resDoc, "# ResAsk\n\n"+questionBlockText("rq1", "Secret?"))
		resAskID := uuid.NewString()
		seedExec(t, db, "secret ask", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Secret?', $3::uuid, 'rq1')`, resAskID, issue.Key, resDoc)
		seedAskOpenedEvent(t, db, issue.Key, resAskID)
		bobPreResTag, beforeReserved := requireFreshTag(t, srv, "bob", "artifact", resDoc, "bob before ask reserved")
		qmSetNodeVisibility(t, db, graphstore.KindAsk, resAskID, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
		requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", resDoc, bobPreResTag, "bob after ask reserved", http.StatusOK, qmIssueMap(resDoc, issue.Key), &beforeReserved, true)
		aliceTag, authorMap := requireFreshTag(t, srv, "alice", "artifact", resDoc, "alice tag over reserved ask")
		requireQuestionMap(t, authorMap, qmIssueMap(resDoc, issue.Key, "rq1", resAskID), "author's reserved ask")
		require304(t, srv, "alice", "artifact", resDoc, aliceTag, "author reads with own tag")
		requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", resDoc, aliceTag, "other reader presents author's tag", http.StatusOK, qmIssueMap(resDoc, issue.Key), &authorMap, true)
		unprovedRes := srv.pollAsAgent(t, "artifact", resDoc, aliceTag)
		if unprovedRes.Code != http.StatusOK {
			t.Fatalf("unproved caller presenting author's tag: status=%d body=%s, want 200", unprovedRes.Code, unprovedRes.Body.String())
		}

		tagBuild1, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "build-v1 tag")
		srvBuild2 := newConditionalQuestionMapServer(t, testServerOptions{store: db, buildCommit: "build-v2"})
		resBuild2, _ := srvBuild2.poll(t, "alice", "artifact", specID, tagBuild1)
		if resBuild2.Code != http.StatusOK {
			t.Fatalf("build-v1 tag on build-v2 server: status=%d body=%s, want 200", resBuild2.Code, resBuild2.Body.String())
		}

		for _, tc := range []struct {
			name, rawJSON string
		}{
			{"anchor not-a-uuid", `"not-a-uuid"`},
			{"anchor json number 5", `5`},
		} {
			anchorDoc := qmNewDocument(t, handler, db, issue.Key, "anchor")
			qmInsertVersion(t, db, anchorDoc, "# WeirdAnchor\n\n"+questionBlockText("wa1", "Weird?"))
			waAsk := uuid.NewString()
			seedExec(t, db, "block ask "+tc.name, `
				insert into asks (id, issue_key, author, question, block_artifact_id, block_id, anchor)
				values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Weird?', $3::uuid, 'wa1',
				        jsonb_build_object('artifact_id', $4::jsonb, 'mark_id', 'm1'))
			`, waAsk, issue.Key, anchorDoc, tc.rawJSON)
			seedAskOpenedEvent(t, db, issue.Key, waAsk)
			awaitSettledDocuments(t, db)
			tagBefore, _ := requireFreshTag(t, srv, "alice", "artifact", anchorDoc, "before answer "+tc.name)
			readWA := readBlockAsk(t, handler, waAsk)
			answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+waAsk+"/answer", map[string]any{
				"text": "Answered.", "expected_edited_at": readWA.EditedAt,
			}, "alice")
			if answered.Code != http.StatusOK {
				t.Fatalf("answer block ask (%s): status=%d body=%s, want 200", tc.name, answered.Code, answered.Body.String())
			}
			requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", anchorDoc, tagBefore, "answer block ask "+tc.name, http.StatusOK, qmIssueMap(anchorDoc, issue.Key, "wa1", waAsk), nil, true)
		}

		untouchedUpload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"content": "", "name": fmt.Sprintf("untouched-%s.md", uuid.NewString()[:8]),
		}, "alice")
		if untouchedUpload.Code != http.StatusCreated {
			t.Fatalf("upload untouched doc: status=%d body=%s", untouchedUpload.Code, untouchedUpload.Body.String())
		}
		untouchedDoc := decodeBody[struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}](t, untouchedUpload).Artifact.ID
		awaitSettled(t, db, untouchedDoc)
		tagRem, _ := requireFreshTag(t, srv, "alice", "artifact", untouchedDoc, "before DELETE untouched doc")
		removed := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/artifacts/"+untouchedDoc, nil, "alice")
		if removed.Code != http.StatusOK && removed.Code != http.StatusNoContent {
			t.Fatalf("DELETE untouched artifact: status=%d body=%s", removed.Code, removed.Body.String())
		}
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", untouchedDoc, tagRem, "DELETE untouched doc", http.StatusOK, qmIssueMap(untouchedDoc, issue.Key), nil, false)

		messageFrom := qmCreateIssue(t, handler, db, "QMC1", "Message from", "# Message from")
		messageTo := qmCreateIssue(t, handler, db, "QMC1", "Message to", "# Message to")
		movedMessage := uuid.NewString()
		seedExec(t, db, "message before move", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Which issue?')`, movedMessage, messageFrom.Key)
		movedMessageTag, beforeMovedMessage := requireFreshTag(t, srv, "alice", "message", movedMessage, "kind message before move")
		t.Run("2u message moved between issues", func(t *testing.T) {
			seedExec(t, db, "move message between issues", `update messages set issue_key = $1 where id = $2::uuid`, messageTo.Key, movedMessage)
			requireInvalidatedMatchesNoTag(t, srv, "alice", "message", movedMessage, movedMessageTag, "2u kind message moved between issues", http.StatusOK, qmIssueMap(messageTo.PrimaryArtifactID, messageTo.Key), &beforeMovedMessage, true)
		})

		movedMessageTag, _ = requireFreshTag(t, srv, "alice", "message", movedMessage, "kind message before delete")
		t.Run("2v message deleted", func(t *testing.T) {
			seedExec(t, db, "delete moved message", `delete from messages where id = $1::uuid`, movedMessage)
			requireInvalidatedMatchesNoTag(t, srv, "alice", "message", movedMessage, movedMessageTag, "2v kind message deleted", http.StatusNotFound, questionMapAnswer{}, nil, false)
		})
	})

	t.Run("non-input writes stay 304", func(t *testing.T) {
		issueStayA := qmCreateIssue(t, handler, db, "STAY1", "Stay A", "# Stay A\n\n"+questionBlockText("stay", "Keep this map?"))
		awaitIndexedAskBlock(t, handler, issueStayA.PrimaryArtifactID, "stay", "Keep this map?")
		stayAsk := blockAskID(t, handler, issueStayA.Key, "stay")
		wantStay := qmIssueMap(issueStayA.PrimaryArtifactID, issueStayA.Key, "stay", stayAsk)
		issueStayB := qmCreateIssue(t, handler, db, "STAY2", "Stay B", "# Stay B")

		unrelDocA := qmNewDocument(t, handler, db, issueStayA.Key, "unrel-a")
		unrelDocB := qmNewDocument(t, handler, db, issueStayB.Key, "unrel-b")
		otherDocA := qmNewDocument(t, handler, db, issueStayA.Key, "other-a")
		msgStayA := uuid.NewString()
		seedExec(t, db, "msgStayA", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'a')`, msgStayA, issueStayA.Key)
		msgStayB := uuid.NewString()
		seedExec(t, db, "msgStayB", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'b')`, msgStayB, issueStayB.Key)

		tagSpecA, stayMap := requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "stay before other doc version")
		requireQuestionMap(t, stayMap, wantStay, "stay before unrelated writes")
		qmInsertVersion(t, db, otherDocA, "# Other\n\nUpdated.")
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "new version of unrelated doc of same issue")

		qmInsertVersion(t, db, otherDocA, "# Other\n\n"+questionBlockText("oq1", "Other?"))
		otherAskA := uuid.NewString()
		seedExec(t, db, "other ask on otherDocA", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Other?', $3::uuid, 'oq1')
		`, otherAskA, issueStayA.Key, otherDocA)
		seedAskOpenedEvent(t, db, issueStayA.Key, otherAskA)
		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "stay before other doc ask answered")
		if r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+otherAskA+"/answer", map[string]any{
			"text": "Fine.", "expected_edited_at": readBlockAsk(t, handler, otherAskA).EditedAt,
		}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("answer otherAskA: status=%d body=%s", r.Code, r.Body.String())
		}
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "answer of ask on unrelated doc of same issue")

		askOnB := uuid.NewString()
		qmInsertVersion(t, db, issueStayB.PrimaryArtifactID, "# Stay B\n\n"+questionBlockText("bq1", "B?"))
		seedExec(t, db, "ask on B", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'B?', $3::uuid, 'bq1')
		`, askOnB, issueStayB.Key, issueStayB.PrimaryArtifactID)
		seedAskOpenedEvent(t, db, issueStayB.Key, askOnB)
		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "stay before other issue ask answered")
		if r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askOnB+"/answer", map[string]any{
			"text": "B.", "expected_edited_at": readBlockAsk(t, handler, askOnB).EditedAt,
		}, "alice"); r.Code != http.StatusOK {
			t.Fatalf("answer askOnB: status=%d body=%s", r.Code, r.Body.String())
		}
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "answer of ask on another issue")

		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "stay before other project access")
		seedExec(t, db, "other project access", `insert into project_access (project_key, principal_kind, principal, added_by) values ('STAY2', 'person', 'bob', '{"kind":"user","id":"alice"}'::jsonb)`)
		seedExec(t, db, "other project visibility", `update projects set visibility = 'private', owner = 'alice' where key = 'STAY2'`)
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "other project access & visibility")

		seedPeople(t, db, "alice@example.com", "bob@example.com")
		seedExec(t, db, "private project STAY1", `update projects set visibility = 'private', owner = 'alice' where key = 'STAY1'`)
		ctx := context.Background()
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			_, _, err := access.PutGroup(ctx, tx, srv.served.deps.Events, "stay1-team", "alice@example.com", []string{"bob@example.com"}, model.Actor{Kind: "user", ID: "alice@example.com"})
			return err
		}); err != nil {
			t.Fatalf("PutGroup add bob: %v", err)
		}
		seedExec(t, db, "list stay1-team on STAY1", `insert into project_access (project_key, principal_kind, principal, added_by) values ('STAY1', 'group', 'stay1-team', '{"kind":"user","id":"alice@example.com"}'::jsonb)`)
		bobPrivTag, bobPrivMap := requireFreshTag(t, srv, "bob@example.com", "artifact", issueStayA.PrimaryArtifactID, "bob before PutGroup removal")
		requireQuestionMap(t, bobPrivMap, wantStay, "bob before PutGroup removal")
		aliceTag, aliceMap := requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "the owner before PutGroup removal")
		requireQuestionMap(t, aliceMap, wantStay, "the owner before PutGroup removal")
		bobMessageTag, bobMessageMap := requireFreshTag(t, srv, "bob@example.com", "message", msgStayA, "bob's source before PutGroup removal")
		requireQuestionMap(t, bobMessageMap, wantStay, "bob's source before PutGroup removal")
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			_, _, err := access.PutGroup(ctx, tx, srv.served.deps.Events, "stay1-team", "alice@example.com", []string{}, model.Actor{Kind: "user", ID: "alice@example.com"})
			return err
		}); err != nil {
			t.Fatalf("PutGroup remove bob: %v", err)
		}
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, aliceTag, "the owner's tag after PutGroup removes another reader")
		gone := uuid.NewString()
		removed, _ := srv.poll(t, "bob@example.com", "artifact", issueStayA.PrimaryArtifactID, bobPrivTag)
		missing, _ := srv.poll(t, "bob@example.com", "artifact", gone, bobPrivTag)
		for _, read := range []struct {
			name, document string
			res            *httptest.ResponseRecorder
		}{{"removed reader", issueStayA.PrimaryArtifactID, removed}, {"missing document", gone, missing}} {
			if read.res.Code != http.StatusOK || read.res.Header().Get("ETag") != "" {
				t.Fatalf("%s: status=%d ETag=%q body=%s, want 200 with no ETag", read.name, read.res.Code, read.res.Header().Get("ETag"), read.res.Body.String())
			}
			requireQuestionMap(t, decodeBody[questionMapAnswer](t, read.res), qmIssueMap(read.document, issueStayA.Key), read.name)
		}
		wantMissing := strings.ReplaceAll(missing.Body.String(), gone, issueStayA.PrimaryArtifactID)
		if removed.Body.String() != wantMissing {
			t.Fatalf("bob's tag of the private project's document after PutGroup removes him answers %s, want %s", removed.Body.String(), wantMissing)
		}
		requireInvalidatedMatchesNoTag(t, srv, "bob@example.com", "message", msgStayA, bobMessageTag, "removed reader's source", http.StatusNotFound, questionMapAnswer{}, nil, false)
		requireInvalidatedMatchesNoTag(t, srv, "bob@example.com", "message", gone, bobMessageTag, "missing source", http.StatusNotFound, questionMapAnswer{}, nil, false)

		movedDoc := qmNewDocument(t, handler, db, issueStayA.Key, "moved")
		tagUnrelA, _ := requireFreshTag(t, srv, "alice", "artifact", unrelDocA, "unrelDocA before non-primary move")
		tagUnrelB, _ := requireFreshTag(t, srv, "alice", "artifact", unrelDocB, "unrelDocB before non-primary move")
		tagMsgA, _ := requireFreshTag(t, srv, "alice", "message", msgStayA, "msgStayA before non-primary move")
		tagMsgB, _ := requireFreshTag(t, srv, "alice", "message", msgStayB, "msgStayB before non-primary move")
		tagMoved, _ := requireFreshTag(t, srv, "alice", "artifact", movedDoc, "movedDoc before non-primary move")
		seedExec(t, db, "move non-primary doc A->B", `update artifacts set issue_key = $1 where id = $2::uuid`, issueStayB.Key, movedDoc)
		require304(t, srv, "alice", "artifact", unrelDocA, tagUnrelA, "unrelDocA after non-primary move")
		require304(t, srv, "alice", "artifact", unrelDocB, tagUnrelB, "unrelDocB after non-primary move")
		require304(t, srv, "alice", "message", msgStayA, tagMsgA, "msgStayA after non-primary move")
		require304(t, srv, "alice", "message", msgStayB, tagMsgB, "msgStayB after non-primary move")
		requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", movedDoc, tagMoved, "moved non-primary doc own map", http.StatusOK, qmIssueMap(movedDoc, issueStayB.Key), nil, true)

		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "before non-WHEN writes")
		seedExec(t, db, "update artifact name", `update artifacts set name = 'Renamed Display Name' where id = $1::uuid`, issueStayA.PrimaryArtifactID)
		delMarkComment := uuid.NewString()
		seedExec(t, db, "insert comment for delete mark", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'hello')`, delMarkComment, issueStayA.Key)
		seedExec(t, db, "mark comment deleted", `update comments set body = '', deleted_at = now() where id = $1::uuid`, delMarkComment)
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "document name write and delete mark on comment")
		specARef := qmArtifactRefKey(t, db, issueStayA.PrimaryArtifactID)
		qmSetNodeVisibility(t, db, graphstore.KindArtifact, specARef, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
		tagSpecA, _ = requireFreshTag(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, "before made_by on project-visible node")
		seedExec(t, db, "change made_by on non-author node", `
			update graph_nodes set made_by = '{"kind":"user","id":"bob"}'::jsonb
			where kind = 'artifact' and id = $1
		`, specARef)
		require304(t, srv, "alice", "artifact", issueStayA.PrimaryArtifactID, tagSpecA, "made_by on non-author node")
	})

	t.Run("ineligible shapes answer with no ETag", func(t *testing.T) {
		requireNoETag := func(res *httptest.ResponseRecorder, wantCode int, what string) {
			t.Helper()
			if res.Code != wantCode {
				t.Fatalf("%s: status=%d body=%s, want %d", what, res.Code, res.Body.String(), wantCode)
			}
			if got := res.Header().Get("ETag"); got != "" {
				t.Errorf("%s: ETag=%q, want none", what, got)
			}
		}

		res, _ := srv.poll(t, "alice", "artifact", specID[:8])
		requireNoETag(res, http.StatusOK, "prefix id")

		olDoc := qmNewDocument(t, handler, db, issue.Key, "opening-line")
		qmInsertVersion(t, db, olDoc, fmt.Sprintf("# OL\n\n:::ask{#ol1 copied_from=%q}\nCopied?\n:::\n", askQ1))
		res, _ = srv.poll(t, "alice", "artifact", olDoc)
		requireNoETag(res, http.StatusOK, "opening-line-only copy")

		unbIssue := qmCreateIssue(t, handler, db, "QMC1", "Unbacked dest", "# Dest")
		unbSrcDoc := qmNewDocument(t, handler, db, issue.Key, "unb-src")
		unbAsk := uuid.NewString()
		seedExec(t, db, "unbAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Unb?', $3::uuid, 'uq1')`, unbAsk, issue.Key, unbSrcDoc)
		unbCopyDoc := qmNewDocument(t, handler, db, issue.Key, "unb-copy")
		qmInsertVersion(t, db, unbCopyDoc, "# UnbCopy\n\n"+questionBlockText("uc1", "Unb?"))
		qmSeedBlockAndCopyTuple(t, db, unbCopyDoc, "uc1", "ask", qmArtifactRefKey(t, db, unbCopyDoc)+"#uc1", unbAsk, true)
		tagBeforeMove, _ := requireFreshTag(t, srv, "alice", "artifact", unbCopyDoc, "copy before source ask moved off doc")
		seedExec(t, db, "move source ask off doc", `update asks set block_artifact_id = null, block_id = null, issue_key = $1 where id = $2::uuid`, unbIssue.Key, unbAsk)
		res, _ = srv.poll(t, "alice", "artifact", unbCopyDoc, tagBeforeMove)
		requireNoETag(res, http.StatusOK, "copy with docless source ask (with prior tag)")
		ans := decodeBody[questionMapAnswer](t, res)
		if len(ans.Questions) != 1 || ans.Questions[0].Ask != unbAsk {
			t.Fatalf("docless source ask copy should still show, got %+v", ans)
		}
		res, _ = srv.poll(t, "alice", "artifact", unbCopyDoc)
		requireNoETag(res, http.StatusOK, "copy with docless source ask (no tag)")

		missingAskID := uuid.NewString()
		missDoc := qmNewDocument(t, handler, db, issue.Key, "miss")
		qmInsertVersion(t, db, missDoc, "# Miss\n\n"+questionBlockText("mc1", "Missing?"))
		qmSeedBlockAndCopyTuple(t, db, missDoc, "mc1", "ask", qmArtifactRefKey(t, db, missDoc)+"#mc1", missingAskID, true)
		res, _ = srv.poll(t, "alice", "artifact", missDoc)
		requireNoETag(res, http.StatusOK, "copy naming missing ask")
		if got := decodeBody[questionMapAnswer](t, res); len(got.Questions) != 0 {
			t.Fatalf("missing copy ask should not appear, got %+v", got)
		}
		seedExec(t, db, "insert previously missing ask", `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Now exists?', $3::uuid, 'mq1')
		`, missingAskID, issue.Key, specID)
		restoredTag, restoredMap := requireFreshTag(t, srv, "alice", "artifact", missDoc, "after missing ask inserted")
		if len(restoredMap.Questions) != 1 || restoredMap.Questions[0].Ask != missingAskID {
			t.Fatalf("restored copy ask missing from map: %+v", restoredMap)
		}
		require304(t, srv, "alice", "artifact", missDoc, restoredTag, "restored copy ask 304")

		issueXA := qmCreateIssue(t, handler, db, "QMC1", "Cross A", "# XA")
		issueXB := qmCreateIssue(t, handler, db, "QMC1", "Cross B", "# XB")
		xAsk := uuid.NewString()
		seedExec(t, db, "xAsk on XA", `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Cross?')`, xAsk, issueXA.Key)
		xComment := uuid.NewString()
		seedExec(t, db, "xComment on XA replying to xAsk", `insert into comments (id, issue_key, author, body, ask_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Reply', $3::uuid)`, xComment, issueXA.Key, xAsk)
		xTagBefore, _ := requireFreshTag(t, srv, "alice", "comment", xComment, "cross-owner ask comment before move")
		seedExec(t, db, "move xAsk XA->XB", `update asks set issue_key = $1 where id = $2::uuid`, issueXB.Key, xAsk)
		res, _ = srv.poll(t, "alice", "comment", xComment, xTagBefore)
		requireNoETag(res, http.StatusOK, "cross-owner ask comment with old tag")
		res, _ = srv.poll(t, "alice", "comment", xComment)
		requireNoETag(res, http.StatusOK, "cross-owner ask comment with no tag")
		seedExec(t, db, "anchor xAsk to XB spec", `update asks set anchor = jsonb_build_object('artifact_id', $1::text, 'mark_id', 'm1') where id = $2::uuid`, issueXB.PrimaryArtifactID, xAsk)
		res, _ = srv.poll(t, "alice", "comment", xComment, xTagBefore)
		requireNoETag(res, http.StatusOK, "cross-owner ask comment after anchor on B")
		bComment := uuid.NewString()
		seedExec(t, db, "insert B comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'b')`, bComment, issueXB.Key)
		seedExec(t, db, "delete B comment", `delete from comments where id = $1::uuid`, bComment)
		res, _ = srv.poll(t, "alice", "comment", xComment, xTagBefore)
		requireNoETag(res, http.StatusOK, "cross-owner ask comment after B comment deleted")

		parentOnB := uuid.NewString()
		seedExec(t, db, "parent comment on XB", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'parent B')`, parentOnB, issueXB.Key)
		childOnA := uuid.NewString()
		seedExec(t, db, "child comment on XA", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'child A')`, childOnA, issueXA.Key)
		xReplyTag, _ := requireFreshTag(t, srv, "alice", "comment", childOnA, "cross-owner reply before reparent")
		seedExec(t, db, "reparent childOnA to parentOnB", `update comments set reply_to = $1::uuid where id = $2::uuid`, parentOnB, childOnA)
		res, _ = srv.poll(t, "alice", "comment", childOnA, xReplyTag)
		requireNoETag(res, http.StatusOK, "cross-owner reply_to with old tag")
		bComment2 := uuid.NewString()
		seedExec(t, db, "insert B comment 2", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'b2')`, bComment2, issueXB.Key)
		seedExec(t, db, "delete B comment 2", `delete from comments where id = $1::uuid`, bComment2)
		res, _ = srv.poll(t, "alice", "comment", childOnA, xReplyTag)
		requireNoETag(res, http.StatusOK, "cross-owner reply_to after B comment deleted")

		res, _ = srv.poll(t, "alice", "message", uuid.NewString())
		requireNoETag(res, http.StatusNotFound, "404 unknown message")

		v1Tag, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "v1 tag for v2 check")
		res, _ = srv.pollPath(t, "alice", "/api/v2/asks?source=artifact:"+specID, v1Tag)
		requireNoETag(res, http.StatusOK, "GET /api/v2/asks?source= with v1 tag")
		v2Page := decodeBody[struct {
			Items []struct {
				ID              string `json:"id"`
				ScopeArtifactID string `json:"scope_artifact_id"`
			} `json:"items"`
		}](t, res)
		if len(v2Page.Items) == 0 {
			t.Fatalf("GET /api/v2/asks?source= returned no asks, want map asks")
		}
		for _, item := range v2Page.Items {
			if item.ScopeArtifactID != specID {
				t.Errorf("GET /api/v2/asks?source= item %s scope_artifact_id = %q, want %q", item.ID, item.ScopeArtifactID, specID)
			}
		}

		ansReq := httptest.NewRequest(http.MethodGet, "/api/v1/agents/sess-qm-1/answers", nil)
		ansReq.Header.Set("Authorization", "Bearer agent-token")
		ansReq.Header.Set("If-None-Match", v1Tag)
		ansRec := httptest.NewRecorder()
		handler.ServeHTTP(ansRec, ansReq)
		requireNoETag(ansRec, http.StatusOK, "GET /api/v1/agents/{session_id}/answers with question-map tag")
	})
}

func TestAQuestionMapsTagIsReadInTheSnapshotOfItsBody(t *testing.T) {
	t.Parallel()
	harness := newQuestionMapSnapshotHarness(t)
	srv := harness.srv
	db := srv.database
	handler := srv.handler
	pauseDuringRead := func(t *testing.T, hook *func(), login, kind, id string, mutate func()) *httptest.ResponseRecorder {
		t.Helper()
		return harness.pause(t, hook, func() *httptest.ResponseRecorder {
			res, _ := srv.poll(t, login, kind, id)
			return res
		}, mutate)
	}

	t.Run("between scope and map: new version of document", func(t *testing.T) {
		issue := qmCreateIssue(t, handler, db, "SNAP1", "Snap version", "# V1")
		qmInsertVersion(t, db, issue.PrimaryArtifactID, "# V1\n\n"+questionBlockText("q1", "Q1?"))
		ask1 := uuid.NewString()
		seedExec(t, db, "ask1", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q1?', $3::uuid, 'q1')`, ask1, issue.Key, issue.PrimaryArtifactID)
		ask2 := uuid.NewString()
		seedExec(t, db, "ask2", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q2?', $3::uuid, 'q2')`, ask2, issue.Key, issue.PrimaryArtifactID)
		msg := uuid.NewString()
		seedExec(t, db, "msg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, msg, issue.Key)

		res := pauseDuringRead(t, &harness.hooks.afterScope, "alice", "message", msg, func() {
			qmInsertVersion(t, db, issue.PrimaryArtifactID, "# V2\n\n"+questionBlockText("q1", "Q1?")+"\n"+questionBlockText("q2", "Q2?"))
		})
		if res.Code != http.StatusOK {
			t.Fatalf("paused read status=%d body=%s", res.Code, res.Body.String())
		}
		got := decodeBody[questionMapAnswer](t, res)
		requireQuestionMap(t, got, qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1), "paused snapshot V1")
		tag := res.Header().Get("ETag")
		if tag == "" {
			t.Fatalf("paused read returned no ETag")
		}
		requireInvalidatedMatchesNoTag(t, srv, "alice", "message", msg, tag, "tag from snapshot V1 must not 304 after V2", http.StatusOK, qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1, "q2", ask2), &got, true)
	})

	for _, kind := range []string{"message", "comment"} {
		t.Run("between scope and map: doc reserved under "+kind, func(t *testing.T) {
			issue := qmCreateIssue(t, handler, db, "SNAP1", "Snap vis "+kind, "# Vis")
			qmInsertVersion(t, db, issue.PrimaryArtifactID, "# Vis\n\n"+questionBlockText("q1", "Q1?"))
			ask1 := uuid.NewString()
			seedExec(t, db, "ask1", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q1?', $3::uuid, 'q1')`, ask1, issue.Key, issue.PrimaryArtifactID)
			srcID := uuid.NewString()
			if kind == "message" {
				seedExec(t, db, "msg", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'm')`, srcID, issue.Key)
			} else {
				seedExec(t, db, "cmt", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'c')`, srcID, issue.Key)
			}
			refKey := qmArtifactRefKey(t, db, issue.PrimaryArtifactID)

			res := pauseDuringRead(t, &harness.hooks.afterScope, "bob", kind, srcID, func() {
				qmSetNodeVisibility(t, db, graphstore.KindArtifact, refKey, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
			})
			if res.Code != http.StatusOK {
				t.Fatalf("paused read status=%d body=%s", res.Code, res.Body.String())
			}
			got := decodeBody[questionMapAnswer](t, res)
			requireQuestionMap(t, got, qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1), "paused read before reservation")
			tag := res.Header().Get("ETag")
			requireInvalidatedMatchesNoTag(t, srv, "bob", kind, srcID, tag, "tag before reservation must answer 404 after reservation", http.StatusNotFound, questionMapAnswer{}, nil, false)
		})
	}

	t.Run("between scope and map: reply chain changed", func(t *testing.T) {
		issue := qmCreateIssue(t, handler, db, "SNAP1", "Snap reply", "# Spec")
		otherDoc := qmNewDocument(t, handler, db, issue.Key, "other")
		rootSpec := uuid.NewString()
		seedExec(t, db, "rootSpec", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'r1')`, rootSpec, issue.Key)
		rootOther := uuid.NewString()
		seedExec(t, db, "rootOther", `insert into comments (id, issue_key, author, body, anchor) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'r2', jsonb_build_object('artifact_id', $3::text))`, rootOther, issue.Key, otherDoc)
		child := uuid.NewString()
		seedExec(t, db, "child", `insert into comments (id, issue_key, author, body, reply_to) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'ch', $3::uuid)`, child, issue.Key, rootSpec)

		res := pauseDuringRead(t, &harness.hooks.afterScope, "alice", "comment", child, func() {
			seedExec(t, db, "reparent child", `update comments set reply_to = $1::uuid where id = $2::uuid`, rootOther, child)
		})
		if res.Code != http.StatusOK {
			t.Fatalf("paused read status=%d body=%s", res.Code, res.Body.String())
		}
		before := decodeBody[questionMapAnswer](t, res)
		requireQuestionMap(t, before, qmIssueMap(issue.PrimaryArtifactID, issue.Key), "paused reply before reparent")
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", child, res.Header().Get("ETag"), "tag before reply_to change", http.StatusOK, qmIssueMap(otherDoc, issue.Key), &before, true)
	})

	t.Run("between map and copy: source ask answered", func(t *testing.T) {
		issue := qmCreateIssue(t, handler, db, "SNAP1", "Snap copy", "# Src")
		srcAsk := uuid.NewString()
		qmInsertVersion(t, db, issue.PrimaryArtifactID, "# Src\n\n"+questionBlockText("sq1", "Src?"))
		seedExec(t, db, "srcAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Src?', $3::uuid, 'sq1')`, srcAsk, issue.Key, issue.PrimaryArtifactID)
		seedAskOpenedEvent(t, db, issue.Key, srcAsk)
		copyDoc := qmNewDocument(t, handler, db, issue.Key, "copy")
		qmInsertVersion(t, db, copyDoc, "# Copy\n\n"+questionBlockText("cq1", "Src?"))
		qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq1", "ask", qmArtifactRefKey(t, db, copyDoc)+"#cq1", srcAsk, true)
		msg := uuid.NewString()
		seedExec(t, db, "msg on issue", `insert into comments (id, issue_key, author, body, anchor) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'c', jsonb_build_object('artifact_id', $3::text))`, msg, issue.Key, copyDoc)

		res := pauseDuringRead(t, &harness.hooks.beforeCopy, "alice", "comment", msg, func() {
			if r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+srcAsk+"/answer", map[string]any{
				"text": "Done.", "expected_edited_at": readBlockAsk(t, handler, srcAsk).EditedAt,
			}, "alice"); r.Code != http.StatusOK {
				t.Fatalf("answer srcAsk: status=%d body=%s", r.Code, r.Body.String())
			}
		})
		if res.Code != http.StatusOK {
			t.Fatalf("paused read status=%d body=%s", res.Code, res.Body.String())
		}
		want := qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk)
		requireQuestionMap(t, decodeBody[questionMapAnswer](t, res), want, "paused copy before source answer")
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", msg, res.Header().Get("ETag"), "tag before source ask answered", http.StatusOK, want, nil, true)
	})

	t.Run("cold document with copy: new version between probe and tx", func(t *testing.T) {
		issue := qmCreateIssue(t, handler, db, "SNAP1", "Cold copy", "# Src")
		srcAsk := uuid.NewString()
		seedExec(t, db, "srcAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Src?', $3::uuid, 'sq1')`, srcAsk, issue.Key, issue.PrimaryArtifactID)
		copyDoc := qmNewDocument(t, handler, db, issue.Key, "cold-copy")
		qmInsertVersion(t, db, copyDoc, "# V1\n\n"+questionBlockText("cq1", "Src?"))
		qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq1", "ask", qmArtifactRefKey(t, db, copyDoc)+"#cq1", srcAsk, true)
		ownAsk := uuid.NewString()
		seedExec(t, db, "ownAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Own?', $3::uuid, 'oq2')`, ownAsk, issue.Key, copyDoc)

		res := pauseDuringRead(t, &harness.hooks.beforeCopySnapshot, "alice", "artifact", copyDoc, func() {
			qmInsertVersion(t, db, copyDoc, "# V2\n\n"+questionBlockText("cq1", "Src?")+"\n"+questionBlockText("oq2", "Own?"))
		})
		if res.Code != http.StatusOK {
			t.Fatalf("cold copy read status=%d body=%s", res.Code, res.Body.String())
		}
		got := decodeBody[questionMapAnswer](t, res)
		requireQuestionMap(t, got, qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk, "oq2", ownAsk), "cold copy read should see transaction snapshot V2")
		tag := res.Header().Get("ETag")
		if tag == "" {
			t.Fatalf("cold copy read returned no ETag")
		}
		require304(t, srv, "alice", "artifact", copyDoc, tag, "cold copy tx snapshot tag answers 304")
	})

	t.Run("comment read paused across same-number markdown rewrite with concurrent cache reader", func(t *testing.T) {
		issue := qmCreateIssue(t, handler, db, "SNAP1", "Cache stamp snap", "# Initial")
		vNum := qmInsertVersion(t, db, issue.PrimaryArtifactID, "# V\n\n"+questionBlockText("q1", "Q1?"))
		ask1 := uuid.NewString()
		seedExec(t, db, "ask1", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q1?', $3::uuid, 'q1')`, ask1, issue.Key, issue.PrimaryArtifactID)
		ask2 := uuid.NewString()
		seedExec(t, db, "ask2", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q2?', $3::uuid, 'q2')`, ask2, issue.Key, issue.PrimaryArtifactID)
		cmt := uuid.NewString()
		seedExec(t, db, "cmt", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'c')`, cmt, issue.Key)

		var secondRes *httptest.ResponseRecorder
		oldRes := pauseDuringRead(t, &harness.hooks.afterScope, "alice", "comment", cmt, func() {
			seedExec(t, db, "rewrite markdown at same version number", `
				update artifact_versions set markdown = $1
				where artifact_id = $2::uuid and number = $3
			`, "# V\n\n"+questionBlockText("q1", "Q1?")+"\n"+questionBlockText("q2", "Q2?"), issue.PrimaryArtifactID, vNum)
			secondRes, _ = srv.poll(t, "alice", "artifact", issue.PrimaryArtifactID)
		})

		if secondRes.Code != http.StatusOK || oldRes.Code != http.StatusOK {
			t.Fatalf("second=%d old=%d, want 200", secondRes.Code, oldRes.Code)
		}
		oldBody := decodeBody[questionMapAnswer](t, oldRes)
		secondBody := decodeBody[questionMapAnswer](t, secondRes)
		want := qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1, "q2", ask2)
		requireQuestionMap(t, oldBody, qmIssueMap(issue.PrimaryArtifactID, issue.Key, "q1", ask1), "older snapshot")
		requireQuestionMap(t, secondBody, want, "newer snapshot")
		requireInvalidatedMatchesNoTag(t, srv, "alice", "comment", cmt, oldRes.Header().Get("ETag"), "older snapshot tag invalidated", http.StatusOK, want, &oldBody, true)
		thirdRes, _ := srv.poll(t, "alice", "artifact", issue.PrimaryArtifactID)
		if thirdRes.Code != http.StatusOK {
			t.Fatalf("third read status=%d body=%s", thirdRes.Code, thirdRes.Body.String())
		}
		requireQuestionMap(t, decodeBody[questionMapAnswer](t, thirdRes), want, "third read")
	})
}

func TestAForgedQuestionMapTagIsNotAnswered304(t *testing.T) {
	t.Parallel()
	key1 := auth.SingleSigningKey("signing-key-1")
	key2 := auth.SingleSigningKey("signing-key-2")
	rotated, err := auth.ParseSigningKeys("signing-key-2 signing-key-1")
	if err != nil {
		t.Fatalf("ParseSigningKeys: %v", err)
	}

	srv := newConditionalQuestionMapServer(t, testServerOptions{
		buildCommit:         "commit-A",
		questionMapETagKeys: key1.Derive(QuestionMapETagKeyInfo),
	})
	db := srv.database
	handler := srv.handler

	issue := qmCreateIssue(t, handler, db, "FORGE", "Forge tests", "# Spec")
	specID := issue.PrimaryArtifactID
	qmInsertVersion(t, db, specID, "# Spec\n\n"+questionBlockText("q1", "Q?"))
	askID := uuid.NewString()
	seedExec(t, db, "ask", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'q1')`, askID, issue.Key, specID)
	otherDoc := qmNewDocument(t, handler, db, issue.Key, "other")

	staleTag, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "stale tag v1")
	qmInsertVersion(t, db, specID, "# Spec v2\n\n"+questionBlockText("q1", "Q?"))
	currentTag, _ := requireFreshTag(t, srv, "alice", "artifact", specID, "current tag v2")

	srvOtherKey := newConditionalQuestionMapServer(t, testServerOptions{
		store:               db,
		buildCommit:         "commit-A",
		questionMapETagKeys: key2.Derive(QuestionMapETagKeyInfo),
	})
	otherKeyTag, _ := requireFreshTag(t, srvOtherKey, "alice", "artifact", specID, "other key tag")
	if res, _ := srv.poll(t, "alice", "artifact", specID, otherKeyTag); res.Code != http.StatusOK {
		t.Errorf("tag sealed under another key: status=%d, want 200", res.Code)
	}

	flipped := []byte(currentTag)
	mid := len(flipped) / 2
	if flipped[mid] == 'A' {
		flipped[mid] = 'B'
	} else {
		flipped[mid] = 'A'
	}
	if res, _ := srv.poll(t, "alice", "artifact", specID, string(flipped)); res.Code != http.StatusOK {
		t.Errorf("tag with flipped byte: status=%d, want 200", res.Code)
	}

	if res, _ := srv.poll(t, "alice", "ask", askID, currentTag); res.Code != http.StatusOK {
		t.Errorf("artifact tag sent for ask source: status=%d, want 200", res.Code)
	}
	if res, _ := srv.poll(t, "alice", "artifact", otherDoc, currentTag); res.Code != http.StatusOK {
		t.Errorf("tag sent for other doc: status=%d, want 200", res.Code)
	}

	if res, _ := srv.poll(t, "bob", "artifact", specID, currentTag); res.Code != http.StatusOK {
		t.Errorf("alice's tag sent by bob: status=%d, want 200", res.Code)
	}

	srvBuildB := newConditionalQuestionMapServer(t, testServerOptions{
		store:               db,
		buildCommit:         "commit-B",
		questionMapETagKeys: key1.Derive(QuestionMapETagKeyInfo),
	})
	if res, _ := srvBuildB.poll(t, "alice", "artifact", specID, currentTag); res.Code != http.StatusOK {
		t.Errorf("commit-A tag sent to commit-B: status=%d, want 200", res.Code)
	}

	srvRotated := newConditionalQuestionMapServer(t, testServerOptions{
		store:               db,
		buildCommit:         "commit-A",
		questionMapETagKeys: rotated.Derive(QuestionMapETagKeyInfo),
	})
	require304(t, srvRotated, "alice", "artifact", specID, currentTag, "two-key rotation accepts second key")

	res, _ := srv.poll(t, "alice", "artifact", specID, staleTag+", "+currentTag)
	if res.Code != http.StatusNotModified || res.Header().Get("ETag") != currentTag {
		t.Fatalf("stale + current list: status=%d etag=%q, want 304 with %q", res.Code, res.Header().Get("ETag"), currentTag)
	}

	res, _ = srv.poll(t, "alice", "artifact", specID, staleTag+", W/"+currentTag)
	if res.Code != http.StatusNotModified || res.Header().Get("ETag") != currentTag {
		t.Fatalf("stale + W/current list: status=%d etag=%q, want 304 with %q", res.Code, res.Header().Get("ETag"), currentTag)
	}

	if res, _ := srv.poll(t, "alice", "artifact", specID, staleTag+", "+staleTag); res.Code != http.StatusOK {
		t.Errorf("two stale tags: status=%d, want 200", res.Code)
	}

	nine := strings.Repeat(staleTag+", ", 8) + currentTag
	if res, _ := srv.poll(t, "alice", "artifact", specID, nine); res.Code != http.StatusOK {
		t.Errorf("nine tags with current last: status=%d, want 200", res.Code)
	}

	if res, _ := srv.poll(t, "alice", "artifact", specID, "*"); res.Code != http.StatusOK || res.Header().Get("ETag") == "" {
		t.Errorf("If-None-Match: * on tagged map: status=%d etag=%q, want 200 with ETag", res.Code, res.Header().Get("ETag"))
	}

	if res, _ := srv.poll(t, "alice", "artifact", specID[:8], "*"); res.Code != http.StatusOK || res.Header().Get("ETag") != "" {
		t.Errorf("If-None-Match: * on untagged map: status=%d etag=%q, want 200 with no ETag", res.Code, res.Header().Get("ETag"))
	}
}

func runTwoConnsInBothOrders(
	t *testing.T,
	db *store.Store,
	setup func(t *testing.T, aFirst bool) (txA, txB func(context.Context, pgx.Tx) error, between func() string, verify func(tag string)),
) {
	t.Helper()
	for _, order := range []struct {
		name   string
		aFirst bool
	}{{"A then B", true}, {"B then A", false}} {
		t.Run(order.name, func(t *testing.T) {
			ctx := context.Background()
			fnA, fnB, between, verify := setup(t, order.aFirst)
			readyA, commitA, doneA := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			readyB, commitB, doneB := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			var closeAOnce, closeBOnce sync.Once
			releaseA := func() { closeAOnce.Do(func() { close(commitA) }) }
			releaseB := func() { closeBOnce.Do(func() { close(commitB) }) }
			var aWaited, bWaited bool
			defer func() {
				releaseA()
				releaseB()
				if !aWaited {
					if err := <-doneA; err != nil {
						t.Errorf("tx A after the test stopped: %v", err)
					}
				}
				if !bWaited {
					if err := <-doneB; err != nil {
						t.Errorf("tx B after the test stopped: %v", err)
					}
				}
			}()

			run := func(fn func(context.Context, pgx.Tx) error, ready, goCommit chan struct{}, done chan error) {
				tx, err := db.Pool.Begin(ctx)
				if err != nil {
					done <- err
					return
				}
				if err := fn(ctx, tx); err != nil {
					_ = tx.Rollback(ctx)
					done <- err
					return
				}
				close(ready)
				<-goCommit
				done <- tx.Commit(ctx)
			}

			go run(fnA, readyA, commitA, doneA)
			go run(fnB, readyB, commitB, doneB)
			select {
			case <-readyA:
			case err := <-doneA:
				aWaited = true
				t.Fatalf("tx A before barrier: %v", err)
			}
			select {
			case <-readyB:
			case err := <-doneB:
				bWaited = true
				t.Fatalf("tx B before barrier: %v", err)
			}

			if order.aFirst {
				releaseA()
				aWaited = true
				if err := <-doneA; err != nil {
					t.Fatalf("commit A: %v", err)
				}
				tag := between()
				releaseB()
				bWaited = true
				if err := <-doneB; err != nil {
					t.Fatalf("commit B: %v", err)
				}
				verify(tag)
			} else {
				releaseB()
				bWaited = true
				if err := <-doneB; err != nil {
					t.Fatalf("commit B: %v", err)
				}
				tag := between()
				releaseA()
				aWaited = true
				if err := <-doneA; err != nil {
					t.Fatalf("commit A: %v", err)
				}
				verify(tag)
			}
		})
	}
}

func runTwoConnsOnOneRow(
	t *testing.T,
	db *store.Store,
	table string,
	setup func(t *testing.T, aFirst bool) (txA, txB func(context.Context, pgx.Tx) error, between func() string, verify func(tag string)),
) {
	t.Helper()
	for _, order := range []struct {
		name   string
		aFirst bool
	}{{"A then B", true}, {"B then A", false}} {
		t.Run(order.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			writeFirst, writeSecond, between, verify := setup(t, order.aFirst)
			if !order.aFirst {
				writeFirst, writeSecond = writeSecond, writeFirst
			}
			first, second := beginRemovalLockTx(t, ctx, db), beginRemovalLockTx(t, ctx, db)
			if err := writeFirst(ctx, first); err != nil {
				t.Fatalf("the first write: %v", err)
			}
			waiter := second.Conn().PgConn().PID()
			writeBehindFirst := func(tx pgx.Tx) <-chan error {
				t.Helper()
				written := startRemovalLockBackground(t, ctx, "the second write", func(ctx context.Context) error {
					return writeSecond(ctx, tx)
				})
				if err, early := storetest.WaitForQueuedBehind(t, first, waiter, written); early {
					t.Fatalf("the second write returned %v before the first transaction ended, want it to wait on a row of %s", err, table)
				}
				return written
			}

			savepoint, err := second.Begin(ctx)
			if err != nil {
				t.Fatalf("open the savepoint of the write to cancel: %v", err)
			}
			canceled := writeBehindFirst(savepoint)
			if _, err := first.Exec(ctx, `select pg_cancel_backend($1)`, int64(waiter)); err != nil {
				t.Fatalf("cancel the second write: %v", err)
			}
			var where string
			var postgres *pgconn.PgError
			err = testwait.Receive(t, "the canceled write to name the row it waited on", canceled)
			if errors.As(err, &postgres) {
				where = postgres.Where
			}
			if !strings.Contains(where, `in relation "`+table+`"`) {
				t.Fatalf("the second write waited at %q (%v), want a row of %s", where, err, table)
			}
			if err := savepoint.Rollback(ctx); err != nil {
				t.Fatalf("roll the canceled write back: %v", err)
			}

			written := writeBehindFirst(second)
			if err := first.Commit(ctx); err != nil {
				t.Fatalf("commit the first write: %v", err)
			}
			if err := testwait.Receive(t, "the second write to finish after the first commit", written); err != nil {
				t.Fatalf("the second write: %v", err)
			}
			tag := between()
			if err := second.Commit(ctx); err != nil {
				t.Fatalf("commit the second write: %v", err)
			}
			verify(tag)
		})
	}
}

func TestACopysTagMovesWithItsSourceWhicheverCommitsFirst(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	db := srv.database
	handler := srv.handler

	runTwoConnsInBothOrders(t, db, func(t *testing.T, aFirst bool) (func(context.Context, pgx.Tx) error, func(context.Context, pgx.Tx) error, func() string, func(string)) {
		issue := qmCreateIssue(t, handler, db, "CORDER", "Copy commit order", "# Src")
		srcDoc := issue.PrimaryArtifactID
		qmInsertVersion(t, db, srcDoc, "# Src\n\n"+questionBlockText("sq1", "Q?"))
		srcAsk := uuid.NewString()
		seedExec(t, db, "srcAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'sq1')`, srcAsk, issue.Key, srcDoc)
		copyDoc := qmNewDocument(t, handler, db, issue.Key, "copy")
		blockAddr := qmArtifactRefKey(t, db, copyDoc) + "#cq1"
		seedExec(t, db, "block node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('block', $1, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0) on conflict do nothing`, blockAddr)

		txMakeCopy := func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, (select coalesce(max(number), 0)+1 from artifact_versions where artifact_id = $1::uuid), $2)`, copyDoc, "# Copy\n\n"+questionBlockText("cq1", "Q?")); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address) values ($1::uuid, 'cq1', $2, 'ask', 'sha', 'ex', 1, now(), 'block', $3) on conflict (artifact_id, block_id) do update set node_kind = excluded.node_kind, node_address = excluded.node_address`, copyDoc, copyDoc+"/cq1", blockAddr); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)`, blockAddr, srcAsk)
			return err
		}
		txRenameAndReserve := func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update artifacts set slug = $1 where id = $2::uuid`, "spec-renamed-"+uuid.NewString()[:8], srcDoc); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('ask', $1, 'ask', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0) on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by`, srcAsk)
			return err
		}
		var betweenMap questionMapAnswer
		between := func() string {
			tag, answer := requireFreshTag(t, srv, "bob", "artifact", copyDoc, "between commits")
			betweenMap = answer
			return tag
		}
		verify := func(tag string) {
			want := qmIssueMap(copyDoc, issue.Key)
			var changed *questionMapAnswer
			if aFirst {
				requireQuestionMap(t, betweenMap, qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk), "copy visible before reservation")
				changed = &betweenMap
			} else {
				requireQuestionMap(t, betweenMap, want, "copy not made yet")
			}
			requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", copyDoc, tag, "after both commits", http.StatusOK, want, changed, true)
		}
		return txMakeCopy, txRenameAndReserve, between, verify
	})
}

// TestACopysRetractionAndItsDocumentsRenameInvalidateItsTagInEitherOrder: both writes lock the copy's row of artifacts.
// A rename changes ref_key, a unique key, and a retraction stamps a revision of the document, for which
// question_document_bump holds that row FOR KEY SHARE.
func TestACopysRetractionAndItsDocumentsRenameInvalidateItsTagInEitherOrder(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	db := srv.database
	handler := srv.handler

	runTwoConnsOnOneRow(t, db, "artifacts", func(t *testing.T, aFirst bool) (func(context.Context, pgx.Tx) error, func(context.Context, pgx.Tx) error, func() string, func(string)) {
		issue := qmCreateIssue(t, handler, db, "RORDER", "Retract vs rename", "# Src")
		srcAsk := uuid.NewString()
		seedExec(t, db, "srcAsk", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'sq1')`, srcAsk, issue.Key, issue.PrimaryArtifactID)
		copyDoc := qmNewDocument(t, handler, db, issue.Key, "copy")
		qmInsertVersion(t, db, copyDoc, "# Copy\n\n"+questionBlockText("cq1", "Q?"))
		storedAddr := qmArtifactRefKey(t, db, copyDoc) + "#cq1"
		qmSeedBlockAndCopyTuple(t, db, copyDoc, "cq1", "ask", storedAddr, srcAsk, true)

		txRename := func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update artifacts set slug = $1 where id = $2::uuid`, "renamed-"+uuid.NewString()[:8], copyDoc)
			return err
		}
		txRetract := func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values ('block', $1, 'copied_from', 'ask', $2, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, false)`, storedAddr, srcAsk)
			return err
		}
		_, initial := requireFreshTag(t, srv, "alice", "artifact", copyDoc, "before either commit")
		requireQuestionMap(t, initial, qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk), "copy before retraction")
		var betweenMap questionMapAnswer
		between := func() string {
			tag, answer := requireFreshTag(t, srv, "alice", "artifact", copyDoc, "between commits")
			betweenMap = answer
			return tag
		}
		verify := func(tag string) {
			want := qmIssueMap(copyDoc, issue.Key)
			var changed *questionMapAnswer
			if aFirst {
				requireQuestionMap(t, betweenMap, qmIssueMap(copyDoc, issue.Key, "cq1", srcAsk), "renamed copy before retraction")
				changed = &betweenMap
			} else {
				requireQuestionMap(t, betweenMap, want, "copy already retracted")
				changed = &initial
			}
			requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", copyDoc, tag, "after both commits", http.StatusOK, want, changed, true)
		}
		return txRename, txRetract, between, verify
	})
}

func TestACopyBetweenTwoProjectDocumentsMovesItsTag(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	db := srv.database
	handler := srv.handler

	_ = qmCreateIssue(t, handler, db, "PJC", "Seed project", "# Seed")
	docA := createProjectDocument(t, handler, "PJC", "doc-a.md", "# A\n")
	docB := createProjectDocument(t, handler, "PJC", "doc-b.md", "# B\n")
	awaitSettled(t, db, docA.ID, docB.ID)
	qmInsertVersion(t, db, docA.ID, "# A\n\n"+questionBlockText("pq1", "Project question?"))
	qmInsertVersion(t, db, docB.ID, "# B\n\n"+questionBlockText("pb1", "Project question?"))

	askA := uuid.NewString()
	seedExec(t, db, "project ask on docA", `
		insert into asks (id, artifact_id, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}'::jsonb, 'Project question?', $2::uuid, 'pq1')
	`, askA, docA.ID)
	qmSeedBlockAndCopyTuple(t, db, docB.ID, "pb1", "ask", qmArtifactRefKey(t, db, docB.ID)+"#pb1", askA, true)

	visible := questionMapAnswer{Document: docB.ID, Questions: []questionMapEntry{
		{BlockID: "pb1", Ask: askA, Reference: "dispatch://PJC/artifact/" + docA.Slug + "/ask/" + askA},
	}}
	hidden := questionMapAnswer{Document: docB.ID, Questions: []questionMapEntry{}}
	bobTagB, bobMapBefore := requireFreshTag(t, srv, "bob", "artifact", docB.ID, "bob reads B before reservation")
	requireQuestionMap(t, bobMapBefore, visible, "bob before reservation")

	qmSetNodeVisibility(t, db, graphstore.KindAsk, askA, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
	bobHiddenTag := requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docB.ID, bobTagB, "bob after askA reserved", http.StatusOK, hidden, &bobMapBefore, true)

	if strings.Contains(bobHiddenTag, docA.ID) || strings.Contains(bobHiddenTag, askA) {
		t.Errorf("B's sealed tag leaked docA or askA uuid in clear: %s", bobHiddenTag)
	}

	qmInsertVersion(t, db, docA.ID, "# A v2\n\n"+questionBlockText("pq1", "Project question?"))
	bobAfterA := requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docB.ID, bobHiddenTag, "new version of A while askA hidden", http.StatusOK, hidden, nil, true)

	qmSetNodeVisibility(t, db, graphstore.KindAsk, askA, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
	requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docB.ID, bobAfterA, "askA made visible again", http.StatusOK, visible, &hidden, true)

	tagA, _ := requireFreshTag(t, srv, "alice", "artifact", docA.ID, "A before B's new copy tuple")
	tagB, before := requireFreshTag(t, srv, "alice", "artifact", docB.ID, "B before B's new copy tuple")
	qmInsertVersion(t, db, docB.ID, "# B\n\n"+questionBlockText("pb1", "Project question?")+"\n"+questionBlockText("pb2", "Project question?"))
	qmSeedBlockAndCopyTuple(t, db, docB.ID, "pb2", "ask", qmArtifactRefKey(t, db, docB.ID)+"#pb2", askA, true)
	wantCopies := questionMapAnswer{Document: docB.ID, Questions: []questionMapEntry{
		{BlockID: "pb1", Ask: askA, Reference: "dispatch://PJC/artifact/" + docA.Slug + "/ask/" + askA},
		{BlockID: "pb2", Ask: askA, Reference: "dispatch://PJC/artifact/" + docA.Slug + "/ask/" + askA},
	}}
	requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", docB.ID, tagB, "B after new copy tuple", http.StatusOK, wantCopies, &before, true)
	require304(t, srv, "alice", "artifact", docA.ID, tagA, "A stays 304 through B's copy")
}

func TestABlockAsksMoveAndVisibilityInvalidateTheMapInEitherOrder(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	db := srv.database
	handler := srv.handler

	runTwoConnsInBothOrders(t, db, func(t *testing.T, aFirst bool) (func(context.Context, pgx.Tx) error, func(context.Context, pgx.Tx) error, func() string, func(string)) {
		issue := qmCreateIssue(t, handler, db, "MORDER", "Move vs vis", "# A")
		docA := issue.PrimaryArtifactID
		docB := qmNewDocument(t, handler, db, issue.Key, "doc-b")
		qmInsertVersion(t, db, docA, "# A\n\n"+questionBlockText("q1", "Q?"))
		qmInsertVersion(t, db, docB, "# B\n\n"+questionBlockText("q1", "Q?"))
		askID := uuid.NewString()
		seedExec(t, db, "ask on A", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'q1')`, askID, issue.Key, docA)

		var tagA, tagB string
		_, initialA := requireFreshTag(t, srv, "bob", "artifact", docA, "A before either commit")
		_, initialB := requireFreshTag(t, srv, "bob", "artifact", docB, "B before either commit")
		requireQuestionMap(t, initialA, qmIssueMap(docA, issue.Key, "q1", askID), "A before either commit")
		requireQuestionMap(t, initialB, qmIssueMap(docB, issue.Key), "B before either commit")
		var betweenA, betweenB questionMapAnswer
		txMove := func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update asks set block_artifact_id = $1::uuid where id = $2::uuid`, docB, askID)
			return err
		}
		txReserve := func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('ask', $1, 'ask', 'author', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0) on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by`, askID)
			return err
		}
		between := func() string {
			tagA, betweenA = requireFreshTag(t, srv, "bob", "artifact", docA, "bob reads A between commits")
			tagB, betweenB = requireFreshTag(t, srv, "bob", "artifact", docB, "bob reads B between commits")
			return tagB
		}
		verify := func(string) {
			wantA, wantB := qmIssueMap(docA, issue.Key), qmIssueMap(docB, issue.Key)
			requireQuestionMap(t, betweenA, wantA, "A between commits")
			var changedB *questionMapAnswer
			if aFirst {
				requireQuestionMap(t, betweenB, qmIssueMap(docB, issue.Key, "q1", askID), "B before reservation")
				changedB = &betweenB
			} else {
				requireQuestionMap(t, betweenB, wantB, "B before move")
			}
			requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docA, tagA, "A after both commits", http.StatusOK, wantA, &initialA, true)
			requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", docB, tagB, "B after both commits", http.StatusOK, wantB, changedB, true)
		}
		return txMove, txReserve, between, verify
	})
}

func TestAMapOfManyCopiesTakesATag(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	db := srv.database
	handler := srv.handler

	issue := qmCreateIssue(t, handler, db, "MANY17", "17 copies", "# Spec")

	const numCopies = 17
	srcDocs := make([]string, numCopies)
	srcAsks := make([]string, numCopies)
	var copyMD strings.Builder
	copyMD.WriteString("# Many copies\n\n")
	for i := range numCopies {
		doc := qmNewDocument(t, handler, db, issue.Key, fmt.Sprintf("src-%d", i))
		bid := fmt.Sprintf("src%d", i)
		qmInsertVersion(t, db, doc, "# Src\n\n"+questionBlockText(bid, fmt.Sprintf("Question %d?", i)))
		askID := uuid.NewString()
		seedExec(t, db, fmt.Sprintf("src ask %d", i), `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, $3, $4::uuid, $5)
		`, askID, issue.Key, fmt.Sprintf("Question %d?", i), doc, bid)
		seedAskOpenedEvent(t, db, issue.Key, askID)
		srcDocs[i] = doc
		srcAsks[i] = askID
		copyMD.WriteString(questionBlockText(fmt.Sprintf("cp%d", i), fmt.Sprintf("Question %d?", i)))
	}

	copyDoc := qmNewDocument(t, handler, db, issue.Key, "many-copies")
	qmInsertVersion(t, db, copyDoc, copyMD.String())
	copyRef := qmArtifactRefKey(t, db, copyDoc)
	for i := range numCopies {
		bid := fmt.Sprintf("cp%d", i)
		qmSeedBlockAndCopyTuple(t, db, copyDoc, bid, "ask", copyRef+"#"+bid, srcAsks[i], true)
	}

	blockAsks := make([]string, 0, 2*numCopies)
	for i := range numCopies {
		blockAsks = append(blockAsks, fmt.Sprintf("cp%d", i), srcAsks[i])
	}
	want := qmIssueMap(copyDoc, issue.Key, blockAsks...)
	tag, body := requireFreshTag(t, srv, "alice", "artifact", copyDoc, "17 copies map")
	requireQuestionMap(t, body, want, "17 copies map")
	require304(t, srv, "alice", "artifact", copyDoc, tag, "17 copies 304")

	readTarget := readBlockAsk(t, handler, srcAsks[9])
	if r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+srcAsks[9]+"/answer", map[string]any{
		"text": "Answered #9.", "expected_edited_at": readTarget.EditedAt,
	}, "alice"); r.Code != http.StatusOK {
		t.Fatalf("answer source ask #9: status=%d body=%s", r.Code, r.Body.String())
	}
	requireInvalidatedMatchesNoTag(t, srv, "alice", "artifact", copyDoc, tag, "17 copies after source ask #9 answered", http.StatusOK, want, nil, true)
}

func TestADocumentsRenameAndVisibilityInvalidateItsTag(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	db := srv.database
	handler := srv.handler

	for _, renameFirst := range []bool{true, false} {
		name := "visibility then rename"
		if renameFirst {
			name = "rename then visibility"
		}
		t.Run(name, func(t *testing.T) {
			issue := qmCreateIssue(t, handler, db, "RENVIS", name, "# Spec")
			doc := qmNewDocument(t, handler, db, issue.Key, "doc")
			qmInsertVersion(t, db, doc, "# Doc\n\n"+questionBlockText("q1", "Q?"))
			askID := uuid.NewString()
			seedExec(t, db, "ask", `insert into asks (id, issue_key, author, question, block_artifact_id, block_id) values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, 'q1')`, askID, issue.Key, doc)

			visible := qmIssueMap(doc, issue.Key, "q1", askID)
			hidden := qmIssueMap(doc, issue.Key)
			if renameFirst {
				tag1, before := requireFreshTag(t, srv, "bob", "artifact", doc, "bob before rename")
				requireQuestionMap(t, before, visible, "bob before rename")
				seedExec(t, db, "raw rename", `update artifacts set slug = $1 where id = $2::uuid`, "ren-"+uuid.NewString()[:8], doc)
				tag2 := requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", doc, tag1, "after rename", http.StatusOK, visible, nil, true)
				newRef := qmArtifactRefKey(t, db, doc)
				qmSetNodeVisibility(t, db, graphstore.KindArtifact, newRef, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
				requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", doc, tag2, "after visibility reserved", http.StatusOK, hidden, &before, false)
			} else {
				tag1, before := requireFreshTag(t, srv, "bob", "artifact", doc, "bob before visibility")
				requireQuestionMap(t, before, visible, "bob before visibility")
				origRef := qmArtifactRefKey(t, db, doc)
				qmSetNodeVisibility(t, db, graphstore.KindArtifact, origRef, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
				requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", doc, tag1, "after visibility reserved", http.StatusOK, hidden, &before, false)
				seedExec(t, db, "raw rename", `update artifacts set slug = $1 where id = $2::uuid`, "ren-"+uuid.NewString()[:8], doc)
				requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", doc, tag1, "after raw rename leaves the reserved address", http.StatusOK, visible, &hidden, true)
			}
		})
	}
}

func TestAHiddenDocumentsQuestionMapAnswersAsAMissingOnesDoes(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	db := srv.database
	handler := srv.handler

	answer := func(id string, tags ...string) string {
		t.Helper()
		res, _ := srv.poll(t, "bob", "artifact", id, tags...)
		body := strings.ReplaceAll(strings.TrimSpace(res.Body.String()), id, "<id>")
		return fmt.Sprintf("%d %s etag=%q cache-control=%q vary=%q",
			res.Code, body, res.Header().Get("ETag"), res.Header().Get("Cache-Control"), res.Header().Values("Vary"))
	}
	const emptyUntagged = `200 {"document":"<id>","questions":[]} etag="" cache-control="" `
	askOn := func(t *testing.T, issueKey, doc, blockID string) string {
		t.Helper()
		id := uuid.NewString()
		seedExec(t, db, "the ask of "+blockID, `
			insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
			values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Hidden?', $3::uuid, $4)
		`, id, issueKey, doc, blockID)
		return id
	}

	issue := qmCreateIssue(t, handler, db, "HIDE", "Hidden map", "# Spec")
	doc := qmNewDocument(t, handler, db, issue.Key, "hidden")
	qmInsertVersion(t, db, doc, "# Hidden\n\n"+questionBlockText("hq1", "Hidden?"))
	firstAsk := askOn(t, issue.Key, doc, "hq1")
	refKey := qmArtifactRefKey(t, db, doc)
	missing := uuid.NewString()

	missingAnswer := answer(missing)
	if !strings.HasPrefix(missingAnswer, emptyUntagged) {
		t.Fatalf("bob's read of a document no row holds answers %s, want %s and the route's headers", missingAnswer, emptyUntagged)
	}
	visibleTag, visible := requireFreshTag(t, srv, "bob", "artifact", doc, "bob while he may see the document")
	if len(visible.Questions) != 1 || visible.Questions[0].Ask != firstAsk {
		t.Fatalf("control: bob reads %+v while he may see the document, want hq1's ask %s", visible, firstAsk)
	}

	qmSetNodeVisibility(t, db, graphstore.KindArtifact, refKey, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
	if got := answer(doc); got != missingAnswer {
		t.Errorf("bob's read of the hidden document answers %s, want %s, as a document no row holds answers", got, missingAnswer)
	}
	if got := answer(doc, visibleTag); got != missingAnswer {
		t.Errorf("bob's read of the hidden document with the tag he took while he could see it answers %s, want %s", got, missingAnswer)
	}
	if _, own := requireFreshTag(t, srv, "alice", "artifact", doc, "alice reads the document hidden from bob"); len(own.Questions) != 1 {
		t.Errorf("control: alice reads %+v of the document hidden from bob, want hq1's ask", own)
	}

	qmInsertVersion(t, db, doc, "# Hidden v2\n\n"+questionBlockText("hq1", "Hidden?")+"\n"+questionBlockText("hq2", "Hidden?"))
	askOn(t, issue.Key, doc, "hq2")
	if got := answer(doc); got != missingAnswer {
		t.Errorf("bob's read of the hidden document after it changed answers %s, want %s, as a document no row holds answers", got, missingAnswer)
	}
	if got := answer(doc, visibleTag); got != missingAnswer {
		t.Errorf("bob's read of the changed hidden document with his old tag answers %s, want %s", got, missingAnswer)
	}
	if got := answer(missing); got != missingAnswer {
		t.Errorf("bob's read of a document no row holds answers %s after the hidden one changed, want %s", got, missingAnswer)
	}

	qmSetNodeVisibility(t, db, graphstore.KindArtifact, refKey, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
	shownTag, shown := requireFreshTag(t, srv, "bob", "artifact", doc, "bob once he may see the document again")
	if len(shown.Questions) != 2 {
		t.Fatalf("bob reads %+v once he may see the document again, want hq1 and hq2", shown)
	}
	require304(t, srv, "bob", "artifact", doc, shownTag, "bob's tag once he may see the document again")
	if res, _ := srv.poll(t, "bob", "artifact", doc, visibleTag); res.Code != http.StatusOK || res.Header().Get("ETag") == "" {
		t.Errorf("bob's tag from before the document was hidden: status=%d ETag=%q, want 200 with a fresh ETag", res.Code, res.Header().Get("ETag"))
	}

	requireNotFound := func(t *testing.T, kind, id, what string, tags ...string) {
		t.Helper()
		res, _ := srv.poll(t, "bob", kind, id, tags...)
		if code := responseCode(t, res); res.Code != http.StatusNotFound || code != "NOT_FOUND" {
			t.Errorf("%s: status=%d code=%q body=%s, want 404 NOT_FOUND", what, res.Code, code, res.Body.String())
		}
		if got := res.Header().Get("ETag"); got != "" {
			t.Errorf("%s: ETag=%q, want none", what, got)
		}
		if got := res.Header().Get("Cache-Control"); got != "" {
			t.Errorf("%s: Cache-Control=%q, want none", what, got)
		}
	}

	for _, kind := range []string{"ask", "comment", "message"} {
		t.Run(kind, func(t *testing.T) {
			owner := qmCreateIssue(t, handler, db, "HIDE", "Hidden "+kind+" map", "# Spec")
			spec := owner.PrimaryArtifactID
			qmInsertVersion(t, db, spec, "# Hidden spec\n\n"+questionBlockText("sq1", "Hidden?"))
			specAsk := askOn(t, owner.Key, spec, "sq1")
			var source string
			switch kind {
			case "ask":
				source = specAsk
			case "comment":
				source = replyChain(t, db, owner.Key, spec, 0)[0]
			case "message":
				source = uuid.NewString()
				seedExec(t, db, "a message of the issue", `
					insert into messages (id, issue_key, author, body)
					values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'About the spec')
				`, source, owner.Key)
			}
			specRef := qmArtifactRefKey(t, db, spec)

			visibleTag, visible := requireFreshTag(t, srv, "bob", kind, source, "bob's "+kind+" while he may see the spec")
			if visible.Document != spec || len(visible.Questions) != 1 || visible.Questions[0].Ask != specAsk {
				t.Fatalf("control: bob reads %+v of the %s while he may see the spec, want spec %s with sq1's ask %s", visible, kind, spec, specAsk)
			}
			require304(t, srv, "bob", kind, source, visibleTag, "bob's "+kind+" tag while he may see the spec")

			qmSetNodeVisibility(t, db, graphstore.KindArtifact, specRef, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
			requireNotFound(t, kind, source, "bob's read of the "+kind+" once its spec is hidden")
			requireNotFound(t, kind, source, "bob's read of the "+kind+" once its spec is hidden, with the tag he took while he could see it", visibleTag)
			if _, own := requireFreshTag(t, srv, "alice", kind, source, "alice reads the "+kind+" whose spec is hidden from bob"); len(own.Questions) != 1 {
				t.Errorf("control: alice reads %+v of the %s whose spec is hidden from bob, want sq1's ask", own, kind)
			}

			qmInsertVersion(t, db, spec, "# Hidden spec v2\n\n"+questionBlockText("sq1", "Hidden?")+"\n"+questionBlockText("sq2", "Hidden?"))
			askOn(t, owner.Key, spec, "sq2")
			requireNotFound(t, kind, source, "bob's read of the "+kind+" after its hidden spec changed")
			requireNotFound(t, kind, source, "bob's read of the "+kind+" after its hidden spec changed, with his old tag", visibleTag)

			qmSetNodeVisibility(t, db, graphstore.KindArtifact, specRef, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
			shownTag, shown := requireFreshTag(t, srv, "bob", kind, source, "bob's "+kind+" once he may see the spec again")
			if shown.Document != spec || len(shown.Questions) != 2 {
				t.Fatalf("bob reads %+v of the %s once he may see the spec again, want spec %s with sq1 and sq2", shown, kind, spec)
			}
			require304(t, srv, "bob", kind, source, shownTag, "bob's "+kind+" tag once he may see the spec again")
			if res, _ := srv.poll(t, "bob", kind, source, visibleTag); res.Code != http.StatusOK || res.Header().Get("ETag") == "" {
				t.Errorf("bob's %s tag from before the spec was hidden: status=%d ETag=%q, want 200 with a fresh ETag", kind, res.Code, res.Header().Get("ETag"))
			}
		})
	}
}

func qmSeedBlockAsk(t *testing.T, db *store.Store, issueKey, doc, blockID string) string {
	t.Helper()
	id := uuid.NewString()
	seedExec(t, db, "the ask of "+blockID, `
		insert into asks (id, issue_key, author, question, block_artifact_id, block_id)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}'::jsonb, 'Q?', $3::uuid, $4)
	`, id, issueKey, doc, blockID)
	return id
}

func qmSeedCopy(t *testing.T, handler http.Handler, db *store.Store, issueKey, sourceAsk string) string {
	t.Helper()
	doc := qmNewDocument(t, handler, db, issueKey, "copy")
	qmInsertVersion(t, db, doc, "# Copy\n\n"+questionBlockText("cq1", "Q?"))
	qmSeedBlockAndCopyTuple(t, db, doc, "cq1", "ask", qmArtifactRefKey(t, db, doc)+"#cq1", sourceAsk, true)
	return doc
}

func qmMakePrivate(t *testing.T, db *store.Store, project string) {
	t.Helper()
	seedExec(t, db, "make "+project+" private", `update projects set visibility = 'private', owner = 'alice' where key = $1`, project)
}

func qmListBob(t *testing.T, db *store.Store, project string) {
	t.Helper()
	seedExec(t, db, "list bob on "+project, `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', 'bob', '{"kind":"user","id":"alice"}'::jsonb)
	`, project)
}

func qmUnlistBob(t *testing.T, db *store.Store, project string) {
	t.Helper()
	seedExec(t, db, "take bob off "+project, `delete from project_access where project_key = $1 and principal = 'bob'`, project)
}

func TestAQuestionMapIsSealedOnlyWhereNoSourceMayBeHidden(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	db, handler := srv.database, srv.handler
	issue := qmCreateIssue(t, handler, db, "QSEAL", "Maps", "# Spec")
	qmCreateIssue(t, handler, db, "QAPART", "Unrelated", "# Unrelated")

	own := qmNewDocument(t, handler, db, issue.Key, "own")
	qmInsertVersion(t, db, own, "# Own\n\n"+questionBlockText("oq1", "Q?"))
	copied := qmSeedCopy(t, handler, db, issue.Key, qmSeedBlockAsk(t, db, issue.Key, own, "oq1"))
	unanswered := qmNewDocument(t, handler, db, issue.Key, "unanswered")
	qmInsertVersion(t, db, unanswered, "# Unanswered\n\n"+questionBlockText("uq1", "Q?"))

	requireTag := func(login, doc string, sealed bool, questions int, what string) string {
		t.Helper()
		tag, answer := requireFreshTag(t, srv, login, "artifact", doc, what)
		if got := strings.HasPrefix(tag, `"`+questionMapETagPrefix); got != sealed {
			t.Errorf("%s: %s's tag %s is sealed=%t, want %t", what, login, tag, got, sealed)
		}
		if len(answer.Questions) != questions {
			t.Errorf("%s: %s reads %+v, want %d questions", what, login, answer, questions)
		}
		require304(t, srv, login, "artifact", doc, tag, what)
		return tag
	}

	publicOwn, publicCopy := map[string]string{}, map[string]string{}
	for _, login := range []string{"alice", "bob"} {
		publicOwn[login] = requireTag(login, own, true, 1, "own questions, nothing private")
		publicCopy[login] = requireTag(login, copied, true, 1, "an answered copy, nothing private")
		requireTag(login, unanswered, true, 0, "an unanswered block, nothing private")
	}
	if _, statements := srv.poll(t, "bob", "artifact", own, publicOwn["bob"]); len(slices.DeleteFunc(statements, func(sent storetest.SentStatement) bool {
		return isViewerResolve(sent.SQL)
	})) != 1 {
		t.Errorf("a sealed 304 sent more or less than its one revision statement")
	}

	qmMakePrivate(t, db, "QAPART")
	require304(t, srv, "alice", "artifact", own, publicOwn["alice"], "the owner's own questions beside an unrelated private project")
	require304(t, srv, "alice", "artifact", copied, publicCopy["alice"], "the owner's copy beside an unrelated private project")
	requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", copied, publicCopy["bob"], "bob's sealed copy tag from before a project was private")
	requireTag("bob", own, true, 1, "own questions beside an unrelated private project")
	requireTag("bob", copied, false, 1, "an answered copy beside an unrelated private project")
	requireTag("alice", unanswered, true, 0, "an unanswered block beside a private project of its reader")
	requireTag("bob", unanswered, false, 0, "an unanswered block beside an unrelated private project")
}

func TestAReaderWhoLosesACopysSourceProjectReadsTheMapWithoutTheCopy(t *testing.T) {
	t.Parallel()
	for _, held := range []struct {
		name          string
		sealed        bool
		prepare, lose func(*testing.T, *store.Store, string)
	}{
		{"by a sealed tag", true, func(*testing.T, *store.Store, string) {}, qmMakePrivate},
		{"by a tag of the body", false, func(t *testing.T, db *store.Store, project string) {
			qmMakePrivate(t, db, project)
			qmListBob(t, db, project)
		}, qmUnlistBob},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			srv := newConditionalQuestionMapServer(t, testServerOptions{})
			db, handler := srv.database, srv.handler
			source := qmCreateIssue(t, handler, db, "QFROM", "Source", "# Source")
			qmInsertVersion(t, db, source.PrimaryArtifactID, "# Source\n\n"+questionBlockText("sq1", "Q?"))
			sourceAsk := qmSeedBlockAsk(t, db, source.Key, source.PrimaryArtifactID, "sq1")
			if !held.sealed {
				qmCreateIssue(t, handler, db, "QHIDDEN", "Hidden from bob", "# Hidden")
				qmMakePrivate(t, db, "QHIDDEN")
			}
			copied := qmSeedCopy(t, handler, db, qmCreateIssue(t, handler, db, "QINTO", "Copy", "# Copy").Key, sourceAsk)

			held.prepare(t, db, "QFROM")
			tag, before := requireFreshTag(t, srv, "bob", "artifact", copied, "bob while he sees the source project")
			if got := strings.HasPrefix(tag, `"`+questionMapETagPrefix); got != held.sealed {
				t.Fatalf("bob's tag %s is sealed=%t, want %t", tag, got, held.sealed)
			}
			if len(before.Questions) != 1 || before.Questions[0].Ask != sourceAsk {
				t.Fatalf("bob while he sees the source project reads %+v, want the copy of %s", before, sourceAsk)
			}

			held.lose(t, db, "QFROM")
			requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", copied, tag, "bob after he lost the source project")
			res, _ := srv.poll(t, "bob", "artifact", copied)
			if after := decodeBody[questionMapAnswer](t, res); res.Code != http.StatusOK || len(after.Questions) != 0 {
				t.Fatalf("bob after he lost the source project reads %d %+v, want 200 without the copy", res.Code, after)
			}
			if _, owner := requireFreshTag(t, srv, "alice", "artifact", copied, "the source project's owner"); len(owner.Questions) != 1 {
				t.Fatalf("the source project's owner reads %+v, want the copy", owner)
			}
		})
	}
}

func TestAChangedGrantRefusesTheSealedTagOfOwnQuestions(t *testing.T) {
	t.Parallel()
	srv := newConditionalQuestionMapServer(t, testServerOptions{})
	db, handler := srv.database, srv.handler
	issue := qmCreateIssue(t, handler, db, "QGRANT", "Own questions", "# Spec")
	qmCreateIssue(t, handler, db, "QOTHER", "Granted", "# Granted")
	qmInsertVersion(t, db, issue.PrimaryArtifactID, "# Spec\n\n"+questionBlockText("q1", "Q?"))
	qmSeedBlockAsk(t, db, issue.Key, issue.PrimaryArtifactID, "q1")
	qmMakePrivate(t, db, "QOTHER")

	tag, _ := requireFreshTag(t, srv, "bob", "artifact", issue.PrimaryArtifactID, "bob before the grant")
	if !strings.HasPrefix(tag, `"`+questionMapETagPrefix) {
		t.Fatalf("bob's tag of a document with its own questions alone is %s, want a sealed one", tag)
	}
	require304(t, srv, "bob", "artifact", issue.PrimaryArtifactID, tag, "bob before the grant")
	qmListBob(t, db, "QOTHER")
	tag = requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", issue.PrimaryArtifactID, tag, "bob once he is granted another project")
	qmUnlistBob(t, db, "QOTHER")
	requireInvalidatedMatchesNoTag(t, srv, "bob", "artifact", issue.PrimaryArtifactID, tag, "bob once the grant is gone")
}

package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

type threadCorpus struct {
	ask, issue, artifact, comment string
	oneKind, bothKinds            string
	samples                       []roundTripSample
}

type roundTripSeedItem struct {
	name    string
	written [][]string
	tokens  func(i int) []string
	reads   [][]string
}

type roundTripSeed struct {
	n, handled, agentCount int
	prefix, heavy          string
	heavyComments, askID   string
	c                      threadCorpus
	items                  []roundTripSeedItem
	copies                 map[string][]roundTripUnit
}

var roundTripCorpusParts = []func(t *testing.T, handler http.Handler, served *server, database *store.Store, n int){
	func(t *testing.T, handler http.Handler, served *server, database *store.Store, n int) {
		seed := newRoundTripSeed(t, handler, served, database, n)
		seed.copyKinds(t, database, "ask reply", "backlink", "comment reply")
		copyRoundTripRewordings(t, database, seed.askID, seed.handled, n, func(i int) string { return seed.body("wording", i) })
		seed.analyze(t, database)
		roundTripSeeds[n] = seed
	},
	func(t *testing.T, handler http.Handler, served *server, database *store.Store, n int) {
		seed := roundTripSeedOf(t, n)
		seed.secondPart(t, handler, database)
		awaitBackgroundWrites(t, served)
		seed.analyze(t, database)
	},
	func(t *testing.T, handler http.Handler, _ *server, database *store.Store, n int) {
		seed := roundTripSeedOf(t, n)
		seed.thirdPart(t, handler, database)
		roundTripCorpora[n] = seed.finish(t, handler, database)
	},
}

var roundTripSeeds = map[int]*roundTripSeed{}

func roundTripSeedOf(t *testing.T, n int) *roundTripSeed {
	t.Helper()
	seed, seeded := roundTripSeeds[n]
	if !seeded {
		t.Fatalf("the round-trip corpus of %d items has a template of its first part and no seed", n)
	}
	return seed
}

func (s *roundTripSeed) body(kind string, index int) string {
	return fmt.Sprintf("%s %s %04d", s.prefix, kind, index)
}

func newRoundTripSeed(t *testing.T, handler http.Handler, served *server, database *store.Store, n int) *roundTripSeed {
	t.Helper()
	s := &roundTripSeed{n: n, prefix: uuid.NewString(), copies: map[string][]roundTripUnit{}}
	body := s.body
	s.heavy = createInteractionIssue(t, handler, "RHEAVY", "One long ask thread", "Scale fixture.\n\nUnpinned fixture.\n").Key
	issue := createInteractionIssue(t, handler, "RINB", "Open asks assigned to the reader", "Scale fixture.").Key
	assignIssue(t, handler, issue, "alice")
	artifact := createProjectDocument(t, handler, "RHEAVY", "Document with its own asks", "Separate from the issue.\n")
	s.c = threadCorpus{issue: issue, artifact: artifact.ID}
	seedDocumentAskAlone(t, handler, body("document ask alone", 0))
	ask := createPartAsk(t, handler, s.heavy, body("question", 0), map[string]string{"label": "Yes"})
	s.askID, s.c.ask = ask.ID, ask.ID
	s.heavyComments = "/api/v1/issues/" + s.heavy + "/comments"
	issueComments := "/api/v1/issues/" + issue + "/comments"
	artifactPath := "/api/v1/artifacts/" + artifact.ID
	comment := createThreadComment(t, handler, s.heavy, map[string]any{"body": body("root", 0)}, "bob")
	s.c.comment = comment.ID
	block, _ := commentBlockLayout(t, database, comment.ID)
	if block == "" {
		t.Fatal("the comment thread root has no indexed block")
	}
	s.items = []roundTripSeedItem{
		{name: "ask reply", tokens: func(i int) []string { return []string{body("ask reply", i), body("wording", i-1)} }, reads: [][]string{roundTripCommentReads}},
		{name: "backlink", tokens: func(i int) []string { return []string{body("backlink", i)} }, reads: [][]string{roundTripCommentReads}},
		{name: "comment reply", tokens: func(i int) []string { return []string{body("comment reply", i)} }, reads: [][]string{roundTripCommentReads}},
		{name: "issue ask", tokens: func(i int) []string {
			return []string{body("issue ask", i), body("issue reply", 2*i), body("issue reply", 2*i+1)}
		}, reads: [][]string{roundTripAskReads, roundTripCommentReads, roundTripCommentReads}},
		{name: "document ask", tokens: func(i int) []string { return []string{body("artifact ask", i), body("artifact reply", i)} },
			reads: [][]string{roundTripAskReads, roundTripCommentReads}},
	}
	s.handled = min(n, roundTripHandlerItems)
	for i := range s.handled {
		askReply := sessionComment(t, handler, s.heavyComments, map[string]any{"body": body("ask reply", i), "ask_id": ask.ID})
		rewordRoundTripAsk(t, handler, ask.ID, body("wording", i))
		backlink := createThreadComment(t, handler, s.heavy, map[string]any{
			"body": body("backlink", i) + " dispatch://" + s.heavy + "/ask/" + ask.ID,
		}, "bob")
		reply := map[string]any{"body": body("comment reply", i), "reply_to": comment.ID}
		if n > 1 {
			reply["reply_to_block"] = "b1"
		}
		commentReply := createThreadComment(t, handler, s.heavy, reply, "bob")

		listedAsk, documentAskBody := map[string]any{"question": body("issue ask", i), "actor": sessionActor()}, map[string]any{"question": body("artifact ask", i), "actor": sessionActor()}
		if i == 0 {
			listedAsk["anchor"] = map[string]any{"artifact": "spec", "quote": "Scale fixture."}
			documentAskBody["anchor"] = map[string]any{"artifact": artifact.ID, "quote": "Separate from the issue."}
		}
		listed := createRoundTripAsk(t, handler, "/api/v1/issues/"+issue+"/asks", listedAsk)
		issueAsk := []string{listed}
		for side := range 2 {
			issueAsk = append(issueAsk, sessionComment(t, handler, issueComments, map[string]any{"body": body("issue reply", 2*i+side), "ask_id": listed}).ID)
		}
		documentAsk := createRoundTripAsk(t, handler, artifactPath+"/asks", documentAskBody)
		documentReply := sessionComment(t, handler, artifactPath+"/comments", map[string]any{
			"body": body("artifact reply", i), "ask_id": documentAsk,
		})
		for k, ids := range [][]string{{askReply.ID}, {backlink.ID}, {commentReply.ID}, issueAsk, {documentAsk, documentReply.ID}} {
			s.items[k].written = append(s.items[k].written, ids)
		}
	}
	awaitBackgroundWrites(t, served)
	return s
}

func (s *roundTripSeed) copyKinds(t *testing.T, database *store.Store, names ...string) {
	t.Helper()
	for _, kind := range s.items {
		if slices.Contains(names, kind.name) {
			source := roundTripUnit{ids: kind.written[s.handled-1], tokens: kind.tokens(s.handled - 1)}
			s.copies[kind.name] = copyRoundTripUnit(t, database, source, s.handled, s.n, kind.tokens)
		}
	}
}

func (s *roundTripSeed) analyze(t *testing.T, database *store.Store) {
	t.Helper()
	if s.n == s.handled {
		return
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "analyze"); err != nil {
		t.Fatalf("analyze the corpus of %d items: %v", s.n, err)
	}
}

func (s *roundTripSeed) secondPart(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	n, body := s.n, s.body
	s.copyKinds(t, database, "issue ask", "document ask")
	if n > 1 {
		anchor := createThreadComment(t, handler, s.heavy, map[string]any{
			"body": body("anchor fixture", 0), "anchor": map[string]any{"artifact": "spec", "quote": "Scale fixture."},
		}, "bob").Anchor
		if anchor == nil || anchorNamesNoBlock(anchor) {
			t.Fatalf("anchor fixture has no block: %+v", anchor)
		}
		unpinned := createThreadComment(t, handler, s.heavy, map[string]any{
			"body": body("unpinned anchor fixture", 0), "anchor": map[string]any{"artifact": "spec", "quote": "Scale fixture. Unpinned fixture."},
		}, "bob").Anchor
		if unpinned == nil || unpinned.Orphaned || !anchorNamesNoBlock(unpinned) {
			t.Fatalf("cross-block anchor fixture is not live and unpinned: %+v", unpinned)
		}
		for _, kind := range []string{"ask reply", "comment reply"} {
			var replies [3]string
			for i := range replies {
				replies[i] = s.copies[kind][i].ids[0]
			}
			seedRoundTripOmissionReplies(t, database, replies, anchor, unpinned)
		}
	}
}

func (s *roundTripSeed) thirdPart(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	n, body := s.n, s.body
	personalThreads := &dismissedScaleShape{database: database, issue: s.heavy}
	dismissedScaleCommentPairs(t, personalThreads, s.prefix+" personal", n-1, 2)
	if n > 1 {
		dismissedScaleMessagePairs(t, personalThreads, s.prefix+" direct", n, 2)
		s.agentCount = n
	}
	answerText := func(i int) string { return body("answer", i%100) }
	answerRoundTripAsk(t, handler, s.askID, 0, s.handled, answerText)
	copyRoundTripAnswers(t, database, s.askID, s.handled, n, answerText)
}

func (s *roundTripSeed) finish(t *testing.T, handler http.Handler, database *store.Store) threadCorpus {
	t.Helper()
	n, body, c := s.n, s.body, s.c
	personal := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+s.heavy+"/asks", map[string]any{
		"question": body("personal ask", 0), "anchor": map[string]any{"artifact": "spec", "quote": "Scale fixture."},
	}, "alice")
	personalID := requireAnchoredRoundTripAsk(t, personal)
	sessionComment(t, handler, s.heavyComments, map[string]any{"body": body("personal clarification", 0), "ask_id": personalID})
	answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+personalID+"/answer", map[string]any{"text": body("personal answer", 0)}, "bob")
	requireRoundTripSeedResponse(t, answered, http.StatusOK, "answer Alice's ask")

	c.oneKind = seedRoundTripBlockKinds(t, handler, s.heavy, body("one kind", 0), false)
	c.bothKinds = seedRoundTripBlockKinds(t, handler, s.heavy, body("both kinds", 0), true)
	seedFailedRoundTripDeliveries(t, database)
	if n > s.handled {
		s.analyze(t, database)
		for _, kind := range s.items {
			for at, reads := range kind.reads {
				label := kind.name
				if at > 0 {
					label += fmt.Sprintf(" (its item %d)", at+1)
				}
				c.samples = append(c.samples, roundTripSample{label: label, handler: kind.written[roundTripHandlerSample][at], bulk: s.copies[kind.name][len(s.copies[kind.name])-1].ids[at], reads: reads})
			}
		}
		c.samples = append(c.samples,
			roundTripSample{label: "rewording", kind: roundTripRewording,
				handler: roundTripEventOf(t, database, "ask.edited", s.askID, roundTripHandlerSample), bulk: roundTripEventOf(t, database, "ask.edited", s.askID, n-2)},
			roundTripSample{label: "answer", kind: roundTripAnswer,
				handler: roundTripEventOf(t, database, "ask.answered", s.askID, roundTripHandlerSample), bulk: roundTripEventOf(t, database, "ask.answered", s.askID, n-2)})
	}

	read, comments := requireRoundTripCorpusHolds(t, handler, c, n, func(path string) string { return path })
	requireRoundTripOmissionReplies(t, "ask", read.Replies, n)
	if read.Ask.ReferencedByCount == nil {
		t.Fatal("long ask returned no backlink count")
	}
	requireSeedCount(t, "long-ask backlinks", *read.Ask.ReferencedByCount, n)
	if n == 1000 {
		texts := map[string]bool{}
		for _, reply := range read.Replies {
			texts[reply.Body] = true
		}
		for _, edit := range read.Edits {
			texts[edit.Previous.Question] = true
		}
		for _, answer := range read.Answers {
			if answer.Text != nil {
				texts[*answer.Text] = true
			}
		}
		requireSeedCount(t, "distinct reply, rewording and answer texts", len(texts), 2100)
	}
	answers := roundTripSeedRead[struct{ Total int }](t, handler, "/api/v1/me/answers")
	requireSeedCount(t, "long-ask answers on the answer list", answers.Total, n)
	requireRoundTripOmissionReplies(t, "comment", comments.Replies, n)
	if n > 1 && comments.Replies[0].ReplyBlock == nil {
		t.Fatal("comment reply answered no block")
	}
	readReplies := getMyReplies(t, handler, "alice", "?kind=reply,agent")
	kinds := map[string]int{}
	for _, thread := range readReplies.Rows {
		if thread.Kind == "agent" {
			kinds["agent"]++
		} else {
			kinds["reply"]++
		}
	}
	requireSeedCount(t, "personal reply threads", kinds["reply"], n)
	requireSeedCount(t, "personal agent threads", kinds["agent"], s.agentCount)
	return c
}

func requireRoundTripCorpusHolds(t *testing.T, handler http.Handler, c threadCorpus, n int, at func(path string) string) (askRead, commentRead) {
	t.Helper()
	read := roundTripSeedRead[askRead](t, handler, at("/api/v1/asks/"+c.ask))
	requireSeedCount(t, "long-ask replies", len(read.Replies), n)
	requireSeedCount(t, "long-ask edits", len(read.Edits), n)
	requireSeedCount(t, "long-ask answers", len(read.Answers), n)
	requireRoundTripListedAsksHold(t, handler, c, n, at)
	comments := roundTripSeedRead[commentRead](t, handler, at("/api/v1/comments/"+c.comment))
	requireSeedCount(t, "comment thread replies", len(comments.Replies), n)
	for _, reply := range slices.Concat(read.Replies, comments.Replies) {
		if len(reply.Deliveries) != 1 || reply.Deliveries[0].FirstTriedAt == nil || reply.Deliveries[0].StoppedAt == nil {
			t.Fatalf("reply %s holds the deliveries %+v, want one that failed, with the times of its first try and its end", reply.ID, reply.Deliveries)
		}
	}
	requireRoundTripInboxHolds(t, handler, n, at)
	return read, comments
}

const failedRoundTripDeliveries = `
	with replies as (
		select c.id, c.issue_key, case when c.issue_key is null then c.artifact_id end as artifact_id, c.ask_id,
			coalesce(i.last_seq, a.last_seq) as last_seq
		from comments c
		left join issues i on i.key = c.issue_key
		left join artifacts a on a.id = c.artifact_id
		where c.ask_id is not null or c.reply_to is not null
	), attempts as (
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, error)
		select id, 'session:s-refuses', 1, 'btw', 'failed', 'The session refused it.' from replies
	), intents as (
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id,
			state, attempt_count, first_tried_at, settled_at)
		select 'comment', id, 'session:s-refuses', 1, 's-refuses', 'mention', 'btw', 'round-trip:' || id, 'failed', 1, now(), now()
		from replies
	)
	insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, published_at)
	select issue_key, artifact_id, last_seq + row_number() over (partition by issue_key, artifact_id order by id),
		'comment.delivery', '{"kind":"user","id":"alice"}', jsonb_build_object('comment_id', id, 'ask_id', ask_id,
			'target', 'session:s-refuses', 'attempt', 1, 'delivery', 'btw', 'session_id', null, 'state', 'failed',
			'error', 'The session refused it.', 'reply_id', null), false, now()
	from replies
	returning coalesce('issue_key=' || issue_key, 'artifact_id=' || artifact_id)`

func seedFailedRoundTripDeliveries(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, failedRoundTripDeliveries)
		if err != nil {
			return err
		}
		owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		slices.Sort(owners)
		for _, owner := range slices.Compact(owners) {
			column, id, _ := strings.Cut(owner, "=")
			if _, err := tx.Exec(ctx, roundTripOwners[column].settle, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed a failed delivery of each reply: %v", err)
	}
}

func requireRoundTripListedAsksHold(t *testing.T, handler http.Handler, c threadCorpus, n int, at func(path string) string) {
	t.Helper()
	listed := roundTripSeedRead[[]issueAskRow](t, handler, at("/api/v1/issues/"+c.issue+"/asks?thread=1"))
	requireSeedCount(t, "issue asks", len(listed), n)
	for _, ask := range listed {
		if ask.Thread == nil {
			t.Fatalf("issue ask %s has no thread", ask.ID)
		}
		requireSeedCount(t, "replies in issue ask "+ask.ID, len(ask.Thread.Replies), 2)
	}
	document := roundTripSeedRead[[]model.Ask](t, handler, at("/api/v1/artifacts/"+c.artifact+"/asks"))
	requireSeedCount(t, "unlinked document asks", len(document), n)
}

func requireRoundTripInboxHolds(t *testing.T, handler http.Handler, n int, at func(path string) string) {
	t.Helper()
	inbox := roundTripSeedRead[[]inboxAsk](t, handler, at("/api/v1/inbox?project=RINB"))
	requireSeedCount(t, "open Inbox asks", len(inbox), n)
	for _, ask := range inbox {
		requireSeedCount(t, "replies in Inbox ask "+ask.ID, len(ask.Thread.Replies), 2)
	}
}

func seedDocumentAskAlone(t *testing.T, handler http.Handler, question string) {
	t.Helper()
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "RDOC", "name": "RDOC project"}, "alice")
	requireRoundTripSeedResponse(t, project, http.StatusCreated, "create the project of a document ask alone")
	document := createProjectDocument(t, handler, "RDOC", "Document with an ask alone", "No issue.\n")
	createRoundTripAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": question, "actor": sessionActor(), "anchor": map[string]any{"artifact": document.ID, "quote": "No issue."},
	})
	inbox := roundTripSeedRead[[]inboxAsk](t, handler, "/api/v1/inbox?project=RDOC")
	requireSeedCount(t, "RDOC Inbox asks", len(inbox), 1)
	if inbox[0].Issue != nil || len(inbox[0].Thread.Replies) != 0 {
		t.Fatalf("RDOC's Inbox ask has issue %+v and %d replies, want none of either", inbox[0].Issue, len(inbox[0].Thread.Replies))
	}
}

func createRoundTripAsk(t *testing.T, handler http.Handler, path string, ask map[string]any) string {
	t.Helper()
	created := sessionRequest(t, handler, http.MethodPost, path, ask)
	if ask["anchor"] != nil {
		return requireAnchoredRoundTripAsk(t, created)
	}
	requireRoundTripSeedResponse(t, created, http.StatusCreated, "open an ask on "+path)
	return decodeBody[model.Ask](t, created).ID
}

func requireAnchoredRoundTripAsk(t *testing.T, created *httptest.ResponseRecorder) string {
	t.Helper()
	requireRoundTripSeedResponse(t, created, http.StatusCreated, "open an anchored ask")
	ask := decodeBody[model.Ask](t, created)
	if ask.Anchor == nil || anchorNamesNoBlock(ask.Anchor) {
		t.Fatalf("the anchored ask %s names no block: %+v", ask.ID, ask.Anchor)
	}
	return ask.ID
}

func seedRoundTripOmissionReplies(t *testing.T, database *store.Store, ids [3]string, anchor, unpinned *model.Anchor) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		with replies as (
			update comments
			set anchor = case id when $1 then $4::jsonb when $2 then $5::jsonb else anchor end,
			    body = case id when $3 then '' else body end
			where id in ($1, $2, $3)
			returning id, anchor, body
		)
		update events e
		set payload = e.payload || jsonb_build_object('anchor', r.anchor, 'body', r.body)
		from replies r
		where e.type = 'comment.created' and e.payload->>'id' = r.id::text
	`, ids[0], ids[1], ids[2], anchor, unpinned)
	if err != nil {
		t.Fatalf("seed comment omission inputs: %v", err)
	}
	requireSeedCount(t, "comment omission input events", int(tag.RowsAffected()), len(ids))
}

func requireRoundTripOmissionReplies(t *testing.T, thread string, replies []shapedComment, n int) {
	t.Helper()
	var pinned, unpinned, emptied int
	for _, reply := range replies {
		if reply.Anchor != nil && !reply.Anchor.Orphaned {
			if anchorNamesNoBlock(reply.Anchor) {
				unpinned++
			} else {
				pinned++
			}
		}
		if reply.Body == "" && reply.DeletedAt == nil {
			emptied++
		}
	}
	want := 0
	if n > 1 {
		want = 1
	}
	requireSeedCount(t, thread+" replies with pinned anchors", pinned, want)
	requireSeedCount(t, thread+" replies with unpinned anchors", unpinned, want)
	requireSeedCount(t, thread+" replies with empty bodies", emptied, want)
}

func requireRoundTripSeedResponse(t *testing.T, response *httptest.ResponseRecorder, status int, doing string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", doing, response.Code, response.Body.String(), status)
	}
}

func roundTripSeedRead[T any](t *testing.T, handler http.Handler, path string) T {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	requireRoundTripSeedResponse(t, response, http.StatusOK, "seed read-back of "+path)
	return decodeBody[T](t, response)
}

func requireSeedCount(t *testing.T, name string, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("seed read-back of %s = %d, want %d", name, got, want)
	}
}

func rewordRoundTripAsk(t *testing.T, handler http.Handler, askID, question string) {
	t.Helper()
	edited := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{"question": question, "actor": sessionActor()})
	requireRoundTripSeedResponse(t, edited, http.StatusOK, "reword ask "+askID)
}

func answerRoundTripAsk(t *testing.T, handler http.Handler, askID string, from, to int, text func(i int) string) {
	t.Helper()
	read := roundTripSeedRead[askRead](t, handler, "/api/v1/asks/"+askID)
	var previous *string
	if read.Ask.Answer != nil {
		previous = new(timestampValue(read.Ask.Answer.At))
	}
	for i := from; i < to; i++ {
		answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
			"selected": []string{"Yes"}, "text": text(i), "expected_edited_at": read.Ask.EditedAt, "expected_answer_at": previous,
		}, "alice")
		requireRoundTripSeedResponse(t, answered, http.StatusOK, "answer ask "+askID)
		answer := decodeBody[model.Ask](t, answered).Answer
		if answer == nil {
			t.Fatal("answer write returned no answer")
		}
		previous = new(timestampValue(answer.At))
	}
}

func seedRoundTripBlockKinds(t *testing.T, handler http.Handler, issue, question string, both bool) string {
	t.Helper()
	ask := createPartAsk(t, handler, issue, question, map[string]string{"label": "First"}, map[string]string{"label": "Second"})
	root := createThreadComment(t, handler, issue, map[string]any{
		"body": question + " first reply.", "ask_id": ask.ID, "reply_to_block": "b2",
	}, "bob")
	reply := map[string]any{"body": question + " second reply.", "ask_id": ask.ID, "reply_to_block": "b2"}
	if both {
		delete(reply, "ask_id")
		reply["reply_to"], reply["reply_to_block"] = root.ID, "b1"
	}
	createThreadComment(t, handler, issue, reply, "bob")
	read := roundTripSeedRead[askRead](t, handler, "/api/v1/asks/"+ask.ID)
	requireSeedCount(t, "block replies", len(read.Replies), 2)
	for _, got := range read.Replies {
		if got.ReplyBlock == nil {
			t.Fatalf("reply %s in %s names no block", got.ID, ask.ID)
		}
	}
	return ask.ID
}

func testRoundTripReplyBlockKinds(t *testing.T, rig readWireRig, corpus threadCorpus, targetAt func(*testing.T, string) string, n int, when string,
	table *strings.Builder, names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	ask := roundTripRoutes[0]
	for _, fixture := range []struct{ label, id string }{{"one kind", corpus.oneKind}, {"both kinds", corpus.bothKinds}} {
		t.Run(fixture.label, func(t *testing.T) {
			row := ask
			row.query = ""
			target := targetAt(t, "/api/v1/asks/"+fixture.id)
			stages, status, code := row.expected(when)
			var first readCounts
			for i := range 2 {
				response, read := rig.request(t, target, false)
				measurement := measureRead(t, names, descriptions, read)
				label := row.label() + " (reply blocks: " + fixture.label + ")"
				reportReadResponse(t, table, label, n, when, fmt.Sprint(i+1), response, measurement, status, code)
				row.requireStages(t, measurement, when, status, stages)
				if i == 1 {
					compareRoundTripSizes(t, counts, label, n, measurement)
					first = measurement.counts()
				}
			}
			if fixture.id == corpus.oneKind {
				counts["one kind at same size"] = first
			} else if first != counts["one kind at same size"] {
				t.Errorf("both reply-block kinds sent %v, one kind sent %v", first, counts["one kind at same size"])
			}
		})
	}
}

func testRoundTripMissingRoots(t *testing.T, rig readWireRig, n int, when string, table *strings.Builder, names map[string]string, descriptions map[string]bool) {
	t.Helper()
	for _, fixture := range []struct{ pattern, target string }{
		{singleAskRoute, "/api/v1/asks/" + missingReadID}, {v2AskRoute, "/api/v2/asks/" + missingReadID},
		{v1CommentRoute, "/api/v1/comments/" + missingReadID}, {v2CommentRoute, "/api/v2/comments/" + missingReadID},
		{v2IssueAsksRoute, "/api/v2/issues/RINB-999999/asks"},
	} {
		for _, row := range roundTripRoutes {
			if row.pattern != fixture.pattern || row.query != "" {
				continue
			}
			t.Run(row.pattern, func(t *testing.T) {
				response, read := rig.request(t, fixture.target, false)
				measurement := measureRead(t, names, descriptions, read)
				reportReadResponse(t, table, row.label()+" (missing root)", n, when, "1", response, measurement, http.StatusNotFound, "")
				requireReadStages(t, measurement, slices.Concat(sightGateStages, row.missingRootStages()))
			})
		}
	}
}

type routedRead struct {
	target string
	routed bool
}

func requireRefusedLastReadLeavesTheAsks(t *testing.T, database *store.Store, noListener http.Handler, envoyURL string, reads []routedRead) {
	t.Helper()
	var acquired, refused atomic.Int32
	refusing := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) {
			if acquired.Add(1) == refused.Load() {
				return true, errAcquireRefused
			}
			return true, nil
		}
	})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: refusing, identity: headerIdentity(database), settle: time.Hour, envoyURL: envoyURL})
	testwait.Receive(t, "the server's boot mark", served.bootMark)
	for _, read := range reads {
		t.Run(read.target, func(t *testing.T) {
			refused.Store(0)
			acquired.Store(0)
			answered := dispatchRequest(t, handler, http.MethodGet, read.target, nil, "alice")
			last := acquired.Swap(0)
			requireRoundTripSeedResponse(t, answered, http.StatusOK, "read the asks with every connection")
			if live := strings.Contains(answered.Body.String(), `"route_status":"live"`); live != read.routed {
				t.Fatalf("a read with every connection holds a live route: %t, want %t: %s", live, read.routed, answered.Body.Bytes())
			}
			refused.Store(last)
			got := dispatchRequest(t, handler, http.MethodGet, read.target, nil, "alice")
			want := dispatchRequest(t, noListener, http.MethodGet, read.target, nil, "alice")
			requireRoundTripSeedResponse(t, want, http.StatusOK, "read the asks without a configured listener")
			if acquired.Load() < last || got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
				t.Errorf("the asks whose last read got no connection answered %d %s, want 200 with any route unknown: %s", got.Code, got.Body.Bytes(), want.Body.Bytes())
			}
		})
	}
}

func testRoundTripRoster(t *testing.T, database *store.Store, seed, noListener http.Handler, n int, table *strings.Builder,
	names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	listener := newRoundTripListener(t, nil)
	routed := routedIssueKey(t, seed, "session:s1")
	askID := openAskAs(t, seed, routed, "s1", "Routed question?")
	unrecorded, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database), settle: time.Hour, envoyURL: listener.URL})
	served.rosters.ttl = time.Hour
	roundTripSeedRead[askRead](t, unrecorded, "/api/v1/asks/"+askID)
	emptyRig := newReadWireRig(t, database, 2, testServerOptions{envoyURL: listener.URL})
	emptyResponse, emptySent := emptyRig.request(t, "/api/v1/asks/"+askID, false)
	if emptyResponse.Code != http.StatusOK {
		t.Fatalf("read the routed ask without replies: %d %s", emptyResponse.Code, emptyResponse.Body.String())
	}
	emptyRead := decodeBody[askRead](t, emptyResponse)
	if deref(emptyRead.RouteStatus) != "live" || deref(emptyRead.RouteHolder) != "s1" || len(emptyRead.Replies) != 0 {
		t.Fatalf("routed ask without replies: reach=%+v replies=%+v", emptyRead.askReach, emptyRead.Replies)
	}
	requireReadStages(t, measureRead(t, names, descriptions, emptySent),
		slices.Concat(sightGateStages, roundTripRoutes[0].stages[:1], []readStage{{"routeRosterQuery"}}))
	plain := createInteractionIssue(t, seed, "RPLAIN", "No route", "No route.").Key
	openAskAs(t, seed, plain, "s1", "Question without a route?")
	requireRefusedLastReadLeavesTheAsks(t, database, noListener, listener.URL, []routedRead{
		{"/api/v1/asks/" + askID, true},
		{"/api/v1/issues/" + routed + "/asks?thread=1", true},
		{"/api/v1/issues/" + routed + "/asks?" + activityForm, true},
		{"/api/v2/issues/" + routed + "/asks?include=thread", true},
		{"/api/v1/issues/" + plain + "/asks?thread=1", false},
		{"/api/v2/issues/" + plain + "/asks?include=thread", false},
	})
	comment := createThreadComment(t, unrecorded, routed, map[string]any{
		"body": "Please see the routed question.", "ask_id": askID, "mentions": []map[string]string{{"target": "session:s1"}},
	}, "bob")
	settledCommentDeliveries(t, database, comment.ID)
	target := "/api/v1/asks/" + askID
	warm := roundTripSeedRead[askRead](t, unrecorded, target)
	if deref(warm.RouteStatus) != "live" || len(warm.Replies) != 1 || len(warm.Replies[0].Mentions) == 0 || len(warm.Replies[0].Deliveries) == 0 {
		t.Fatalf("the routed ask needs a fresh live roster, a reply, a mention and a delivery: reach=%+v replies=%+v", warm.askReach, warm.Replies)
	}
	unknown := dispatchRequest(t, noListener, http.MethodGet, target, nil, "alice")
	requireRoundTripSeedResponse(t, unknown, http.StatusOK, "read the route without a configured listener")
	rig := newReadWireRig(t, database, 2, testServerOptions{envoyURL: listener.URL})
	conn := rig.acquire(t)
	conn.Release()
	stages := withRouteLookup(slices.Concat(sightGateStages, roundTripRoutes[0].stages))
	stagesAfterARefusal := slices.Concat(sightGateStages, roundTripRoutes[0].stages[:1], []readStage{{"routeRosterQuery"}}, roundTripRoutes[0].stages[1:])
	var live int
	for _, roster := range []string{"fresh roster", "unreadable roster"} {
		if roster == "unreadable roster" {
			if _, err := database.Pool.Exec(t.Context(), `alter table route_roster rename to route_roster_unreadable`); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if _, err := database.Pool.Exec(t.Context(), `alter table route_roster_unreadable rename to route_roster`); err != nil {
					t.Error(err)
				}
			}()
		}
		for i := range 2 {
			response, read := rig.request(t, target, false)
			measurement := measureRead(t, names, descriptions, read)
			label := roundTripRoutes[0].label() + " (" + roster + ")"
			reportReadResponse(t, table, label, n, "present", fmt.Sprint(i+1), response, measurement, http.StatusOK, "")
			unprepared := roster == "unreadable roster" && i == 1
			if !unprepared {
				requireReadStages(t, measurement, stages)
			} else if !slices.EqualFunc(measurement.stages, stagesAfterARefusal, sameReadStage) {
				t.Errorf("stage statements after a refused roster = %v, want %v; exchanges: %v", measurement.stages, stagesAfterARefusal, measurement.exchanges)
			}
			if roster == "fresh roster" {
				if got := decodeBody[askReachRead](t, response); deref(got.RouteStatus) != "live" || deref(got.RouteHolder) != "s1" {
					t.Errorf("fresh roster answered %v, want live s1", got)
				}
				live = len(read.trips)
			} else {
				if !bytes.Equal(response.Body.Bytes(), unknown.Body.Bytes()) {
					t.Errorf("unreadable roster changed the base unknown-route answer\ngot: %s\nwant: %s", response.Body.Bytes(), unknown.Body.Bytes())
				}
				if !unprepared && len(read.trips) != live {
					t.Errorf("unreadable roster sent %d exchanges, fresh roster sent %d: %v", len(read.trips), live, measurement.exchanges)
				}
			}
			if i == 1 {
				compareRoundTripSizes(t, counts, label, n, measurement)
			}
		}
	}
}

func runDisplayTreeRow(t *testing.T, rig readWireRig, table *strings.Builder, row roundTripRoute, target string, n int,
	when string, names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	stages, status, code := row.expected(when)
	pmdoc.ForgetDisplayTreesForTest()
	rig.request(t, target, true)
	for _, cache := range []string{"cold", "warm"} {
		want := stages
		if cache == "cold" {
			pmdoc.ForgetDisplayTreesForTest()
			if status == http.StatusOK && !routesThatReadNoStoredTree[row.pattern] {
				want = append(slices.Clone(stages), readStage{"texttrees.ReadStatement"})
			}
		}
		response, sent := rig.request(t, target, true)
		measurement := measureRead(t, names, descriptions, sent)
		label := row.label() + " (Dispatch-Trees: 1, " + cache + ")"
		reportReadResponse(t, table, label, n, when, cache, response, measurement, status, code)
		requireRoundTripListed(t, row, n, response)
		row.requireStages(t, measurement, when, status, want)
		compareRoundTripSizes(t, counts, label, n, measurement)
		if response.Code != http.StatusOK {
			continue
		}
		if body := response.Body.Bytes(); !bytes.Contains(body, []byte(`"rows":[]`)) && !bytes.Contains(body, []byte(`_tree":`)) {
			t.Errorf("%s answered rows with no tree: %.500s", label, body)
		}
		if row.pattern == singleAskRoute {
			read := decodeBody[askRead](t, response)
			requireSeedCount(t, "replies with Dispatch-Trees", len(read.Replies), n)
			if !bytes.Contains(response.Body.Bytes(), []byte(`"body_tree":`)) {
				t.Error("Dispatch-Trees answer contains no reply tree")
			}
		}
	}
}

var routesThatReadNoStoredTree = map[string]bool{myRepliesRoute: true, myThreadsRoute: true}

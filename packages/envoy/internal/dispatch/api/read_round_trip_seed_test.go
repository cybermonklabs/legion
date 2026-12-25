package api

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type threadCorpus struct {
	ask, issue, artifact, comment string
	oneKind, bothKinds            string
	samples                       []roundTripSample
}

func seedThreadCorpus(t *testing.T, handler http.Handler, database *store.Store, n int) threadCorpus {
	t.Helper()
	prefix := uuid.NewString()
	body := func(kind string, index int) string {
		return fmt.Sprintf("%s %s %04d", prefix, kind, index)
	}
	heavy := createInteractionIssue(t, handler, "RHEAVY", "One long ask thread", "Scale fixture.").Key
	issue := createInteractionIssue(t, handler, "RINB", "Open asks assigned to the reader", "Scale fixture.").Key
	assignIssue(t, handler, issue, "alice")
	artifact := createProjectDocument(t, handler, "RHEAVY", "Document with its own asks", "Separate from the issue.\n")
	c := threadCorpus{issue: issue, artifact: artifact.ID}
	seedDocumentAskAlone(t, handler, body("document ask alone", 0))
	ask := createPartAsk(t, handler, heavy, body("question", 0), map[string]string{"label": "Yes"})
	c.ask = ask.ID
	askPath := "/api/v1/asks/" + ask.ID
	heavyComments := "/api/v1/issues/" + heavy + "/comments"
	issueComments := "/api/v1/issues/" + issue + "/comments"
	artifactPath := "/api/v1/artifacts/" + artifact.ID
	// The comment thread belongs to Bob, so it does not add to Alice's personal page.
	comment := createThreadComment(t, handler, heavy, map[string]any{"body": body("root", 0)}, "bob")
	c.comment = comment.ID
	block, _ := commentBlockLayout(t, database, comment.ID)
	if block == "" {
		t.Fatal("the comment thread root has no indexed block")
	}
	items := []struct {
		name    string
		written [][]string
		tokens  func(i int) []string
		reads   [][]string
	}{
		{name: "ask reply", tokens: func(i int) []string { return []string{body("ask reply", i), body("wording", i-1)} }, reads: [][]string{roundTripCommentReads}},
		{name: "backlink", tokens: func(i int) []string { return []string{body("backlink", i)} }, reads: [][]string{roundTripCommentReads}},
		{name: "comment reply", tokens: func(i int) []string { return []string{body("comment reply", i)} }, reads: [][]string{roundTripCommentReads}},
		{name: "issue ask", tokens: func(i int) []string {
			return []string{body("issue ask", i), body("issue reply", 2*i), body("issue reply", 2*i+1)}
		}, reads: [][]string{roundTripAskReads, roundTripCommentReads, roundTripCommentReads}},
		{name: "document ask", tokens: func(i int) []string { return []string{body("artifact ask", i), body("artifact reply", i)} },
			reads: [][]string{roundTripAskReads, roundTripCommentReads}},
	}
	handled := min(n, roundTripHandlerItems)
	for i := range handled {
		askReply := sessionComment(t, handler, heavyComments, map[string]any{"body": body("ask reply", i), "ask_id": ask.ID})
		edited := sessionRequest(t, handler, http.MethodPatch, askPath, map[string]any{
			"question": body("wording", i), "actor": sessionActor(),
		})
		requireRoundTripSeedResponse(t, edited, http.StatusOK, "reword the long ask")
		ask = decodeBody[model.Ask](t, edited)
		backlink := createThreadComment(t, handler, heavy, map[string]any{
			"body": body("backlink", i) + " dispatch://" + heavy + "/ask/" + ask.ID,
		}, "bob")
		reply := map[string]any{"body": body("comment reply", i), "reply_to": comment.ID}
		if n > 1 {
			reply["reply_to_block"] = "b1"
		}
		commentReply := createThreadComment(t, handler, heavy, reply, "bob")

		listed := createAnswerListAsk(t, handler, issue, body("issue ask", i)).ID
		issueAsk := []string{listed}
		for side := range 2 {
			issueAsk = append(issueAsk, sessionComment(t, handler, issueComments, map[string]any{"body": body("issue reply", 2*i+side), "ask_id": listed}).ID)
		}
		created := sessionRequest(t, handler, http.MethodPost, artifactPath+"/asks", map[string]any{
			"question": body("artifact ask", i), "actor": sessionActor(),
		})
		requireRoundTripSeedResponse(t, created, http.StatusCreated, "open a document ask")
		documentAsk := decodeBody[model.Ask](t, created).ID
		documentReply := sessionComment(t, handler, artifactPath+"/comments", map[string]any{
			"body": body("artifact reply", i), "ask_id": documentAsk,
		})
		for k, ids := range [][]string{{askReply.ID}, {backlink.ID}, {commentReply.ID}, issueAsk, {documentAsk, documentReply.ID}} {
			items[k].written = append(items[k].written, ids)
		}
	}
	copies := map[string][]roundTripUnit{}
	for _, kind := range items {
		source := roundTripUnit{ids: kind.written[handled-1], tokens: kind.tokens(handled - 1)}
		copies[kind.name] = copyRoundTripUnit(t, database, source, handled, n, kind.tokens)
	}
	copyRoundTripRewordings(t, database, ask.ID, handled, n, func(i int) string { return body("wording", i) })
	if n > 1 {
		anchor := createThreadComment(t, handler, heavy, map[string]any{
			"body": body("anchor fixture", 0), "anchor": map[string]any{"artifact": "spec", "quote": "Scale fixture."},
		}, "bob").Anchor
		if anchor == nil || anchorNamesNoBlock(anchor) {
			t.Fatalf("anchor fixture has no block: %+v", anchor)
		}
		for _, kind := range []string{"ask reply", "comment reply"} {
			var replies [3]string
			for i := range replies {
				replies[i] = copies[kind][i].ids[0]
			}
			seedRoundTripOmissionReplies(t, database, replies, anchor)
		}
	}
	// Use the existing bulk thread fixtures for the personal pages, which never serve a cut.
	// Both use the same age progression, so the mixed-kind page includes both even at n=1,000.
	personalThreads := &dismissedScaleShape{database: database, issue: heavy}
	agentCount := 0
	if n == 1 {
		dismissedScaleCommentPairs(t, personalThreads, prefix+" personal", 1, 2)
	} else {
		dismissedScaleCommentPairs(t, personalThreads, prefix+" personal", n-1, 2)
		dismissedScaleMessagePairs(t, personalThreads, prefix+" direct", n, 2)
		agentCount = n
	}
	reworded := roundTripSeedRead[askRead](t, handler, askPath).Ask.EditedAt
	var previous *string
	for i := range handled {
		// The large read has 1,000 reply bodies, 1,000 previous wordings and 100 answer
		// bodies. The 1,000 answers are distinct events even where their words recur.
		answered := dispatchRequest(t, handler, http.MethodPost, askPath+"/answer", map[string]any{
			"selected": []string{"Yes"}, "text": body("answer", i%100),
			"expected_edited_at": reworded, "expected_answer_at": previous,
		}, "alice")
		requireRoundTripSeedResponse(t, answered, http.StatusOK, "answer the long ask's current wording")
		answer := decodeBody[model.Ask](t, answered).Answer
		if answer == nil {
			t.Fatal("answer write returned no answer")
		}
		previous = new(timestampValue(answer.At))
	}
	copyRoundTripAnswers(t, database, ask.ID, handled, n, func(i int) string { return body("answer", i%100) })
	if n > 1 {
		personal := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+heavy+"/asks", map[string]any{"question": body("personal ask", 0)}, "alice")
		requireRoundTripSeedResponse(t, personal, http.StatusCreated, "open Alice's ask")
		personalID := decodeBody[model.Ask](t, personal).ID
		sessionComment(t, handler, heavyComments, map[string]any{"body": body("personal clarification", 0), "ask_id": personalID})
		answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+personalID+"/answer", map[string]any{"text": body("personal answer", 0)}, "bob")
		requireRoundTripSeedResponse(t, answered, http.StatusOK, "answer Alice's ask")
	}

	c.oneKind = seedRoundTripBlockKinds(t, handler, heavy, body("one kind", 0), false)
	c.bothKinds = seedRoundTripBlockKinds(t, handler, heavy, body("both kinds", 0), true)
	if n > handled {
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "analyze"); err != nil {
			t.Fatalf("analyze the corpus of %d items: %v", n, err)
		}
		for _, kind := range items {
			for at, reads := range kind.reads {
				name := kind.name
				if at > 0 {
					name += fmt.Sprintf(" (its item %d)", at+1)
				}
				c.samples = append(c.samples, roundTripSample{kind: name, handler: kind.written[1][at], bulk: copies[kind.name][len(copies[kind.name])-1].ids[at], reads: reads})
			}
		}
		c.samples = append(c.samples,
			roundTripSample{kind: "rewording", handler: roundTripEventOf(t, database, "ask.edited", ask.ID, 1), bulk: roundTripEventOf(t, database, "ask.edited", ask.ID, n-2)},
			roundTripSample{kind: "answer", handler: roundTripEventOf(t, database, "ask.answered", ask.ID, 1), bulk: roundTripEventOf(t, database, "ask.answered", ask.ID, n-2)})
	}

	read := roundTripSeedRead[askRead](t, handler, askPath)
	requireSeedCount(t, "long-ask replies", len(read.Replies), n)
	requireRoundTripOmissionReplies(t, "ask", read.Replies, n)
	requireSeedCount(t, "long-ask edits", len(read.Edits), n)
	requireSeedCount(t, "long-ask answers", len(read.Answers), n)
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
	listed := roundTripSeedRead[[]issueAskRow](t, handler, "/api/v1/issues/"+issue+"/asks?thread=1")
	requireSeedCount(t, "issue asks", len(listed), n)
	for _, ask := range listed {
		if ask.Thread == nil {
			t.Fatalf("issue ask %s has no thread", ask.ID)
		}
		requireSeedCount(t, "replies in issue ask "+ask.ID, len(ask.Thread.Replies), 2)
	}
	document := roundTripSeedRead[[]model.Ask](t, handler, artifactPath+"/asks")
	requireSeedCount(t, "unlinked document asks", len(document), n)
	comments := roundTripSeedRead[commentRead](t, handler, "/api/v1/comments/"+comment.ID)
	requireSeedCount(t, "comment thread replies", len(comments.Replies), n)
	requireRoundTripOmissionReplies(t, "comment", comments.Replies, n)
	if n > 1 && comments.Replies[0].ReplyBlock == nil {
		t.Fatal("comment reply answered no block")
	}
	inbox := roundTripSeedRead[[]inboxAsk](t, handler, "/api/v1/inbox?project=RINB")
	requireSeedCount(t, "open Inbox asks", len(inbox), n)
	for _, ask := range inbox {
		requireSeedCount(t, "replies in Inbox ask "+ask.ID, len(ask.Thread.Replies), 2)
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
	requireSeedCount(t, "personal agent threads", kinds["agent"], agentCount)
	return c
}

// seedDocumentAskAlone opens RDOC, whose Inbox holds one document ask with no reply and no issue
// ask. Its read sends the stages of an Inbox of issue asks with replies, its gate, reply side
// tables and cut omissions over empty lists, since at a cut each statement is an exchange of its
// own.
func seedDocumentAskAlone(t *testing.T, handler http.Handler, question string) {
	t.Helper()
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "RDOC", "name": "RDOC project"}, "alice")
	requireRoundTripSeedResponse(t, project, http.StatusCreated, "create the project of a document ask alone")
	document := createProjectDocument(t, handler, "RDOC", "Document with an ask alone", "No issue.\n")
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": question, "actor": sessionActor(),
	})
	requireRoundTripSeedResponse(t, created, http.StatusCreated, "open the document ask alone")
	inbox := roundTripSeedRead[[]inboxAsk](t, handler, "/api/v1/inbox?project=RDOC")
	requireSeedCount(t, "RDOC Inbox asks", len(inbox), 1)
	if inbox[0].Issue != nil || len(inbox[0].Thread.Replies) != 0 {
		t.Fatalf("RDOC's Inbox ask has issue %+v and %d replies, want none of either", inbox[0].Issue, len(inbox[0].Thread.Replies))
	}
}

// Replies cannot carry anchors on create. Seed the stored row and its event to exercise
// a pinned anchor, an anchor without a block, and an empty body on a comment that's not deleted.
func seedRoundTripOmissionReplies(t *testing.T, database *store.Store, ids [3]string, anchor *model.Anchor) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		with replies as (
			update comments
			set anchor = case id when $1 then $4::jsonb when $2 then $4::jsonb - 'block_id' else anchor end,
			    body = case id when $3 then '' else body end
			where id in ($1, $2, $3)
			returning id, anchor, body
		)
		update events e
		set payload = e.payload || jsonb_build_object('anchor', r.anchor, 'body', r.body)
		from replies r
		where e.type = 'comment.created' and e.payload->>'id' = r.id::text
	`, ids[0], ids[1], ids[2], anchor)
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

func testExtraRoundTripRows(t *testing.T, rig readWireRig, corpus threadCorpus, cut asof.Cut, n int, trees func(roundTripRoute) bool, extras []string,
	table *strings.Builder, names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	atCut := !cut.Time().IsZero()
	when := "present"
	if atCut {
		when = "cut"
	}
	targetAt := func(target string) string {
		if atCut {
			return withAsOf(t, target, cut)
		}
		return target
	}
	run := func(name string, test func(t *testing.T)) {
		if slices.Contains(extras, name) {
			t.Run(name, test)
		}
	}
	ask := roundTripRoutes[0]
	run("reply-block-kinds", func(t *testing.T) {
		for _, fixture := range []struct{ label, id string }{{"one kind", corpus.oneKind}, {"both kinds", corpus.bothKinds}} {
			t.Run(fixture.label, func(t *testing.T) {
				row := ask
				row.query = "" // Both forms read the same route, against different stored replies.
				target := targetAt("/api/v1/asks/" + fixture.id)
				stages, status, code := row.expected(when)
				var first readCounts
				for i := range 2 {
					response, trips := rig.request(t, target, false)
					measurement := measureRead(t, names, descriptions, trips)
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
	})
	if trees != nil {
		t.Run("display-trees", func(t *testing.T) {
			for _, row := range roundTripRoutes {
				if !trees(row) {
					continue
				}
				t.Run(row.label(), func(t *testing.T) {
					runDisplayTreeRow(t, rig, table, row, targetAt(row.target(corpus)), n, when, names, descriptions, counts)
				})
			}
		})
	}
	run("missing-roots", func(t *testing.T) {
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
					response, trips := rig.request(t, fixture.target, false)
					measurement := measureRead(t, names, descriptions, trips)
					reportReadResponse(t, table, row.label()+" (missing root)", n, when, "1", response, measurement, http.StatusNotFound, "")
					requireReadStages(t, measurement, slices.Concat(sightGateStages, row.stages[:1]))
				})
			}
		}
	})
	run("stored-roster", func(t *testing.T) {
		seed, _, _ := newTestServer(t, testServerOptions{store: rig.database, settle: time.Hour})
		testRoundTripRoster(t, rig.database, seed, rig.handler, n, table, names, descriptions, counts)
	})
}

func testRoundTripRoster(t *testing.T, database *store.Store, seed, noListener http.Handler, n int, table *strings.Builder,
	names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	const session = `{"session_id":"s1","title":"round-trip listener","state":"live","capabilities":["steer","btw","aside"]}`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sessions":
			_, _ = w.Write([]byte("[" + session + "]"))
		case "/v1/registry/s1":
			writeSessionRecord(t, w, "["+session+"]", "s1")
		case "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"round-trip-delivery","recipient":"s1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	routed := routedIssueKey(t, seed, "session:s1")
	askID := openAskAs(t, seed, routed, "s1", "Routed question?")
	unrecorded, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database), settle: time.Hour, envoyURL: listener.URL})
	served.rosters.ttl = time.Hour
	comment := createThreadComment(t, unrecorded, routed, map[string]any{
		"body": "Please see the routed question.", "ask_id": askID, "mentions": []map[string]string{{"target": "session:s1"}},
	}, "bob")
	settledCommentDeliveries(t, database, comment.ID)
	target := "/api/v1/asks/" + askID
	warm := roundTripSeedRead[askRead](t, unrecorded, target)
	if deref(warm.RouteStatus) != "live" || len(warm.Replies) != 1 || len(warm.Replies[0].Mentions) == 0 || len(warm.Replies[0].Deliveries) == 0 {
		t.Fatalf("the routed ask needs a fresh live roster, a reply, a mention and a delivery: reach=%+v replies=%+v", warm.askReach, warm.Replies)
	}
	// The unconfigured server gives the base unknown-route answer. A failed roster read
	// may change no byte of that answer, including the already-read reply side tables.
	unknown := dispatchRequest(t, noListener, http.MethodGet, target, nil, "alice")
	requireRoundTripSeedResponse(t, unknown, http.StatusOK, "read the route without a configured listener")
	rig := newReadWireRig(t, database, 2, testServerOptions{envoyURL: listener.URL})
	conn := rig.acquire(t)
	conn.Release()
	stages := slices.Concat(sightGateStages, roundTripRoutes[0].stages)
	stages[len(stages)-1] = slices.Concat(stages[len(stages)-1], readStage{"routeRosterQuery"})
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
			response, trips := rig.request(t, target, false)
			measurement := measureRead(t, names, descriptions, trips)
			label := roundTripRoutes[0].label() + " (" + roster + ")"
			reportReadResponse(t, table, label, n, "present", fmt.Sprint(i+1), response, measurement, http.StatusOK, "")
			requireReadStages(t, measurement, stages)
			if roster == "fresh roster" {
				if got := decodeBody[askReachRead](t, response); deref(got.RouteStatus) != "live" || deref(got.RouteHolder) != "s1" {
					t.Errorf("fresh roster answered %v, want live s1", got)
				}
				live = len(trips)
			} else {
				if !bytes.Equal(response.Body.Bytes(), unknown.Body.Bytes()) {
					t.Errorf("unreadable roster changed the base unknown-route answer\ngot: %s\nwant: %s", response.Body.Bytes(), unknown.Body.Bytes())
				}
				if len(trips) != live {
					t.Errorf("unreadable roster sent %d exchanges, fresh roster sent %d: %v", len(trips), live, measurement.exchanges)
				}
			}
			if i == 1 {
				compareRoundTripSizes(t, counts, label, n, measurement)
			}
		}
	}
}

// runDisplayTreeRow reads row again at when with Dispatch-Trees: 1, twice: cold, with the process
// holding no display tree (pmdoc.ForgetDisplayTreesForTest, safe here since the round-trip tests
// run alone), then warm. A read with the header resolves the trees of the stored texts it answers
// after its own stages, in one read of the stored trees (texttrees.ReadStatement) for every text
// this process holds no tree of, whatever the number of texts. So the cold read sends the row's
// stages and then that one statement as a last stage of its own, in a read-only transaction of its
// own at a cut, and none for a row that registers no stored text (routesThatReadNoStoredTree) or
// that the route refuses; the warm read sends the row's stages alone. Each is compared at 1 and at
// 1,000 items. An answer that holds rows carries at least one tree.
func runDisplayTreeRow(t *testing.T, rig readWireRig, table *strings.Builder, row roundTripRoute, target string, n int,
	when string, names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	stages, status, code := row.expected(when)
	for _, cache := range []string{"cold", "warm"} {
		want := stages
		if cache == "cold" {
			pmdoc.ForgetDisplayTreesForTest()
			if status == http.StatusOK && !routesThatReadNoStoredTree[row.pattern] {
				want = append(slices.Clone(stages), readStage{"texttrees.ReadStatement"})
			}
		}
		response, trips := rig.request(t, target, true)
		measurement := measureRead(t, names, descriptions, trips)
		label := row.label() + " (Dispatch-Trees: 1, " + cache + ")"
		reportReadResponse(t, table, label, n, when, cache, response, measurement, status, code)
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

// routesThatReadNoStoredTree are the routes whose read over the seeded corpus registers no stored
// text, so a read of them with Dispatch-Trees: 1 reads no stored tree: the Reply reads build the
// trees of each thread's subject and its reply's first line where they stand (shapeBuilt), since
// each is a cut of a stored text that no writer stores a tree of, and register only the reasons of
// approval gates, which no issue of the corpus has.
var routesThatReadNoStoredTree = map[string]bool{myRepliesRoute: true, myThreadsRoute: true}

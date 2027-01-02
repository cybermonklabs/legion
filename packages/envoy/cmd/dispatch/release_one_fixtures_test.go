package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var releaseOneUpdate = flag.Bool("update-no-route-answers", false, "rewrite the head half of packages/contracts/fixtures/no_route_answers.json from the answers the head gives")

type releaseOneRun struct {
	database       *store.Store
	listener       *releaseOneListener
	head           *dispatchProcess
	project, issue string
}

func startReleaseOneRun(t *testing.T, prefix string) *releaseOneRun {
	t.Helper()
	pair := newPair(t)
	run := &releaseOneRun{database: pair.database, listener: startReleaseOneListener(t, "head"), project: uniqueProjectKey(t, prefix)}
	run.head = pair.startProcess(t, releaseOneEnv(run.listener.env("head"), releaseOneModelEnv(t)))
	run.head.waitHealthy(t)
	run.head.createProject(t, run.project, "Release one "+prefix)
	run.issue, _ = run.head.createIssueIn(t, run.project, "Release one "+prefix, "# Spec\n\nThe test's issue.\n")
	return run
}

func releaseOneCarriedPost(t *testing.T, database *store.Store, session string, broadcast *string) string {
	t.Helper()
	var post string
	releaseOneScan(t, database, "store a carried post", `
		insert into messages (author, body, target, broadcast_id, broadcast_position)
		values ('{"kind":"user","id":"alice","proven":true}', 'A carried post.', 'session:' || $1, $2, case when $2::uuid is not null then 0 end)
		returning id::text`, []any{session, broadcast}, &post)
	releaseOneExec(t, database, "store the carried post's sent attempt", `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
		values ($1, 1, 'steer', $2, 'sent', '{"kind":"user","id":"alice","proven":true}')`, post, session)
	return post
}

func requireReleaseOneDeliveredOnce(t *testing.T, listener *releaseOneListener, post, session, what string) releaseOneSend {
	t.Helper()
	stored := slices.DeleteFunc(listener.awaitSends(t, post, 1, releaseOneRelayWait, what), func(send releaseOneSend) bool {
		return send.target != session || send.duplicate || send.kept
	})
	if len(stored) != 1 {
		t.Fatalf("%s: the listener stored %d sends of %s to %s, want one: %+v", what, len(stored), post, session, listener.sendsOf(post))
	}
	return stored[0]
}

type releaseOneHeadAnswer struct {
	What   string `json:"what"`
	Method string `json:"method"`
	Path   string `json:"path"`
	Status int    `json:"status"`
	Body   any    `json:"body"`
}

func releaseOneFixtureEvents(rows []releaseOneHeadAnswer) {
	named := map[float64]float64{}
	for _, row := range rows {
		body, _ := row.Body.(map[string]any)
		recipients, _ := body["write_recipients"].(map[string]any)
		ids, _ := recipients["event_ids"].([]any)
		for index, id := range ids {
			value, ok := id.(float64)
			if !ok {
				continue
			}
			if _, seen := named[value]; !seen {
				named[value] = float64(len(named) + 1)
			}
			ids[index] = named[value]
		}
	}
}

type releaseOneNoRouteFile struct {
	Base json.RawMessage        `json:"base"`
	Head []releaseOneHeadAnswer `json:"head"`
}

const releaseOneNoRouteFixture = "../../../contracts/fixtures/no_route_answers.json"

const releaseOneFixturePost = "00000000-0000-4000-8000-000000000000"

const releaseOneFixtureTime = "2026-01-01T00:00:00Z"

func readReleaseOneFixture(t *testing.T) releaseOneNoRouteFile {
	t.Helper()
	data, err := os.ReadFile(releaseOneNoRouteFixture)
	if err != nil {
		t.Fatalf("read %s: %v", releaseOneNoRouteFixture, err)
	}
	var file releaseOneNoRouteFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("decode %s: %v", releaseOneNoRouteFixture, err)
	}
	return file
}

func recordReleaseOneHeadAnswers(t *testing.T, rows []releaseOneHeadAnswer) {
	t.Helper()
	file := readReleaseOneFixture(t)
	file.Head = rows
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("recorded %s:\n%s", releaseOneNoRouteFixture, data)
	if err := os.WriteFile(releaseOneNoRouteFixture, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", releaseOneNoRouteFixture, err)
	}
}

func requireReleaseOneHeadAnswers(t *testing.T, run []releaseOneHeadAnswer) {
	t.Helper()
	held := readReleaseOneFixture(t).Head
	if len(run) != len(held) {
		t.Errorf("the head's direct-reply answers: the run answered %d rows, %s records %d", len(run), releaseOneNoRouteFixture, len(held))
	}
	for index := range min(len(run), len(held)) {
		got, want := jsonBody(t, run[index]), jsonBody(t, held[index])
		if got != want {
			t.Errorf("the head's direct-reply answers, row %d: the run answered %s, %s records %s", index, got, releaseOneNoRouteFixture, want)
		}
	}
}

func releaseOneFixtureID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

var (
	releaseOneFixtureTimeForm = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)
	releaseOneFixtureIDForm   = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

func releaseOneFixtureNames(value any, names map[string]string) any {
	switch v := value.(type) {
	case map[string]any:
		named := make(map[string]any, len(v))
		for key, field := range v {
			if key == "envelope_id" && field != nil {
				named[key] = "envelope-fixture"
				continue
			}
			named[key] = releaseOneFixtureNames(field, names)
		}
		return named
	case []any:
		named := make([]any, len(v))
		for index, item := range v {
			named[index] = releaseOneFixtureNames(item, names)
		}
		return named
	case string:
		if releaseOneFixtureTimeForm.MatchString(v) {
			return releaseOneFixtureTime
		}
		for _, key := range slices.SortedFunc(maps.Keys(names), func(a, b string) int { return len(b) - len(a) }) {
			v = strings.ReplaceAll(v, key, names[key])
		}
		return releaseOneFixtureIDForm.ReplaceAllStringFunc(v, func(id string) string {
			if strings.HasPrefix(id, "00000000-0000-4000-8000-") {
				return id
			}
			return releaseOneFixtureID(255)
		})
	}
	return value
}

type releaseOneReply struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

const releaseOneWriter = "release-one-writer"

func releaseOneModelEnv(t *testing.T) map[string]string {
	t.Helper()
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{
		Text: `{"definitions":[{"words":"store","meaning":"The table that keeps the drafts.","links":[]}]}`,
	}})
	return standInGroup(rewriteDefineModel, "anthropic", map[string]string{"DISPATCH_TEST_MODEL_URL": stand.URL})
}

func releaseOneMention(t *testing.T, p *dispatchProcess, key, body string, targets ...string) string {
	t.Helper()
	mentions := make([]map[string]string, 0, len(targets))
	for _, target := range targets {
		mentions = append(mentions, map[string]string{"target": target})
	}
	return releaseOneID(t, "alice's comment on "+key,
		releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body, "mentions": mentions}, asReleaseOnePerson()),
		http.StatusCreated)
}

func releaseOneBroadcast(t *testing.T, p *dispatchProcess, body string, sessions ...string) (string, map[string]string) {
	t.Helper()
	answer := requireReleaseOneStatus(t, "alice's broadcast", releaseOneCall(t, p, http.MethodPost, "/api/v2/broadcasts",
		map[string]any{"body": body, "delivery": "steer", "session_ids": sessions}, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
	var read struct {
		ID         string `json:"id"`
		Recipients []struct {
			SessionID string `json:"session_id"`
			Message   struct {
				ID string `json:"id"`
			} `json:"message"`
		} `json:"recipients"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode the broadcast's answer: %v: %s", err, answer)
	}
	copies := map[string]string{}
	for _, recipient := range read.Recipients {
		copies[recipient.SessionID] = recipient.Message.ID
	}
	if len(copies) != len(sessions) {
		t.Fatalf("the broadcast answered copies %v, want one for each of %v: %s", copies, sessions, answer)
	}
	return read.ID, copies
}

func releaseOneWriterAsk(t *testing.T, p *dispatchProcess, key, question string) string {
	t.Helper()
	return releaseOneID(t, "the writer's ask", releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question,
		"options": []map[string]string{
			{"label": "Keep them", "description": "A week."}, {"label": "Drop them", "description": "At once."},
		},
		"actor": map[string]string{"kind": "session", "id": releaseOneWriter},
	}, agentBearer()), http.StatusCreated)
}

func releaseOneRewrite(t *testing.T, p *dispatchProcess, ask string) {
	t.Helper()
	answer := releaseOneCall(t, p, http.MethodPost, "/api/v2/asks/"+ask+"/rewrites", nil, asReleaseOnePerson())
	if answer.status < 200 || answer.status > 299 {
		t.Fatalf("alice's Rewrite of %s: %s, want a 2xx", ask, answer)
	}
}

func releaseOneDefine(t *testing.T, p *dispatchProcess, ask string) string {
	t.Helper()
	answer := releaseOneCall(t, p, http.MethodPost, "/api/v2/definitions", map[string]any{"ask_id": ask, "words": []string{"store"}}, asReleaseOnePerson())
	if answer.status < 200 || answer.status > 299 {
		t.Fatalf("alice's Define of %s: %s, want a 2xx", ask, answer)
	}
	var read struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || read.ID == "" {
		t.Fatalf("alice's Define of %s names no definition: %v: %s", ask, err, answer)
	}
	return read.ID
}

func releaseOneSideQuestion(t *testing.T, database *store.Store, ask string) string {
	t.Helper()
	return testwait.Until(t, "the Rewrite of "+ask+" to write its side question", func() (string, bool) {
		ids := releaseOneStrings(t, database, "read the side question of "+ask,
			`select question_comment::text from ask_rewrites where ask_id = $1::uuid and question_comment is not null`, ask)
		if len(ids) == 0 {
			return "", false
		}
		return ids[0], true
	})
}

func releaseOneSessionAnswer(session, body string, attempt int) map[string]any {
	return map[string]any{"actor": map[string]string{"kind": "session", "id": session}, "attempt": attempt, "body": body}
}

// TestTheHeadsDirectReplyAnswersAreTheFixture: the head writes S a direct post and a broadcast copy,
// and the writer session its Ask Rewrite side question. Once each reached its session, that session
// answers it at POST /api/v2/comments/{id}/direct-replies and the head answers 201 with the stored
// reply; S's same answer to the direct post, sent again, is answered 200 with the first reply; and
// an answer to an id no comment holds is answered 404 COMMENT_NOT_FOUND. The test requires each of
// those itself. Those answers, named as the fixture names them (releaseOneFixtureNames), are the
// head half of packages/contracts/fixtures/no_route_answers.json, which the daemon's answer loop
// test replays: under -update-no-route-answers the test rewrites that half from them once its
// assertions pass, and otherwise a run whose answers differ from it fails.
func TestTheHeadsDirectReplyAnswersAreTheFixture(t *testing.T) {
	t.Parallel()
	run := startReleaseOneRun(t, "RDR")
	head, issue, s := run.head, run.issue, uuid.NewString()
	direct := releaseOneDirectPost(t, head, s, "A direct post S answers.", "steer", nil)
	broadcast, copies := releaseOneBroadcast(t, head, "A broadcast whose copy S answers.", s)
	ask := releaseOneWriterAsk(t, head, issue, "Should the store keep the drafts for a week?")
	releaseOneRewrite(t, head, ask)
	question := releaseOneSideQuestion(t, run.database, ask)
	names := map[string]string{
		direct: releaseOneFixtureID(1), copies[s]: releaseOneFixtureID(2), question: releaseOneFixtureID(3),
		broadcast: releaseOneFixtureID(4), ask: releaseOneFixtureID(5),
		s: "s-fixture", issue: "FIXTURE-1", run.project: "FIXTURE",
	}

	var rows []releaseOneHeadAnswer
	record := func(what, path string, answer httpAnswer) {
		var body any
		if err := json.Unmarshal(answer.body, &body); err != nil {
			t.Fatalf("%s: decode the head's answer: %v: %s", what, err, answer)
		}
		rows = append(rows, releaseOneHeadAnswer{What: what, Method: http.MethodPost, Path: path, Status: answer.status, Body: body})
	}
	var first releaseOneReply
	for index, post := range []struct{ what, id, session string }{
		{"a direct post", direct, s},
		{"a broadcast copy", copies[s], s},
		{"an Ask Rewrite side question", question, releaseOneWriter},
	} {
		requireReleaseOneDeliveredOnce(t, run.listener, post.id, post.session, post.what)
		path := "/api/v2/comments/" + post.id + "/direct-replies"
		text := "The answer to " + post.what + "."
		answer := releaseOneCall(t, head, http.MethodPost, path, releaseOneSessionAnswer(post.session, text, 1), agentBearer())
		var reply releaseOneReply
		_ = json.Unmarshal(answer.body, &reply)
		if answer.status != http.StatusCreated || reply.ID == "" || reply.Body != text {
			t.Errorf("the answer to %s: the head answered %s, want 201 with the stored reply", post.what, answer)
		}
		if reply.ID != "" {
			names[reply.ID] = releaseOneFixtureID(11 + index)
		}
		if index == 0 {
			first = reply
		}
		record("the answer to "+post.what, path, answer)
	}
	path := "/api/v2/comments/" + direct + "/direct-replies"
	repeat := releaseOneCall(t, head, http.MethodPost, path, releaseOneSessionAnswer(s, first.Body, 1), agentBearer())
	var again releaseOneReply
	_ = json.Unmarshal(repeat.body, &again)
	if repeat.status != http.StatusOK || first.ID == "" || again.ID != first.ID {
		t.Errorf("S's answer to the direct post sent again: the head answered %s, want 200 with the first reply %s", repeat, first.ID)
	}
	record("the answer to a direct post sent again", path, repeat)
	missing := uuid.NewString()
	names[missing] = releaseOneFixturePost
	path = "/api/v2/comments/" + missing + "/direct-replies"
	none := releaseOneCall(t, head, http.MethodPost, path, releaseOneSessionAnswer(s, "An answer to no comment.", 1), agentBearer())
	if none.status != http.StatusNotFound || none.code() != "COMMENT_NOT_FOUND" {
		t.Errorf("an answer to a comment that does not exist: the head answered %s, want 404 COMMENT_NOT_FOUND", none)
	}
	record("an answer to a comment that does not exist", path, none)

	for index := range rows {
		rows[index].Path = releaseOneFixtureNames(rows[index].Path, names).(string)
		rows[index].Body = releaseOneFixtureNames(rows[index].Body, names)
	}
	releaseOneFixtureEvents(rows)
	if *releaseOneUpdate {
		if t.Failed() {
			t.Fatalf("the head's answers fail the test, so %s keeps its head half", releaseOneNoRouteFixture)
		}
		recordReleaseOneHeadAnswers(t, rows)
		return
	}
	requireReleaseOneHeadAnswers(t, rows)
}

func releaseOneFixtureFrames(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile("../listener/testdata/release_one_direct_post_frames.json")
	if err != nil {
		t.Fatalf("read the frames fixture: %v", err)
	}
	var entries []struct {
		Kind  string          `json:"kind"`
		Frame json.RawMessage `json:"frame"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("decode the frames fixture: %v", err)
	}
	frames := map[string]json.RawMessage{}
	for _, entry := range entries {
		frames[entry.Kind] = entry.Frame
	}
	return frames
}

func releaseOneMemberDiffs(path string, want, got any) []string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s is %T, want an object", path, got)}
		}
		var diffs []string
		for _, key := range slices.Sorted(maps.Keys(w)) {
			value, held := g[key]
			if !held {
				diffs = append(diffs, path+"."+key+" is missing")
				continue
			}
			diffs = append(diffs, releaseOneMemberDiffs(path+"."+key, w[key], value)...)
		}
		for _, key := range slices.Sorted(maps.Keys(g)) {
			if _, held := w[key]; !held {
				diffs = append(diffs, path+"."+key+" is a member the fixture lacks")
			}
		}
		return diffs
	case []any:
		g, ok := got.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s is %T, want an array", path, got)}
		}
		if len(w) > 0 && len(g) > 0 {
			return releaseOneMemberDiffs(path+"[0]", w[0], g[0])
		}
	}
	return nil
}

type releaseOneFrame struct {
	Event struct {
		ID        int64           `json:"id"`
		Seq       int64           `json:"seq"`
		Type      string          `json:"type"`
		IssueKey  *string         `json:"issue_key"`
		Project   *string         `json:"project"`
		Payload   json.RawMessage `json:"payload"`
		ProjectIn bool            `json:"-"`
	} `json:"event"`
	Delivery map[string]json.RawMessage `json:"delivery"`
}

func decodeReleaseOneFrame(t *testing.T, send releaseOneSend) (releaseOneFrame, map[string]json.RawMessage) {
	t.Helper()
	var frame releaseOneFrame
	if err := json.Unmarshal(send.frame, &frame); err != nil {
		t.Fatalf("the send under %s carries a frame that does not decode: %v: %s", send.key, err, send.frame)
	}
	var event map[string]json.RawMessage
	if err := json.Unmarshal(send.frame, &struct {
		Event *map[string]json.RawMessage `json:"event"`
	}{&event}); err != nil {
		t.Fatalf("the send under %s carries an event that does not decode: %v", send.key, err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(frame.Event.Payload, &payload); err != nil {
		t.Fatalf("the send under %s carries a payload that does not decode: %v", send.key, err)
	}
	_, frame.Event.ProjectIn = event["project"]
	return frame, payload
}

// TestTheHeadsDirectPostFramesAreTheFixtures: the head writes to S the five kinds of direct post,
// sends its Retry of a carried direct message and of a carried broadcast copy, each a row of an
// earlier release's message table whose first attempt was sent, and an issue comment that mentions
// S. Each frame the listener takes matches its kind's frame in release_one_direct_post_frames.json
// member for member, ids aside: event.type comment.created, payload.direct_session_id S,
// payload.reply_with the command that answers the post (none on a definition's question, which no
// stored post holds), event.issue_key null, no project, only the payload keys the spec lists, the
// delivery keys attempt, mode, comment_id and target; each carried post's frame carries event.id 0
// and event.seq 0, and the copy's its broadcast_id; the issue comment's frame has direct_session_id
// null. The reply quotes a block of the direct post, and its frame gives the quoted words and names
// the block as a message's, for the listeners of the earlier release.
func TestTheHeadsDirectPostFramesAreTheFixtures(t *testing.T) {
	t.Parallel()
	fixtures := releaseOneFixtureFrames(t)
	run := startReleaseOneRun(t, "RFX")
	head, issue, s := run.head, run.issue, uuid.NewString()
	var broadcast string
	releaseOneScan(t, run.database, "store the broadcast of a carried copy",
		`insert into broadcasts (author, body, delivery) values ('{"kind":"user","id":"alice","proven":true}', 'A carried broadcast.', 'steer') returning id::text`, nil, &broadcast)
	carried, carriedCopy := releaseOneCarriedPost(t, run.database, s, nil), releaseOneCarriedPost(t, run.database, s, &broadcast)
	root := releaseOneDirectPost(t, head, s, "The frames' direct post.", "steer", nil)
	reply := releaseOneID(t, "alice's reply that quotes the direct post", releaseOneCall(t, head, http.MethodPost, "/api/v2/agents/"+s+"/comments",
		map[string]any{"body": "The frames' reply.", "delivery": "steer", "reply_to": root, "reply_to_block": "b1"}, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
	_, copies := releaseOneBroadcast(t, head, "The frames' broadcast.", s)
	ask := releaseOneWriterAsk(t, head, issue, "Should the store keep the drafts for a week?")
	releaseOneRewrite(t, head, ask)
	question := releaseOneSideQuestion(t, run.database, ask)
	definition := releaseOneDefine(t, head, ask)
	mention := releaseOneMention(t, head, issue, "An issue comment that mentions S.", "session:"+s)
	for _, post := range []string{carried, carriedCopy} {
		requireReleaseOneStatus(t, "the head's retry of the carried post "+post, releaseOneCall(t, head, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
			map[string]any{"delivery": "steer", "target": "session:" + s}, asReleaseOnePerson()), http.StatusCreated)
	}

	cases := []struct {
		kind, post, session string
		carried             bool
		broadcast           string
	}{
		{"direct post", root, s, false, ""},
		{"reply in a direct conversation", reply, s, false, ""},
		{"broadcast copy", copies[s], s, false, "any"},
		{"Ask Rewrite side question", question, releaseOneWriter, false, ""},
		{"Define side question", definition, releaseOneWriter, false, ""},
		{"carried direct post", carried, s, true, ""},
		{"broadcast copy", carriedCopy, s, true, broadcast},
	}
	for _, c := range cases {
		send := requireReleaseOneDeliveredOnce(t, run.listener, c.post, c.session, "the frame of "+c.post)
		var want, got any
		if err := json.Unmarshal(fixtures[c.kind], &want); err != nil || fixtures[c.kind] == nil {
			t.Fatalf("the frames fixture holds no %s: %v", c.kind, err)
		}
		if err := json.Unmarshal(send.frame, &got); err != nil {
			t.Fatalf("decode the frame of %s: %v", c.post, err)
		}
		for _, diff := range releaseOneMemberDiffs("frame", want, got) {
			t.Errorf("%s %s: %s", c.kind, c.post, diff)
		}
		frame, payload := decodeReleaseOneFrame(t, send)
		if frame.Event.Type != "comment.created" || frame.Event.IssueKey != nil || (frame.Event.Project != nil && *frame.Event.Project != "") {
			t.Errorf("%s %s: event type %q, issue_key %v, project %v; want comment.created with no issue and no project", c.kind, c.post, frame.Event.Type, frame.Event.IssueKey, frame.Event.Project)
		}
		if string(payload["direct_session_id"]) != strconv.Quote(c.session) {
			t.Errorf("%s %s: payload.direct_session_id is %s, want %q", c.kind, c.post, payload["direct_session_id"], c.session)
		}
		if c.post == reply {
			var quoted model.ReplyBlock
			if err := json.Unmarshal(payload["reply_block"], &quoted); err != nil || quoted.Node != "message/"+root+"#b1" || quoted.Text != "The frames' direct post." {
				t.Errorf("%s %s: payload.reply_block is %s, want the words of block b1 of message %s", c.kind, c.post, payload["reply_block"], root)
			}
		}
		var replyWith map[string]string
		if held, ok := payload["reply_with"]; c.post == definition {
			if ok {
				t.Errorf("%s %s: payload.reply_with is %s, want none: no command answers a definition's question", c.kind, c.post, held)
			}
		} else if err := json.Unmarshal(held, &replyWith); err != nil || !maps.Equal(replyWith, map[string]string{"command": "dispatch message --in-reply-to " + c.post + " --body '…'"}) {
			t.Errorf("%s %s: payload.reply_with is %s, want the command that answers this post", c.kind, c.post, held)
		}
		if keys := slices.Sorted(maps.Keys(frame.Delivery)); !slices.Equal(keys, []string{"attempt", "comment_id", "mode", "target"}) {
			t.Errorf("%s %s: the delivery line holds %v, want attempt, comment_id, mode and target alone", c.kind, c.post, keys)
		}
		if c.carried && (frame.Event.ID != 0 || frame.Event.Seq != 0) {
			t.Errorf("%s %s: the carried post's frame carries event.id %d and event.seq %d, want 0 and 0", c.kind, c.post, frame.Event.ID, frame.Event.Seq)
		}
		switch c.broadcast {
		case "":
		case "any":
			if string(payload["broadcast_id"]) == "null" {
				t.Errorf("%s %s: the copy's frame carries no broadcast_id", c.kind, c.post)
			}
		default:
			if string(payload["broadcast_id"]) != strconv.Quote(c.broadcast) {
				t.Errorf("%s %s: the carried copy's frame carries broadcast_id %s, want %q", c.kind, c.post, payload["broadcast_id"], c.broadcast)
			}
		}
	}
	_, payload := decodeReleaseOneFrame(t, requireReleaseOneDeliveredOnce(t, run.listener, mention, s, "the frame of the mention"))
	if string(payload["direct_session_id"]) != "null" {
		t.Errorf("the issue comment's frame carries direct_session_id %s, want null", payload["direct_session_id"])
	}
	if held, ok := payload["reply_with"]; ok {
		t.Errorf("the issue comment's frame carries reply_with %s, want none", held)
	}
	for _, path := range []string{
		"/api/v1/comments/" + root, "/api/v2/comments/" + root, "/api/v1/messages/" + root,
		"/api/v2/agents/" + s + "/comments", "/api/v1/agents/" + s + "/messages",
	} {
		read := releaseOneCall(t, head, http.MethodGet, path, nil, asReleaseOnePerson())
		requireReleaseOneStatus(t, "a person's GET "+path, read, http.StatusOK)
		if !strings.Contains(string(read.body), root) || strings.Contains(string(read.body), "reply_with") {
			t.Errorf("a person's GET %s answers %s, want the post and no reply_with", path, read.body)
		}
	}
	if events := releaseOneCount(t, run.database, "count the logged events that hold reply_with",
		`select count(*) from events where payload ? 'reply_with'`); events != 0 {
		t.Errorf("%d logged events hold reply_with, which only the frame of a direct post carries", events)
	}
}

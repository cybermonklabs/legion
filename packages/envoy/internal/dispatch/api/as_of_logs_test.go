package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func loggedPayloads(t *testing.T, body []byte, id string) []map[string]any {
	t.Helper()
	var events []model.Event
	if err := json.Unmarshal(body, &events); err != nil {
		t.Fatalf("decode an event log: %v: %s", err, abbreviateAnswer(body))
	}
	var payloads []map[string]any
	for _, event := range events {
		if payload, _ := event.Payload.(map[string]any); payload != nil && payload["id"] == id {
			payloads = append(payloads, payload)
		}
	}
	return payloads
}

func loggedEventIDs(t *testing.T, body []byte) []int64 {
	t.Helper()
	var events []model.Event
	if err := json.Unmarshal(body, &events); err != nil {
		t.Fatalf("decode an event log: %v: %s", err, abbreviateAnswer(body))
	}
	ids := make([]int64, len(events))
	for index := range events {
		ids[index] = events[index].ID
	}
	return ids
}

func TestAPostDeletedAfterTheCutAnswersItsOwnEventsWithNoBody(t *testing.T) {
	t.Parallel()
	world, takeCut := newAsOfThreadWorld(t, "ASDE")
	handler := world.handler
	handbook := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/projects/ASDE/artifacts", map[string]string{
		"name": "handbook.md", "content": "# Handbook\n\nThe handbook.\n",
	}, "alice")).Artifact

	early := world.comment(t, map[string]any{"body": "A note its author withdrew before the cut: heron."})
	asOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+early, nil, "alice")
	comment := world.comment(t, map[string]any{"body": "A note its author withdraws later: zebrafinch."})
	remark := decodeBody[model.Comment](t, asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+handbook.ID+"/comments",
		map[string]any{"body": "A remark its author withdraws later: plover."}, "alice")).ID
	message := world.message(t, map[string]any{"body": "A message its author withdraws later: kingfisher."}, "alice").ID
	reply := world.message(t, map[string]any{"body": "Bob quotes it before it goes.", "in_reply_to": message}, "bob").ID
	edited := world.message(t, map[string]any{"body": "The draft as first written."}, "alice").ID
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+edited, map[string]any{"body": "The draft as edited before the cut."}, "alice")
	world.settle(t)

	logs := []struct{ route, target string }{
		{"GET /api/v1/issues/{key}/events", "/api/v1/issues/" + world.issue + "/events"},
		{"GET /api/v1/artifacts/{id}/events", "/api/v1/artifacts/" + handbook.ID + "/events"},
		{"GET /api/v1/events/log", "/api/v1/events/log?after=0"},
	}
	then := make([]asOfAnswer, len(logs))
	for index, log := range logs {
		if then[index] = documentRead(t, handler, log.target); then[index].status != http.StatusOK {
			t.Fatalf("GET %s at the cut: status=%d body=%s", log.target, then[index].status, then[index].body)
		}
	}
	cut := takeCut()
	awaitDatabasePast(t, world.served.deps.Store, cut.Time())

	for _, deleted := range []string{"/api/v1/comments/" + comment, "/api/v1/comments/" + remark, "/api/v1/messages/" + message} {
		asOfWrite(t, handler, http.MethodDelete, deleted, nil, "alice")
	}
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+edited, map[string]any{"body": "The draft as edited after the cut."}, "alice")
	world.settle(t)
	posts := &asOfWorld{deleted: map[string]string{comment: "zebrafinch", remark: "plover", message: "kingfisher"}}

	for index, log := range logs {
		t.Run(log.route, func(t *testing.T) {
			if present := documentRead(t, handler, log.target); bytes.Equal(present.body, then[index].body) {
				t.Fatalf("GET %s reads at the present what it read at the cut: the deletes after the cut moved nothing it reads", log.target)
			}
			asOf := documentRead(t, handler, withAsOf(t, log.target, cut))
			comparison := asOfComparison{route: log.route, cut: cut, world: posts}
			for _, problem := range comparison.problems(then[index], asOf) {
				t.Error(problem)
			}
			if named := asOf.header.Get(contracts.DispatchAsOfAbsentHeader); named != "/*/payload/body" {
				t.Errorf("%s = %q, want /*/payload/body alone: the page holds the events of a post deleted after the cut and no ask",
					contracts.DispatchAsOfAbsentHeader, named)
			}
			for id, word := range posts.deleted {
				for _, payload := range loggedPayloads(t, asOf.body, id) {
					deletedAt, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(payload["deleted_at"]))
					if _, holds := payload["body"]; holds || !deletedAt.After(cut.Time()) {
						t.Errorf("an event of post %s (%s), deleted after the cut, reads %v as of the cut, want no body and the delete after the cut",
							id, word, payload)
					}
				}
			}
		})
	}

	issueLog := then[0].body
	asOf := documentRead(t, handler, withAsOf(t, logs[0].target, cut))
	quoted := loggedPayloads(t, asOf.body, reply)
	if len(quoted) != 1 || !strings.Contains(fmt.Sprint(quoted[0]["reply_body"]), "kingfisher") {
		t.Errorf("the reply's events as of the cut are %v, want one that keeps its preview of the message it quoted", quoted)
	}
	present := documentRead(t, handler, logs[0].target)
	for index, payload := range loggedPayloads(t, asOf.body, edited) {
		atTheCut, now := loggedPayloads(t, issueLog, edited)[index], loggedPayloads(t, present.body, edited)[index]
		if payload["body"] != atTheCut["body"] || payload["edited_at"] != atTheCut["edited_at"] {
			t.Errorf("event %d of the edited message reads body %v edited at %v as of the cut, want %v edited at %v, as written then",
				index, payload["body"], payload["edited_at"], atTheCut["body"], atTheCut["edited_at"])
		}
		if now["edited_at"] == atTheCut["edited_at"] {
			t.Errorf("event %d of the edited message carries the edit mark %v at the present too: the edit after the cut moved nothing", index, now["edited_at"])
		}
	}

	var held []string
	for _, id := range []string{early, edited} {
		var events []model.Event
		if err := json.Unmarshal(issueLog, &events); err != nil {
			t.Fatalf("decode the issue's log: %v", err)
		}
		for _, event := range events {
			if payload, _ := event.Payload.(map[string]any); payload != nil && payload["id"] == id {
				held = append(held, strconv.FormatInt(event.ID, 10))
			}
		}
	}
	page := documentRead(t, handler, withAsOf(t, logs[0].target+"?ids="+strings.Join(held, ","), cut))
	if page.status != http.StatusOK || page.header.Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("the page of events %v as of the cut: status=%d %s=%q body=%s", held, page.status,
			contracts.DispatchAsOfHeader, page.header.Get(contracts.DispatchAsOfHeader), abbreviateAnswer(page.body))
	}
	if named := page.header.Get(contracts.DispatchAsOfAbsentHeader); named != "" {
		t.Errorf("the page of events %v names %s %q, want nothing: no post of it was deleted after the cut", held, contracts.DispatchAsOfAbsentHeader, named)
	}
	for _, payload := range loggedPayloads(t, page.body, early) {
		deletedAt, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(payload["deleted_at"]))
		if body, holds := payload["body"]; (holds && body != "") || deletedAt.IsZero() || deletedAt.After(cut.Time()) {
			t.Errorf("an event of the comment deleted before the cut reads %v as of the cut, want no body and its delete before the cut", payload)
		}
	}
}

func TestAPastTimeEventLogPageStopsAtTheCut(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASDL", "name": "The log at a cut"}, "alice")
	issue := asOfIssue(t, handler, map[string]any{"project": "ASDL", "title": "A log read at a cut"}).Key
	comment := func(body string) {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice")
	}
	for index := range 3 {
		comment(fmt.Sprintf("Written before the cut, %d.", index))
	}
	settleServed(t, served)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	for index := range 3 {
		comment(fmt.Sprintf("Written after the cut, %d.", index))
	}
	settleServed(t, served)

	ctx := t.Context()
	var atTheCut []int64
	rows, err := database.Pool.Query(ctx, `select id from events where created_at <= $1 order by id`, cut.Time())
	if err != nil {
		t.Fatalf("read the events at the cut: %v", err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read the events at the cut: %v", err)
		}
		atTheCut = append(atTheCut, id)
	}
	if rows.Close(); rows.Err() != nil {
		t.Fatalf("read the events at the cut: %v", rows.Err())
	}
	var later int
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where created_at > $1`, cut.Time()).Scan(&later); err != nil || later == 0 || len(atTheCut) < 3 {
		t.Fatalf("the log holds %d events at the cut and %d after it (%v), want both", len(atTheCut), later, err)
	}
	newest := slices.Max(atTheCut)

	var paged []int64
	after := int64(0)
	for range len(atTheCut) + 2 {
		target := "/api/v1/events/log?after=" + strconv.FormatInt(after, 10) + "&limit=2"
		page := documentRead(t, handler, withAsOf(t, target, cut))
		if page.status != http.StatusOK || page.header.Get(contracts.DispatchAsOfHeader) != cut.String() {
			t.Fatalf("GET %s as of the cut: status=%d %s=%q body=%s", target, page.status,
				contracts.DispatchAsOfHeader, page.header.Get(contracts.DispatchAsOfHeader), abbreviateAnswer(page.body))
		}
		ids := loggedEventIDs(t, page.body)
		if len(ids) == 0 {
			break
		}
		paged = append(paged, ids...)
		after = ids[len(ids)-1]
	}
	if !slices.Equal(paged, atTheCut) {
		t.Errorf("the pages of the log as of the cut hold the events %v, want the events at the cut, %v", paged, atTheCut)
	}
	beyond := "/api/v1/events/log?after=" + strconv.FormatInt(newest, 10)
	if ids := loggedEventIDs(t, documentRead(t, handler, beyond).body); len(ids) == 0 {
		t.Errorf("GET %s at the present holds no event, want the events written after the cut", beyond)
	}
	if ids := loggedEventIDs(t, documentRead(t, handler, withAsOf(t, beyond, cut)).body); len(ids) != 0 {
		t.Errorf("GET %s as of the cut holds the events %v, want none: none is at or before the cut", beyond, ids)
	}

	var issueAtTheCut []int64
	if err := database.Pool.QueryRow(ctx, `select array_agg(id order by seq desc) from events where issue_key = $1 and created_at <= $2`,
		issue, cut.Time()).Scan(&issueAtTheCut); err != nil {
		t.Fatalf("read the issue's events at the cut: %v", err)
	}
	newestFirst := "/api/v1/issues/" + issue + "/events?order=desc&limit=2"
	if ids := loggedEventIDs(t, documentRead(t, handler, withAsOf(t, newestFirst, cut)).body); !slices.Equal(ids, issueAtTheCut[:2]) {
		t.Errorf("GET %s as of the cut holds the events %v, want the issue's two newest at the cut, %v", newestFirst, ids, issueAtTheCut[:2])
	}
}

// If this test fails because it is brittle, delete it.
func TestAPastTimeEventLogPageUnderTheFallbackHorizonPool(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	testwait.Receive(t, "the server's boot mark before selecting the shared horizon", served.bootMark)
	shared := events.NewHorizon(database.Pool)
	served.eventHorizon = shared
	if served.horizon() != shared {
		t.Fatal("the fallback-pool fixture did not select its shared request pool horizon")
	}
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASDH", "name": "The log on the shared pool"}, "alice")
	settleServed(t, served)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASDI", "name": "Written after the cut"}, "alice")
	settleServed(t, served)

	var atTheCut, afterTheCut []int64
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(id order by id) filter (where created_at <= $1), '{}'::bigint[]),
		       coalesce(array_agg(id order by id) filter (where created_at > $1), '{}'::bigint[])
		from events
	`, cut.Time()).Scan(&atTheCut, &afterTheCut); err != nil || len(atTheCut) == 0 || len(afterTheCut) == 0 {
		t.Fatalf("read the fixture's events at and after the cut: %v, %v, %v; want both", atTheCut, afterTheCut, err)
	}

	page := documentRead(t, handler, withAsOf(t, "/api/v1/events/log?after=0", cut))
	if page.status != http.StatusOK || page.header.Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("GET /api/v1/events/log as of the cut on the shared pool: status=%d %s=%q body=%s", page.status,
			contracts.DispatchAsOfHeader, page.header.Get(contracts.DispatchAsOfHeader), abbreviateAnswer(page.body))
	}
	if ids := loggedEventIDs(t, page.body); !slices.Equal(ids, atTheCut) {
		t.Errorf("GET /api/v1/events/log as of the cut on the shared pool holds %v, want exactly %v and none of the later events %v", ids, atTheCut, afterTheCut)
	}
	present := documentRead(t, handler, "/api/v1/events/log?after="+strconv.FormatInt(slices.Max(atTheCut), 10))
	if ids := loggedEventIDs(t, present.body); present.status != http.StatusOK || !slices.Equal(ids, afterTheCut) {
		t.Errorf("the present log after the cut's newest event answers %d with %v, want 200 with %v", present.status, ids, afterTheCut)
	}
}

func TestAnIssueLogETagAtACutIsNotThePresentsETag(t *testing.T) {
	t.Parallel()
	world, takeCut := newAsOfThreadWorld(t, "ASDT")
	world.comment(t, map[string]any{"body": "Written before the cut."})
	target := "/api/v1/issues/" + world.issue + "/events"
	world.settle(t)
	thenRead := listRead(t, world.handler, target, listReadOptions{})
	present := listETagOf(t, thenRead, "the issue's log at the cut")
	then := thenRead.Body.Bytes()
	cut := takeCut()
	awaitDatabasePast(t, world.served.deps.Store, cut.Time())

	read := func(what, target, etag string) (int, string, []byte) {
		t.Helper()
		response := listRead(t, world.handler, target, listReadOptions{etag: etag})
		if strings.Contains(target, "as_of=") && response.Header().Get(contracts.DispatchAsOfHeader) == "" {
			t.Errorf("%s answered %d with no %s: the route answers the present", what, response.Code, contracts.DispatchAsOfHeader)
		}
		return response.Code, response.Header().Get("ETag"), response.Body.Bytes()
	}
	status, atTheCut, body := read("the log as of the cut, holding the present's ETag", withAsOf(t, target, cut), present)
	if status != http.StatusOK || !bytes.Equal(body, then) {
		t.Fatalf("the log as of the cut, holding the present's ETag: status=%d body=%s, want 200 and the log read at the cut", status, abbreviateAnswer(body))
	}
	if atTheCut == "" || atTheCut == present {
		t.Fatalf("the log as of the cut goes out under the ETag %q, and the present log under %q: want an ETag of its own", atTheCut, present)
	}
	if status, _, _ := read("the log as of the cut, holding its ETag", withAsOf(t, target, cut), atTheCut); status != http.StatusNotModified {
		t.Errorf("the log as of the cut, holding its own ETag: status=%d, want 304", status)
	}
	later := takeCut()
	if status, etag, _ := read("the log as of a later cut, holding the first cut's ETag", withAsOf(t, target, later), atTheCut); status != http.StatusOK || etag == atTheCut {
		t.Errorf("the log as of a later cut, holding the first cut's ETag: status=%d ETag=%q, want 200 under an ETag of its own", status, etag)
	}

	world.comment(t, map[string]any{"body": "Written after the cut."})
	world.settle(t)
	if status, etag, body := read("the present log, holding the ETag at the cut", target, atTheCut); status != http.StatusOK || etag == atTheCut || bytes.Equal(body, then) {
		t.Errorf("the present log, holding the ETag at the cut: status=%d ETag=%q, want 200 holding the comment written after the cut under the present's ETag", status, etag)
	}
	if status, _, _ := read("the present log, holding the present's ETag at the cut", target, present); status != http.StatusOK {
		t.Errorf("the present log, holding the ETag the present had at the cut: status=%d, want 200: a comment moved it", status)
	}
	if status, etag, body := read("the log as of the cut after a later write", withAsOf(t, target, cut), ""); status != http.StatusOK || etag != atTheCut || !bytes.Equal(body, then) {
		t.Errorf("the log as of the cut after a later write: status=%d ETag=%q body=%s, want 200 under %q holding the log read at the cut",
			status, etag, abbreviateAnswer(body), atTheCut)
	}
}

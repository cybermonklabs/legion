package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type eventLogRow struct {
	ID         int64   `json:"id"`
	Type       string  `json:"type"`
	IssueKey   *string `json:"issue_key"`
	ArtifactID *string `json:"artifact_id"`
	Project    string  `json:"project"`
}

func readEventLogPage(t *testing.T, handler http.Handler, query string) ([]eventLogRow, map[int64]json.RawMessage) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/events/log%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	raw := decodeBody[[]json.RawMessage](t, response)
	rows := make([]eventLogRow, len(raw))
	byID := make(map[int64]json.RawMessage, len(raw))
	for index, event := range raw {
		if err := json.Unmarshal(event, &rows[index]); err != nil {
			t.Fatalf("decode event %s: %v", event, err)
		}
		byID[rows[index].ID] = event
	}
	return rows, byID
}

func readEventLogBehindHorizon(t *testing.T, handler http.Handler, database *store.Store, what string, holds func([]eventLogRow) bool) ([]eventLogRow, map[int64]json.RawMessage) {
	t.Helper()
	type page struct {
		rows []eventLogRow
		byID map[int64]json.RawMessage
	}
	read := awaitHorizonRead(t, database, what, func() page {
		rows, byID := readEventLogPage(t, handler, "")
		return page{rows: rows, byID: byID}
	}, func(read page) bool { return holds(read.rows) }, func(read page) string { return fmt.Sprintf("%+v", read.rows) })
	return read.rows, read.byID
}

func TestEventLogPagesEveryEventAcrossOwnersInIDOrder(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "CORE", "Logged issue", "A spec")
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which path?",
		"actor":    sessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := decodeBody[model.Ask](t, response)
	document := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	owners := func(rows []eventLogRow) (sawProject, sawIssue, sawDocument bool) {
		for _, row := range rows {
			switch {
			case row.Type == "project.created" && row.IssueKey == nil && row.ArtifactID == nil && row.Project == "CORE":
				sawProject = true
			case row.IssueKey != nil && *row.IssueKey == issue.Key:
				sawIssue = true
			case row.Type == "artifact.created" && row.IssueKey == nil && row.ArtifactID != nil && *row.ArtifactID == document.ID:
				sawDocument = true
			}
		}
		return sawProject, sawIssue, sawDocument
	}
	rows, logged := readEventLogBehindHorizon(t, handler, database, "the event log, with the project's, the issue's and the document's events", func(rows []eventLogRow) bool {
		sawProject, sawIssue, sawDocument := owners(rows)
		return sawProject && sawIssue && sawDocument
	})
	for index, row := range rows {
		if index > 0 && row.ID <= rows[index-1].ID {
			t.Fatalf("event %d has id %d after id %d; want ascending ids", index, row.ID, rows[index-1].ID)
		}
		var fields struct {
			QuestionDocument    json.RawMessage `json:"question_document"`
			AskQuestionDocument json.RawMessage `json:"ask_question_document"`
		}
		if err := json.Unmarshal(logged[row.ID], &fields); err != nil {
			t.Fatalf("decode logged event %d: %v", row.ID, err)
		}
		if len(fields.QuestionDocument) != 0 || len(fields.AskQuestionDocument) != 0 {
			t.Fatalf("global event %d carries reader-specific fields: %s", row.ID, logged[row.ID])
		}
	}

	askDocument, err := json.Marshal(issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("encode the spec's id: %v", err)
	}
	sawAsk := false
	for _, owner := range []string{"/api/v1/issues/" + issue.Key + "/events", "/api/v1/artifacts/" + document.ID + "/events"} {
		response := dispatchRequest(t, handler, http.MethodGet, owner, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", owner, response.Code, response.Body.String())
		}
		listed := decodeBody[[]json.RawMessage](t, response)
		if len(listed) == 0 {
			t.Fatalf("GET %s listed no events", owner)
		}
		for _, event := range listed {
			var row struct {
				eventLogRow
				Payload struct {
					ID json.RawMessage `json:"id"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(event, &row); err != nil {
				t.Fatalf("decode %s event %s: %v", owner, event, err)
			}
			got, ok := logged[row.ID]
			if !ok {
				t.Fatalf("event %d is %s on %s and not in the event log", row.ID, event, owner)
			}
			readerOnly := ""
			if row.Type == "ask.opened" && string(row.Payload.ID) == `"`+ask.ID+`"` {
				readerOnly, sawAsk = `,"question_document":`+string(askDocument), true
			}
			if want := strings.TrimSuffix(string(got), "}") + readerOnly + "}"; string(event) != want {
				t.Fatalf("event %d is %s on %s, want %s: the event log's %s with the members its reader alone is answered", row.ID, event, owner, want, got)
			}
		}
	}
	if !sawAsk {
		t.Fatalf("GET /api/v1/issues/%s/events listed no ask.opened event of ask %s", issue.Key, ask.ID)
	}
}

func TestEventLogPagesByAfterWithoutGapOrRepeat(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "CORE", "Paged issue", "A spec")
	for index := range 3 {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": fmt.Sprintf("comment %d", index),
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create comment: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	createProjectDocument(t, handler, "CORE", "Paged notes", "# Paged notes\n")

	whole, _ := readEventLogBehindHorizon(t, handler, database, "the event log, at least 5 events to page", func(rows []eventLogRow) bool {
		return len(rows) >= 5
	})
	var paged []eventLogRow
	after := int64(0)
	for {
		page, _ := readEventLogPage(t, handler, fmt.Sprintf("?after=%d&limit=2", after))
		paged = append(paged, page...)
		if len(page) < 2 {
			break
		}
		after = page[len(page)-1].ID
	}
	if len(paged) != len(whole) {
		t.Fatalf("paged %d events, one page holds %d", len(paged), len(whole))
	}
	for index := range whole {
		if paged[index].ID != whole[index].ID {
			t.Fatalf("paged event %d has id %d; one page has %d there", index, paged[index].ID, whole[index].ID)
		}
	}

	from := whole[1].ID
	rest, _ := readEventLogPage(t, handler, fmt.Sprintf("?after=%d", from))
	if len(rest) != len(whole)-2 || rest[0].ID != whole[2].ID {
		t.Fatalf("after=%d answered %+v; want the events after it, starting at id %d", from, rest, whole[2].ID)
	}
}

func TestEventLogRefusesAnInvalidQuery(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	for _, query := range []string{"?after=-1", "?after=x", "?limit=0", "?limit=1001", "?limit=x"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log"+query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/v1/events/log%s: status=%d body=%s; want 400", query, response.Code, response.Body.String())
		}
		if code := decodeBody[map[string]any](t, response)["code"]; code != "INVALID_QUERY" {
			t.Fatalf("GET /api/v1/events/log%s: code=%v; want INVALID_QUERY", query, code)
		}
	}
}

func TestEventLogRefusesAnUnauthenticatedCallerAsTheLiveSocketDoes(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	socket := dispatchRequest(t, handler, http.MethodGet, "/ws/live", nil, "")
	log := dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, "")
	if socket.Code != http.StatusUnauthorized || log.Code != socket.Code || log.Body.String() != socket.Body.String() {
		t.Fatalf("anonymous event log: %d %s; the live socket answers %d %s", log.Code, log.Body.String(), socket.Code, socket.Body.String())
	}
	if response := sessionRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil); response.Code != http.StatusOK {
		t.Fatalf("bearer event log: status=%d body=%s", response.Code, response.Body.String())
	}
}

type eventLogReader struct {
	name    string
	request func(target string) *http.Request
	ctx     context.Context
	who     model.Actor
}

func newEventLogRig(t *testing.T, serving testServerOptions) (*privateProjectRig, []eventLogReader) {
	t.Helper()
	rig := newPrivateProjectRig(t, serving)
	rig.makePrivate(t)
	const outsider = "bob@example.com"
	seedPeople(t, rig.database, outsider)
	person := func(login string) func(string) *http.Request {
		return func(target string) *http.Request {
			return withPerson(brokerRequest(t, http.MethodGet, target, nil, "", ""), login)
		}
	}
	readers := []eventLogReader{
		{name: "the server", ctx: withHeldViewer(t.Context(), *model.ServerViewer)},
		{name: "the private project's owner", request: person(brokerTestPerson)},
		{name: "a member outside the private project", request: person(outsider)},
		{name: "a token cut to one project", request: func(target string) *http.Request {
			return rig.caller.presenting(t, http.MethodGet, target, scopedToken, nil)
		}},
	}
	for index := range readers {
		reader := &readers[index]
		if reader.request == nil {
			continue
		}
		request := withAdmittedCaller(t, rig.served, reader.request("/api/v1/events/log"))
		reader.who = rig.served.requestReader(request)
		reader.ctx = withRequestViewer(request.Context(), reader.who)
		if _, err := rig.served.requestViewer(reader.ctx); err != nil {
			t.Fatalf("resolve what %s sees: %v", reader.name, err)
		}
	}
	return rig, readers
}

func TestEventLogReadsOnlyItsPage(t *testing.T) {
	t.Parallel()
	const newer, hiddenEach = 40_000, 40
	recorder := &storetest.StatementArgsRecorder{}
	rig, readers := newEventLogRig(t, testServerOptions{tracer: recorder})
	private := rig.issue(t, privateTestProject, "A hidden issue", nil)
	seedExec(t, rig.database, "no work of the triggers for 2,000 issues", `alter table issues disable trigger user`)
	seedExec(t, rig.database, "2,000 issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1001, 3000) n
	`, brokerTestProject)
	seedExec(t, rig.database, "no autovacuum of the events", `alter table events set (autovacuum_enabled = false)`)
	seed := func(from, through int) {
		t.Helper()
		seedExec(t, rig.database, fmt.Sprintf("events %d to %d", from, through), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select case when n % $5 = 1 then $2 else $1 || '-' || (1001 + n % 2000) end, 1000 + n,
				case when n % $5 = 1 then $6 else 'seeded' end, '{"kind":"user","id":"alice"}', '{}', false
			from generate_series($3::int, $4) n
		`, brokerTestProject, private, from, through, hiddenEach, model.StepRecordedEventType)
	}
	seed(1, 4_000)
	seedExec(t, rig.database, "statistics", `analyze events, issues, artifacts`)
	after := eventHead(t, rig.database)
	seed(4_001, 4_000+newer)
	head := eventHead(t, rig.database)
	if head != after+newer {
		t.Fatalf("the log holds %d events after event %d, want %d", head-after, after, newer)
	}

	requireRead := func(what string, most, mostIssues float64, read func() error) {
		t.Helper()
		before := len(recorder.Matching(eventFrom))
		err := read()
		sent := recorder.Matching(eventFrom)[before:]
		if err != nil || len(sent) != 1 {
			t.Fatalf("%s sent %d reads of the log, want 1: %v", what, len(sent), err)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, t.Context(), rig.database.Pool, explaintest.Statement(sent[0]), mode, "json")
			rows := map[string]float64{}
			for _, scan := range explaintest.ScanReads(t, plan) {
				rows[scan.Relation] += scan.RowsRead
			}
			t.Logf("%s under %s reads %.0f rows of events, %.0f of issues and %.0f of artifacts",
				what, mode, rows["events"], rows["issues"], rows["artifacts"])
			if rows["events"] == 0 || rows["events"] > most {
				t.Errorf("%s under %s reads %.0f rows of events, want 1 to %.0f:\n%s", what, mode, rows["events"], most, explaintest.Outline(t, plan))
			}
			if rows["issues"] > mostIssues {
				t.Errorf("%s under %s reads %.0f rows of issues, want at most %.0f:\n%s", what, mode, rows["issues"], mostIssues, explaintest.Outline(t, plan))
			}
		}
	}
	for _, statistics := range []string{"aged", "fresh"} {
		if statistics == "fresh" {
			seedExec(t, rig.database, "fresh statistics", `analyze events, issues, artifacts`)
		}
		for _, page := range []struct {
			name             string
			after            int64
			most, mostIssues float64
		}{
			{"a whole page", after, 2*maxEventReplay + 2*maxEventReplay/hiddenEach, maxEventReplay + 2*maxEventReplay/hiddenEach},
			{"one event", head - 1, 5, 2},
		} {
			what := fmt.Sprintf("%s of %d newer events with %s statistics", page.name, newer, statistics)
			for _, reader := range readers {
				requireRead(reader.name+" at "+what, page.most, page.mostIssues, func() error {
					_, err := rig.served.readEventsAfterID(reader.ctx, reader.who, page.after, head, maxEventReplay)
					return err
				})
			}
			requireRead("the relay at "+what, page.most, page.mostIssues, func() error {
				_, err := rig.served.readEventsAfterIDOnLog(t.Context(), model.Actor{}, page.after, eventMoment(t, rig.database, page.after), head, maxEventReplay)
				return err
			})
		}
	}
}

func eventMoment(t *testing.T, database *store.Store, id int64) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from events where id = $1`, id).Scan(&at); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read when event %d was written: %v", id, err)
	}
	return at
}

func TestEventLogAnswersEachReaderWhatItMaySeeOnEveryPage(t *testing.T) {
	t.Parallel()
	rig, readers := newEventLogRig(t, testServerOptions{})
	private := rig.issue(t, privateTestProject, "A hidden issue", nil)
	public := rig.issue(t, brokerTestProject, "A seen issue", nil)
	createProjectDocument(t, rig.handler, brokerTestProject, "Seen notes", "# Seen notes\n")
	first := eventHead(t, rig.database) + 1
	records := []struct{ owner, named string }{
		{private, ""}, {public, ""}, {"", private}, {"", public}, {"", ""}, {public, private}, {private, public},
	}
	recordIDs := make([][]int64, len(records))
	for index, record := range records {
		rows, err := rig.database.Pool.Query(t.Context(), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select nullif($1, ''), 1000 + $3 * 3 + n, kind, '{"kind":"user","id":"alice"}', jsonb_strip_nulls(jsonb_build_object('issue', nullif($2, ''))), false
			from unnest($4::text[]) with ordinality as written(kind, n) order by n
			returning id, type
		`, record.owner, record.named, index, []string{model.StepRecordedEventType, model.PlanRecordedEventType, "seeded"})
		if err != nil {
			t.Fatalf("seed the event log: %v", err)
		}
		for rows.Next() {
			var id int64
			var kind string
			if err := rows.Scan(&id, &kind); err != nil {
				rows.Close()
				t.Fatalf("read the seeded event: %v", err)
			}
			if kind != "seeded" {
				recordIDs[index] = append(recordIDs[index], id)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatalf("read the seeded events: %v", err)
		}
	}
	const directSession = "ses_event_log_other_person"
	seedExec(t, rig.database, "the direct conversation's session owner",
		`insert into session_owners (session_id, login) values ($1, 'bob@example.com')`, directSession)
	direct := seedConversationMessage(t, rig.database, model.Actor{Kind: "user", ID: "bob@example.com"},
		"A direct conversation with another person's session.", "session:"+directSession)
	seedExec(t, rig.database, "the direct conversation's event", `
		insert into events (seq, type, actor, payload, notify)
		select 1000, 'message.created', author, jsonb_build_object('id', id, 'target', target, 'body', body), false
		from messages where id = $1
	`, direct)
	createProjectDocument(t, rig.handler, brokerTestProject, "Later notes", "# Later notes\n")
	settleServed(t, rig.served)
	head := eventHead(t, rig.database)
	cut := databaseCut(t, rig.database)
	awaitDatabasePast(t, rig.database, cut.Time())
	rig.issue(t, brokerTestProject, "An issue after the cut", nil)
	settleServed(t, rig.served)
	rows, err := rig.database.Pool.Query(t.Context(), `select id from events where id <= $1 order by id`, head)
	if err != nil {
		t.Fatalf("list the events of the log: %v", err)
	}
	logged, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("list the events of the log: %v", err)
	}

	read := func(events []model.Event, err error) []model.Event {
		t.Helper()
		if err != nil {
			t.Fatalf("read the event log: %v", err)
		}
		return events
	}
	encode := func(events []model.Event) string {
		t.Helper()
		encoded, err := json.Marshal(events)
		if err != nil {
			t.Fatalf("encode the event log: %v", err)
		}
		return string(encoded)
	}
	pageOf := func(whole []model.Event, after, through int64, limit int) []model.Event {
		page := []model.Event{}
		for _, event := range whole {
			if event.ID > after && event.ID <= through && len(page) < limit {
				page = append(page, event)
			}
		}
		return page
	}
	pages := func(check func(after, through int64, limit int)) {
		for _, after := range []int64{0, first - 1, first, first + 7, head - 1, head, head + 1} {
			for _, through := range []int64{first, first + 9, head} {
				for _, limit := range []int{1, 4, maxEventReplay} {
					check(after, through, limit)
				}
			}
		}
	}
	answered := func(what string, request *http.Request) []string {
		t.Helper()
		response := rig.serve(request)
		requireTaken(t, what, response, http.StatusOK)
		var events []string
		for _, event := range decodeBody[[]json.RawMessage](t, response) {
			events = append(events, string(event))
		}
		return events
	}

	seen := map[string]struct {
		records []int
		direct  int
	}{
		"the server":                           {[]int{0, 1, 2, 3, 4, 5, 6}, 1},
		"the private project's owner":          {[]int{0, 1, 2, 3, 5, 6}, 1},
		"a member outside the private project": {[]int{1, 3, 5}, 1},
		"a token cut to one project":           {[]int{1, 3, 5}, 0},
	}
	for _, reader := range readers {
		want := seen[reader.name]
		var wantIDs []int64
		for _, index := range want.records {
			wantIDs = append(wantIDs, recordIDs[index]...)
		}
		slices.Sort(wantIDs)
		whole := read(rig.served.readEventsAfterID(reader.ctx, reader.who, 0, head, maxEventReplay))
		if hidden := 2*(len(records)-len(want.records)) + 1 - want.direct; len(whole) != len(logged)-hidden {
			t.Errorf("%s reads %d of the %d events in the log, want every event but the %d it may not see", reader.name, len(whole), len(logged), hidden)
		}
		pages(func(after, through int64, limit int) {
			got := encode(read(rig.served.readEventsAfterID(reader.ctx, reader.who, after, through, limit)))
			if page := encode(pageOf(whole, after, through, limit)); got != page {
				t.Errorf("%s after %d through %d limit %d reads %s, want %s", reader.name, after, through, limit, got, page)
			}
		})
		answers := map[string]string{"now": encode(whole)}
		if reader.request != nil {
			var standing []string
			for _, event := range answered(reader.name+" reads the log", reader.request("/api/v1/events/log?after=0")) {
				var row eventLogRow
				if err := json.Unmarshal([]byte(event), &row); err != nil {
					t.Fatalf("decode event %s: %v", event, err)
				}
				if row.ID <= head {
					standing = append(standing, event)
				}
			}
			past := answered(reader.name+" reads the log at the cut", reader.request(withAsOf(t, "/api/v1/events/log?after=0", cut)))
			answers["at the cut"] = "[" + strings.Join(past, ",") + "]"
			if then := "[" + strings.Join(standing, ",") + "]"; answers["at the cut"] != then {
				t.Errorf("%s at the cut is answered %s, want the events it reads now up to the cut, %s", reader.name, answers["at the cut"], then)
			}
		}
		for when, answer := range answers {
			var events []eventLogRow
			if err := json.Unmarshal([]byte(answer), &events); err != nil {
				t.Fatalf("decode %s %s: %v", reader.name, when, err)
			}
			var gotIDs []int64
			for _, event := range events {
				if event.Type == model.StepRecordedEventType || event.Type == model.PlanRecordedEventType {
					gotIDs = append(gotIDs, event.ID)
				}
			}
			if fmt.Sprint(gotIDs) != fmt.Sprint(wantIDs) {
				t.Errorf("%s %s reads workflow records %v, want seeded visible records %v", reader.name, when, gotIDs, wantIDs)
			}
			if held := strings.Count(answer, `"type":"message.created"`); held != want.direct {
				t.Errorf("%s %s reads %d direct conversation events, want %d", reader.name, when, held, want.direct)
			}
		}
	}

	relayed := read(rig.served.readEventsAfterIDOnLog(t.Context(), model.Actor{}, 0, time.Time{}, head, maxEventReplay))
	ids := make([]int64, len(relayed))
	for index, event := range relayed {
		ids[index] = event.ID
	}
	if fmt.Sprint(ids) != fmt.Sprint(logged) {
		t.Errorf("the relay reads the events %v, want every event in the log, %v", ids, logged)
	}
	pages(func(after, through int64, limit int) {
		at := eventMoment(t, rig.database, after)
		for _, afterAt := range []time.Time{at, at.Add(time.Second)} {
			page := []model.Event{}
			if after == 0 || !at.IsZero() && afterAt.Equal(at) {
				page = pageOf(relayed, after, through, limit)
			}
			got := encode(read(rig.served.readEventsAfterIDOnLog(t.Context(), model.Actor{}, after, afterAt, through, limit)))
			if want := encode(page); got != want {
				t.Errorf("the relay after %d of %s through %d limit %d reads %s, want %s", after, afterAt, through, limit, got, want)
			}
		}
	})
}

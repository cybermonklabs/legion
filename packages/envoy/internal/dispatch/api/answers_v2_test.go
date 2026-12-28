package api

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func personOrNone(person *string) string {
	if person == nil {
		return "nobody (null or absent)"
	}
	return *person
}

func v2AnswersRead(t *testing.T, handler http.Handler, login, query string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's answers on /api/v2%s: status=%d body=%s", login, query, response.Code, response.Body.String())
	}
	return response
}

func v2AnswerPage(t *testing.T, response *httptest.ResponseRecorder) ([]map[string]json.RawMessage, int) {
	t.Helper()
	var read struct {
		Items []map[string]json.RawMessage `json:"items"`
		Total int                          `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode a read of /api/v2's answers: %v", err)
	}
	return read.Items, read.Total
}

func itemMember[T any](t *testing.T, item map[string]json.RawMessage, name string) T {
	t.Helper()
	raw, present := item[name]
	if !present {
		t.Fatalf("an item of /api/v2's answers read has no %s: %v", name, item)
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s of an item of /api/v2's answers read: %v", name, err)
	}
	return value
}

func sameDoneToken(left, right *doneToken) bool {
	if left == nil || right == nil {
		return left == right
	}
	return left.Session == right.Session && left.TokenName == right.TokenName &&
		(left.Scopes == nil) == (right.Scopes == nil) && slices.Equal(left.Scopes, right.Scopes)
}

type v2Change struct {
	AnswerEventID int64       `json:"answer_event_id"`
	At            time.Time   `json:"at"`
	By            model.Actor `json:"by"`
}

type v2Agreement struct {
	AgreedAt     time.Time  `json:"agreed_at"`
	Change       *v2Change  `json:"change"`
	ThroughToken *markToken `json:"through_token"`
}

func encodedMark(t *testing.T, mark *v2Agreement) string {
	t.Helper()
	if mark == nil {
		return "null"
	}
	held := *mark
	held.AgreedAt = held.AgreedAt.UTC()
	if held.Change != nil {
		change := *held.Change
		change.At = change.At.UTC()
		held.Change = &change
	}
	encoded, err := json.Marshal(held)
	if err != nil {
		t.Fatalf("encode the mark %+v: %v", held, err)
	}
	return string(encoded)
}

type recordedAnswer struct {
	event int64
	at    time.Time
	by    model.Actor
}

func recordedAnswersOf(t *testing.T, database *store.Store, askID string) []recordedAnswer {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, (payload->'answer'->>'at')::timestamptz, actor
		from events where type = 'ask.answered' and payload->>'id' = $1 order by id`, askID)
	if err != nil {
		t.Fatalf("read ask %s's answer events: %v", askID, err)
	}
	defer rows.Close()
	var answers []recordedAnswer
	for rows.Next() {
		var answer recordedAnswer
		var actor []byte
		if err := rows.Scan(&answer.event, &answer.at, &actor); err != nil {
			t.Fatalf("scan an answer event of ask %s: %v", askID, err)
		}
		if err := json.Unmarshal(actor, &answer.by); err != nil {
			t.Fatalf("decode the actor of answer event %d: %v", answer.event, err)
		}
		answers = append(answers, answer)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ask %s's answer events: %v", askID, err)
	}
	return answers
}

func requirePageRefused(t *testing.T, contract *tourContract, route apiRoute, response *httptest.ResponseRecorder, what string, index int, item map[string]json.RawMessage) {
	t.Helper()
	var page map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode a read of /api/v2's answers: %v", err)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(page["items"], &items); err != nil || index >= len(items) {
		t.Fatalf("UNKNOWN: the page holds no item %d to replace with %s: %v", index, what, err)
	}
	edited, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	items[index] = edited
	if page["items"], err = json.Marshal(items); err != nil {
		t.Fatalf("encode the page's items: %v", err)
	}
	body, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("encode the page: %v", err)
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("read the page back: %v", err)
	}
	schema := contract.schemaAt(t, "paths", route.Pattern, strings.ToLower(route.Method), "responses", "200", "content", "application/json", "schema")
	if err := schema.Validate(value); err == nil {
		t.Errorf("the committed document's schema of %s %s holds a page whose item %d is %s: %s", route.Method, route.Pattern, index, what, edited)
	}
}

// One page of /api/v2's answers holds both kinds of item and holds to the committed document,
// which refuses that page with its marked answer's agreement taken off or with that agreement on
// its reply. Each answer carries alice's own mark as her writes made it, member by member: the
// time and the token her mark's PUT answered, which is the mark's and not the answer's (two
// answers are marked another way than they were given), and the first answer the ask took after
// it as the database records that answer (the changed ask takes two); /api/v1's agreements read
// gives each mark alike. bob's mark on one of her answers is not hers. Every page of one item is
// the item the whole read holds at its offset, and the page past the last item holds none; each
// carries the whole read's total.
func TestTheAnswersReadOnAPIV2CarriesTheCallersOwnMarkOnEachAnswer(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	route, mounted := tourRouteIndex(served)[http.MethodGet+" /api/v2/me/answers"]
	if !mounted {
		t.Fatal("the server mounts no GET /api/v2/me/answers")
	}
	issue := createInteractionIssue(t, handler, "MARKS", "Marks on the answers read", "A spec")
	proxy := mintPersonalToken(t, handler, "alice", "owner-proxy", []string{model.ScopePerson, model.ScopeApprove})
	answered := func(question string, throughToken bool) (string, int64) {
		ask := openAskAs(t, handler, issue.Key, "session-asking", question)
		if throughToken {
			tokenAnswer(t, handler, ask, proxy.Token, "session-owner-proxy", "Yes")
		} else {
			browserAnswer(t, handler, ask, "alice", "Yes", nil)
		}
		return ask, answerEventIDsOf(t, database, ask)[0]
	}
	written := map[int64]agreementWrite{}
	markAnswer := func(ask string, event int64, throughToken bool) {
		if throughToken {
			written[event] = tokenMarks(t, handler, proxy.Token, "session-owner-proxy", ask, event, true)
		} else {
			written[event] = agreeWith(t, handler, "alice", ask, event, true)
		}
	}
	crossed := 0
	for _, way := range []struct {
		question                     string
		answeredByToken, markByToken bool
	}{
		{"Answered and marked in the browser?", false, false},
		{"Answered and marked through the token?", true, true},
		{"Answered in the browser and marked through the token?", false, true},
		{"Answered through the token and marked in the browser?", true, false},
	} {
		ask, event := answered(way.question, way.answeredByToken)
		markAnswer(ask, event, way.markByToken)
		if way.answeredByToken != way.markByToken {
			crossed++
		}
	}
	if crossed != 2 {
		t.Fatalf("UNKNOWN: %d of alice's marks are made another way than their answer was given, want 2: "+
			"without them a mark's token taken from its answer passes", crossed)
	}
	bobMarked, bobEvent := answered("Marked by bob alone?", false)
	agreeWith(t, handler, "bob", bobMarked, bobEvent, true)
	changed, firstEvent := answered("Changed after the mark?", false)
	markAnswer(changed, firstEvent, false)
	first := doneRowOf(t, doneAnswers(t, handler, "alice"), changed, "answer")
	browserAnswer(t, handler, changed, "alice", "No", &first.Answer.At)
	answers := doneRowsOf(doneAnswers(t, handler, "alice"), changed, "answer")
	current := slices.IndexFunc(answers, func(row doneRow) bool { return row.Current })
	if current < 0 {
		t.Fatalf("UNKNOWN: no answer of ask %s is current after its change: %+v", changed, answers)
	}
	browserAnswer(t, handler, changed, "alice", "Yes", &answers[current].Answer.At)
	events := recordedAnswersOf(t, database, changed)
	if len(events) != 3 {
		t.Fatalf("UNKNOWN: ask %s took %d answers, want the marked one and two after it: "+
			"with one later answer, the first and the newest are the same", changed, len(events))
	}
	change, last := events[1], events[2]
	if events[0].event != firstEvent || !change.at.After(events[0].at) || !last.at.After(change.at) {
		t.Fatalf("UNKNOWN: ask %s's answers %+v are not the marked answer %d and two later ones, each after the one before", changed, events, firstEvent)
	}
	changes := map[int64]*v2Change{firstEvent: {AnswerEventID: change.event, At: change.at, By: change.by}}
	if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": bobMarked, "body": "Alice's reply.",
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies: status=%d body=%s", replied.Code, replied.Body.String())
	}

	response := v2AnswersRead(t, handler, "alice", "?limit=200")
	contract := newTourContract(t)
	contract.hold(t, route, response)
	full, total := v2AnswerPage(t, response)
	kinds := map[string]int{}
	agreements := map[int64]*v2Agreement{}
	markedAt, replyAt := -1, -1
	for index, item := range full {
		kind := itemMember[string](t, item, "kind")
		kinds[kind]++
		if kind == "reply" {
			replyAt = index
			continue
		}
		event := itemMember[int64](t, item, "event_id")
		agreements[event] = itemMember[*v2Agreement](t, item, "agreement")
		if agreements[event] != nil {
			markedAt = index
		}
	}
	if len(full) != 9 || total != len(full) || kinds["answer"] != 8 || kinds["reply"] != 1 || len(agreements) != 8 {
		t.Fatalf("alice's page on /api/v2 holds %d items of kinds %v and total %d, want her eight answers and one reply on one page",
			len(full), kinds, total)
	}
	for event := range written {
		if _, listed := agreements[event]; !listed {
			t.Fatalf("alice's mark on answer event %d is on no answer of her page on /api/v2", event)
		}
	}
	for event, got := range agreements {
		write, marked := written[event]
		if !marked {
			if got != nil {
				t.Fatalf("answer event %d carries agreement %s, want null: alice made no mark on it", event, encodedMark(t, got))
			}
			continue
		}
		if write.AgreedAt == nil {
			t.Fatalf("UNKNOWN: alice's mark on answer event %d answered no agreed_at: %+v", event, write)
		}
		agreedAt, err := time.Parse(time.RFC3339Nano, *write.AgreedAt)
		if err != nil {
			t.Fatalf("alice's mark on answer event %d answered agreed_at %q, no RFC 3339 time: %v", event, *write.AgreedAt, err)
		}
		want := encodedMark(t, &v2Agreement{AgreedAt: agreedAt, Change: changes[event], ThroughToken: write.ThroughToken})
		if held := encodedMark(t, got); held != want {
			t.Fatalf("answer event %d carries agreement %s, want alice's mark as her write made it and the ask's first later answer: %s",
				event, held, want)
		}
	}

	withoutMark := maps.Clone(full[markedAt])
	delete(withoutMark, "agreement")
	requirePageRefused(t, contract, route, response, "an answer with no agreement", markedAt, withoutMark)
	replyWithMark := maps.Clone(full[replyAt])
	replyWithMark["agreement"] = full[markedAt]["agreement"]
	requirePageRefused(t, contract, route, response, "a reply that carries an answer's agreement", replyAt, replyWithMark)

	marks := map[int64]agreementRow{}
	for _, row := range agreementsOf(t, handler, "alice", "").Rows {
		marks[row.AnswerEventID] = row
	}
	if len(marks) != len(written) {
		t.Fatalf("alice's agreements on /api/v1 = %+v, want her %d marks", marks, len(written))
	}
	for event, mark := range marks {
		want := encodedMark(t, &v2Agreement{AgreedAt: mark.AgreedAt, Change: (*v2Change)(mark.Change), ThroughToken: mark.ThroughToken})
		if held := encodedMark(t, agreements[event]); held != want {
			t.Fatalf("answer event %d carries agreement %s, want alice's mark as /api/v1's agreements read gives it: %s", event, held, want)
		}
	}

	for offset := range len(full) + 1 {
		paged, pagedTotal := v2AnswerPage(t, v2AnswersRead(t, handler, "alice", "?limit=1&offset="+strconv.Itoa(offset)))
		want := "[]"
		if offset < len(full) {
			item, _ := json.Marshal(full[offset])
			want = "[" + string(item) + "]"
		}
		if got, _ := json.Marshal(paged); string(got) != want || pagedTotal != total {
			t.Fatalf("the page at offset %d = %s with total %d, want %s with the whole read's total %d", offset, got, pagedTotal, want, total)
		}
	}
}

// A read of /api/v2's answers reads its page and the caller's marks on it in one snapshot: a mark
// alice commits after the page read and before the marks read is not on that read's page, and is
// on the next read's.
func TestTheAnswersReadOnAPIV2ReadsItsPageAndItsMarksInOneSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads(" as waiting_on_person")
	reader, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, database, commits)})
	writer, _, _ := newTestServer(t, testServerOptions{store: database})
	issue := createInteractionIssue(t, writer, "SNAP", "The answers read's snapshot", "A spec")
	ask := openAskAs(t, writer, issue.Key, "session-asking", "Read in one snapshot?")
	browserAnswer(t, writer, ask, "alice", "Yes", nil)
	event := answerEventIDsOf(t, database, ask)[0]
	commits.Arm(func() { agreeWith(t, writer, "alice", ask, event, true) })
	items, _ := v2AnswerPage(t, v2AnswersRead(t, reader, "alice", ""))
	if !commits.Fired() {
		t.Fatal("UNKNOWN: no mark was committed between the page read and the marks read, so the read was not put to the test")
	}
	if len(items) != 1 {
		t.Fatalf("UNKNOWN: alice's page holds %d items, want her one answer: %v", len(items), items)
	}
	if got := itemMember[*v2Agreement](t, items[0], "agreement"); got != nil {
		t.Fatalf("the read whose page was read before alice marked answer event %d carries her mark %+v: "+
			"its page and its marks are not one snapshot", event, *got)
	}
	items, _ = v2AnswerPage(t, v2AnswersRead(t, reader, "alice", ""))
	if len(items) != 1 || itemMember[*v2Agreement](t, items[0], "agreement") == nil {
		t.Fatalf("UNKNOWN: the next read carries no mark on answer event %d either, so the mark never landed: %v", event, items)
	}
}

// The transaction a read of /api/v2's answers opens (beginMyAnswersRead) is read only: Postgres
// refuses a write in it (SQLSTATE 25006). A snapshot opened read-write hides a mark committed between
// the page read and the marks read just as well, so
// TestTheAnswersReadOnAPIV2ReadsItsPageAndItsMarksInOneSnapshot cannot tell the two apart.
func TestTheAnswersReadOnAPIV2SnapshotRefusesAWrite(t *testing.T) {
	t.Parallel()
	_, _, deps := newTestServer(t, testServerOptions{})
	ctx := context.Background()
	tx, err := directServer(deps).beginMyAnswersRead(ctx)
	if err != nil {
		t.Fatalf("begin the answers read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `update answer_agreements set login = login where false`)
	if !store.ReadSQLState(err).Is(pgerrcode.ReadOnlySQLTransaction) {
		t.Errorf("a write in the answers read's transaction answered %v, want SQLSTATE %s, read_only_sql_transaction", err, pgerrcode.ReadOnlySQLTransaction)
	}
}

// A read of /api/v2's answers opens its snapshot with the statement beginMyAnswersRead sends, so the
// read only mode TestTheAnswersReadOnAPIV2SnapshotRefusesAWrite finds in that method is the read's.
func TestTheAnswersReadOnAPIV2OpensItsSnapshotWithBeginMyAnswersRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:    &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)},
		identity: headerIdentity(database),
	})
	countedTreesRead(t, handler, "/api/v2/me/answers")
	read := counter.take()
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	tx, err := served.beginMyAnswersRead(ctx)
	if err != nil {
		t.Fatalf("begin the answers read's transaction: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back the answers read's transaction: %v", err)
	}
	method := counter.take()
	if len(method) == 0 || !strings.HasPrefix(method[0], "begin") {
		t.Fatalf("UNKNOWN: the trace saw %q from beginMyAnswersRead, not its begin", method)
	}
	begin := slices.IndexFunc(read, func(statement string) bool { return strings.HasPrefix(statement, "begin") })
	if begin < 0 {
		t.Fatalf("the read of /api/v2's answers sent no begin:\n%s", strings.Join(roundTripLines(read), "\n"))
	}
	if read[begin] != method[0] {
		t.Errorf("the read of /api/v2's answers opened its snapshot with %q, want the statement beginMyAnswersRead sends, %q", read[begin], method[0])
	}
}

func seedConversationFileAsk(t *testing.T, database *store.Store, session string) string {
	t.Helper()
	var ask string
	if err := database.Pool.QueryRow(context.Background(), `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'cover-png', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
			returning id
		), asked as (
			insert into asks (artifact_id, author, question)
			select id, jsonb_build_object('kind', 'session', 'id', $1::text), 'Which photo goes on the cover?' from file
			returning *
		), opened as (
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 1, 'ask.opened', author, to_jsonb(asked), true, now() from asked
		)
		select id::text from asked`, session).Scan(&ask); err != nil {
		t.Fatalf("store an ask on a conversation's file, opened before such an ask was refused: %v", err)
	}
	return ask
}

// An ask on a file an agent's conversation holds, opened before such an ask was refused, is on no
// issue and in no project document. Both answers reads list alice's answer on it: its owner names
// neither, its ref is the link to that conversation, as the session answers read links an item on
// no issue or document, and it waits on nobody, which /api/v1 says by omitting waiting_on_person
// and project, and /api/v2 by naming waiting_on_person null, as its committed document holds.
func TestTheAnswersReadsListAnAnswerOnAnAskOfAConversationsFile(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	route, mounted := tourRouteIndex(served)[http.MethodGet+" /api/v2/me/answers"]
	if !mounted {
		t.Fatal("the server mounts no GET /api/v2/me/answers")
	}
	ask := seedConversationFileAsk(t, database, conversationSession)
	seedExec(t, database, "alice's answer on the ask of the conversation's file", `
		with answered as (
			update asks set state = 'answered', answer = jsonb_build_object('user', 'alice', 'text', 'The second one.', 'at', now())
			where id = $1::uuid returning *
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
		select artifact_id, 2, 'ask.answered', '{"kind":"user","id":"alice"}', to_jsonb(answered), true, now() from answered`, ask)
	ref := "/agents/" + conversationSession + "/live"
	requireItem := func(read string, items []map[string]json.RawMessage, total int) map[string]json.RawMessage {
		t.Helper()
		if len(items) != 1 || total != 1 {
			t.Fatalf("alice's answers on %s = %v with total %d, want her one answer", read, items, total)
		}
		item := items[0]
		kind, askID, link := itemMember[string](t, item, "kind"), itemMember[string](t, item, "ask_id"), itemMember[string](t, item, "ref")
		if owner := item["owner"]; kind != "answer" || askID != ask || link != ref || string(owner) != "{}" {
			t.Fatalf("alice's answer on %s has kind %s, ask %s, ref %s and owner %s, want her answer on ask %s, ref %s and owner {}, an owner that names no issue or document",
				read, kind, askID, link, owner, ask, ref)
		}
		return item
	}

	v1 := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	v2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers", nil, "alice")
	for _, read := range []struct {
		route    string
		response *httptest.ResponseRecorder
	}{{"/api/v1", v1}, {"/api/v2", v2}} {
		if read.response.Code != http.StatusOK {
			t.Errorf("read alice's answers on %s: status=%d body=%s", read.route, read.response.Code, read.response.Body.String())
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	v1Page := decodeBody[struct {
		Rows  []map[string]json.RawMessage `json:"rows"`
		Total int                          `json:"total"`
	}](t, v1)
	row := requireItem("/api/v1", v1Page.Rows, v1Page.Total)
	for _, absent := range []string{"waiting_on_person", "project"} {
		if value, present := row[absent]; present {
			t.Errorf("alice's answer on /api/v1 carries %s %s, want none", absent, value)
		}
	}

	newTourContract(t).hold(t, route, v2)
	items, total := v2AnswerPage(t, v2)
	if waiting, present := requireItem("/api/v2", items, total)["waiting_on_person"]; !present || string(waiting) != "null" {
		t.Errorf("alice's answer on /api/v2 carries waiting_on_person %s (present %t), want null", waiting, present)
	}
}

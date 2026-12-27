package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

type v2Agreement struct {
	AgreedAt time.Time `json:"agreed_at"`
	Change   *struct {
		AnswerEventID int64       `json:"answer_event_id"`
		At            time.Time   `json:"at"`
		By            model.Actor `json:"by"`
	} `json:"change"`
	ThroughToken *markToken `json:"through_token"`
}

// One page of /api/v2's answers holds both kinds of item and holds to the committed document, and
// each answer carries alice's own mark as /api/v1's agreements read gives it, member by member: its
// time, the first answer the ask took after it (the changed ask takes two), and the token the mark
// was made through, which is the mark's and not the answer's (two answers are marked another way
// than they were given). bob's mark on one of her answers is not hers. Every page of one item is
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
	markAnswer := func(ask string, event int64, throughToken bool) {
		if throughToken {
			tokenMarks(t, handler, proxy.Token, "session-owner-proxy", ask, event, true)
		} else {
			agreeWith(t, handler, "alice", ask, event, true)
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
	events := answerEventIDsOf(t, database, changed)
	if len(events) != 3 {
		t.Fatalf("UNKNOWN: ask %s took %d answers, want the marked one and two after it: "+
			"with one later answer, the first and the newest are the same", changed, len(events))
	}
	changeEvent, lastEvent := events[1], events[2]
	if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": bobMarked, "body": "Alice's reply.",
	}, "alice"); replied.Code != http.StatusCreated {
		t.Fatalf("alice replies: status=%d body=%s", replied.Code, replied.Body.String())
	}

	if bobs := agreementsOf(t, handler, "bob", "").Rows; len(bobs) != 1 || bobs[0].AnswerEventID != bobEvent {
		t.Fatalf("bob's agreements on /api/v1 = %+v, want his one mark on alice's answer %d", bobs, bobEvent)
	}
	marks := map[int64]agreementRow{}
	for _, row := range agreementsOf(t, handler, "alice", "").Rows {
		marks[row.AnswerEventID] = row
	}
	if len(marks) != 5 {
		t.Fatalf("alice's agreements on /api/v1 = %+v, want her five marks", marks)
	}
	if change := marks[firstEvent].Change; change == nil || change.AnswerEventID != changeEvent {
		t.Fatalf("alice's mark on answer event %d carries change %+v on /api/v1, want answer event %d, "+
			"the first answer the ask took after it, not %d, the newest", firstEvent, change, changeEvent, lastEvent)
	}
	response := v2AnswersRead(t, handler, "alice", "?limit=200")
	newTourContract(t).hold(t, route, response)
	full, total := v2AnswerPage(t, response)
	kinds := map[string]int{}
	agreements := map[int64]*v2Agreement{}
	for _, item := range full {
		kind := itemMember[string](t, item, "kind")
		kinds[kind]++
		if kind == "reply" {
			continue
		}
		event := itemMember[int64](t, item, "event_id")
		agreements[event] = itemMember[*v2Agreement](t, item, "agreement")
	}
	if len(full) != 9 || total != len(full) || kinds["answer"] != 8 || kinds["reply"] != 1 || len(agreements) != 8 {
		t.Fatalf("alice's page on /api/v2 holds %d items of kinds %v and total %d, want her eight answers and one reply on one page",
			len(full), kinds, total)
	}
	if got := agreements[firstEvent]; got == nil || got.Change == nil || got.Change.AnswerEventID != changeEvent {
		t.Fatalf("the mark on answer event %d carries agreement %+v on /api/v2, want its change to be answer event %d, "+
			"the first answer the ask took after it, not %d, the newest", firstEvent, got, changeEvent, lastEvent)
	}
	for event := range marks {
		if _, listed := agreements[event]; !listed {
			t.Fatalf("alice's mark on answer event %d is on no answer of her page on /api/v2", event)
		}
	}
	for event, got := range agreements {
		mark, marked := marks[event]
		if !marked {
			if got != nil {
				t.Fatalf("answer event %d carries agreement %+v, want null: alice made no mark on it", event, *got)
			}
			continue
		}
		want, _ := json.Marshal(v2Agreement{AgreedAt: mark.AgreedAt, Change: mark.Change, ThroughToken: mark.ThroughToken})
		if held, _ := json.Marshal(got); string(held) != string(want) {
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

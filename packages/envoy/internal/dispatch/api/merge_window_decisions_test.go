package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	readRowDrives["GET /api/v2/merge-window/decisions"] = rowDrive{
		target:    "/api/v2/merge-window/decisions?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_window_events\b`),
	}
}

var mergeWindowDecisionEventFields = map[string]string{
	"number": "number", "head": "string", "kind": "string", "source": "string", "source_id": "string",
	"event_at": "string", "decided_at": "string", "verdict": "string", "changed": "bool",
	"mergeable": "string", "holders": "array",
}

type mergeWindowDecisionEventRead struct {
	Number    int        `json:"number"`
	Head      string     `json:"head"`
	Kind      string     `json:"kind"`
	Source    string     `json:"source"`
	SourceID  string     `json:"source_id"`
	EventAt   time.Time  `json:"event_at"`
	DecidedAt *time.Time `json:"decided_at"`
	Verdict   string     `json:"verdict"`
	Changed   bool       `json:"changed"`
	Mergeable string     `json:"mergeable"`
	Holders   []struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
	} `json:"holders"`
}

func jsonKindOf(raw json.RawMessage) string {
	switch trimmed := bytes.TrimSpace(raw); {
	case len(trimmed) == 0:
		return ""
	case trimmed[0] == '"':
		return "string"
	case trimmed[0] == '[':
		return "array"
	case trimmed[0] == '{':
		return "object"
	case bytes.Equal(trimmed, []byte("null")):
		return "null"
	case bytes.Equal(trimmed, []byte("true")), bytes.Equal(trimmed, []byte("false")):
		return "bool"
	default:
		return "number"
	}
}

func TestMergeWindowDecisionsRouteAnswersTheRepositorysEventsOfTheDayOldestFirst(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	seedExec(t, db, "merge window events", `insert into merge_window_events
		(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable) values
		('acme/widgets', 7, 'h7b', 'approved', 'github', '901', '2026-12-07T15:00:00Z', '2026-12-07T15:00:02Z', 'free', false, 'null', 'MERGEABLE'),
		('acme/widgets', 7, 'h7', 'push', 'github', 'h7', '2026-12-07T10:00:00Z', '2026-12-07T10:00:05.25Z', 'held', true,
			'[{"number": 3, "head": "h3"}, {"number": 5, "head": "h5"}]', 'MERGEABLE'),
		('acme/widgets', 9, 'h9', 'rank', 'dispatch', '42', '2026-12-07T15:00:00Z', null, default, default, default, default),
		('acme/widgets', 0, 'm1', 'main_push', 'github', 'm1', '2026-12-07T00:00:00Z', '2026-12-07T00:00:01Z', '', false, '[]', ''),
		('acme/widgets', 7, 'h6', 'push', 'github', 'h6', '2026-12-06T23:59:59.999Z', '2026-12-07T00:00:01Z', 'free', false, '[]', 'MERGEABLE'),
		('acme/widgets', 7, 'h8', 'push', 'github', 'h8', '2026-12-08T00:00:00Z', null, '', false, '[]', ''),
		('acme/other', 7, 'o7', 'push', 'github', 'o7', '2026-12-07T12:00:00Z', '2026-12-07T12:00:01Z', 'free', true, '[]', 'MERGEABLE')`)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=ACME/Widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("decisions = %d %s", response.Code, response.Body.String())
	}
	var raw map[string][]map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	if keys := slices.Sorted(maps.Keys(raw)); !slices.Equal(keys, []string{"events"}) {
		t.Fatalf("the answer's members are %v, want events alone: %s", keys, response.Body.String())
	}
	if len(raw["events"]) != 4 {
		t.Fatalf("%d events, want the four of acme/widgets on 2026-12-07: %s", len(raw["events"]), response.Body.String())
	}
	for index, event := range raw["events"] {
		want := maps.Clone(mergeWindowDecisionEventFields)
		if index == 3 {
			want["decided_at"] = "null"
		}
		got := map[string]string{}
		for name, value := range event {
			got[name] = jsonKindOf(value)
		}
		if !maps.Equal(got, want) {
			t.Errorf("event %d has the members %v, want exactly %v", index, got, want)
		}
	}

	var body struct {
		Events []mergeWindowDecisionEventRead `json:"events"`
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	at := func(clock string) time.Time {
		parsed, err := time.Parse(time.RFC3339Nano, clock)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	type holder struct {
		number int
		head   string
	}
	for index, want := range []struct {
		number                       int
		head, kind, source, sourceID string
		eventAt                      time.Time
		decidedAt                    *time.Time
		verdict                      string
		changed                      bool
		mergeable                    string
		holders                      []holder
	}{
		{0, "m1", "main_push", "github", "m1", at("2026-12-07T00:00:00Z"), new(at("2026-12-07T00:00:01Z")), "", false, "", nil},
		{7, "h7", "push", "github", "h7", at("2026-12-07T10:00:00Z"), new(at("2026-12-07T10:00:05.25Z")), "held", true, "MERGEABLE",
			[]holder{{3, "h3"}, {5, "h5"}}},
		{7, "h7b", "approved", "github", "901", at("2026-12-07T15:00:00Z"), new(at("2026-12-07T15:00:02Z")), "free", false, "MERGEABLE", nil},
		{9, "h9", "rank", "dispatch", "42", at("2026-12-07T15:00:00Z"), nil, "", false, "", nil},
	} {
		got := body.Events[index]
		var holders []holder
		for _, h := range got.Holders {
			holders = append(holders, holder{h.Number, h.Head})
		}
		decidedAgrees := (got.DecidedAt == nil) == (want.decidedAt == nil) && (got.DecidedAt == nil || got.DecidedAt.Equal(*want.decidedAt))
		if got.Number != want.number || got.Head != want.head || got.Kind != want.kind || got.Source != want.source ||
			got.SourceID != want.sourceID || !got.EventAt.Equal(want.eventAt) || !decidedAgrees || got.Verdict != want.verdict ||
			got.Changed != want.changed || got.Mergeable != want.mergeable || !slices.Equal(holders, want.holders) {
			t.Errorf("event %d = %+v, want %+v", index, got, want)
		}
	}
	for _, index := range []int{2, 3} {
		if holders := string(raw["events"][index]["holders"]); holders != "[]" {
			t.Errorf("event %d answers holders %s, want []", index, holders)
		}
	}

	empty := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=acme/widgets&day=2026-12-09", nil, "alice")
	if empty.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(empty.Body.Bytes()), []byte(`{"events":[]}`)) {
		t.Fatalf("a day with no events = %d %s, want 200 {\"events\":[]}", empty.Code, empty.Body.String())
	}
}

func TestMergeWindowDecisionsExportThePeerReadDeadline(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	seedExec(t, db, "peer read and ordinary unread rows", `
		insert into merge_window_events
			(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, peer_read_until)
		values
			('acme/widgets', 7, 'h7', 'push', 'github', 'h7', '2026-12-07T10:00:00Z', '2026-12-07T10:00:02Z', 'unread', true, '2026-12-07T10:15:02Z'),
			('acme/widgets', 8, 'h8', 'push', 'github', 'h8', '2026-12-07T11:00:00Z', '2026-12-07T11:00:02Z', 'unread', true, null)`)
	resp := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=acme/widgets&day=2026-12-07", nil, "alice")
	var body struct {
		Events []map[string]json.RawMessage `json:"events"`
	}
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &body) != nil || len(body.Events) != 2 {
		t.Fatalf("expected two repository events: status %d, body %s", resp.Code, resp.Body.String())
	}
	var until time.Time
	deadline := body.Events[0]["peer_read_until"]
	want, _ := time.Parse(time.RFC3339, "2026-12-07T10:15:02Z")
	if err := json.Unmarshal(deadline, &until); err != nil || !until.Equal(want) || string(body.Events[0]["verdict"]) != `"unread"` {
		t.Fatalf("the peer read did not retain the raw judgement and exact deadline: %s", resp.Body.String())
	}
	if _, ok := body.Events[1]["peer_read_until"]; ok {
		t.Fatalf("an ordinary unread decision got peer read grace: %s", resp.Body.String())
	}
}

func TestMergeWindowDecisionsReturnsLabelAttribution(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	seedExec(t, db, "label events", `insert into merge_window_events
		(repo, number, kind, source, event_at, label_name, actor_login, actor_app_id) values
		('acme/widgets', 7, 'labeled', 'github', '2026-12-07T10:00:00Z', 'merge-window:held', 'label-writer[bot]', 42),
		('acme/widgets', 7, 'unlabeled', 'github', '2026-12-07T11:00:00Z', 'merge-window:held', 'octocat', null),
		('acme/widgets', 7, 'labeled', 'github', '2026-12-07T12:00:00Z', null, null, null)`)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=acme/widgets&day=2026-12-07", nil, "alice")
	var body struct {
		Events []map[string]json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); response.Code != http.StatusOK || err != nil || len(body.Events) != 3 {
		t.Fatalf("read label events: %d %s (%v)", response.Code, response.Body, err)
	}
	for i, want := range [][3]string{
		{`"merge-window:held"`, `"label-writer[bot]"`, `42`},
		{`"merge-window:held"`, `"octocat"`, ``},
		{},
	} {
		for j, name := range []string{"label_name", "actor_login", "actor_app_id"} {
			if got := string(body.Events[i][name]); got != want[j] {
				t.Errorf("event %d's %s = %q; want %q", i, name, got, want[j])
			}
		}
	}
}

type windowPassAnswer struct {
	Latest *struct {
		Input     string    `json:"input"`
		DecidedAt time.Time `json:"decided_at"`
		Judgement int64     `json:"judgement"`
		PassID    *int64    `json:"pass_id"`
	} `json:"latest_committed_input"`
	History *struct {
		Number int       `json:"number"`
		Tip    *int64    `json:"through_pass_id"`
		Next   *int64    `json:"next_after_pass_id"`
		At     time.Time `json:"observed_at"`
		Passes []struct {
			ID         int64     `json:"pass_id"`
			Previous   *int64    `json:"previous_pass_id"`
			Input      string    `json:"input"`
			DecidedAt  time.Time `json:"decided_at"`
			RecordedAt time.Time `json:"recorded_at"`
			Complete   bool      `json:"complete"`
			Count      int       `json:"decision_count"`
			Decision   *struct {
				Head          string    `json:"head"`
				Verdict       string    `json:"verdict"`
				Mergeable     string    `json:"mergeable"`
				PeerReadUntil time.Time `json:"peer_read_until"`
				Holders       []struct {
					Number int    `json:"number"`
					Head   string `json:"head"`
				} `json:"holders"`
			} `json:"decision"`
		} `json:"passes"`
	} `json:"pass_history"`
}

func readWindowPassAnswer(t *testing.T, handler http.Handler, query string) windowPassAnswer {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=acme/widgets&day=2026-12-07"+query, nil, "alice")
	var answer windowPassAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); response.Code != http.StatusOK || err != nil {
		t.Fatalf("read pass evidence: %d %s (%v)", response.Code, response.Body, err)
	}
	return answer
}

func upsertWindowInput(t *testing.T, db *store.Store, input string) {
	t.Helper()
	seedExec(t, db, "settle with the legacy writer's input statement", `insert into merge_window_decision_inputs (repo,input,decided_at,judgement)
		values ('acme/widgets',$1,'2026-12-07T10:00:00Z',19)
		on conflict (repo) do update set input=excluded.input, decided_at=excluded.decided_at, judgement=excluded.judgement`, input)
}

func TestMergeWindowDecisionsPassHistoryBreaksAtUnrecordedOrPartialPasses(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	const query = "&pull_request=7"
	seedExec(t, db, "stand in for a writer predating the trigger", `alter table merge_window_decision_inputs disable trigger merge_window_capture_decision_pass`)
	upsertWindowInput(t, db, "historical")
	historical := readWindowPassAnswer(t, handler, query)
	if historical.Latest == nil || historical.Latest.Input != "historical" || historical.Latest.PassID != nil ||
		historical.History == nil || historical.History.Tip != nil || historical.History.Passes == nil || len(historical.History.Passes) != 0 {
		t.Fatalf("historical input got pass evidence: %+v %+v", historical.Latest, historical.History)
	}
	seedExec(t, db, "start evidence capture", `alter table merge_window_decision_inputs enable always trigger merge_window_capture_decision_pass`)
	seedExec(t, db, "complete decision set", `insert into merge_window_decisions
		(repo,number,head,verdict,holders,mergeable,peer_read_until) values
		('acme/widgets',7,'h7','held','[{"number":3,"head":"h3"}]','MERGEABLE','2026-12-07T10:15:00Z'),
		('acme/widgets',3,'h3','free','[]','MERGEABLE',null)`)
	upsertWindowInput(t, db, "first")
	seedExec(t, db, "an unrelated repo uses the same sequence", `insert into merge_window_decision_inputs (repo,input,decided_at)
		values ('acme/other','unrelated','2026-12-07T10:00:00Z')`)
	upsertWindowInput(t, db, "unchanged")
	seedExec(t, db, "remove the selected pull request from the current set", `delete from merge_window_decisions where repo='acme/widgets' and number=7`)
	upsertWindowInput(t, db, "absent")
	first := readWindowPassAnswer(t, handler, query)
	if first.Latest == nil || first.Latest.Input != "absent" || first.Latest.Judgement != 19 ||
		first.Latest.DecidedAt.Format(time.RFC3339) != "2026-12-07T10:00:00Z" || first.Latest.PassID == nil ||
		first.History == nil || first.History.Number != 7 || first.History.Tip == nil ||
		*first.Latest.PassID != *first.History.Tip || len(first.History.Passes) != 3 {
		t.Fatalf("pass chain = %+v %+v", first.Latest, first.History)
	}
	ordinary := readWindowPassAnswer(t, handler, "")
	if ordinary.Latest == nil || ordinary.Latest.PassID == nil || *ordinary.Latest.PassID != *first.History.Tip || ordinary.History != nil {
		t.Fatalf("unpinned decisions answer = %+v %+v", ordinary.Latest, ordinary.History)
	}
	passes := first.History.Passes
	for i, pass := range passes {
		if !pass.Complete || pass.RecordedAt.IsZero() || pass.RecordedAt.After(first.History.At) ||
			pass.DecidedAt.Format(time.RFC3339) != "2026-12-07T10:00:00Z" ||
			(i == 0 && pass.Previous != nil) || (i > 0 && (pass.Previous == nil || *pass.Previous != passes[i-1].ID)) {
			t.Fatalf("pass %d = %+v", i, pass)
		}
	}
	for i, input := range []string{"first", "unchanged"} {
		pass := passes[i]
		d := pass.Decision
		if pass.Input != input || pass.Count != 2 || d == nil || d.Head != "h7" || d.Verdict != "held" || d.Mergeable != "MERGEABLE" ||
			d.PeerReadUntil.Format(time.RFC3339) != "2026-12-07T10:15:00Z" ||
			len(d.Holders) != 1 || d.Holders[0].Number != 3 || d.Holders[0].Head != "h3" {
			t.Fatalf("full set at %q = %+v %+v", input, pass, d)
		}
	}
	if passes[2].Input != "absent" || passes[2].Count != 1 || passes[2].Decision != nil {
		t.Fatalf("pass with #7 absent = %+v", passes[2])
	}
	seedExec(t, db, "inject lost decision evidence", `delete from merge_window_pass_decisions where pass_id=$1 and number=7`, passes[1].ID)
	seedExec(t, db, "interrupt capture", `alter table merge_window_decision_inputs disable trigger merge_window_capture_decision_pass`)
	upsertWindowInput(t, db, "absent")
	uncovered := readWindowPassAnswer(t, handler, query)
	if uncovered.Latest == nil || uncovered.Latest.PassID != nil || uncovered.History == nil ||
		uncovered.History.Tip != nil || len(uncovered.History.Passes) != 0 {
		t.Fatalf("an unrecorded input with identical values passed the tip check: %+v %+v", uncovered.Latest, uncovered.History)
	}
	seedExec(t, db, "resume capture", `alter table merge_window_decision_inputs enable always trigger merge_window_capture_decision_pass`)
	seedExec(t, db, "commit an empty decision set", `delete from merge_window_decisions where repo='acme/widgets'`)
	upsertWindowInput(t, db, "empty")
	resumed := readWindowPassAnswer(t, handler, query)
	if resumed.History == nil || len(resumed.History.Passes) != 4 {
		t.Fatalf("history after capture resumed = %+v", resumed.History)
	}
	if incomplete := resumed.History.Passes[1]; incomplete.Complete || incomplete.Count != 2 || incomplete.Decision != nil {
		t.Fatalf("a row was lost from an unchanged pass, got %+v", incomplete)
	}
	if empty := resumed.History.Passes[3]; empty.Input != "empty" || !empty.Complete || empty.Count != 0 || empty.Decision != nil || empty.Previous != nil {
		t.Fatalf("empty pass after the gap = %+v", empty)
	}
}

func TestMergeWindowDecisionsKeepsPagesOnTheObservedTip(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	const query = "&pull_request=7"
	for i := 1; i <= 101; i++ {
		upsertWindowInput(t, db, strconv.Itoa(i))
	}
	first := readWindowPassAnswer(t, handler, query)
	if first.History == nil || len(first.History.Passes) != 100 || first.History.Tip == nil || first.History.Next == nil {
		t.Fatalf("first page = %+v", first.History)
	}
	next, tip := *first.History.Next, *first.History.Tip
	if first.History.Passes[99].ID != next || first.History.Passes[0].Input != "1" || first.History.Passes[99].Input != "100" {
		t.Fatalf("wrong first page or continuation: %+v", first.History)
	}
	upsertWindowInput(t, db, "later")
	continuation := query + fmt.Sprintf("&after_pass_id=%d&through_pass_id=%d", next, tip)
	last := readWindowPassAnswer(t, handler, continuation)
	if last.Latest == nil || last.Latest.Input != "later" || last.History == nil || len(last.History.Passes) != 1 ||
		last.History.Tip == nil || *last.History.Tip != tip || last.History.Next != nil {
		t.Fatalf("continuation = %+v %+v", last.Latest, last.History)
	}
	if pass := last.History.Passes[0]; pass.ID != tip || pass.Input != "101" || pass.Previous == nil || *pass.Previous != next {
		t.Fatalf("end of the pinned page = %+v", pass)
	}
	seedExec(t, db, "expire the pinned tip", `delete from merge_window_decision_passes where pass_id=$1`, tip)
	expired := readWindowPassAnswer(t, handler, continuation)
	if expired.History == nil || expired.History.Tip != nil || len(expired.History.Passes) != 0 {
		t.Fatalf("expired continuation still certified a tip: %+v", expired.History)
	}
}

func TestMergeWindowDecisionsRejectsInvalidPassHistoryQueries(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	for _, query := range []string{"pull_request=0", "pull_request=7&after_pass_id=1", "through_pass_id=1", "pull_request=7&after_pass_id=3&through_pass_id=2"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=acme/widgets&day=2026-12-07&"+query, nil, "alice")
		assertRankRouteRefusal(t, response, http.StatusBadRequest, "INVALID_QUERY")
	}
}

func TestMergeWindowDecisionsRouteRefusesAsTheMergeBotDayReads(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	for _, query := range []string{"repo=acme/widgets&day=2026-12-07", "repo=acme/widgets&day=bad"} {
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?"+query, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	}
	for _, tc := range []struct{ query, code string }{
		{"day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme&day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme/widgets/extra&day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme/widgets", "INVALID_QUERY"},
		{"repo=acme/widgets&day=bad", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-32", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-07T00:00:00Z", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-07&number=7", "QUERY_KEY_UNKNOWN"},
	} {
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?"+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}

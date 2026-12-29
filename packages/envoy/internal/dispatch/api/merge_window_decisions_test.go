package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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
	seedExec(t, db, "the requested pull request's decision on every page", `insert into merge_window_decisions
		(repo, number, head, verdict, holders, mergeable) values ('acme/widgets', 7, 'paged-head', 'free', '[]', 'MERGEABLE')`)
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
	for _, pass := range first.History.Passes {
		if !pass.Complete || pass.Count != 1 || pass.Decision == nil || pass.Decision.Head != "paged-head" || pass.Decision.Verdict != "free" {
			t.Fatalf("first page lost the requested decision or full proof: %+v", pass)
		}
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
	if pass := last.History.Passes[0]; !pass.Complete || pass.Count != 1 || pass.Decision == nil || pass.Decision.Head != "paged-head" {
		t.Fatalf("continuation lost the requested decision or full proof: %+v", pass)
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

func TestMergeWindowDecisionsProjectsEventsWithoutPassProof(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	if !served.deps.Store.Pool.IsRequest() {
		t.Fatal("the merge-window HTTP server does not run its routes on a request pool")
	}
	createTestProject(t, handler, "PUB", "PRIV")
	seedExec(t, database, "repository visibility", `update projects set default_repo='acme/widgets' where key='PUB';
		update projects set owner='alice', visibility='private', default_repo='acme/hidden' where key='PRIV'`)
	seedMember(t, database, deps, "limited-passes@example.com", "restricted", "PUB")
	for _, pull := range []struct {
		repo, head, issue string
		number            int
	}{
		{"acme/widgets", "visible-head", "", 7},
		{"acme/widgets", "held-head", "", 8},
		{"acme/widgets", "visible-holder", "", 3},
		{"acme/widgets", "hidden-head", "PRIV-7007", 7007},
		{"acme/hidden", "hidden-repo-head", "PRIV-7008", 7008},
	} {
		if pull.issue == "" {
			seedReadPullRequest(t, database, pull.repo, pull.number, pull.head)
		} else {
			seedRelationshipHead(t, database, pull.repo, pull.number, pull.head, pull.issue)
		}
	}
	if err := database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "events and complete decisions", `
		insert into merge_window_events
			(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable) values
			('acme/widgets', 7, 'visible-head', 'push', 'github', 'visible-head', '2026-12-07T10:00:00Z', '2026-12-07T10:00:01Z', 'held', true,
				'[{"number":7007,"head":"hidden-head"},{"number":3,"head":"visible-holder"}]', 'MERGEABLE'),
			('acme/widgets', 7007, 'hidden-head', 'push', 'github', 'hidden-head', '2026-12-07T11:00:00Z', '2026-12-07T11:00:01Z', 'free', true, '[]', 'MERGEABLE'),
			('acme/widgets', 8, 'held-head', 'push', 'github', 'held-head', '2026-12-07T12:00:00Z', '2026-12-07T12:00:01Z', 'held', true,
				'[{"number":7007,"head":"hidden-head"}]', 'MERGEABLE'),
			('acme/widgets', 3, 'visible-holder', 'push', 'github', 'visible-holder', '2026-12-07T13:00:00Z', '2026-12-07T13:00:01Z', 'free', true, '[]', 'MERGEABLE'),
			('acme/widgets', 0, 'visible-main', 'main_push', 'github', 'visible-main', '2026-12-07T14:00:00Z', '2026-12-07T14:00:01Z', '', false, '[]', ''),
			('acme/hidden', 7008, 'hidden-repo-head', 'push', 'github', 'hidden-repo-head', '2026-12-07T10:00:00Z', '2026-12-07T10:00:01Z', 'free', true, '[]', 'MERGEABLE'),
			('acme/hidden', 0, 'hidden-main', 'main_push', 'github', 'hidden-main', '2026-12-07T14:00:00Z', '2026-12-07T14:00:01Z', '', false, '[]', '');
		insert into merge_window_decisions (repo, number, head, verdict, holders, mergeable) values
			('acme/widgets', 7, 'visible-head', 'held', '[{"number":7007,"head":"hidden-head"},{"number":3,"head":"visible-holder"}]', 'MERGEABLE'),
			('acme/widgets', 8, 'held-head', 'held', '[{"number":7007,"head":"hidden-head"}]', 'MERGEABLE'),
			('acme/widgets', 3, 'visible-holder', 'free', '[]', 'MERGEABLE'),
			('acme/widgets', 7007, 'hidden-head', 'free', '[]', 'MERGEABLE')`)
	upsertWindowInput(t, database, "first-private-dependent-input")
	upsertWindowInput(t, database, "latest-private-dependent-input")
	seedExec(t, database, "hidden repository input", `insert into merge_window_decision_inputs (repo, input, decided_at)
		values ('acme/hidden', 'hidden-repo-input', '2026-12-07T10:00:00Z')`)
	mounted := httptest.NewServer(handler)
	t.Cleanup(mounted.Close)
	read := func(login, repo, query string, status int) []byte {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
			mounted.URL+"/api/v2/merge-window/decisions?repo="+repo+"&day=2026-12-07"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if login != "" {
			request.Header.Set("X-Dispatch-User", login)
		}
		response, err := mounted.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != status {
			t.Fatalf("read as %s with %q: %d %s; want %d", login, query, response.StatusCode, body, status)
		}
		return body
	}
	var full windowPassAnswer
	if err := json.Unmarshal(read("alice", "acme/widgets", "&pull_request=7", http.StatusOK), &full); err != nil {
		t.Fatal(err)
	}
	if full.Latest == nil || full.Latest.Input != "latest-private-dependent-input" || full.Latest.PassID == nil ||
		full.History == nil || full.History.Number != 7 || full.History.Tip == nil ||
		*full.History.Tip != *full.Latest.PassID || len(full.History.Passes) != 2 {
		t.Fatalf("all-project reader lost the input or pass chain: %+v", full)
	}
	for i, pass := range full.History.Passes {
		if !pass.Complete || pass.Count != 4 || pass.Decision == nil || pass.Decision.Head != "visible-head" ||
			pass.Decision.Verdict != "held" || len(pass.Decision.Holders) != 2 ||
			pass.Decision.Holders[0].Number != 7007 || pass.Decision.Holders[0].Head != "hidden-head" ||
			pass.Decision.Holders[1].Number != 3 || pass.Decision.Holders[1].Head != "visible-holder" ||
			pass.RecordedAt.IsZero() || pass.RecordedAt.After(full.History.At) ||
			(i == 0 && pass.Previous != nil) || (i == 1 && (pass.Previous == nil || *pass.Previous != full.History.Passes[0].ID)) {
			t.Fatalf("all-project reader lost full proof for pass %d: %+v", i, pass)
		}
	}
	var hiddenSubject windowPassAnswer
	if err := json.Unmarshal(read("alice", "acme/widgets", "&pull_request=7007", http.StatusOK), &hiddenSubject); err != nil {
		t.Fatal(err)
	}
	if hiddenSubject.History == nil || hiddenSubject.History.Number != 7007 || len(hiddenSubject.History.Passes) != 2 ||
		hiddenSubject.History.Passes[0].Decision == nil || hiddenSubject.History.Passes[0].Decision.Head != "hidden-head" {
		t.Fatalf("all-project control cannot read the private subject: %+v", hiddenSubject)
	}
	type projectedEvent struct {
		Number  int                   `json:"number"`
		Head    string                `json:"head"`
		Verdict string                `json:"verdict"`
		Holders []mergeWindowHolderV2 `json:"holders"`
	}
	want := []projectedEvent{
		{7, "visible-head", "held", []mergeWindowHolderV2{{Number: 3, Head: "visible-holder"}}},
		{8, "held-head", "held", []mergeWindowHolderV2{}},
		{3, "visible-holder", "free", []mergeWindowHolderV2{}},
		{0, "visible-main", "", []mergeWindowHolderV2{}},
	}
	continuation := fmt.Sprintf("&after_pass_id=%d&through_pass_id=%d", full.History.Passes[0].ID, *full.History.Tip)
	queries := []string{"", "&pull_request=7", "&pull_request=8", "&pull_request=7007", "&pull_request=9999",
		"&pull_request=7" + continuation, "&pull_request=7007" + continuation, "&pull_request=9999" + continuation}
	var hidden, missing []byte
	for _, query := range queries {
		body := read("bob", "acme/widgets", query, http.StatusOK)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(body, &fields); err != nil {
			t.Fatal(err)
		}
		if keys := slices.Sorted(maps.Keys(fields)); !slices.Equal(keys, []string{"events"}) {
			t.Errorf("partial reader got proof members for %q: %s", query, body)
		}
		var events []projectedEvent
		if err := json.Unmarshal(fields["events"], &events); err != nil || !reflect.DeepEqual(events, want) {
			t.Errorf("partial reader lost visible events or exposed a hidden head or holder for %q: %s (%v)", query, body, err)
		}
		for _, secret := range []string{"7007", "hidden-head", "private-dependent-input", "decision_count", "complete", "pass_id"} {
			if bytes.Contains(body, []byte(secret)) {
				t.Errorf("partial reader exposed %q for %q: %s", secret, query, body)
			}
		}
		if query == "&pull_request=7007" {
			hidden = body
		}
		if query == "&pull_request=9999" {
			missing = body
		}
	}
	if !bytes.Equal(hidden, missing) {
		t.Errorf("hidden and missing requested numbers differ: %s versus %s", hidden, missing)
	}
	for _, query := range []string{"", "&pull_request=7008", "&pull_request=7008" + continuation} {
		hiddenRepo := read("bob", "acme/hidden", query, http.StatusOK)
		missingRepo := read("bob", "acme/missing", query, http.StatusOK)
		if !bytes.Equal(bytes.TrimSpace(hiddenRepo), []byte(`{"events":[]}`)) || !bytes.Equal(hiddenRepo, missingRepo) {
			t.Errorf("hidden and missing repository answers differ or disclose a default-branch event: %s versus %s", hiddenRepo, missingRepo)
		}
	}
	if body := read("alice", "acme/hidden", "", http.StatusOK); !bytes.Contains(body, []byte("hidden-main")) ||
		!bytes.Contains(body, []byte("hidden-repo-head")) || !bytes.Contains(body, []byte("hidden-repo-input")) {
		t.Errorf("all-project reader lost the hidden repository control: %s", body)
	}
	for _, query := range []string{"&pull_request=0", "&through_pass_id=1", "&pull_request=7&after_pass_id=1",
		"&pull_request=7007&after_pass_id=2&through_pass_id=1"} {
		body := read("bob", "acme/widgets", query, http.StatusBadRequest)
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(body, &refusal); err != nil || refusal.Code != "INVALID_QUERY" {
			t.Errorf("partial reader skipped pass-bound validation for %q: %s (%v)", query, body, err)
		}
	}
	for _, query := range []string{"", "&pull_request=7"} {
		body := read("limited-passes@example.com", "acme/widgets", query, http.StatusForbidden)
		if !bytes.Contains(body, []byte(`"RESTRICTED_MEMBER"`)) {
			t.Errorf("limited member got a new refusal: %s", body)
		}
	}
	read("", "acme/widgets", "", http.StatusUnauthorized)

	started := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	visibleMember := mergebot.Member{Number: 8, Head: "held-head"}
	mixedStaging := stagingDayRow(t, database, "acme/widgets", started, []mergebot.Member{{Number: 7007, Head: "hidden-head"}, visibleMember})
	readableStaging := stagingDayRow(t, database, "acme/widgets", started.Add(2*time.Hour), []mergebot.Member{visibleMember})
	for _, staging := range []uuid.UUID{mixedStaging, readableStaging} {
		seedExec(t, database, "a staging in flight", `update merge_bot_stagings set ended_at=null where id=$1`, staging)
		seedExec(t, database, "the staging's end", `update merge_bot_stagings set ended_at=started_at+interval '1 hour' where id=$1`, staging)
	}
	mixed, readable, absent := mixedStaging.String(), readableStaging.String(), uuid.Must(uuid.NewV7()).String()
	seedExec(t, database, "events of a missing staging and another kind with a hidden staging's id", `insert into merge_window_events
		(repo, number, head, kind, source, source_id, event_at) values
		('acme/widgets', 8, 'held-head', 'group_started', 'dispatch', $1::text, $3::timestamptz),
		('acme/widgets', 8, 'held-head', 'group_ended', 'dispatch', $1::text, $3::timestamptz + interval '1 hour'),
		('acme/widgets', 8, 'held-head', 'result', 'dispatch', $2::text, $3::timestamptz + interval '2 hours')`,
		absent, mixed, started.Add(4*time.Hour))
	seedExec(t, database, "decisions of the staging events", `update merge_window_events set decided_at=event_at+interval '1 second', verdict='held',
		changed=true, holders='[{"number":3,"head":"visible-holder"}]', mergeable='MERGEABLE' where repo='acme/widgets' and event_at>=$1`, started)
	stagingEvents := func(body []byte) []mergeWindowDecisionEventV2 {
		t.Helper()
		var answer mergeWindowDecisionsV2
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatal(err)
		}
		events := slices.DeleteFunc(answer.Events, func(event mergeWindowDecisionEventV2) bool { return event.EventAt.Before(started) })
		if !slices.IsSortedFunc(events, func(a, b mergeWindowDecisionEventV2) int { return a.EventAt.Compare(b.EventAt) }) {
			t.Errorf("staging events are not oldest first: %s", body)
		}
		slices.SortFunc(events, func(a, b mergeWindowDecisionEventV2) int {
			return cmp.Or(a.EventAt.Compare(b.EventAt), cmp.Compare(a.Number, b.Number), cmp.Compare(a.Kind, b.Kind))
		})
		return events
	}
	stored := []struct {
		number            int
		kind              string
		after             time.Duration
		sourceID, partial string
	}{
		{8, "group_started", 0, mixed, ""},
		{7007, "group_started", 0, mixed, ""},
		{8, "group_ended", time.Hour, mixed, ""},
		{7007, "group_ended", time.Hour, mixed, ""},
		{8, "group_started", 2 * time.Hour, readable, readable},
		{8, "group_ended", 3 * time.Hour, readable, readable},
		{8, "group_started", 4 * time.Hour, absent, ""},
		{8, "group_ended", 5 * time.Hour, absent, ""},
		{8, "result", 6 * time.Hour, mixed, mixed},
	}
	allRows := read("alice", "acme/widgets", "", http.StatusOK)
	whole := stagingEvents(allRows)
	if len(whole) != len(stored) {
		t.Fatalf("all-project reader got %d staging events, want %d: %s", len(whole), len(stored), allRows)
	}
	var wantPartial []mergeWindowDecisionEventV2
	for i, want := range stored {
		event := whole[i]
		if event.Number != want.number || event.Kind != want.kind || event.SourceID != want.sourceID ||
			!event.EventAt.Equal(started.Add(want.after)) || event.DecidedAt == nil || event.Verdict != "held" {
			t.Errorf("all-project reader's staging event %d = %+v, want %+v", i, event, want)
		}
		if want.number != 7007 {
			event.SourceID = want.partial
			wantPartial = append(wantPartial, event)
		}
	}
	partialRows := read("bob", "acme/widgets", "", http.StatusOK)
	if got := stagingEvents(partialRows); !reflect.DeepEqual(got, wantPartial) {
		t.Errorf("partial reader's staging events = %s, want the all-project reader's visible events with only hidden and missing staging ids empty: %s",
			partialRows, allRows)
	}
	seedExec(t, database, "every project public", `update projects set visibility='public' where key='PRIV'`)
	if public := read("bob", "acme/widgets", "", http.StatusOK); !bytes.Equal(public, allRows) {
		t.Errorf("with every project public the answer = %s, want the stored identities: %s", public, allRows)
	}
}

func TestMergeWindowPassTablesRefuseRawRequestRoleReads(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createTestProject(t, handler, "PRIV")
	seedExec(t, database, "a project that a reader may not see", `update projects set owner = 'carol', visibility = 'private' where key = 'PRIV'`)
	if !served.deps.Store.Pool.IsRequest() {
		t.Fatal("the merge-window raw-read control does not use the HTTP server's request pool")
	}
	seedExec(t, database, "the complete decision copied by the system trigger", `insert into merge_window_decisions
		(repo, number, head, verdict, holders) values ('acme/widgets', 7, 'protected-head', 'held', '[{"number":7007,"head":"protected-holder"}]')`)
	upsertWindowInput(t, database, "protected-input")
	requests := served.deps.Store
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	for _, table := range []string{"merge_window_decision_passes", "merge_window_pass_decisions"} {
		t.Run(table, func(t *testing.T) {
			statement := "select to_jsonb(p)::text from public." + pgx.Identifier{table}.Sanitize() + " p"
			rows, err := database.Pool.Query(t.Context(), statement)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil || len(stored) != 1 || !strings.Contains(stored[0], "protected-") {
				t.Fatalf("system writer/read control for %s = %v (%v)", table, stored, err)
			}
			tx, err := requests.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var role string
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != "dispatch_app" {
				t.Fatalf("raw reader role = %q (%v), want dispatch_app", role, err)
			}
			_, denied := tx.Exec(ctx, statement)
			var refusal *pgconn.PgError
			if !errors.As(denied, &refusal) || refusal.Code != "42501" || !strings.Contains(refusal.Message, "permission denied") {
				t.Errorf("raw request read of %s = %v, want SQLSTATE 42501 permission denied, not an empty answer", table, denied)
			}
		})
	}
	t.Run("pass identity sequence", func(t *testing.T) {
		var allocated, recorded int64
		if err := database.Pool.QueryRow(t.Context(), `select last_value,
			(select max(pass_id) from public.merge_window_decision_passes)
			from public.merge_window_decision_passes_pass_id_seq`).Scan(&allocated, &recorded); err != nil || allocated != recorded {
			t.Fatalf("system pass sequence = %d, recorded pass = %d (%v)", allocated, recorded, err)
		}
		tx, err := requests.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != "dispatch_app" {
			t.Fatalf("raw sequence reader role = %q (%v), want dispatch_app", role, err)
		}
		_, denied := tx.Exec(ctx, `select last_value from public.merge_window_decision_passes_pass_id_seq`)
		var refusal *pgconn.PgError
		if !errors.As(denied, &refusal) || refusal.Code != "42501" || !strings.Contains(refusal.Message, "permission denied") {
			t.Errorf("raw request read of pass identity sequence = %v, want SQLSTATE 42501 permission denied", denied)
		}
	})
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

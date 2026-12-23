package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"
)

func init() {
	readRowDrives["GET /api/v2/merge-window/decisions"] = rowDrive{
		target:    "/api/v2/merge-window/decisions?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_window_events\b`),
	}
}

// mergeWindowDecisionEventFields is each member of an event of GET /api/v2/merge-window/decisions
// with the JSON kind it answers, the contract the verdict-time checker reads.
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

// jsonKindOf is the JSON kind of one encoded value, read from its first byte.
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
	// Inserted out of event order, so an answer in id order lists the approval before the push.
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
	// A row stored with no holders (the default) and one whose holders are JSON null both answer an
	// empty list.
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

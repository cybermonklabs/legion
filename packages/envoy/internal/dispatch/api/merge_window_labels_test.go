package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func init() {
	readRowDrives["GET /api/v2/merge-window/labels"] = rowDrive{
		target:    "/api/v2/merge-window/labels?repo=" + driveWindowRepo + "&day=2026-12-07",
		statement: statementOf(`\bfrom\s+merge_window_label_writes\b`),
	}
}

func TestMergeWindowLabelsRouteAnswersTheRepositorysWritesOfTheDayOldestFirst(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	seedExec(t, db, "merge window label writes", `insert into merge_window_label_writes
		(repo, number, head, action, written_at, outcome) values
		('acme/widgets', 2, 'h2', 'remove', '2026-12-07T12:05:00Z', 'absent'),
		('acme/widgets', 1, 'h1', 'add', '2026-12-07T12:00:00Z', 'written'),
		('acme/widgets', 3, 'h3', 'add', '2026-12-07T12:10:00Z', 'failed'),
		('acme/widgets', 4, 'h4', 'add', '2026-12-08T00:00:00Z', 'written'),
		('acme/other', 5, 'h5', 'add', '2026-12-07T12:00:00Z', 'written')`)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/labels?repo=ACME/Widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("labels = %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Writes []struct {
			Number    int       `json:"number"`
			Head      string    `json:"head"`
			Action    string    `json:"action"`
			WrittenAt time.Time `json:"written_at"`
			Outcome   string    `json:"outcome"`
		} `json:"writes"`
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	want := []struct {
		number       int
		head, action string
		at, outcome  string
	}{
		{1, "h1", "add", "2026-12-07T12:00:00Z", "written"},
		{2, "h2", "remove", "2026-12-07T12:05:00Z", "absent"},
		{3, "h3", "add", "2026-12-07T12:10:00Z", "failed"},
	}
	if len(body.Writes) != len(want) {
		t.Fatalf("%d writes, want the three of acme/widgets on 2026-12-07: %s", len(body.Writes), response.Body.String())
	}
	for i, w := range want {
		got := body.Writes[i]
		if got.Number != w.number || got.Head != w.head || got.Action != w.action || got.WrittenAt.Format(time.RFC3339) != w.at || got.Outcome != w.outcome {
			t.Fatalf("write %d = %+v, want %+v", i, got, w)
		}
	}

	empty := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/labels?repo=acme/widgets&day=2026-12-09", nil, "alice")
	if empty.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(empty.Body.Bytes()), []byte(`{"writes":[]}`)) {
		t.Fatalf("a day with no writes = %d %s, want 200 {\"writes\":[]}", empty.Code, empty.Body.String())
	}
}

func TestMergeWindowLabelsRouteAnswersOptionalAttemptEvidence(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	seedExec(t, db, "label attempts", `insert into merge_window_label_writes
		(repo, number, head, action, written_at, outcome, decided_at, sent_at, pass_id) values
		('acme/widgets', 7, 'h7', 'add', '2026-12-07T12:00:03Z', 'unknown', '2026-12-07T12:00:00Z', '2026-12-07T12:00:01Z', 42),
		('acme/widgets', 7, 'h7', 'remove', '2026-12-07T12:05:03Z', 'written', null, '2026-12-07T12:05:01Z', null),
		('acme/widgets', 7, 'h7', 'add', '2026-12-07T12:10:03Z', 'failed', null, null, null)`)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/labels?repo=acme/widgets&day=2026-12-07", nil, "alice")
	var body struct {
		Writes []map[string]json.RawMessage `json:"writes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); response.Code != http.StatusOK || err != nil || len(body.Writes) != 3 {
		t.Fatalf("read label attempts: %d %s (%v)", response.Code, response.Body, err)
	}
	for i, want := range [][3]string{
		{`"2026-12-07T12:00:00Z"`, `"2026-12-07T12:00:01Z"`, `42`},
		{``, `"2026-12-07T12:05:01Z"`, ``},
		{},
	} {
		for j, name := range []string{"decided_at", "sent_at", "pass_id"} {
			if got := string(body.Writes[i][name]); got != want[j] {
				t.Errorf("attempt %d's %s = %q; want %q", i, name, got, want[j])
			}
		}
	}
}

func TestMergeWindowLabelsRouteRefusesAsTheMergeBotDayReads(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	seedPeople(t, db, "alice")
	for _, query := range []string{"repo=acme/widgets&day=2026-12-07", "repo=acme/widgets&day=bad"} {
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/labels?"+query, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	}
	for _, tc := range []struct{ query, code string }{
		{"day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme&day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme/widgets", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-32", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-07&number=7", "QUERY_KEY_UNKNOWN"},
	} {
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/labels?"+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}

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
	// Inserted out of time order, so an answer in id order lists the remove first.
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

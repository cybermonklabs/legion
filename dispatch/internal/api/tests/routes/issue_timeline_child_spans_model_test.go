//go:build testhooks

package routes_test

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

type timelineChildSpanMark struct {
	at     time.Time
	status string
}

func TestIssueTimelineChildSpansMatchStatusHistory(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	project := tour.Project(t)
	create := func(title, parent string) string {
		t.Helper()
		body := map[string]string{"project": project, "title": title}
		if parent != "" {
			body["parent"] = parent
		}
		return apitest.CreateIssue(t, tour.Handler, body, "alice").Key
	}
	root := create("Build the instrument", "")
	child := create("Assemble the instrument frame", root)
	grandchild := create("Machine the mounting brackets", child)
	inactive := create("Source the instrument case", root)
	stale := create("Test the instrument wiring", root)
	unrelated := create("Restore the workshop air supply", "")

	base := apitest.DatabaseClock(t, tour.Database).UTC().Truncate(time.Second).Add(-time.Hour)
	mark := func(minute int, status string) timelineChildSpanMark {
		return timelineChildSpanMark{base.Add(time.Duration(minute) * time.Minute), status}
	}
	rng := rand.New(rand.NewPCG(10248, 1))
	statuses := []string{"triage", "todo", "in_progress", "testing", "needs_review"}
	randomTail := func(history []timelineChildSpanMark, finalStatus string) []timelineChildSpanMark {
		at := history[len(history)-1].at
		for range 4 {
			at = at.Add(time.Duration(rng.IntN(3)+1) * time.Minute)
			history = append(history, timelineChildSpanMark{at, statuses[rng.IntN(len(statuses))]})
		}
		return append(history, timelineChildSpanMark{at.Add(time.Minute), finalStatus})
	}

	staleStart := mark(2, "in_progress")
	staleLast := mark(5, "needs_review")
	const staleCurrent = "testing"
	histories := []struct {
		key   string
		marks []timelineChildSpanMark
	}{
		{child, randomTail([]timelineChildSpanMark{
			mark(0, "in_progress"), mark(1, "in_progress"),
			mark(3, "needs_review"), mark(3, "in_progress"), mark(3, "testing"),
			mark(5, "done"), mark(7, "todo"), mark(9, "needs_review"), mark(8, "in_progress"),
		}, "testing")},
		{grandchild, randomTail([]timelineChildSpanMark{mark(2, "triage"), mark(4, "testing")}, "done")},
		{inactive, []timelineChildSpanMark{mark(0, "triage"), mark(4, "backlog"), mark(8, "todo")}},
		{stale, []timelineChildSpanMark{mark(0, "triage"), staleStart, staleLast}},
	}
	for _, history := range histories {
		seedTimelineChildSpanHistory(t, tour, history.key, history.marks)
	}
	apitest.SeedExec(t, tour.Database, "set the current status without an event mark",
		`update issues set status = $2 where key = $1`, stale, staleCurrent)
	seedTimelineChildSpanHistory(t, tour, unrelated, []timelineChildSpanMark{mark(0, "triage"), mark(2, "testing")})

	type span struct {
		Status    string          `json:"status"`
		StartedAt time.Time       `json:"started_at"`
		EndedAt   json.RawMessage `json:"ended_at"`
	}
	type issue struct {
		Key    string `json:"key"`
		Status string `json:"status"`
		Spans  []span `json:"spans"`
	}
	reply := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+root+"?exclude=artifacts&include=timeline", nil, "alice")
	answer := timelineOf[struct {
		AsOf     time.Time `json:"as_of"`
		Children []issue   `json:"child_issues"`
	}](t, apitest.WantStatus(t, "read descendant status spans", reply, http.StatusOK))
	if len(answer.Children) != len(histories) {
		t.Fatalf("child_issues has %d rows, want %d: %+v", len(answer.Children), len(histories), answer.Children)
	}
	byKey := make(map[string]issue, len(answer.Children))
	for _, row := range answer.Children {
		if _, exists := byKey[row.Key]; exists {
			t.Fatalf("duplicate child_issues row for %s", row.Key)
		}
		byKey[row.Key] = row
	}
	for _, history := range histories {
		t.Run(history.key, func(t *testing.T) {
			row, found := byKey[history.key]
			if !found {
				t.Fatalf("missing child_issues row for %s, got %v", history.key, answer.Children)
			}
			last := history.marks[len(history.marks)-1]
			if last.at.After(answer.AsOf) {
				t.Fatalf("fixture's last mark %v is after the timeline snapshot %v", last.at, answer.AsOf)
			}
			wantStatus := last.status
			want := modelTimelineChildSpans(history.marks)
			if history.key == stale {
				wantStatus = staleCurrent
				want = []timelineChildSpanInterval{{staleStart, &staleLast.at}}
			}
			if row.Status != wantStatus {
				t.Errorf("child status = %q, want current status %q", row.Status, wantStatus)
			}
			if row.Spans == nil || len(row.Spans) != len(want) {
				t.Fatalf("spans = %+v (nil=%t), want %+v", row.Spans, row.Spans == nil, want)
			}
			for i, got := range row.Spans {
				expected := want[i]
				if got.Status != expected.status || !got.StartedAt.Equal(expected.at) {
					t.Errorf("span %d starts with %s at %v, want %s at %v", i, got.Status, got.StartedAt, expected.status, expected.at)
				}
				var end *time.Time
				if err := json.Unmarshal(got.EndedAt, &end); err != nil {
					t.Errorf("span %d ended_at = %q, want a timestamp or explicit null: %v", i, got.EndedAt, err)
					continue
				}
				if (end == nil) != (expected.end == nil) || end != nil && !end.Equal(*expected.end) {
					t.Errorf("span %d ended_at = %s, want %v", i, got.EndedAt, expected.end)
				}
			}
		})
	}
}

type timelineChildSpanInterval struct {
	timelineChildSpanMark
	end *time.Time
}

func modelTimelineChildSpans(marks []timelineChildSpanMark) []timelineChildSpanInterval {
	marks = slices.Clone(marks)
	for i := 1; i < len(marks); i++ {
		if marks[i].at.Before(marks[i-1].at) {
			marks[i].at = marks[i-1].at
		}
	}
	spans := []timelineChildSpanInterval{}
	for i := 0; i < len(marks); {
		start := marks[i]
		i++
		for i < len(marks) && marks[i].status == start.status {
			i++
		}
		switch start.status {
		case "in_progress", "testing", "needs_review":
			var end *time.Time
			if i < len(marks) {
				end = &marks[i].at
			}
			spans = append(spans, timelineChildSpanInterval{start, end})
		}
	}
	return spans
}

func seedTimelineChildSpanHistory(t *testing.T, tour *testserver.RouteTour, key string, marks []timelineChildSpanMark) {
	t.Helper()
	initial := marks[0]
	apitest.SeedExec(t, tour.Database, "date the initial status for "+key, `
		with initial as (
			update issues set created_at = $2, updated_at = $2, status = $3 where key = $1
			returning key, created_at, status
		)
		update events set created_at = initial.created_at,
			payload = payload || jsonb_build_object('status', initial.status,
				'created_at', initial.created_at, 'updated_at', initial.created_at)
		from initial where issue_key = initial.key and type = 'issue.created'`, key, initial.at, initial.status)
	if err := pgx.BeginFunc(t.Context(), tour.Database.Pool, func(tx pgx.Tx) error {
		for i, mark := range marks[1:] {
			kind, changed := "issue.updated", "status"
			if mark.status == "done" {
				kind = "issue.closed"
			}
			if mark.status == marks[i].status {
				changed = "title"
			}
			if _, err := tx.Exec(t.Context(), `
			with next as (
				update issues set last_seq = last_seq + 1, status = $3, updated_at = $4,
					closed_at = case when $3::text = 'done' then $4::timestamptz end
				where key = $1 returning key, last_seq, status, updated_at, closed_at
			)
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select next.key, next.last_seq, $2, original.actor,
				original.payload || jsonb_build_object('status', next.status, 'updated_at', next.updated_at,
					'closed_at', next.closed_at, 'last_seq', next.last_seq, 'changed', array[$5::text]),
				false, next.updated_at
			from next join events original on original.issue_key = next.key and original.type = 'issue.created'`,
				key, kind, mark.status, mark.at, changed); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append status snapshots for %s: %v", key, err)
	}
}

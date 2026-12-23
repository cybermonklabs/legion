package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func TestEachStopRaisesTheEpochOfTheIssueAndItsOpenDescendants(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"backlog", "icebox", "triage", "done", "remove-label"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			root := createTestIssue(t, handler, "RUN", "Root of the working tree")
			child := createChildIssue(t, handler, "RUN", root, "Child").Key
			grandchild := createChildIssue(t, handler, "RUN", child, "Grandchild").Key
			closed := createChildIssue(t, handler, "RUN", root, "Closed child").Key
			foreign := createTestIssue(t, handler, "ELSE", "Cross-project child")
			requireWorkEngineStatus(t, dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+foreign,
				map[string]any{"parent": root}, "alice"), http.StatusOK)
			ctx := t.Context()
			open := []string{root, child, grandchild, foreign}
			if _, err := database.Pool.Exec(ctx, `update issues set status = 'in_progress', labels = array['legion'] where key = any($1)`, open); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, closed); err != nil {
				t.Fatal(err)
			}
			path := "/api/v2/issues/" + root
			fields := map[string]any{"status": stop}
			rootStatus := stop
			if stop == "remove-label" {
				fields, rootStatus = map[string]any{"labels": []string{}}, "in_progress"
			}
			write := func(status int) {
				t.Helper()
				requireWorkEngineStatus(t, dispatchRequest(t, handler, http.MethodPatch, path, fields, "alice"), status)
			}
			assertState := func(key, status string, epoch int64) {
				t.Helper()
				var gotStatus string
				var gotEpoch int64
				if err := database.Pool.QueryRow(ctx, `select status, run_epoch from issues where key = $1`, key).Scan(&gotStatus, &gotEpoch); err != nil {
					t.Fatal(err)
				}
				if gotStatus != status || gotEpoch != epoch {
					t.Fatalf("%s: status %s epoch %d, want %s epoch %d", key, gotStatus, gotEpoch, status, epoch)
				}
			}
			if _, err := database.Pool.Exec(ctx, `alter table issues add constraint reject_child_stop_control check (key <> '`+grandchild+`' or run_epoch = 1)`); err != nil {
				t.Fatal(err)
			}
			write(http.StatusInternalServerError)
			for _, key := range open {
				assertState(key, "in_progress", 1)
			}
			if _, err := database.Pool.Exec(ctx, `alter table issues drop constraint reject_child_stop_control`); err != nil {
				t.Fatal(err)
			}
			write(http.StatusOK)
			assertState(root, rootStatus, 2)
			assertState(closed, "done", 1)
			for _, key := range open[1:] {
				assertState(key, "backlog", 2)
				var raw json.RawMessage
				if err := database.Pool.QueryRow(ctx, `select engine_payload from events
					where issue_key = $1 and type = 'issue.status_changed' order by seq desc limit 1`, key).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var event engineevent.IssueStatusChangedEngine
				if err := json.Unmarshal(raw, &event); err != nil || event.RunEpoch != 2 || event.Payload.PreviousRunEpoch != 1 || event.Payload.Reason != "stop_by_parent" {
					t.Fatalf("%s: stop fact is not fenced to the previous run: %s (%v)", key, raw, err)
				}
			}
		})
	}
}

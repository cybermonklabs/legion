package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func TestEachStopRaisesTheEpochOfTheIssueAndItsOpenDescendants(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"backlog", "icebox", "triage", "done", "remove-label", "remove-upper-label", "rename-label"} {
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
			label := "legion"
			if stop == "remove-upper-label" {
				label = "LEGION"
			}
			if _, err := database.Pool.Exec(ctx, `update issues set status = 'in_progress', labels=array[$2::text],
				claimed_by='{"kind":"user","id":"alice"}', claimed_at=now()
				where key = any($1)`, open, label); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, closed); err != nil {
				t.Fatal(err)
			}
			path := "/api/v2/issues/" + root
			fields := map[string]any{"status": stop}
			rootStatus := stop
			if stop == "remove-label" || stop == "remove-upper-label" {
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
			if stop == "rename-label" {
				fields = map[string]any{"labels": []string{"Legion"}}
				write(http.StatusOK)
				var event engineevent.IssueLabelsChangedEngine
				var raw json.RawMessage
				if err := database.Pool.QueryRow(ctx, `select engine_payload from events where engine_issue_key=$1
					and type='issue.labels_changed' order by event_seq desc limit 1`, root).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &event); err != nil || !event.Payload.Legion {
					t.Fatalf("case-only rename removed Legion on the engine feed: %s (%v)", raw, err)
				}
				for _, key := range open {
					assertState(key, "in_progress", 1)
				}
				return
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
			for _, key := range open {
				if key != root || stop != "done" {
					var holder *string
					if err := database.Pool.QueryRow(ctx, `select claimed_by->>'id' from issues where key=$1`, key).Scan(&holder); err != nil || holder == nil || *holder != "alice" {
						t.Errorf("%s lost its existing claim after stop: %v (%v)", key, holder, err)
					}
				}
				var count int
				kind := "issue.updated"
				if key == root && stop == "done" {
					kind = "issue.closed"
				}
				if err := database.Pool.QueryRow(ctx, `select count(*) from events where issue_key=$1 and type=$2
					and payload->>'run_epoch'='2' and payload->>'previous_run_epoch'='1'`, key, kind).Scan(&count); err != nil || count != 1 {
					t.Errorf("%s: got %d %s events with the prior epoch (want one): %v", key, count, kind, err)
				}
			}
			for _, key := range open[1:] {
				assertState(key, "backlog", 2)
				var raw json.RawMessage
				if err := database.Pool.QueryRow(ctx, `select engine_payload from events
					where engine_issue_key = $1 and type = 'issue.status_changed' order by event_seq desc limit 1`, key).Scan(&raw); err != nil {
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

func TestIssueUpdatedIdentifiesTheRootStopOfEachDescendant(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	root := createTestIssue(t, handler, "RUN", "Working root")
	child := createChildIssue(t, handler, "RUN", root, "Working child").Key
	grandchild := createChildIssue(t, handler, "RUN", child, "Working grandchild").Key
	for _, key := range []string{root, child, grandchild} {
		setIssueStatus(t, handler, key, "in_progress")
	}

	stop := func(key string) {
		t.Helper()
		reply := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"status": "backlog"}, "alice")
		requireWorkEngineStatus(t, reply, http.StatusOK)
	}
	backlogEvent := func(key string, after int) map[string]any {
		t.Helper()
		path := "/api/v1/issues/" + key + "/events?after=" + strconv.Itoa(after)
		reply := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		requireWorkEngineStatus(t, reply, http.StatusOK)
		var found map[string]any
		for _, event := range decodeBody[[]struct {
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		}](t, reply) {
			if event.Type != "issue.updated" || event.Payload["status"] != "backlog" {
				continue
			}
			if found != nil {
				t.Fatalf("%s has more than one backlog issue.updated event after %d", key, after)
			}
			found = event.Payload
		}
		if found == nil {
			t.Fatalf("%s has no backlog issue.updated event after %d: %s", key, after, reply.Body)
		}
		return found
	}

	directAfter := issueLastSeq(t, db, grandchild)
	stop(grandchild)
	direct := backlogEvent(grandchild, directAfter)
	for _, key := range []string{"stopped_by_issue", "stopped_by_issue_run_epoch"} {
		if value, present := direct[key]; present {
			t.Errorf("a person's direct stop included %s = %v", key, value)
		}
	}

	rootAfter, childAfter, grandchildAfter := issueLastSeq(t, db, root), issueLastSeq(t, db, child), issueLastSeq(t, db, grandchild)
	stop(root)
	rootEvent := backlogEvent(root, rootAfter)
	rootEpoch, ok := rootEvent["run_epoch"].(float64)
	if !ok || rootEpoch != 2 {
		t.Fatalf("root stop run epoch = %v, want 2", rootEvent["run_epoch"])
	}
	for key, after := range map[string]int{child: childAfter, grandchild: grandchildAfter} {
		descendant := backlogEvent(key, after)
		if descendant["stopped_by_issue"] != root || descendant["stopped_by_issue_run_epoch"] != rootEpoch {
			t.Errorf("%s stopped by %v at root epoch %v, want %s at %v",
				key, descendant["stopped_by_issue"], descendant["stopped_by_issue_run_epoch"], root, rootEpoch)
		}
		if key == grandchild && descendant["run_epoch"] != float64(3) {
			t.Errorf("grandchild's own run epoch = %v, want 3 to distinguish it from the root's epoch", descendant["run_epoch"])
		}
	}
}

func TestAReparentedChildIsNotStoppedWithItsOldParent(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	root := createTestIssue(t, handler, "RUN", "Old parent")
	other := createChildIssue(t, handler, "RUN", root, "New root").Key
	child := createChildIssue(t, handler, "RUN", root, "Moving child").Key
	twin := createChildIssue(t, handler, "RUN", root, "Unmoved child").Key
	patch := func(key string, fields map[string]any) {
		t.Helper()
		requireWorkEngineStatus(t, dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+key, fields, "alice"), http.StatusOK)
	}
	patch(other, map[string]any{"parent": nil})
	patch(child, map[string]any{"parent": other, "status": "in_progress"})
	patch(twin, map[string]any{"status": "in_progress"})
	patch(root, map[string]any{"status": "backlog"})
	for _, row := range []struct {
		key, status string
		epoch       int64
	}{{child, "in_progress", 1}, {twin, "backlog", 2}} {
		var status string
		var epoch int64
		if err := db.Pool.QueryRow(t.Context(), `select status,run_epoch from issues where key=$1`, row.key).
			Scan(&status, &epoch); err != nil || status != row.status || epoch != row.epoch {
			t.Fatalf("%s has %s at epoch %d (%v), want %s at %d", row.key, status, epoch, err, row.status, row.epoch)
		}
	}
}

func TestAMetadataEditRaisesNoEpoch(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	key := createTestIssue(t, handler, "RUN", "Title before")
	requireWorkEngineStatus(t, dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+key,
		map[string]any{"title": "Title after", "labels": []string{"doc"}}, "alice"), http.StatusOK)
	var title string
	var epoch int64
	if err := db.Pool.QueryRow(t.Context(), `select title,run_epoch from issues where key=$1`, key).
		Scan(&title, &epoch); err != nil || title != "Title after" || epoch != 1 {
		t.Fatalf("metadata write left title %q, epoch %d (%v)", title, epoch, err)
	}
}

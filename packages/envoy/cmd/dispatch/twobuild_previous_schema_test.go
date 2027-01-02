//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// The previous release serves beside this tree's migrations while a release rolls, and it serves
// them alone after a rollback.
func TestThePreviousReleaseServesTheSchemaOfThisTree(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	b := &twoBuilds{dispatchPair: newPair(t), build: build}
	facts.DropHandWrittenRows(t, b.database.Pool)
	previous := b.startPrevious(t, nil)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the previous release's output:\n%s", previous.Output.String())
		}
	})
	waitReadyz(t, previous)
	t.Logf("the build of %s is ready", shortCommit(build.commit))
	issue, document := seedThroughTheEarlierBuild(t, previous, b.databaseURL(t))
	previous.call(t, http.MethodPost, "/api/v2/priorities", `{"id":"prev","title":"Written by the previous release"}`, http.StatusCreated)
	for _, page := range []string{
		"/",
		"/api/v1/inbox",
		"/api/v2/broadcasts",
		"/api/v1/priorities",
		"/api/v1/projects",
		"/api/v1/projects/" + seedProject + "/artifacts",
		"/api/v1/issues?project=" + seedProject,
		"/api/v1/issues/" + issue,
		"/api/v1/issues/" + issue + "/comments",
		"/api/v1/issues/" + issue + "/asks",
		"/api/v1/issues/" + issue + "/artifacts",
		"/api/v1/artifacts/" + document,
		"/api/v1/search?q=upgrade",
		"/api/v2/issues?project=" + seedProject,
	} {
		if _, err := previous.tryCall(http.MethodGet, page, "", http.StatusOK); err != nil {
			t.Error(err)
		}
	}
	previous.documentText(t, document)
}

func TestRoleFailureReceiverUpgradeAndRollback(t *testing.T) {
	t.Parallel()
	forEachEarlierBuild(t, func(t *testing.T, build previousBuild) {
		dispatchSlots.reserve(t, 2)
		earlierDatabase := previousOnlyDatabase(t, build)
		var earlierHasOccurrences bool
		if err := earlierDatabase.Pool.QueryRow(t.Context(), `select to_regclass('public.issue_role_failure_occurrences') is not null`).Scan(&earlierHasOccurrences); err != nil {
			t.Fatalf("read earlier Dispatch's failure occurrence schema: %v", err)
		}
		t.Logf("earlier Dispatch %s has failure occurrences: %t", build.commit, earlierHasOccurrences)
		b := newTwoBuildsOf(t, build)
		old := b.startPrevious(t, nil)
		current := b.startCurrent(t, nil)
		const project = "FAILURE"
		old.createProject(t, project, "An issue's agent failure records")
		t.Logf("using earlier Dispatch %s", build.commit)
		type receipt struct {
			Issue     string         `json:"issue"`
			EventID   int64          `json:"event_id"`
			Seq       int            `json:"seq"`
			CreatedAt time.Time      `json:"created_at"`
			Failure   map[string]any `json:"failure"`
		}
		post := func(t *testing.T, server *dispatchProcess, issue, task, kind, session, cause string, status int) receipt {
			t.Helper()
			request := map[string]any{
				"actor": seedSession("legion-daemon:" + project),
				"kind":  kind, "role": "implementer", "launch": 1,
				"at": "2026-12-31T12:00:00Z", "session": session, "cause": cause,
			}
			if task != "" {
				request["task"] = task
			}
			body := seedAgentCall(t, server, http.MethodPost, "/api/v2/issues/"+issue+"/role-failures", request, status)
			if status == http.StatusBadRequest {
				return receipt{}
			}
			var answer receipt
			if err := json.Unmarshal(body, &answer); err != nil || answer.Issue != issue ||
				answer.EventID == 0 || answer.Seq == 0 || answer.CreatedAt.IsZero() || len(answer.Failure) == 0 {
				t.Fatalf("agent failure did not return a full receipt: %v", err)
			}
			if _, visible := answer.Failure["occurrence_id"]; visible {
				t.Fatal("the private occurrence ID is in the receipt")
			}
			return answer
		}
		attach := func(t *testing.T, event receipt, occurrence uuid.UUID) {
			t.Helper()
			if _, err := b.database.Pool.Exec(t.Context(), `insert into issue_role_failure_occurrences (event_id, issue_key, occurrence_id)
				values ($1, $2, $3)`, event.EventID, event.Issue, occurrence); err != nil {
				t.Fatalf("attach occurrence to event %d: %v", event.EventID, err)
			}
		}
		replay := func(t *testing.T, server *dispatchProcess, task string, want receipt) {
			t.Helper()
			got := post(t, server, want.Issue, task, "process_lost", "worker-changed", "oom_killed", http.StatusOK)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("retry returned receipt %d at %d, want %d at %d", got.EventID, got.Seq, want.EventID, want.Seq)
			}
		}
		readFeed := func(t *testing.T, server *dispatchProcess, issue string, occurrence uuid.UUID, want ...receipt) {
			t.Helper()
			body := server.call(t, http.MethodGet, "/api/v2/issues/"+issue+"/events", "", http.StatusOK)
			if strings.Contains(string(body), occurrence.String()) || strings.Contains(string(body), `"occurrence_id"`) || strings.Contains(string(body), `"task_binding"`) {
				t.Fatal("issue feed exposes a private failure association")
			}
			var feed struct {
				Items []struct {
					ID      int64          `json:"id"`
					Type    string         `json:"type"`
					Payload map[string]any `json:"payload"`
				} `json:"items"`
			}
			if err := json.Unmarshal(body, &feed); err != nil {
				t.Fatal(err)
			}
			expected := make(map[int64]map[string]any, len(want))
			for _, event := range want {
				expected[event.EventID] = event.Failure
			}
			for _, event := range feed.Items {
				if event.Type != "issue.role_failed" {
					continue
				}
				if payload, ok := expected[event.ID]; !ok || !reflect.DeepEqual(event.Payload, payload) {
					t.Fatalf("issue feed has unexpected failure %d: %+v", event.ID, event.Payload)
				}
				delete(expected, event.ID)
			}
			if len(expected) != 0 {
				t.Fatalf("issue feed lacks %d expected failure events", len(expected))
			}
		}
		type rollbackCase struct {
			name, task string
			original   receipt
			keyed      receipt
			legacy     receipt
		}
		var rollback []rollbackCase
		for _, entry := range []struct{ name, task string }{{"taskless", ""}, {"short-task", "wire-reader"}} {
			t.Run(entry.name, func(t *testing.T) {
				legacyFirst, _ := old.createIssueIn(t, project, "A legacy failure before an occurrence", "# Spec\n")
				keyedFirst, _ := old.createIssueIn(t, project, "An occurrence before a legacy failure", "# Spec\n")
				occurrence := uuid.New()

				original := post(t, old, legacyFirst, entry.task, "process_lost", "worker-original", "died", http.StatusCreated)
				replay(t, current, entry.task, original)
				keyedLater := post(t, current, legacyFirst, entry.task, "start_failed", "worker-refused", "launch_refused", http.StatusCreated)
				attach(t, keyedLater, uuid.New())
				if _, err := b.database.Pool.Exec(t.Context(), `update events set payload = jsonb_set(payload, '{kind}', '"process_lost"') where id = $1`, keyedLater.EventID); err != nil {
					t.Fatal(err)
				}
				keyedLater.Failure["kind"] = "process_lost"
				replay(t, current, entry.task, original)

				keyed := post(t, old, keyedFirst, entry.task, "process_lost", "worker-with-key", "died", http.StatusCreated)
				attach(t, keyed, occurrence)
				startFailed := post(t, current, keyedFirst, entry.task, "start_failed", "worker-refused", "launch_refused", http.StatusCreated)
				attach(t, startFailed, occurrence)
				legacy := post(t, current, keyedFirst, entry.task, "process_lost", "worker-unkeyed", "died", http.StatusCreated)
				if legacy.EventID == keyed.EventID || legacy.Seq <= keyed.Seq {
					t.Fatalf("compatible receiver reused occurrence receipt %d for a keyless write", keyed.EventID)
				}
				replay(t, current, entry.task, legacy)
				readFeed(t, current, keyedFirst, occurrence, keyed, startFailed, legacy)
				readFeed(t, old, keyedFirst, occurrence, keyed, startFailed, legacy)
				rollback = append(rollback, rollbackCase{entry.name, entry.task, original, keyed, legacy})
			})
		}

		t.Run("full-key-without-retained-launch", func(t *testing.T) {
			issue, _ := old.createIssueIn(t, project, "A keyless full key", "# Spec\n")
			for _, server := range []*dispatchProcess{old, current} {
				post(t, server, issue, fmt.Sprintf("%s/plan-md#work@1", issue), "process_lost", "worker", "died", http.StatusBadRequest)
				readFeed(t, server, issue, uuid.New())
			}
		})

		stop(t, current)
		for _, entry := range rollback {
			t.Run(entry.name+"-rollback", func(t *testing.T) {
				replay(t, old, entry.task, entry.original)
				got := post(t, old, entry.keyed.Issue, entry.task, "process_lost", "worker-rollback", "oom_killed", http.StatusOK)
				if !earlierHasOccurrences {
					if !reflect.DeepEqual(got, entry.keyed) {
						t.Fatalf("the earlier receiver did not exhibit its keyed-first collision: got %d, want %d", got.EventID, entry.keyed.EventID)
					}
					t.Logf("known rollback failure: keyed receipt %d returned, keyless receipt is %d", got.EventID, entry.legacy.EventID)
				} else if !reflect.DeepEqual(got, entry.legacy) {
					t.Fatalf("rollback returned receipt %d at %d, want %d at %d", got.EventID, got.Seq, entry.legacy.EventID, entry.legacy.Seq)
				}
			})
		}
	})
}

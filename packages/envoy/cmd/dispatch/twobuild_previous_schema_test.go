//go:build twobuild

package main

import (
	"encoding/json"
	"net/http"
	"reflect"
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
		if !build.earlier {
			t.Fatal("this test needs the actual earlier release")
		}
		dispatchSlots.reserve(t, 2)
		b := newTwoBuildsOf(t, build)
		old := b.startPrevious(t, nil)
		current := b.startCurrent(t, nil)
		const project = "FAILURE"
		old.createProject(t, project, "An issue's agent failure records")
		legacyIssue, _ := old.createIssueIn(t, project, "Only unkeyed failures", "# Spec\n")
		keyedFirst, _ := old.createIssueIn(t, project, "An occurrence before a legacy receipt", "# Spec\n")
		type receipt struct {
			Issue     string         `json:"issue"`
			EventID   int64          `json:"event_id"`
			Seq       int            `json:"seq"`
			CreatedAt time.Time      `json:"created_at"`
			Failure   map[string]any `json:"failure"`
		}
		post := func(server *dispatchProcess, issue, session, cause string, status int) receipt {
			t.Helper()
			body := seedAgentCall(t, server, http.MethodPost, "/api/v2/issues/"+issue+"/role-failures", map[string]any{
				"actor": seedSession("legion-daemon:" + project),
				"kind":  "process_lost", "role": "implementer", "launch": 1,
				"at": "2026-12-31T12:00:00Z", "session": session, "cause": cause, "detail": session,
			}, status)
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
		legacy := post(old, legacyIssue, "worker-original", "died", http.StatusCreated)
		if again := post(current, legacyIssue, "worker-changed", "oom_killed", http.StatusOK); !reflect.DeepEqual(again, legacy) {
			t.Fatalf("the compatible receiver changed legacy receipt %d to %d", legacy.EventID, again.EventID)
		}

		keyed := post(old, keyedFirst, "worker-with-key", "died", http.StatusCreated)
		if _, err := b.database.Pool.Exec(t.Context(), `insert into issue_role_failure_occurrences (event_id, issue_key, occurrence_id)
			values ($1, $2, $3)`, keyed.EventID, keyedFirst, uuid.New()); err != nil {
			t.Fatalf("attach the fixture's private occurrence to event %d: %v", keyed.EventID, err)
		}
		unkeyed := post(current, keyedFirst, "worker-unkeyed", "died", http.StatusCreated)
		if unkeyed.EventID == keyed.EventID || unkeyed.Seq <= keyed.Seq {
			t.Fatalf("the compatible receiver reused keyed receipt %d for a legacy write", keyed.EventID)
		}
		if again := post(current, keyedFirst, "worker-changed", "oom_killed", http.StatusOK); !reflect.DeepEqual(again, unkeyed) {
			t.Fatalf("the compatible receiver changed legacy receipt %d to %d", unkeyed.EventID, again.EventID)
		}

		stop(t, current)
		if again := post(old, legacyIssue, "worker-rollback", "oom_killed", http.StatusOK); !reflect.DeepEqual(again, legacy) {
			t.Fatalf("image rollback changed unkeyed-only receipt %d to %d", legacy.EventID, again.EventID)
		}
		if again := post(old, keyedFirst, "worker-rollback", "oom_killed", http.StatusOK); !reflect.DeepEqual(again, keyed) {
			t.Fatalf("the earlier build did not exhibit the keyed-first collision: got %d, want %d", again.EventID, keyed.EventID)
		}
	})
}

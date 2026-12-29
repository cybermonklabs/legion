//go:build twobuild && testhooks

package main

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoBuildsKeepTheRoomsInStep(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, map[string]string{"DISPATCH_TEST_ROOM_REREAD": "off"})
	project := uniqueProjectKey(t, "BRIDGE")
	current.createProject(t, project, "Two builds share rooms")
	issue, artifactID := createDocument(t, current, project, "Both builds keep each edit", "Room bridge.\n")
	sides := builds.documentSides(t)
	open := func(side int, id, scope string) *roomProofBrowser {
		t.Helper()
		page := sides[side].page
		return openRoomProofBrowser(t, sides[side].process, id, dispatchTestLogin, "?"+page.query.Encode(), page.token, scope)
	}
	older, newer := open(0, artifactID, "read-write"), open(1, artifactID, "read-write")
	for index := range 50 {
		for side, browser := range []*roomProofBrowser{older, newer} {
			marker := fmt.Sprintf("bridge%d-%03dx", side, index)
			browser.append(t, marker)
			[]*roomProofBrowser{newer, older}[side].contains(t, marker)
		}
	}
	for side, process := range []*dispatchProcess{previous, current} {
		marker := fmt.Sprintf("bridge-http-%d", side)
		roomProofHTTPAppend(t, process, artifactID, marker)
		older.contains(t, marker)
		newer.contains(t, marker)
	}
	stored := storedDocumentText(t, builds, artifactID)
	missing, duplicate := 0, 0
	for index := range 50 {
		for side := range 2 {
			marker := fmt.Sprintf("bridge%d-%03dx", side, index)
			switch n := strings.Count(stored, marker); {
			case n == 0:
				missing++
			case n > 1:
				duplicate++
			}
		}
	}
	t.Logf("two-build acknowledged edits: previous=%s current=%s browsers=100 http=2 missing=%d duplicate=%d", builds.build.commit, builds.executable.stamp, missing, duplicate)
	if missing != 0 || duplicate != 0 {
		t.Fatalf("two-build acknowledged edits: missing=%d duplicate=%d, want zero", missing, duplicate)
	}
	requireProcessRoomsEqual(t, artifactID, previous, current)
	if !reflect.DeepEqual(older.doc.StateVector(), newer.doc.StateVector()) {
		t.Fatal("the two builds' browsers end with different state vectors")
	}
	for side, browser := range []*roomProofBrowser{older, newer} {
		client := uint64(8100 + side)
		state := map[string]any{"user": map[string]any{"name": fmt.Sprintf("build-%d", side)}, "cursor": map[string]any{"anchor": float64(1), "head": float64(1)}}
		browser.setAwareness(t, client, 1, state)
		[]*roomProofBrowser{newer, older}[side].awarenessOnce(t, client, state)
	}
	older.awarenessOnce(t, 8101, map[string]any{"user": map[string]any{"name": "build-1"}, "cursor": map[string]any{"anchor": float64(1), "head": float64(1)}})
	newer.awarenessOnce(t, 8100, map[string]any{"user": map[string]any{"name": "build-0"}, "cursor": map[string]any{"anchor": float64(1), "head": float64(1)}})
	current.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/compactions", `{}`, http.StatusOK)
	requireProcessRoomsEqual(t, artifactID, previous, current)

	rollbackRoomIssueChange(t, builds.dispatchPair, issue)
	for side, writer := range []*dispatchProcess{previous, current} {
		rolledBack := fmt.Sprintf("bridge-rolled-back-%d", side)
		roomProofRefuseCommit(t, builds, writer, "doc_updates", fmt.Sprintf("new.artifact_id = '%s'::uuid", artifactID),
			http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
			fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, rolledBack+"\n"))
		roomProofRefuseCommit(t, builds, writer, "issues", fmt.Sprintf("new.key = '%s'", issue),
			http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"done"}`)
		for index, browser := range []*roomProofBrowser{older, newer} {
			marker := fmt.Sprintf("bridge-after-rollback-%d-%d", side, index)
			browser.append(t, marker)
			[]*roomProofBrowser{newer, older}[index].contains(t, marker)
		}
		if strings.Contains(storedDocumentText(t, builds, artifactID), rolledBack) ||
			strings.Contains(renderDocument(older.doc), rolledBack) || strings.Contains(renderDocument(newer.doc), rolledBack) {
			t.Fatalf("a rolled-back write through build %d changed a room", side)
		}
	}
	for side, writer := range []*dispatchProcess{previous, current} {
		writer.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"done"}`, http.StatusOK)
		committed := time.Now()
		requireRoomEndedBy(t, older.ended, committed, 2*time.Second, "close by "+builds.buildName(writer))
		requireRoomEndedBy(t, newer.ended, committed, 2*time.Second, "close by "+builds.buildName(writer))
		older, newer = open(0, artifactID, "readonly"), open(1, artifactID, "readonly")
		before := processRoomState(t, current, artifactID)
		processes := []*dispatchProcess{previous, current}
		beforeCounters := [2]int64{}
		beforeCloses := [2]int64{}
		for index, process := range processes {
			counters := processRoomCounters(t, process, artifactID)
			beforeCounters[index] = counters.NotifiedIssueCloses
			beforeCloses[index] = counters.RoomCloses
		}
		if _, err := builds.database.Pool.Exec(testwait.Context(t), `select pg_notify('dispatch_issue_open_changed', $1)`, issue); err != nil {
			t.Fatalf("repeat the closed issue's wake: %v", err)
		}
		for index, process := range processes {
			testwait.Until(t, "the "+builds.buildName(process)+" to apply the repeated issue-close wake", func() (string, bool) {
				counters := processRoomCounters(t, process, artifactID)
				if counters.RoomCloses != beforeCloses[index] {
					t.Fatalf("the repeated issue-close wake closed the %s's correctly admitted room again: before=%d after=%d",
						builds.buildName(process), beforeCloses[index], counters.RoomCloses)
				}
				return fmt.Sprintf("issue wakes=%d before=%d", counters.NotifiedIssueCloses, beforeCounters[index]),
					counters.NotifiedIssueCloses > beforeCounters[index]
			})
		}
		roomProofRequireOpen(t, older, newer)
		if after := processRoomState(t, current, artifactID); !reflect.DeepEqual(before, after) {
			t.Fatal("a repeated issue-close wake changed the room's document")
		}
		writer.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"todo"}`, http.StatusOK)
		committed = time.Now()
		requireRoomEndedBy(t, older.ended, committed, 2*time.Second, "reopen by "+builds.buildName(writer))
		requireRoomEndedBy(t, newer.ended, committed, 2*time.Second, "reopen by "+builds.buildName(writer))
		older, newer = open(0, artifactID, "read-write"), open(1, artifactID, "read-write")
		marker := fmt.Sprintf("bridge-reopened-%d", side)
		older.append(t, marker)
		newer.contains(t, marker)
	}
	for _, closed := range []bool{true, false} {
		status, scope := "todo", "read-write"
		if closed {
			status, scope = "done", "readonly"
		}
		if _, err := builds.database.Pool.Exec(testwait.Context(t), `update issues set status = $2, closed_at = case when $3 then now() else null end where key = $1`, issue, status, closed); err != nil {
			t.Fatalf("change issue state by SQL alone: %v", err)
		}
		committed := time.Now()
		requireRoomEndedBy(t, older.ended, committed, 2*time.Second, "SQL-only issue state at the previous build")
		requireRoomEndedBy(t, newer.ended, committed, 2*time.Second, "SQL-only issue state at the current build, with reread off")
		older, newer = open(0, artifactID, scope), open(1, artifactID, scope)
	}
	for side, writer := range []*dispatchProcess{previous, current} {
		untouched := makeTypedDocument(t, writer, builds.buildName(writer), issue, fmt.Sprintf("Removed through build %d.md", side))
		a, b := open(0, untouched.id, "read-write"), open(1, untouched.id, "read-write")
		writer.call(t, http.MethodDelete, "/api/v1/artifacts/"+untouched.id, "", http.StatusNoContent)
		committed := time.Now()
		requireRoomEndedBy(t, a.ended, committed, 2*time.Second, "deletion at previous build")
		requireRoomEndedBy(t, b.ended, committed, 2*time.Second, "deletion at current build")
		id, _ := uploadVersionedDocument(t, writer, issue, fmt.Sprintf("Bridge pre-mortem %d.md", side), roomProofPremortem)
		a, b = open(0, id, "read-write"), open(1, id, "read-write")
		var slug string
		if err := builds.database.Pool.QueryRow(testwait.Context(t), `select slug from artifacts where id = $1`, id).Scan(&slug); err != nil {
			t.Fatalf("read the pre-mortem slug: %v", err)
		}
		writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts/"+slug+"/premortem-convert", `{"prevented_by":[{"risk":0,"checks":[],"reason":"No check is needed for the fixture's risk."}]}`, http.StatusOK)
		committed = time.Now()
		requireRoomEndedBy(t, a.ended, committed, 2*time.Second, "retirement at previous build")
		requireRoomEndedBy(t, b.ended, committed, 2*time.Second, "retirement at current build")
	}
}

func roomProofRequireOpen(t *testing.T, browsers ...*roomProofBrowser) {
	t.Helper()
	for _, browser := range browsers {
		select {
		case <-browser.ended:
			t.Fatal("an uncommitted or repeated issue transition closed a correctly admitted browser")
		default:
		}
	}
}

const roomProofPremortem = `## Verdict

The room must close after retirement.

## Risk 0, a room stays writable

- **Early warning:** The room stays open.
- **Prevention:** Publish retirement after commit.

## What a world-class implementation looks like

Each resident room closes.

## The smallest first slice that proves the model

Retire one document with a browser on each build.
`

func roomProofRefuseCommit(t *testing.T, builds *twoBuilds, writer *dispatchProcess, table, condition, method, path, body string) {
	t.Helper()
	event := "insert"
	if table == "issues" {
		event = "update"
	}
	if _, err := builds.database.Pool.Exec(testwait.Context(t), fmt.Sprintf(`
		create function room_proof_refuse_commit() returns trigger language plpgsql as $$
		begin raise exception 'the proof refuses this commit'; end $$;
		create constraint trigger room_proof_refuse_commit after %s on %s
		deferrable initially deferred for each row when (%s)
		execute function room_proof_refuse_commit()`, event, table, condition)); err != nil {
		t.Fatalf("arm the commit refusal: %v", err)
	}
	defer func() {
		if _, err := builds.database.Pool.Exec(testwait.Context(t), fmt.Sprintf(
			"drop trigger room_proof_refuse_commit on %s; drop function room_proof_refuse_commit()", table)); err != nil {
			t.Errorf("remove the commit refusal: %v", err)
		}
	}()
	answer := writer.send(t, method, path, body, asUser(dispatchTestLogin))
	if answer.status < http.StatusBadRequest {
		t.Fatalf("the write that must roll back returned %s", answer)
	}
}

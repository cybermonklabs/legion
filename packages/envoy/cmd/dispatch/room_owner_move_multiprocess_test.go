//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnOwnerMoveLosesNoAcknowledgedEdit(t *testing.T) {
	t.Parallel()
	for _, move := range []string{"sigterm", "bus-cut"} {
		t.Run(move, func(t *testing.T) {
			t.Parallel()
			dispatchSlots.reserve(t, 3)
			pair := startPair(t, nil)
			project := uniqueProjectKey(t, "MOVE")
			pair.a.createProject(t, project, "An owner moves under edits")
			_, id := pair.a.createIssueIn(t, project, "Each acknowledged edit survives the owner", "Owner move.")
			a := currentRoomProofBrowser(t, pair.a, id, "alice")
			a.append(t, "move-seed-ax")
			a.append(t, "move-seed-bx")
			c := pair.startProcess(t, nil)
			c.waitHealthy(t)
			pause := "/api/v1/artifacts/" + id + "/_test/compaction-pauses/after-fold"
			pair.a.call(t, http.MethodPut, pause, "", http.StatusNoContent)
			compacted := make(chan httpAnswer, 1)
			hold := 20000
			if move == "sigterm" {
				hold = 8000
			}
			go func() {
				answer, _ := pair.a.trySend(http.MethodPost, "/api/v1/artifacts/"+id+"/_test/compactions", fmt.Sprintf(`{"hold_ms":%d}`, hold), asUser(dispatchTestLogin))
				compacted <- answer
			}()
			var parked struct {
				Parked bool `json:"parked"`
			}
			body := pair.a.call(t, http.MethodGet, pause+"?wait=5s", "", http.StatusOK)
			if err := json.Unmarshal(body, &parked); err != nil || !parked.Parked {
				t.Fatalf("A's compaction did not park after folding: %v: %s", err, body)
			}
			owner, fence := roomProofOwner(t, pair, id)
			if owner == "" || fence == 0 {
				t.Fatalf("A's parked compaction owns no document: owner=%s fence=%d", owner, fence)
			}
			other := currentRoomProofBrowser(t, c, id, "bob")
			markers := make([]string, 0, 150)
			statuses := make([]int, 50)
			otherStatuses := make([]int, 25)
			for index := range 50 {
				marker := fmt.Sprintf("move-browser-a-%03dx", index)
				statuses[index] = a.sendAppend(t, marker)
				markers = append(markers, marker)
				if index < 25 {
					marker = fmt.Sprintf("move-browser-c-%03dx", index)
					otherStatuses[index] = other.sendAppend(t, marker)
					markers = append(markers, marker)
				}
			}
			for index, status := range statuses {
				a.acknowledge(t, fmt.Sprintf("move-browser-a-%03dx", index), status)
			}
			for index, status := range otherStatuses {
				other.acknowledge(t, fmt.Sprintf("move-browser-c-%03dx", index), status)
				marker := fmt.Sprintf("move-agent-%03dx", index)
				requireAgentWrite(t, pair.b, id, marker)
				markers = append(markers, marker)
			}
			select {
			case answer := <-compacted:
				t.Fatalf("A's compaction ended before the owner move: %s", answer)
			default:
			}
			moved := time.Now()
			if move == "sigterm" {
				pair.a.Terminate(t)
			} else {
				pair.proxy(pair.a).Cut()
				t.Cleanup(pair.proxy(pair.a).Restore)
			}
			for index := 25; index < 50; index++ {
				marker := fmt.Sprintf("move-browser-c-%03dx", index)
				other.append(t, marker)
				markers = append(markers, marker)
				marker = fmt.Sprintf("move-agent-%03dx", index)
				requireAgentWrite(t, pair.b, id, marker)
				markers = append(markers, marker)
			}
			if move == "sigterm" {
				pair.a.WaitExit(t, "SIGTERM during the owner's compaction")
			}
			c.call(t, http.MethodPost, "/api/v1/artifacts/"+id+"/_test/compactions", `{}`, http.StatusOK)
			newOwner, newFence := roomProofOwner(t, pair, id)
			if newOwner == "" || newOwner == owner || newFence <= fence {
				t.Fatalf("C did not take the document: owner %s/%d became %s/%d", owner, fence, newOwner, newFence)
			}
			roomProofCountMarkers(t, markers, storedText(t, pair, id), "before any browser reconnects")
			if move == "sigterm" {
				a = currentRoomProofBrowser(t, c, id, "alice")
			} else {
				pair.a.call(t, http.MethodDelete, pause, "", http.StatusOK)
				answer := testwait.Receive(t, "the former owner's compaction to be refused by its fence", compacted)
				var result struct {
					Outcome string `json:"outcome"`
				}
				if answer.status != http.StatusOK || json.Unmarshal(answer.body, &result) != nil || result.Outcome != "dropped" {
					t.Fatalf("the former owner's compaction returned %s, want a dropped write", answer)
				}
				pair.proxy(pair.a).Restore()
			}
			for _, marker := range markers {
				a.contains(t, marker)
				other.contains(t, marker)
			}
			testwait.Until(t, "the browsers to end with equal state vectors", func() (string, bool) {
				return fmt.Sprintf("A=%v C=%v", a.doc.StateVector(), other.doc.StateVector()), reflect.DeepEqual(a.doc.StateVector(), other.doc.StateVector())
			})
			processes := []*dispatchProcess{c}
			if move == "bus-cut" {
				processes = append(processes, pair.a)
			}
			requireProcessRoomsEqual(t, id, processes...)
			roomProofCountMarkers(t, markers, storedText(t, pair, id), "after the owner move")
			if owner, _ := roomProofOwner(t, pair, id); owner != newOwner {
				t.Fatalf("the former owner took the document back: owner=%s, want C=%s", owner, newOwner)
			}
			t.Logf("owner move: method=%s elapsed=%s browser-A=50 browser-C=50 agent=50 acknowledged=%d missing=0 duplicate=0 final-state-vectors=equal", move, time.Since(moved), len(markers))
		})
	}
}

func roomProofOwner(t *testing.T, pair *dispatchPair, artifactID string) (string, int64) {
	t.Helper()
	var owner string
	var fence int64
	if err := pair.database.Pool.QueryRow(testwait.Context(t), `select coalesce(owner::text, ''), owner_fence from doc_room_state where artifact_id = $1`, artifactID).Scan(&owner, &fence); err != nil {
		t.Fatalf("read the document's owner and fence: %v", err)
	}
	return owner, fence
}

func roomProofCountMarkers(t *testing.T, markers []string, stored, when string) {
	t.Helper()
	missing, duplicate := 0, 0
	for _, marker := range markers {
		switch n := strings.Count(stored, marker); {
		case n == 0:
			missing++
			t.Errorf("%s: acknowledged edit %s is missing", when, marker)
		case n > 1:
			duplicate++
			t.Errorf("%s: acknowledged edit %s is stored %d times", when, marker, n)
		}
	}
	t.Logf("%s: acknowledged=%d missing=%d duplicate=%d", when, len(markers), missing, duplicate)
	if missing != 0 || duplicate != 0 {
		t.FailNow()
	}
}

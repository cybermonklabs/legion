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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
			roomProofForceCompaction(t, pair.a, id)
			owner, fence := roomProofOwner(t, pair, id)
			c := pair.startProcess(t, nil)
			c.waitHealthy(t)
			other := currentRoomProofBrowser(t, c, id, "bob")
			markers := make([]string, 0, 150)
			statuses := make([]int, 49)
			otherStatuses := make([]int, 24)
			for index := range 49 {
				marker := fmt.Sprintf("move-browser-a-%03dx", index)
				statuses[index] = a.sendAppend(t, marker)
				markers = append(markers, marker)
				if index < 24 {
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
				requireAgentWrite(t, c, id, marker)
				markers = append(markers, marker)
			}
			pause := "/api/v1/artifacts/" + id + "/_test/compaction-pauses/after-fold"
			pair.a.call(t, http.MethodPut, pause, "", http.StatusNoContent)
			c.call(t, http.MethodPut, pause, "", http.StatusNoContent)
			hold := 0
			if move == "sigterm" {
				hold = 8000
			}
			compacted := roomProofStartCompaction(t, pair.a, id, hold, false)
			roomProofAwaitCompaction(t, pair.a, pause)
			if nowOwner, nowFence := roomProofOwner(t, pair, id); owner == "" || nowOwner != owner || nowFence != fence {
				t.Fatalf("A's parked compaction changed ownership: before=%s/%d after=%s/%d", owner, fence, nowOwner, nowFence)
			}
			rowsBefore, firstBefore := roomProofStoredRows(t, pair, id)
			if rowsBefore < 2 {
				t.Fatalf("A folded only %d stored rows, want at least two", rowsBefore)
			}
			marker := "move-browser-a-049x"
			a.append(t, marker)
			markers = append(markers, marker)
			marker = "move-browser-c-024x"
			other.append(t, marker)
			markers = append(markers, marker)
			marker = "move-agent-024x"
			requireAgentWrite(t, c, id, marker)
			markers = append(markers, marker)
			roomProofRequireCompactionPending(t, pair.a, compacted)
			moved := time.Now()
			if move == "sigterm" {
				pair.a.Terminate(t)
			} else {
				pair.proxy(pair.a).Cut()
				t.Cleanup(pair.proxy(pair.a).Restore)
			}
			taken := roomProofStartCompaction(t, c, id, 0, true)
			roomProofAwaitCompaction(t, c, pause)
			newOwner, newFence := roomProofOwner(t, pair, id)
			if newOwner == "" || newOwner == owner || newFence <= fence {
				t.Fatalf("C did not take the document: owner %s/%d became %s/%d", owner, fence, newOwner, newFence)
			}
			roomProofRequireCompactionPending(t, pair.a, compacted)
			roomProofRequireCompactionPending(t, c, taken)
			t.Logf("ownership moved with both compactions paused: method=%s elapsed=%s fence=%d->%d", move, time.Since(moved), fence, newFence)
			if move == "bus-cut" {
				pair.a.call(t, http.MethodDelete, pause, "", http.StatusOK)
			}
			roomProofCompactionOutcome(t, compacted, "dropped")
			rowsAfter, firstAfter := roomProofStoredRows(t, pair, id)
			if firstAfter != firstBefore || rowsAfter < rowsBefore {
				t.Fatalf("stored rows changed before C's compaction resumed: count=%d->%d first=%d->%d", rowsBefore, rowsAfter, firstBefore, firstAfter)
			}
			roomProofRequireCompactionPending(t, c, taken)
			c.call(t, http.MethodDelete, pause, "", http.StatusOK)
			roomProofCompactionOutcome(t, taken, "compacted")
			for index := 25; index < 50; index++ {
				marker := fmt.Sprintf("move-browser-c-%03dx", index)
				other.append(t, marker)
				markers = append(markers, marker)
				marker = fmt.Sprintf("move-agent-%03dx", index)
				requireAgentWrite(t, c, id, marker)
				markers = append(markers, marker)
			}
			roomProofCountMarkers(t, markers, storedText(t, pair, id), "after ownership moved and before any browser reconnects")
			if move == "sigterm" {
				pair.a.WaitExit(t, "SIGTERM after C took ownership while A's compaction was paused")
				a = currentRoomProofBrowser(t, c, id, "alice")
			} else {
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

func TestAShutDownOwnerGivesUpItsDocumentWithoutASuccessor(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "STOP")
	pair.a.createProject(t, project, "An owner releases on shutdown")
	_, id := pair.a.createIssueIn(t, project, "Shutdown clears the owner before a successor takes it", "Owner shutdown.")
	editor := currentRoomProofBrowser(t, pair.a, id, "alice")
	editor.append(t, "shutdown-owner-ax")
	editor.append(t, "shutdown-owner-bx")
	roomProofForceCompaction(t, pair.a, id)
	owner, fence := roomProofOwner(t, pair, id)
	if want := roleProcessID(t, pair.a); owner != want || fence < 1 {
		t.Fatalf("compaction left ownership %s/%d, want A (%s) with a positive fence", owner, fence, want)
	}
	pair.a.Terminate(t)
	pair.a.WaitExit(t, "SIGTERM without another process taking the document")
	if after, nextFence := roomProofOwner(t, pair, id); after != "" || nextFence != fence {
		t.Fatalf("shutdown left ownership %s/%d, want no owner at fence %d", after, nextFence, fence)
	}
	roomProofCountMarkers(t, []string{"shutdown-owner-ax", "shutdown-owner-bx"}, storedText(t, pair, id), "after the owner shut down")
}

type roomProofCompactionAnswer struct {
	answer httpAnswer
	err    error
}

func roomProofForceCompaction(t *testing.T, process *dispatchProcess, artifactID string) {
	t.Helper()
	roomProofCompactionOutcome(t, roomProofStartCompaction(t, process, artifactID, 0, false), "compacted")
}

func roomProofStartCompaction(t *testing.T, process *dispatchProcess, artifactID string, holdMS int, retryElsewhere bool) <-chan roomProofCompactionAnswer {
	t.Helper()
	ctx := testwait.Context(t)
	finished := make(chan roomProofCompactionAnswer, 1)
	go func() {
		for {
			answer, err := process.trySendWithin(ctx, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/compactions", fmt.Sprintf(`{"hold_ms":%d}`, holdMS), asUser(dispatchTestLogin))
			var result docs.ForcedCompaction
			if retryElsewhere && err == nil && answer.status == http.StatusOK && json.Unmarshal(answer.body, &result) == nil && result.Outcome == "elsewhere" {
				continue
			}
			finished <- roomProofCompactionAnswer{answer: answer, err: err}
			return
		}
	}()
	return finished
}

func roomProofAwaitCompaction(t *testing.T, process *dispatchProcess, pause string) {
	t.Helper()
	body := process.call(t, http.MethodGet, pause+"?wait=5s", "", http.StatusOK)
	var state struct {
		Parked bool `json:"parked"`
	}
	if err := json.Unmarshal(body, &state); err != nil || !state.Parked {
		t.Fatalf("the compaction did not park after folding: %v: %s", err, body)
	}
}

func roomProofRequireCompactionPending(t *testing.T, process *dispatchProcess, finished <-chan roomProofCompactionAnswer) {
	t.Helper()
	select {
	case result := <-finished:
		t.Fatalf("the compaction ended before the paused ownership check: answer=%s error=%v", result.answer, result.err)
	case <-process.Exited:
		t.Fatal("the process exited before the paused ownership check")
	default:
	}
}

func roomProofCompactionOutcome(t *testing.T, finished <-chan roomProofCompactionAnswer, want string) {
	t.Helper()
	result := testwait.Receive(t, "the compaction's "+want+" outcome", finished)
	var compacted docs.ForcedCompaction
	if result.err != nil || result.answer.status != http.StatusOK || json.Unmarshal(result.answer.body, &compacted) != nil || compacted.Outcome != want {
		t.Fatalf("the compaction returned answer=%s error=%v, want %s", result.answer, result.err, want)
	}
}

func roomProofStoredRows(t *testing.T, pair *dispatchPair, artifactID string) (int64, int64) {
	t.Helper()
	var count, first int64
	if err := pair.database.Pool.QueryRow(testwait.Context(t), `select count(*), coalesce(min(version), 0) from doc_updates where artifact_id = $1`, artifactID).Scan(&count, &first); err != nil {
		t.Fatalf("read the stored rows before compaction: %v", err)
	}
	return count, first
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

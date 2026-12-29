//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
			roomProofForceCompaction(t, pair.a, id)
			owner, fence := roomProofOwner(t, pair, id)
			c := pair.startProcess(t, nil)
			c.waitHealthy(t)
			other := currentRoomProofBrowser(t, c, id, "bob")
			traffic := roomProofMoveTraffic{browsers: [2]*roomProofBrowser{a, other}, process: c, artifactID: id,
				ctx: testwait.Context(t), phases: make(map[string]*roomProofMoveCounts),
				markers: []string{"move-seed-ax", "move-seed-bx", "move-seed-cx"}, acknowledged: [3]int{3, 0, 0}}
			a.append(t, "move-seed-cx")
			pause := "/api/v1/artifacts/" + id + "/_test/compaction-pauses/after-fold"
			pair.a.call(t, http.MethodPut, pause, "", http.StatusNoContent)
			c.call(t, http.MethodPut, pause, "", http.StatusNoContent)
			compacted := roomProofStartCompaction(t, pair.a, id, 0, false)
			roomProofAwaitCompaction(t, pair.a, pause)
			if nowOwner, nowFence := roomProofOwner(t, pair, id); owner == "" || nowOwner != owner || nowFence != fence {
				t.Fatalf("A's parked compaction changed ownership: before=%s/%d after=%s/%d", owner, fence, nowOwner, nowFence)
			}
			rowsBefore, firstBefore := roomProofStoredRows(t, pair, id)
			if rowsBefore < 2 {
				t.Fatalf("A folded only %d stored rows, want at least two", rowsBefore)
			}
			for range 50 {
				traffic.finish(t, traffic.start(t, "before-move", false, 1), false)
			}
			before := *traffic.phases["before-move"]
			if before.acknowledged != [3]int{50, 50, 50} {
				t.Fatalf("edits acknowledged while A's compaction was parked: %+v, want 50 from each sender", before)
			}
			roomProofRequireCompactionPending(t, pair.a, compacted)
			if move == "sigterm" {
				pair.a.call(t, http.MethodDelete, pause, "", http.StatusOK)
				roomProofCompactionOutcome(t, compacted, "compacted")
				if nowOwner, nowFence := roomProofOwner(t, pair, id); nowOwner != owner || nowFence != fence {
					t.Fatalf("A's completed compaction changed ownership: before=%s/%d after=%s/%d", owner, fence, nowOwner, nowFence)
				}
				pair.a.call(t, http.MethodPut, pause, "", http.StatusNoContent)
				hold := int((httpDrainBeforeDocuments - time.Second) / time.Millisecond)
				compacted = roomProofStartCompaction(t, pair.a, id, hold, false)
				roomProofAwaitCompaction(t, pair.a, pause)
				rowsBefore, firstBefore = roomProofStoredRows(t, pair, id)
				if rowsBefore < 2 {
					t.Fatalf("A's second compaction folded only %d stored rows, want at least two", rowsBefore)
				}
			}
			closingA := move == "sigterm"
			crossing := traffic.start(t, "at-trigger", false, 1)
			moved := time.Now()
			if move == "sigterm" {
				pair.a.Terminate(t)
			} else {
				pair.proxy(pair.a).Cut()
				t.Cleanup(pair.proxy(pair.a).Restore)
			}
			traffic.finish(t, crossing, closingA)
			traffic.finish(t, traffic.start(t, "during-move", closingA, 1), closingA)
			if during := traffic.phases["during-move"]; during.acknowledged != [3]int{1, 1, 1} {
				t.Fatalf("edits acknowledged after the trigger and before C's forced compaction: %+v, want one from each sender", during)
			}
			taken := roomProofStartCompaction(t, c, id, 0, true)
			parked := roomProofCompactionParked(t, c, pause)
			for moving := true; moving; {
				traffic.finish(t, traffic.start(t, "during-move", closingA, 1), closingA)
				select {
				case err := <-parked:
					if err != nil {
						t.Fatal(err)
					}
					moving = false
				case result := <-taken:
					var compacted docs.ForcedCompaction
					if result.err != nil || result.answer.status != http.StatusOK || json.Unmarshal(result.answer.body, &compacted) != nil || compacted.Outcome != "dropped" {
						t.Fatalf("C's compaction ended before parking: answer=%s error=%v", result.answer, result.err)
					}
					taken = roomProofStartCompaction(t, c, id, 0, true)
				default:
				}
			}
			newOwner, newFence := roomProofOwner(t, pair, id)
			if newOwner == "" || newOwner == owner || newFence <= fence {
				t.Fatalf("C did not take the document: owner %s/%d became %s/%d", owner, fence, newOwner, newFence)
			}
			roomProofRequireCompactionPending(t, pair.a, compacted)
			roomProofRequireCompactionPending(t, c, taken)
			t.Logf("ownership moved with both compactions paused: method=%s elapsed=%s fence=%d->%d", move, time.Since(moved), fence, newFence)
			for range 25 {
				traffic.finish(t, traffic.start(t, "after-takeover", closingA, 1), closingA)
			}
			after := *traffic.phases["after-takeover"]
			if after.acknowledged[1] < 25 || after.acknowledged[2] < 25 || !closingA && after.acknowledged[0] < 25 {
				t.Fatalf("edits acknowledged after C took ownership: %+v, want at least 25 from each live sender", after)
			}
			if !closingA {
				select {
				case <-pair.a.Exited:
					t.Fatal("the bus cut stopped A before its post-takeover edits")
				default:
				}
			}
			roomProofRequireCompactionPending(t, c, taken)
			if move == "bus-cut" {
				roomProofRequireCompactionPending(t, pair.a, compacted)
				pair.a.call(t, http.MethodDelete, pause, "", http.StatusOK)
			}
			if closingA {
				for !traffic.aClosed {
					traffic.finish(t, traffic.start(t, "after-takeover", true, 1), true)
				}
			}
			roomProofCompactionOutcome(t, compacted, "dropped")
			rowsAfter, firstAfter := roomProofStoredRows(t, pair, id)
			if firstAfter != firstBefore || rowsAfter < rowsBefore {
				t.Fatalf("stored rows changed before C's compaction resumed: count=%d->%d first=%d->%d", rowsBefore, rowsAfter, firstBefore, firstAfter)
			}
			if move == "bus-cut" {
				caughtUp := time.Now()
				expired := time.NewTimer(15 * time.Second)
				defer expired.Stop()
				for waiting := true; waiting; {
					a.mu.Lock()
					text, readErr, changed := renderDocument(a.doc), a.readErr, a.changed
					a.mu.Unlock()
					missing := ""
					for _, marker := range traffic.markers {
						if !strings.Contains(text, marker) {
							missing = marker
							break
						}
					}
					if readErr != nil {
						t.Fatalf("A's browser closed before C's forced compaction while waiting for %s: %v; A output: %s", missing, readErr, pair.a.Output)
					}
					if missing == "" {
						break
					}
					select {
					case <-changed:
					case <-expired.C:
						t.Fatalf("A's browser did not catch up within 15s before C's forced compaction, missing %s; A output: %s", missing, pair.a.Output)
					}
				}
				t.Logf("A's original browser caught up before C's forced compaction in %s", time.Since(caughtUp))
			}
			roomProofRequireCompactionPending(t, c, taken)
			c.call(t, http.MethodDelete, pause, "", http.StatusOK)
			roomProofCompactionOutcome(t, taken, "compacted")
			for range 25 {
				traffic.finish(t, traffic.start(t, "after-compaction", closingA, 1), closingA)
			}
			traffic.requireCounts(t, closingA)
			markers := traffic.markers
			roomProofCountMarkers(t, markers, storedText(t, pair, id), "after ownership moved and before any browser reconnects")
			if move == "sigterm" {
				pair.a.WaitExit(t, "SIGTERM after C took ownership while A's compaction was paused")
				a = currentRoomProofBrowser(t, c, id, "alice")
			} else {
				pair.proxy(pair.a).Restore()
			}
			for _, browser := range []*roomProofBrowser{a, other} {
				browser.await(t, "the browser to receive every acknowledged owner-move edit", func() bool {
					text := renderDocument(browser.doc)
					for _, marker := range markers {
						if !strings.Contains(text, marker) {
							return false
						}
					}
					return true
				})
				roomProofCountMarkers(t, markers, renderDocument(browser.doc), "in the converged browser")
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
			t.Logf("owner move: method=%s elapsed=%s acknowledged=%v total=%d missing=0 duplicate=0 final-state-vectors=equal", move, time.Since(moved), traffic.acknowledged, len(markers))
		})
	}
}

type roomProofMoveCounts struct {
	sent, acknowledged [3]int
}

type roomProofMoveEdit struct {
	sender int
	marker string
	status int
}

type roomProofMoveRound struct {
	phase  string
	edits  []roomProofMoveEdit
	agent  <-chan roomProofCompactionAnswer
	marker string
}

type roomProofMoveTraffic struct {
	ctx          context.Context
	browsers     [2]*roomProofBrowser
	process      *dispatchProcess
	artifactID   string
	phases       map[string]*roomProofMoveCounts
	acknowledged [3]int
	markers      []string
	aClosed      bool
}

func (traffic *roomProofMoveTraffic) start(t *testing.T, phase string, closingA bool, browserEdits int) roomProofMoveRound {
	t.Helper()
	counts := traffic.phases[phase]
	if counts == nil {
		counts = &roomProofMoveCounts{}
		traffic.phases[phase] = counts
	}
	marker := func(sender int, name string) string {
		counts.sent[sender]++
		return fmt.Sprintf("move-%s-%s-%04dx", name, phase, counts.sent[sender])
	}
	round := roomProofMoveRound{phase: phase, marker: marker(2, "agent")}
	agentMarker := round.marker
	finished := make(chan roomProofCompactionAnswer, 1)
	round.agent = finished
	go func() {
		answer, err := traffic.process.trySendWithin(traffic.ctx, http.MethodPost, editPath(traffic.artifactID), agentEdit(agentMarker), asAgent())
		finished <- roomProofCompactionAnswer{answer: answer, err: err}
	}()
	for range browserEdits {
		for sender, browser := range traffic.browsers {
			select {
			case <-browser.ended:
				if sender == 0 && closingA {
					traffic.aClosed = true
					continue
				}
				t.Fatalf("browser %d ended before the %s edits", sender, phase)
			default:
			}
			name := "browser-a"
			if sender == 1 {
				name = "browser-c"
			}
			edit := roomProofMoveEdit{sender: sender, marker: marker(sender, name)}
			status, err := browser.send(roomMessageSync, browser.typeMarker(t, edit.marker))
			if err != nil && !(sender == 0 && closingA) {
				t.Fatalf("send %s: %v", edit.marker, err)
			}
			edit.status = status
			round.edits = append(round.edits, edit)
		}
	}
	return round
}

func (traffic *roomProofMoveTraffic) finish(t *testing.T, round roomProofMoveRound, closingA bool) {
	t.Helper()
	counts := traffic.phases[round.phase]
	acknowledge := func(sender int, marker string) {
		counts.acknowledged[sender]++
		traffic.acknowledged[sender]++
		traffic.markers = append(traffic.markers, marker)
	}
	for _, edit := range round.edits {
		browser := traffic.browsers[edit.sender]
		state := traffic.answer(t, browser, edit)
		if state == editAcknowledged {
			acknowledge(edit.sender, edit.marker)
			continue
		}
		if edit.sender != 0 || !closingA || state != editNoAnswer && state != editNotStored {
			t.Fatalf("the original socket's edit %s is %s, want acknowledged", edit.marker, state)
		}
		if state == editNoAnswer {
			testwait.Receive(t, "A's original socket to close after SIGTERM", browser.ended)
			traffic.aClosed = true
		}
	}
	answer := testwait.Receive(t, "the agent's answer to "+round.marker, round.agent)
	if answer.err != nil || answer.answer.status/100 != 2 {
		t.Fatalf("the agent's edit %s: answer=%s error=%v, want a 2xx answer", round.marker, answer.answer, answer.err)
	}
	acknowledge(2, round.marker)
}

func (traffic *roomProofMoveTraffic) answer(t *testing.T, browser *roomProofBrowser, edit roomProofMoveEdit) editState {
	t.Helper()
	for {
		browser.mu.Lock()
		ended := browser.readErr != nil
		select {
		case <-browser.ended:
			ended = true
		default:
		}
		states, err := pairStatuses(browser.trace, ended)
		changed := browser.changed
		browser.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if edit.status >= len(states) {
			t.Fatalf("no status slot %d for %s among %d edits", edit.status, edit.marker, len(states))
		}
		if state := states[edit.status]; state != editPending {
			return state
		}
		select {
		case <-changed:
		case <-browser.ended:
		case <-traffic.ctx.Done():
			t.Fatalf("the original socket did not answer %s: %v", edit.marker, traffic.ctx.Err())
		}
	}
}

func (traffic *roomProofMoveTraffic) requireCounts(t *testing.T, closingA bool) {
	t.Helper()
	for _, phase := range []string{"before-move", "at-trigger", "during-move", "after-takeover", "after-compaction"} {
		counts := traffic.phases[phase]
		if counts == nil {
			t.Fatalf("the %s traffic phase did not run", phase)
		}
		t.Logf("owner-move traffic: phase=%s sent=%v acknowledged=%v", phase, counts.sent, counts.acknowledged)
		for sender, sent := range counts.sent {
			if counts.acknowledged[sender] != sent && !(sender == 0 && closingA) {
				t.Fatalf("%s sender %d: sent=%d acknowledged=%d", phase, sender, sent, counts.acknowledged[sender])
			}
		}
	}
	for sender, count := range traffic.acknowledged {
		if count < 50 {
			t.Fatalf("sender %d acknowledged %d edits on its original connection, want at least 50", sender, count)
		}
	}
	if during := traffic.phases["during-move"]; during == nil || during.acknowledged[0] == 0 || during.acknowledged[1] == 0 || during.acknowledged[2] == 0 {
		t.Fatalf("the senders did not all acknowledge edits during the move: %+v", during)
	}
	if closingA && !traffic.aClosed {
		t.Fatal("A's sender stopped before its original socket closed")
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
	if err := testwait.Receive(t, "the compaction to park after folding", roomProofCompactionParked(t, process, pause)); err != nil {
		t.Fatal(err)
	}
}

func roomProofCompactionParked(t *testing.T, process *dispatchProcess, pause string) <-chan error {
	t.Helper()
	ctx := testwait.Context(t)
	finished := make(chan error, 1)
	go func() {
		body, err := process.tryCallWithin(ctx, http.MethodGet, pause+"?wait=5s", "", http.StatusOK)
		var state struct {
			Parked bool `json:"parked"`
		}
		if err == nil && (json.Unmarshal(body, &state) != nil || !state.Parked) {
			err = fmt.Errorf("the compaction did not park after folding: %s", body)
		}
		finished <- err
	}()
	return finished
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

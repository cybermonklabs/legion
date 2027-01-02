//go:build twobuild && testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
)

func TestTwoBuildsNotifyAnIdlePreviousRoom(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	readHead := func(artifactID string) int64 {
		t.Helper()
		var head int64
		if err := builds.database.Pool.QueryRow(testwait.Context(t),
			`select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, artifactID).Scan(&head); err != nil {
			t.Fatalf("read the stored head of %s: %v", artifactID, err)
		}
		return head
	}
	currentOptions := builds.options(map[string]string{
		"DISPATCH_MIGRATE_STEP":                  "on",
		"DISPATCH_TEST_ROOM_REREAD":              "off",
		"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": time.Hour.String(),
	})
	currentOptions.SettleDelay, currentOptions.WebDist = time.Hour, lanePage(t)
	builds.b = builds.executable.start(t, builds.databaseURL(t), currentOptions)
	current := builds.current()
	waitTwoBuildReady(t, current)
	setProcessRoomFaults(t, current, processRoomFaults{RereadOff: true})
	project := uniqueProjectKey(t, "IDLE")
	current.createProject(t, project, "An idle previous room receives a committed edit")
	_, artifactID := createDocument(t, current, project, "Only the cutover writes", "Idle room.\n")
	seedHead := readHead(artifactID)
	if seedHead <= 0 {
		t.Fatalf("the idle room has no stored seed head: %d", seedHead)
	}

	previousOptions := builds.options(map[string]string{
		"DISPATCH_TEST_ROOM_REREAD":              "off",
		"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": time.Hour.String(),
	})
	previousOptions.SettleDelay, previousOptions.WebDist = time.Hour, builds.build.path("web")
	builds.a = builds.build.executable().start(t, builds.databaseURL(t), previousOptions)
	previous := builds.previous()
	waitTwoBuildHealthy(t, previous)
	setProcessRoomFaults(t, previous, processRoomFaults{RereadOff: true})
	rooms := connectRoomBus(t, builds.nats, "idle-room-readiness", auth.SingleSigningKey(multiprocessSigningKey))
	asker := roombus.New(roombus.Over(rooms), "idle-room-readiness", roombus.Options{})
	roles := logLine("dispatch: roles")
	for _, process := range []*dispatchProcess{previous, current} {
		process.awaitLoggedLine(t, roles)
		id, _ := process.linesMatching(roles)[0].Field("process")
		if id == "" {
			t.Fatalf("the %s's roles log has no room process id", builds.buildName(process))
		}
		testwait.Eventually(t, "the "+builds.buildName(process)+" to answer on the room bus", func() bool {
			return asker.Probe(t.Context(), id) == nil
		})
	}
	sides := builds.documentSides(t)
	page := roomProofSharedPage(sides[0].manifest, sides[1].manifest)
	browser := openRoomProofBrowser(t, previous, artifactID, dispatchTestLogin,
		"?"+page.query.Encode(), page.token, "read-write")
	requireProcessRoomsEqual(t, artifactID, previous)
	browser.contains(t, "Idle room.")
	if head := readHead(artifactID); head != seedHead {
		t.Fatalf("opening the idle previous room wrote document rows: head=%d want %d", head, seedHead)
	}
	sentUpdates := func() int {
		browser.mu.Lock()
		defer browser.mu.Unlock()
		count := 0
		for _, frame := range browser.trace {
			if frame.sent && frame.frame.kind == roomMessageSync && frame.frame.syncKind == ygsync.MsgUpdate {
				count++
			}
		}
		return count
	}
	if sent := sentUpdates(); sent != 0 {
		t.Fatalf("the previous browser sent %d document updates before the marked edit", sent)
	}
	before := processRoomCounters(t, previous, artifactID)

	const marker = "cutover-to-idle-previous-room"
	roomProofHTTPAppend(t, current, artifactID, marker)
	committed := time.Now()
	const within = 15 * time.Second
	timer := time.NewTimer(time.Until(committed.Add(within)))
	defer timer.Stop()
	for {
		browser.mu.Lock()
		text, ended, changed := renderDocument(browser.doc), browser.readErr, browser.changed
		browser.mu.Unlock()
		if ended != nil {
			t.Fatalf("the idle previous browser ended before receiving the cutover's edit: %v", ended)
		}
		if strings.Count(text, marker) == 1 {
			break
		}
		select {
		case <-changed:
		case <-timer.C:
			stored := storedDocumentText(t, builds, artifactID)
			t.Fatalf("the idle previous browser did not receive %q within %s of the cutover's committed HTTP edit; browser=%q stored=%q stored marker count=%d",
				marker, within, text, stored, strings.Count(stored, marker))
		}
	}
	elapsed := time.Since(committed)
	if elapsed > within {
		t.Fatalf("the idle previous browser received the committed edit after %s, want at most %s", elapsed, within)
	}
	after := processRoomCounters(t, previous, artifactID)
	if after.SweptHead != before.SweptHead {
		t.Fatalf("the previous room caught up through a stored-state reread during bus receipt: before=%d after=%d",
			before.SweptHead, after.SweptHead)
	}
	if head := readHead(artifactID); head <= seedHead {
		t.Fatalf("the cutover's committed edit did not advance the stored head: seed=%d stored=%d", seedHead, head)
	}
	if stored := storedDocumentText(t, builds, artifactID); strings.Count(stored, marker) != 1 {
		t.Fatalf("the cutover's marked edit is not stored exactly once: %q", stored)
	}
	if sent := sentUpdates(); sent != 0 {
		t.Fatalf("the previous browser sent %d document updates while it was meant to stay idle", sent)
	}
	roomProofRequireOpen(t, browser)
	t.Logf("idle previous browser received the cutover's committed HTTP edit over the room bus in %s (limit %s): previous=%s current=%s swept head=%d; both builds' relay and signal paths on, reread off, settlement delayed one hour, cutover sends no PG committed-state wakes, previous browser sent no update",
		elapsed, within, builds.build.commit, builds.executable.stamp, after.SweptHead)
}

type roomsInStep struct {
	builds                      *twoBuilds
	sides                       []documentSide
	page                        pageParameters
	project, issue, artifactID  string
	browserMarkers, httpMarkers []string
}

func newRoomsInStep(t *testing.T) *roomsInStep {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	builds.startPrevious(t, map[string]string{"DISPATCH_TEST_ROOM_REREAD": "off"})
	current := builds.startCurrent(t, map[string]string{"DISPATCH_TEST_ROOM_REREAD": "off"})
	project := uniqueProjectKey(t, "BRDG")
	current.createProject(t, project, "Two builds share rooms")
	issue, artifactID := createDocument(t, current, project, "Both builds keep each edit", "Room bridge.\n")
	sides := builds.documentSides(t)
	return &roomsInStep{
		builds: builds, sides: sides, page: roomProofSharedPage(sides[0].manifest, sides[1].manifest),
		project: project, issue: issue, artifactID: artifactID,
	}
}

func (r *roomsInStep) open(t *testing.T, side int, id, scope string) *roomProofBrowser {
	t.Helper()
	return openRoomProofBrowser(t, r.sides[side].process, id, dispatchTestLogin, "?"+r.page.query.Encode(), r.page.token, scope)
}

func (r *roomsInStep) issueChangeHandled(t *testing.T, count func(docs.RoomCounters) int64) (await func(what string)) {
	t.Helper()
	processes := []*dispatchProcess{r.builds.previous(), r.builds.current()}
	before := make([]int64, len(processes))
	for index, process := range processes {
		before[index] = count(processRoomCounters(t, process, r.artifactID))
	}
	return func(what string) {
		t.Helper()
		for index, process := range processes {
			testwait.Until(t, "the "+r.builds.buildName(process)+" to have closed its room for the "+what, func() (string, bool) {
				handled := count(processRoomCounters(t, process, r.artifactID))
				return fmt.Sprintf("handled=%d before=%d", handled, before[index]), handled > before[index]
			})
		}
	}
}

func (r *roomsInStep) requireEachStoredOnce(t *testing.T, when string) {
	t.Helper()
	stored := storedDocumentText(t, r.builds, r.artifactID)
	missing, duplicate := 0, 0
	for _, marker := range slices.Concat(r.browserMarkers, r.httpMarkers) {
		switch n := strings.Count(stored, marker); {
		case n == 0:
			missing++
		case n > 1:
			duplicate++
		}
	}
	var repeated int
	if err := r.builds.database.Pool.QueryRow(testwait.Context(t), `select count(*) from (
			select 1 from doc_updates where artifact_id = $1 group by update having count(*) > 1
		) repeated`, r.artifactID).Scan(&repeated); err != nil {
		t.Fatalf("read the stored updates %s: %v", when, err)
	}
	t.Logf("two-build acknowledged edits %s: previous=%s current=%s browsers=%d http=%d missing=%d duplicate=%d updates in more than one row=%d", when,
		r.builds.build.commit, r.builds.executable.stamp, len(r.browserMarkers), len(r.httpMarkers), missing, duplicate, repeated)
	if missing != 0 || duplicate != 0 || repeated != 0 {
		t.Fatalf("two-build acknowledged edits %s: missing=%d duplicate=%d updates in more than one row=%d, want zero", when, missing, duplicate, repeated)
	}
}

func (r *roomsInStep) exchange(t *testing.T, browsers []*roomProofBrowser, name string) {
	t.Helper()
	for side, browser := range browsers {
		marker := fmt.Sprintf("%s-%d", name, side)
		browser.append(t, marker)
		browsers[1-side].contains(t, marker)
		r.browserMarkers = append(r.browserMarkers, marker)
	}
}

func (r *roomsInStep) requireEndInStep(t *testing.T, older, newer *roomProofBrowser) {
	t.Helper()
	r.exchange(t, []*roomProofBrowser{older, newer}, "bridge-after-last-reopen")
	r.requireEachStoredOnce(t, "after the last close and reopen")
	requireProcessRoomsEqual(t, r.artifactID, r.builds.previous(), r.builds.current())
	ended := testwait.Until(t, "both builds' browsers to end with the stored document's text and state vector", func() (string, bool) {
		stored := decodedRoomState(t, processRoomState(t, r.builds.current(), r.artifactID).Stored)
		storedVector, storedText := stored.StateVector(), renderDocument(stored)
		atPrevious, atCurrent := older.doc.StateVector(), newer.doc.StateVector()
		previousText, currentText := renderDocument(older.doc), renderDocument(newer.doc)
		return fmt.Sprintf("stored=%v previous build's browser=%v current build's browser=%v previous text agrees=%t current text agrees=%t",
				storedVector, atPrevious, atCurrent, previousText == storedText, currentText == storedText),
			reflect.DeepEqual(storedVector, atPrevious) && reflect.DeepEqual(storedVector, atCurrent) &&
				previousText == storedText && currentText == storedText
	})
	t.Logf("two-build state after the last close and reopen: both rooms and both browsers equal the stored document's text and state vector, %s", ended)
}

func TestTwoBuildsKeepTheRoomsInStep(t *testing.T) {
	t.Parallel()
	rooms := newRoomsInStep(t)
	builds, previous, current := rooms.builds, rooms.builds.previous(), rooms.builds.current()
	issue, artifactID := rooms.issue, rooms.artifactID
	older, newer := rooms.open(t, 0, artifactID, "read-write"), rooms.open(t, 1, artifactID, "read-write")
	browsers := []*roomProofBrowser{older, newer}
	for index := range 50 {
		var typed [2]string
		var updates [2][]byte
		var statuses [2]int
		for side, browser := range browsers {
			typed[side] = fmt.Sprintf("bridge%d-%03dx", side, index)
			updates[side] = browser.typeMarker(t, typed[side])
		}
		for side, browser := range browsers {
			statuses[side] = browser.write(t, roomMessageSync, updates[side])
		}
		for side, browser := range browsers {
			browser.acknowledge(t, typed[side], statuses[side])
			browsers[1-side].contains(t, typed[side])
		}
		rooms.browserMarkers = append(rooms.browserMarkers, typed[:]...)
	}
	for side, process := range []*dispatchProcess{previous, current} {
		marker := fmt.Sprintf("bridge-http-%d", side)
		roomProofHTTPAppend(t, process, artifactID, marker)
		older.contains(t, marker)
		newer.contains(t, marker)
		rooms.httpMarkers = append(rooms.httpMarkers, marker)
	}
	rooms.requireEachStoredOnce(t, "before compaction")
	requireProcessRoomsEqual(t, artifactID, previous, current)
	testwait.Until(t, "both builds' browsers to reach equal state vectors before compaction", func() (string, bool) {
		atPrevious, atCurrent := older.doc.StateVector(), newer.doc.StateVector()
		return fmt.Sprintf("previous build's browser=%v current build's browser=%v", atPrevious, atCurrent),
			reflect.DeepEqual(atPrevious, atCurrent)
	})
	cursor := func(side int) map[string]any {
		return map[string]any{
			"user":   map[string]any{"name": fmt.Sprintf("build-%d", side)},
			"cursor": map[string]any{"anchor": float64(1), "head": float64(1)},
		}
	}
	fence := newCursorFence(t, builds, artifactID)
	for side, browser := range browsers {
		client, other := uint64(8100+side), browsers[1-side]
		follower := rooms.open(t, side, artifactID, "read-write")
		browser.setAwareness(t, client, 1, cursor(side))
		other.awaitAwareness(t, client, cursor(side))
		fence.pass(t, follower, other, uint64(8200+side))
		_ = follower.conn.Close()
	}
	for side := range browsers {
		if count := browsers[1-side].countAwareness(uint64(8100+side), cursor(side)); count != 1 {
			t.Fatalf("build %d's cursor and presence reached the other build's browser %d times, want once", side, count)
		}
	}
	for side, process := range []*dispatchProcess{current, previous} {
		other := []*dispatchProcess{previous, current}[side]
		if side > 0 {
			rooms.exchange(t, browsers, "bridge-between-compactions")
		}
		setProcessRoomFaults(t, other, processRoomFaults{RereadOff: true, OwnerClosed: true})
		compacted := testwait.Until(t, builds.buildName(process)+" to compact after the other build leaves its owner subject", func() (docs.ForcedCompaction, bool) {
			answer := process.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/compactions", `{}`, http.StatusOK)
			var result docs.ForcedCompaction
			if err := json.Unmarshal(answer, &result); err != nil {
				t.Fatalf("decode the %s's compaction answer: %v: %s", builds.buildName(process), err, answer)
			}
			return result, result.Outcome != "elsewhere"
		})
		if compacted.Outcome != "compacted" || compacted.Deleted == 0 {
			t.Fatalf("the %s's compaction ended %+v, want compacted with rows deleted", builds.buildName(process), compacted)
		}
		setProcessRoomFaults(t, other, processRoomFaults{RereadOff: true})
		t.Logf("%s compacted the document and deleted %d rows", builds.buildName(process), compacted.Deleted)
		requireProcessRoomsEqual(t, artifactID, previous, current)
		rooms.requireEachStoredOnce(t, "after compaction by "+builds.buildName(process))
		testwait.Until(t, "both builds' browsers to reach equal state vectors after compaction by "+builds.buildName(process), func() (string, bool) {
			atPrevious, atCurrent := older.doc.StateVector(), newer.doc.StateVector()
			return fmt.Sprintf("previous build's browser=%v current build's browser=%v", atPrevious, atCurrent),
				reflect.DeepEqual(atPrevious, atCurrent)
		})
	}

	rollbackRoomIssueChange(t, builds.dispatchPair, issue)
	for side, writer := range []*dispatchProcess{previous, current} {
		rolledBack := fmt.Sprintf("bridge-rolled-back-%d", side)
		waitForSettlementOwed(t, builds.database, artifactID, false)
		failEdit := func(failure string) {
			roomProofFailCommit(t, builds, writer, failure, "doc_updates", fmt.Sprintf("new.artifact_id = '%s'::uuid", artifactID),
				http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
				fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, rolledBack+"\n"))
		}
		failEdit(roomProofLostCommit)
		testwait.Receive(t, "the browser on the "+builds.buildName(writer)+" to end after that build's edit lost its connection at its commit", browsers[side].ended)
		if strings.Contains(renderDocument(browsers[side].doc), rolledBack) {
			t.Errorf("the browser on the %s still holds the rolled-back text %s when its room closes, and would send it back on reconnecting", builds.buildName(writer), rolledBack)
		} else {
			t.Logf("the browser on the %s does not hold the rolled-back text %s when its room closes", builds.buildName(writer), rolledBack)
		}
		roomProofRequireOpen(t, browsers[1-side])
		browsers[side] = rooms.open(t, side, artifactID, "read-write")
		older, newer = browsers[0], browsers[1]
		if writer == current {
			failEdit(roomProofRefusedCommit)
			roomProofRequireOpen(t, older, newer)
		}
		roomProofFailCommit(t, builds, writer, roomProofRefusedCommit, "issues", fmt.Sprintf("new.key = '%s'", issue),
			http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"done"}`)
		roomProofRequireOpen(t, older, newer)
		rooms.exchange(t, browsers, fmt.Sprintf("bridge-after-rollback-%d", side))
		if strings.Contains(storedDocumentText(t, builds, artifactID), rolledBack) ||
			strings.Contains(renderDocument(older.doc), rolledBack) || strings.Contains(renderDocument(newer.doc), rolledBack) {
			t.Fatalf("a rolled-back write through build %d changed a room", side)
		}
	}
	bus := connectRoomBus(t, builds.nats, "repeat", auth.SingleSigningKey(multiprocessSigningKey))
	repeat := roombus.New(roombus.Over(bus), "repeat", roombus.Options{})
	processes := []*dispatchProcess{previous, current}
	setStatus := func(side int, status, what string) {
		t.Helper()
		writer := processes[side]
		awaitHandled := rooms.issueChangeHandled(t, func(counters docs.RoomCounters) int64 { return counters.NotifiedIssueCloses })
		writer.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"`+status+`"}`, http.StatusOK)
		committed := time.Now()
		requireRoomEndedBy(t, older.ended, committed, 2*time.Second, what+" by "+builds.buildName(writer))
		requireRoomEndedBy(t, newer.ended, committed, 2*time.Second, what+" by "+builds.buildName(writer))
		awaitHandled(what + " by " + builds.buildName(writer))
	}
	for side := range processes {
		setStatus(side, "done", "close")
		older, newer = rooms.open(t, 0, artifactID, "readonly"), rooms.open(t, 1, artifactID, "readonly")
		before := processRoomState(t, current, artifactID)
		beforeCounters := [2]int64{}
		beforeCloses := [2]int64{}
		for index, process := range processes {
			counters := processRoomCounters(t, process, artifactID)
			beforeCounters[index] = counters.NotifiedIssueCloses
			beforeCloses[index] = counters.RoomCloses
		}
		repeat.PublishSignal(roombus.Signal{Change: roombus.ChangeIssue, Issue: issue})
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
		setStatus(side, "todo", "reopen")
		older, newer = rooms.open(t, 0, artifactID, "read-write"), rooms.open(t, 1, artifactID, "read-write")
		marker := fmt.Sprintf("bridge-reopened-%d", side)
		older.append(t, marker)
		newer.contains(t, marker)
		rooms.browserMarkers = append(rooms.browserMarkers, marker)
	}
	rooms.requireEndInStep(t, older, newer)
	for side, writer := range []*dispatchProcess{previous, current} {
		untouched := makeTypedDocument(t, writer, builds.buildName(writer), issue, fmt.Sprintf("Removed through build %d.md", side))
		a, b := rooms.open(t, 0, untouched.id, "read-write"), rooms.open(t, 1, untouched.id, "read-write")
		writer.call(t, http.MethodDelete, "/api/v1/artifacts/"+untouched.id, "", http.StatusNoContent)
		committed := time.Now()
		requireRoomEndedBy(t, a.ended, committed, 2*time.Second, "deletion at previous build")
		requireRoomEndedBy(t, b.ended, committed, 2*time.Second, "deletion at current build")
		id, _ := uploadVersionedDocument(t, writer, issue, fmt.Sprintf("Bridge pre-mortem %d.md", side), roomProofPremortem)
		a, b = rooms.open(t, 0, id, "read-write"), rooms.open(t, 1, id, "read-write")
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

func TestTwoBuildsRereadALostSignalAndAnIssueChangedBySQLAlone(t *testing.T) {
	t.Parallel()
	rooms := newRoomsInStep(t)
	builds, previous, current := rooms.builds, rooms.builds.previous(), rooms.builds.current()
	issue, artifactID := rooms.issue, rooms.artifactID
	older, newer := rooms.open(t, 0, artifactID, "read-write"), rooms.open(t, 1, artifactID, "read-write")
	rooms.exchange(t, []*roomProofBrowser{older, newer}, "bridge-before-loss")
	type lostSignal struct {
		writer, receiver *dispatchProcess
		id, marker       string
		source, idle     *roomProofBrowser
		before           docs.RoomCounters
		committed        time.Time
	}
	faults := processRoomFaults{DropReceived: []string{"relay", "signal"}, RereadOff: true}
	for _, process := range []*dispatchProcess{previous, current} {
		setProcessRoomFaults(t, process, faults)
	}
	var lost [2]lostSignal
	for side, writer := range []*dispatchProcess{previous, current} {
		receiver := []*dispatchProcess{current, previous}[side]
		_, id := createDocument(t, writer, rooms.project, "An idle room recovers a lost HTTP signal", "Before the lost signal.\n")
		waitForSettlementOwed(t, builds.database, id, false)
		source, idle := rooms.open(t, side, id, "read-write"), rooms.open(t, 1-side, id, "read-write")
		lost[side] = lostSignal{
			writer: writer, receiver: receiver, id: id, marker: fmt.Sprintf("bridge-lost-http-%d", side),
			source: source, idle: idle, before: processRoomCounters(t, receiver, id),
		}
	}
	for side := range lost {
		signal := &lost[side]
		roomProofHTTPAppend(t, signal.writer, signal.id, signal.marker)
		signal.committed = time.Now()
		barrier := map[string]any{"after": signal.marker}
		signal.source.setAwareness(t, uint64(8400+side), 1, barrier)
		signal.idle.awaitAwareness(t, uint64(8400+side), barrier)
		state := processRoomState(t, signal.receiver, signal.id)
		if !strings.Contains(renderDocument(decodedRoomState(t, state.Stored)), signal.marker) {
			t.Fatalf("the HTTP write through %s did not store %s", builds.buildName(signal.writer), signal.marker)
		}
		if strings.Contains(renderDocument(decodedRoomState(t, state.Live)), signal.marker) ||
			strings.Contains(renderDocument(signal.idle.doc), signal.marker) {
			t.Fatalf("%s received %s while every relay and signal was dropped and reread was off",
				builds.buildName(signal.receiver), signal.marker)
		}
		roomProofRequireOpen(t, signal.idle)
	}
	changeIssueBySQL := func(status string, closed bool) (reopenOnceBothEnd func(scope string)) {
		t.Helper()
		awaitHandled := rooms.issueChangeHandled(t, func(counters docs.RoomCounters) int64 { return counters.RecheckedIssueCloses })
		if _, err := builds.database.Pool.Exec(testwait.Context(t), `update issues set status = $2, closed_at = case when $3 then now() else null end where key = $1`, issue, status, closed); err != nil {
			t.Fatalf("change issue state by SQL alone: %v", err)
		}
		committed := time.Now()
		return func(scope string) {
			t.Helper()
			requireRoomEndedBy(t, older.ended, committed, 15*time.Second, "SQL-only issue state at the previous build")
			requireRoomEndedBy(t, newer.ended, committed, 15*time.Second, "SQL-only issue state at the current build")
			awaitHandled("SQL-only change to " + status)
			older, newer = rooms.open(t, 0, artifactID, scope), rooms.open(t, 1, artifactID, scope)
		}
	}
	faults.RereadOff = false
	for _, process := range []*dispatchProcess{previous, current} {
		setProcessRoomFaults(t, process, faults)
	}
	reopenOnceClosed := changeIssueBySQL("done", true)
	for _, signal := range lost {
		signal.idle.contains(t, signal.marker)
		after := testwait.Until(t, builds.buildName(signal.receiver)+" to record its reread of the lost HTTP write", func() (docs.RoomCounters, bool) {
			now := processRoomCounters(t, signal.receiver, signal.id)
			return now, now.SweptHead > signal.before.SweptHead || time.Since(signal.committed) > 15*time.Second
		})
		if took := time.Since(signal.committed); took > 15*time.Second {
			t.Fatalf("%s recovered %s %s after the HTTP commit returned, want within 15s",
				builds.buildName(signal.receiver), signal.marker, took)
		} else {
			t.Logf("%s recovered %s %s after the HTTP commit returned", builds.buildName(signal.receiver), signal.marker, took)
		}
		if after.SweptHead <= signal.before.SweptHead || after.NotifiedHead != signal.before.NotifiedHead ||
			len(after.SettlementResumptions) != len(signal.before.SettlementResumptions) {
			t.Fatalf("%s recovered the lost HTTP write outside its own reread: before=%+v after=%+v",
				builds.buildName(signal.receiver), signal.before, after)
		}
	}
	reopenOnceClosed("readonly")
	for _, process := range []*dispatchProcess{previous, current} {
		setProcessRoomFaults(t, process, processRoomFaults{})
	}
	changeIssueBySQL("todo", false)("read-write")
	for _, process := range []*dispatchProcess{previous, current} {
		setProcessRoomFaults(t, process, processRoomFaults{RereadOff: true})
	}
	rooms.requireEndInStep(t, older, newer)
}

func TestThePreviousBuildsReadOnlyPagesKeepSeeingCursorsWhileItsBusIsDown(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	proxy := testnats.StartProxy(t, builds.nats)
	const renewal = time.Second
	marks := map[string]string{"DISPATCH_TEST_ROOM_OUTAGE_RENEWAL_PERIOD": renewal.String()}
	options := builds.options(marks)
	options.NATSURL = proxy.URL()
	options.WebDist = builds.build.path("web")
	previous := builds.build.executable().start(t, builds.databaseURL(t), options)
	builds.a = previous
	waitTwoBuildHealthy(t, previous)
	current := builds.startCurrent(t, marks)
	project := uniqueProjectKey(t, "ROUT")
	current.createProject(t, project, "Read-only pages during a bus outage")
	_, artifactID := createDocument(t, current, project, "The previous build keeps seeing cursors", "Read-only outage.\n")
	sides := builds.documentSides(t)
	page := roomProofSharedPage(sides[0].manifest, sides[1].manifest)
	readOnlyPage := newPageParameters(page.version, 0, true)
	readers := []*roomProofBrowser{
		openRoomProofBrowser(t, previous, artifactID, dispatchTestLogin, "?"+readOnlyPage.query.Encode(), readOnlyPage.token, "readonly"),
		openRoomProofBrowser(t, previous, artifactID, dispatchTestLogin, "?"+readOnlyPage.query.Encode(), readOnlyPage.token, "readonly"),
	}
	writer := openRoomProofBrowser(t, current, artifactID, dispatchTestLogin, "?"+page.query.Encode(), page.token, "read-write")
	for _, process := range []*dispatchProcess{previous, current} {
		process.waitForHealth(t, 15*time.Second, builds.buildName(process)+" to be connected to NATS", func(health healthBody) bool {
			return health.OK && health.NATS != nil && *health.NATS
		})
	}
	move := func(at int) {
		t.Helper()
		if status, health := current.health(t); status != http.StatusOK || health.NATS == nil || !*health.NATS {
			t.Fatalf("the current build is not connected to NATS: status=%d health=%+v", status, health)
		}
		state := map[string]any{
			"user":   map[string]any{"name": fmt.Sprintf("current-%d", at)},
			"cursor": map[string]any{"anchor": float64(at), "head": float64(at)},
		}
		writer.setAwareness(t, 8901, uint64(at+1), state)
		for _, reader := range readers {
			reader.awaitAwareness(t, 8901, state)
		}
		roomProofRequireOpen(t, append(readers, writer)...)
	}
	move(0)
	listener, err := builds.database.Pool.Listener(testwait.Context(t))
	if err != nil {
		t.Fatalf("connect a listener for what the cut build sends on Postgres: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	if _, err := listener.Exec(testwait.Context(t), "listen "+postgresAwarenessChannel); err != nil {
		t.Fatalf("listen for what the cut build sends on Postgres: %v", err)
	}
	proxy.Cut()
	t.Cleanup(proxy.Restore)
	previous.waitForHealth(t, 15*time.Second, "only the previous build's NATS connection to be down", func(health healthBody) bool {
		return health.OK && health.NATS != nil && !*health.NATS
	})
	// kept for one release: unsealed-awareness
	if asked, err := listener.WaitForNotification(testwait.Context(t)); err != nil {
		t.Fatalf("hear the cut build ask for the open room's awareness on Postgres: %v", err)
	} else if strings.HasPrefix(asked.Payload, "{") {
		proxy.Restore()
		previous.waitForHealth(t, 15*time.Second, "the previous build's NATS connection to be back", func(health healthBody) bool {
			return health.OK && health.NATS != nil && *health.NATS
		})
		move(1)
		t.Logf("previous=%s seals no awareness, so it shows current=%s's cursors again once its bus is back", builds.build.commit, builds.executable.stamp)
		return
	}
	cut := time.Now()
	move(1)
	testwait.Span(t, 2*renewal, "the current build answers a mark for less than two renewals, so the next change arrives only if the previous build marks its outage again and the current build honours that")
	move(2)
	for index, reader := range readers {
		reader.mu.Lock()
		sent := slices.ContainsFunc(reader.trace, func(frame traceFrame) bool {
			return frame.sent && frame.frame.kind == roomMessageAwareness
		})
		reader.mu.Unlock()
		if sent {
			t.Fatalf("read-only page %d sent awareness during its process's isolated outage", index)
		}
	}
	t.Logf("both read-only pages on previous=%s received both cursor and presence changes from current=%s during %s with only the previous build's NATS connection cut",
		builds.build.commit, builds.executable.stamp, time.Since(cut).Round(time.Millisecond))
}

type cursorMessage struct {
	Sender string `json:"s"`
	Room   string `json:"r,omitempty"`
	Data   []byte `json:"d,omitempty"`
	Order  uint64 `json:"n,omitempty"`
}

type cursorFence struct {
	builds     *twoBuilds
	artifactID string
	rooms      *envoybus.Rooms
	subject    string
	relayed    testwait.Stream[cursorMessage]
	order      uint64
}

func newCursorFence(t *testing.T, builds *twoBuilds, artifactID string) *cursorFence {
	t.Helper()
	subject, err := envoybus.RoomSubject(artifactID, string(roombus.KindAwareness))
	if err != nil {
		t.Fatal(err)
	}
	fence := &cursorFence{
		builds: builds, artifactID: artifactID, subject: subject,
		rooms: connectRoomBus(t, builds.nats, "cursors", auth.SingleSigningKey(multiprocessSigningKey)),
	}
	if _, err := fence.rooms.Subscribe(subject, envoybus.QueueBound{Messages: 1024, Bytes: 1 << 20}, func(message envoybus.RoomMessage) {
		var relayed cursorMessage
		if json.Unmarshal(message.Data, &relayed) == nil {
			fence.relayed.Add(relayed)
		}
	}, nil); err != nil {
		t.Fatalf("subscribe the cursor fence: %v", err)
	}
	if err := fence.rooms.Publish(subject, []byte(`{"s":"cursor-fence"}`)); err != nil {
		t.Fatalf("publish the cursor fence's own message: %v", err)
	}
	testwait.Next(t, "the cursor fence to hear its own message", &fence.relayed, func(message cursorMessage) bool {
		return message.Sender == "cursor-fence"
	})
	return fence
}

func (f *cursorFence) pass(t *testing.T, follower, receiver *roomProofBrowser, client uint64) {
	t.Helper()
	state := map[string]any{"fence": "follower"}
	follower.setAwareness(t, client, 1, state)
	receiver.awaitAwareness(t, client, state)
	f.probe(t, "Postgres", receiver, client+100, func(message cursorMessage) error {
		update := message.Data
		// kept for one release: unsealed-awareness
		unsealed, err := json.Marshal(message)
		if err != nil {
			return err
		}
		message.Data = nil
		_, err = f.builds.database.Pool.Exec(testwait.Context(t), `select pg_notify($1, body) from unnest($2::text[]) body`,
			postgresAwarenessChannel, []string{string(unsealed), sealPostgresAwareness(t, message, update)})
		return err
	})
	testwait.Next(t, "the follower's cursor on the room bus", &f.relayed, func(message cursorMessage) bool {
		return slices.ContainsFunc(roomProofAwarenessStates(message.Data), func(held roomProofAwareness) bool { return held.client == client })
	})
	f.probe(t, "the room bus", receiver, client+200, func(message cursorMessage) error {
		body, err := json.Marshal(message)
		if err != nil {
			return err
		}
		return f.rooms.Publish(f.subject, body)
	})
}

func (f *cursorFence) probe(t *testing.T, route string, receiver *roomProofBrowser, client uint64, send func(cursorMessage) error) {
	t.Helper()
	state := map[string]any{"fence": route}
	f.order++
	if err := send(cursorMessage{
		Sender: "cursor-fence", Room: f.artifactID, Data: roomProofAwarenessUpdate(t, client, 1, state), Order: f.order,
	}); err != nil {
		t.Fatalf("send the cursor probe on %s: %v", route, err)
	}
	receiver.awaitAwareness(t, client, state)
}

func roomProofSharedPage(one, other blockManifest) pageParameters {
	return newPageParameters(max(one.Version, other.Version), min(one.creatable(), other.creatable()), true)
}

func roomProofRequireOpen(t *testing.T, browsers ...*roomProofBrowser) {
	t.Helper()
	for _, browser := range browsers {
		select {
		case <-browser.ended:
			t.Fatal("a refused commit or a repeated issue transition closed a correctly admitted browser")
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

const (
	roomProofRefusedCommit = `raise exception 'the proof refuses this commit'`
	roomProofLostCommit    = `perform pg_terminate_backend(pg_backend_pid()); perform pg_sleep(60)`
)

func roomProofFailCommit(t *testing.T, builds *twoBuilds, writer *dispatchProcess, failure, table, condition, method, path, body string) {
	t.Helper()
	event := "insert"
	if table == "issues" {
		event = "update"
	}
	if _, err := builds.database.Pool.Exec(testwait.Context(t), fmt.Sprintf(`
		create function room_proof_refuse_commit() returns trigger language plpgsql as $$
		begin %s; return null; end $$;
		create constraint trigger room_proof_refuse_commit after %s on %s
		deferrable initially deferred for each row when (%s)
		execute function room_proof_refuse_commit()`, failure, event, table, condition)); err != nil {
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

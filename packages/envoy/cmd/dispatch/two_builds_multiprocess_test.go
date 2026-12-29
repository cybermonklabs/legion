//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testwait"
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
	setProcessRoomFaults(t, current, processRoomFaults{RereadOff: true, DropSent: []string{"relay", "signal"}})
	project := uniqueProjectKey(t, "IDLE")
	current.createProject(t, project, "An idle previous room receives a committed edit")
	_, artifactID := createDocument(t, current, project, "Only the bridge writes", "Idle room.\n")
	seedHead := readHead(artifactID)
	if seedHead <= 0 {
		t.Fatalf("the idle room has no stored seed head: %d", seedHead)
	}

	previousOptions := builds.options(map[string]string{
		"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": time.Hour.String(),
	})
	previousOptions.SettleDelay, previousOptions.WebDist = time.Hour, builds.build.path("web")
	builds.a = builds.build.executable().start(t, builds.databaseURL(t), previousOptions)
	previous := builds.previous()
	waitTwoBuildHealthy(t, previous)
	if previousHasRoomFaults(t, builds) {
		setProcessRoomFaults(t, previous, processRoomFaults{
			RereadOff: true, DropReceived: []string{"relay", "signal"},
		})
	}
	sides := builds.documentSides(t)
	page := roomProofSharedPage(sides[0].manifest, sides[1].manifest)
	browser := openRoomProofBrowser(t, previous, artifactID, dispatchTestLogin,
		"?"+page.query.Encode(), page.token, "read-write")
	if before := processRoomCounters(t, previous, artifactID); before.NotifiedHead != 0 {
		t.Fatalf("the previous room already caught up through a notification before its startup fence: %+v", before)
	}
	if _, err := builds.database.Pool.Exec(testwait.Context(t), `select pg_notify('dispatch_doc_changed', $1)`, artifactID); err != nil {
		t.Fatalf("fence the previous room's startup catch-up: %v", err)
	}
	fenced := testwait.Until(t, "the previous room's load catch-up and LISTEN startup sweep to finish before the edit", func() (docs.RoomCounters, bool) {
		counters := processRoomCounters(t, previous, artifactID)
		return counters, counters.ListenStands > 0 && counters.NotifiedHead >= seedHead
	})
	if head := readHead(artifactID); head != seedHead {
		t.Fatalf("opening and fencing the idle previous room wrote document rows: head=%d want %d", head, seedHead)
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
	beforeSent := sentUpdates()

	const marker = "bridge-to-idle-previous-room"
	roomProofHTTPAppend(t, current, artifactID, marker)
	committed := time.Now()
	const within = 15 * time.Second
	timer := time.NewTimer(within)
	defer timer.Stop()
	for {
		browser.mu.Lock()
		text, ended, changed := renderDocument(browser.doc), browser.readErr, browser.changed
		browser.mu.Unlock()
		if ended != nil {
			t.Fatalf("the idle previous browser ended before receiving the bridge's edit: %v", ended)
		}
		if strings.Count(text, marker) == 1 {
			break
		}
		select {
		case <-changed:
		case <-timer.C:
			t.Fatalf("the idle previous browser did not receive %q within %s of the bridge's committed HTTP edit; browser=%q stored=%q",
				marker, within, text, storedDocumentText(t, builds, artifactID))
		}
	}
	elapsed := time.Since(committed)
	if elapsed > within {
		t.Fatalf("the idle previous browser received the committed edit after %s, want at most %s", elapsed, within)
	}
	after := processRoomCounters(t, previous, artifactID)
	if after.ListenStands != fenced.ListenStands {
		t.Fatalf("the previous process reconnected LISTEN during idle receipt, allowing a catch-up sweep: before=%d after=%d",
			fenced.ListenStands, after.ListenStands)
	}
	if head := readHead(artifactID); head <= seedHead {
		t.Fatalf("the bridge's committed edit did not advance the stored head: seed=%d stored=%d", seedHead, head)
	}
	if stored := storedDocumentText(t, builds, artifactID); strings.Count(stored, marker) != 1 {
		t.Fatalf("the bridge's marked edit is not stored exactly once: %q", stored)
	}
	if got := sentUpdates(); got != beforeSent {
		t.Fatalf("the previous browser sent %d document updates while it was meant to stay idle", got-beforeSent)
	}
	t.Logf("idle previous browser received the bridge's committed HTTP edit in %s (limit %s): previous=%s current=%s LISTEN stands=%d; settlement delayed one hour, bridge relay/signal and reread off, previous browser sent no update",
		elapsed, within, builds.build.commit, builds.executable.stamp, after.ListenStands)
}

func TestTwoBuildsKeepTheRoomsInStep(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, map[string]string{"DISPATCH_TEST_ROOM_REREAD": "off"})
	project := uniqueProjectKey(t, "BRDG")
	current.createProject(t, project, "Two builds share rooms")
	issue, artifactID := createDocument(t, current, project, "Both builds keep each edit", "Room bridge.\n")
	sides := builds.documentSides(t)
	page := roomProofSharedPage(sides[0].manifest, sides[1].manifest)
	open := func(side int, id, scope string) *roomProofBrowser {
		t.Helper()
		return openRoomProofBrowser(t, sides[side].process, id, dispatchTestLogin, "?"+page.query.Encode(), page.token, scope)
	}
	older, newer := open(0, artifactID, "read-write"), open(1, artifactID, "read-write")
	browsers := []*roomProofBrowser{older, newer}
	var browserMarkers, httpMarkers []string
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
		browserMarkers = append(browserMarkers, typed[:]...)
	}
	for side, process := range []*dispatchProcess{previous, current} {
		marker := fmt.Sprintf("bridge-http-%d", side)
		roomProofHTTPAppend(t, process, artifactID, marker)
		older.contains(t, marker)
		newer.contains(t, marker)
		httpMarkers = append(httpMarkers, marker)
	}
	requireEachStoredOnce := func(when string) {
		t.Helper()
		stored := storedDocumentText(t, builds, artifactID)
		missing, duplicate := 0, 0
		for _, marker := range slices.Concat(browserMarkers, httpMarkers) {
			switch n := strings.Count(stored, marker); {
			case n == 0:
				missing++
			case n > 1:
				duplicate++
			}
		}
		t.Logf("two-build acknowledged edits %s: previous=%s current=%s browsers=%d http=%d missing=%d duplicate=%d", when,
			builds.build.commit, builds.executable.stamp, len(browserMarkers), len(httpMarkers), missing, duplicate)
		if missing != 0 || duplicate != 0 {
			t.Fatalf("two-build acknowledged edits %s: missing=%d duplicate=%d, want zero", when, missing, duplicate)
		}
	}
	requireEachStoredOnce("before compaction")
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
		follower := open(side, artifactID, "read-write")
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
	requireCurrentBuildCompacts(t, builds, artifactID)
	requireProcessRoomsEqual(t, artifactID, previous, current)
	requireEachStoredOnce("after compaction")

	rollbackRoomIssueChange(t, builds.dispatchPair, issue)
	for side, writer := range []*dispatchProcess{previous, current} {
		rolledBack := fmt.Sprintf("bridge-rolled-back-%d", side)
		waitForSettled(t, builds, artifactID)
		roomProofRefuseCommit(t, builds, writer, "doc_updates", fmt.Sprintf("new.artifact_id = '%s'::uuid", artifactID),
			http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
			fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, rolledBack+"\n"))
		testwait.Receive(t, "the browser on the "+builds.buildName(writer)+" to end after that build's edit was refused at its commit", browsers[side].ended)
		if strings.Contains(renderDocument(browsers[side].doc), rolledBack) {
			t.Errorf("the browser on the %s still holds the refused text %s when its room closes, and would send it back on reconnecting", builds.buildName(writer), rolledBack)
		} else {
			t.Logf("the browser on the %s does not hold the refused text %s when its room closes", builds.buildName(writer), rolledBack)
		}
		roomProofRequireOpen(t, browsers[1-side])
		browsers[side] = open(side, artifactID, "read-write")
		older, newer = browsers[0], browsers[1]
		roomProofRefuseCommit(t, builds, writer, "issues", fmt.Sprintf("new.key = '%s'", issue),
			http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"done"}`)
		roomProofRequireOpen(t, older, newer)
		for index, browser := range browsers {
			marker := fmt.Sprintf("bridge-after-rollback-%d-%d", side, index)
			browser.append(t, marker)
			browsers[1-index].contains(t, marker)
			browserMarkers = append(browserMarkers, marker)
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
		browserMarkers = append(browserMarkers, marker)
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
	finalBrowsers := []*roomProofBrowser{older, newer}
	for side, browser := range finalBrowsers {
		marker := fmt.Sprintf("bridge-after-final-reopen-%d", side)
		browser.append(t, marker)
		finalBrowsers[1-side].contains(t, marker)
		browserMarkers = append(browserMarkers, marker)
	}
	requireEachStoredOnce("after the last close and reopen")
	requireProcessRoomsEqual(t, artifactID, previous, current)
	ended := testwait.Until(t, "both builds' browsers to end with the stored document's text and state vector", func() (string, bool) {
		stored := decodedRoomState(t, processRoomState(t, current, artifactID).Stored)
		storedVector, storedText := stored.StateVector(), renderDocument(stored)
		atPrevious, atCurrent := older.doc.StateVector(), newer.doc.StateVector()
		previousText, currentText := renderDocument(older.doc), renderDocument(newer.doc)
		return fmt.Sprintf("stored=%v previous build's browser=%v current build's browser=%v previous text agrees=%t current text agrees=%t",
				storedVector, atPrevious, atCurrent, previousText == storedText, currentText == storedText),
			reflect.DeepEqual(storedVector, atPrevious) && reflect.DeepEqual(storedVector, atCurrent) &&
				previousText == storedText && currentText == storedText
	})
	t.Logf("two-build state after the last close and reopen: both rooms and both browsers equal the stored document's text and state vector, %s", ended)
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

func requireCurrentBuildCompacts(t *testing.T, builds *twoBuilds, artifactID string) {
	t.Helper()
	storedRows := func() int {
		t.Helper()
		var rows int
		if err := builds.database.Pool.QueryRow(testwait.Context(t), `select count(*) from doc_updates where artifact_id = $1::uuid`, artifactID).Scan(&rows); err != nil {
			t.Fatalf("count the document's stored rows: %v", err)
		}
		return rows
	}
	waitForSettled(t, builds, artifactID)
	previousCanOwn := previousHasRoomFaults(t, builds)
	if previousCanOwn {
		faults := readProcessRoomFaults(t, builds.previous())
		gone := faults
		gone.OwnerClosed = true
		setProcessRoomFaults(t, builds.previous(), gone)
		defer setProcessRoomFaults(t, builds.previous(), faults)
	}
	before := storedRows()
	compacted := testwait.Until(t, "the current build's own process to compact the document", func() (docs.ForcedCompaction, bool) {
		answer := builds.current().call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/compactions", `{}`, http.StatusOK)
		var result docs.ForcedCompaction
		if err := json.Unmarshal(answer, &result); err != nil {
			t.Fatalf("decode the current build's compaction answer: %v: %s", err, answer)
		}
		return result, result.Outcome != "elsewhere"
	})
	if compacted.Outcome != "compacted" || compacted.Deleted == 0 {
		t.Fatalf("the current build's compaction ended %+v, want compacted with rows deleted", compacted)
	}
	after := storedRows()
	if after > before-compacted.Deleted {
		t.Fatalf("the current build answered that its compaction deleted %d rows, but the document went from %d stored rows to %d", compacted.Deleted, before, after)
	}
	t.Logf("the current build compacted the document: deleted=%d stored rows=%d->%d previous build can own a document=%t", compacted.Deleted, before, after, previousCanOwn)
}

func previousHasRoomFaults(t *testing.T, builds *twoBuilds) bool {
	t.Helper()
	answer := builds.previous().send(t, http.MethodGet, "/api/v1/artifacts/_test/room-faults", "", asUser(dispatchTestLogin))
	if answer.status != http.StatusOK && answer.status != http.StatusNotFound {
		t.Fatalf("ask the previous build for its room bus's test seam: %s", answer)
	}
	return answer.status == http.StatusOK
}

type cursorMessage struct {
	Sender string `json:"s"`
	Room   string `json:"r,omitempty"`
	Data   []byte `json:"d,omitempty"`
}

type cursorFence struct {
	builds     *twoBuilds
	artifactID string
	rooms      *envoybus.Rooms
	subject    string
	relayed    testwait.Stream[cursorMessage]
}

func newCursorFence(t *testing.T, builds *twoBuilds, artifactID string) *cursorFence {
	t.Helper()
	fence := &cursorFence{builds: builds, artifactID: artifactID}
	if !previousHasRoomFaults(t, builds) {
		t.Log("cursor routes between the two builds: Postgres")
		return fence
	}
	rooms, err := envoybus.ConnectRooms(t.Name()+"/cursors", []string{builds.nats}, func(string) (string, bool) { return "", false }, auth.SingleSigningKey(multiprocessSigningKey).Derive(roomKeysInfo))
	if err != nil {
		t.Fatalf("connect the cursor fence to the room bus: %v", err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	testwait.Eventually(t, "the cursor fence to connect to the room bus", rooms.Connected)
	fence.rooms = rooms
	if fence.subject, err = envoybus.RoomSubject(artifactID, string(roombus.KindAwareness)); err != nil {
		t.Fatal(err)
	}
	if _, err := rooms.Subscribe(fence.subject, envoybus.QueueBound{Messages: 1024, Bytes: 1 << 20}, func(message envoybus.RoomMessage) {
		var relayed cursorMessage
		if json.Unmarshal(message.Data, &relayed) == nil {
			fence.relayed.Add(relayed)
		}
	}, nil); err != nil {
		t.Fatalf("subscribe the cursor fence: %v", err)
	}
	if err := rooms.Publish(fence.subject, []byte(`{"s":"cursor-fence"}`)); err != nil {
		t.Fatalf("publish the cursor fence's own message: %v", err)
	}
	testwait.Next(t, "the cursor fence to hear its own message", &fence.relayed, func(message cursorMessage) bool {
		return message.Sender == "cursor-fence"
	})
	t.Log("cursor routes between the two builds: Postgres and the room bus")
	return fence
}

func (f *cursorFence) pass(t *testing.T, follower, receiver *roomProofBrowser, client uint64) {
	t.Helper()
	state := map[string]any{"fence": "follower"}
	follower.setAwareness(t, client, 1, state)
	receiver.awaitAwareness(t, client, state)
	f.probe(t, "Postgres", receiver, client+100, func(body []byte) error {
		_, err := f.builds.database.Pool.Exec(testwait.Context(t), `select pg_notify('dispatch_doc_awareness', $1)`, string(body))
		return err
	})
	if f.rooms == nil {
		return
	}
	testwait.Next(t, "the follower's cursor on the room bus", &f.relayed, func(message cursorMessage) bool {
		return slices.ContainsFunc(roomProofAwarenessStates(message.Data), func(held roomProofAwareness) bool { return held.client == client })
	})
	f.probe(t, "the room bus", receiver, client+200, func(body []byte) error { return f.rooms.Publish(f.subject, body) })
}

func (f *cursorFence) probe(t *testing.T, route string, receiver *roomProofBrowser, client uint64, send func(body []byte) error) {
	t.Helper()
	state := map[string]any{"fence": route}
	body, err := json.Marshal(cursorMessage{Sender: "cursor-fence", Room: f.artifactID, Data: roomProofAwarenessUpdate(t, client, 1, state)})
	if err != nil {
		t.Fatalf("encode the cursor probe for %s: %v", route, err)
	}
	if err := send(body); err != nil {
		t.Fatalf("send the cursor probe on %s: %v", route, err)
	}
	receiver.awaitAwareness(t, client, state)
}

func roomProofSharedPage(one, other blockManifest) pageParameters {
	version, creatable := max(one.Version, other.Version), min(one.creatable(), other.creatable())
	token := strconv.Itoa(version)
	return pageParameters{
		query: url.Values{"schema_version": {token}, "schema_creatable": {strconv.Itoa(creatable)}},
		token: token, version: version, creatable: creatable,
	}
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

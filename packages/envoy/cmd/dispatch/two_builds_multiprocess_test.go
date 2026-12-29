//go:build twobuild && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoBuildsKeepTheRoomsInStep(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	previous := builds.startPrevious(t, map[string]string{"DISPATCH_TEST_ROOM_REREAD": "off"})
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
	var markers []string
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
		markers = append(markers, typed[:]...)
	}
	for side, process := range []*dispatchProcess{previous, current} {
		marker := fmt.Sprintf("bridge-http-%d", side)
		roomProofHTTPAppend(t, process, artifactID, marker)
		older.contains(t, marker)
		newer.contains(t, marker)
		markers = append(markers, marker)
	}
	requireEachStoredOnce := func(when string) {
		t.Helper()
		stored := storedDocumentText(t, builds, artifactID)
		missing, duplicate := 0, 0
		for _, marker := range markers {
			switch n := strings.Count(stored, marker); {
			case n == 0:
				missing++
			case n > 1:
				duplicate++
			}
		}
		t.Logf("two-build acknowledged edits %s: previous=%s current=%s acknowledged=%d missing=%d duplicate=%d", when, builds.build.commit, builds.executable.stamp, len(markers), missing, duplicate)
		if missing != 0 || duplicate != 0 {
			t.Fatalf("two-build acknowledged edits %s: missing=%d duplicate=%d, want zero", when, missing, duplicate)
		}
	}
	requireEachStoredOnce("before compaction")
	requireProcessRoomsEqual(t, artifactID, previous, current)
	if !reflect.DeepEqual(older.doc.StateVector(), newer.doc.StateVector()) {
		t.Fatal("the two builds' browsers end with different state vectors")
	}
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
	for side, process := range []*dispatchProcess{current, previous} {
		other := []*dispatchProcess{previous, current}[side]
		if side > 0 {
			for index, browser := range browsers {
				marker := fmt.Sprintf("bridge-between-compactions-%d", index)
				browser.append(t, marker)
				browsers[1-index].contains(t, marker)
				markers = append(markers, marker)
			}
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
		requireEachStoredOnce("after compaction by " + builds.buildName(process))
		if !reflect.DeepEqual(older.doc.StateVector(), newer.doc.StateVector()) {
			t.Fatalf("the two builds' browsers have different state vectors after compaction by %s", builds.buildName(process))
		}
	}

	rollbackRoomIssueChange(t, builds.dispatchPair, issue)
	for side, writer := range []*dispatchProcess{previous, current} {
		rolledBack := fmt.Sprintf("bridge-rolled-back-%d", side)
		waitForSettled(t, builds, artifactID)
		roomProofRefuseCommit(t, builds, writer, "doc_updates", fmt.Sprintf("new.artifact_id = '%s'::uuid", artifactID),
			http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
			fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, rolledBack+"\n"))
		testwait.Receive(t, "the browser on the "+builds.buildName(writer)+" to end after that build's edit was refused at its commit", browsers[side].ended)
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
		}
		if strings.Contains(storedDocumentText(t, builds, artifactID), rolledBack) ||
			strings.Contains(renderDocument(older.doc), rolledBack) || strings.Contains(renderDocument(newer.doc), rolledBack) {
			t.Fatalf("a rolled-back write through build %d changed a room", side)
		}
	}
	rooms := connectRoomBus(t, builds.nats, "repeat", auth.SingleSigningKey(multiprocessSigningKey))
	repeat := roombus.New(roombus.Over(rooms), "repeat", roombus.Options{})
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
		writer.call(t, http.MethodPatch, "/api/v1/issues/"+issue, `{"status":"todo"}`, http.StatusOK)
		committed = time.Now()
		requireRoomEndedBy(t, older.ended, committed, 2*time.Second, "reopen by "+builds.buildName(writer))
		requireRoomEndedBy(t, newer.ended, committed, 2*time.Second, "reopen by "+builds.buildName(writer))
		older, newer = open(0, artifactID, "read-write"), open(1, artifactID, "read-write")
		marker := fmt.Sprintf("bridge-reopened-%d", side)
		older.append(t, marker)
		newer.contains(t, marker)
	}
	for side, writer := range []*dispatchProcess{previous, current} {
		receiver := []*dispatchProcess{current, previous}[side]
		faults := processRoomFaults{DropReceived: []string{"relay", "signal"}, RereadOff: true}
		setProcessRoomFaults(t, receiver, faults)
		_, id := createDocument(t, writer, project, "An idle room recovers a lost HTTP signal", "Before the lost signal.\n")
		waitForSettled(t, builds, id)
		source, idle := open(side, id, "read-write"), open(1-side, id, "read-write")
		before := processRoomCounters(t, receiver, id)
		marker := fmt.Sprintf("bridge-lost-http-%d", side)
		roomProofHTTPAppend(t, writer, id, marker)
		committed := time.Now()
		barrier := map[string]any{"after": marker}
		source.setAwareness(t, uint64(8400+side), 1, barrier)
		idle.awaitAwareness(t, uint64(8400+side), barrier)
		state := processRoomState(t, receiver, id)
		if !strings.Contains(renderDocument(decodedRoomState(t, state.Stored)), marker) {
			t.Fatalf("the HTTP write through %s did not store %s", builds.buildName(writer), marker)
		}
		if strings.Contains(renderDocument(decodedRoomState(t, state.Live)), marker) ||
			strings.Contains(renderDocument(idle.doc), marker) {
			t.Fatalf("%s received %s while every relay and signal was dropped and reread was off",
				builds.buildName(receiver), marker)
		}
		roomProofRequireOpen(t, idle)
		faults.RereadOff = false
		setProcessRoomFaults(t, receiver, faults)
		idle.contains(t, marker)
		after := testwait.Until(t, builds.buildName(receiver)+" to record its reread of the lost HTTP write", func() (docs.RoomCounters, bool) {
			now := processRoomCounters(t, receiver, id)
			return now, now.SweptHead > before.SweptHead || time.Since(committed) > 15*time.Second
		})
		if took := time.Since(committed); took > 15*time.Second {
			t.Fatalf("%s recovered %s %s after the HTTP commit returned, want within 15s",
				builds.buildName(receiver), marker, took)
		} else {
			t.Logf("%s recovered %s %s after the HTTP commit returned", builds.buildName(receiver), marker, took)
		}
		if after.SweptHead <= before.SweptHead || after.NotifiedHead != before.NotifiedHead ||
			len(after.SettlementResumptions) != len(before.SettlementResumptions) {
			t.Fatalf("%s recovered the lost HTTP write outside its own reread: before=%+v after=%+v",
				builds.buildName(receiver), before, after)
		}
		setProcessRoomFaults(t, receiver, processRoomFaults{RereadOff: true})
	}
	for _, process := range []*dispatchProcess{previous, current} {
		setProcessRoomFaults(t, process, processRoomFaults{})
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
		requireRoomEndedBy(t, older.ended, committed, 15*time.Second, "SQL-only issue state at the previous build")
		requireRoomEndedBy(t, newer.ended, committed, 15*time.Second, "SQL-only issue state at the current build")
		older, newer = open(0, artifactID, scope), open(1, artifactID, scope)
	}
	for _, process := range []*dispatchProcess{previous, current} {
		setProcessRoomFaults(t, process, processRoomFaults{RereadOff: true})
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

func TestThePreviousBuildsReadOnlyPagesKeepSeeingCursorsWhileItsBusIsDown(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	builds := newTwoBuilds(t)
	proxy := testnats.StartProxy(t, builds.nats)
	options := builds.options(nil)
	options.NATSURL = proxy.URL()
	options.WebDist = builds.build.path("web")
	previous := builds.build.executable().start(t, builds.databaseURL(t), options)
	builds.a = previous
	waitTwoBuildHealthy(t, previous)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "RDOUT")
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
	proxy.Cut()
	t.Cleanup(proxy.Restore)
	cut := time.Now()
	previous.waitForHealth(t, 15*time.Second, "only the previous build's NATS connection to be down", func(health healthBody) bool {
		return health.OK && health.NATS != nil && !*health.NATS
	})
	for at := 1; at <= 13; at++ {
		if remaining := time.Until(cut.Add(time.Duration(at-1) * 5 * time.Second)); remaining > 0 {
			testwait.Span(t, remaining, "fresh cursors must reach silent read-only pages throughout the required 60-second outage")
		}
		if status, health := current.health(t); status != http.StatusOK || health.NATS == nil || !*health.NATS {
			t.Fatalf("the current build lost NATS while only the previous build's proxy was cut: status=%d health=%+v", status, health)
		}
		move(at)
	}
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
	t.Logf("both read-only pages on previous=%s received all 13 cursor and presence changes from current=%s during %s with only the previous build's NATS connection cut",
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
	f.probe(t, "Postgres", receiver, client+100, func(body []byte) error {
		_, err := f.builds.database.Pool.Exec(testwait.Context(t), `select pg_notify('dispatch_doc_awareness', $1)`, string(body))
		return err
	})
	testwait.Next(t, "the follower's cursor on the room bus", &f.relayed, func(message cursorMessage) bool {
		return slices.ContainsFunc(roomProofAwarenessStates(message.Data), func(held roomProofAwareness) bool { return held.client == client })
	})
	f.probe(t, "the room bus", receiver, client+200, func(body []byte) error { return f.rooms.Publish(f.subject, body) })
}

func (f *cursorFence) probe(t *testing.T, route string, receiver *roomProofBrowser, client uint64, send func(body []byte) error) {
	t.Helper()
	state := map[string]any{"fence": route}
	f.order++
	body, err := json.Marshal(cursorMessage{
		Sender: "cursor-fence", Room: f.artifactID, Data: roomProofAwarenessUpdate(t, client, 1, state), Order: f.order,
	})
	if err != nil {
		t.Fatalf("encode the cursor probe for %s: %v", route, err)
	}
	if err := send(body); err != nil {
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

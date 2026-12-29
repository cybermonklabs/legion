//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/encoding"
	"golang.org/x/crypto/chacha20poly1305"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnHTTPWriteWaitsOnNoProcessButTheOwner(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	options := dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, SettleDelay: time.Hour,
		Env: map[string]string{"DISPATCH_TEST_ROOM_QUERY_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String()}}
	pair.a = startTaggedRole(t, pair.database, "owner-write-a", "api,rooms", options)
	pair.b = startTaggedRole(t, pair.database, "owner-write-b", "api", options)
	c := startTaggedRole(t, pair.database, "owner-write-c", "rooms", options)
	for _, process := range []*dispatchProcess{pair.a, pair.b, c} {
		process.waitHealthy(t)
	}
	project := uniqueProjectKey(t, "OWNR")
	pair.b.createProject(t, project, "HTTP write with a stopped room")
	_, artifactID := pair.b.createIssueIn(t, project, "Only the owner answers", "Initial paragraph.")
	browserA := currentRoomProofBrowser(t, pair.a, artifactID, dispatchTestLogin)
	aID, bID, cID := roleProcessID(t, pair.a), roleProcessID(t, pair.b), roleProcessID(t, c)
	var fenced bool
	if err := pair.database.Pool.QueryRow(testwait.Context(t), `select exists(select from pg_attribute where attrelid = 'doc_room_state'::regclass and attname = 'owner' and not attisdropped)`).Scan(&fenced); err != nil {
		t.Fatal(err)
	}
	if fenced {
		testwait.Until(t, "A to own the document before C opens it", func() (string, bool) {
			var owner string
			if err := pair.database.Pool.QueryRow(testwait.Context(t), `select coalesce(to_jsonb(state)->>'owner', '') from doc_room_state state where artifact_id = $1`, artifactID).Scan(&owner); err != nil {
				t.Fatal(err)
			}
			return owner, owner == aID
		})
	}
	browserC := currentRoomProofBrowser(t, c, artifactID, "bob")
	browsers := []*roomProofBrowser{browserA, browserC}
	var markers []string
	for index := range 3 {
		for side, browser := range browsers {
			marker := fmt.Sprintf("owner-write-browser-%d-%dx", side, index)
			browser.append(t, marker)
			markers = append(markers, marker)
		}
	}
	for _, browser := range browsers {
		for _, marker := range markers {
			browser.contains(t, marker)
		}
	}
	pair.b.documentText(t, artifactID)

	rooms, err := envoybus.ConnectRooms(t.Name()+"/tap", []string{pair.nats}, func(string) (string, bool) { return "", false }, auth.SingleSigningKey(multiprocessSigningKey).Derive("dispatch document rooms v1"))
	if err != nil {
		t.Fatalf("connect the room bus tap: %v", err)
	}
	defer rooms.Close()
	testwait.Eventually(t, "the room bus tap to connect", rooms.Connected)
	type question struct {
		subject string
		Sender  string `json:"s"`
		Room    string `json:"r"`
		Owner   string `json:"o"`
		Kind    string `json:"k"`
	}
	var mu sync.Mutex
	var questions []question
	barrierSubject, err := envoybus.RoomSubject(artifactID, "observed")
	if err != nil {
		t.Fatal(err)
	}
	barrier := make(chan struct{}, 1)
	pattern, err := envoybus.RoomPattern("*", "*")
	if err != nil {
		t.Fatalf("name every room subject: %v", err)
	}
	subscription, err := rooms.Subscribe(pattern, envoybus.QueueBound{Messages: 1024, Bytes: 1 << 20}, func(message envoybus.RoomMessage) {
		if message.Subject == barrierSubject {
			barrier <- struct{}{}
		}
		if strings.HasSuffix(message.Subject, ".query") || strings.HasSuffix(message.Subject, ".owner") {
			asked := question{subject: message.Subject}
			if err := json.Unmarshal(message.Data, &asked); err != nil {
				t.Errorf("decode the room question on %s: %v", message.Subject, err)
			}
			mu.Lock()
			questions = append(questions, asked)
			mu.Unlock()
		}
	}, nil)
	if err != nil {
		t.Fatalf("subscribe the room bus tap: %v", err)
	}
	defer subscription.Close()
	observer, err := pgx.Connect(testwait.Context(t), pair.databaseURL(t))
	if err != nil {
		t.Fatalf("connect the legacy query observer: %v", err)
	}
	defer observer.Close(context.Background())
	if _, err := observer.Exec(testwait.Context(t), `listen dispatch_doc_query; listen dispatch_doc_answer; listen owner_write_barrier`); err != nil {
		t.Fatalf("listen for legacy questions and answers: %v", err)
	}
	takeQuestions := func() []question {
		t.Helper()
		if err := rooms.Publish(barrierSubject, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the tap to receive every preceding query", barrier)
		mu.Lock()
		defer mu.Unlock()
		taken := questions
		questions = nil
		return taken
	}
	ownerSubject, err := envoybus.RoomSubject(aID, "owner")
	if err != nil {
		t.Fatal(err)
	}

	c.signal(t, syscall.SIGSTOP)
	defer func() { _ = c.Cmd.Process.Signal(syscall.SIGCONT) }()
	waitFrozen(t, c, time.Second)
	takeQuestions()
	ctx := testwait.Context(t)
	for _, marker := range []string{"owner-write-first-marker", "owner-write-second-marker"} {
		body := fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}]}`, marker+"\n")
		written := make(chan error, 1)
		started := time.Now()
		go func() {
			answer, err := pair.b.trySend(http.MethodPost, editPath(artifactID), body, asUser(dispatchTestLogin))
			if err == nil && answer.status != http.StatusOK {
				err = fmt.Errorf("the write answered %s, want 200", answer)
			}
			_, notifyErr := pair.database.Pool.Exec(ctx, `select pg_notify('owner_write_barrier', '')`)
			written <- errors.Join(err, notifyErr)
		}()
		notification, err := observer.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("the HTTP write through B did not answer while non-owner C was stopped: %v", err)
		}
		if notification.Channel != "owner_write_barrier" {
			t.Fatalf("the HTTP write through B sent a legacy room message on %s: %s", notification.Channel, notification.Payload)
		}
		if err := testwait.Receive(t, "the HTTP write's result", written); err != nil {
			t.Fatalf("HTTP write through B while C is stopped: %v", err)
		}
		elapsed := time.Since(started)
		if elapsed >= 500*time.Millisecond {
			t.Errorf("HTTP write through B took %s while C was stopped, want less than the 500 ms room query wait", elapsed)
		}
		waitFrozen(t, c, time.Second)
		asked := 0
		for _, query := range takeQuestions() {
			if query.Room != artifactID || query.Kind == "probe" {
				continue
			}
			if query.Owner != aID || strings.Contains(query.subject, "."+cID+".") {
				t.Errorf("HTTP write asked %s with owner %s, want owner A (%s)", query.subject, query.Owner, aID)
			}
			if query.subject == ownerSubject && query.Sender == bID && query.Kind == "share" {
				asked++
			}
		}
		if asked == 0 {
			t.Errorf("the HTTP write of %s through B did not ask the owner A (%s)", marker, aID)
		}
		t.Logf("HTTP write of %s through B while C was stopped: elapsed=%s questions to owner A=%d", marker, elapsed, asked)
		markers = append(markers, marker)
	}

	stored := storedText(t, pair, artifactID)
	for _, marker := range markers {
		if count := strings.Count(stored, marker); count != 1 {
			t.Errorf("stored document contains %q %d times, want once: %s", marker, count, stored)
		}
	}
}

//nolint:paralleltest // it builds the same million-item history as the decode-cap upload proof.
func TestAnHTTPUploadsRebuildRefusesTheOwnersRemoteBrowser(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	options := dispatchOptions{
		NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, SettleDelay: time.Hour,
		Env: map[string]string{
			"DISPATCH_TEST_ROOM_REREAD":         "off",
			"DISPATCH_TEST_ROOM_QUERY_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
		},
	}
	pair.a = startTaggedRole(t, pair.database, "owner-upload-a", "api,rooms", options)
	pair.b = startTaggedRole(t, pair.database, "owner-upload-b", "api", options)
	c := startTaggedRole(t, pair.database, "owner-upload-c", "api,rooms", options)
	for _, process := range []*dispatchProcess{pair.a, pair.b, c} {
		process.waitHealthy(t)
	}
	project := uniqueProjectKey(t, "UPLD")
	pair.b.createProject(t, project, "An upload asks the owner about a remote browser")
	const lead = "Kept paragraph."
	issue, artifactID := pair.b.createIssueIn(t, project, "Only C has a browser", lead)
	roomProofHTTPAppend(t, pair.b, artifactID, "Stored before C opens the document.")
	history := docstest.HistoryBelowDecodeCap(t, lead, uint64(docs.MaxUpdateItems()))
	ctx := testwait.Context(t)
	versioned := docs.NewPgVersioned(pair.database)
	loaded, err := versioned.Load(ctx, artifactID)
	if err != nil {
		t.Fatalf("load the small history for its snapshot: %v", err)
	}
	if _, err := versioned.CaptureSnapshot(ctx, artifactID, "before-owner-upload", loaded.Update); err != nil {
		t.Fatalf("capture the snapshot the refused upload must keep: %v", err)
	}
	setProcessRoomFaults(t, pair.b, processRoomFaults{
		DropReceived: []string{"awareness"}, DropLegacy: []string{"dispatch_doc_awareness"}, RereadOff: true,
	})
	setProcessRoomFaults(t, c, processRoomFaults{
		DropReceived: []string{"query", "relay", "signal"}, DropLegacy: legacyRoomStateChannels, RereadOff: true,
	})
	pause := "/api/v1/artifacts/" + artifactID + "/_test/compaction-pauses/after-fold"
	pair.a.call(t, http.MethodPut, pause, "", http.StatusNoContent)
	compacted := roomProofStartCompaction(t, pair.a, artifactID, 0, false)
	defer func() { pair.a.call(t, http.MethodDelete, pause, "", http.StatusOK) }()
	roomProofAwaitCompaction(t, pair.a, pause)
	aID, bID := roleProcessID(t, pair.a), roleProcessID(t, pair.b)
	owner, fence := roomProofOwner(t, pair, artifactID)
	if owner != aID || fence < 1 {
		t.Fatalf("the paused compaction left owner %s/%d, want A (%s) with a positive fence", owner, fence, aID)
	}
	browserC := currentRoomProofBrowser(t, c, artifactID, "bob")
	announce := func(order uint64) error {
		update := encoding.EncodeBytes(func(e *encoding.Encoder) {
			e.WriteVarUint(1)
			e.WriteVarUint(731)
			e.WriteVarUint(order)
			e.WriteVarString(fmt.Sprintf(`{"name":"only-browser-on-C","renewal":%d}`, order))
		})
		_, err := browserC.send(roomMessageAwareness, encoding.EncodeBytes(func(e *encoding.Encoder) { e.WriteVarBytes(update) }))
		return err
	}
	if err := announce(1); err != nil {
		t.Fatalf("announce C's only browser: %v", err)
	}
	keepPresence, stopPresence := context.WithCancel(ctx)
	defer stopPresence()
	presenceEnded := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for order := uint64(2); ; order++ {
			select {
			case <-keepPresence.Done():
				presenceEnded <- nil
				return
			case <-ticker.C:
				if err := announce(order); err != nil {
					presenceEnded <- err
					return
				}
			}
		}
	}()
	requireFixture := func(when string) {
		t.Helper()
		roomProofRequireCompactionPending(t, pair.a, compacted)
		if after, nextFence := roomProofOwner(t, pair, artifactID); after != owner || nextFence != fence {
			t.Fatalf("%s: ownership changed to %s/%d, want the paused owner %s/%d", when, after, nextFence, owner, fence)
		}
		select {
		case err := <-presenceEnded:
			t.Fatalf("%s: C's only browser stopped announcing presence: %v", when, err)
		default:
		}
	}
	rooms, err := envoybus.ConnectRooms(t.Name()+"/asker", []string{pair.nats}, func(string) (string, bool) { return "", false },
		auth.SingleSigningKey(multiprocessSigningKey).Derive(roomKeysInfo))
	if err != nil {
		t.Fatalf("connect the owner-presence observer: %v", err)
	}
	defer rooms.Close()
	testwait.Eventually(t, "the owner-presence observer to connect", rooms.Connected)
	asker := roombus.New(roombus.Over(rooms), "owner-upload-observer", roombus.Options{})
	answerOf := func(process string) roombus.Answer {
		t.Helper()
		var got roombus.Answer
		err := asker.Ask(ctx, process, roombus.Query{Room: artifactID, Kind: roombus.QueryHolds}, func(answer roombus.Answer) {
			if answer.Process == process {
				got = answer
			}
		})
		if err != nil || got.Process != process {
			t.Fatalf("ask process %s about its room and remote browser: answer=%+v error=%v", process, got, err)
		}
		return got
	}
	testwait.Until(t, "owner A to hear C without holding a room itself", func() (string, bool) {
		answer := answerOf(aID)
		return fmt.Sprintf("%+v", answer), !answer.Holds && answer.HearsRemote
	})
	if answer := answerOf(bID); answer.Holds || answer.HearsRemote {
		t.Fatalf("B answered %+v, so the upload could refuse without A's remote-browser answer", answer)
	}
	if answer := answerOf(roleProcessID(t, c)); !answer.Holds || answer.HearsRemote {
		t.Fatalf("C answered %+v, want the sole browser's room with no browser elsewhere", answer)
	}
	for name, process := range map[string]*dispatchProcess{"A": pair.a, "B": pair.b} {
		if process.holdsRoom(t, artifactID) {
			t.Fatalf("%s holds a room before the upload, want only C's browser", name)
		}
	}
	if !c.holdsRoom(t, artifactID) {
		t.Fatal("C has no resident room for its only browser")
	}
	if _, err := versioned.AppendUpdate(ctx, artifactID, history); err != nil {
		t.Fatalf("append the history just below the decode cap: %v", err)
	}
	if _, err := pair.database.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("keep the cap fixture from opening a settlement room: %v", err)
	}
	beforeText, token := pair.b.textAndToken(t, artifactID)
	if !strings.Contains(beforeText, lead) {
		t.Fatalf("the upload's stored base lost %q", lead)
	}
	stored := func() string {
		t.Helper()
		var state string
		if err := pair.database.Pool.QueryRow(ctx, `select jsonb_build_object(
			'updates', (select jsonb_agg(to_jsonb(u) order by version) from doc_updates u where artifact_id = $1),
			'snapshots', (select jsonb_agg(to_jsonb(s) order by name) from doc_snapshots s where artifact_id = $1),
			'versions', (select jsonb_agg(to_jsonb(v) order by number) from artifact_versions v where artifact_id = $1),
			'checkpoints', (select to_jsonb(c) from doc_checkpoints c where artifact_id = $1),
			'retired_clients', (select jsonb_agg(to_jsonb(r) order by client) from doc_retired_clients r where artifact_id = $1),
			'room', (select to_jsonb(r) from doc_room_state r where artifact_id = $1)
		)::text`, artifactID).Scan(&state); err != nil {
			t.Fatalf("read the document's complete stored history: %v", err)
		}
		return state
	}
	before := stored()
	var rows, snapshots, head, generation int64
	if err := pair.database.Pool.QueryRow(ctx, `select
		(select count(*) from doc_updates where artifact_id = $1),
		(select count(*) from doc_snapshots where artifact_id = $1),
		head, generation from doc_room_state where artifact_id = $1
	`, artifactID).Scan(&rows, &snapshots, &head, &generation); err != nil {
		t.Fatalf("read the upload fixture's history bounds: %v", err)
	}
	if rows < 3 || snapshots != 1 || head < 3 {
		t.Fatalf("the upload fixture has rows=%d snapshots=%d head=%d, want at least three updates and one snapshot", rows, snapshots, head)
	}
	tap := tapRooms(t, pair)
	next := lead + "\n\n" + strings.Repeat("z\n\n", 8191) + "z\n"
	body := jsonBody(t, map[string]any{
		"name": "spec.md", "content": next, "precondition": map[string]string{"document": token},
	})
	requireFixture("just before the HTTP upload")
	answer := pair.b.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", body, asUser(dispatchTestLogin))
	var refusal struct{ Code, Error string }
	if err := json.Unmarshal(answer.body, &refusal); err != nil {
		t.Errorf("decode the refused upload: %v: %s", err, answer.body)
	}
	t.Logf("HTTP upload result: status=%d code=%s history-unchanged=%t", answer.status, refusal.Code, stored() == before)
	if answer.status != http.StatusRequestEntityTooLarge || refusal.Code != "CAP_EXCEEDED" ||
		!strings.Contains(refusal.Error, fmt.Sprintf("past the %d items ygo decodes in one update", docs.MaxUpdateItems())) ||
		!strings.Contains(refusal.Error, "is open in another Dispatch process") ||
		!strings.Contains(refusal.Error, "Close it in every browser, then upload again after two minutes") {
		t.Errorf("upload through B with only C's browser: %s, want 413 CAP_EXCEEDED naming the remote browser and the close-then-upload advice", answer)
	}
	if after := stored(); after != before {
		t.Error("the refused HTTP upload changed stored updates, snapshots, versions, checkpoints, retired clients, or room head/generation/owner")
	}
	if after := pair.b.documentText(t, artifactID); after != beforeText {
		t.Errorf("the refused HTTP upload changed the stored text from %d bytes to %d bytes", len(beforeText), len(after))
	}
	requireFixture("after checking the HTTP upload's result and stored history")
	roomProofRequireUploadOwnerAnswer(t, tap, roombus.Query{Sender: bID, Room: artifactID, Kind: roombus.QueryHolds, Owner: aID, Fence: fence})
	for name, process := range map[string]*dispatchProcess{"A": pair.a, "B": pair.b} {
		if process.holdsRoom(t, artifactID) {
			t.Errorf("%s opened a resident room during the cold upload", name)
		}
	}
	roomProofRequireCompactionPending(t, pair.a, compacted)
	stopPresence()
	if err := testwait.Receive(t, "C's presence renewal to stop", presenceEnded); err != nil {
		t.Fatalf("C's only browser stopped announcing presence: %v", err)
	}
	t.Logf("upload through B refused by owner A's remote browser: rows=%d snapshots=%d head=%d generation=%d stored history and text unchanged", rows, snapshots, head, generation)
}

func roomProofRequireUploadOwnerAnswer(t *testing.T, tap *roomTap, want roombus.Query) {
	t.Helper()
	var request capturedRoomMessage
	var queryID string
	for _, message := range tap.captured(roomSubject(t, want.Owner, roombus.KindOwner)) {
		var query roombus.Query
		if err := json.Unmarshal(message.plain, &query); err != nil {
			t.Fatalf("decode the upload's owner question: %v", err)
		}
		id := query.ID
		query.ID = ""
		if query == want {
			request, queryID = message, id
			break
		}
	}
	if queryID == "" || request.Reply == "" {
		t.Fatalf("no reply subject for the upload's fenced owner question %+v", want)
	}
	keys := auth.SingleSigningKey(multiprocessSigningKey).Derive(roomKeysInfo)
	box, err := chacha20poly1305.NewX(keys[0])
	if err != nil {
		t.Fatalf("open the upload's owner reply with the fixture key: %v", err)
	}
	const stampSize = 1 + 8
	const headerSize = stampSize + chacha20poly1305.NonceSizeX
	tap.mu.Lock()
	defer tap.mu.Unlock()
	for _, message := range tap.wire {
		if message.Subject != request.Reply {
			continue
		}
		if len(message.Data) < headerSize+chacha20poly1305.Overhead || message.Data[0] != 1 {
			t.Fatalf("the upload's owner reply has no valid room seal: %d bytes", len(message.Data))
		}
		associated := append(append([]byte(nil), message.Data[:stampSize]...), message.Subject...)
		plain, err := box.Open(nil, message.Data[stampSize:headerSize], message.Data[headerSize:], associated)
		if err != nil {
			t.Fatalf("open the captured reply to the upload's owner question: %v", err)
		}
		var answer struct {
			roombus.Answer
			Refused bool `json:"refused"`
		}
		if err := json.Unmarshal(plain, &answer); err != nil {
			t.Fatalf("decode the upload's owner reply: %v", err)
		}
		if answer.ID != queryID || answer.Process != want.Owner || answer.Refused || answer.Holds || !answer.HearsRemote {
			t.Fatalf("owner answered the upload's fenced question with %+v, want owner %s at query %s to hear C without holding a room", answer, want.Owner, queryID)
		}
		return
	}
	t.Fatalf("no captured owner reply for the upload's fenced question %s on %s", queryID, request.Reply)
}

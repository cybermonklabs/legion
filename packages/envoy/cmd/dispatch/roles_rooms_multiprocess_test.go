//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestRoomSyncAndChangesReachRoomsOfEveryRole(t *testing.T) {
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	tap := tapRooms(t, pair)
	options := dispatchOptions{NATSURL: pair.nats, SigningKey: multiprocessSigningKey, SettleDelay: 10 * time.Minute}
	pair.a = startTaggedRole(t, pair.database, "room-sync-a", "api,rooms", options)
	pair.b = startTaggedRole(t, pair.database, "room-sync-b", "api,rooms", options)
	options.SettleDelay = resumingSettleDelay
	options.Env = map[string]string{"DISPATCH_TEST_LEASE_INTERVAL": "2s"}
	c := startTaggedRole(t, pair.database, "room-sync-c", "worker", options)
	a, b := pair.a, pair.b
	for _, p := range []*dispatchProcess{a, b, c} {
		p.waitHealthy(t)
	}
	aID, bID, cID := roleProcessID(t, a), roleProcessID(t, b), roleProcessID(t, c)
	members := map[string]int{
		store.ListenerApplicationPrefix + aID: 1,
		store.ListenerApplicationPrefix + bID: 1,
		store.ListenerApplicationPrefix + cID: 1,
	}
	waitUntil(t, 10*time.Second, "one room-sync listener connection for each of A, B and C", func() bool {
		connections := roleConnectionCounts(t, pair.database)
		maps.DeleteFunc(connections, func(name string, _ int) bool {
			return !strings.HasPrefix(name, store.ListenerApplicationPrefix)
		})
		return maps.Equal(connections, members)
	})
	for _, p := range []*dispatchProcess{a, b, c} {
		awaitOnTheRoomBus(t, pair, p, multiprocessSigningKey)
	}

	b.createProject(t, "SYNC", "Room sync across roles")
	_, artifact := b.createIssueIn(t, "SYNC", "Editors across roles", "Before the API edit.")
	editorB := b.openEditorAs(t, dispatchTestLogin, artifact, "Before the API edit.\n")
	var fence int64
	waitUntil(t, 10*time.Second, "B to own the document that its editor opened", func() bool {
		var owner string
		owner, fence = roomProofOwner(t, pair, artifact)
		return owner == bID
	})
	watchCtx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	rebuild := a.requestInBackground(http.MethodPost, rebuildPath(artifact), `{}`, asUser(dispatchTestLogin)).
		await(t, "A's rebuild query with an editor open on B", a)
	if rebuild.status != http.StatusConflict || rebuild.code() != "DOCUMENT_LIVE" ||
		!strings.Contains(string(rebuild.body), "is open in another Dispatch process") {
		t.Fatalf("rebuild on A answered %v, want 409 DOCUMENT_LIVE that says the document is open in another process, as B answers", rebuild)
	}
	requireOwnerAsked(t, tap, roombus.Query{Sender: aID, Room: artifact, Kind: roombus.QueryHolds, Owner: bID, Fence: fence})
	holds := map[string]bool{aID: false, bID: true, cID: false}
	requireRoomBusAnswers(t, watchCtx, pair, artifact, holds)
	cancel()

	edited := a.requestInBackground(http.MethodPost, editPath(artifact),
		editBody(t, "Before the API edit.", "After the API edit.", "", false), asUser(dispatchTestLogin)).
		await(t, "the API edit on A", a)
	if edited.status != http.StatusOK {
		t.Fatalf("API edit on A answered %v, want 200", edited)
	}
	if err := editorB.WaitForText(markdown, "After the API edit.\n", 10*time.Second); err != nil {
		t.Fatalf("the editor on B did not see A's API edit: %v", err)
	}
	editorA := a.openEditorAs(t, dispatchTestLogin, artifact, "After the API edit.\n")

	const question = "Can the worker finish this document?"
	ask, err := pmdoc.Parse(":::ask{urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	ask.Children[0].Attrs.BlockID = pmdoc.Attr[string]{}
	before := storedHead(t, pair, artifact)
	if err := rewriteDocument(editorA, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, ask.Children...)
		return nil
	}); err != nil {
		t.Fatalf("append the unstamped ask on A: %v", err)
	}
	if !peerHasUnstampedAsk(editorA, question) {
		t.Fatalf("A's editor did not hold the unstamped ask after appending it")
	}
	waitUntil(t, 10*time.Second, "B's editor to see the unstamped ask before settlement", func() bool {
		return peerHasUnstampedAsk(editorB, question)
	})
	ctx, stop := context.WithTimeout(testwait.Context(t), 20*time.Second)
	defer stop()
	waitUntil(t, 5*time.Second, "A's browser append to be durable before C resumes the settlement", func() bool {
		return storedHead(t, pair, artifact) > before
	})
	if tag, err := pair.database.Pool.Exec(ctx, `
		update doc_settlements_pending set marked_at = now() - interval '2 minutes'
		where artifact_id = $1 and (select max(version) from doc_updates where artifact_id = $1) > $2
	`, artifact, before); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the document's pending browser change: %s, %v", tag, err)
	}
	tap.await(t, "C's signal of the head that its settlement committed", roomSubject(t, artifact, roombus.KindSignal), func(message capturedRoomMessage) bool {
		signal := decodeRoomMessage[roombus.Signal](t, message.plain)
		return signal.Sender == cID && signal.Change == roombus.ChangeHead && int64(signal.Head) > before
	})
	waitUntil(t, 5*time.Second, "C to log the document's resumed settlement", func() bool {
		return c.loggedLine(logLine("dispatch: resumed owed document settlements", "documents", "1"))
	})
	var settled string
	waitUntil(t, 5*time.Second, "C to save the stamped Markdown and clear the pending settlement", func() bool {
		var owed bool
		if err := pair.database.Pool.QueryRow(ctx, `
			select coalesce((select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1), ''),
			       exists(select from doc_settlements_pending where artifact_id = $1)
		`, artifact).Scan(&settled, &owed); err != nil {
			t.Fatalf("read the worker's saved document version: %v", err)
		}
		return !owed && strings.Contains(settled, ":::ask{#") && strings.Contains(settled, question)
	})
	for _, tab := range []struct {
		name string
		peer *docstest.Peer
	}{{"A", editorA}, {"B", editorB}} {
		if err := tab.peer.WaitForText(markdown, settled, 10*time.Second); err != nil {
			t.Fatalf("the editor on %s did not see C's settled text: %v", tab.name, err)
		}
		pair.requireConnected(t, artifact, "the editor on "+tab.name, tab.peer, "after C's settlement")
	}
	a.awaitLinesQueuedSoFar(t)
	b.awaitLinesQueuedSoFar(t)
	c.Terminate(t)
	c.WaitExit(t, "SIGTERM")
	for _, p := range []*dispatchProcess{a, b, c} {
		for _, unanswered := range []string{
			"dispatch: ask the other processes about a document's rooms; its owner alone answers",
			"dispatch: judge a lost write with the room answers received before the owner's query ended",
		} {
			if lines := p.linesMatching(logLine(unanswered).at("WARNING")); len(lines) > 0 {
				t.Errorf("process %d logged missing room query answers:\n%s", p.Cmd.Process.Pid, rawLines(lines))
			}
		}
	}
}

func peerHasUnstampedAsk(peer *docstest.Peer, question string) bool {
	fragment := peer.Doc.GetXmlFragment("prosemirror")
	var tree *pmdoc.Node
	peer.Doc.Transact(func(txn *crdt.Transaction) {
		tree, _ = pmdoc.ReadInTransaction(txn, fragment)
	}, nil)
	if tree == nil {
		return false
	}
	var found bool
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type != "ask" {
			return true
		}
		if node.ID() != "" {
			return true
		}
		var text strings.Builder
		pmdoc.Walk(node, func(child *pmdoc.Node) bool {
			text.WriteString(child.Text)
			return true
		})
		if strings.Contains(text.String(), question) {
			found = true
			return false
		}
		return true
	})
	return found
}

func requireOwnerAsked(t *testing.T, tap *roomTap, want roombus.Query) {
	t.Helper()
	asked := tap.await(t, "the owner's answer to a question about the document's rooms", roomSubject(t, want.Owner, roombus.KindOwner), func(message capturedRoomMessage) bool {
		query := decodeRoomMessage[roombus.Query](t, message.plain)
		return query.Room == want.Room && query.Kind == want.Kind && len(tap.sent(message.Reply)) > 0
	})
	got := decodeRoomMessage[roombus.Query](t, asked.plain)
	want.ID = got.ID
	if got != want {
		t.Fatalf("the document's owner was asked %+v, want %+v", got, want)
	}
}

func requireRoomBusAnswers(t *testing.T, ctx context.Context, pair *dispatchPair, artifact string, want map[string]bool) {
	t.Helper()
	rooms := connectRoomBus(t, pair.nats, "asker", auth.SingleSigningKey(multiprocessSigningKey))
	defer rooms.Close()
	asker := roombus.New(roombus.Over(rooms), "asker", roombus.Options{})
	answers := make(map[string]bool, len(want))
	for process := range want {
		if err := asker.Ask(ctx, process, roombus.Query{Room: artifact, Kind: roombus.QueryHolds}, func(answer roombus.Answer) {
			if answer.Process == process {
				answers[process] = answer.Holds
			}
		}); err != nil {
			t.Fatalf("ask process %s on the room bus whether it holds %s: %v", process, artifact, err)
		}
	}
	if !maps.Equal(answers, want) {
		t.Fatalf("the processes answered on the room bus that they hold %s: %v, want %v", artifact, answers, want)
	}
}

//nolint:paralleltest // it runs before the package's parallel tests, so main's 60 s case cap measures its own processes and not its wait for the binary's Dispatch process slots.
func TestAKeyedWriteWhoseCommitFailsOnARolesProcessLeavesNoWriteAndNoMark(t *testing.T) {
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	a := startTaggedRole(t, database, "key-commit-a", "api,rooms", dispatchOptions{})
	a.waitHealthy(t)
	roleProcessID(t, a)
	a.createProject(t, "KEYMARK", "Keyed commit")

	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_keyed_issue_commit() returns trigger language plpgsql as $$
		begin
			if not exists (
				select from request_keys where idempotency_key = 'roles-commit' and committed_at is not null
			) then
				raise exception 'keyed issue reached commit before the mark' using errcode = 'RK001';
			end if;
			raise exception 'refused keyed issue at commit after the mark' using errcode = 'RK002';
		end $$;
		create constraint trigger refuse_keyed_issue_commit after insert on issues
			deferrable initially deferred for each row when (new.title = 'Commit with its key')
			execute function refuse_keyed_issue_commit();
	`); err != nil {
		t.Fatalf("install the deferred commit refusal: %v", err)
	}
	post := func() httpAnswer {
		t.Helper()
		return a.requestInBackground(http.MethodPost, "/api/v1/issues",
			`{"project":"KEYMARK","title":"Commit with its key","spec":"The keyed write.","force":true}`,
			asKeyed(dispatchTestLogin, "roles-commit")).await(t, "the keyed issue write on A", a)
	}
	if first := post(); first.status != http.StatusInternalServerError {
		t.Fatalf("A answered %v, want a 500 from the deferred constraint", first)
	}
	a.awaitLoggedLine(t, logLine("dispatch: API handler failed").at("ERROR"))
	if !a.loggedLine(logLineStarting("").at("ERROR").where("SQLSTATE RK002", func(line dispatchlog.Line) bool {
		return slices.Contains(sqlStateFields(line), "RK002")
	})) {
		t.Fatalf("A's 500 is not the trigger's refusal after the key's mark (RK002); RK001 is its refusal before the mark, and no SQLSTATE is another failure:\n%s", a.Output.String())
	}
	requireRows := func(wantIssues, wantKeys, wantMarks int) {
		t.Helper()
		var issues, keys, marks int
		if err := database.Pool.QueryRow(ctx, `
			select (select count(*) from issues where project_key = 'KEYMARK' and title = 'Commit with its key'),
			       count(*), count(committed_at)
			from request_keys where login = $1 and idempotency_key = 'roles-commit'
		`, dispatchTestLogin).Scan(&issues, &keys, &marks); err != nil {
			t.Fatalf("read the issue and its key: %v", err)
		}
		if issues != wantIssues || keys != wantKeys || marks != wantMarks {
			t.Fatalf("store holds %d issues, %d key rows, %d committed marks; want %d, %d, %d",
				issues, keys, marks, wantIssues, wantKeys, wantMarks)
		}
	}
	requireRows(0, 0, 0)
	if _, err := database.Pool.Exec(ctx, `drop trigger refuse_keyed_issue_commit on issues`); err != nil {
		t.Fatalf("drop the deferred commit refusal: %v", err)
	}
	created := post()
	if created.status != http.StatusCreated || created.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("repeat after dropping the trigger answered %v, want a fresh 201", created)
	}
	if replay := post(); replay.status != http.StatusCreated ||
		replay.header.Get(contracts.IdempotencyReplayedHeader) != "?1" || !bytes.Equal(replay.body, created.body) {
		t.Fatalf("repeat after the successful commit answered %v, want the same 201 replayed", replay)
	}
	requireRows(1, 1, 1)
}

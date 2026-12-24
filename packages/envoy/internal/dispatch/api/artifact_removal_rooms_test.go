package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

<<<<<<< ours
// Removing a document takes every lens on it to gone, and all that stands under each, in the
// transaction that deletes the document's row: a lens on a document that is no more would read
// live with nothing to stand on. On the settle rig, alice makes a document of the spec's issue by
// typing a title and writes nothing in it, invokes a trade-off analysis LD on it with one finding
// FD, and the second agent invokes a lens LH on FD, reserved for itself, which alice may not see.
// Her DELETE /api/v1/artifacts/{id} answers 204, and the row of each of LD, FD and LH reads gone,
// written by the transaction that deleted the document's row (each row's xmin is that
// transaction's). Her reads of LD, and the second agent's of LH, each answer what the read of a
// lens nobody wrote answers, 404 NOT_FOUND.
||||||| base
// Two document services run against one database, as two Dispatch processes do, and both hold a
// room of the same untouched document. The removal goes through the first of them, and both
// rooms close: the removal's own transaction announces it to every process
// (docs.AnnounceDocumentRemoved), so the second process closes its room of a row that has gone
// rather than keeping one whose next append would meet a foreign key that no longer resolves. A
// third process holding a room of a second untouched document while its notification hub is
// between connections closes it once its LISTEN stands again (docs.Service.recheckRemovedRooms,
// docs.roomCatchUps.sweep).
func TestARemovedDocumentsRoomClosesOnEveryProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	removingClock, holdingClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	handler, database, deps := newTestServer(t, testServerOptions{documentClock: removingClock})
	removing, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is %T, which holds no rooms to read", deps.Docs)
	}
	runDocumentRoomSync(t, database, removing)
	secondStore := storetest.SecondProcess(t, database)
	holding := docs.New(docs.Deps{Store: secondStore, Identity: headerIdentity(secondStore), Clock: holdingClock})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), holding) })
	runDocumentRoomSync(t, secondStore, holding)

	issue := createInteractionIssue(t, handler, "ROOM", "A document two processes hold", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Room notes")

	var versions int
	var written string
	if err := database.Pool.QueryRow(ctx, `
		select count(*)::int, coalesce(string_agg(coalesce(markdown, ''), ''), '')
		from artifact_versions where artifact_id = $1::uuid
	`, document.ID).Scan(&versions, &written); err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	if versions != 1 || written != "" {
		t.Fatalf("the document holds %d versions carrying %q; want the one empty version typing a title makes", versions, written)
	}

	secondServer := httptest.NewServer(http.HandlerFunc(holding.ServeHTTP))
	testcleanup.Add(t, secondServer.Close)
	connection, wsResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(secondServer.URL, "http")+"/ws/doc/"+document.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the second process: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	for _, process := range []struct {
		what    string
		service *docs.Service
		clock   *clocktest.Fake
	}{
		{what: "the removing process", service: removing, clock: removingClock},
		{what: "the second process", service: holding, clock: holdingClock},
	} {
		if text, err := process.service.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("%s reads the live document as %q, %v; want the empty document it was made as", process.what, text, err)
		}
		awaitSettledOn(t, fmt.Sprintf("%s to hold a room of %s, whose room the removal must close (the rooms it holds)", process.what, document.ID),
			func() ([]string, bool) {
				rooms := process.service.ResidentRooms()
				return rooms, slices.Contains(rooms, document.ID)
			}, process.clock)
	}

	removedDocument(t, handler, document.ID)

	testwait.Until(t, fmt.Sprintf("the second process to close its room of the removed document %s, whose next append "+
		"meets a foreign key that no longer resolves (the rooms it holds)", document.ID), func() ([]string, bool) {
		rooms := holding.ResidentRooms()
		return rooms, !slices.Contains(rooms, document.ID)
	})
	if rooms := removing.ResidentRooms(); slices.Contains(rooms, document.ID) {
		t.Fatalf("the removing process still holds the room of %s: %v", document.ID, rooms)
	}
	waitForDocumentConnectionClose(t, connection)
	settleArmed(t, "the settlements the two processes had armed at the removal to run", removingClock, holdingClock)
	if documentAppendCount(t, database, document.ID) > 0 ||
		slices.Contains(holding.ResidentRooms(), document.ID) ||
		slices.Contains(removing.ResidentRooms(), document.ID) {
		t.Fatalf("after the removal of %s the store holds %d appends of it, the second process the rooms %v and the removing process %v",
			document.ID, documentAppendCount(t, database, document.ID), holding.ResidentRooms(), removing.ResidentRooms())
	}
	assertNoRowNamesTheDocument(t, database, document.ID)

	untouched := emptyDocument(t, handler, issue.Key, "Notes a third process holds")
	thirdStore := storetest.SecondProcess(t, database)
	third := docs.New(docs.Deps{Store: thirdStore, Identity: headerIdentity(thirdStore), Settle: pastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), third) })
	through := make(chan struct{})
	var dials atomic.Int32
	dial := documentListenerDial(thirdStore, third)
	listening := runDocumentRoomSyncDialing(t, third, func(ctx context.Context) (*pgx.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("the listener hub has no connection")
		}
		select {
		case <-through:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx)
	})

	thirdServer := httptest.NewServer(http.HandlerFunc(third.ServeHTTP))
	testcleanup.Add(t, thirdServer.Close)
	thirdConnection, thirdResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(thirdServer.URL, "http")+"/ws/doc/"+untouched.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the third process: response=%#v err=%v", thirdResponse, err)
	}
	testcleanup.Add(t, func() { _ = thirdConnection.Close() })
	if text, err := third.Text(ctx, untouched.ID); err != nil || text != "" {
		t.Fatalf("the third process reads the live document as %q, %v; want the empty document it was made as", text, err)
	}
	testwait.Until(t, fmt.Sprintf("the third process to hold a room of %s, whose room the removal must close (the rooms it holds)", untouched.ID),
		func() ([]string, bool) {
			rooms := third.ResidentRooms()
			return rooms, slices.Contains(rooms, untouched.ID)
		})

	removedDocument(t, handler, untouched.ID)

	close(through)
	testwait.Receive(t, "the third process's listener hub to listen after the test let its dial through", listening)
	testwait.Until(t, fmt.Sprintf("the third process, whose hub was between connections when %s was removed, to close "+
		"its room of it once its LISTEN stood again (the rooms it holds)", untouched.ID), func() ([]string, bool) {
		rooms := third.ResidentRooms()
		return rooms, !slices.Contains(rooms, untouched.ID)
	})
	assertNoRowNamesTheDocument(t, database, untouched.ID)
}

// Removing a document takes every lens on it to gone, and all that stands under each, in the
// transaction that deletes the document's row: a lens on a document that is no more would read
// live with nothing to stand on. On the settle rig, alice makes a document of the spec's issue by
// typing a title and writes nothing in it, invokes a trade-off analysis LD on it with one finding
// FD, and the second agent invokes a lens LH on FD, reserved for itself, which alice may not see.
// Her DELETE /api/v1/artifacts/{id} answers 204, and the row of each of LD, FD and LH reads gone,
// written by the transaction that deleted the document's row (each row's xmin is that
// transaction's). Her reads of LD, and the second agent's of LH, each answer what the read of a
// lens nobody wrote answers, 404 NOT_FOUND.
=======
func TestARemovedDocumentsRoomClosesOnEveryProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	removingClock, holdingClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	handler, database, deps := newTestServer(t, testServerOptions{documentClock: removingClock})
	removing, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the test server's document service is %T, which holds no rooms to read", deps.Docs)
	}
	runDocumentRoomSync(t, database, removing)
	secondStore := storetest.SecondProcess(t, database)
	holding := docs.New(docs.Deps{Store: secondStore, Identity: headerIdentity(secondStore), Clock: holdingClock})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), holding) })
	runDocumentRoomSync(t, secondStore, holding)

	issue := createInteractionIssue(t, handler, "ROOM", "A document two processes hold", "# Spec\n")
	document := emptyDocument(t, handler, issue.Key, "Room notes")

	var versions int
	var written string
	if err := database.Pool.QueryRow(ctx, `
		select count(*)::int, coalesce(string_agg(coalesce(markdown, ''), ''), '')
		from artifact_versions where artifact_id = $1::uuid
	`, document.ID).Scan(&versions, &written); err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	if versions != 1 || written != "" {
		t.Fatalf("the document holds %d versions carrying %q; want the one empty version typing a title makes", versions, written)
	}

	secondServer := httptest.NewServer(http.HandlerFunc(holding.ServeHTTP))
	testcleanup.Add(t, secondServer.Close)
	connection, wsResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(secondServer.URL, "http")+"/ws/doc/"+document.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the second process: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	for _, process := range []struct {
		what    string
		service *docs.Service
		clock   *clocktest.Fake
	}{
		{what: "the removing process", service: removing, clock: removingClock},
		{what: "the second process", service: holding, clock: holdingClock},
	} {
		if text, err := process.service.Text(ctx, document.ID); err != nil || text != "" {
			t.Fatalf("%s reads the live document as %q, %v; want the empty document it was made as", process.what, text, err)
		}
		awaitSettledOn(t, fmt.Sprintf("%s to hold a room of %s, whose room the removal must close (the rooms it holds)", process.what, document.ID),
			func() ([]string, bool) {
				rooms := process.service.ResidentRooms()
				return rooms, slices.Contains(rooms, document.ID)
			}, process.clock)
	}

	removedDocument(t, handler, document.ID)

	testwait.Until(t, fmt.Sprintf("the second process to close its room of the removed document %s, whose next append "+
		"meets a foreign key that no longer resolves (the rooms it holds)", document.ID), func() ([]string, bool) {
		rooms := holding.ResidentRooms()
		return rooms, !slices.Contains(rooms, document.ID)
	})
	if rooms := removing.ResidentRooms(); slices.Contains(rooms, document.ID) {
		t.Fatalf("the removing process still holds the room of %s: %v", document.ID, rooms)
	}
	waitForDocumentConnectionClose(t, connection)
	settleArmed(t, "the settlements the two processes had armed at the removal to run", removingClock, holdingClock)
	if documentAppendCount(t, database, document.ID) > 0 ||
		slices.Contains(holding.ResidentRooms(), document.ID) ||
		slices.Contains(removing.ResidentRooms(), document.ID) {
		t.Fatalf("after the removal of %s the store holds %d appends of it, the second process the rooms %v and the removing process %v",
			document.ID, documentAppendCount(t, database, document.ID), holding.ResidentRooms(), removing.ResidentRooms())
	}
	assertNoRowNamesTheDocument(t, database, document.ID)

	untouched := emptyDocument(t, handler, issue.Key, "Notes a third process holds")
	thirdStore := storetest.SecondProcess(t, database)
	third := docs.New(docs.Deps{Store: thirdStore, Identity: headerIdentity(thirdStore), Settle: pastTheRun})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), third) })
	through := make(chan struct{})
	var dials atomic.Int32
	dial := documentListenerDial(thirdStore, third)
	listening := runDocumentRoomSyncDialing(t, third, func(ctx context.Context) (*pgx.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, errors.New("the listener hub has no connection")
		}
		select {
		case <-through:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return dial(ctx)
	})

	thirdServer := httptest.NewServer(http.HandlerFunc(third.ServeHTTP))
	testcleanup.Add(t, thirdServer.Close)
	thirdConnection, thirdResponse, err := dialLive(t, gws.DefaultDialer,
		"ws"+strings.TrimPrefix(thirdServer.URL, "http")+"/ws/doc/"+untouched.ID,
		http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the document on the third process: response=%#v err=%v", thirdResponse, err)
	}
	testcleanup.Add(t, func() { _ = thirdConnection.Close() })
	if text, err := third.Text(ctx, untouched.ID); err != nil || text != "" {
		t.Fatalf("the third process reads the live document as %q, %v; want the empty document it was made as", text, err)
	}
	testwait.Until(t, fmt.Sprintf("the third process to hold a room of %s, whose room the removal must close (the rooms it holds)", untouched.ID),
		func() ([]string, bool) {
			rooms := third.ResidentRooms()
			return rooms, slices.Contains(rooms, untouched.ID)
		})

	removedDocument(t, handler, untouched.ID)

	close(through)
	testwait.Receive(t, "the third process's listener hub to listen after the test let its dial through", listening)
	testwait.Until(t, fmt.Sprintf("the third process, whose hub was between connections when %s was removed, to close "+
		"its room of it once its LISTEN stood again (the rooms it holds)", untouched.ID), func() ([]string, bool) {
		rooms := third.ResidentRooms()
		return rooms, !slices.Contains(rooms, untouched.ID)
	})
	assertNoRowNamesTheDocument(t, database, untouched.ID)
}

>>>>>>> theirs
func TestRemovingADocumentTakesEveryLensOnItGone(t *testing.T) {
	t.Parallel()
	settle := newSettleRig(t)
	document := emptyDocument(t, settle.handler, settle.issue.Key, "Notes nobody wrote.md")
	address := "dispatch://" + settle.issue.Key + "/artifact/" + document.Slug
	ld := settle.invoke(t, "alice's trade-off analysis LD on the document", settle.asAlice, map[string]any{
		"on": address, "kind": "trade-off", "findings": []string{"FD, the one finding of LD."},
	})
	fd := ld.Findings[0]
	lh := settle.invoke(t, "the second agent's lens LH on FD", settle.asSecond, map[string]any{
		"on": fd.Address, "kind": "trade-off", "visibility": graphstore.VisibilityAuthor,
	})

	removedDocument(t, settle.handler, document.ID)
	for _, node := range []string{ld.Address, fd.Address, lh.Address} {
		if state := storedNodeOf(t, settle.database, node).State; state != graphstore.StateGone {
			t.Errorf("after DELETE /api/v1/artifacts/%s, %s reads %s, want gone with the document it stood on", document.ID, node, state)
		}
	}
	requireReadsAsALensNobodyWrote(t, func(read, status, login string) string {
		return fmt.Sprintf("after DELETE /api/v1/artifacts/%s, %s answers %s to %s, want 404 NOT_FOUND as for a lens nobody wrote",
			document.ID, read, status, login)
	}, lensReader{"alice", settle.asAlice, ld}, lensReader{"the second agent", settle.asSecond, lh})
}

func TestARemovalLeavesNoMeaningVectorCopyOfTheDocumentsWindows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		disable         bool
		windows, copies int
	}{
		{name: "the removal", windows: 0, copies: 0},
		{name: "the removal with meaning_vectors_delete disabled", disable: true, windows: 0, copies: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			handler, database, _ := newTestServer(t, testServerOptions{settle: pastTheRun})
			issue := createInteractionIssue(t, handler, "MEAN", "Windows of a removed document", "# Spec\n")
			document := emptyDocument(t, handler, issue.Key, "Windowed notes")
			seedExec(t, database, "two embedded windows of the document", `
				insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				select 'document_block', $1 || '#b' || g, 'text ' || g, 'h' || g, 'h' || g,
				       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
				  from generate_series(1, 2) g
			`, document.ID)
			held := func() (windows, copies int) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `
					select (select count(*)::int from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1),
					       (select count(*)::int from meaning_vectors where kind = 'document_block' and owner_id = $1)
				`, document.ID).Scan(&windows, &copies); err != nil {
					t.Fatalf("count the windows and copies of %s: %v", document.ID, err)
				}
				return windows, copies
			}
			if windows, copies := held(); windows != 2 || copies != 2 {
				t.Fatalf("before the removal %s holds %d windows and %d meaning_vectors copies, want 2 and 2", document.ID, windows, copies)
			}
			if row.disable {
				seedExec(t, database, "meaning_vectors_delete disabled", `alter table embeddings disable trigger meaning_vectors_delete`)
			}

			removedDocument(t, handler, document.ID)

			if windows, copies := held(); windows != row.windows || copies != row.copies {
				t.Fatalf("after %s %s holds %d windows and %d meaning_vectors copies, want %d and %d",
					row.name, document.ID, windows, copies, row.windows, row.copies)
			}
		})
	}
}

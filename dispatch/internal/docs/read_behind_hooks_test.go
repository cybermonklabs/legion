//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/goroutinetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestAReadBehindTheHeadSurvivesARebuild(t *testing.T) {
	t.Parallel()
	replace := func(t *testing.T, database *store.Store, artifactID string) {
		t.Helper()
		replaceStoredHistory(t, database, artifactID, "The rebuilt text.\n")
		storeParagraph(t, database, artifactID, 701, "The first row after the rebuild.")
		storeParagraph(t, database, artifactID, 702, "The second row after the rebuild.")
	}
	t.Run("of a room that held text", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "rebuilt")
		history := newProofHistory(t, 703)
		appendUpdates(t, NewPgVersioned(database), artifactID, history.write("An old text.\n"))
		reader := newBehindReader(t, database)
		reader.open(t, artifactID)
		appendUpdates(t, NewPgVersioned(database), artifactID, history.write("An old text.\n\nAnd its end.\n"))
		reader.beforeRowsBehindRead = func(string) { replace(t, database, artifactID) }
		if text := reader.requireReadsTheStore(t, database, artifactID, 1); strings.Contains(text, "old text") {
			t.Fatalf("the read = %q, want only the new text", text)
		}
	})
	t.Run("of a room that opened empty and takes its first write late", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "opened empty")
		reader := newBehindReader(t, database)
		reader.open(t, artifactID)
		publish := holdPublish(t, reader.Service, artifactID)
		written := make(chan error, 1)
		go func() {
			_, err := joinedReplaceText(reader.Service, artifactID, "A first write.\n", model.Actor{Kind: "user", ID: "alice"})
			written <- err
		}()
		testwait.Receive(t, "the room's first write to commit", publish.committed)
		storeParagraph(t, database, artifactID, 704, "From the other process.")
		reader.beforeBehindCopy = func(string) {
			replace(t, database, artifactID)
			publish.release()
			if err := testwait.Receive(t, "the room's first write to publish", written); err != nil {
				t.Errorf("the room's first write: %v", err)
			}
		}
		if text := reader.requireReadsTheStore(t, database, artifactID, 1); strings.Contains(text, "A first write.") {
			t.Fatalf("the read = %q, want only the new text", text)
		}
	})
}

func TestAReadBehindTheHeadLeavesOutAnEditWhoseCommitFailed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "a failed commit")
	reader := newBehindReader(t, database)
	reader.openOneRowBehind(t, database, artifactID, 706)
	live := reader.srv.GetDoc(artifactID)
	evicting, releaseEviction := holdFailedEviction(t, reader.Service, artifactID)
	testcleanup.Add(t, releaseEviction)
	reader.beforeBehindCopy = func(string) {
		failure := armCommitFailure(t, database, artifactID)
		typeInRoom(t, reader.Service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, appendBlocks(t, "Never stored.\n"))
		failure.failTheWaitingCommit(t)
		testwait.Receive(t, "the room of the failed commit to reach its eviction", evicting)
		failure.disarm(t)
		storeParagraph(t, database, artifactID, 707, "Stored after the failure.")
	}
	text := reader.requireReadsTheStore(t, database, artifactID, 1)
	requireLeftOut(t, live, text, "Stored after the failure.", "Never stored.")
}

func requireLeftOut(t *testing.T, live *crdt.Doc, text, stored, failed string) {
	t.Helper()
	if !strings.Contains(text, stored) || strings.Contains(text, failed) {
		t.Errorf("the read = %q, want the row stored after the failure and not the edit that failed before it", text)
	}
	if held := failedRoomMarkdown(t, live); !strings.Contains(held, failed) {
		t.Fatalf("the failed room = %q, without the edit that failed, so nothing here is tested", held)
	}
}

func foldPastRoom(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if deleted, err := NewPgVersioned(database).Compact(context.Background(), artifactID, 1); err != nil || deleted == 0 {
		t.Fatalf("fold the stored history past the room = %d, %v; want rows folded, so that the read loads the whole document", deleted, err)
	}
}

func TestAReadShowsNoEditThatFailedDuringItsLoad(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]bool{"its commit fails": true, "its commit lands": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "failing during a load")
			reader := newBehindReader(t, database)
			reader.openOneRowBehind(t, database, artifactID, 731)
			foldPastRoom(t, database, artifactID)
			live := reader.srv.GetDoc(artifactID)
			evicting, releaseEviction := holdFailedEviction(t, reader.Service, artifactID)
			testcleanup.Add(t, releaseEviction)
			failure := armCommitFailure(t, database, artifactID)
			unlock := holdDocumentLock(t, database, artifactID)
			typeInRoom(t, reader.Service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, appendBlocks(t, "From the page.\n"))
			during := func() {
				unlock()
				if refused {
					failure.failTheWaitingCommit(t)
					testwait.Receive(t, "the room of the failed commit to reach its eviction", evicting)
				} else {
					failure.awaitWaitingCommit(t)
					failure.freeLock(t)
				}
				failure.disarm(t)
				storeParagraph(t, database, artifactID, 732, "Stored during the load.")
			}
			reader.loads.beforeLoad.Store(&during)
			text := reader.requireReadsTheStore(t, database, artifactID, 1)
			if refused {
				requireLeftOut(t, live, text, "Stored during the load.", "From the page.")
			} else if !strings.Contains(text, "Stored during the load.") || !strings.Contains(text, "From the page.") {
				t.Errorf("the read = %q, want the page's edit and the row stored after it", text)
			}
		})
	}
}

func TestAReadWaitsForTheCommitOfAnEditThatItCopied(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ refused, whole bool }{
		"a commit that the database refuses":                     {refused: true},
		"a commit that lands":                                    {},
		"a commit that the database refuses, after a whole load": {refused: true, whole: true},
		"a commit that lands, after a whole load":                {whole: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "a commit under way")
			reader := newBehindReader(t, database)
			reader.openOneRowBehind(t, database, artifactID, 733)
			wantLoads := int64(0)
			if row.whole {
				foldPastRoom(t, database, artifactID)
				wantLoads = 1
			}
			cursor, loads := reader.cursorOf(reader.srv.GetDoc(artifactID)), reader.loads.loads.Load()
			hold, copying, letCopy := holdFirst(t, artifactID)
			reader.beforeBehindCopy = hold

			type answer struct {
				text string
				err  error
			}
			answers := make(chan answer, 1)
			go func() {
				text, err := reader.Text(testwait.Context(t), artifactID)
				answers <- answer{text, err}
			}()
			testwait.Receive(t, "the read to reach its copy of the room", copying)
			failure := armCommitFailure(t, database, artifactID)
			typeInRoom(t, reader.Service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, appendBlocks(t, "From the page.\n"))
			failure.awaitWaitingCommit(t)
			letCopy()
			testwait.Eventually(t, "the read to wait for the commit, or to answer without it", func() bool {
				return cursor.resolutionWaiters() > 0 || len(answers) > 0
			})
			if loaded := reader.loads.loads.Load() - loads; loaded != wantLoads {
				t.Errorf("the read loaded the whole document %d times before the commit ended, want %d", loaded, wantLoads)
			}
			if row.refused {
				failure.failTheWaitingCommit(t)
			} else {
				failure.freeLock(t)
			}
			got := testwait.Receive(t, "the read to answer", answers)
			if got.err != nil || !strings.Contains(got.text, "Two.") || strings.Contains(got.text, "From the page.") == row.refused {
				t.Errorf("the read = %q, %v; want the newest row, and the page's edit only where its commit lands", got.text, got.err)
			}
		})
	}
}

func TestAReadWaitsForTheCommitOfTheBlockIDsThatItCopied(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]bool{"a commit that the database refuses": true, "a commit that lands": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "block ids under way")
			appendUpdates(t, NewPgVersioned(database), artifactID, newProofHistory(t, 736).write("One.\n"))
			storeParagraph(t, database, artifactID, 737, "Typed in a browser.")
			reader := newBehindReader(t, database)
			reader.open(t, artifactID)
			live := reader.srv.GetDoc(artifactID)
			cursor := reader.cursorOf(live)
			failure := armCommitFailure(t, database, artifactID)
			saved := make(chan settleOutcome, 1)
			go func() { saved <- settleAtOnce(context.Background(), reader.Service, artifactID) }()
			failure.awaitWaitingCommit(t)

			type answer struct {
				tree *pmdoc.Node
				err  error
			}
			answers := make(chan answer, 1)
			go func() {
				tree, err := reader.treeBehindHead(testwait.Context(t), artifactID, live)
				answers <- answer{tree, err}
			}()
			testwait.Eventually(t, "the read to wait for the commit, or to answer without it", func() bool {
				return cursor.resolutionWaiters() > 0 || len(answers) > 0
			})
			if refused {
				failure.failTheWaitingCommit(t)
			} else {
				failure.freeLock(t)
			}
			got := testwait.Receive(t, "the read to answer", answers)
			if outcome := testwait.Receive(t, "the save of the block ids to end", saved); (outcome.err != nil) != refused {
				t.Fatalf("the save that gives the blocks their ids = %v, want an error: %t", outcome.err, refused)
			}
			if got.err != nil {
				t.Fatalf("read the document while it is given block ids: %v", got.err)
			}
			if lacks := pmdoc.BlockIDRepairCount(got.tree); (lacks > 0) != refused {
				t.Errorf("%d blocks of the read have no id; want the new ids only where their commit lands", lacks)
			}
		})
	}
}

func TestAReadBehindTheHeadShowsNoVersionWithoutTheOneBeforeIt(t *testing.T) {
	t.Parallel()
	for name, beforeRows := range map[string]bool{"stored before the read has its rows": true, "stored once the read has its rows": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "two servers")
			reader := newBehindReader(t, database)
			reader.openOneRowBehind(t, database, artifactID, 734)
			storeBoth := func(string) {
				storeParagraph(t, database, artifactID, 735, "Three, from the other process.")
				typeInRoom(t, reader.Service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, appendBlocks(t, "Four, from the page.\n"))
				waitForLandedAppends(t, reader.Service, artifactID)
			}
			if beforeRows {
				reader.beforeRowsBehindRead = storeBoth
			} else {
				reader.beforeRowsBehindDecode = storeBoth
			}
			text, err := reader.Text(testwait.Context(t), artifactID)
			if err != nil {
				t.Fatalf("read the room behind the head: %v", err)
			}
			three, four := strings.Contains(text, "Three,"), strings.Contains(text, "Four,")
			if !strings.Contains(text, "Two.") || (four && !three) || (beforeRows && !four) {
				t.Errorf("the read = %q, want each version up to the last that it shows, and every version that was stored before its rows were read", text)
			}
			if head := storedHead(t, database, artifactID); head != 4 {
				t.Fatalf("the document's head is %d, want 4: one version of each server on the two before", head)
			}
		})
	}
}

func TestAReadBehindTheHeadLeavesOutAnEditThatIsBeingRefused(t *testing.T) {
	t.Parallel()
	for name, replaced := range map[string]bool{"of a room that only stands behind": false, "of a room whose history was replaced": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "refusing")
			history := newProofHistory(t, 723)
			appendUpdates(t, NewPgVersioned(database), artifactID, history.write("One.\n"))
			reader := newBehindReader(t, database)
			var revoked atomic.Bool
			refusing, rolledBack := make(chan struct{}, 1), make(chan struct{})
			reader.loads.VersionedStore.(*PgVersioned).beforeAppendRollback = func(string, *pgxpool.Conn) {
				if !revoked.Load() {
					return
				}
				select {
				case refusing <- struct{}{}:
				default:
				}
				<-rolledBack
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				check := func(context.Context, store.Queryer, string) (bool, error) { return !revoked.Load(), nil }
				reader.ServeHTTP(w, r.WithContext(WithDecidedSocketCaller(r.Context(), PersonCaller("alice"), check)))
			}))
			testcleanup.Add(t, server.Close)
			writer := mustDialPage(t, server.URL, artifactID, countFreePage())
			testcleanup.Add(t, func() { close(rolledBack) })
			requireTokenWritable(t, writer, artifactID, "before the writer's access is revoked")
			waitForLandedAppends(t, reader.Service, artifactID)
			appendUpdates(t, NewPgVersioned(database), artifactID, history.write("One.\n\nTwo.\n"))

			refuse := func(string) {
				revoked.Store(true)
				sendUpdate(t, writer, artifactID, typedParagraph(t, "Refused."))
				testwait.Receive(t, "the append of the refused edit to wait for its rollback", refusing)
			}
			if replaced {
				reader.beforeRowsBehindRead = func(room string) {
					replaceStoredHistory(t, database, room, "The rebuilt text.\n")
					storeParagraph(t, database, room, 724, "The first row after the rebuild.")
					storeParagraph(t, database, room, 725, "The second row after the rebuild.")
					refuse(room)
				}
			} else {
				reader.beforeBehindCopy = refuse
			}
			reader.requireReadsTheStore(t, database, artifactID, 1)
			if live := reader.srv.GetDoc(artifactID); live == nil || len(reader.unstoredSnapshot(artifactID, live)) == 0 {
				t.Fatal("the room lists no pending edit, so nothing here is tested")
			}
		})
	}
}

func TestAReadBehindAnElementOfANewerBuildIsRefusedAsALoadIs(t *testing.T) {
	t.Parallel()
	writer, artifactID := newTestService(t)
	writer.settle = time.Hour
	seedServiceText(t, writer, artifactID, "before")
	behind, cold := newBehindReader(t, writer.store), newBehindReader(t, writer.store)
	behind.open(t, artifactID)
	if err := writer.InjectUnknownElementForTest(context.Background(), artifactID); err != nil {
		t.Fatalf("write an element that only a newer build knows: %v", err)
	}
	waitForPersistedUpdates(t, writer, artifactID, 2)
	if !roomBehind(t, behind.Service, artifactID) {
		t.Fatal("the reader's room stands at the head, so nothing here is tested")
	}
	opened := behind.loads.loads.Load()
	for name, reader := range map[string]behindReader{"a room that lacks the element": behind, "a whole load": cold} {
		text, _, blocks, err := reader.TextWithTokenAndBlocks(context.Background(), artifactID)
		if !errors.Is(err, ErrDocNewerContent) || text != "" || len(blocks) != 0 {
			t.Errorf("the read through %s = %q with %d blocks, %v; want %v and no text", name, text, len(blocks), err, ErrDocNewerContent)
		}
	}
	if loads := behind.loads.loads.Load() - opened; loads != 0 {
		t.Errorf("the read of the room that lacks the element loaded the whole document %d times, want 0", loads)
	}
}

func TestReadsBehindTheHeadDecodeAFewAtATimeAndHoldNoConnection(t *testing.T) {
	t.Parallel()
	for name, options := range map[string][]store.OpenOption{
		"on a pool of the default size":  nil,
		"on a pool of the smallest size": {store.WithPoolBudget(store.MinBudget())},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			second, err := store.Open(context.Background(), database.Pool.Config().ConnString(), options...)
			if err != nil {
				t.Fatalf("open the reader's store: %v", err)
			}
			testcleanup.Add(t, second.Pool.Close)
			requireReadsBehindDecodeAFewAtATime(t, database, newBehindReaderOn(t, second), int(second.Pool.Sizes().DocumentChecks))
		})
	}
}

func requireReadsBehindDecodeAFewAtATime(t *testing.T, database *store.Store, reader behindReader, connections int) {
	t.Helper()
	writer := NewPgVersioned(database)
	current := createDocument(t, database, "current")
	appendUpdates(t, writer, current, newProofHistory(t, 801).write("A room at the head.\n"))
	reader.open(t, current)
	cached := createDocument(t, database, "cached")
	appendUpdates(t, writer, cached, newProofHistory(t, 802).write("A cached document.\n"))
	documentText(t, reader.Service, cached)
	behind := make([]string, connections+1)
	for index := range behind {
		behind[index] = createDocument(t, database, fmt.Sprintf("behind %d", index))
		reader.openOneRowBehind(t, database, behind[index], crdt.ClientID(810+index))
	}
	decoding, released := make(chan string, 2*len(behind)), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	reader.beforeRowsBehindDecode = func(room string) {
		decoding <- room
		<-released
	}
	read := func(ctx context.Context, artifactID string) error {
		text, err := reader.Text(ctx, artifactID)
		if err == nil && !strings.Contains(text, "Two.") {
			err = fmt.Errorf("the read of a room behind the head = %q, want its newest row", text)
		}
		return err
	}
	first, last := behind[:len(behind)-1], behind[len(behind)-1]
	answers := make(chan error, len(first))
	for _, artifactID := range first {
		go func() { answers <- read(context.Background(), artifactID) }()
	}
	for range first {
		testwait.Receive(t, "a read of a room behind the head to have its rows", decoding)
	}
	checks, err := reader.store.Pool.DocumentChecks()
	if err != nil {
		t.Fatalf("open the pool of the document checks: %v", err)
	}
	if held := checks.Stat().AcquiredConns(); held != 0 {
		t.Errorf("reads that have their rows hold %d connections of the document checks, want none", held)
	}

	waiting, stop := context.WithCancel(context.Background())
	defer stop()
	started, ended := make(chan uint64, 1), make(chan error, 1)
	go func() {
		started <- goroutinetest.ID()
		ended <- read(waiting, last)
	}()
	id := testwait.Receive(t, "one more read to start", started)
	testwait.Eventually(t, "one more read to wait for its turn to decode", func() bool {
		trace, _ := goroutinetest.Trace(id)
		frames := strings.SplitN(trace, "\n", 3)
		return len(frames) == 3 && strings.Contains(frames[1], ").treeOfRoomAndRows(")
	})
	for artifactID, want := range map[string]string{current: "A room at the head.", cached: "A cached document."} {
		if text, err := reader.Text(testwait.Context(t), artifactID); err != nil || !strings.Contains(text, want) {
			t.Errorf("a read beside the held decodes = %q, %v; want %q", text, err, want)
		}
	}
	stop()
	if err := testwait.Receive(t, "the waiting read to end with its context", ended); !errors.Is(err, context.Canceled) {
		t.Errorf("a read that waited for its turn ended with %v, want its context's end", err)
	}
	if more := len(decoding); more != 0 {
		t.Errorf("%d more reads reached their decode beside %d others, want none", more, len(first))
	}
	release()
	for range first {
		if err := testwait.Receive(t, "a read of a room behind the head", answers); err != nil {
			t.Error(err)
		}
	}
	if err := read(context.Background(), last); err != nil {
		t.Errorf("a read once the others gave their turns back: %v", err)
	}
}

func TestAReadBehindTheHeadThatFailsGivesItsTurnBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "failing")
	reader := newBehindReader(t, database)
	reader.openOneRowBehind(t, database, artifactID, 851)
	rename := func(from, to string) {
		if _, err := database.Pool.Exec(context.Background(), "alter table "+from+" rename to "+to); err != nil {
			t.Fatalf("rename %s: %v", from, err)
		}
	}
	for range store.DocumentChecksPoolSize {
		reader.beforeRowsBehindRead = func(string) { rename("doc_guarded_ranges", "doc_guarded_ranges_away") }
		if _, err := reader.Text(testwait.Context(t), artifactID); !errors.Is(err, ErrServiceUnavailable) {
			t.Fatalf("a read whose fetch the database refused ended with %v, want %v", err, ErrServiceUnavailable)
		}
		rename("doc_guarded_ranges_away", "doc_guarded_ranges")

		canceled, cancel := context.WithCancel(testwait.Context(t))
		reader.beforeRowsBehindRead = func(string) { cancel() }
		if _, err := reader.Text(canceled, artifactID); !errors.Is(err, context.Canceled) {
			t.Fatalf("a read whose context ended before its fetch ended with %v, want %v", err, context.Canceled)
		}
	}
	reader.beforeRowsBehindRead = nil
	if text, err := reader.Text(testwait.Context(t), artifactID); err != nil || !strings.Contains(text, "Two.") {
		t.Fatalf("a read after the failed ones = %q, %v; want the newest row", text, err)
	}
}

//nolint:paralleltest // it writes the package variable coldReadTimeout.
func TestAWriteMayWaitForAReadBehindTheHeadUntilTheLimitOfALoad(t *testing.T) {
	const bound = 400 * time.Millisecond
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "behind")
	reader := newBehindReaderOn(t, storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "400"
	}))
	reader.hooks = newTestHooks()
	reader.openOneRowBehind(t, database, artifactID, 741)
	usual := coldReadTimeout
	testcleanup.Add(t, func() { coldReadTimeout = usual })
	coldReadTimeout = 2 * bound
	requirePassesItsLimit := func(read string) {
		t.Helper()
		if err := joinedWrite(reader.Service, func(ctx context.Context) error {
			limited, stop := context.WithTimeout(ctx, 10*bound)
			defer stop()
			if _, err := reader.Text(limited, artifactID); !errors.Is(err, ErrServiceUnavailable) || errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s past the limit of a load = %v, want ErrServiceUnavailable and not the deadline of the load", read, err)
			}
			return requireIdleBound(ctx, "400ms")
		}); err != nil {
			t.Errorf("the write after %s passed its limit: %v", read, err)
		}
		if failures := requireRoomCounters(t, reader.Service, artifactID).RoomFailures; failures != 0 {
			t.Errorf("%s that passed its limit failed the document's room", read)
		}
	}
	reader.beforeRowsBehindDecode = func(string) {
		testwait.Span(t, coldReadTimeout, "the read must pass the limit of a load, whose context ends on the real clock")
	}
	requirePassesItsLimit("a read that has its rows")
	reader.beforeRowsBehindDecode = nil

	for range cap(reader.readsBehind) {
		reader.readsBehind <- struct{}{}
	}
	release := sync.OnceFunc(func() {
		for range cap(reader.readsBehind) {
			<-reader.readsBehind
		}
	})
	testcleanup.Add(t, release)
	requirePassesItsLimit("a read that waits for its turn")

	coldReadTimeout = usual
	wrote := make(chan error, 1)
	go func() {
		wrote <- joinedWrite(reader.Service, func(ctx context.Context) error {
			text, err := reader.Text(ctx, artifactID)
			if err == nil && !strings.Contains(text, "Two.") {
				err = fmt.Errorf("the read = %q, want its newest row", text)
			}
			return errors.Join(err, requireIdleBound(ctx, "400ms"))
		})
	}()
	testwait.Quiet(t, "the write's end", wrote, 3*bound, "the wait is the read behind the head that the write sits idle for")
	release()
	if err := testwait.Receive(t, "the write to end once its read has its turn", wrote); err != nil {
		t.Fatalf("the write behind a read that waited %s for its turn: %v, want it to wait", 3*bound, err)
	}
}

func TestAReadBesideAnUnpublishedWriteShowsBothCommits(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	const held, other = "Second, committed and not yet in the room.", "Third, from the other process."
	room := pair.reader.srv.GetDoc(pair.artifactID)
	cursor := pair.reader.cursorOf(room)
	before := cursor.heldThrough()
	publish := holdPublish(t, pair.reader, pair.artifactID)
	written := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(pair.reader, pair.artifactID, []model.EditOp{
			{Op: "replace", Find: "Second.", With: held},
		}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
		written <- err
	}()
	testwait.Receive(t, "the reader's own write to commit", publish.committed)
	if cursor.heldThrough() == before {
		t.Fatalf("the room's cursor stands at %d after the reader's own commit, as before it, so nothing here is tested", before)
	}
	pair.gate.hold()
	storeParagraph(t, pair.database, pair.artifactID, 601, other)
	pair.gate.awaitHeld(t, "the other process's commit")

	vector := room.StateVector()
	through, above := cursor.held()
	loads := pair.loads.loads.Load()
	text := documentText(t, pair.reader, pair.artifactID)
	for _, want := range []string{held, other} {
		if !strings.Contains(text, want) {
			t.Errorf("the read beside the unpublished write = %q, want %q", text, want)
		}
	}
	if whole := pair.loads.loads.Load() - loads; whole != 0 {
		t.Errorf("the read beside the unpublished write loaded the whole document %d times, want none", whole)
	}
	if afterThrough, afterAbove := cursor.held(); !maps.Equal(room.StateVector(), vector) || afterThrough != through || !slices.Equal(afterAbove, above) {
		t.Errorf("the read moved the room from %v at %d and %v to %v at %d and %v, want it untouched",
			vector, through, above, room.StateVector(), afterThrough, afterAbove)
	}

	publish.release()
	pair.gate.open()
	if err := testwait.Receive(t, "the reader's own write to publish", written); err != nil {
		t.Fatalf("the reader's own write: %v", err)
	}
	testwait.Eventually(t, "the room to reach the head", func() bool { return !roomBehind(t, pair.reader, pair.artifactID) })
	settleCurrentGeneration(t, pair.reader, pair.artifactID)
	if inDocument, counted := cursor.heldInDocument(), cursor.heldThrough(); inDocument != counted {
		t.Errorf("the room's document holds every version through %d and its cursor counts through %d once the write published: a mark stayed", inDocument, counted)
	}
	if text := liveMarkdownOf(t, pair.reader, pair.artifactID); !strings.Contains(text, held) || !strings.Contains(text, other) {
		t.Errorf("the room = %q at the head, want both commits", text)
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAPlainTextReadBesideAnUnpublishedWriteAnswersItsCommit(t *testing.T) {
	for _, installs := range []bool{false, true} {
		t.Run(fmt.Sprintf("after an install=%t", installs), func(t *testing.T) {
			useCalloutKindUncreatable(t)
			service, id := newResidentReadService(t, calloutsDocument)
			settleCurrentGeneration(t, service, id)
			publish := holdPublish(t, service, id)
			written := make(chan error, 1)
			go func() {
				_, err := joinedApplyOps(service, id, []model.EditOp{
					{Op: "replace", Find: "Last paragraph.", With: "Last paragraph, committed and not yet in the room."},
				}, reuseAgent, nil)
				written <- err
			}()
			testwait.Receive(t, "the write to commit", publish.committed)
			if installs {
				installRespellingSchema(t)
			}

			markdown, token, err := service.TextWithToken(t.Context(), id)

			publish.release()
			if err := testwait.Receive(t, "the write to publish", written); err != nil {
				t.Fatalf("the write: %v", err)
			}
			if err != nil {
				t.Fatalf("the read beside the unpublished write: %v", err)
			}
			published, publishedToken, err := service.TextWithToken(t.Context(), id)
			if err != nil || !strings.Contains(published, "committed and not yet in the room") {
				t.Fatalf("the read of the published write answered %q (%v), want its text", published, err)
			}
			if markdown != published || token != publishedToken {
				t.Errorf("the read beside the unpublished write answered (token %s)\n%s\nwant what the read after the publish answers (token %s)\n%s",
					token, markdown, publishedToken, published)
			}
		})
	}
}

type heldPublish struct {
	committed chan struct{}
	release   func()
}

func holdPublish(t *testing.T, service *Service, artifactID string) heldPublish {
	t.Helper()
	released := make(chan struct{})
	held := heldPublish{committed: make(chan struct{}, 1), release: sync.OnceFunc(func() { close(released) })}
	testcleanup.Add(t, held.release)
	service.beforePublish = func(write *liveWrite) {
		if write.artifactID != artifactID || len(write.updates) == 0 {
			return
		}
		select {
		case held.committed <- struct{}{}:
		default:
		}
		<-released
	}
	return held
}

func storeParagraph(t *testing.T, database *store.Store, artifactID string, client crdt.ClientID, text string) {
	t.Helper()
	versioned := NewPgVersioned(database)
	stored, err := versioned.Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	doc := copyPageDocument(t, stored.Update, client)
	before := doc.StateVector()
	doc.Transact(typeParagraph(doc, text))
	appendUpdates(t, versioned, artifactID, crdt.EncodeStateAsUpdateV1(doc, before))
}

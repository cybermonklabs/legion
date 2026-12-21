package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/filetext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fileTextState is a file's row of file_text as a test reads it: the version it is about, its
// state, and its text in state text.
type fileTextState struct {
	number int
	state  string
	text   *string
}

// readFileTextState reads artifactID's row of file_text, and whether there is one.
func readFileTextState(t *testing.T, database *store.Store, artifactID string) (fileTextState, bool) {
	t.Helper()
	var row fileTextState
	err := database.Pool.QueryRow(context.Background(), `select number, state, text from file_text where artifact_id = $1`, artifactID).
		Scan(&row.number, &row.state, &row.text)
	if errors.Is(err, pgx.ErrNoRows) {
		return fileTextState{}, false
	}
	if err != nil {
		t.Fatalf("read the file_text row of %s: %v", artifactID, err)
	}
	return row, true
}

// requireFileTextState fails t unless artifactID's row of file_text is at version number in
// state, holding text in state text and no text otherwise.
func requireFileTextState(t *testing.T, database *store.Store, what, artifactID string, number int, state, text string) {
	t.Helper()
	row, ok := readFileTextState(t, database, artifactID)
	switch {
	case !ok:
		t.Fatalf("%s has no file_text row, want version %d in state %s", what, number, state)
	case row.number != number || row.state != state:
		t.Fatalf("%s's file_text row is version %d in state %s, want version %d in state %s", what, row.number, row.state, number, state)
	case state == "text" && (row.text == nil || *row.text != text):
		t.Fatalf("%s's file_text row holds %d bytes of text, want the %d bytes of its file text", what, len(deref(row.text)), len(text))
	case state != "text" && row.text != nil:
		t.Fatalf("%s's file_text row in state %s holds %d bytes of text, want none", what, state, len(*row.text))
	}
}

// uploadFileVersion uploads content as the next version of the file named name on issueKey,
// declared as contentType, holds the upload to 201, and answers the artifact's id and the
// version's number.
func uploadFileVersion(t *testing.T, handler http.Handler, issueKey, name, contentType string, content []byte) (string, int) {
	t.Helper()
	response := multipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{"name": name}, name, contentType, content, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	created := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, response)
	if created.Artifact.Kind != "file" {
		t.Fatalf("upload %s stored a %s, want a file", name, created.Artifact.Kind)
	}
	return created.Artifact.ID, created.Version.Number
}

// insertFileVersionAsThePreviousBuild inserts version number of artifactID holding body as the
// release before this one uploads it: the bytes in the file store where memory is one and in the
// row otherwise, and no file text written (queueFileVersion's insert, and nothing after it).
func insertFileVersionAsThePreviousBuild(t *testing.T, database *store.Store, memory *filestest.Memory, artifactID string, number int, body []byte) {
	t.Helper()
	ctx := context.Background()
	sha := files.SHA256(body)
	content := body
	if memory != nil {
		if err := memory.Put(ctx, sha, "text/plain", body); err != nil {
			t.Fatalf("put version %d in the file store: %v", number, err)
		}
		content = nil
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, $2, $3, 'text/plain', $4, $5, '[{"kind":"user","id":"alice"}]')
	`, artifactID, number, content, len(body), sha); err != nil {
		t.Fatalf("insert version %d of %s as the previous build: %v", number, artifactID, err)
	}
}

// TestSearchSkipsFilesThatAreNotText (INFRA-9261's check c-not-text): a file with a phrase and
// then, after byte 512, a NUL byte, and one with a phrase and a Latin-1 byte, are each stored,
// their downloads answer the bytes uploaded, their file text is not_text, and a search finds
// neither by its phrase. A 2 MiB text file's file text is its first 1 MiB: a search finds it by a
// word of that MiB and not by a word only after it. That of a file whose character crosses the 1
// MiB point stops before that character, and a search finds it by no word after the point. With
// every upload's bytes in its row, and beside a file store.
func TestSearchSkipsFilesThatAreNotText(t *testing.T) {
	t.Parallel()
	firstMiB := strings.Repeat("a first MiB phrase ", filetext.TextLimit/19+1)[:filetext.TextLimit]
	uploads := []struct {
		name, declared string
		content        []byte
		state, text    string
		// found and missed are words a search finds the file by, and does not.
		found, missed []string
	}{
		{"nul.log", "text/plain", []byte("a nulzebra phrase before the NUL byte " + strings.Repeat("x", 600) + "\x00 and after it"), "not_text", "", nil, []string{"nulzebra"}},
		{"latin1.txt", "text/plain", []byte("caf\xe9 au lait, a latinquoll phrase in Latin-1\n"), "not_text", "", nil, []string{"latinquoll"}},
		{"large.txt", "text/plain", []byte(firstMiB + strings.Repeat("an afterwombat phrase only after the first MiB ", filetext.TextLimit/46)), "text", firstMiB, []string{"first"}, []string{"afterwombat"}},
		{"crossing.txt", "application/octet-stream", []byte(firstMiB[:filetext.TextLimit-1] + "é crossmarten past the point"), "text", firstMiB[:filetext.TextLimit-1], []string{"first"}, []string{"crossmarten"}},
	}
	forEachFileStore(t, func(t *testing.T, handler http.Handler, database *store.Store, issueKey string, _ *filestest.Memory) {
		for _, file := range uploads {
			t.Run(file.name, func(t *testing.T) {
				artifactID, number := uploadFileVersion(t, handler, issueKey, file.name, file.declared, file.content)
				downloaded := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/versions/1", nil, "alice")
				if downloaded.Code != http.StatusOK || !bytes.Equal(downloaded.Body.Bytes(), file.content) {
					t.Fatalf("download: status=%d with %d bytes, want 200 with the %d bytes uploaded", downloaded.Code, downloaded.Body.Len(), len(file.content))
				}
				requireFileTextState(t, database, file.name, artifactID, number, file.state, file.text)
				for _, word := range file.found {
					if _, ok := searchFileHit(t, handler, word, artifactID); !ok {
						t.Errorf("a search for %s does not find %s", word, file.name)
					}
				}
				for _, word := range file.missed {
					if _, ok := searchFileHit(t, handler, word, artifactID); ok {
						t.Errorf("a search for %s finds %s, whose file text does not hold it", word, file.name)
					}
				}
			})
		}
	})
}

// gatedFileStore is a file store whose Get first says it was reached and then waits for release:
// an extractor held between the claim of a version and its write.
type gatedFileStore struct {
	*filestest.Memory
	once    sync.Once
	reached chan struct{}
	release chan struct{}
}

func (g *gatedFileStore) Get(ctx context.Context, sha string) (*files.Object, error) {
	g.once.Do(func() { close(g.reached) })
	select {
	case <-g.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return g.Memory.Get(ctx, sha)
}

// TestSearchReadsTheLatestFileVersionOnly (INFRA-9261's check c-latest): version 1 of data.txt
// holds one word and version 2 another, and the file text and a search follow each; version 3 is
// binary, its file text is not_text, and a search finds data.txt by neither word. An extractor
// that claimed a version 2 the previous build inserted, and read its bytes, before an upload of a
// binary version 3, then writes its result: the file text is still version 3's not_text, and a
// search finds the file by no word of version 2.
func TestSearchReadsTheLatestFileVersionOnly(t *testing.T) {
	t.Parallel()
	gated := &gatedFileStore{Memory: filestest.NewMemory(), reached: make(chan struct{}), release: make(chan struct{})}
	handler, database, _ := newTestServer(t, testServerOptions{files: gated})
	issue := fileIssue(t, handler)
	binary := []byte("\x00\x01\x02 a binary version")
	searchFinds := func(word, artifactID string, want bool) {
		t.Helper()
		if _, found := searchFileHit(t, handler, word, artifactID); found != want {
			t.Errorf("a search for %s finds the file: %v, want %v", word, found, want)
		}
	}

	data, _ := uploadFileVersion(t, handler, issue, "data.txt", "text/plain", []byte("alphaquince of version one\n"))
	requireFileTextState(t, database, "data.txt at version 1", data, 1, "text", "alphaquince of version one\n")
	searchFinds("alphaquince", data, true)
	uploadFileVersion(t, handler, issue, "data.txt", "text/plain", []byte("betaquince of version two\n"))
	requireFileTextState(t, database, "data.txt at version 2", data, 2, "text", "betaquince of version two\n")
	searchFinds("betaquince", data, true)
	searchFinds("alphaquince", data, false)
	uploadFileVersion(t, handler, issue, "data.txt", "application/octet-stream", binary)
	requireFileTextState(t, database, "data.txt at its binary version 3", data, 3, "not_text", "")
	searchFinds("alphaquince", data, false)
	searchFinds("betaquince", data, false)
	raced, _ := uploadFileVersion(t, handler, issue, "raced.txt", "text/plain", []byte("phrase A of version one\n"))
	insertFileVersionAsThePreviousBuild(t, database, gated.Memory, raced, 2, []byte("previousquince the previous build stored\n"))
	requireFileTextState(t, database, "raced.txt at the previous build's version 2", raced, 2, "pending", "")
	type batch struct {
		claimed int
		err     error
	}
	done := make(chan batch, 1)
	go func() {
		result, err := database.ExtractFileTexts(testwait.Context(t), fileObjectOpener(gated), store.FileTextLane{})
		done <- batch{result.Claimed, err}
	}()
	testwait.Receive(t, "the extractor's read of version 2 from the file store", gated.reached)
	uploadFileVersion(t, handler, issue, "raced.txt", "application/octet-stream", binary)
	requireFileTextState(t, database, "raced.txt at its binary version 3", raced, 3, "not_text", "")
	close(gated.release)
	if result := testwait.Receive(t, "the extractor's batch", done); result.err != nil || result.claimed != 1 {
		t.Fatalf("the extractor's batch = (%d, %v), want it to have claimed version 2", result.claimed, result.err)
	}
	requireFileTextState(t, database, "raced.txt after the extractor's late write of version 2", raced, 3, "not_text", "")
	searchFinds("previousquince", raced, false)
}

// TestTheBacklogLaneWaitsForItsOwnItemAndPausesByItsText: the extractor's backlog lane claims one
// owed row from before its Since, though the search items queue holds people's writes, writes its
// text, and answers the file it wrote and the pause that text's size gives
// (fileTextBacklogPausePerMiB), which it sets on the turn every process's backlog lane shares;
// while that pause runs, another process's lane claims nothing. While the queue still holds the
// file's item the lane claims nothing, and once the worker has written the item and the pause has
// passed it claims the next. A batch queues first the item of a file whose text was written before
// the search queue's migration (file_text_search_owed), with the same answer and
// the same wait. The fresh lane claims a row owed since Since whatever the queue holds and
// whatever the turn, and answers no pause.
func TestTheBacklogLaneWaitsForItsOwnItemAndPausesByItsText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := fileIssue(t, handler)
	text := strings.Repeat("a line of a log stored before\n", 1<<15)[:1<<19]
	owe := func(name, body string) string {
		t.Helper()
		id, _ := uploadFileVersion(t, handler, issue, name, "text/plain", []byte("version one\n"))
		insertFileVersionAsThePreviousBuild(t, database, nil, id, 2, []byte(body))
		return id
	}
	textRows := func() int {
		t.Helper()
		var n int
		if err := database.Pool.QueryRow(ctx, `select count(*) from file_text where number = 2 and state = 'text'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	first, second := owe("first.log", text), owe("second.log", text)
	since, err := database.FileTextLaneStart(ctx)
	if err != nil {
		t.Fatal(err)
	}
	backlog := store.FileTextLane{Since: since, Backlog: true}
	var queuedRows int
	if err := database.Pool.QueryRow(ctx, `select count(*) from search_items_queue`).Scan(&queuedRows); err != nil || queuedRows == 0 {
		t.Fatalf("the search items queue holds %d rows (%v), want the uploads' rows, which the lane must not wait for", queuedRows, err)
	}

	turnIn := func() time.Duration {
		t.Helper()
		var seconds float64
		if err := database.Pool.QueryRow(ctx, `select extract(epoch from next_at - now()) from file_text_backlog_turn`).Scan(&seconds); err != nil {
			t.Fatal(err)
		}
		return time.Duration(seconds * float64(time.Second))
	}
	turnNow := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `update file_text_backlog_turn set next_at = now()`); err != nil {
			t.Fatal(err)
		}
	}

	pause, queued := extractFileTexts(ctx, database, nil, backlog, nil)
	if want := fileTextBacklogPausePerMiB / 2; pause != want || len(queued) != 1 || textRows() != 1 {
		t.Fatalf("beside people's queued writes, the backlog lane paused %v, answered %v and wrote %d texts, want %v, one file and one text of 512 KiB", pause, queued, textRows(), want)
	}
	if queued[0] != second {
		t.Errorf("the backlog lane wrote %s first, want the latest owed, %s", queued[0], second)
	}
	if in := turnIn(); in < fileTextBacklogPausePerMiB/2-time.Second || in > fileTextBacklogPausePerMiB/2 {
		t.Errorf("the shared turn comes back in %v, want the %v pause of the text the lane wrote", in, fileTextBacklogPausePerMiB/2)
	}
	if pause, other := extractFileTexts(ctx, database, nil, backlog, nil); pause != 0 || other != nil || textRows() != 1 {
		t.Fatalf("during the pause, another process's backlog lane paused %v, answered %v and wrote %d texts, want nothing", pause, other, textRows())
	}
	turnNow()
	if pause, again := extractFileTexts(ctx, database, nil, backlog, queued); pause != 0 || !slices.Equal(again, queued) || textRows() != 1 {
		t.Fatalf("with its own item in the queue, the backlog lane paused %v, answered %v and wrote %d texts, want to wait for %v", pause, again, textRows(), queued)
	}
	if _, err := database.Pool.Exec(ctx, `delete from search_items_queue where kind = 'document' and item_id = $1`, queued[0]); err != nil {
		t.Fatal(err)
	}
	if pause, next := extractFileTexts(ctx, database, nil, backlog, queued); pause == 0 || !slices.Equal(next, []string{first}) || textRows() != 2 {
		t.Fatalf("once its item was written, the backlog lane paused %v, answered %v and wrote %d texts, want the next file, %s", pause, next, textRows(), first)
	}
	turnNow()

	// A file whose text a release without the search queue's trigger wrote is queued, one at a
	// time, with the pause of its text.
	next := []string{first}
	if _, err := database.Pool.Exec(ctx, `delete from search_items_queue where kind = 'document' and item_id = $1`, first); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into file_text_search_owed (artifact_id) values ($1)`, second); err != nil {
		t.Fatal(err)
	}
	if pause, owed := extractFileTexts(ctx, database, nil, backlog, next); pause != fileTextBacklogPausePerMiB/2 || !slices.Equal(owed, []string{second}) {
		t.Fatalf("with an owed search item and no owed row, the backlog lane paused %v and answered %v, want %v and %s", pause, owed, fileTextBacklogPausePerMiB/2, second)
	}
	turnNow()
	if waiting, err := database.DocumentItemsQueued(ctx, []string{second}); err != nil || !waiting {
		t.Fatalf("the owed file's item is queued: %v (%v), want it queued", waiting, err)
	}
	if pause, again := extractFileTexts(ctx, database, nil, backlog, []string{second}); pause != 0 || !slices.Equal(again, []string{second}) {
		t.Fatalf("with the owed file's item in the queue, the backlog lane paused %v and answered %v, want to wait for it", pause, again)
	}

	fresh := owe("fresh.log", "a version owed since the lanes started\n")
	if pause, wrote := extractFileTexts(ctx, database, nil, store.FileTextLane{Since: since}, nil); pause != 0 || wrote != nil {
		t.Errorf("the fresh lane paused %v and answered %v, want neither", pause, wrote)
	}
	requireFileTextState(t, database, "the version owed since the lanes started", fresh, 2, "text", "a version owed since the lanes started\n")
}

// TestTheBacklogLaneNeitherWaitsNorPausesAfterABinaryFile: two binary files owed before the
// lanes' start, the latest owed, are read in one call of the backlog lane, each written not_text
// with its empty search item queued, and the lane neither waits for those items nor pauses after
// them: it goes on at once to the text file owed before them, after which it answers that file and
// the pause its text gives.
func TestTheBacklogLaneNeitherWaitsNorPausesAfterABinaryFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := fileIssue(t, handler)
	owe := func(name string, body []byte, owedAgo time.Duration) string {
		t.Helper()
		id, _ := uploadFileVersion(t, handler, issue, name, "application/octet-stream", []byte("version one\n"))
		insertFileVersionAsThePreviousBuild(t, database, nil, id, 2, body)
		if _, err := database.Pool.Exec(ctx, `update file_text set owed_at = now() - $2::interval where artifact_id = $1`, id, owedAgo.String()); err != nil {
			t.Fatal(err)
		}
		return id
	}
	text := owe("notes.log", []byte(strings.Repeat("a line of a log stored before\n", 1<<15)[:1<<19]), 3*time.Hour)
	older := owe("archive.gz", []byte("\x1f\x8b\x08\x00 a gzip stream"), 2*time.Hour)
	newer := owe("blob.bin", []byte("PK\x03\x04\x00\x00 an archive"), time.Hour)
	if _, err := database.Pool.Exec(ctx, `delete from search_items_queue`); err != nil {
		t.Fatal(err)
	}
	since, err := database.FileTextLaneStart(ctx)
	if err != nil {
		t.Fatal(err)
	}

	pause, queued := extractFileTexts(ctx, database, nil, store.FileTextLane{Since: since, Backlog: true}, nil)
	for _, binary := range []string{newer, older} {
		requireFileTextState(t, database, "the binary file", binary, 2, "not_text", "")
		if waiting, err := database.DocumentItemsQueued(ctx, []string{binary}); err != nil || !waiting {
			t.Errorf("the binary file %s's empty item is queued: %v (%v), want it queued", binary, waiting, err)
		}
	}
	if want := fileTextBacklogPausePerMiB / 2; pause != want || !slices.Equal(queued, []string{text}) {
		t.Fatalf("after two binary files and a text of 512 KiB, the backlog lane paused %v and answered %v, want %v and the text file %s", pause, queued, want, text)
	}
	requireFileTextState(t, database, "the text file", text, 2, "text", strings.Repeat("a line of a log stored before\n", 1<<15)[:1<<19])
}

// TestTheBacklogLaneStartsOnceTheRollEnds: while a process of another build serves, the extractor
// (RunFileTextExtractor) leaves the backlog alone - no backlog row read, no item owed, no write of
// the backlog's turn - though its fresh lane reads a version owed since it started; and once that
// process is gone it owes the item of each text file the search table lacks, so the items the
// release before's worker deleted during the roll come back: one whose queue row it took before
// the extractor started, and one it deleted after, which only an owing after the roll can see. The
// search items worker runs beside it, as the boot runs both.
func TestTheBacklogLaneStartsOnceTheRollEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := fileIssue(t, handler)
	var other string
	if err := database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, commit, heartbeat_at)
		values (gen_random_uuid(), 'the-release-before', now() + interval '1 hour') returning instance::text`).Scan(&other); err != nil {
		t.Fatalf("register a process of the release before: %v", err)
	}
	backlog, _ := uploadFileVersion(t, handler, issue, "backlog.log", "text/plain", []byte("version one\n"))
	insertFileVersionAsThePreviousBuild(t, database, nil, backlog, 2, []byte("a version owed before the extractor starts\n"))
	taken, _ := uploadFileVersion(t, handler, issue, "taken.log", "text/plain", []byte("an upload whose queue row the release before took\n"))
	// The release before's worker took these rows and, reading no file, wrote no file's item.
	if _, err := database.Pool.Exec(ctx, `delete from search_items_queue`); err != nil {
		t.Fatal(err)
	}
	hasItem := func(id string) bool {
		t.Helper()
		_, held := storedSearchItems(t, database, `where id = any($1)`, []string{id})[searchItemKey{"document", id}]
		return held
	}
	turnVersion := func() string {
		t.Helper()
		var xmin string
		if err := database.Pool.QueryRow(ctx, `select xmin::text from file_text_backlog_turn`).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		return xmin
	}
	startSearchItemsWorker(t, database)
	deleted, _ := uploadFileVersion(t, handler, issue, "deleted.log", "text/plain", []byte("an upload whose item the release before deletes during the roll\n"))
	testwait.Until(t, "the item of the upload stored before the extractor starts", func() (bool, bool) {
		held := hasItem(deleted)
		return held, held
	})
	turnBefore := turnVersion()

	ctx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunFileTextExtractor(ctx, database, nil, "this-release")
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	fresh, _ := uploadFileVersion(t, handler, issue, "fresh.log", "text/plain", []byte("version one\n"))
	insertFileVersionAsThePreviousBuild(t, database, nil, fresh, 2, []byte("a version owed since the extractor started\n"))
	// Owed a minute ahead, so it is on the fresh side of the lanes' start whenever they read it.
	if _, err := database.Pool.Exec(ctx, `update file_text set owed_at = now() + interval '1 minute' where artifact_id = $1`, fresh); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the fresh lane's write during the roll", func() (fileTextState, bool) {
		row, _ := readFileTextState(t, database, fresh)
		return row, row.number == 2 && row.state == "text"
	})
	// For 3 s, twelve of the lanes' quarter seconds and three of the worker's seconds, the backlog
	// stays as it is: a backlog lane that did not wait would claim the backlog row, take the turn,
	// and owe the taken upload's item, which the worker would then write. Each of those leaves a
	// mark that stays (the row's state, the turn row's xmin, the item), so one read after the span
	// sees any of them.
	testwait.Span(t, 3*time.Second, "a backlog lane that waits for the roll writes nothing, so no row, turn or item of "+
		"the test's state changes to wait on; synctest.Wait does not reach lanes that read Postgres; and the "+
		"test's later action, the end of the roll, is the event the lane waits for, so it cannot show the "+
		"lane wrote nothing before it")
	row, _ := readFileTextState(t, database, backlog)
	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from file_text_search_owed`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	switch {
	case row.state != "pending":
		t.Fatalf("during the roll the backlog row is %+v, want version 2 pending", row)
	case owed != 0:
		t.Fatalf("during the roll the extractor owed %d items, want none", owed)
	case turnVersion() != turnBefore:
		t.Fatal("during the roll a backlog lane wrote the backlog's turn, want no write")
	case hasItem(taken):
		t.Fatal("during the roll the taken upload's item came back, want it back only once the roll ends")
	}
	// The release before's worker deletes another file's item while it still serves.
	if _, err := database.Pool.Exec(ctx, `delete from search_items where kind = 'document' and id = $1`, deleted); err != nil {
		t.Fatal(err)
	}

	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1`, other); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{taken, deleted} {
		testwait.Until(t, "the item of "+id+" once the roll ended", func() (bool, bool) {
			held := hasItem(id)
			return held, held
		})
	}
	testwait.Until(t, "the backlog lane's write once the roll ended", func() (fileTextState, bool) {
		row, _ := readFileTextState(t, database, backlog)
		return row, row.number == 2 && row.state == "text"
	})
}

// TestTheFileTextExtractorWritesTheTextOfAVersionThePreviousBuildInserted (INFRA-9261's check
// c-existing, through the server): the worker the server runs (RunFileTextExtractor) writes the
// text of a version the release before this one inserted, which writes none, from its row and from
// the file store, with no search or other read asking for it, and a search then finds the file by
// a phrase of that version. The search items worker runs beside it, as the boot runs both: the
// version may be owed before the extractor's lanes start, and the backlog lane claims its next row
// only once that worker has written the item of the file it last wrote.
func TestTheFileTextExtractorWritesTheTextOfAVersionThePreviousBuildInserted(t *testing.T) {
	t.Parallel()
	for _, withStore := range []bool{false, true} {
		t.Run(map[bool]string{false: "bytes in the row", true: "bytes in the file store"}[withStore], func(t *testing.T) {
			t.Parallel()
			options := testServerOptions{}
			var memory *filestest.Memory
			if withStore {
				memory = filestest.NewMemory()
				options.files = memory
			}
			handler, database, deps := newTestServer(t, options)
			issue := fileIssue(t, handler)
			file, _ := uploadFileVersion(t, handler, issue, "audit.sql", "application/x-sql", []byte("-- version one\n"))
			startSearchItemsWorker(t, database)
			ctx, cancel := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				RunFileTextExtractor(ctx, database, deps.Files, "")
			}()
			testcleanup.Add(t, func() {
				cancel()
				<-stopped
			})
			const phrase = "-- whose project label differs from its owner\n"
			insertFileVersionAsThePreviousBuild(t, database, memory, file, 2, []byte(phrase))
			testwait.Until(t, "the extractor's write of version 2's text", func() (fileTextState, bool) {
				row, _ := readFileTextState(t, database, file)
				return row, row.number == 2 && row.state == "text"
			})
			requireFileTextState(t, database, "the version the previous build inserted", file, 2, "text", phrase)
			if _, ok := searchFileHit(t, handler, `"whose project label differs from its owner"`, file); !ok {
				t.Error("a search for a phrase of the version the previous build inserted does not find the file")
			}
		})
	}
}

// TestAFileAnAgentsConversationOwnsHasNoFileText: search reads the files of issues and projects
// alone (INFRA-9261's decision d-scope), so a text file uploaded to an agent's conversation is
// stored and served as before and has no file_text row, while the same bytes uploaded to an issue
// have their text.
func TestAFileAnAgentsConversationOwnsHasNoFileText(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := fileIssue(t, handler)
	content := []byte("a note a person put in front of an agent\n")
	response := multipartRequest(t, handler, "/api/v1/agents/"+agentSession+"/artifacts", map[string]string{"name": "note.txt"}, "note.txt", "text/plain", content, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload to the conversation: status=%d body=%s", response.Code, response.Body.String())
	}
	conversation := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response).Artifact
	served := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+conversation.ID+"/versions/1", nil, "alice")
	if served.Code != http.StatusOK || !bytes.Equal(served.Body.Bytes(), content) {
		t.Fatalf("download from the conversation: status=%d with %d bytes, want 200 with the %d bytes uploaded", served.Code, served.Body.Len(), len(content))
	}
	if row, ok := readFileTextState(t, database, conversation.ID); ok {
		t.Fatalf("the conversation's file has the file_text row %+v, want none", row)
	}
	onIssue, number := uploadFileVersion(t, handler, issue, "note.txt", "text/plain", content)
	requireFileTextState(t, database, "the issue's file", onIssue, number, "text", string(content))
}

// TestAFileThatBecomesADocumentHasNoFileText: an issue's verification.md that a release before
// the document roles stored as a text file has file text; the upload that makes it the issue's
// Verification document deletes that row in the same write, so search reads the document's
// Markdown alone and never the old file's text beside it (file_text holds the files alone).
func TestAFileThatBecomesADocumentHasNoFileText(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := fileIssue(t, handler)
	file := apitest.SeedRoleDocumentAsFile(t, database.Pool, issue, "verification.md", "file", "text/plain", []byte("an old text file\n"))
	if _, ok := readFileTextState(t, database, file); !ok {
		t.Fatal("the seeded text file has no file_text row, so the test reads nothing")
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": "verification.md", "content": "# Verification\n\nThe document the file becomes.\n",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload the Verification document onto the file: status=%d body=%s", response.Code, response.Body.String())
	}
	if row, ok := readFileTextState(t, database, file); ok {
		t.Fatalf("the file that became the Verification document keeps the file_text row %+v, want none", row)
	}
}

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldCheckReadKey struct{}

type heldCheckReads struct {
	docs.API
	artifactID  string
	stop        <-chan struct{}
	resolved    chan struct{}
	release     chan struct{}
	reading     chan struct{}
	reread      chan struct{}
	resolveOnce sync.Once
	readingOnce sync.Once
}

func (d *heldCheckReads) Text(ctx context.Context, artifactID string) (string, error) {
	if artifactID != d.artifactID || ctx.Value(heldCheckReadKey{}) == nil {
		return d.API.Text(ctx, artifactID)
	}
	resolve := false
	d.resolveOnce.Do(func() { resolve = true })
	if resolve {
		close(d.resolved)
		if err := awaitCheckGate(d.release, d.stop); err != nil {
			return "", err
		}
		return d.API.Text(ctx, artifactID)
	}
	reading := false
	d.readingOnce.Do(func() { reading = true })
	if reading {
		close(d.reading)
		if err := awaitCheckGate(d.reread, d.stop); err != nil {
			return "", err
		}
	}
	return d.API.Text(ctx, artifactID)
}

func TestAResultsWriteReadsTheChecksWordsWithBothIssuesOwnerLocksFree(t *testing.T) {
	t.Parallel()
	reads := &heldCheckReads{
		stop:     t.Context().Done(),
		resolved: make(chan struct{}),
		release:  make(chan struct{}),
		reading:  make(chan struct{}),
		reread:   make(chan struct{}),
	}
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, service)
		reads.API = service
		return reads
	})
	var releasing, rereading sync.Once
	release := func() { releasing.Do(func() { close(reads.release) }) }
	reread := func() { rereading.Do(func() { close(reads.reread) }) }
	defer release()
	defer reread()

	issue := createInteractionIssue(t, handler, "RESL", "A check reworded under the write", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() { recorded <- recordResult(t, marked, issue.Key, resultBody("k1", "pass", headCommit, nil)) }()

	testwait.Receive(t, "the route's resolve to reach the check's words", reads.resolved)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecksReworded)
	release()

	testwait.Receive(t, "the results write to read the check's words again", reads.reading)
	if holder := readIssueOwnerLockHolder(t, database, issue.Key); holder != nil {
		t.Fatalf("while the results write reads the check's words again, %s's owner lock is held by %s: the write holds its issues' owner locks across that read",
			issue.Key, holder)
	}
	patched := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		patched <- dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"labels_add": []string{"waited"}}, "alice")
	}()
	patch := testwait.Receive(t, "a PATCH of "+issue.Key+" while the results write's read of the check's words is held", patched)
	reread()
	if patch.Code != http.StatusOK {
		t.Fatalf("PATCH the issue beside the results write: status=%d body=%s", patch.Code, patch.Body.String())
	}

	response := testwait.Receive(t, "the results write to answer", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", response.Code, response.Body.String())
	}
	result := decodeBody[recordedResult](t, response)
	if result.Result.CheckVersion != 2 {
		t.Errorf("the result records the check at version %d, want 2: the version the transaction that wrote it saw", result.Result.CheckVersion)
	}
	if digest := checkOf(t, readResults(t, handler, issue.Key), "k1").SHA256; result.Result.CheckSHA256 != digest {
		t.Errorf("the result records the digest %q, want %q: the check as the version this write saw left it",
			result.Result.CheckSHA256, digest)
	}
}

func TestAPinnedResultCannotMoveToNewWordsDuringAWrite(t *testing.T) {
	t.Parallel()
	t.Run("first attempt", func(t *testing.T) { checkPinAcrossResultWrite(t, false, false) })
	t.Run("last attempt", func(t *testing.T) { checkPinAcrossResultWrite(t, true, false) })
	t.Run("index still owed", func(t *testing.T) { checkPinAcrossResultWrite(t, false, true) })
	t.Run("current pin owes the index after the last attempt", func(t *testing.T) {
		checkPinAcrossResultWrite(t, true, true)
	})
}

func TestAPinnedPreviewRefusesAnEditDuringTheRequest(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	held := make(chan struct{})
	release := make(chan struct{})
	stop := t.Context().Done()
	options := resultsGitHubOptions(t, map[string]bool{repo: true}, nil, "main",
		func(_, _ string) (int, string) { return http.StatusOK, "identical" }, nil, gitHubRoute{
			pattern: "GET /repos/" + repo + "/commits/" + headCommit,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				if offerCheckRead(held, struct{}{}, stop) == nil && awaitCheckGate(release, stop) == nil {
					fmt.Fprintf(w, `{"sha":%q}`, headCommit)
				}
			},
		})
	handler, database, _ := newTestServer(t, options)
	issue := issueInRepository(t, handler, "RESP", repo, "Pinned preview during an edit")
	owner := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	body := resultBody(ref, "pass", headCommit, nil)
	delete(body, "negative_control")
	request := newDispatchRequest(t, http.MethodPost, owner+"/results/dry-run", body, "alice").WithContext(t.Context())
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		done <- response
	}()

	testwait.Receive(t, "the preview to look up the commit after resolving the pin", held)
	reworded := strings.Replace(siblingChecksReworded, "#k1 ", `#k1 when="after_merge" `, 1)
	uploadDocument(t, handler, owner, "verification.md", reworded)
	close(release)
	response := testwait.Receive(t, "the pinned preview to answer", done)
	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
		t.Errorf("preview after a reword: status=%d body=%s, want 400 UNKNOWN_CHECK", response.Code, response.Body)
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("pinned preview: %d result rows (%v), want none", rows, err)
	}
}

func TestAPinnedResultDoesNotRetryForIndexedEditsOutsideItsCheck(t *testing.T) {
	t.Parallel()
	reads := &heldResultStatements{
		stop: t.Context().Done(),
		held: make(chan struct{}), release: make(chan struct{}, resolutionAttempts),
	}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: reads})
	issue := createInteractionIssue(t, handler, "RESP", "Unrelated saves during a pinned result", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	request := newDispatchRequest(t, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		done <- response
	}()

	testwait.Receive(t, "the first result write to reach its owner lock", reads.held)
	uploadDocument(t, handler, owner, "verification.md", siblingChecks+"\nAn unrelated edit.\n")
	requireIndexedAt(t, database, document, 2)
	reads.release <- struct{}{}
	var response *httptest.ResponseRecorder
	select {
	case response = <-done:
	case <-reads.held:
		// An unnecessary retry lets another unrelated save contend again.
		uploadDocument(t, handler, owner, "verification.md", siblingChecks+"\nA second unrelated edit.\n")
		requireIndexedAt(t, database, document, 3)
		reads.release <- struct{}{}
		response = testwait.Receive(t, "the result after a second unrelated edit", done)
	case <-testwait.Context(t).Done():
		t.Fatal("the write neither answered nor tried again")
	}
	if response.Code != http.StatusCreated {
		t.Fatalf("write after edits outside the check: status=%d body=%s, want 201", response.Code, response.Body)
	}
	if got := decodeBody[recordedResult](t, response).Result.CheckVersion; got != 1 {
		t.Errorf("write after edits outside the check: check_version=%d, want the unchanged stamp v1", got)
	}
}

func TestAPinnedResultWaitsAtMostOnceAcrossItsWriteAttempts(t *testing.T) {
	t.Parallel()
	const blockBound = 20
	clock := newResultRetryClock()
	reads := &heldResultStatements{
		stop: t.Context().Done(),
		held: make(chan struct{}), release: make(chan struct{}, resolutionAttempts),
	}
	handler, database, deps := newTestServer(t, testServerOptions{clock: clock, tracer: reads, deferBlockIndexBlocks: blockBound})
	issue := createInteractionIssue(t, handler, "RESP", "Two edits need their index", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	large := siblingChecksReworded + "\n" + strings.Repeat("- A list item.\n", blockBound)
	uploadDocument(t, handler, owner, "verification.md", large)
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v2"
	request := newDispatchRequest(t, http.MethodPost, owner+"/results", resultBody(ref, "pass", headCommit, nil), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	done := startResultRequest(handler, request)
	retryAt := clock.awaitWait(t, done)
	reconcileBlockIndexPass(t, deps)
	requireIndexedAt(t, database, document, 2)
	clock.Set(retryAt)
	testwait.Receive(t, "the write to reach its owner lock after the wait", reads.held)

	// The next save restores the pinned words but its index still holds the other words.
	uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	requireIndexedAt(t, database, document, 3)
	uploadDocument(t, handler, owner, "verification.md", large)
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("block index stands at v%d, want it owed", *indexed)
	}
	reads.release <- struct{}{}

	select {
	case response := <-done:
		if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "BLOCK_INDEX_OWED" {
			t.Errorf("write after using its index wait: status=%d body=%s, want 409 BLOCK_INDEX_OWED", response.Code, response.Body)
		}
	case delay := <-clock.waits:
		t.Fatalf("the same result request waited a second time (%s)", delay)
	case <-reads.held:
		t.Fatal("the write reached its owner lock again while its index was still owed")
	case <-testwait.Context(t).Done():
		t.Fatal("the write did not answer after exhausting its index wait")
	}
	var rows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1`, issue.Key).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("a write that used its wait left %d rows (%v), want none", rows, err)
	}
}

func checkPinAcrossResultWrite(t *testing.T, restoreBeforeRetry, deferIndex bool) {
	t.Helper()
	reads := &heldResultStatements{
		stop: t.Context().Done(),
		held: make(chan struct{}), release: make(chan struct{}, resolutionAttempts),
	}
	const blockBound = 20
	options := testServerOptions{tracer: reads, deferBlockIndexBlocks: blockBound}
	var clock *resultRetryClock
	if restoreBeforeRetry && deferIndex {
		clock = newResultRetryClock()
		options.clock = clock
	}
	handler, database, _ := newTestServer(t, options)
	issue := createInteractionIssue(t, handler, "RESP", "Pinned result during an edit", "A spec\n")
	owner := "/api/v1/issues/" + issue.Key
	document := uploadDocument(t, handler, owner, "verification.md", siblingChecks).Artifact.ID
	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-k1@v1"
	body := resultBody(ref, "pass", headCommit, nil)
	reworded := siblingChecksReworded
	large := "\n" + strings.Repeat("- A list item.\n", blockBound)
	if deferIndex && !restoreBeforeRetry {
		reworded += large
	}
	request := newDispatchRequest(t, http.MethodPost, owner+"/results", body, "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	recorded := startResultRequest(handler, request)

	testwait.Receive(t, "the result request to resolve the pin before the edit", reads.held)
	uploadDocument(t, handler, owner, "verification.md", reworded)
	if deferIndex && !restoreBeforeRetry && blockIndexVersion(t, database, document) != nil {
		t.Fatal("the edited version should still owe its block index")
	}
	if restoreBeforeRetry {
		uploadDocument(t, handler, owner, "verification.md", siblingChecks)
	}
	reads.release <- struct{}{}
	wantStatus, wantCode := http.StatusBadRequest, "UNKNOWN_CHECK"
	if restoreBeforeRetry {
		testwait.Receive(t, "the retry to resolve the restored words", reads.held)
		uploadDocument(t, handler, owner, "verification.md", siblingChecksReworded)
		if deferIndex {
			// The pin is current again; only the index still holds the other words.
			uploadDocument(t, handler, owner, "verification.md", siblingChecks+large)
			wantStatus, wantCode = http.StatusConflict, "BLOCK_INDEX_OWED"
		}
		reads.release <- struct{}{}
	}
	if clock != nil {
		clock.Set(clock.awaitWait(t, recorded))
	}
	var response *httptest.ResponseRecorder
	select {
	case response = <-recorded:
	case <-reads.held:
		t.Fatal("the stale pinned write tried to take the owner lock again instead of refusing")
	case <-testwait.Context(t).Done():
		t.Fatal("the pinned result write did not answer")
	}
	results := checkOf(t, readResults(t, handler, issue.Key), "k1").Results
	if code, _ := refusalOf(t, response); response.Code != wantStatus || code != wantCode || len(results) != 0 {
		t.Fatalf("write during an edit: status=%d body=%s, stored %d results, want %d %s and no rows",
			response.Code, response.Body, len(results), wantStatus, wantCode)
	}
}

// Hold only the marked request just before it takes the issue owner locks.
type heldResultStatements struct {
	stop    <-chan struct{}
	held    chan struct{}
	release chan struct{}
}

func (h *heldResultStatements) hold(ctx context.Context) {
	if ctx.Value(heldCheckReadKey{}) != nil && offerCheckRead(h.held, struct{}{}, h.stop) == nil {
		_ = awaitCheckGate(h.release, h.stop)
	}
}

func (*heldResultStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*heldResultStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *heldResultStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if len(data.Batch.QueuedQueries) == 2 &&
		data.Batch.QueuedQueries[0].SQL == store.OwnerLockStatement && data.Batch.QueuedQueries[1].SQL == parentKeyRead {
		h.hold(ctx)
	}
	return ctx
}

func (*heldResultStatements) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*heldResultStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

type contendedCheckReads struct {
	docs.API
	artifactID string
	stop       <-chan struct{}
	held       chan int
	let        chan struct{}
	reads      int
}

func (d *contendedCheckReads) Text(ctx context.Context, artifactID string) (string, error) {
	if artifactID != d.artifactID || ctx.Value(heldCheckReadKey{}) == nil {
		return d.API.Text(ctx, artifactID)
	}
	d.reads++
	if d.reads <= resolutionAttempts {
		if err := offerCheckRead(d.held, d.reads, d.stop); err != nil {
			return "", err
		}
		if err := awaitCheckGate(d.let, d.stop); err != nil {
			return "", err
		}
	}
	return d.API.Text(ctx, artifactID)
}

func TestAResultsWriteRefusesACheckRewordedAtEveryAttempt(t *testing.T) {
	t.Parallel()
	reads := &contendedCheckReads{stop: t.Context().Done(), held: make(chan int), let: make(chan struct{}, resolutionAttempts)}
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, service)
		reads.API = service
		return reads
	})

	issue := createInteractionIssue(t, handler, "RESC", "A check reworded at every attempt", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() { recorded <- recordResult(t, marked, issue.Key, resultBody("k1", "pass", headCommit, nil)) }()

	for _, words := range []string{siblingChecksReworded, siblingChecksRewordedAgain} {
		testwait.Receive(t, "the route to reach its next read of the check's words", reads.held)
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", words)
		reads.let <- struct{}{}
	}

	response := testwait.Receive(t, "the contended results write to answer", recorded)
	code, text := refusalOf(t, response)
	if response.Code != http.StatusConflict || code != "CHECK_CONTENDED" {
		t.Fatalf("a check reworded at each attempt: status=%d body=%s, want 409 CHECK_CONTENDED",
			response.Code, response.Body.String())
	}
	if !strings.Contains(text, "k1") {
		t.Errorf("the refusal = %q, want the check nothing was recorded against", text)
	}
	if got := response.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1: the caller waits only for the version that moved the check to land", got)
	}
	if results := checkOf(t, readResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Errorf("k1 carries %d results, want none: the refusal recorded nothing", len(results))
	}
}

type restoredCheckReads struct {
	docs.API
	artifactID  string
	stop        <-chan struct{}
	resolving   chan struct{}
	moved       chan struct{}
	read        chan struct{}
	restored    chan struct{}
	resolveOnce sync.Once
}

func (d *restoredCheckReads) Text(ctx context.Context, artifactID string) (string, error) {
	if artifactID != d.artifactID || ctx.Value(heldCheckReadKey{}) == nil {
		return d.API.Text(ctx, artifactID)
	}
	resolve := false
	d.resolveOnce.Do(func() { resolve = true })
	if !resolve {
		return d.API.Text(ctx, artifactID)
	}
	close(d.resolving)
	if err := awaitCheckGate(d.moved, d.stop); err != nil {
		return "", err
	}
	markdown, err := d.API.Text(ctx, artifactID)
	close(d.read)
	if gate := awaitCheckGate(d.restored, d.stop); gate != nil {
		return "", gate
	}
	return markdown, err
}

func awaitCheckGate(gate, stop <-chan struct{}) error {
	select {
	case <-gate:
		return nil
	case <-stop:
		return fmt.Errorf("the test ended before it let the held read of the check's words go")
	}
}

func offerCheckRead[T any](to chan<- T, value T, stop <-chan struct{}) error {
	select {
	case to <- value:
		return nil
	case <-stop:
		return fmt.Errorf("the test ended before it took the handshake of the held read of the check's words")
	}
}

func TestAResultsWriteReadsTheCheckAgainWhenALaterVersionRestoredItsDigest(t *testing.T) {
	t.Parallel()
	reads := &restoredCheckReads{
		stop:      t.Context().Done(),
		resolving: make(chan struct{}),
		moved:     make(chan struct{}),
		read:      make(chan struct{}),
		restored:  make(chan struct{}),
	}
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		service := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		shutDownAtEnd(t, service)
		reads.API = service
		return reads
	})

	issue := createInteractionIssue(t, handler, "RESA", "A check reworded and restored", "A spec\n")
	verification := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	reads.artifactID = verification.Artifact.ID

	marked := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), heldCheckReadKey{}, true)))
	})
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() { recorded <- recordResult(t, marked, issue.Key, resultBody("k1", "pass", headCommit, nil)) }()

	testwait.Receive(t, "the route's resolve to reach the check's words", reads.resolving)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecksReworded)
	close(reads.moved)

	testwait.Receive(t, "the route to read the reworded check's words", reads.read)
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", siblingChecks)
	close(reads.restored)

	response := testwait.Receive(t, "the results write to answer", recorded)
	if response.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", response.Code, response.Body.String())
	}
	result := decodeBody[recordedResult](t, response)
	if result.Result.CheckVersion != 3 {
		t.Errorf("the result records the check at version %d, want 3: the version the transaction that wrote it saw", result.Result.CheckVersion)
	}
	if digest := checkOf(t, readResults(t, handler, issue.Key), "k1").SHA256; result.Result.CheckSHA256 != digest {
		t.Errorf("the result records the digest %q, want %q: the check as the version this write saw left it",
			result.Result.CheckSHA256, digest)
	}
}

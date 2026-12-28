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

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func TestResultRecordedAfterAnOwnerLockWaitHasTheLaterTime(t *testing.T) {
	t.Parallel()
	reads := &heldResultStatements{
		stop: t.Context().Done(), held: make(chan struct{}), release: make(chan struct{}, resolutionAttempts),
	}
	handler, database, _ := newTestServer(t, testServerOptions{tracer: reads})
	issue := createInteractionIssue(t, handler, "RESL", "A result that waits to write", "A spec\n")
	path := "/api/v1/issues/" + issue.Key
	uploadDocument(t, handler, path, "verification.md", ":::check{#k1 when=\"after_merge\"}\nThe gateway returns the expected response.\n:::\n")

	request := newDispatchRequest(t, http.MethodPost, path+"/results", resultBody("k1", "pass", headCommit, nil), "alice").
		WithContext(context.WithValue(t.Context(), heldCheckReadKey{}, true))
	recording := startResultRequest(handler, request)
	testwait.Receive(t, "the passing request to begin its transaction and reach the owner lock", reads.held)

	failed := recordResult(t, handler, issue.Key, resultBody("k1", "fail", headCommit, map[string]any{"failed": 1}))
	if failed.Code != http.StatusCreated {
		t.Fatalf("record the failure before the waiting pass: %d %s", failed.Code, failed.Body.String())
	}
	reads.release <- struct{}{}
	passed := testwait.Receive(t, "the passing result to record after the failure", recording)
	if passed.Code != http.StatusCreated {
		t.Fatalf("record the waiting pass: %d %s", passed.Code, passed.Body.String())
	}
	failure := decodeBody[recordedResult](t, failed).Result
	recovery := decodeBody[recordedResult](t, passed).Result
	var failedAt, passedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select first.recorded_at, later.recorded_at
		from check_results first, check_results later where first.id = $1 and later.id = $2`,
		failure.ID, recovery.ID).Scan(&failedAt, &passedAt); err != nil {
		t.Fatal(err)
	}
	if !passedAt.After(failedAt) {
		t.Fatalf("the pass was inserted after the failure, but its insertion time %s does not follow %s", passedAt, failedAt)
	}
}

func TestResultAndItsRecordedEventEnterHistoryTogether(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	id := rig.record(t, "c9", "tester", "fail", branchNewestC)

	var eventTime time.Time
	err := rig.rig.database.Pool.QueryRow(t.Context(), `
		select created_at from events where issue_key = $1 and type = 'result.recorded' and payload->>'result_id' = $2`,
		rig.issue, id).Scan(&eventTime)
	if err != nil {
		t.Fatal(err)
	}
	_ = settledResultsCut(t, rig.rig.database, rig.rig.served)
	response := dispatchRequest(t, rig.rig.handler, http.MethodGet,
		withAsOfValue(t, "/api/v1/issues/"+rig.issue+"/results", eventTime.UTC().Format(time.RFC3339Nano)), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read results at the event's timestamp: status=%d body=%s", response.Code, response.Body.String())
	}
	results := checkOf(t, decodeBody[issueResults](t, response), "c9").Results
	if len(results) != 1 || results[0].ID != id || !results[0].CreatedAt.Equal(eventTime) {
		t.Fatalf("result.recorded exists at %s, but the same historical cut returns %+v, want result %s at that time", eventTime, results, id)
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
		func(_, _ string) (int, string) { return http.StatusOK, "identical" }, gitHubRoute{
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
	for _, query := range data.Batch.QueuedQueries {
		if query.SQL == store.OwnerLockStatement {
			h.hold(ctx)
			break
		}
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

func TestResultRecordedDuringAVerificationDraftUsesTheApprovedCheck(t *testing.T) {
	t.Parallel()
	const (
		check      = "receipt"
		repo       = "acme/widgets"
		firstWords = "The command exits successfully."
		draftWords = "The command exits successfully and prints a receipt."
	)
	handler, database := resultsGitHub(t, map[string]bool{repo: true}, func(string, string) string { return "diverged" })
	issue := issueInRepository(t, handler, "RESW", repo, "Record a result during a draft")
	publishGatedSteps(t, handler, issue.Project, []string{model.GatedStepSpec})
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		checkStatesBlock(check, ciCheckOrdinary, firstWords)).Artifact.ID
	approveVersion(t, handler, document, "alice", 1)
	writeHead(t, database, repo, 7, headCommit, "open", issue.Key)

	approved := checkOf(t, readResults(t, handler, issue.Key), check)
	if approved.Version != 1 || approved.SHA256 == "" {
		t.Fatalf("check before the edit is at %d with digest %q, want its indexed first version", approved.Version, approved.SHA256)
	}
	reviseDocument(t, handler, document, firstWords, draftWords, 2)
	if reviews := listReviews(t, handler, document); len(reviews) != 1 || reviews[0].Version != 1 || reviews[0].State != "approved" {
		t.Fatalf("reviews after the edit = %+v, want only the approval of v1", reviews)
	}

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			body := resultBody(check, "pass", headCommit, nil)
			delete(body, "role")
			path := "/api/" + version + "/issues/" + issue.Key + "/results"
			response := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("POST %s: status=%d body=%s, want 201", path, response.Code, response.Body.String())
			}
			written := decodeBody[recordedResult](t, response).Result
			kept := resultRead(t, readResults(t, handler, issue.Key), check, written.ID)
			if written.CheckVersion != 1 || written.CheckSHA256 != approved.SHA256 ||
				kept.CheckVersion != 1 || kept.CheckSHA256 != approved.SHA256 {
				t.Errorf("POST %s returned check version %d, digest %q, and stored version %d, digest %q; want approved v1, digest %q",
					path, written.CheckVersion, written.CheckSHA256, kept.CheckVersion, kept.CheckSHA256, approved.SHA256)
			}
		})
	}

	ref := "dispatch://" + issue.Key + "/artifact/verification-md#b-" + check
	body := resultBody(ref+"@v2", "pass", headCommit, nil)
	draft := recordResult(t, handler, issue.Key, body)
	if code, _ := refusalOf(t, draft); draft.Code != http.StatusBadRequest || code != apicode.UnknownCheck.V1Name() {
		t.Fatalf("pin to reworded draft: status=%d body=%s, want 400 UNKNOWN_CHECK", draft.Code, draft.Body.String())
	}
	pinned := recordStored(t, handler, issue.Key, ref+"@v1", headCommit)
	if pinned.CheckVersion != 1 || pinned.CheckSHA256 != approved.SHA256 {
		t.Errorf("pin to approved version recorded v%d with digest %q, want v1 with digest %q",
			pinned.CheckVersion, pinned.CheckSHA256, approved.SHA256)
	}
}

func TestResultForDraftOnlyCheckIsRecordedBeforeApproval(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	const project = "RESDA"
	issue := createInteractionIssue(t, handler, project, "Record against a draft-only check", "A spec\n")
	publishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + issue.Key
	approved := checkStatesBlock("approved", ciCheckOrdinary, "The command runs.")
	document := uploadDocument(t, handler, owner, "verification.md", approved).Artifact.ID
	approveVersion(t, handler, document, "alice", 1)
	uploadDocument(t, handler, owner, "verification.md", approved+"\n"+
		checkStatesBlock("draft-only", ciCheckOrdinary, "The command prints a receipt."))

	recorded := recordStored(t, handler, issue.Key, "draft-only", headCommit)
	if recorded.CheckVersion != 2 {
		t.Fatalf("draft-only check recorded at version %d, want 2", recorded.CheckVersion)
	}
	if read := readResults(t, handler, issue.Key); len(read.Checks) != 1 || read.Checks[0].BlockID != "approved" {
		t.Fatalf("checks before approval = %+v, want only the approved check", read.Checks)
	}
	approveVersion(t, handler, document, "alice", 2)
	resultRead(t, readResults(t, handler, issue.Key), "draft-only", recorded.ID)
}

func TestResultForChildCheckSkipsUnindexedApprovedAncestor(t *testing.T) {
	t.Parallel()
	const (
		bound   = 20
		project = "RESPA"
	)
	handler, database, deps := newTestServer(t, testServerOptions{deferBlockIndexBlocks: bound})
	parent := createInteractionIssue(t, handler, project, "Parent with unindexed approval", "A spec\n")
	publishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + parent.Key
	padding := "\n" + strings.Repeat("- item\n", bound)
	document := uploadDocument(t, handler, owner, "verification.md",
		checkStatesBlock("parent", ciCheckOrdinary, "The parent check runs.")+padding).Artifact.ID
	approveVersion(t, handler, document, "alice", 1)
	uploadDocument(t, handler, owner, "verification.md",
		checkStatesBlock("parent", ciCheckOrdinary, "The parent check prints a receipt.")+padding)
	reconcileBlockIndexPass(t, deps)
	requireIndexedAt(t, database, document, 2)
	var indexed bool
	if err := database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = 1)
	`, document).Scan(&indexed); err != nil || indexed {
		t.Fatalf("the parent's approved version was indexed = %t (%v), want only the draft indexed", indexed, err)
	}

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Child", "parent": parent.Key, "force": true}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create child of %s: status=%d body=%s", parent.Key, response.Code, response.Body.String())
	}
	child := decodeBody[model.Issue](t, response)
	uploadDocument(t, handler, "/api/v1/issues/"+child.Key, "verification.md",
		checkStatesBlock("child", ciCheckOrdinary, "The child check runs."))
	recorded := recordStored(t, handler, child.Key, "child", headCommit)
	if recorded.CheckIssueKey != child.Key {
		t.Errorf("result attaches to %s, want the child's own check on %s", recorded.CheckIssueKey, child.Key)
	}

	for _, tc := range []struct {
		name     string
		markdown *string
		missing  bool
		code     int
		refusal  string
	}{
		{"newer content", new(tourNewerContentVersion), false, http.StatusConflict, apicode.DocNewerContent.V1Name()},
		{"missing Markdown", nil, false, http.StatusInternalServerError, ""},
		{"missing version", nil, true, http.StatusInternalServerError, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.markdown == nil {
				if _, err := database.Pool.Exec(t.Context(), `
					delete from artifact_version_forms f using artifact_versions v
					where f.version_id = v.id and v.artifact_id = $1 and v.number = 1
				`, document); err != nil {
					t.Fatal(err)
				}
			}
			if tc.missing {
				if _, err := database.Pool.Exec(t.Context(), `
					delete from artifact_versions where artifact_id = $1 and number = 1
				`, document); err != nil {
					t.Fatal(err)
				}
			} else if _, err := database.Pool.Exec(t.Context(), `
				update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
			`, document, tc.markdown); err != nil {
				t.Fatal(err)
			}
			body := resultBody("parent", "pass", headCommit, nil)
			for _, got := range []*httptest.ResponseRecorder{
				dispatchRequest(t, handler, http.MethodGet, owner+"/results", nil, "alice"),
				recordResult(t, handler, parent.Key, body),
			} {
				if got.Code != tc.code || !strings.Contains(got.Body.String(), tc.refusal) ||
					strings.Contains(got.Body.String(), apicode.BlockIndexOwed.V1Name()) {
					t.Errorf("unusable approval: status=%d body=%s, want %d %s, not block index owed",
						got.Code, got.Body.String(), tc.code, tc.refusal)
				}
			}
			written := recordStored(t, handler, child.Key, "child", headCommit)
			if written.CheckIssueKey != child.Key {
				t.Errorf("result attaches to %s, want child's own check on %s", written.CheckIssueKey, child.Key)
			}
		})
	}
}

func TestResultWriteRetriesAfterTheEffectiveApprovalChanges(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve the draft", "withdraw the only approval"} {
		t.Run(action, func(t *testing.T) {
			const repo = "acme/widgets"
			checked := make(chan struct{}, 1)
			proceed := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(proceed) })
			defer unblock()
			handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" },
				gitHubRoute{"GET /repos/acme/widgets/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
					if offerCheckRead(checked, struct{}{}, t.Context().Done()) == nil &&
						awaitCheckGate(proceed, t.Context().Done()) == nil {
						fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
					}
				}})
			issue := issueInRepository(t, handler, "RESRA", repo, action)
			publishGatedSteps(t, handler, issue.Project, []string{model.GatedStepSpec})
			owner := "/api/v1/issues/" + issue.Key
			document := uploadDocument(t, handler, owner, "verification.md",
				checkStatesBlock("receipt", ciCheckOrdinary+` subject="code"`, "The command runs.")).Artifact.ID
			approveVersion(t, handler, document, "alice", 1)
			draft := func() {
				uploadDocument(t, handler, owner, "verification.md",
					checkStatesBlock("receipt", ciCheckOrdinary+` subject="graph"`, "The command prints a receipt."))
			}
			if action == "approve the draft" {
				draft()
			}
			recorded := make(chan *httptest.ResponseRecorder, 1)
			body := resultBody("receipt", "pass", headCommit, nil)
			delete(body, "role")
			go func() {
				recorded <- dispatchRequest(t, handler, http.MethodPost, owner+"/results", body, "alice")
			}()
			testwait.Receive(t, "the resolved result write to check the commit before locking the issue", checked)
			switch action {
			case "approve the draft":
				approveVersion(t, handler, document, "alice", 2)
			case "withdraw the only approval":
				response := dispatchRequest(t, handler, http.MethodPost, versionReviewPath(document, "1"),
					map[string]any{"state": "changes_requested", "reason": "Check the printed receipt."}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("withdraw approval of v1: status=%d body=%s", response.Code, response.Body.String())
				}
				draft()
			}
			unblock()
			response := testwait.Receive(t, "the result write to retry and answer", recorded)
			if response.Code != http.StatusCreated {
				t.Fatalf("record after %s: status=%d body=%s, want 201", action, response.Code, response.Body.String())
			}
			got := decodeBody[recordedResult](t, response).Result
			current := checkOf(t, readResults(t, handler, issue.Key), "receipt")
			var subject string
			if err := database.Pool.QueryRow(t.Context(), `select check_subject from check_results where id = $1`, got.ID).Scan(&subject); err != nil {
				t.Fatalf("read the subject of result %s: %v", got.ID, err)
			}
			if got.CheckVersion != 2 || got.CheckSHA256 != current.SHA256 || subject != "graph" {
				t.Errorf("result after %s has version %d, digest %s and subject %q, want v2's digest %s and subject graph",
					action, got.CheckVersion, got.CheckSHA256, subject, current.SHA256)
			}
		})
	}
}

func TestResultsAndSettlementUseApprovedVerificationSkippedByTheBlockIndex(t *testing.T) {
	t.Parallel()
	const (
		bound = 20
		check = "receipt"
		words = "The command exits successfully."
	)
	rig := newCheckStatesRigOf(t, "", checkStatesRigOptions{deferBlockIndexBlocks: bound}, settlerServerOptions{}, nil)
	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepSpec})
	owner := "/api/v1/issues/" + rig.issue
	padding := "\n" + strings.Repeat("- item\n", bound)
	first := uploadDocument(t, rig.handler, owner, "verification.md", checkStatesBlock(check, ciCheckOrdinary, words)+padding)
	rig.verification = first.Artifact.ID
	approveVersion(t, rig.handler, rig.verification, "alice", 1)
	draft := uploadDocument(t, rig.handler, owner, "verification.md",
		checkStatesBlock(check, ciCheckOrdinary+` branches="legion/receipt"`, words)+"\n"+
			checkStatesBlock("draft-only", ciCheckOrdinary, "The receipt identifies the command.")+padding)
	if draft.Version.Number != 2 {
		t.Fatalf("the draft is version %d, want 2", draft.Version.Number)
	}
	if indexed := blockIndexVersion(t, rig.database, rig.verification); indexed != nil {
		t.Fatalf("the draft write indexed the document at version %d, want reconciliation to index it", *indexed)
	}
	reconcileBlockIndexPass(t, rig.served.deps)
	requireIndexedAt(t, rig.database, rig.verification, 2)
	var approvedIndexed bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = 1)
	`, rig.verification).Scan(&approvedIndexed); err != nil || approvedIndexed {
		t.Fatalf("the approved version was indexed = %t (%v), want only the draft indexed", approvedIndexed, err)
	}
	writeSettlerBranchHead(t, rig, ciJobRepository, 70, "legion/receipt", "", eachHeadH1, formerSecond(0))

	t.Run("read", func(t *testing.T) {
		read := readResults(t, rig.handler, rig.issue)
		if len(read.Checks) != 1 {
			t.Fatalf("results include %d checks, want only the approved check %s", len(read.Checks), check)
		}
		got := checkOf(t, read, check)
		if got.Text != words || got.When != docs.CheckWhenBeforeMerge || got.Version != 1 || got.SHA256 == "" {
			t.Errorf("result read = %+v, want the approved words, phase, version and digest", got)
		}
	})
	t.Run("settle", func(t *testing.T) {
		events := settleBy(t, rig, rig.settler)
		wantEvents(t, "the approved before-merge check", events, stateWant{check, eachHeadH1, "no", "no_result"})
		if version := events[0].Payload.CheckVersion; version == nil || *version != 1 {
			t.Errorf("settlement published %+v, want version 1", events[0].Payload)
		}
	})
	var fallbackDigest string
	t.Run("record", func(t *testing.T) {
		written := recordStored(t, rig.handler, rig.issue, check, eachHeadH1)
		if written.CheckVersion != 1 || written.CheckSHA256 == "" {
			t.Fatalf("recorded result = %+v, want the approved check's version and digest", written)
		}
		fallbackDigest = written.CheckSHA256
		events := settleBy(t, rig, rig.settler)
		wantEvents(t, "the result of the approved check", events, stateWant{check, eachHeadH1, "yes", ""})
	})
	t.Run("branch-only approval keeps the pass", func(t *testing.T) {
		approveVersion(t, rig.handler, rig.verification, "alice", 2)
		current := checkOf(t, readResults(t, rig.handler, rig.issue), check)
		if current.Version != 2 || len(current.Results) != 1 || current.Results[0].CheckWordsMoved == nil ||
			*current.Results[0].CheckWordsMoved {
			t.Errorf("v2 check = %+v, want the stored v1 pass with unchanged words", current)
		}
		events := settleOwed(t, rig)
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, check); !held || row.state != "yes" {
			t.Errorf("branch-only edit left state %+v (found %t), want yes; events %v", row, held, eventLines(events))
		}
	})
	t.Run("a different digest cannot borrow the stored words", func(t *testing.T) {
		rig.exec(t, `update check_results set check_sha256 = repeat('a', 64) where check_artifact_id = $1`, rig.verification)
		defer func() {
			rig.exec(t, `update check_results set check_sha256 = $2 where check_artifact_id = $1`, rig.verification, fallbackDigest)
		}()
		current := checkOf(t, readResults(t, rig.handler, rig.issue), check)
		if len(current.Results) != 1 || current.Results[0].CheckWordsMoved == nil || !*current.Results[0].CheckWordsMoved {
			t.Errorf("check = %+v, want a mismatched digest to count as changed words", current)
		}
	})
	t.Run("reworded approval invalidates the pass", func(t *testing.T) {
		uploadDocument(t, rig.handler, owner, "verification.md",
			checkStatesBlock(check, ciCheckOrdinary+` branches="legion/receipt"`, "The command prints a receipt."))
		approveVersion(t, rig.handler, rig.verification, "alice", 3)
		current := checkOf(t, readResults(t, rig.handler, rig.issue), check)
		if current.Version != 3 || len(current.Results) != 1 || current.Results[0].CheckWordsMoved == nil ||
			!*current.Results[0].CheckWordsMoved {
			t.Fatalf("v3 check = %+v, want the stored v1 pass with changed words", current)
		}
		settleOwed(t, rig)
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, check); !held || row.state != "no" || row.reason != "no_result" {
			t.Errorf("wording edit left state %+v (found %t), want no/no_result", row, held)
		}
	})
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

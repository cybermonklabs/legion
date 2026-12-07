package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// failNextAppendStore wraps a VersionedStore and fails the next AppendUpdateTx call for an armed
// document once, simulating a failure in the requested version write's own transaction after any
// earlier owed-index payment has committed and before the requested write commits.
type failNextAppendStore struct {
	docs.VersionedStore
	mu     sync.Mutex
	failed map[string]error
}

func (s *failNextAppendStore) arm(room string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed[room] = err
}

func (s *failNextAppendStore) take(room string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.failed[room]
	delete(s.failed, room)
	return err
}

func (s *failNextAppendStore) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
	if err := s.take(room); err != nil {
		return 0, err
	}
	return s.VersionedStore.AppendUpdateTx(ctx, tx, room, update, contentChanged)
}

// Paying an earlier version's owed block index commits maintenance in its own transaction ahead of
// the requested write, and must not mark the caller's Idempotency-Key committed
// (store.WithoutBeforeCommit in docs' payOwedVersion). When the requested edit or upload fails
// after that payment committed and before its own commit, retrying the same key must not answer
// 409 KEY_COMMITTED; it must write the requested version once, mark the key committed then, and
// preserve normal replay and lost-answer handling for the version that really committed.
func TestOwedIndexPaymentDoesNotMarkIdempotencyKeyCommitted(t *testing.T) {
	t.Parallel()
	const bound = 5
	const owedMarkdown = "Opening paragraph.\n\n- item 1\n- item 2\n- item 3\n- item 4\n- item 5\n"
	const editedMarkdown = "Edited paragraph.\n\n- item 1\n- item 2\n- item 3\n- item 4\n- item 5\n"

	for _, tc := range []struct {
		name        string
		slug        string
		wantStatus  int
		hasRecovery bool
		request     func(t *testing.T, handler http.Handler, owner, artifactID string) (string, any)
	}{
		{
			name:       "an edit",
			slug:       "edit",
			wantStatus: http.StatusOK,
			request: func(_ *testing.T, _ http.Handler, _, artifactID string) (string, any) {
				return "/api/v1/artifacts/" + artifactID + "/edits", map[string]any{
					"ops": []map[string]any{{"op": "replace", "find": "Opening paragraph.", "with": "Edited paragraph."}},
				}
			},
		},
		{
			name:        "an upload",
			slug:        "upload",
			wantStatus:  http.StatusCreated,
			hasRecovery: true,
			request: func(t *testing.T, handler http.Handler, owner, _ string) (string, any) {
				t.Helper()
				return owner + "/artifacts", map[string]any{
					"name":         "notes.md",
					"content":      editedMarkdown,
					"precondition": uploadBaseNamed(t, handler, owner+"/artifacts", "notes.md"),
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var appendFault *failNextAppendStore
			handler, database, _ := newTestServer(t, testServerOptions{
				settle:                time.Hour,
				deferBlockIndexBlocks: bound,
				persistence: func(database *store.Store) docs.VersionedStore {
					appendFault = &failNextAppendStore{
						VersionedStore: docs.NewPgVersioned(database),
						failed:         make(map[string]error),
					}
					return appendFault
				},
			})
			createReferenceAPIProject(t, handler, "KEYS")
			issue := createSpecIssue(t, handler, "KEYS", "Issue spec.\n")
			owner := "/api/v1/issues/" + issue.Key

			first := uploadDocument(t, handler, owner, "notes.md", "Opening paragraph.\n")
			if indexed := blockIndexVersion(t, database, first.Artifact.ID); first.Version.Number != 1 || indexed == nil || *indexed != 1 {
				t.Fatalf("first upload wrote version %d with block index %v, want version 1 indexed", first.Version.Number, indexed)
			}
			second := uploadDocument(t, handler, owner, "notes.md", owedMarkdown)
			if indexed := blockIndexVersion(t, database, first.Artifact.ID); second.Version.Number != 2 || indexed != nil {
				t.Fatalf("second upload wrote version %d with block index %v, want version 2 owed", second.Version.Number, indexed)
			}

			target, body := tc.request(t, handler, owner, first.Artifact.ID)
			key := "owed-payment-" + tc.slug
			appendFault.arm(first.Artifact.ID, errors.New("simulated live update append failure"))

			failed := keyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
			if failed.Code != http.StatusInternalServerError {
				t.Fatalf("first attempt with append failure: status=%d body=%s, want 500", failed.Code, failed.Body.String())
			}
			if paid := blockIndexVersion(t, database, first.Artifact.ID); paid == nil || *paid != 2 {
				t.Fatalf("after failed requested write, block index stands at %v, want version 2 paid before the failure", paid)
			}
			if got := latestVersion(t, database, first.Artifact.ID).Number; got != 2 {
				t.Fatalf("after failed requested write, latest version = %d, want 2", got)
			}
			var keyRows int
			if err := database.Pool.QueryRow(context.Background(),
				`select count(*) from request_keys where idempotency_key = $1`, key,
			).Scan(&keyRows); err != nil {
				t.Fatalf("count request_keys for %s: %v", key, err)
			}
			if keyRows != 0 {
				t.Fatalf("request_keys holds %d row(s) after a failure before the requested version's commit, want 0", keyRows)
			}

			retried := keyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
			if retried.Code != tc.wantStatus || replayed(retried) {
				t.Fatalf("retry under same key: status=%d replayed=%v body=%s, want fresh %d (not %s)",
					retried.Code, replayed(retried), retried.Body.String(), tc.wantStatus, contracts.IdempotencyKeyCommitted)
			}
			if got := latestVersion(t, database, first.Artifact.ID).Number; got != 3 {
				t.Fatalf("after retry, latest version = %d, want 3", got)
			}
			if !committedAt(t, database, key) {
				t.Fatal("the requested version committed, and its key is not marked committed")
			}

			replay := keyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
			if replay.Code != tc.wantStatus || !replayed(replay) || replay.Body.String() != retried.Body.String() {
				t.Fatalf("repeat under committed key: status=%d replayed=%v body=%s, want replayed %d %s",
					replay.Code, replayed(replay), replay.Body.String(), tc.wantStatus, retried.Body.String())
			}
			if got := latestVersion(t, database, first.Artifact.ID).Number; got != 3 {
				t.Fatalf("after replay, latest version = %d, want 3", got)
			}

			loseAnswer(t, database, key)
			afterLost := keyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
			if tc.hasRecovery {
				if afterLost.Code != http.StatusCreated || !replayed(afterLost) {
					t.Fatalf("repeat after lost answer on upload: status=%d replayed=%v body=%s, want recovered 201",
						afterLost.Code, replayed(afterLost), afterLost.Body.String())
				}
			} else {
				if code, _ := refusalOf(t, afterLost); afterLost.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted {
					t.Fatalf("repeat after lost answer on edit: status=%d body=%s, want 409 %s",
						afterLost.Code, afterLost.Body.String(), contracts.IdempotencyKeyCommitted)
				}
			}
			if got := latestVersion(t, database, first.Artifact.ID).Number; got != 3 {
				t.Fatalf("after lost-answer repeat, latest version = %d, want 3", got)
			}
		})
	}
}

// Every BlockIndexOwedError answers the specified retryable 409 EARLIER_VERSION_INDEX_OWED with
// Retry-After: 1 across API versions, even when its Cause wraps docs.ErrServiceUnavailable or
// another document error, and never leaks raw internal/driver cause text into the HTTP response
// while preserving Cause/Unwrap. A failed read of whether the document owes an index knows no
// version and names none, and raced tries that ran out name docs.OwedIndexAttempts.
func TestBlockIndexOwedErrorAnswers409WithoutRawCause(t *testing.T) {
	t.Parallel()
	const artifactID = "11111111-1111-1111-1111-111111111111"
	const driverMarker = "pgx-internal-driver-marker-8072"
	const outerMarker = "outer-internal-wrapper-marker-8072"
	const readMarker = "owed-read-marker-8072"

	serviceUnavailableCause := fmt.Errorf("read live blocks: %w", docs.ErrServiceUnavailable)
	unloadableCause := fmt.Errorf("load stored history: %w", docs.ErrDocumentUnloadable)
	newerContentCause := fmt.Errorf("decode live tree: %w", docs.ErrDocNewerContent)
	schemaCause := fmt.Errorf("validate live tree: %w", docs.ErrDocSchema)
	driverCause := errors.New("ERROR: deadlock detected (SQLSTATE 40P01): " + driverMarker)
	readCause := errors.New("read whether the document owes a block index: conn busy " + readMarker)

	for _, tc := range []struct {
		name      string
		err       error
		cause     error
		forbidden []string
		// holds is words the answer's message must hold.
		holds []string
	}{
		{
			name:      "service unavailable cause",
			err:       &docs.BlockIndexOwedError{ArtifactID: artifactID, Version: 2, Cause: serviceUnavailableCause},
			cause:     docs.ErrServiceUnavailable,
			forbidden: []string{"read live blocks", docs.ErrServiceUnavailable.Error()},
		},
		{
			name:      "nested document unloadable cause",
			err:       &docs.BlockIndexOwedError{ArtifactID: artifactID, Version: 2, Cause: unloadableCause},
			cause:     docs.ErrDocumentUnloadable,
			forbidden: []string{"load stored history"},
		},
		{
			name:      "nested newer content cause",
			err:       &docs.BlockIndexOwedError{ArtifactID: artifactID, Version: 2, Cause: newerContentCause},
			cause:     docs.ErrDocNewerContent,
			forbidden: []string{"decode live tree"},
		},
		{
			name:      "nested schema error cause",
			err:       &docs.BlockIndexOwedError{ArtifactID: artifactID, Version: 2, Cause: schemaCause},
			cause:     docs.ErrDocSchema,
			forbidden: []string{"validate live tree"},
		},
		{
			name:      "internal driver marker cause",
			err:       fmt.Errorf("wrap %s: %w", outerMarker, &docs.BlockIndexOwedError{ArtifactID: artifactID, Version: 2, Cause: driverCause}),
			cause:     driverCause,
			forbidden: []string{driverMarker, "SQLSTATE 40P01", outerMarker},
		},
		{
			name:      "a failed read of whether the document owes, with no version known",
			err:       &docs.BlockIndexOwedError{ArtifactID: artifactID, Cause: readCause},
			cause:     readCause,
			forbidden: []string{readMarker, "version 0"},
			holds:     []string{"could not read whether an earlier version of document " + artifactID},
		},
		{
			name:  "exhausted raced tries",
			err:   &docs.BlockIndexOwedError{ArtifactID: artifactID},
			holds: []string{"after each of this write's " + strconv.Itoa(docs.OwedIndexAttempts) + " payments"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !errors.Is(tc.err, docs.ErrBlockIndexOwed) {
				t.Fatalf("errors.Is(%v, ErrBlockIndexOwed) = false, want true", tc.err)
			}
			if tc.cause != nil && !errors.Is(tc.err, tc.cause) {
				t.Fatalf("errors.Is(%v, %v) = false, want true (Cause/Unwrap must be preserved)", tc.err, tc.cause)
			}
			for _, version := range []apiVersion{0, apiV1, apiV2} {
				write := func(w http.ResponseWriter, r *http.Request) {
					(&server{}).writeHandlerError(w, r, tc.err)
				}
				if version != 0 {
					write = withAPIVersion(version, write)
				}
				recorder := httptest.NewRecorder()
				write(recorder, httptest.NewRequest(http.MethodPost, "/api/scratch", nil))
				if recorder.Code != http.StatusConflict {
					t.Errorf("version %d: status = %d, want 409 (body %s)", version, recorder.Code, recorder.Body.String())
				}
				if retryAfter := recorder.Header().Get("Retry-After"); retryAfter != "1" {
					t.Errorf("version %d: Retry-After = %q, want \"1\"", version, retryAfter)
				}
				var body errorBody
				if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
					t.Fatalf("version %d: decode %s: %v", version, recorder.Body.String(), err)
				}
				if body.Code != "EARLIER_VERSION_INDEX_OWED" {
					t.Errorf("version %d: code = %q, want EARLIER_VERSION_INDEX_OWED", version, body.Code)
				}
				if body.Error == "" {
					t.Errorf("version %d: error message is empty", version)
				}
				for _, needle := range tc.forbidden {
					if strings.Contains(recorder.Body.String(), needle) {
						t.Errorf("version %d: response body %s leaked internal text %q", version, recorder.Body.String(), needle)
					}
				}
				for _, needle := range tc.holds {
					if !strings.Contains(body.Error, needle) {
						t.Errorf("version %d: error message %q does not hold %q", version, body.Error, needle)
					}
				}
			}
		})
	}
}

// Uploading over a known retired document whose latest version still owes its block index must
// answer 409 DOCUMENT_RETIRED without paying the retired document's block-index debt.
func TestUploadOverRetiredOwedDocumentRefusesWithoutPayingDebt(t *testing.T) {
	t.Parallel()
	const bound = 5
	const owedMarkdown = "Opening paragraph.\n\n- item 1\n- item 2\n- item 3\n- item 4\n- item 5\n"

	for _, tc := range []struct {
		name  string
		owner func(t *testing.T, handler http.Handler) string
	}{
		{
			name: "an issue document",
			owner: func(t *testing.T, handler http.Handler) string {
				t.Helper()
				issue := createSpecIssue(t, handler, "RET", "Issue spec.\n")
				return "/api/v1/issues/" + issue.Key
			},
		},
		{
			name: "a project document",
			owner: func(_ *testing.T, _ http.Handler) string {
				return "/api/v1/projects/RET"
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{
				settle:                time.Hour,
				deferBlockIndexBlocks: bound,
			})
			createReferenceAPIProject(t, handler, "RET")
			owner := tc.owner(t, handler)

			first := uploadDocument(t, handler, owner, "notes.md", "Opening paragraph.\n")
			if indexed := blockIndexVersion(t, database, first.Artifact.ID); first.Version.Number != 1 || indexed == nil || *indexed != 1 {
				t.Fatalf("first upload wrote version %d with block index %v, want version 1 indexed", first.Version.Number, indexed)
			}
			second := uploadDocument(t, handler, owner, "notes.md", owedMarkdown)
			if indexed := blockIndexVersion(t, database, first.Artifact.ID); second.Version.Number != 2 || indexed != nil {
				t.Fatalf("second upload wrote version %d with block index %v, want version 2 owed", second.Version.Number, indexed)
			}

			retireTestDocument(t, database, first.Artifact.ID)

			refused := dispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{
				"name":    "notes.md",
				"content": "Replacement text.\n",
			}, "alice")
			if refused.Code != http.StatusConflict || responseCode(t, refused) != "DOCUMENT_RETIRED" {
				t.Fatalf("upload over retired owed document: status=%d body=%s, want 409 DOCUMENT_RETIRED", refused.Code, refused.Body.String())
			}
			if got := latestVersion(t, database, first.Artifact.ID).Number; got != 2 {
				t.Fatalf("latest version after refused upload = %d, want 2", got)
			}
			if indexed := blockIndexVersion(t, database, first.Artifact.ID); indexed != nil {
				t.Fatalf("refused upload over retired document paid its block index (stands at version %d), want debt left unpaid", *indexed)
			}
		})
	}
}

// Two first uploads of one name, each of more blocks than the block bound: the replacing upload's
// lookup before its transaction finds no document (uploadedDocumentID), and the creating upload,
// landing between that lookup and the replacing upload's owner lock, creates the document, whose
// version 1 owes its block index, and commits. Only then does the replacing upload's transaction
// take the issue's owner lock and find that document, and it must pay version 1's index before it
// writes version 2 (storeAfterPayingOwedIndex): version 1's block_refs rows carry created_version
// 1, document_indexed_versions holds 1, and version 2 stands.
//
// The order is held, not timed: the test holds the issue's owner lock, queues the creating upload
// behind it and then the replacing one, each on a connection of its own whose backend it watches
// (oneConnectionHandler, storetest.WaitForQueuedBehind), and releases the lock, which Postgres
// grants in the order the two queued. Each upload's lookup reads the pool before its transaction
// opens, while nothing stands under the name. An upload that reads the debt under its owner lock
// only for a document its lookup found writes version 2 over version 1's debt, and fails at
// version 1's rows and version 1's indexed version.
func TestAFirstUploadThatFindsAnotherUploadsOwedDocumentUnderItsLockPaysItBeforeItWrites(t *testing.T) {
	t.Parallel()
	ctx := uploadLockContext(t)
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "RACE")
	mentioned := createReferenceAPIIssue(t, handler, "RACE")
	holder := createSpecIssue(t, handler, "RACE", "The racing uploads' issue.\n")
	path := "/api/v1/issues/" + holder.Key + "/artifacts"
	creatingText := deferralList(itemsOverTheBlockBound, "dispatch://"+mentioned.Key)
	replacingText := "The replacing upload's paragraph.\n\n" + creatingText

	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of the issue's owner lock: %v", err)
	}
	defer hold.Rollback(context.Background())
	if err := store.LockOwner(ctx, hold, store.IssueOwner(holder.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	creating := startQueuedFirstUpload(t, deps, hold, "the creating upload", path, creatingText)
	replacing := startQueuedFirstUpload(t, deps, hold, "the replacing upload", path, replacingText)
	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("release the issue's owner lock: %v", err)
	}
	created := queuedFirstUploadWrote(t, "the creating upload", awaitResponse(t, creating), 1)
	replaced := queuedFirstUploadWrote(t, "the replacing upload", awaitResponse(t, replacing), 2)
	if replaced.Artifact.ID != created.Artifact.ID {
		t.Fatalf("the replacing upload wrote document %s and the creating upload %s, want one document: the case proves nothing", replaced.Artifact.ID, created.Artifact.ID)
	}
	document := created.Artifact.ID
	// The replacing upload stays above the deployed block bound, with no reconciliation tick.
	if indexed := blockIndexVersion(t, database, document); indexed != nil {
		t.Fatalf("version 2's write left the blocks standing at version %d, want them owed above the bound: the case proves nothing", *indexed)
	}

	rows := owedMentionRows(t, database, document, mentioned.Key)
	if len(rows) == 0 || slices.ContainsFunc(rows, func(created int64) bool { return created != 1 }) {
		t.Errorf("version 1's rows: the block_refs rows of version 1's mention of %s carry created_version %v, want at least one and each 1", mentioned.Key, rows)
	} else {
		t.Logf("version 1's rows: the block_refs rows of version 1's mention of %s carry created_version %v", mentioned.Key, rows)
	}
	indexed := owedIndexedVersions(t, database, document)
	if !slices.Contains(indexed, 1) {
		t.Errorf("version 1's indexed version: document_indexed_versions holds versions %v of the document, want 1 among them", indexed)
	} else {
		t.Logf("version 1's indexed version: document_indexed_versions holds versions %v of the document", indexed)
	}
	if latest := latestVersion(t, database, document).Number; latest != 2 {
		t.Errorf("version 2 stands: the document's latest version is %d, want 2", latest)
	} else {
		t.Logf("version 2 stands: the document's latest version is 2")
	}
}

// startQueuedFirstUpload sends an upload of content to path as alice, naming no token, through a
// handler of one connection of its own (oneConnectionHandler), on a goroutine of its own, and
// waits until that connection's backend queues behind the lock hold holds; what names the upload.
// It fails the test where the upload answers before it queues, since such an upload never waited
// on that lock.
func startQueuedFirstUpload(t *testing.T, deps Deps, hold pgx.Tx, what, path, content string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	through, pid := oneConnectionHandler(t, deps)
	request := newDispatchRequest(t, http.MethodPost, path, map[string]any{"name": "long.md", "content": content}, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		through.ServeHTTP(response, request)
		answered <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
		t.Fatalf("%s answered %d before it queued behind the issue's owner lock: %s", what, response.Code, response.Body.String())
	}
	t.Logf("%s queued behind the issue's owner lock on backend %d", what, pid)
	return answered
}

// queuedFirstUploadWrote is what an upload the test queued wrote, which must be version: an upload
// that wrote another took the issue's owner lock out of the order the two queued, and the case
// proves nothing.
func queuedFirstUploadWrote(t *testing.T, what string, response *httptest.ResponseRecorder, version int) uploadedArtifact {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s answered %d, want 201: %s", what, response.Code, response.Body.String())
	}
	uploaded := decodeBody[uploadedArtifact](t, response)
	if uploaded.Version.Number != version {
		t.Fatalf("%s wrote version %d, want %d: the uploads did not take the lock in the order they queued, and the case proves nothing", what, uploaded.Version.Number, version)
	}
	t.Logf("%s answered 201 with version %d of document %s", what, version, uploaded.Artifact.ID)
	return uploaded
}

// owedMentionRows is the created_version of each block_refs row of document that mentions the
// issue mentioned, in block order.
func owedMentionRows(t *testing.T, database *store.Store, document, mentioned string) []int64 {
	t.Helper()
	var rows []int64
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(created_version order by block_id), '{}') from block_refs
		where artifact_id = $1::uuid and kind = 'mentions' and to_id = $2
	`, document, mentioned).Scan(&rows); err != nil {
		t.Fatalf("read the block_refs rows of %s's mention of %s: %v", document, mentioned, err)
	}
	return rows
}

// owedIndexedVersions is every version document_indexed_versions holds of document, in order.
func owedIndexedVersions(t *testing.T, database *store.Store, document string) []int64 {
	t.Helper()
	var versions []int64
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(version order by version), '{}') from document_indexed_versions where artifact_id = $1::uuid
	`, document).Scan(&versions); err != nil {
		t.Fatalf("read the indexed versions of %s: %v", document, err)
	}
	return versions
}

// A payment of an earlier version's owed block index that fails with a cause that a document's
// own error answers 503 (docs.ErrServiceUnavailable) refuses the write as the debt's retryable
// refusal through each route that pays first: the edit route (POST /api/v1/artifacts/{id}/edits)
// and the upload route (POST /api/v1/issues/{key}/artifacts) each answer 409
// EARLIER_VERSION_INDEX_OWED with Retry-After: 1, in a body that holds no word of the cause, and
// write no version n+1. The test hook failed-payment fails the pass that pays
// (docs.FaultFailedPayment); that its failure carries the cause is the case's premise, read from
// the document service's line of the failed payment. An answer that let the cause's own code win
// answers 503 DOC_SERVICE_UNAVAILABLE and fails at the status, the code and Retry-After, and a
// message that rendered the cause fails at the body.
func TestAFailedPaymentWhoseCauseIsTheServiceUnavailableIsRefused409ByEachRoute(t *testing.T) {
	t.Parallel()
	const bound = 5
	const owedMarkdown = "Opening paragraph.\n\n- item 1\n- item 2\n- item 3\n- item 4\n- item 5\n"
	const editedMarkdown = "Edited paragraph.\n\n- item 1\n- item 2\n- item 3\n- item 4\n- item 5\n"

	for _, tc := range []struct {
		name    string
		request func(t *testing.T, handler http.Handler, owner, artifactID string) (string, any)
	}{
		{
			name: "the edit route",
			request: func(_ *testing.T, _ http.Handler, _, artifactID string) (string, any) {
				return "/api/v1/artifacts/" + artifactID + "/edits", map[string]any{
					"ops": []map[string]any{{"op": "replace", "find": "Opening paragraph.", "with": "Edited paragraph."}},
				}
			},
		},
		{
			name: "the upload route",
			request: func(t *testing.T, handler http.Handler, owner, _ string) (string, any) {
				t.Helper()
				return owner + "/artifacts", map[string]any{
					"name":         "notes.md",
					"content":      editedMarkdown,
					"precondition": uploadBaseNamed(t, handler, owner+"/artifacts", "notes.md"),
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, database, documents, logs := owedFaultServer(t, bound)
			createReferenceAPIProject(t, handler, "OWED")
			issue := createSpecIssue(t, handler, "OWED", "Issue spec.\n")
			owner := "/api/v1/issues/" + issue.Key

			first := uploadDocument(t, handler, owner, "notes.md", "Opening paragraph.\n")
			if indexed := blockIndexVersion(t, database, first.Artifact.ID); first.Version.Number != 1 || indexed == nil || *indexed != 1 {
				t.Fatalf("first upload wrote version %d with block index %v, want version 1 indexed", first.Version.Number, indexed)
			}
			second := uploadDocument(t, handler, owner, "notes.md", owedMarkdown)
			if indexed := blockIndexVersion(t, database, first.Artifact.ID); second.Version.Number != 2 || indexed != nil {
				t.Fatalf("second upload wrote version %d with block index %v, want version 2 owed", second.Version.Number, indexed)
			}
			if err := documents.ArmOwedVersionFaultForTest(first.Artifact.ID, docs.FaultFailedPayment); err != nil {
				t.Fatalf("arm %s on %s: %v", docs.FaultFailedPayment, first.Artifact.ID, err)
			}

			target, body := tc.request(t, handler, owner, first.Artifact.ID)
			refused := dispatchRequest(t, handler, http.MethodPost, target, body, "alice")
			const unpaid = "dispatch: a version write could not pay the block index an earlier version owes"
			if line := logs.Lines(unpaid); !strings.Contains(line, "artifact="+first.Artifact.ID) || !strings.Contains(line, docs.ErrServiceUnavailable.Error()) {
				t.Fatalf("the document service logged no %q line naming %s with the cause %q: the test hook failed no payment with that cause, and the case proves nothing; the lines: %q",
					unpaid, first.Artifact.ID, docs.ErrServiceUnavailable.Error(), line)
			}
			code, retryAfter := responseCode(t, refused), refused.Header().Get("Retry-After")
			t.Logf("%s: POST %s answered status %d, code %s, Retry-After %q", tc.name, target, refused.Code, code, retryAfter)
			if refused.Code != http.StatusConflict || code != "EARLIER_VERSION_INDEX_OWED" || retryAfter != "1" {
				t.Errorf("the refusal: %s answered %d %s with Retry-After %q, want 409 EARLIER_VERSION_INDEX_OWED with Retry-After \"1\"", tc.name, refused.Code, code, retryAfter)
			}
			for _, cause := range []string{docs.ErrServiceUnavailable.Error(), "failed-payment", "fails the pass"} {
				if strings.Contains(refused.Body.String(), cause) {
					t.Errorf("the body: %s's refusal %s holds the cause's words %q", tc.name, refused.Body.String(), cause)
				}
			}
			if latest := latestVersion(t, database, first.Artifact.ID).Number; latest != 2 {
				t.Errorf("no version n+1: the document's latest version is %d after the refusal, want 2", latest)
			}
			if indexed := blockIndexVersion(t, database, first.Artifact.ID); indexed != nil {
				t.Errorf("no version n+1: the block index stands at version %d after the refusal, want version 2 still owed", *indexed)
			}
		})
	}
}

// owedFaultServer builds a document service with per-document faults and a private log. Its block
// bound is bound. Its settlement delay is an hour, so no timer settles a document during the case.
func owedFaultServer(t *testing.T, bound int) (http.Handler, *store.Store, *docs.Service, *storetest.LockedLog) {
	t.Helper()
	database := storetest.Open(t)
	logs := &storetest.LockedLog{}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: testOrigins, Settle: time.Hour, TestHooks: true,
		DeferBlockIndexBlocks: bound, Logger: slog.New(slog.NewTextHandler(logs, nil)),
	})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	seedPeople(t, database, "alice", "bob")
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: headerIdentity(database), AgentTokens: sharedAgentTokens(t, "agent-token"),
		Docs: documents, Events: broker, ServerURL: testServerURL,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	t.Cleanup(Register(mux, t.Context(), deps).Wait)
	return mux, database, documents, logs
}

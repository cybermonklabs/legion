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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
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

// The documents the tests of an owed version write, on a server whose block bound is
// owedVersionBound (docs.Deps.DeferBlockIndexBlocks): version 1, owedFirstMarkdown, a paragraph
// under the bound, which its own write indexes; version 2, owedSecondMarkdown, the paragraph and a
// list of more blocks than the bound, which leaves its block index owed (uploadOwedVersionTwo); and
// owedEditedMarkdown, version 2 with its paragraph edited, which the routes write over version 2's
// debt (owedVersionWrites).
const (
	owedVersionBound   = 5
	owedFirstMarkdown  = "Opening paragraph.\n"
	owedSecondMarkdown = "Opening paragraph.\n\n- item 1\n- item 2\n- item 3\n- item 4\n- item 5\n"
	owedEditedMarkdown = "Edited paragraph.\n\n- item 1\n- item 2\n- item 3\n- item 4\n- item 5\n"
)

// The document service's lines these tests read (docs.Service.WriteAfterPayingOwedBlockIndex and
// its payment): a try that found a debt under its owner lock and rolled back, a write refused once
// each of docs.OwedIndexAttempts tries found one, a payment that failed, and a payment that left
// the debt because the document's live text is ahead of its latest version.
const (
	owedRacedLine     = "dispatch: a version write found an earlier version owing its block index under its owner lock and rolled back"
	owedRefusedLine   = "dispatch: a version write was refused: another write left an earlier version owing its block index at each of its tries"
	owedUnpaidLine    = "dispatch: a version write could not pay the block index an earlier version owes"
	owedLiveAheadLine = "dispatch: a version write goes on over the block index an earlier version owes: the document's live text is ahead of that version"
)

// owedVersionWrite is one route that writes a document's next version, owedEditedMarkdown, over
// version 2's debt: what a test calls it, the slug a keyed request's Idempotency-Key names it by,
// the status it answers once it writes, whether a keyed repeat after a lost answer is recovered
// (an upload's is, and an edit's is refused contracts.IdempotencyKeyCommitted), and its request to
// document artifactID of owner: the target and the body.
type owedVersionWrite struct {
	name        string
	slug        string
	wantStatus  int
	hasRecovery bool
	request     func(t *testing.T, handler http.Handler, owner, artifactID string) (string, map[string]any)
}

// owedVersionWrites are the edit route (POST /api/v1/artifacts/{id}/edits) and the upload route
// (POST /api/v1/issues/{key}/artifacts), the upload naming the token of the version it replaces.
var owedVersionWrites = []owedVersionWrite{
	{
		name:       "the edit route",
		slug:       "edit",
		wantStatus: http.StatusOK,
		request: func(_ *testing.T, _ http.Handler, _, artifactID string) (string, map[string]any) {
			return "/api/v1/artifacts/" + artifactID + "/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "Opening paragraph.", "with": "Edited paragraph."}},
			}
		},
	},
	{
		name:        "the upload route",
		slug:        "upload",
		wantStatus:  http.StatusCreated,
		hasRecovery: true,
		request: func(t *testing.T, handler http.Handler, owner, _ string) (string, map[string]any) {
			t.Helper()
			return owner + "/artifacts", map[string]any{
				"name":         "notes.md",
				"content":      owedEditedMarkdown,
				"precondition": uploadBaseNamed(t, handler, owner+"/artifacts", "notes.md"),
			}
		},
	},
}

// uploadOwedVersionTwo uploads notes.md to owner twice as alice, each upload naming the token of
// the version it replaces: version 1, owedFirstMarkdown, which its own write indexes, and version
// 2, owedSecondMarkdown, of more blocks than owedVersionBound, which leaves its block index owed.
// It fails the test unless version 1's blocks stand at 1 and version 2's are owed, and answers the
// document's id.
func uploadOwedVersionTwo(t *testing.T, handler http.Handler, database *store.Store, owner string) string {
	t.Helper()
	first := uploadDocument(t, handler, owner, "notes.md", owedFirstMarkdown)
	if indexed := blockIndexVersion(t, database, first.Artifact.ID); first.Version.Number != 1 || indexed == nil || *indexed != 1 {
		t.Fatalf("first upload wrote version %d with block index %v, want version 1 indexed", first.Version.Number, indexed)
	}
	second := uploadDocument(t, handler, owner, "notes.md", owedSecondMarkdown)
	if indexed := blockIndexVersion(t, database, first.Artifact.ID); second.Version.Number != 2 || indexed != nil {
		t.Fatalf("second upload wrote version %d with block index %v, want version 2 owed", second.Version.Number, indexed)
	}
	return first.Artifact.ID
}

func testOwedVersionPaymentTransactionPlans(t *testing.T) {
	for _, route := range owedVersionWrites {
		t.Run(route.slug, func(t *testing.T) {
			database := storetest.Open(t)
			trace := new(lockstep.PlanTrace)
			traced := storetest.TracedStore(t, database, trace)
			handler, _, deps := newTestServer(t, testServerOptions{
				store: traced, settle: time.Hour, deferBlockIndexBlocks: owedVersionBound, documentTestHooks: true,
			})
			createReferenceAPIProject(t, handler, "PAYPLAN")
			issue := createSpecIssue(t, handler, "PAYPLAN", "Issue spec.\n")
			owner := "/api/v1/issues/" + issue.Key
			document := uploadOwedVersionTwo(t, handler, database, owner)
			target, body := route.request(t, handler, owner, document)
			documents := deps.Docs.(*docs.Service)
			payments := 0
			if err := documents.AfterOwedIndexPassForTest(func(pass docs.OwedIndexPass) {
				if pass.ArtifactID != document || pass.Version != 2 {
					t.Errorf("the payment indexed %s at version %d, want %s at version 2", pass.ArtifactID, pass.Version, document)
				}
				payments++
				lockstep.RequireTransactionPlan(t, database, trace, route.slug+" owed-index payment")
			}); err != nil {
				t.Fatal(err)
			}
			trace.Begin()
			response := dispatchRequest(t, handler, http.MethodPost, target, body, "alice")
			if response.Code != route.wantStatus {
				t.Fatalf("the requested write answered %d: %s", response.Code, response.Body.String())
			}
			if payments != 1 {
				t.Fatalf("the requested write committed %d payments, want one", payments)
			}
			if latest := latestVersion(t, database, document).Number; latest != 3 {
				t.Fatalf("the requested write left version %d, want 3 after its payment", latest)
			}
			if indexed := owedIndexedVersions(t, database, document); !slices.Equal(indexed, []int64{1, 2}) {
				t.Fatalf("indexed versions = %v, want [1 2] with version 3 still owed", indexed)
			}
		})
	}
}

// armOwedFault arms fault on the version writes of document through the test-hook route
// (PUT /api/v1/artifacts/{id}/_test/owed-version-faults/{fault}), which must answer 204.
func armOwedFault(t *testing.T, handler http.Handler, document string, fault docs.OwedVersionFault) {
	t.Helper()
	armed := dispatchRequest(t, handler, http.MethodPut, "/api/v1/artifacts/"+document+"/_test/owed-version-faults/"+string(fault), nil, "alice")
	if armed.Code != http.StatusNoContent {
		t.Fatalf("arm %s on %s: status=%d body=%s, want 204", fault, document, armed.Code, armed.Body.String())
	}
}

// owedLinesOf is each line of logs that holds message, names document and holds each of fields,
// each as a whole field of the line (artifact=<document>, version=2), trimmed.
func owedLinesOf(logs *storetest.LockedLog, message, document string, fields ...string) []string {
	var lines []string
	for line := range strings.Lines(logs.Lines(message)) {
		held := strings.Fields(line)
		if !slices.Contains(held, "artifact="+document) {
			continue
		}
		if slices.ContainsFunc(fields, func(field string) bool { return !slices.Contains(held, field) }) {
			continue
		}
		lines = append(lines, strings.TrimSpace(line))
	}
	return lines
}

// Paying an earlier version's owed block index commits maintenance in its own transaction ahead of
// the requested write, and must not mark the caller's Idempotency-Key committed
// (store.WithoutBeforeCommit in docs' payOwedVersion). When the requested edit or upload fails
// after that payment committed and before its own commit, retrying the same key must not answer
// 409 KEY_COMMITTED; it must write the requested version once, mark the key committed then, and
// preserve normal replay and lost-answer handling for the version that really committed.
func TestOwedIndexPaymentDoesNotMarkIdempotencyKeyCommitted(t *testing.T) {
	t.Parallel()
	for _, tc := range owedVersionWrites {
		t.Run(tc.name, func(t *testing.T) {
			var appendFault *failNextAppendStore
			handler, database, _ := newTestServer(t, testServerOptions{
				settle:                time.Hour,
				deferBlockIndexBlocks: owedVersionBound,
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
			document := uploadOwedVersionTwo(t, handler, database, owner)

			target, body := tc.request(t, handler, owner, document)
			key := "owed-payment-" + tc.slug
			appendFault.arm(document, errors.New("simulated live update append failure"))

			failed := keyedRequest(t, handler, http.MethodPost, target, body, "alice", key)
			if failed.Code != http.StatusInternalServerError {
				t.Fatalf("first attempt with append failure: status=%d body=%s, want 500", failed.Code, failed.Body.String())
			}
			if paid := blockIndexVersion(t, database, document); paid == nil || *paid != 2 {
				t.Fatalf("after failed requested write, block index stands at %v, want version 2 paid before the failure", paid)
			}
			if got := latestVersion(t, database, document).Number; got != 2 {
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
			if got := latestVersion(t, database, document).Number; got != 3 {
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
			if got := latestVersion(t, database, document).Number; got != 3 {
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
			if got := latestVersion(t, database, document).Number; got != 3 {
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
			holds: []string{"at each of this write's " + strconv.Itoa(docs.OwedIndexAttempts) + " tries"},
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
				deferBlockIndexBlocks: owedVersionBound,
			})
			createReferenceAPIProject(t, handler, "RET")
			owner := tc.owner(t, handler)

			document := uploadOwedVersionTwo(t, handler, database, owner)

			retireTestDocument(t, database, document)

			refused := dispatchRequest(t, handler, http.MethodPost, owner+"/artifacts", map[string]any{
				"name":    "notes.md",
				"content": "Replacement text.\n",
			}, "alice")
			if refused.Code != http.StatusConflict || responseCode(t, refused) != "DOCUMENT_RETIRED" {
				t.Fatalf("upload over retired owed document: status=%d body=%s, want 409 DOCUMENT_RETIRED", refused.Code, refused.Body.String())
			}
			if got := latestVersion(t, database, document).Number; got != 2 {
				t.Fatalf("latest version after refused upload = %d, want 2", got)
			}
			if indexed := blockIndexVersion(t, database, document); indexed != nil {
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

	var rows []int
	for _, row := range readBlockRefs(t, database, document) {
		if row.Kind == "mentions" && row.ToID == mentioned.Key {
			rows = append(rows, row.CreatedVersion)
		}
	}
	if len(rows) == 0 || slices.ContainsFunc(rows, func(created int) bool { return created != 1 }) {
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
// (docs.FaultFailedPayment), armed through its route
// (PUT /api/v1/artifacts/{id}/_test/owed-version-faults/failed-payment); that its failure carries
// the cause is the case's premise, read from the document service's line of the failed payment.
// An answer that let the cause's own code win answers 503 DOC_SERVICE_UNAVAILABLE and fails at the
// status, the code and Retry-After, and a message that rendered the cause fails at the body.
func TestAFailedPaymentWhoseCauseIsTheServiceUnavailableIsRefused409ByEachRoute(t *testing.T) {
	t.Parallel()
	for _, tc := range owedVersionWrites {
		t.Run(tc.name, func(t *testing.T) {
			logs := &storetest.LockedLog{}
			handler, database, _ := newTestServer(t, testServerOptions{
				settle:                time.Hour,
				deferBlockIndexBlocks: owedVersionBound,
				testHooks:             true,
				documentTestHooks:     true,
				documentLogger:        slog.New(slog.NewTextHandler(logs, nil)),
			})
			createReferenceAPIProject(t, handler, "OWED")
			issue := createSpecIssue(t, handler, "OWED", "Issue spec.\n")
			owner := "/api/v1/issues/" + issue.Key
			document := uploadOwedVersionTwo(t, handler, database, owner)
			armOwedFault(t, handler, document, docs.FaultFailedPayment)

			target, body := tc.request(t, handler, owner, document)
			refused := dispatchRequest(t, handler, http.MethodPost, target, body, "alice")
			unpaid := owedLinesOf(logs, owedUnpaidLine, document)
			if len(unpaid) == 0 || !strings.Contains(unpaid[0], docs.ErrServiceUnavailable.Error()) {
				t.Fatalf("the document service logged no %q line naming %s with the cause %q: the test hook failed no payment with that cause, and the case proves nothing; its lines naming the document: %q",
					owedUnpaidLine, document, docs.ErrServiceUnavailable.Error(), unpaid)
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
			if latest := latestVersion(t, database, document).Number; latest != 2 {
				t.Errorf("no version n+1: the document's latest version is %d after the refusal, want 2", latest)
			}
			if indexed := blockIndexVersion(t, database, document); indexed != nil {
				t.Errorf("no version n+1: the block index stands at version %d after the refusal, want version 2 still owed", *indexed)
			}
		})
	}
}

// owedRig is a server of the route tests below (newTestServer): block bound owedVersionBound, no
// settlement for an hour, the document service's test hooks on and its lines in logs, and owner,
// an issue of a project of its own that holds no document yet.
type owedRig struct {
	handler   http.Handler
	database  *store.Store
	deps      Deps
	documents *docs.Service
	logs      *storetest.LockedLog
	owner     string
}

func newOwedRig(t *testing.T, project string) *owedRig {
	t.Helper()
	logs := &storetest.LockedLog{}
	handler, database, deps := newTestServer(t, testServerOptions{
		settle:                time.Hour,
		deferBlockIndexBlocks: owedVersionBound,
		documentTestHooks:     true,
		documentLogger:        slog.New(slog.NewTextHandler(logs, nil)),
	})
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's document service is a %T, not a *docs.Service", deps.Docs)
	}
	createReferenceAPIProject(t, handler, project)
	issue := createSpecIssue(t, handler, project, "Issue spec.\n")
	return &owedRig{handler: handler, database: database, deps: deps, documents: documents, logs: logs, owner: "/api/v1/issues/" + issue.Key}
}

// moveLiveTextAhead moves document's live text past its latest version, 2, through the live
// room's own call (insertLiveBlocks), which writes no version: the payment of version 2's debt
// then leaves it owed, as the block-index reconciliation does, until a version holds that text.
func (rig *owedRig) moveLiveTextAhead(t *testing.T, document string) {
	t.Helper()
	if err := insertLiveBlocks(rig.database, rig.deps.Docs, document, "Typing no version holds yet.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("move the live text of %s past version 2: %v", document, err)
	}
	if latest := latestVersion(t, rig.database, document).Number; latest != 2 {
		t.Fatalf("the live write left version %d the latest, want 2 with the live text past it: the case proves nothing", latest)
	}
}

// requireTheKeptPayment fails the test, as a case that proves nothing, unless the document
// service logged that a payment left version's debt because the live text is ahead of it.
func (rig *owedRig) requireTheKeptPayment(t *testing.T, document string, version int) {
	t.Helper()
	skipped := owedLinesOf(rig.logs, owedLiveAheadLine, document, "version="+strconv.Itoa(version))
	if len(skipped) == 0 {
		t.Fatalf("no line of the document service says %q naming document %s and version %d, so no payment kept that version's debt, and the case proves nothing; its lines naming the document: %q",
			owedLiveAheadLine, document, version, owedLinesOf(rig.logs, owedLiveAheadLine, document))
	}
	t.Logf("the payment kept version %d's debt: %s", version, skipped[0])
}

// recordPasses records, from now on, the version of each pass over document's owed block index
// that commits (docs.Service.AfterOwedIndexPassForTest), and answers a read of them in order.
func (rig *owedRig) recordPasses(t *testing.T, document string) func() []int {
	t.Helper()
	var mu sync.Mutex
	var paid []int
	if err := rig.documents.AfterOwedIndexPassForTest(func(pass docs.OwedIndexPass) {
		if pass.ArtifactID != document {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		paid = append(paid, pass.Version)
	}); err != nil {
		t.Fatalf("set the hook of the owed index's passes: %v", err)
	}
	return func() []int {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(paid)
	}
}

// owedLanding is one version a landing wrote (landBeforeTries): the upload's answer, and whether
// the document's block index was owed right after it.
type owedLanding struct {
	answer *httptest.ResponseRecorder
	owed   bool
}

// landBeforeTries sets the hook the document service runs before each try of a version write,
// once that try's payment is made (docs.Service.BeforeOwedVersionTryForTest), to land a version
// between the payment and the try's owner lock before each of the next tries tries: an upload of
// notes.md to owner as alice, naming no token, of more blocks than owedVersionBound, so it owes
// its block index. The landing uploads run the same hook, which lands nothing for them. It
// answers a read of how many tries the hook ran before, the landings' own left out, and of each
// landing, in order.
func (rig *owedRig) landBeforeTries(t *testing.T, tries int) func() (int, []owedLanding) {
	t.Helper()
	var mu sync.Mutex
	var landing bool
	var ran int
	var landed []owedLanding
	if err := rig.documents.BeforeOwedVersionTryForTest(func() {
		mu.Lock()
		if landing {
			mu.Unlock()
			return
		}
		ran++
		if len(landed) >= tries {
			mu.Unlock()
			return
		}
		landing = true
		markdown := owedSecondMarkdown + fmt.Sprintf("\nThe paragraph landing %d adds between a payment and a lock.\n", len(landed)+1)
		mu.Unlock()
		answer := dispatchRequest(t, rig.handler, http.MethodPost, rig.owner+"/artifacts", map[string]any{"name": "notes.md", "content": markdown}, "alice")
		owed := false
		if answer.Code == http.StatusCreated {
			owed = blockIndexVersion(t, rig.database, decodeBody[uploadedArtifact](t, answer).Artifact.ID) == nil
		}
		mu.Lock()
		defer mu.Unlock()
		landing = false
		landed = append(landed, owedLanding{answer: answer, owed: owed})
	}); err != nil {
		t.Fatalf("set the hook a version write runs before each try: %v", err)
	}
	return func() (int, []owedLanding) {
		mu.Lock()
		defer mu.Unlock()
		return ran, slices.Clone(landed)
	}
}

// requireLandings fails the test, as a case that proves nothing, unless at least one version
// landed and the landings answered 201 with versions first, first+1 and on of one document, each
// owing its block index right after it. It answers that document.
func requireLandings(t *testing.T, landed []owedLanding, first int) string {
	t.Helper()
	if len(landed) == 0 {
		t.Fatalf("no version landed between a payment and a try's owner lock, and the case proves nothing")
	}
	document := ""
	for index, landing := range landed {
		if landing.answer.Code != http.StatusCreated {
			t.Fatalf("landing %d answered %d (%s), want 201: the case proves nothing", index+1, landing.answer.Code, landing.answer.Body.String())
		}
		uploaded := decodeBody[uploadedArtifact](t, landing.answer)
		if document == "" {
			document = uploaded.Artifact.ID
		}
		if uploaded.Artifact.ID != document || uploaded.Version.Number != first+index || !landing.owed {
			t.Fatalf("landing %d wrote version %d of document %s, leaving its index owed %t: want version %d of %s, owing its index, and the case proves nothing",
				index+1, uploaded.Version.Number, uploaded.Artifact.ID, landing.owed, first+index, document)
		}
	}
	t.Logf("the landings: versions %d to %d of document %s, each written between a payment and a try's owner lock and owing its block index", first, first+len(landed)-1, document)
	return document
}

// unguarded is a route's request with no token, for a write over a document another write
// changes before its try: the landing moves the document past any token read before the request.
func unguarded(target string, body map[string]any) (string, map[string]any) {
	delete(body, "precondition")
	return target, body
}

// A write over a document whose version 2 owes its block index while its live text is ahead of
// that version goes on and writes version 3 through each route that pays first, and the document
// service logs the skip. The payment before the write's try leaves version 2's debt as the
// block-index reconciliation leaves it, since a version must hold the live text first, and the
// document service hands the try that debt as the one it kept
// (docs.Service.WriteAfterPayingOwedBlockIndex), so the try's read under its owner lock finds no
// other debt, and it writes in its one try. A try that read the debt its payment kept as any other
// would find it at each try, roll back each time and be refused 409 EARLIER_VERSION_INDEX_OWED
// after docs.OwedIndexAttempts tries: it fails at "the write goes on" and at "one try".
func TestAWriteOverAnOwedDocumentWhoseLiveTextIsAheadGoesOnAndLogsTheSkip(t *testing.T) {
	t.Parallel()
	for _, tc := range owedVersionWrites {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOwedRig(t, "AHEAD")
			document := uploadOwedVersionTwo(t, rig.handler, rig.database, rig.owner)
			rig.moveLiveTextAhead(t, document)

			target, body := tc.request(t, rig.handler, rig.owner, document)
			answer := dispatchRequest(t, rig.handler, http.MethodPost, target, body, "alice")
			latest := latestVersion(t, rig.database, document).Number
			t.Logf("%s answered %d, and the document's latest version is %d", tc.name, answer.Code, latest)
			if answer.Code != tc.wantStatus || latest != 3 {
				t.Errorf("the write goes on: %s answered %d (%s) and left version %d the latest, want %d and version 3 written over version 2's debt",
					tc.name, answer.Code, answer.Body.String(), latest, tc.wantStatus)
			}
			if skipped := owedLinesOf(rig.logs, owedLiveAheadLine, document, "version=2"); len(skipped) == 0 {
				t.Errorf("the skip is logged: no line of the document service says %q naming document %s and version 2; its lines naming the document: %q",
					owedLiveAheadLine, document, owedLinesOf(rig.logs, owedLiveAheadLine, document))
			} else {
				t.Logf("the skip is logged: %s", skipped[0])
			}
			raced, refusals := owedLinesOf(rig.logs, owedRacedLine, document), owedLinesOf(rig.logs, owedRefusedLine, document)
			if len(raced) != 0 || len(refusals) != 0 {
				t.Errorf("one try: %s rolled back %d tries over the debt its payment kept (%q) and was refused %d times (%q), want one try, which writes",
					tc.name, len(raced), raced, len(refusals), refusals)
			} else {
				t.Logf("one try: %s wrote in its first try, and no try rolled back", tc.name)
			}
		})
	}
}

// A write pays a version that another write lands between its payment and its owner lock, at that
// version's own number, and then writes, in two tries, through each route that pays first: after a
// payment that paid version 2, and after one that left version 2's debt on purpose, the live text
// being ahead of it, and handed the try that debt as the one it kept, which is version 2's alone.
// Once the first try's payment is made, the hook the document service runs before each try
// (landBeforeTries) uploads version 3, of more blocks than the bound, which owes its own index
// before the first try's transaction opens. That try reads the debt under its owner lock, which is
// not one kept, and rolls back without answering, and the second try pays version 3 and writes
// version 4. The count of tries is read from the document service's lines: one try rolled back,
// and no refusal. A try that read no debt under its lock after a payment that kept none, or that
// skipped its read because its payment kept a debt, writes version 4 over version 3's debt in one
// try: it fails at "the landed version" and at "the tries".
func TestAWritePaysAVersionThatLandsBetweenItsPaymentAndItsLockBeforeItWrites(t *testing.T) {
	t.Parallel()
	for _, payment := range []struct {
		name string
		// liveAhead moves the live text past version 2 before the write, so its payment keeps
		// version 2's debt.
		liveAhead bool
		// paid is the versions the write's payments pay.
		paid []int
	}{
		{name: "after a payment that paid version 2", paid: []int{2, 3}},
		{name: "after a payment that kept version 2's debt", liveAhead: true, paid: []int{3}},
	} {
		t.Run(payment.name, func(t *testing.T) {
			for _, tc := range owedVersionWrites {
				t.Run(tc.name, func(t *testing.T) {
					rig := newOwedRig(t, "LAND")
					document := uploadOwedVersionTwo(t, rig.handler, rig.database, rig.owner)
					if payment.liveAhead {
						rig.moveLiveTextAhead(t, document)
					}
					passes := rig.recordPasses(t, document)
					landings := rig.landBeforeTries(t, 1)

					target, body := unguarded(tc.request(t, rig.handler, rig.owner, document))
					answer := dispatchRequest(t, rig.handler, http.MethodPost, target, body, "alice")
					if payment.liveAhead {
						rig.requireTheKeptPayment(t, document, 2)
					}
					_, landed := landings()
					if landedOn := requireLandings(t, landed, 3); landedOn != document {
						t.Fatalf("the landing wrote document %s, want %s: the case proves nothing", landedOn, document)
					}
					requireAPaidLandingAndTheWrite(t, rig, tc, document, answer, passes(), payment.paid)
				})
			}
		})
	}
}

// requireAPaidLandingAndTheWrite holds a write over which version 3 landed between its first
// payment and its owner lock: it answered as tc writes, with version 4 the latest ("the
// outcome"); the passes over the document's owed index paid want, version 3 among them at its own
// number, and document_indexed_versions holds want ("the landed version"); and the write took two
// tries, the first rolled back, with no refusal ("the tries").
func requireAPaidLandingAndTheWrite(t *testing.T, rig *owedRig, tc owedVersionWrite, document string, answer *httptest.ResponseRecorder, paid, want []int) {
	t.Helper()
	latest := latestVersion(t, rig.database, document).Number
	t.Logf("%s answered %d, and the document's latest version is %d", tc.name, answer.Code, latest)
	if answer.Code != tc.wantStatus || latest != 4 {
		t.Errorf("the outcome: %s answered %d (%s) and left version %d the latest, want it to pay version 3 and write version 4 (%d)",
			tc.name, answer.Code, answer.Body.String(), latest, tc.wantStatus)
	}
	indexed := owedIndexedVersions(t, rig.database, document)
	holds := slices.Equal(paid, want)
	for _, version := range want {
		holds = holds && slices.Contains(indexed, int64(version))
	}
	if !holds {
		t.Errorf("the landed version: the passes over the document's owed index paid versions %v, and document_indexed_versions holds %v; want versions %v each paid at its own number",
			paid, indexed, want)
	} else {
		t.Logf("the landed version: the payments paid versions %v, each at its own number, and document_indexed_versions holds %v", paid, indexed)
	}
	raced, refusals := owedLinesOf(rig.logs, owedRacedLine, document), owedLinesOf(rig.logs, owedRefusedLine, document)
	if len(raced) != 1 || len(owedLinesOf(rig.logs, owedRacedLine, document, "attempt=1")) != 1 || len(refusals) != 0 {
		t.Errorf("the tries: %s rolled back %d tries (%q) and was refused %d times (%q), want two tries: the first rolled back, and the second wrote",
			tc.name, len(raced), raced, len(refusals), refusals)
	} else {
		t.Logf("the tries: two of at most %d, the first rolled back: %s", docs.OwedIndexAttempts, raced[0])
	}
}

// An upload whose lookup before its transaction finds no document makes its first try with no
// payment, and that try counts among docs.OwedIndexAttempts: with a debt landing before each try,
// it is refused 409 EARLIER_VERSION_INDEX_OWED with Retry-After: 1 after exactly three try
// transactions, and writes no version. The hook the document service runs before each try
// (landBeforeTries) uploads a version of more blocks than the bound before every try of the
// upload: before the first, the document's version 1, which the try finds under its owner lock
// owing its index; before each later one, after that try's payment, the next version, which owes
// its own. The tries are counted twice: by the document service's lines, one for each try that
// rolled back and one for the refusal, and by the hook, which runs once before each try. An upload
// whose unpaid first try went uncounted would run four tries, each rolled back over a landed
// version: it fails at "the tries".
func TestAnUploadWhoseLookupFindsNoDocumentIsRefusedAfterThreeTriesInAll(t *testing.T) {
	t.Parallel()
	rig := newOwedRig(t, "UNPAID")
	// One landing more than the tries allowed, so a fourth try would find a debt too.
	landings := rig.landBeforeTries(t, docs.OwedIndexAttempts+1)

	answer := dispatchRequest(t, rig.handler, http.MethodPost, rig.owner+"/artifacts", map[string]any{"name": "notes.md", "content": owedEditedMarkdown}, "alice")
	tries, landed := landings()
	document := requireLandings(t, landed, 1)

	code, retryAfter := responseCode(t, answer), answer.Header().Get("Retry-After")
	t.Logf("the upload answered status %d, code %s, Retry-After %q", answer.Code, code, retryAfter)
	if answer.Code != http.StatusConflict || code != "EARLIER_VERSION_INDEX_OWED" || retryAfter != "1" {
		t.Errorf("the refusal: the upload answered %d %s with Retry-After %q (%s), want 409 EARLIER_VERSION_INDEX_OWED with Retry-After \"1\"",
			answer.Code, code, retryAfter, answer.Body.String())
	}
	raced, refusals := owedLinesOf(rig.logs, owedRacedLine, document), owedLinesOf(rig.logs, owedRefusedLine, document)
	if len(raced) != docs.OwedIndexAttempts || len(refusals) != 1 || tries != docs.OwedIndexAttempts || len(landed) != docs.OwedIndexAttempts {
		t.Errorf("the tries: the upload rolled back %d tries (%q), was refused %d times (%q), and the hook ran before %d tries and landed %d versions; want %d tries in all, each rolled back over a landed version, the unpaid first among them, and one refusal",
			len(raced), raced, len(refusals), refusals, tries, len(landed), docs.OwedIndexAttempts)
	} else {
		t.Logf("the tries: %d in all, the unpaid first among them, each rolled back: %q, then %s", tries, raced, refusals[0])
	}
	if latest := latestVersion(t, rig.database, document).Number; latest != len(landed) {
		t.Errorf("no version written: the document's latest version is %d, and %d versions landed: want every version a landing's, and none of the upload's", latest, len(landed))
	} else {
		t.Logf("no version written: each of the document's %d versions is a landing's", latest)
	}
}

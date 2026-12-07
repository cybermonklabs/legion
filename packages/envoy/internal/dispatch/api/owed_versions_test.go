package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// while preserving Cause/Unwrap.
func TestBlockIndexOwedErrorAnswers409WithoutRawCause(t *testing.T) {
	t.Parallel()
	const artifactID = "11111111-1111-1111-1111-111111111111"
	const driverMarker = "pgx-internal-driver-marker-8072"
	const outerMarker = "outer-internal-wrapper-marker-8072"

	serviceUnavailableCause := fmt.Errorf("read live blocks: %w", docs.ErrServiceUnavailable)
	unloadableCause := fmt.Errorf("load stored history: %w", docs.ErrDocumentUnloadable)
	newerContentCause := fmt.Errorf("decode live tree: %w", docs.ErrDocNewerContent)
	schemaCause := fmt.Errorf("validate live tree: %w", docs.ErrDocSchema)
	driverCause := errors.New("ERROR: deadlock detected (SQLSTATE 40P01): " + driverMarker)

	for _, tc := range []struct {
		name      string
		err       error
		cause     error
		forbidden []string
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
			name: "exhausted raced tries",
			err:  &docs.BlockIndexOwedError{ArtifactID: artifactID, Attempts: docs.OwedIndexAttempts},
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

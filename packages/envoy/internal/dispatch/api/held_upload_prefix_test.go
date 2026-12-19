package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The upload's first lock and a project document's correction's: the project's upload lock
// (store.ProjectArtifactsKey, docs.LockProjectArtifacts' 'project-artifacts:' key) and an agent's
// conversation lock (store.AgentArtifactsKey, lockAgentArtifacts' 'agent-artifacts:' key). This
// file names only what the pull request's base names too, so the same rows run there, where each
// route takes its lock inside its transaction, as the long-holder control of these moves.

// uploadPrefixRow is one route whose first lock another session holds: the lock's argument (the
// hashtext of key), what the route answers with no holder, and how to ready it on handler.
type uploadPrefixRow struct {
	name    string
	key     string
	answers int
	ready   func(t *testing.T, handler http.Handler) *http.Request
}

func uploadPrefixRows() []uploadPrefixRow {
	return []uploadPrefixRow{
		{name: "project-upload", key: "project-artifacts:PFX", answers: http.StatusCreated, ready: func(t *testing.T, handler http.Handler) *http.Request {
			createUploadPrefixProject(t, handler)
			return newDispatchRequest(t, http.MethodPost, "/api/v1/projects/PFX/artifacts",
				map[string]any{"name": "held-notes.md", "content": "# Held notes\n"}, "alice")
		}},
		{name: "agent-upload", key: "agent-artifacts:" + uploadPrefixSession, answers: http.StatusCreated, ready: func(t *testing.T, _ http.Handler) *http.Request {
			body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": "held-notes.txt"}, "held-notes.txt", "text/plain", []byte("Plain held notes."))
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/api/v1/agents/"+uploadPrefixSession+"/artifacts", body)
			request.Header.Set("Content-Type", bodyType)
			request.Header.Set("X-Dispatch-User", "alice")
			return request
		}},
		{name: "project-rename", key: "project-artifacts:PFX", answers: http.StatusOK, ready: func(t *testing.T, handler http.Handler) *http.Request {
			createUploadPrefixProject(t, handler)
			document := createProjectDocument(t, handler, "PFX", "Design notes", "# Design notes\n")
			waitForArtifactVersion(t, handler, document.ID, 1)
			return newDispatchRequest(t, http.MethodPatch, "/api/v1/artifacts/"+document.ID,
				map[string]any{"name": "Held design notes"}, "alice")
		}},
	}
}

// uploadPrefixSession is the conversation the agent-upload row writes into.
const uploadPrefixSession = "session-held-upload-prefix"

// createUploadPrefixProject creates the project PFX, whose documents the project rows write.
func createUploadPrefixProject(t *testing.T, handler http.Handler) {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "PFX", "name": "Prefix",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project PFX: status=%d body=%s", response.Code, response.Body.String())
	}
}

// TestTheUploadPrefixWaitsStayOutsideTheirTransactions holds each route's first lock in another
// session past 5 s once the route's backend, the one connection of its server's pool, queues behind
// it, and samples that backend's transaction age every 50 ms meanwhile: no sample may show a
// transaction older than SessionLockTry plus a margin (the bound of storetest.HoldPastTries), and
// once the lock is given back the route answers as it does with no holder. At the head the route
// waits in tries of SessionLockTry before its transaction begins (beginUploadHolding,
// beginArtifactWrite); at the pull request's base it waits inside its transaction, which this
// test reports as open past the bound.
func TestTheUploadPrefixWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks a wall-clock bound of 2.25 s over a hold of 5.5 s.
	const span = 5500 * time.Millisecond
	// storetest.HeldWaitTransactionBound, store.SessionLockTry (2 s) and its margin, spelled here
	// because the pull request's base names neither.
	const bound = 2*time.Second + 250*time.Millisecond
	const uploadPrefixSampleWhy = "the route's backend is sampled at this pace across the hold, the stimulus whose span the samples cover; nothing of the route shows how long it has waited"
	for _, row := range uploadPrefixRows() {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			handler, database, deps := newTestServer(t, testServerOptions{})
			served := row.ready(t, handler)
			callStore, pid := oneConnectionStore(t, deps)
			callDeps := deps
			callDeps.Store = callStore
			mux := http.NewServeMux()
			testcleanup.Add(t, Register(mux, t.Context(), callDeps).Wait)
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, row.key); err != nil {
				t.Fatalf("hold %s: %v", row.key, err)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, served)
				answered <- response
			}()
			if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the route answered %d (%s) before it queued behind the held lock", answer.Code, answer.Body.String())
			}
			var longest time.Duration
			samples := 0
			for started := time.Now(); time.Since(started) < span; testwait.Span(t, 50*time.Millisecond, uploadPrefixSampleWhy) {
				var age *time.Duration
				if err := database.Pool.QueryRow(ctx, `select clock_timestamp() - xact_start from pg_stat_activity where pid = $1`, pid).Scan(&age); err != nil {
					t.Fatalf("sample backend %d: %v", pid, err)
				}
				samples++
				if age != nil {
					longest = max(longest, *age)
				}
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			answer := testwait.Receive(t, "the route to answer once the lock is let go", answered)
			t.Logf("%s: %d samples over %v; longest transaction %v", row.name, samples, span, longest)
			if longest >= bound {
				t.Errorf("the route's transaction was open %v while another session held %s, want under %v: it waited inside its transaction", longest, row.key, bound)
			}
			if answer.Code != row.answers {
				t.Fatalf("the route answered %d after the hold (%s), want %d", answer.Code, answer.Body.String(), row.answers)
			}
		})
	}
}

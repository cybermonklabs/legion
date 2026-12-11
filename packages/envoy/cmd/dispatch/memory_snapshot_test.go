//go:build memory

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// seededMemoryIssue is published by the seeded template's Build. Callers read it only after
// OpenBuilt has passed that template's sync.Once, including when they open a snapshot of it.
var seededMemoryIssue string

// seededMemory creates MEM and its first issue through the same routes as a memory server.
var seededMemory = storetest.Built{
	Key: "cmd/dispatch memory: project MEM and its issue",
	Build: func(ctx context.Context, databaseURL string) error {
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the seeded memory template: %w", err)
		}
		defer database.Pool.Close()

		var issue createdIssue
		err = withMemorySeedRouter(database, func(handler http.Handler) error {
			project := postMemorySeed(handler, "/api/v1/projects", `{"key":"MEM","name":"Memory"}`)
			if project.Code != http.StatusCreated {
				return fmt.Errorf("POST /api/v1/projects: status %d body %s", project.Code, project.Body.Bytes())
			}
			var err error
			issue, err = createSeedIssue(handler, `{"project":"MEM","title":"Memory bound"}`)
			return err
		})
		if err != nil {
			return err
		}
		seededMemoryIssue = issue.Key
		return nil
	},
}

// withMemorySeedRouter serves seed requests in process and ends the router's lifetime before
// returning, so the template's store can close with no background work still using it.
func withMemorySeedRouter(database *store.Store, seed func(http.Handler) error) (err error) {
	boot, err := resolveBootConfig(bootEnvironment(map[string]string{
		"DATABASE_URL":                     database.Pool.Config().ConnString(),
		"DISPATCH_IDENTITY":                "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
		"DISPATCH_AGENT_TOKEN":             memoryTestToken,
		"DISPATCH_SIGNING_KEY":             memoryTestSigningKey,
		"DISPATCH_NATS_DISABLED":           "1",
		"DISPATCH_SIGNIN_ISSUER":           "",
		"DISPATCH_SIGNIN_CLIENT_ID":        "",
		"DISPATCH_SIGNIN_CLIENT_SECRET":    "",
		"DISPATCH_SIGNIN_GROUP":            "",
	}))
	if err != nil {
		return fmt.Errorf("resolve memory seed settings: %w", err)
	}
	people, signingKey, err := openPeople(boot, "", database.Pool, nil)
	if err != nil {
		return fmt.Errorf("open the memory seed people store: %w", err)
	}
	sessions := store.NewPgSessionStore(database.Pool)
	rule, err := signInRule(boot, app.NewInvitations(database.Pool, access.NoBucket(), people))
	if err != nil {
		return fmt.Errorf("build the memory seed sign-in rule: %w", err)
	}
	identity, err := requestIdentityFor(boot, rule, signingKey, people, sessions, nil, nil)
	if err != nil {
		return fmt.Errorf("build the memory seed request identity: %w", err)
	}
	requestPool, err := store.OpenRequestPool(context.Background(), database.Pool)
	if err != nil {
		return fmt.Errorf("open the memory seed request pool: %w", err)
	}
	defer requestPool.Close()
	request := &store.Store{Pool: requestPool}
	broker := events.NewBroker()
	documents, _ := newDocumentService(boot, "", docs.Deps{Store: database, Request: request, Events: broker, Identity: identity})
	lifetime, cancel := context.WithCancel(context.Background())
	var waitBackground func()
	defer func() {
		cancel()
		if shutdownErr := documents.Shutdown(context.Background()); shutdownErr != nil {
			err = errors.Join(err, fmt.Errorf("shut down the memory seed document service: %w", shutdownErr))
		}
		if waitBackground != nil {
			done := make(chan struct{})
			go func() {
				defer close(done)
				waitBackground()
			}()
			_, waitErr := testwait.ReceiveInHelper("withMemorySeedRouter", "the router's background work to end", done)
			err = errors.Join(err, waitErr)
		}
	}()

	app, err := routes.BuildAppContext(appContextOptions(boot, routes.AppContextOptions{
		Store: request, System: database, People: people, Sessions: sessions, SigningKey: signingKey,
		Identity: identity, SignInRule: rule, Events: broker, Docs: documents, Lifetime: lifetime,
	}))
	if err != nil {
		return fmt.Errorf("build the memory seed router: %w", err)
	}
	handler, background := routes.New(app)
	waitBackground = background.Wait
	return seed(handler)
}

// postMemorySeed sends a JSON create request through the router as the memory tests' user.
func postMemorySeed(handler http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", "alice")
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, req)
	return answer
}

// createSeedIssue creates an issue through the seed router. It fails, naming the answer's status
// and body, unless that answer is a 201 whose body decodes and names the key and primary document.
func createSeedIssue(handler http.Handler, body string) (createdIssue, error) {
	created := postMemorySeed(handler, "/api/v1/issues", body)
	var issue createdIssue
	var decodeErr error
	if created.Code == http.StatusCreated {
		decodeErr = json.Unmarshal(created.Body.Bytes(), &issue)
	}
	if created.Code != http.StatusCreated || decodeErr != nil || issue.Key == "" || issue.PrimaryArtifactID == "" {
		return createdIssue{}, errors.Join(fmt.Errorf("POST /api/v1/issues: status %d body %.300s", created.Code, created.Body.Bytes()), decodeErr)
	}
	return issue, nil
}

// memoryTemplate is a database snapshot with a typed result shared by callers of that key.
type memoryTemplate[T any] struct {
	built storetest.Built
}

// memorySnapshotResults holds one result per template key, published inside its Build.
var memorySnapshotResults sync.Map

// memorySnapshot builds on a copy of from (or the migrated database when from is nil). Build runs
// with the first caller's test and closes the harness's store before returning. The callback must
// stop or kill every server it starts and close every other connection it opens before it returns:
// Postgres refuses to copy a template with an open connection, and a clone waits only five seconds
// for a session to end.
// A non-nil from must be the seeded template or a snapshot descended from it.
func memorySnapshot[T any](t *testing.T, key string, from *storetest.Built, build func(*testing.T, *memoryHarness) T) memoryTemplate[T] {
	t.Helper()
	return memoryTemplate[T]{built: storetest.Built{Key: key, From: from, Build: func(ctx context.Context, databaseURL string) error {
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the memory snapshot template: %w", err)
		}
		defer database.Pool.Close()

		h := harnessOn(database, from != nil)
		result := build(t, h)
		memorySnapshotResults.Store(key, &result)
		return nil
	}}}
}

func memorySnapshotFromSeed[T any](t *testing.T, key string, build func(*testing.T, *memoryHarness) T) memoryTemplate[T] {
	t.Helper()
	return memorySnapshot(t, key, &seededMemory, build)
}

// open clones the snapshot and then reads the result published by its Build. Open shared templates
// before reserving server slots, so a test waiting for another test's build holds no slot it needs.
func (s memoryTemplate[T]) open(t *testing.T) (*memoryHarness, T) {
	t.Helper()
	database := storetest.OpenBuilt(t, s.built)
	return harnessOn(database, s.built.From != nil), s.result(t)
}

// result reads the holder after OpenBuilt has returned and the key's Build has finished.
func (s memoryTemplate[T]) result(t *testing.T) T {
	t.Helper()
	value, ok := memorySnapshotResults.Load(s.built.Key)
	if !ok {
		t.Fatalf("memory snapshot %q has no result after OpenBuilt", s.built.Key)
	}
	return *value.(*T)
}

// memorySnapshotRuns counts starts across tests, including starts under -count.
var memorySnapshotRuns atomic.Int64

// memorySnapshotRunKey makes the snapshot build run again when the same test is repeated.
func memorySnapshotRunKey(t *testing.T) string {
	return fmt.Sprintf("%s #%d", t.Name(), memorySnapshotRuns.Add(1))
}

// TestTwoSnapshotsBuiltAtOnceKeepTheirOwnResults guards against a shared result holder: one
// snapshot would read the other snapshot's value even though their database rows are separate.
func TestTwoSnapshotsBuiltAtOnceKeepTheirOwnResults(t *testing.T) {
	t.Parallel()
	values := [...]string{"first", "second"}
	var snapshots [len(values)]memoryTemplate[string]
	t.Cleanup(func() {
		// Even a build that finished before the other started must still have its result.
		for i, want := range values {
			snapshot := snapshots[i]
			if snapshot.built.Key == "" {
				continue
			}
			if got := snapshot.result(t); got != want {
				t.Errorf("snapshot %q result after both builds = %q, want %q", snapshot.built.Key, got, want)
			}
		}
	})
	for i, want := range values {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			snapshot := memorySnapshot(t, memorySnapshotRunKey(t), nil, func(t *testing.T, h *memoryHarness) string {
				if _, err := h.database.Pool.Exec(t.Context(), `create table if not exists memory_snapshot_result_test (value text not null)`); err != nil {
					t.Fatalf("create the snapshot's table: %v", err)
				}
				if _, err := h.database.Pool.Exec(t.Context(), `insert into memory_snapshot_result_test (value) values ($1)`, want); err != nil {
					t.Fatalf("insert the snapshot's row: %v", err)
				}
				return want
			})
			h, got := snapshot.open(t)
			snapshots[i] = snapshot
			if got != want {
				t.Errorf("snapshot result = %q, want %q", got, want)
			}
			rows, err := h.database.Pool.Query(t.Context(), `select value from memory_snapshot_result_test`)
			if err != nil {
				t.Fatalf("query the snapshot's clone: %v", err)
			}
			stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the snapshot's rows: %v", err)
			}
			if !slices.Equal(stored, []string{want}) {
				t.Errorf("snapshot rows = %q, want exactly [%q]", stored, want)
			}
		})
	}
}

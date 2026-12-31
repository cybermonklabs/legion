//go:build memory && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

var seededMemoryIssue string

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

func mediumMemorySeed(t *testing.T) *storetest.Built {
	t.Helper()
	return &storetest.Built{
		Key:  "cmd/dispatch memory: shared project vector index",
		From: &seededMemory,
		Build: func(_ context.Context, databaseURL string) error {
			ctx := testwait.Context(t)
			database, err := store.Open(ctx, databaseURL)
			if err != nil {
				return err
			}
			defer database.Pool.Close()
			if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
				return err
			}
			built, err := database.BuildMeaningVectorIndexes(ctx)
			if err != nil {
				return err
			}
			if len(built) == 0 {
				return errors.New("the medium memory seed did not build the project vector index")
			}
			t.Logf("medium memory seed built %d project vector indexes", len(built))
			return nil
		},
	}
}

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
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	identity := requestIdentityFor(boot, signingKey, people, sessions, nil, nil)
	broker := events.NewBroker()
	documents, _ := newDocumentService(boot, "", docs.Deps{Store: database, Events: broker, Identity: identity})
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

	appCtx, err := routes.BuildAppContext(appContextOptions(boot, routes.AppContextOptions{
		Store: database, People: people, Sessions: sessions, SigningKey: signingKey,
		Identity: identity, Events: broker, Docs: documents, Lifetime: lifetime,
	}))
	if err != nil {
		return fmt.Errorf("build the memory seed router: %w", err)
	}
	handler, background := routes.New(appCtx, app.MountAPI, roles.All)
	waitBackground = background.Wait
	return seed(handler)
}

func postMemorySeed(handler http.Handler, path, body string) *httptest.ResponseRecorder {
	return postMemoryFixture(context.Background(), handler, path, strings.NewReader(body), "X-Dispatch-User", "alice")
}

func postMemoryFixture(ctx context.Context, handler http.Handler, path string, body io.Reader, header, value string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(header, value)
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, req)
	return answer
}

func (h *memoryHarness) buildSnapshotFixture(t *testing.T, documentIndexSlot chan struct{}, write func(context.Context, http.Handler) error) {
	t.Helper()
	ctx := testwait.Context(t)
	uploadStarted := time.Now()
	if err := withMemorySeedRouter(h.database, func(handler http.Handler) error {
		return write(ctx, handler)
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("cold fixture upload router and shutdown: %s", time.Since(uploadStarted))
	h.drainSnapshotFixture(t, "", documentIndexSlot)
}

func (h *memoryHarness) drainSnapshotFixture(t *testing.T, origin string, documentIndexSlot chan struct{}) {
	t.Helper()
	probeCtx, cancelProbe := context.WithCancel(t.Context())
	probeDone := make(chan struct{})
	go func() {
		defer close(probeDone)
		counts := map[string]int{}
		var failures, polls int
		defer func() {
			t.Logf("cold block database samples: polls=%d failures=%d active=%v", polls, failures, counts)
		}()
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-probeCtx.Done():
				return
			case <-ticker.C:
			}
			rows, err := h.database.Pool.Query(probeCtx, `
				select coalesce(wait_event_type, 'running') || '/' || coalesce(wait_event, '-') || ' ' || left(regexp_replace(trim(query), '\s+', ' ', 'g'), 160)
				from pg_stat_activity
				where datname = current_database() and state = 'active' and pid <> pg_backend_pid()`)
			if err != nil {
				if probeCtx.Err() == nil {
					failures++
				}
				continue
			}
			polls++
			for rows.Next() {
				var statement string
				if err := rows.Scan(&statement); err != nil {
					failures++
					break
				}
				counts[statement]++
			}
			if rows.Err() != nil && probeCtx.Err() == nil {
				failures++
			}
			rows.Close()
		}
	}()
	defer func() {
		cancelProbe()
		<-probeDone
	}()
	h.drainAfterSnapshotBuild(t, origin, documentIndexSlot)
	cancelProbe()
	<-probeDone
	began := time.Now()
	drained, err := h.database.DrainSearchItemsQueue(testwait.Context(t), dispatchversions.HeadForm)
	if err != nil {
		t.Fatalf("project the snapshot's search items: %v", err)
	}
	t.Logf("search items after a snapshot build: drained %d queued writes in %s", drained, time.Since(began))
}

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

type memoryTemplate[T any] struct {
	built storetest.Built
}

var memorySnapshotResults sync.Map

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

func (s memoryTemplate[T]) open(t *testing.T) (*memoryHarness, T) {
	t.Helper()
	database := storetest.OpenBuilt(t, s.built)
	return harnessOn(database, s.built.From != nil), s.result(t)
}

func (s memoryTemplate[T]) result(t *testing.T) T {
	t.Helper()
	value, ok := memorySnapshotResults.Load(s.built.Key)
	if !ok {
		t.Fatalf("memory snapshot %q has no result after OpenBuilt", s.built.Key)
	}
	return *value.(*T)
}

var memorySnapshotRuns atomic.Int64

func memorySnapshotRunKey(t *testing.T) string {
	return fmt.Sprintf("%s #%d", t.Name(), memorySnapshotRuns.Add(1))
}

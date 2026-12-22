//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// measureSearchLatency measures GET /api/v1/search against a restored corpus.
// The comparison script runs this operation from both checkouts against the same database.
func measureSearchLatency(ctx context.Context, out io.Writer, databaseURL string) (err error) {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open corpus database: %w", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate corpus database: %w", err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		return fmt.Errorf("build the search indexes on the corpus database: %w", err)
	}

	const serverURL = "https://dispatch.example"
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: text.ServerOrigins(serverURL, nil, nil), Settle: time.Hour,
	})
	defer func() {
		if shutdownErr := documentService.Shutdown(context.WithoutCancel(ctx)); shutdownErr != nil {
			err = errors.Join(err, fmt.Errorf("shutdown document service: %w", shutdownErr))
		}
	}()
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		return err
	}
	deps, err := api.NewDeps(api.DepsInput{
		Store:       database,
		Identity:    identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)},
		AgentTokens: tokens,
		ServerURL:   serverURL,
		Docs:        documentService,
		Events:      broker,
	})
	if err != nil {
		return fmt.Errorf("create corpus API dependencies: %w", err)
	}
	mux := http.NewServeMux()
	lifetime, stop := context.WithCancel(ctx)
	background := api.Register(mux, lifetime, deps)
	defer func() {
		stop()
		background.Wait()
	}()

	terms := [...]string{
		"dispatch",
		"search",
		"anchor",
		"astrolabe",
		`"merge queue" -daemon`,
		"legion",
		"proof",
		"document",
		"smoke",
		"token",
	}
	for _, term := range terms {
		if err := corpusSearch(ctx, mux, term); err != nil {
			return err
		}
	}

	const rounds = 10
	latencies := make([]time.Duration, 0, len(terms)*rounds)
	for range rounds {
		for _, term := range terms {
			started := time.Now()
			if err := corpusSearch(ctx, mux, term); err != nil {
				return err
			}
			latencies = append(latencies, time.Since(started))
		}
	}

	slices.Sort(latencies)
	p50 := latencies[(len(latencies)-1)/2]
	p95 := latencies[(len(latencies)*95+99)/100-1]
	maximum := latencies[len(latencies)-1]
	_, err = fmt.Fprintf(out, "search latency over %d requests: p50=%v p95=%v max=%v\n", len(latencies), p50, p95, maximum)
	return err
}

func corpusSearch(ctx context.Context, handler http.Handler, term string) error {
	query := url.Values{"q": {term}}.Encode()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/search?"+query, nil)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		return fmt.Errorf("search %q: status=%d body=%s", term, response.Code, response.Body.String())
	}
	return nil
}

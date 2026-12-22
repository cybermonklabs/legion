package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/pgdsn"
)

// withLegionMeasurementDatabase runs against a fresh database, not the database in the flag.
// The supplied server must permit database creation and have Dispatch's PostgreSQL extensions.
func withLegionMeasurementDatabase(ctx context.Context, databaseURL string, run func(*store.Store, string) error) (err error) {
	const flag = "--database-url"
	if databaseURL == "" {
		return errors.New(flag + " must name a PostgreSQL server where the measurement may create and drop a scratch database")
	}
	if err := pgdsn.Refusal(flag, databaseURL); err != nil {
		return err
	}
	destination, err := url.Parse(databaseURL)
	if err != nil || (destination.Scheme != "postgres" && destination.Scheme != "postgresql") {
		return errors.New(flag + " must be a postgres:// or postgresql:// URL")
	}
	admin, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return pgdsn.ConnectError(flag, databaseURL, err)
	}
	name := "corpus_legion_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	identifier := pgx.Identifier{name}.Sanitize()
	created := false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		defer admin.Close(cleanup)
		if created {
			if _, dropErr := admin.Exec(cleanup, "drop database "+identifier); dropErr != nil {
				err = errors.Join(err, fmt.Errorf("drop scratch database %s: %w", name, dropErr))
			}
		}
	}()
	if _, err := admin.Exec(ctx, "create database "+identifier); err != nil {
		return fmt.Errorf("create scratch database %s: %w", name, err)
	}
	created = true
	if _, err := admin.Exec(ctx, "alter database "+identifier+" set jit = off"); err != nil {
		return fmt.Errorf("turn JIT off for scratch database %s: %w", name, err)
	}
	query := destination.Query()
	query.Del("database")
	query.Del("dbname")
	destination.Path, destination.RawPath, destination.RawQuery = "/"+name, "", query.Encode()
	scratchURL := destination.String()
	database, err := store.Open(ctx, scratchURL)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate scratch database: %w", err)
	}
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		return fmt.Errorf("build search indexes on the scratch database: %w", err)
	}
	if _, err := database.RetireIndexes(ctx); err != nil {
		return fmt.Errorf("retire obsolete indexes on the scratch database: %w", err)
	}
	return run(database, scratchURL)
}

// withLegionMeasurementServer registers the real Dispatch routes on a process-local mux.
func withLegionMeasurementServer(ctx context.Context, database *store.Store, run func(http.Handler, *server) error) (err error) {
	const serverURL = "https://dispatch.example"
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(ctx, "alice"); err != nil {
		return fmt.Errorf("seed the measurement's operator: %w", err)
	}
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		return err
	}
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: text.ServerOrigins(serverURL, nil, nil), Settle: 20 * time.Millisecond,
	})
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if shutdownErr := documentService.Shutdown(cleanup); shutdownErr != nil {
			err = errors.Join(err, fmt.Errorf("shut down the document service: %w", shutdownErr))
		}
	}()
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: people}, AgentTokens: tokens,
		ServerURL: serverURL, Docs: documentService, Events: broker,
	})
	if err != nil {
		return fmt.Errorf("set up the Legion measurement API: %w", err)
	}
	mux := http.NewServeMux()
	lifetime, cancel := context.WithCancel(ctx)
	served := register(mux, lifetime, deps)
	defer func() {
		cancel()
		served.background().Wait()
	}()
	return run(mux, served)
}

func legionMeasurementRequest(ctx context.Context, handler http.Handler, method, path string, body any, status int) ([]byte, error) {
	return legionMeasurementRequestAs(ctx, handler, method, path, body, status, false)
}

func legionMeasurementRequestAs(ctx context.Context, handler http.Handler, method, path string, body any, status int, daemon bool) ([]byte, error) {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("encode %s %s: %w", method, path, err)
		}
	}
	request := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	if daemon {
		request.Header.Set("Authorization", "Bearer agent-token")
	} else {
		request.Header.Set("X-Dispatch-User", "alice")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != status {
		return nil, fmt.Errorf("%s %s: status=%d body=%s, want %d", method, path, response.Code, response.Body, status)
	}
	return response.Body.Bytes(), nil
}

func legionMeasurementProject(ctx context.Context, handler http.Handler, key string) error {
	_, err := legionMeasurementRequest(ctx, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": key, "name": key}, http.StatusCreated)
	return err
}

func legionMeasurementNameDaemon(ctx context.Context, handler http.Handler, key, stateURL string) error {
	_, err := legionMeasurementRequest(ctx, handler, http.MethodPut, "/api/v1/projects/"+key+"/legion/daemon",
		map[string]string{"state_url": stateURL}, http.StatusOK)
	return err
}

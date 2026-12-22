package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type measurementFixture struct {
	database *store.Store
	handler  http.Handler
	served   *server
	close    func() error
}

// openMeasurementFixture starts the real API on a new database. The tracer sees the API's
// pools, including any separate pools it obtains from store.Pool.
func openMeasurementFixture(ctx context.Context, databaseURL string, tracer pgx.QueryTracer, settle time.Duration, extraPeople ...string) (_ *measurementFixture, err error) {
	original, dropDatabase, err := openMeasurementDatabase(ctx, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, dropDatabase())
		}
	}()
	database := original
	if tracer != nil {
		config := original.Pool.Config()
		config.ConnConfig.Tracer = tracer
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			return nil, fmt.Errorf("open the measurement fixture's traced pool: %w", err)
		}
		database = &store.Store{Pool: store.NewPool(pool)}
		defer func() {
			if err != nil {
				database.Pool.Close()
			}
		}()
	}
	keys := auth.SingleSigningKey("signing-key")
	people := peoplestore.NewPgPeopleStore(database.Pool, keys, nil)
	for _, login := range append([]string{"alice", "bob"}, extraPeople...) {
		if err := people.Record(ctx, login); err != nil {
			return nil, fmt.Errorf("seed person %q: %w", login, err)
		}
	}
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		return nil, err
	}
	const serverURL = "https://dispatch.example"
	broker := events.NewBroker()
	docService := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.ServerOrigins(serverURL, nil, nil), Settle: settle})
	defer func() {
		if err != nil {
			err = errors.Join(err, docService.Shutdown(context.WithoutCancel(ctx)))
		}
	}()
	deps, err := NewDeps(DepsInput{
		Store:       database,
		Identity:    identity.HeaderIdentity{People: people},
		AgentTokens: tokens,
		ServerURL:   serverURL,
		Docs:        docService,
		Events:      broker,
	})
	if err != nil {
		return nil, fmt.Errorf("create measurement API dependencies: %w", err)
	}
	lifetime, cancel := context.WithCancel(ctx)
	mux := http.NewServeMux()
	served := register(mux, lifetime, deps)
	return &measurementFixture{database: database, handler: mux, served: served, close: func() error {
		cancel()
		served.waitBackground()
		err := docService.Shutdown(context.WithoutCancel(ctx))
		if database != original {
			database.Pool.Close()
		}
		return errors.Join(err, dropDatabase())
	}}, nil
}

func measurementRequest(ctx context.Context, method, target, login string, body any) (*http.Request, error) {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode %s %s: %w", method, target, err)
		}
	}
	request := httptest.NewRequestWithContext(ctx, method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(identity.UserHeader, login)
	return request, nil
}

func measureRoute(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

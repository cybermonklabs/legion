package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestInstalledSchemaRefusalKeepsTheApplicationGateClosed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into schema_migrations (version) values (99999999999999)`); err != nil {
		t.Fatal(err)
	}
	boot := bootConfig{DatabaseURL: database.Pool.Config().ConnString(), RequireKnownSchema: true, MigrateStep: true}
	opened, err := openServerStore(t.Context(), boot)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Pool.Close()
	gate := newReadinessGate(http.NotFoundHandler())
	go func() {
		<-gate.registeredHandler
		close(gate.pollDone)
	}()
	registry := metrics.New()
	state := startupState{
		ctx: t.Context(), boot: boot, database: opened, gate: gate,
		observer: accesslog.NewObserver(registry, nil),
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if err := state.startApplicationServing(handler); err == nil || !strings.Contains(err.Error(), "99999999999999") {
		t.Fatalf("unknown migration startup = %v, want its schema refusal", err)
	}
	response := httptest.NewRecorder()
	gate.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/projects/PHASE/public-visibility", nil))
	if response.Code != http.StatusServiceUnavailable || gate.served.Load() != nil {
		t.Fatalf("refused startup answered %d, served=%v; want the closed startup gate", response.Code, gate.served.Load())
	}
}

func TestInstalledSchemaMigrateRefusesUnknownMigration(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into schema_migrations (version) values (99999999999999)`); err != nil {
		t.Fatal(err)
	}
	boot := bootConfig{DatabaseURL: database.Pool.Config().ConnString(), RequireKnownSchema: true}
	if err := migrateRelease(t.Context(), boot, "", io.Discard); err == nil || !strings.Contains(err.Error(), "99999999999999") {
		t.Fatalf("installed migrate = %v, want the unknown recorded version's refusal", err)
	}
}

func TestInstalledSchemaWaitDoesNotHoldMigrationKey(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	boot := bootConfig{DatabaseURL: database.Pool.Config().ConnString(), RequireKnownSchema: true, MigrateStep: true}
	opened, err := openServerStore(t.Context(), boot)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Pool.Close()
	gate := newReadinessGate(http.NotFoundHandler())
	registered := make(chan struct{})
	finishRead := make(chan struct{})
	go func() {
		<-gate.registeredHandler
		close(registered)
		<-finishRead
		close(gate.pollDone)
	}()
	registry := metrics.New()
	state := startupState{
		ctx: t.Context(), boot: boot, database: opened, gate: gate,
		observer: accesslog.NewObserver(registry, nil),
	}
	openedGate := make(chan error, 1)
	go func() { openedGate <- state.startApplicationServing(http.NotFoundHandler()) }()
	testwait.Receive(t, "startup to reach registration before checking schema", registered)
	tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var free bool
	if err := tx.QueryRow(t.Context(), `select pg_try_advisory_xact_lock(8150001)`).Scan(&free); err != nil {
		t.Fatal(err)
	}
	if !free {
		t.Error("registration/final-read wait held the migration key")
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(finishRead)
	if err := testwait.Receive(t, "compatible schema to open the application gate", openedGate); err != nil {
		t.Fatal(err)
	}
	if gate.served.Load() == nil {
		t.Fatal("compatible completed final read did not open the application gate")
	}
}

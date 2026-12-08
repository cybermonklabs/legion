package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// retiredP0BoundRoutes is each of the four routes that set and cleared the P0 bound before
// retiredP0BoundContract, with a body its caller sent and the header it sent it under: the
// controller's two under its grant, the operator's two under its bearer.
func retiredP0BoundRoutes(grant string) []struct {
	target string
	body   map[string]any
	header http.Header
} {
	return []struct {
		target string
		body   map[string]any
		header http.Header
	}{
		{"/legion/v1/project/p0-bound", map[string]any{"grantId": grant, "bound": 1, "reason": "runaway"}, nil},
		{"/legion/v1/project/p0-bound/clear", map[string]any{"grantId": grant, "reason": "back to the file"}, nil},
		{"/legion/v1/operator/project/p0-bound", map[string]any{"bound": 1, "reason": "runaway"}, bearer},
		{"/legion/v1/operator/project/p0-bound/clear", map[string]any{"reason": "back to the file"}, bearer},
	}
}

// insertLegacyP0BoundChange writes one change of the retired P0 bound as a daemon below
// retiredP0BoundContract wrote it, the only writer the table ever had: mode is bound, unbounded or
// cleared, and bound is its number where mode is bound.
func insertLegacyP0BoundChange(t *testing.T, h *harness, mode string, bound *int, by store.PauseActor, reason string, at time.Time) {
	t.Helper()
	if _, err := h.store.Pool().Exec(context.Background(), `insert into project_p0_bound_changes
		(project, mode, bound, by_kind, by_session, reason, changed_at) values ($1, $2, $3, $4, $5, $6, $7)`,
		testDispatchProject, mode, bound, string(by.Kind), by.Session, reason, at); err != nil {
		t.Fatalf("write a %s change of the retired P0 bound: %v", mode, err)
	}
}

// TestRetiredP0BoundOperationsAreNotFound: the P0 bound is retired (dispatch://INFRA-8575), so
// none of its four routes is a route of this daemon, and none of them writes anything. A call to
// each, from the caller and with the body an older build sent, is answered as every unknown route
// is, 404 with the route refusal's body, and leaves the stored changes of the bound, the outbox and
// the project's issues as they were, though the daemon's handler chain is the real workflow and
// admission, which applied the old routes' facts. A legion.yaml that still sets
// admission_p0_bound loads, so a project whose file carries it keeps booting, with one warning
// that names the key (Config.Warnings, which boot logs and `legion config check` prints), and the
// key moves nothing: the cap and the settings the state serves are the ones the same file without
// it gives.
func TestRetiredP0BoundOperationsAreNotFound(t *testing.T) {
	h := newHarness(t)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testDispatchProject}, quiet)
	admission := admit.New(record.NewStore(), engine, 2, testDispatchProject, quiet)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Log: quiet,
		Pool: h.store.Pool(), Record: record.NewStore(), Handlers: []intake.Handler{engine, admission},
	}).Handler
	grant := h.controllerSession()
	insertLegacyP0BoundChange(t, h, "bound", new(2), store.PauseActor{Kind: store.PauseByOperator}, "an older build's set",
		time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC))

	type written struct{ changes, outbox, issues, facts int }
	read := func() written {
		t.Helper()
		var w written
		if err := h.store.Pool().QueryRow(context.Background(), `select
			(select count(*) from project_p0_bound_changes), (select count(*) from outbox),
			(select count(*) from issues), (select count(*) from processed_events)`).
			Scan(&w.changes, &w.outbox, &w.issues, &w.facts); err != nil {
			t.Fatalf("read what the daemon wrote: %v", err)
		}
		return w
	}
	before := read()
	for _, route := range retiredP0BoundRoutes(grant) {
		recorder := h.request(http.MethodPost, route.target, route.body, route.header)
		if recorder.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404, the answer of every unknown route; body %s", route.target, recorder.Code, recorder.Body)
		}
		if got := strings.TrimSpace(recorder.Body.String()); got != `{"error":"no route"}` {
			t.Errorf("POST %s answered %s, want the route refusal {\"error\":\"no route\"}", route.target, got)
		}
	}
	if after := read(); after != before {
		t.Errorf("the four calls left %+v written, want %+v: a route that is gone writes no change, fact or row", after, before)
	}

	dir := t.TempDir()
	load := func(name, body string) config.Config {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		cfg, err := config.Load(path, func(string) string { return "" })
		if err != nil {
			t.Fatalf("config.Load of %s = %v, want it loaded: admission_p0_bound is a key the loader warns of and ignores", name, err)
		}
		return cfg
	}
	without := load("without.yaml", settingsFixtureFile)
	with := load("with.yaml", settingsFixtureFile+"admission_p0_bound: 2\n")
	if len(with.Warnings) != len(without.Warnings)+1 ||
		!slices.ContainsFunc(with.Warnings, func(line string) bool { return strings.Contains(line, "admission_p0_bound") }) {
		t.Errorf("config.Load of a file that sets admission_p0_bound warned %+v, want the file's own warnings %+v and one more naming the key",
			with.Warnings, without.Warnings)
	}
	if with.AdmissionCap != without.AdmissionCap {
		t.Errorf("admission_cap reads %d beside admission_p0_bound and %d without it, want one cap: the key moves no capacity",
			with.AdmissionCap, without.AdmissionCap)
	}
	if got, want := SettingsOf(with), SettingsOf(without); !reflect.DeepEqual(got, want) {
		t.Errorf("the settings served beside admission_p0_bound are %+v, want the ones without it, %+v", got, want)
	}
}

// The stand-in a caller below retiredP0BoundContract is served carries as `live` exactly what that
// caller's daemon read from the stored changes (LegacyP0BoundLiveTx): the newest change, where it
// set a number or none, with who made it, when and why, and nothing where the project made no
// change or its newest change was a clear. It reads the table and writes nothing to it.
func TestTheRetiredP0BoundsStandInLiveIsTheNewestStoredSet(t *testing.T) {
	h := newHarness(t)
	live := func() *P0BoundLiveView {
		t.Helper()
		var view *P0BoundLiveView
		if err := store.TransactWith(context.Background(), h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			view, err = LegacyP0BoundLiveTx(ctx, tx, testDispatchProject)
			return err
		}); err != nil {
			t.Fatalf("read the stored live value of the retired P0 bound: %v", err)
		}
		return view
	}
	if got := live(); got != nil {
		t.Fatalf("a project that made no change reads live %+v, want none", got)
	}

	at := time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC)
	controller := store.PauseActor{Kind: store.PauseByController, Session: "ses_controller"}
	insertLegacyP0BoundChange(t, h, "bound", new(2), controller, "the P0 issues outran the gateway", at)
	got := live()
	if got == nil || got.Bound == nil || *got.Bound != 2 || got.SetBy != (PauseActorView{Kind: "controller", Session: "ses_controller"}) ||
		!got.SetAt.Equal(at) || got.Reason != "the P0 issues outran the gateway" {
		t.Fatalf("after a set of 2 the stored live value reads %+v, want 2 by the controller's session at %s with its reason", got, at)
	}

	insertLegacyP0BoundChange(t, h, "unbounded", nil, store.PauseActor{Kind: store.PauseByOperator}, "start them all", at.Add(time.Minute))
	if got := live(); got == nil || got.Bound != nil || got.SetBy != (PauseActorView{Kind: "operator"}) || got.Reason != "start them all" {
		t.Fatalf("after a set of none the stored live value reads %+v, want a null bound by the operator", got)
	}

	insertLegacyP0BoundChange(t, h, "cleared", nil, store.PauseActor{Kind: store.PauseByOperator}, "back to the file", at.Add(2*time.Minute))
	if got := live(); got != nil {
		t.Fatalf("after a clear the stored live value reads %+v, want none", got)
	}
}

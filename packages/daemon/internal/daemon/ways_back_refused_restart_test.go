package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/waysback"
)

// refusingNewest is this release's migrations with the way back of the newest one that carries a
// way back changed: it runs its statements and then refuses. It returns the versions below that
// migration, a target that selects it alone.
func refusingNewest(t *testing.T) (set []migrations.Migration, target []int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	set = slices.Clone(all)
	for i := len(set) - 1; i >= 0; i-- {
		block, err := migrations.WayBackOf(set[i])
		if err != nil {
			continue
		}
		lines := strings.Split(strings.TrimSuffix(strings.TrimSpace(block), "commit;"), "\n")
		lines = append(lines, "do $$ begin raise exception using errcode = 'LGW99', message = 'refuses after the way back ran'; end $$;", "commit;")
		header := []string{"-- " + set[i].Name + ", its way back changed by the test to refuse.", "--"}
		for _, line := range lines {
			if line = strings.TrimRight(line, " "); line != "" {
				header = append(header, "-- "+line)
			}
		}
		set[i].SQL = strings.Join(header, "\n") + "\nselect 1;\n"
		for _, m := range all[:i] {
			target = append(target, m.Version)
		}
		return set, target
	}
	t.Fatal("UNKNOWN: no migration of this release carries a way back")
	return nil, nil
}

func schemaVersions(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()
	rows, err := conn.Query(t.Context(), `select version::text from schema_version order by version`)
	if err != nil {
		t.Fatal(err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return versions
}

func TestTheReleaseBootsAgainAndWritesAfterARefusedWaysBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cfg := testConfig(t)
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	d.stop()

	// The DSN carries the pool's own parameters, such as pool_max_conns, which a lone connection
	// would send to the server.
	poolConfig, err := pgxpool.ParseConfig(cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, poolConfig.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	testwait.Until(t, "the stopped daemon's hold session to end", func() (bool, bool) {
		var holds int
		if err := conn.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and application_name like 'legion % boot %'`).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		return true, holds == 0
	})
	before := schemaVersions(t, conn)

	set, target := refusingNewest(t)
	var kinds []string
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			kinds = append(kinds, string(kind))
		}
	}
	manifest := waysback.Manifest{Format: waysback.ManifestFormat, Revision: strings.Repeat("ab", 20), Migrations: target, OutboxKinds: kinds}
	for _, feature := range waysback.Features {
		manifest.Procedures = append(manifest.Procedures, waysback.ProcedureAnswer{File: feature.File, Feature: feature.Commit})
	}
	var out bytes.Buffer
	result := waysback.Run(ctx, waysback.Options{DSN: cfg.PostgresDSN, Manifest: manifest, Migrations: set, SQLFiles: store.SQLFiles(), Out: &out})
	t.Logf("the runner exited %d and printed:\n%s", result.Code, out.String())
	if result.Code != waysback.ExitRefused || !strings.Contains(out.String(), "LGW99") {
		t.Fatalf("the runner exited %d, want 3 and the refusal LGW99 that its changed way back raises after its statements ran", result.Code)
	}
	if after := schemaVersions(t, conn); !slices.Equal(after, before) {
		t.Fatalf("the refused run left schema_version with %d versions, want the %d before it", len(after), len(before))
	}

	rebindHeldPorts(t, &cfg)
	d = startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	status, body := d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("controller secret after the refused run = %d; body %s", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	status, body = d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: "ses_controller", OmpSessionFile: "/sessions/ses_controller.jsonl",
		AgentID: "ses_controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller after the refused run = %d; body %s", status, body)
	}
	if locator := d.state().ControllerLocator; locator == nil || locator.SessionID != "ses_controller" {
		t.Fatalf("after the refused run the newer release's write of the controller reads %+v, want ses_controller", locator)
	}
}

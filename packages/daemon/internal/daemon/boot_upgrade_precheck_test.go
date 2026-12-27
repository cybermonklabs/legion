package daemon

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const idleReleaseRemovedBootMigration = 20261225235258

const seedTheStoppedClaimAtBoot = `insert into claims (token, project, tree, issue, role, generation, state, suspended_by,
	session, session_file, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
	values ('legion-legion-legion-1-implementer', 'legion', 'LEGION-1', 'LEGION-1', 'implementer', 1, 'suspended', 'operator',
		'ses_one', 'ses_one.jsonl', jsonb_build_object('runtime', 'tmux', 'claim', 'legion-legion-legion-1-implementer',
		'incarnation', '1:2'), 0, 0, 0, 0)`

func storeBeforeTheLossySuspensionMigrations(t *testing.T, database string) (*store.Store, string) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	cut := slices.IndexFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == idleReleaseRemovedBootMigration
	})
	if cut < 1 {
		t.Fatalf("no embedded migration has version %d", idleReleaseRemovedBootMigration)
	}
	dsn := testdb.Database(t, database)
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store of the release before the lossy migrations: %v", err)
	}
	t.Cleanup(st.Close)
	applyMigrationsByHand(t, st, all[:cut])
	execAllOnStore(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'LEGION-1', 'implementing', 1, 'in_progress', 'A', 1, 1)`)
	return st, dsn
}

func execAllOnStore(t *testing.T, st *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := st.Pool().Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func recordedVersionsOfStore(t *testing.T, st *store.Store) []string {
	t.Helper()
	return textRows(t, st.Pool(), "select version::text as recorded from schema_version order by version")
}

const suspensionRemovedBootMigration = 20261225235259

func embeddedMigrationNamed(t *testing.T, version int, suffix string) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	if !slices.ContainsFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == version && strings.HasSuffix(migration.Name, suffix)
	}) {
		t.Fatalf("no embedded migration %d ends %q", version, suffix)
	}
}

func newestEmbeddedMigration(t *testing.T) int {
	t.Helper()
	all, err := migrations.All()
	if err != nil || len(all) == 0 {
		t.Fatalf("read the embedded migrations: %d, %v", len(all), err)
	}
	return all[len(all)-1].Version
}

// A daemon whose store holds a claim an operator stopped refuses before its first migration,
// with one error line whose message is the refusal's own text and which names the finding, where
// it stopped and that it applied nothing, and leaves the recorded versions as they were. Its
// control is the same store without that row, which boots and migrates.
func TestTheBootStopsWhereTheUpgradePrecheckRefusesAndMigratesWhereItDoesNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stopped bool
	}{
		{name: "a claim whose stop reason the upgrade would lose", stopped: true},
		{name: "no row the upgrade would rewrite"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := storeBeforeTheLossySuspensionMigrations(t, "legion_boot_precheck")
			if row.stopped {
				execAllOnStore(t, st, seedTheStoppedClaimAtBoot)
			}
			recorded := recordedVersionsOfStore(t, st)
			cfg := testConfig(t)
			cfg.PostgresDSN = dsn
			o := fakeRuntime(fake.NewRuntime(), &built{})
			var logged syncBuffer

			if !row.stopped {
				newest := strconv.Itoa(newestEmbeddedMigration(t))
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				booted := make(chan error, 1)
				go func() {
					booted <- run(ctx, cfg, slog.New(slog.NewJSONHandler(&logged, nil)), bootEnviron(cfg, o))
				}()
				testwait.Eventually(t, "the boot to migrate the store it was given", func() bool {
					return slices.Contains(recordedVersionsOfStore(t, st), newest)
				})
				cancel()
				if err := testwait.Receive(t, "the daemon's run to return", booted); err != nil {
					t.Fatalf("the boot on a store that would lose nothing answered %v, want it to migrate and stop clean", err)
				}
				return
			}

			err := run(context.Background(), cfg, slog.New(slog.NewJSONHandler(&logged, nil)), bootEnviron(cfg, o))

			var refused *store.UpgradeRefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("the boot on a store holding a stopped claim answered %v, want an *UpgradeRefusedError", err)
			}
			lines := slices.DeleteFunc(loggedLines(t, logged.String(), `"last_applied":`), func(line map[string]any) bool {
				return line["level"] != slog.LevelError.String()
			})
			if len(lines) != 1 {
				t.Fatalf("the boot logged %d error lines with last_applied, want one; the log reads:\n%s", len(lines), logged.String())
			}
			line := lines[0]
			if line["status"] != "refused" || line["migration"] != float64(0) || line["applied"] != float64(0) || line["last_applied"] != float64(0) {
				t.Errorf("the boot's refusal line is %v; want status refused, migration 0, applied 0 and last_applied 0", line)
			}
			if versions, listed := line["applied_versions"].([]any); !listed || len(versions) != 0 {
				t.Errorf("the boot's refusal line names applied_versions %#v; want an empty list", line["applied_versions"])
			}
			if message, _ := line["msg"].(string); !strings.HasSuffix(message, refused.Stopped()) {
				t.Errorf("the boot's refusal line says %q; want it to end with the refusal's own text %q", message, refused.Stopped())
			}
			embeddedMigrationNamed(t, suspensionRemovedBootMigration, "_suspension_removed.up.sql")
			findings, _ := line["findings"].([]any)
			if len(findings) != 1 {
				t.Fatalf("the boot's refusal line names the findings %v; want the one claim the operator stopped", line["findings"])
			}
			text, _ := findings[0].(string)
			for _, named := range []string{"claim.suspended.operator", "LEGION-1", strconv.Itoa(suspensionRemovedBootMigration)} {
				if !slices.Contains(strings.Fields(text), named) {
					t.Errorf("the boot's refusal line names the finding %q; want it to name %s", text, named)
				}
			}
			if got := recordedVersionsOfStore(t, st); !slices.Equal(got, recorded) {
				t.Fatalf("schema_version records %v after the refusal, want the %v it held: the boot changed nothing", got, recorded)
			}
		})
	}
}

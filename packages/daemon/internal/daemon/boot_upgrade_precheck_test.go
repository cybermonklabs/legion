package daemon

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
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
	return textRows(t, st.Pool(), "select version::text from schema_version order by version")
}

func newestEmbeddedMigration(t *testing.T) int {
	t.Helper()
	all, err := migrations.All()
	if err != nil || len(all) == 0 {
		t.Fatalf("read the embedded migrations: %d, %v", len(all), err)
	}
	return all[len(all)-1].Version
}

// A daemon whose store holds a row a lossy migration would rewrite stops before any schema
// change, with one error line naming the precheck, and leaves the recorded versions as they were.
// Its control is the same store without that row, which boots and migrates.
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
			lines := loggedLines(t, logged.String(), "the upgrade precheck stopped the boot before any schema change")
			if len(lines) != 1 {
				t.Fatalf("the boot logged its refusal in %d lines, want one; the log reads:\n%s", len(lines), logged.String())
			}
			if lines[0]["level"] != slog.LevelError.String() || lines[0]["status"] != refused.Result.Status ||
				lines[0]["code"] != refused.Code() {
				t.Errorf("the boot's line of the refusal is %v, want an error line naming the precheck's status and code", lines[0])
			}
			if lines[0]["checks"] == nil || lines[0]["findings"] == nil {
				t.Errorf("the boot's line of the refusal is %v, want it to name the checks and the findings", lines[0])
			}
			if got := recordedVersionsOfStore(t, st); !slices.Equal(got, recorded) {
				t.Fatalf("schema_version records %d versions after the refusal, want the %d it held: the boot changed nothing",
					len(got), len(recorded))
			}
		})
	}
}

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

func newestEmbeddedMigration(t *testing.T) int {
	t.Helper()
	all, err := migrations.All()
	if err != nil || len(all) == 0 {
		t.Fatalf("read the embedded migrations: %d, %v", len(all), err)
	}
	return all[len(all)-1].Version
}

// A daemon whose store another project's daemon still holds refuses before its first migration,
// with one error line that names that project, where it stopped and the newest version the store
// records, and leaves the recorded versions as they were. Its control is the same store without
// that hold, which this build converts at boot: the daemon serves, and the claim an operator
// stopped keeps its stop as a standing operator hold. Each boot runs under the test's deadline, so
// a boot that takes the wrong path fails rather than hangs.
func TestTheBootStopsWhereTheUpgradePrecheckRefusesAndMigratesWhereItDoesNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held bool
	}{
		{name: "another project's daemon holds its hold key", held: true},
		{name: "nothing the conversion refuses"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, dsn := storeBeforeTheLossySuspensionMigrations(t, "legion_boot_precheck")
			execAllOnStore(t, st, seedTheStoppedClaimAtBoot)
			if row.held {
				hold, err := st.TakeProject(testwait.Context(t), "OTHER", store.ProjectLockOptions{})
				if err != nil {
					t.Fatalf("take project OTHER's hold: %v", err)
				}
				t.Cleanup(func() { _ = hold.Release(context.Background()) })
			}
			recorded := recordedVersionsOfStore(t, st)
			cfg := testConfig(t)
			cfg.PostgresDSN = dsn
			o := fakeRuntime(fake.NewRuntime(), &built{})

			if !row.held {
				d := startDaemon(t, cfg, o)
				if got := recordedVersionsOfStore(t, st); !slices.Contains(got, strconv.Itoa(newestEmbeddedMigration(t))) {
					t.Fatalf("the serving daemon's store records %v, want every embedded migration", got)
				}
				holds := textRows(t, st.Pool(), `select class || ' ' || (consumed_at is null)::text from claim_holds
					where token = 'legion-legion-legion-1-implementer'`)
				if !slices.Equal(holds, []string{"operator true"}) {
					t.Errorf("the converted store holds %q for the claim the operator stopped, want one standing operator hold", holds)
				}
				d.stop()
				return
			}

			var logged syncBuffer
			err := run(testwait.Context(t), cfg, slog.New(slog.NewJSONHandler(&logged, nil)), bootEnviron(cfg, o))

			var refused *store.UpgradeRefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("the boot on a store another project's daemon holds answered %v, want an *UpgradeRefusedError", err)
			}
			lines := slices.DeleteFunc(loggedLines(t, logged.String(), `"last_applied":`), func(line map[string]any) bool {
				return line["level"] != slog.LevelError.String()
			})
			if len(lines) != 1 {
				t.Fatalf("the boot logged %d error lines with last_applied, want one; the log reads:\n%s", len(lines), logged.String())
			}
			line := lines[0]
			newest := recorded[len(recorded)-1]
			if line["status"] != "refused" || line["migration"] != float64(0) || line["applied"] != float64(0) ||
				strconv.FormatFloat(line["last_applied"].(float64), 'f', -1, 64) != newest {
				t.Errorf("the boot's refusal line is %v; want status refused, migration 0, applied 0 and last_applied %s", line, newest)
			}
			findings, _ := line["findings"].([]any)
			if len(findings) != 1 {
				t.Fatalf("the boot's refusal line names the findings %v; want the one project whose daemon holds its key", line["findings"])
			}
			text, _ := findings[0].(string)
			if fields := strings.Fields(text); len(fields) < 2 || fields[0] != "migration" || fields[1] != "0" || !slices.Contains(fields, "OTHER") {
				t.Errorf("the boot's refusal line names the finding %q; want migration 0 and the project OTHER", text)
			}
			if got := recordedVersionsOfStore(t, st); !slices.Equal(got, recorded) {
				t.Fatalf("schema_version records %v after the refusal, want the %v it held: the boot changed nothing", got, recorded)
			}
		})
	}
}

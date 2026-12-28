package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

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

func storeBeforeTheLossySuspensionMigrations(t *testing.T, database string, pending int) (*store.Store, string) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	cut := slices.IndexFunc(all, func(migration migrations.Migration) bool {
		return migration.Version == idleReleaseRemovedBootMigration
	})
	if cut < 1+pending {
		t.Fatalf("no embedded migration has version %d after %d others", idleReleaseRemovedBootMigration, pending)
	}
	for _, migration := range all[cut-pending : cut] {
		if slices.Contains(store.UpgradeGuardedVersions(), int64(migration.Version)) {
			t.Fatalf("%s is guarded, so a boot would check it in its own transaction before it applied any migration", migration.Name)
		}
	}
	dsn := testdb.Database(t, database)
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store of the release before the lossy migrations: %v", err)
	}
	t.Cleanup(st.Close)
	applyMigrationsByHand(t, st, all[:cut-pending])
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

func listedVersions(value any) ([]string, bool) {
	entries, listed := value.([]any)
	if !listed {
		return nil, false
	}
	versions := make([]string, 0, len(entries))
	for _, entry := range entries {
		version, isNumber := entry.(float64)
		if !isNumber {
			return nil, false
		}
		versions = append(versions, strconv.FormatFloat(version, 'f', -1, 64))
	}
	return versions, true
}

type listedStep struct {
	version   int64
	migration string
	action    store.RollbackAction
	reason    string
}

func listedRollback(value any) ([]listedStep, bool) {
	entries, listed := value.([]any)
	if !listed {
		return nil, false
	}
	steps := make([]listedStep, 0, len(entries))
	for _, entry := range entries {
		fields, _ := entry.(map[string]any)
		version, isNumber := fields["version"].(float64)
		migration, isText := fields["migration"].(string)
		action, isAction := fields["action"].(string)
		reason, isReason := fields["reason"].(string)
		if _, named := fields["reason"]; !isNumber || !isText || !isAction || named && !isReason {
			return nil, false
		}
		steps = append(steps, listedStep{version: int64(version), migration: migration, action: store.RollbackAction(action), reason: reason})
	}
	return steps, true
}

func versionsOf6ca8f1c4(t *testing.T) []int64 {
	t.Helper()
	text, err := os.ReadFile("../store/testdata/migrations-at-6ca8f1c4.txt")
	if err != nil {
		t.Fatalf("read the migrations of 6ca8f1c4: %v", err)
	}
	var versions []int64
	for _, line := range strings.Split(string(text), "\n") {
		name, isUp := strings.CutSuffix(path.Base(line), ".up.sql")
		if strings.HasPrefix(line, "#") || !isUp {
			continue
		}
		prefix, _, _ := strings.Cut(name, "_")
		version, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			t.Fatalf("../store/testdata/migrations-at-6ca8f1c4.txt lists %q, whose name starts with no version", line)
		}
		versions = append(versions, version)
	}
	if len(versions) == 0 {
		t.Fatal("../store/testdata/migrations-at-6ca8f1c4.txt lists no migration, so this test compares nothing")
	}
	return versions
}

func rollbackActionsTo6ca8f1c4(t *testing.T) map[int64]listedStep {
	t.Helper()
	text, err := os.ReadFile("../store/testdata/rollback-to-6ca8f1c4.txt")
	if err != nil {
		t.Fatalf("read the rollback to 6ca8f1c4: %v", err)
	}
	actions := map[int64]listedStep{}
	for _, line := range strings.Split(string(text), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.SplitN(line, " ", 3)
		if len(fields) < 2 {
			t.Fatalf("../store/testdata/rollback-to-6ca8f1c4.txt has the row %q; want <version> <action> [<reason>]", line)
		}
		version, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			t.Fatalf("../store/testdata/rollback-to-6ca8f1c4.txt has the row %q; want <version> <action> [<reason>]", line)
		}
		step := listedStep{version: version, action: store.RollbackAction(fields[1])}
		if len(fields) == 3 {
			step.reason = fields[2]
		}
		actions[version] = step
	}
	return actions
}

func expectedRollback(t *testing.T, newestFirst []string) []listedStep {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	actions := rollbackActionsTo6ca8f1c4(t)
	held := versionsOf6ca8f1c4(t)
	var steps []listedStep
	for _, recorded := range newestFirst {
		version, err := strconv.ParseInt(recorded, 10, 64)
		if err != nil {
			t.Fatalf("read the recorded version %q: %v", recorded, err)
		}
		if slices.Contains(held, version) {
			continue
		}
		at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return int64(migration.Version) == version })
		if at < 0 {
			t.Fatalf("no embedded migration has the recorded version %d", version)
		}
		step, expected := actions[version]
		if !expected {
			t.Fatalf("the store records %d, above 6ca8f1c4's versions, and ../store/testdata/rollback-to-6ca8f1c4.txt names no action for it", version)
		}
		step.migration = strings.TrimSuffix(all[at].Name, ".up.sql")
		steps = append(steps, step)
	}
	return steps
}

func claimsShareLockAwaited(t *testing.T, st *store.Store) bool {
	t.Helper()
	var waiting bool
	if err := st.Pool().QueryRow(context.Background(), `select exists (select 1 from pg_locks
		where relation = 'claims'::regclass and mode = 'ShareLock' and not granted)`).Scan(&waiting); err != nil {
		t.Fatalf("read whether a session waits for a share lock on claims: %v", err)
	}
	return waiting
}

// A daemon whose store holds a claim an operator stopped refuses before its first migration,
// with one error line whose message is the refusal's own text and which names the finding, where
// it stopped, that it applied nothing, the versions the store records, newest first, and the
// rollback to 6ca8f1c4: each recorded version 6ca8f1c4 lacks, newest first, with its action. It
// leaves the recorded versions as they were. Where the operator's stop lands while the boot waits
// in the first lossy version's transaction, after it applied the migration before that one, the
// line names that migration as applied, and the versions and the rollback the store then records.
// Its control is the same store without that row, which boots and migrates.
func TestTheBootStopsWhereTheUpgradePrecheckRefusesAndMigratesWhereItDoesNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stopped bool
		late    bool
	}{
		{name: "a claim whose stop reason the upgrade would lose", stopped: true},
		{name: "a claim stopped after the boot applied the migration before the lossy ones", stopped: true, late: true},
		{name: "no row the upgrade would rewrite"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pending := 0
			if row.late {
				pending = 1
			}
			st, dsn := storeBeforeTheLossySuspensionMigrations(t, "legion_boot_precheck", pending)
			if row.stopped && !row.late {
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

			var err error
			if row.late {
				ctx := testwait.Context(t)
				writer, begun := st.Pool().BeginTx(ctx, pgx.TxOptions{})
				if begun != nil {
					t.Fatalf("begin the late writer's transaction: %v", begun)
				}
				t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
				if _, err := writer.Exec(ctx, seedTheStoppedClaimAtBoot); err != nil {
					t.Fatalf("write the stopped claim: %v", err)
				}
				booted := make(chan error, 1)
				go func() {
					booted <- run(context.Background(), cfg, slog.New(slog.NewJSONHandler(&logged, nil)), bootEnviron(cfg, o))
				}()
				testwait.Eventually(t, "the boot's lossy version to wait for the late writer's lock on claims", func() bool {
					return len(booted) > 0 || claimsShareLockAwaited(t, st)
				})
				if err := writer.Commit(ctx); err != nil {
					t.Fatalf("commit the late writer's claim: %v", err)
				}
				err = testwait.Receive(t, "the daemon's run to return", booted)
			} else {
				err = run(context.Background(), cfg, slog.New(slog.NewJSONHandler(&logged, nil)), bootEnviron(cfg, o))
			}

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
			after := recordedVersionsOfStore(t, st)
			added := slices.DeleteFunc(slices.Clone(after), func(version string) bool { return slices.Contains(recorded, version) })
			applied, listed := listedVersions(line["applied_versions"])
			if !listed || !slices.Equal(applied, added) {
				t.Errorf("the boot's refusal line names applied_versions %#v; schema_version gained %v", line["applied_versions"], added)
			}
			if row.late {
				if line["status"] != "refused" || line["migration"] == float64(0) || len(added) == 0 {
					t.Errorf("the boot's refusal line is %v after the boot added %v; want status refused inside a version's transaction after it applied a version",
						line, added)
				}
			} else if line["status"] != "refused" || line["migration"] != float64(0) || line["applied"] != float64(0) || line["last_applied"] != float64(0) {
				t.Errorf("the boot's refusal line is %v; want status refused, migration 0, applied 0 and last_applied 0", line)
			}
			newestFirst := textRows(t, st.Pool(), "select version::text from schema_version order by applied_at desc, version desc")
			if named, listed := listedVersions(line["recorded_versions"]); !listed || !slices.Equal(named, newestFirst) {
				t.Errorf("the boot's refusal line names recorded_versions %#v; schema_version records %d versions, newest first %v",
					line["recorded_versions"], len(newestFirst), newestFirst)
			}
			if line["rollback_target"] != string(store.RollbackTo6ca8f1c4) {
				t.Errorf("the boot's refusal line names rollback_target %#v; want %q, whose every version the store records", line["rollback_target"], store.RollbackTo6ca8f1c4)
			}
			want := expectedRollback(t, newestFirst)
			if len(want) == 0 {
				t.Fatal("the store records no version above 6ca8f1c4's, so this case reads no rollback")
			}
			if steps, listed := listedRollback(line["rollback"]); !listed || !slices.Equal(steps, want) {
				t.Errorf("the boot's refusal line names rollback %#v; want each recorded version 6ca8f1c4 lacks, newest first, %+v", line["rollback"], want)
			}
			if _, named := line["ways_back"]; named {
				t.Errorf("the boot's refusal line still names ways_back %#v", line["ways_back"])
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
			if !row.late && !slices.Equal(after, recorded) {
				t.Fatalf("schema_version records %v after the refusal, want the %v it held: the boot changed nothing", after, recorded)
			}
		})
	}
}

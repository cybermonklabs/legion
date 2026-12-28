package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const newestVersionThe6ca8f1c4DaemonEmbeds = 20261223125516

func storeDowngrade(t *testing.T, settings storeSettings, args ...string) precheckRun {
	t.Helper()
	return storeRun(t, settings, "downgrade", args...)
}

func downgradeOf(t *testing.T, r precheckRun) store.StoreDowngrade {
	t.Helper()
	if r.stderr != "" {
		t.Fatalf("a valid invocation wrote %q on stderr, want nothing", r.stderr)
	}
	var result store.StoreDowngrade
	if err := json.Unmarshal([]byte(r.stdout), &result); err != nil || strings.Count(r.stdout, "\n") != 1 || !strings.HasSuffix(r.stdout, "\n") {
		t.Fatalf("stdout is not one JSON object and one LF (%v): %q", err, r.stdout)
	}
	if !strings.Contains(r.stdout, `"findings":[`) {
		t.Fatalf("stdout prints no list of findings: %q", r.stdout)
	}
	want := map[string]int{store.UpgradeClean: 0, store.Downgraded: 0, store.UpgradeRefused: 2, store.UpgradeUnknown: 3}
	if exit, known := want[result.Status]; !known || exit != r.code {
		t.Fatalf("status %q exited %d", result.Status, r.code)
	}
	return result
}

func convertedDatabase(t *testing.T, project string) string {
	t.Helper()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_cmd_downgrade")
	seed, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Close()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var old []migrations.Migration
	for _, migration := range all {
		if migration.Version <= newestVersionThe6ca8f1c4DaemonEmbeds {
			old = append(old, migration)
		}
	}
	if _, err := seed.PG().Migrate(ctx, old); err != nil {
		t.Fatalf("migrate the store to the versions 6ca8f1c4 embeds: %v", err)
	}
	booting, err := store.OpenGated(ctx, dsn, pg.Gate{Project: project}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer booting.Close()
	if _, err := booting.MigrateForBoot(ctx, project); err != nil {
		t.Fatalf("convert the store at a boot of %s: %v", project, err)
	}
	return dsn
}

// A target other than compat or 6ca8f1c4 is a malformed invocation: exit 1, the fixed usage text
// and nothing on standard output. Its control, the same invocation with --to compat, runs.
func TestStoreDowngradeRefusesATargetItDoesNotKnow(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing")
	r := storeDowngrade(t, precheckTestSettings(""), "--postgres-dsn-file", missing, "--project", "PROOF", "--to", "legion-v36.0.0")
	if r.code != 1 || r.stdout != "" || r.stderr != storeDowngradeUsage {
		t.Fatalf("an unknown target = exit %d, stdout %q, stderr %q; want exit 1 with the usage text alone", r.code, r.stdout, r.stderr)
	}
	result := downgradeOf(t, storeDowngrade(t, precheckTestSettings(""), "--postgres-dsn-file", missing, "--project", "PROOF", "--to", "compat"))
	if result.Status != store.UpgradeUnknown || result.Error == nil || *result.Error != store.PrecheckErrorDSNFile {
		t.Fatalf("control: --to compat with a missing file = %+v, want unknown with %s", result, store.PrecheckErrorDSNFile)
	}
}

// Each failure before the store is read prints a bounded code and no part of the DSN.
func TestStoreDowngradePrintsNoPartOfItsDSNOnAnyPath(t *testing.T) {
	t.Parallel()
	host := testport.Refused(t)
	const secret, login, database = "fixture-secret-7d1e", "fixture-login", "fixture-db"
	usable := "postgres://" + login + ":" + secret + "@" + host + "/" + database + "?sslmode=disable"
	for _, target := range []string{store.DowngradeToCompat, store.DowngradeToOld} {
		for name, tc := range map[string]struct {
			file string
			want string
		}{
			"a file that is not there":     {file: filepath.Join(t.TempDir(), "missing"), want: store.PrecheckErrorDSNFile},
			"a DSN that names no database": {file: dsnFile(t, "postgres://"+login+":"+secret+"@"+host), want: store.PrecheckErrorDSNInvalid},
			"a port nothing answers":       {file: dsnFile(t, usable), want: store.PrecheckErrorConnect},
		} {
			t.Run(target+" "+name, func(t *testing.T) {
				r := storeDowngrade(t, precheckTestSettings(host), "--postgres-dsn-file", tc.file, "--project", "OTHER", "--to", target)
				result := downgradeOf(t, r)
				if result.Status != store.UpgradeUnknown || result.Error == nil || *result.Error != tc.want || result.Target != target {
					t.Fatalf("%s = %+v; want unknown for %s", name, result, tc.want)
				}
				for _, part := range []string{secret, login, database, host} {
					if strings.Contains(r.stdout+r.stderr, part) {
						t.Fatalf("the command printed part of the DSN (%q)", part)
					}
				}
			})
		}
	}
}

// On a converted store --to compat is clean and writes nothing, --to 6ca8f1c4 takes it back and
// reports the versions it reversed and left standing, and --to compat then refuses the store no
// cutover row stands for, as the compatibility image's boot would.
func TestStoreDowngradeTakesAConvertedStoreBack(t *testing.T) {
	t.Parallel()
	const project = "PROOF"
	file := dsnFile(t, convertedDatabase(t, project))
	settings := precheckTestSettings("")

	compat := downgradeOf(t, storeDowngrade(t, settings, "--postgres-dsn-file", file, "--project", project, "--to", "compat"))
	if compat.Status != store.UpgradeClean || len(compat.Lacking) != 0 {
		t.Fatalf("--to compat on the converted store = %+v, want clean", compat)
	}

	back := downgradeOf(t, storeDowngrade(t, settings, "--postgres-dsn-file", file, "--project", project, "--to", "6ca8f1c4"))
	if back.Status != store.Downgraded || len(back.Reversed) == 0 || back.Reversed[len(back.Reversed)-1] != migrations.UpgradeRepair {
		t.Fatalf("--to 6ca8f1c4 = %+v, want downgraded with the repair reversed last", back)
	}

	again := downgradeOf(t, storeDowngrade(t, settings, "--postgres-dsn-file", file, "--project", project, "--to", "compat"))
	if again.Status != store.UpgradeRefused {
		t.Fatalf("--to compat after the downgrade = %+v, want refused: no cutover row stands", again)
	}
	repeat := downgradeOf(t, storeDowngrade(t, settings, "--postgres-dsn-file", file, "--project", project, "--to", "6ca8f1c4"))
	if repeat.Status != store.UpgradeRefused {
		t.Fatalf("--to 6ca8f1c4 a second time = %+v, want refused: no conversion stands to reverse", repeat)
	}
}

// --to 6ca8f1c4 on a converted store that records another project whose writer the census cannot
// read answers unknown with writer_unknown, exit 3, and one finding naming that project; its
// control, the same converted store with no other project, is taken back.
func TestStoreDowngradeNamesTheProjectTheCensusCannotRead(t *testing.T) {
	t.Parallel()
	const project, other = "PROOF", "OTHER"
	for _, row := range []struct {
		name  string
		other bool
	}{
		{name: "another project's daemon wrote the store", other: true},
		{name: "control: no other project", other: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dsn := convertedDatabase(t, project)
			if row.other {
				seed, err := store.Open(testwait.Context(t), dsn)
				if err != nil {
					t.Fatal(err)
				}
				defer seed.Close()
				if _, err := seed.Pool().Exec(testwait.Context(t), `insert into daemon_boot (project, started_at, stopped_at)
					values ($1, now(), now())`, other); err != nil {
					t.Fatalf("record a boot of %s: %v", other, err)
				}
			}

			result := downgradeOf(t, storeDowngrade(t, precheckTestSettings(""), "--postgres-dsn-file", dsnFile(t, dsn), "--project", project, "--to", "6ca8f1c4"))

			if !row.other {
				if result.Status != store.Downgraded {
					t.Fatalf("--to 6ca8f1c4 with no other project = %+v, want downgraded", result)
				}
				return
			}
			if result.Status != store.UpgradeUnknown || result.Error == nil || *result.Error != store.PrecheckErrorWriterUnknown {
				t.Fatalf("--to 6ca8f1c4 = %+v, want unknown with %s", result, store.PrecheckErrorWriterUnknown)
			}
			if len(result.Findings) != 1 || len(result.Findings[0].Projects) != 1 || result.Findings[0].Projects[0] != other {
				t.Errorf("the unknown answer names %+v, want one finding naming %s", result.Findings, other)
			}
		})
	}
}

// --to 6ca8f1c4 on a converted store that holds a pending admission slot reservation is refused,
// exit 2, by the downgrade's read-only check before any write, so the way back of 20261226171259 and
// its guard never run: one finding, that version, the condition naming the guard it stands for, one
// row and the reservation's issue. Its control, the same store with the reservation cleared, is taken back.
func TestStoreDowngradeRefusesAPendingAdmissionSlotReservationNamingItsVersion(t *testing.T) {
	t.Parallel()
	const project = "PROOF"
	for _, row := range []struct {
		name    string
		cleared bool
	}{
		{name: "an admission slot reservation is pending"},
		{name: "control: the reservation cleared", cleared: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dsn := convertedDatabase(t, project)
			seed, err := store.Open(testwait.Context(t), dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer seed.Close()
			statements := []string{
				`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
					values ('PROOF-1', 'PROOF-1', 'proof', 'a reserved issue', 'implementing', 1, 'in_progress', 'A', 1)`,
				`insert into admission_slot_reservations (issue, tree, generation, dispatch_revision, slot_index, reserved_at)
					values ('PROOF-1', 'PROOF-1', 1, 1, 0, now())`,
			}
			if row.cleared {
				statements = append(statements, `delete from admission_slot_reservations`)
			}
			for _, statement := range statements {
				if _, err := seed.Pool().Exec(testwait.Context(t), statement); err != nil {
					t.Fatalf("seed the converted store: %v", err)
				}
			}

			result := downgradeOf(t, storeDowngrade(t, precheckTestSettings(""), "--postgres-dsn-file", dsnFile(t, dsn), "--project", project, "--to", "6ca8f1c4"))

			if row.cleared {
				if result.Status != store.Downgraded {
					t.Fatalf("--to 6ca8f1c4 with the reservation cleared = %+v, want downgraded", result)
				}
				return
			}
			const condition = "admission slot reservations are still pending, which the way back of 20261226171259 refuses"
			if result.Status != store.UpgradeRefused || len(result.Findings) != 1 {
				t.Fatalf("--to 6ca8f1c4 with a pending reservation = %+v, want refused with one finding", result)
			}
			if got := result.Findings[0]; got.Migration != 20261226171259 || got.Condition != condition || got.Rows != 1 ||
				len(got.Issues) != 1 || got.Issues[0] != "PROOF-1" {
				t.Fatalf("the finding = %+v, want migration 20261226171259, condition %q, 1 row and issue PROOF-1", got, condition)
			}
		})
	}
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestASeededStoreIsTakenOver(t *testing.T) {
	t.Parallel()
	o := checkStore(t, seededStore(t), options{})
	requireOK(t, o)
	for _, step := range []string{"dump", "versions", "schema", "reviewed", "stops", "migrate", "diff", "boot", "boot again", "read", "way back"} {
		if !strings.HasPrefix(o.step(step), "step "+step+": ok") {
			t.Errorf("step line %q; want step %s ok", o.step(step), step)
		}
	}
	for _, want := range []string{fmt.Sprintf("%d migrations will be applied", newMigrations(t)), "copy untouched ", "copy migrated ", "copy booted "} {
		if !strings.Contains(o.stdout, want) {
			t.Errorf("the output does not say %q", want)
		}
	}
	if strings.Contains(o.stdout, "unlisted word") {
		t.Error("a word that the build itself writes is not printed")
	}
	if want := "step base reads: ok the store holds no base read"; !strings.HasPrefix(o.step("base reads"), want) {
		t.Errorf("step line %q, want %q: the reads of another project's build hold this store up", o.step("base reads"), want)
	}
	if !strings.Contains(o.markdown, "\nOK: ") {
		t.Error("report.md does not begin with its verdict")
	}
	var report struct {
		Verdict string `json:"verdict"`
		Groups  []any  `json:"groups"`
	}
	if err := json.Unmarshal([]byte(o.json), &report); err != nil || report.Verdict != "OK" || len(report.Groups) == 0 {
		t.Errorf("report.json: verdict %q, %d groups, error %v", report.Verdict, len(report.Groups), err)
	}
}

func TestAStoreWithNoRecordOnAServerWithNoStatedTLSModeIsRead(t *testing.T) {
	t.Parallel()
	plain, _, _ := strings.Cut(scratchServer(t).dsn, "?")
	o := checkStore(t, seededStore(t), options{noRecord: true, dsn: plain})
	if o.code != 0 {
		t.Errorf("exit %d, want 0", o.code)
	}
	if !strings.Contains(o.stdout, "SNAPSHOT_RECORD is not set: the dump was not compared with its record") {
		t.Error("the output does not say that the record was not compared")
	}
}

func TestAStoreWithAnotherRowCountThanItsRecordIsRefused(t *testing.T) {
	t.Parallel()
	o := checkStore(t, seededStore(t), options{record: func(record map[string]any) {
		record["rows"].(map[string]int64)["public.outbox"]++
	}})
	requireRefused(t, o, "versions", "public.outbox", "the record")
}

func TestADumpWithAnotherDigestThanItsRecordIsUnknown(t *testing.T) {
	t.Parallel()
	o := checkStore(t, emptyStore(t), options{record: func(record map[string]any) { record["sha256"] = strings.Repeat("0", 64) }})
	requireUnknown(t, o)
}

func TestTheRecordsOwnTextsAreNotPrinted(t *testing.T) {
	t.Parallel()
	t.Run("name", func(t *testing.T) {
		t.Parallel()
		o := checkStore(t, seededStore(t), options{record: func(record map[string]any) { record["name"] = planted }})
		requireOK(t, o)
		requireNothingPlanted(t, o)
	})
	t.Run("project", func(t *testing.T) {
		t.Parallel()
		o := checkStore(t, emptyStore(t), options{record: func(record map[string]any) { record["project"] = planted }})
		requireUnknown(t, o)
		requireNothingPlanted(t, o)
	})
}

func TestALockThatIsNotGivenInTimeIsNoRefusal(t *testing.T) {
	t.Parallel()
	requireUnknown(t, rehearse(t, seededStore(t), losing(`do $$ begin raise exception 'x' using errcode = 'lock_not_available'; end $$;`), "migrate"))
}

func TestWhatIsRestoredIsWhatWasHashed(t *testing.T) {
	t.Parallel()
	losingStore := seededStore(t)
	alter(t, losingStore, queueRow, "close_read", `{"generation":1}`)
	clean, loses := dumpOf(t, seededStore(t)), dumpOf(t, losingStore)
	overwrite := func(dump, with string) error {
		content, err := os.ReadFile(with)
		if err != nil {
			return err
		}
		return os.WriteFile(dump, content, 0o600)
	}
	for name, c := range map[string]struct {
		hashed, later, after, back string
		change                     func(dump, with string) error
		code                       int
	}{
		"a store that loses work, and the clean one put back": {clean, loses, "step dump: ", "step read: ", overwrite, exitOK},
		"a clean store, and the one that loses work put back": {loses, clean, "step dump: ", "step read: ", overwrite, exitRefused},
		"a store that loses work, after the restore":          {clean, loses, "step read: ", "", overwrite, exitOK},
		"another file under the same name":                    {clean, loses, "step dump: ", "", func(dump, with string) error { return errors.Join(os.Remove(dump), overwrite(dump, with)) }, exitOK},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dump := filepath.Join(t.TempDir(), "store.dump")
			if err := overwrite(dump, c.hashed); err != nil {
				t.Fatal(err)
			}
			changed := &killer{after: c.after, kill: func() {
				if err := c.change(dump, c.later); err != nil {
					t.Error(err)
				}
			}}
			out := []io.Writer{changed}
			if c.back != "" {
				out = append(out, &killer{after: c.back, kill: func() {
					if err := overwrite(dump, c.hashed); err != nil {
						t.Error(err)
					}
				}})
			}
			code := run(t.Context(), inputs{dump: dump, dsn: scratchServer(t).dsn, artifacts: t.TempDir()}, reviewedJSON, io.MultiWriter(out...))
			said := changed.text.String()
			if code != c.code {
				t.Errorf("exit %d, want %d:\n%s", code, c.code, said)
			}
			if lost := strings.Contains(said, "kind=close_read"); lost != (c.hashed == loses) {
				t.Errorf("the report names the lost read: %v, and the dump that was hashed loses it: %v", lost, c.hashed == loses)
			}
		})
	}
}

func TestTheChecksCopyOfTheDumpIsItsOwnAndGoes(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "store.dump")
	if err := os.WriteFile(source, []byte("a dump"), 0o644); err != nil {
		t.Fatal(err)
	}
	dump, err := copyDump(source)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{dump.dir: 0o700, dump.path: 0o600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: mode %v, error %v; want %v", path, info, err, want)
		}
	}
	directory, err := copyDump(filepath.Dir(source))
	if err == nil {
		t.Error("a directory passes for a dump")
	}
	for _, copied := range []*privateDump{dump, directory} {
		if err := copied.remove(); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(copied.dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the copy stays: %v", err)
		}
	}
	for name, sql := range map[string]string{"a run that ends": "select 1", "a dump that is refused": "create view planted_view as select 1 as one"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, dir := seededStore(t), t.TempDir()
			alter(t, store, sql)
			checkStore(t, store, options{environment: []string{"TMPDIR=" + dir}})
			if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
				t.Errorf("the check leaves %v behind (error %v)", left, err)
			}
		})
	}
}

func TestAFirstCheckThatDoesNotFinishGivesNothingToTheNext(t *testing.T) {
	t.Parallel()
	for name, fault := range map[string]error{
		"a statement that fails": &pgconn.PgError{Code: "42P01"}, "a server that fails": &pgconn.PgError{Code: "53100"}, "an error of its own": unknown("no"),
	} {
		c := &check{report: &report{out: io.Discard}}
		_, err := must(t.Context(), c, "dump", func() (*passedDump, word, error) { return nil, "", fault })
		if err == nil {
			t.Errorf("%s: the run goes on", name)
		}
		if code := c.report.end("", err); code != exitUnknown {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
}

func requireUnknown(t *testing.T, o outcome) {
	t.Helper()
	if o.code != 2 || !strings.HasPrefix(o.last(), "legion-store-check: UNKNOWN: ") {
		t.Errorf("exit %d, last line %q; want exit 2 and UNKNOWN", o.code, o.last())
	}
	if strings.Contains(o.everything(), "legion-store-check: OK") {
		t.Error("a check that could not run says OK")
	}
}

func TestAnUnreadableDumpIsUnknown(t *testing.T) {
	t.Parallel()
	dump := filepath.Join(t.TempDir(), "store.dump")
	if err := os.WriteFile(dump, []byte("this is no dump, and it holds "+planted), 0o600); err != nil {
		t.Fatal(err)
	}
	o := checkDump(t, dump, nil, options{noRecord: true})
	requireUnknown(t, o)
	if !strings.Contains(o.last(), "SNAPSHOT_DUMP is no archive that pg_restore reads") {
		t.Errorf("last line %q; want it to blame the dump", o.last())
	}
	requireNothingPlanted(t, o)
}

func TestANoServerCheckIsUnknown(t *testing.T) {
	t.Parallel()
	dump := filepath.Join(t.TempDir(), "store.dump")
	if err := os.WriteFile(dump, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	o := checkDump(t, dump, nil, options{noRecord: true, dsn: "postgres://nobody:" + planted + "@127.0.0.1:1/none?sslmode=disable"})
	requireUnknown(t, o)
	requireNothingPlanted(t, o)
}

func TestAVersionTheBuildDoesNotKnowIsRefused(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, "insert into schema_version (version) values (20261225192954)")
	o := checkStore(t, seeded, options{})
	requireRefused(t, o, "versions", "the new daemon does not know version 20261225192954, which this store holds")
}

func TestAManifestWithoutAMigrationIsRefused(t *testing.T) {
	t.Parallel()
	o := checkStore(t, seededStore(t), options{manifest: func(manifest map[string]any) {
		manifest["migrations"] = slices.DeleteFunc(manifest["migrations"].([]any), func(entry any) bool {
			return entry.(map[string]any)["name"] == "claims_over"
		})
	}})
	requireRefused(t, o, "reviewed", "claims_over", "is not in the reviewed manifest")
}

func TestAMigrationChangedSinceItsReviewIsRefused(t *testing.T) {
	t.Parallel()
	o := checkStore(t, seededStore(t), options{manifest: func(manifest map[string]any) {
		for _, entry := range manifest["migrations"].([]any) {
			if entry := entry.(map[string]any); entry["name"] == "claims_over" {
				entry["sha256"] = strings.Repeat("0", 64)
			}
		}
	}})
	requireRefused(t, o, "reviewed", "claims_over", "changed since its review")
}

func TestAStopWhilePgRestoreRunsSaysThatTheCheckWasStopped(t *testing.T) {
	t.Parallel()
	real, dir := postgresProgram(t, "pg_restore"), t.TempDir()
	dump, held, arguments := dumpOf(t, seededStore(t)), filepath.Join(dir, "held.dump"), filepath.Join(dir, "arguments")
	if err := syscall.Mkfifo(held, 0o600); err != nil {
		t.Fatal(err)
	}
	wrapper := fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *--dbname=*) echo \"$@\" > '%s'; set -- \"$1\" \"$2\" \"$3\" \"$4\" '%s';; esac\nexec '%s' \"$@\"\n", arguments, held, real)
	if err := testexec.WriteFile(filepath.Join(dir, "pg_restore"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	o := checkDump(t, dump, nil, options{noRecord: true, path: dir + ":" + os.Getenv("PATH"), during: func(check *os.Process, scratch *server) {
		writer := heldOpen(t, held)
		t.Cleanup(func() { _ = writer.Close() })
		said, err := os.ReadFile(arguments)
		if err != nil {
			t.Fatal(err)
		}
		if stands := scratch.databases(t); len(stands) != 4 {
			t.Errorf("pg_restore runs with %q, and the server holds %q; want one database more than a fresh server", said, stands)
		}
		if err := check.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
	}})
	if want := "legion-store-check: UNKNOWN: the check was stopped before it finished"; o.code != 2 || o.last() != want {
		t.Errorf("exit %d, last line %q; want exit 2 and %q", o.code, o.last(), want)
	}
}

func heldOpen(t *testing.T, fifo string) *os.File {
	t.Helper()
	return testwait.Until(t, "pg_restore to open the dump", func() (*os.File, bool) {
		writer, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		if err != nil && !errors.Is(err, syscall.ENXIO) {
			t.Fatal(err)
		}
		return writer, err == nil
	})
}

func TestAClaimLostDuringTheMigrationIsRefused(t *testing.T) {
	t.Parallel()
	o := rehearse(t, seededStore(t), losing("delete from claims where token = 'legion-fix-fix-1-implementer';"), "diff")
	requireRefused(t, o, "diff", "claims", "deleted", "state=idle", "FIX-1", "no reviewed change")
}

func TestAQueuedMessageLostDuringTheMigrationIsRefused(t *testing.T) {
	t.Parallel()
	o := rehearse(t, seededStore(t), losing("delete from outbox where kind = 'dispatch_message';"), "diff")
	requireRefused(t, o, "diff", "outbox", "deleted", "kind=dispatch_message", "FIX-1", "no reviewed change")
}

func TestAClaimMovedToAnotherStateThanTheReviewedOneIsRefused(t *testing.T) {
	t.Parallel()
	o := rehearse(t, seededStore(t), losing("update claims set state = 'failed' where token = 'legion-fix-fix-1-implementer';"), "diff")
	requireRefused(t, o, "diff", "claims", "changed", "state=idle->failed", "FIX-1", "no reviewed change")
}

func TestAnOperatorsStopOfAnIssueInTheWorkflowIsRefused(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, `update claims set state = 'suspended', suspended_by = 'operator', locator = null where token = 'legion-fix-fix-1-implementer'`)
	o := rehearse(t, seeded, options{}, "stops")
	requireRefused(t, o, "stops", "claim.suspended.operator", "1 in the workflow", "FIX-1")
	if !strings.Contains(o.stdout, "claim.suspended.operator: 1 in the workflow (FIX-1), 1 out of it (FIX-3)") {
		t.Error("the output does not tell the issues in the workflow from those out of it")
	}
}

func TestAnOutboxRowTheBuildCannotDecodeIsRefused(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('unheard_of', 'FIX-1', jsonb_build_object('body', '`+planted+`'), 0, now(), '')`)
	o := rehearse(t, seeded, options{}, "read")
	requireRefused(t, o, "read", "a queued row of the kind (unlisted word 1): a kind that the build does not know", "FIX-1")
	if strings.Contains(o.everything(), "unheard_of") {
		t.Error("the check printed a kind that neither the migrations nor the review list name")
	}
	requireNothingPlanted(t, o)
}

func TestAColumnDroppedWithValuesIsRefused(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, `update pull_requests set review_seen_at = '2026-12-20 00:00:00+00' where number = 101`)
	o := rehearse(t, seeded, losing("alter table pull_requests drop column review_seen_at;"), "diff")
	requireRefused(t, o, "diff", "pull_requests", "column dropped", "review_seen_at", "FIX-1", "no reviewed change")
}

func TestAHoldThatTheStoreMeetsIsRefusedWithTheEvidenceItNeeds(t *testing.T) {
	t.Parallel()
	o := rehearse(t, seededStore(t), options{manifest: func(manifest map[string]any) {
		for _, entry := range manifest["changes"].([]any) {
			if entry := entry.(map[string]any); entry["id"] == "claims.retired" {
				entry["verdict"], entry["reason"], entry["evidence"] = "hold", "It retires an agent.", "proof that the agent ended."
				delete(entry, "basis")
				delete(entry, "cites")
			}
		}
	}}, "diff")
	requireRefused(t, o, "diff", "claims", "hold (claims.retired): It retires an agent. Needed before the move: proof that the agent ended.")
}

func TestAMigrationThatStopsIsNamedAndTheOtherStepsStillRun(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, hold_reason, held_from)
		values ('FIX-6', 'FIX-6', 'FIX', '`+planted+`', 'held', 1, 'in_progress', 'f', 16, 'admitted', 'escalated', 'implementing')`)
	o := checkStore(t, seeded, options{})
	requireRefused(t, o, "migrate", "the migration obsolete_holds stops with", "obsolete hold has work but no current plan", "FIX-6")
	requireRefused(t, o, "stops", "hold.person: 1 in the workflow (FIX-6)")
	requireRefused(t, o, "stops", "obsolete_holds_precheck: 1 in the workflow (FIX-6), 0 out of it: obsolete hold has work but no current plan")
	for _, step := range []string{"diff", "boot", "boot again", "read"} {
		requireRefused(t, o, step, "not run, because the store was not migrated")
	}
	if !strings.HasPrefix(o.step("way back"), "step way back: ok") {
		t.Errorf("step line %q; want the way back to be checked all the same", o.step("way back"))
	}
	requireNothingPlanted(t, o)
}

func TestAStoreThatADaemonOnKubernetesRefusesIsRefused(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, `update claims set locator = '{"runtime":"sandbox","claim":"legion-fix-fix-1-implementer","incarnation":"i-1","sandbox":{"namespace":"n","name":"s"}}'
		where token = 'legion-fix-fix-1-implementer'`)
	o := rehearse(t, seeded, options{}, "migrate")
	requireRefused(t, o, "migrate", "a daemon on Kubernetes does not start on this store", "FIX")
}

func migratedStore(t *testing.T) string {
	t.Helper()
	name := seededStore(t)
	migrateAsTheDaemon(t, name)
	return name
}

func migrateAsTheDaemon(t *testing.T, name string) {
	t.Helper()
	ctx := pg.Track(t.Context(), pg.ClassBoot)
	st, err := store.Open(ctx, strings.Replace(storesServer(t).address(name), "//postgres@", "//"+storeOwner+"@", 1))
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Migrate(ctx)
	st.Close()
	if err != nil {
		t.Fatal(err)
	}
}

func TestTheCheckMigratesAStoreAsTheDaemonDoes(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, quietTreeTold+quietTreeNotice)
	daemons := copyOf(t, seeded)
	migrateAsTheDaemon(t, daemons)
	read := func(database string) (state string) {
		rows, versions := rowCounts(t, database)
		if err := storesServer(t).on(database, func(ctx context.Context, conn *pgx.Conn) error {
			return conn.QueryRow(ctx, `select concat_ws(' | ', (select string_agg(concat_ws(' ', kind, issue, payload->>'kind'), ', ' order by kind, issue, payload->>'kind') from outbox),
				'told ' || (select tree_stalled_told_at is not null from issues where key = 'FIX-1'))`).Scan(&state)
		}); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(rows, versions, state)
	}
	var checks string
	rehearse(t, seeded, options{after: func(c *check) { checks = read(c.copies.database(migrated)) }}, "migrate")
	want := read(daemons)
	if checks != want {
		t.Errorf("the check's migration leaves\n%s\nand the daemon's own leaves\n%s", checks, want)
	}
	for _, kept := range []string{"controller_notice FIX-1 tree-stalled", "| told true"} {
		if !strings.Contains(want, kept) {
			t.Errorf("the daemon's own migration leaves\n%s\nwithout %q", want, kept)
		}
	}
}

func TestAnImportThatTheNewDaemonHasFinishedIsNotCalledOK(t *testing.T) {
	t.Parallel()
	name := migratedStore(t)
	alter(t, name, "update task_workflow_imports set imported_at = now() where issue = 'FIX-1'")
	o := checkStore(t, name, options{})
	requireUnknown(t, o)
	if !strings.HasSuffix(o.last(), "a part of the store was not judged") {
		t.Errorf("last line %q; want it to say that a part was not judged", o.last())
	}
	const says = "finding: the new daemon has already run on this store and has taken over the tasks of 1 issue(s), which the check does not judge: FIX-1\n"
	if !strings.Contains(o.stdout, says) {
		t.Errorf("no line says %q", says)
	}
}

func TestAStartThatAStopRefusedIsNamedHoweverItNamesItsAgent(t *testing.T) {
	t.Parallel()
	for spelled, named := range spelledStarts {
		t.Run(spelled, func(t *testing.T) {
			t.Parallel()
			seeded := seededStore(t)
			alter(t, seeded, `update claims set retired_at_write_mark = 9 where token = 'legion-fix-fix-1-planner';
				insert into outbox (kind, issue, payload, attempts, next_at, last_error, write_mark) values ('supervise', 'FIX-1', '{"op":"start","tree":"FIX-1","role":"planner","generation":1}', 0, now(), '', 5);
				update outbox set payload = payload || `+named+` where payload->>'role' = 'planner'`)
			requireRefused(t, rehearse(t, seeded, options{}, "stops"), "stops", "claim.retired.start_outlived: 1 in the workflow (FIX-1)")
		})
	}
}

func TestAStoreThatHasTheMigrationsSkipsTheirStopClasses(t *testing.T) {
	t.Parallel()
	o := checkStore(t, migratedStore(t), options{})
	requireOK(t, o)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d versions in the store, 0 migrations will be applied", len(all)); !strings.Contains(o.step("versions"), want) {
		t.Errorf("step line %q; want no migration to apply", o.step("versions"))
	}
	for class, migration := range map[string]string{
		"claim.suspended.operator":  "suspension_removed",
		"claim.retired.stop_marked": "stop_rule_marks_removed",
		"hold.person":               "obsolete_holds",
		"obsolete_holds_precheck":   "obsolete_holds",
	} {
		if want := class + ": skipped, the store already has the migration " + migration; !strings.Contains(o.stdout, want) {
			t.Errorf("the output does not say %q", want)
		}
	}
}

func requireNothingPlanted(t *testing.T, o outcome) {
	t.Helper()
	for _, secret := range []string{"PLANTED", plantedKey} {
		if strings.Contains(o.everything(), secret) {
			t.Errorf("the check printed the stored text %s", secret)
		}
	}
}

func TestAStoredSecretReachesNoOutput(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, `update outbox set payload = payload || jsonb_build_object('body', '`+planted+`', 'kind', '`+planted+`', '`+planted+`', 1);
update claims set session = '`+planted+`', locator = jsonb_build_object('pane', '`+planted+`'), failure = '`+planted+`';
update issues set title = '`+planted+`', repo = '`+planted+`', hold_reason = '`+planted+`' where key = 'FIX-5';
update plan_tasks set block_text = '`+planted+`';
insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
  ('notice', '`+planted+`', jsonb_build_object('kind', '`+planted+`'), 0, now(), '`+planted+`'),
  ('`+planted+`', 'FIX-1', jsonb_build_object('kind', 'x'), 0, now(), ''),
  ('controller_notice', 'FIX-1', jsonb_build_object('kind', 'provider-errors', 'reason', '`+planted+`'), 0, now(), '');`)
	o := checkStore(t, seeded, losing("delete from outbox where kind in ('dispatch_message', 'role_message', 'notice');"))
	if o.code != 3 {
		t.Errorf("exit %d, want 3: the control loses rows whose payload holds the secret", o.code)
	}
	requireNothingPlanted(t, o)
}

func TestAStoredKeyOfPlainLettersReachesNoOutput(t *testing.T) {
	t.Parallel()
	o := checkStore(t, seededStore(t), losing("update outbox set payload = payload || jsonb_build_object('"+plantedKey+"', 1) where kind = 'claim_release';"))
	requireRefused(t, o, "diff", "outbox", "changed", "kind=claim_release", "payload.(no field name)", "FIX-1", "no reviewed change")
	requireRefused(t, o, "read", "claim_release", "a field that the build does not know: (no field name)", "FIX-1")
	requireNothingPlanted(t, o)
}

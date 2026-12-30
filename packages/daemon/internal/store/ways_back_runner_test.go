package store

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/waysback"
)

// runnerRevision stands for the commit of the target release in a manifest the tests write.
const runnerRevision = "0123456789abcdef0123456789abcdef01234567"

// runnerKinds are the outbox kinds of the target releases the tests write.
var runnerKinds = []string{"controller_notice", "notice", "state_boot", "state_change", "step_record", "supervise"}

// plantedVersion is above every migration of the release: the tests plant their own migrations there.
const plantedVersion = 29990101000000

func runnerVersions(t *testing.T, keep func(int) bool) []int {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var versions []int
	for _, migration := range all {
		if keep(migration.Version) {
			versions = append(versions, migration.Version)
		}
	}
	return versions
}

func runnerManifest(versions []int, applies ...string) waysback.Manifest {
	m := waysback.Manifest{Format: waysback.ManifestFormat, Revision: runnerRevision, Migrations: versions, OutboxKinds: runnerKinds}
	for _, feature := range waysback.Features {
		m.Procedures = append(m.Procedures, waysback.ProcedureAnswer{File: feature.File, Feature: feature.Commit, Applies: slices.Contains(applies, feature.File)})
	}
	return m
}

func everyVersion(int) bool { return true }

func runTheRunner(t *testing.T, st *Store, o waysback.Options) (waysback.Result, string) {
	t.Helper()
	var out bytes.Buffer
	o.DSN = st.Pool().Config().ConnString()
	o.Out = &out
	if o.SQLFiles == nil {
		o.SQLFiles = SQLFiles()
	}
	result := waysback.Run(t.Context(), o)
	t.Logf("the runner (plan %t) exited %d and printed:\n%s", o.Plan, result.Code, out.String())
	return result, out.String()
}

func selectedNames(result waysback.Result) []string {
	names := make([]string, len(result.Selected))
	for i, s := range result.Selected {
		names[i] = strings.TrimSuffix(s.Name, ".up.sql")
	}
	return names
}

func plantedMigration(version int, slug string, header ...string) migrations.Migration {
	lines := []string{fmt.Sprintf("-- %d_%s.up.sql — a migration the runner's tests plant.", version, slug), "--"}
	for _, line := range header {
		lines = append(lines, strings.TrimRight("-- "+line, " "))
	}
	return migrations.Migration{Version: version, Name: fmt.Sprintf("%d_%s.up.sql", version, slug), SQL: strings.Join(lines, "\n") + "\n"}
}

// plantWithTable is a migration that makes table, holding rows, and whose way back first runs before.
func plantWithTable(version int, slug, table string, rows int, before ...string) migrations.Migration {
	header := append([]string{"begin;"}, before...)
	header = append(header, "drop table "+table+";", fmt.Sprintf("delete from schema_version where version = %d;", version), "commit;")
	m := plantedMigration(version, slug, header...)
	m.SQL += fmt.Sprintf("create table %s (id int primary key);\ninsert into %s select generate_series(1, %d);\n", table, table, rows)
	return m
}

func plantMigrations(t *testing.T, st *Store, planted ...migrations.Migration) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	set := append(slices.Clone(all), planted...)
	if applied, err := st.pool.pg.Migrate(t.Context(), set); err != nil || applied != len(planted) {
		t.Fatalf("apply the planted migrations: applied %d of %d, %v", applied, len(planted), err)
	}
	return set
}

func TestTheRunnerTakesAStoreBackToTheTargetsMigrations(t *testing.T) {
	t.Parallel()
	const target = 20261228153533
	ctx := t.Context()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate to head: %v", err)
	}
	head := databaseState(t, st)

	want := emptyStore(t)
	migrateThrough(t, want, target)
	applyNoWayBackAbove(t, want, target)
	applyVersion(t, want, quietTreeNoticeRecoveryVersion)

	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, func(v int) bool { return v <= target }))})
	if result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d, want 0:\n%s", result.Code, out)
	}
	// Store.Migrate records 20261229215009 together with 20261228153529, so it comes off last.
	if got, want := selectedNames(result), []string{
		"20261230032324_taskway_runs_and_turn_ends", "20261229143831_kept_forgotten", "20261229130633_dispatch_recovery_generations",
		"20261229083200_selected_claim_states", "20261229081038_admission_blockers", "20261228174929_open_check_claims_over",
		"20261229215009_recover_quiet_tree_notices",
	}; !slices.Equal(got, want) {
		t.Fatalf("the runner took back %q, want %q: newest first by what the store recorded", got, want)
	}
	if got, want := result.Kept, []int{20261229081038, quietTreeNoticeRecoveryVersion}; !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		t.Errorf("the runner reports %v as staying recorded, want %v", got, want)
	}
	if extra, missing := shapeDiff(databaseState(t, st), databaseState(t, want)); len(extra)+len(missing) > 0 {
		t.Fatalf("after the run the store is not the target's with what stays recorded: extra %q; missing %q", extra, missing)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if extra, missing := shapeDiff(databaseState(t, st), head); len(extra)+len(missing) > 0 {
		t.Fatalf("the roll forward does not bring the store back to head: extra %q; missing %q", extra, missing)
	}
}

func TestTheRunnerRefusesTheWaysBackToLegionV30470AndChangesNothing(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile("testdata/ways-back/legion-v30.47.0.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := waysback.ReadManifest(bytes.NewReader(text))
	if err != nil {
		t.Fatalf("read legion-v30.47.0's manifest: %v", err)
	}
	st := migratedStore(t)
	before := databaseState(t, st)
	held := runnerVersions(t, func(v int) bool { return !slices.Contains(manifest.Migrations, v) })
	for _, plan := range []bool{true, false} {
		result, out := runTheRunner(t, st, waysback.Options{Manifest: manifest, Plan: plan})
		if result.Code != waysback.ExitRefused {
			t.Fatalf("plan %t: the runner exited %d, want 3", plan, result.Code)
		}
		var got []int
		for _, s := range result.Selected {
			got = append(got, s.Version)
		}
		if !slices.Equal(slices.Sorted(slices.Values(got)), held) {
			t.Fatalf("plan %t: the runner selected %d versions, want the %d head holds and legion-v30.47.0 lacks", plan, len(got), len(held))
		}
		for _, late := range []int{20261212082621, 20261221094715, 20261221102339, 20261221115720} {
			if !slices.Contains(got, late) {
				t.Errorf("plan %t: the runner did not select %d, which landed below legion-v30.47.0's newest migration and is not in it", plan, late)
			}
		}
		if !strings.Contains(out, "20261221215139_step_pull_request") || !strings.Contains(out, "<PROJECT>") {
			t.Errorf("plan %t: the runner did not refuse 20261221215139_step_pull_request for its <PROJECT>", plan)
		}
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
	}
}

func TestTheRunnerRefusesAMigrationThatAsksForARestoreBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	restore := plantedMigration(plantedVersion+1, "restore_only", "It carries no way back: a rollback past it needs the database restored from a backup taken before it applied.")
	restore.SQL += "create table runner_restore (id int);\n"
	newer := plantWithTable(plantedVersion+2, "newer_table", "runner_newer", 3)
	set := plantMigrations(t, st, restore, newer)
	before := databaseState(t, st)
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
	if result.Code != waysback.ExitRefused || !strings.Contains(out, restore.Name[:len(restore.Name)-len(".up.sql")]) || !strings.Contains(out, "restored from a backup") {
		t.Fatalf("the runner exited %d, want 3 and a refusal that names %s and quotes its restore", result.Code, restore.Name)
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("the runner changed the store before it refused: extra %q; missing %q", extra, missing)
	}
}

func TestTheRunnerUndoesTheWholeGroupWhenAWayBackRefuses(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	oldest := plantWithTable(plantedVersion+1, "oldest", "runner_oldest", 1, "do $$ begin raise exception 'P1 ran'; end $$;")
	refusing := plantWithTable(plantedVersion+2, "refusing", "runner_refusing", 1,
		"do $$ begin raise exception using errcode = 'LGW99', message = 'P2 refuses: a row of runner_refusing is still there'; end $$;")
	newest := plantWithTable(plantedVersion+3, "newest", "runner_newest", 4)
	set := plantMigrations(t, st, oldest, refusing, newest)
	before := databaseState(t, st)
	result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(runnerVersions(t, everyVersion)), Migrations: set})
	if result.Code != waysback.ExitRefused {
		t.Fatalf("the runner exited %d, want 3", result.Code)
	}
	if !strings.Contains(out, strings.TrimSuffix(refusing.Name, ".up.sql")) || !strings.Contains(out, "LGW99") || !strings.Contains(out, "P2 refuses") {
		t.Errorf("the output does not name %s, its SQLSTATE LGW99 and its message", refusing.Name)
	}
	if strings.Contains(out, "P1 ran") {
		t.Errorf("the way back of %s, older than the one that refused, ran", oldest.Name)
	}
	if got := rowsAsText(t, st, `select count(*)::text from runner_newest`); !slices.Equal(got, []string{"4"}) {
		t.Errorf("runner_newest holds %v rows after the refusal, want its 4", got)
	}
	if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
		t.Fatalf("a refusal kept a change of the group: extra %q; missing %q", extra, missing)
	}
}

func TestTheRunnerRefusesWhileADaemonHoldsAProjectOfTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	manifest := runnerManifest(runnerVersions(t, func(v int) bool { return v != 20261230032324 }))
	hold, err := st.TakeProject(ctx, "OTHER", ProjectLockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	result, out := runTheRunner(t, st, waysback.Options{Manifest: manifest})
	if result.Code != waysback.ExitRefused || !strings.Contains(out, "OTHER") {
		t.Fatalf("the runner exited %d while project OTHER's daemon runs, want 3 and a refusal naming OTHER", result.Code)
	}
	plan, out := runTheRunner(t, st, waysback.Options{Manifest: manifest, Plan: true})
	if plan.Code != waysback.ExitDone || len(plan.Daemons) != 1 || !strings.Contains(plan.Daemons[0], "OTHER") || !strings.Contains(out, "OTHER") {
		t.Fatalf("plan mode exited %d and found daemons %q, want 0 and the daemon of OTHER as a finding", plan.Code, plan.Daemons)
	}
	if !slices.Contains(rowsAsText(t, st, `select version::text from schema_version`), "20261230032324") {
		t.Fatal("a refused run took 20261230032324 back")
	}
	if err := hold.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if result, _ := runTheRunner(t, st, waysback.Options{Manifest: manifest}); result.Code != waysback.ExitDone {
		t.Fatalf("the runner exited %d once OTHER's daemon stopped, want 0", result.Code)
	}

	recordtest.Seed(t, st.Pool(), record.Issue{Key: "LEGION-1", Project: "LEGION", Tree: "LEGION-1", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Title: "rolls back", Generation: 1, Status: "todo"}, phase.Admitted)
	config := st.Pool().Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = "psql"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `select pg_advisory_lock(hashtextextended('legion.daemon:LEGION', 0))`); err != nil {
		t.Fatal(err)
	}
	all := runnerManifest(runnerVersions(t, func(v int) bool { return v != 20261229083200 }))
	if result, out := runTheRunner(t, st, waysback.Options{Manifest: all}); result.Code != waysback.ExitRefused || !strings.Contains(out, "LEGION") || !strings.Contains(out, "psql") {
		t.Fatalf("the runner exited %d while a psql session holds project LEGION, want 3 and a refusal naming LEGION and psql", result.Code)
	}
}

const readmittedApprovalStepKeyVersion = 20261230125723

// readmittedApprovalStepKey is the migration of cybermonklabs/legion#16711, embedded where it has
// landed, else its copy at a17a348704d6f2ec4635604494f4dd4a1d4fc998.
func readmittedApprovalStepKey(t *testing.T) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(all, func(m migrations.Migration) bool { return m.Version == readmittedApprovalStepKeyVersion }) {
		return all
	}
	const name = "20261230125723_readmitted_approval_step_key.up.sql"
	text, err := os.ReadFile("testdata/ways-back/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return append(all, migrations.Migration{Version: readmittedApprovalStepKeyVersion, Name: name, SQL: string(text)})
}

func TestTheRunnerRefusesTheKeptForgottenWayBackAfterTheStepKeyWayBackAndChangesNothing(t *testing.T) {
	t.Parallel()
	for _, owed := range []bool{true, false} {
		t.Run("owed both "+strconv.FormatBool(owed), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := migratedStore(t)
			set := readmittedApprovalStepKey(t)
			if _, err := st.pool.pg.Migrate(ctx, set); err != nil {
				t.Fatal(err)
			}
			recordtest.Seed(t, st.Pool(), record.Issue{Key: "LEGION-1", Project: "LEGION", Tree: "LEGION-1", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
				DefaultBranch: "main", Title: "a root", Generation: 1, Status: "in_progress"}, phase.Admitted)
			if owed {
				execAll(t, st, `insert into processed_events (source, event_id) values
					('kept-approval-owed', 'LEGION-1 criteria 1'), ('kept-approval-owed', 'LEGION-1 spec 1')`)
			}
			var boots int
			if err := st.Pool().QueryRow(ctx, `select count(*) from daemon_boot`).Scan(&boots); err != nil {
				t.Fatal(err)
			}
			before := databaseState(t, st)
			result, out := runTheRunner(t, st, waysback.Options{
				Manifest:   runnerManifest(runnerVersions(t, func(v int) bool { return v < 20261229143831 })),
				Migrations: set,
			})
			if !owed {
				if result.Code != waysback.ExitDone {
					t.Fatalf("with no approval owed twice the runner exited %d, want 0", result.Code)
				}
				if got := rowsAsText(t, st, `select pg_get_constraintdef(oid) from pg_constraint where conname = 'readmitted_approvals_pkey'`); !slices.Equal(got, []string{"PRIMARY KEY (issue)"}) {
					t.Errorf("readmitted_approvals_pkey is %q after the run, want the release before's PRIMARY KEY (issue)", got)
				}
				if got := rowsAsText(t, st, `select version::text from schema_version where version >= 20261229143831 order by 1`); !slices.Equal(got, []string{"20261229215009"}) {
					t.Errorf("after the run schema_version holds %q above the target, want 20261229215009 alone, whose way back keeps its row", got)
				}
				return
			}
			if result.Code != waysback.ExitRefused {
				t.Fatalf("the runner exited %d, want 3", result.Code)
			}
			if got, want := selectedNames(result), []string{
				"20261230125723_readmitted_approval_step_key", "20261230032324_taskway_runs_and_turn_ends",
				"20261229143831_kept_forgotten", "20261229215009_recover_quiet_tree_notices",
			}; !slices.Equal(got, want) {
				t.Errorf("the runner selected %q, want %q", got, want)
			}
			for _, says := range []string{"20261229143831_kept_forgotten", "owed the approval of both steps", "P0001"} {
				if !strings.Contains(out, says) {
					t.Errorf("the refusal does not say %q", says)
				}
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("the refusal kept a change of the group: extra %q; missing %q", extra, missing)
			}
			if got := rowsAsText(t, st, `select application_name from pg_stat_activity where datname = current_database() and application_name like 'legion % boot %'`); len(got) != 0 {
				t.Errorf("after the refusal sessions hold a project's name: %q", got)
			}
			var after int
			if err := st.Pool().QueryRow(ctx, `select count(*) from daemon_boot`).Scan(&after); err != nil || after != boots {
				t.Errorf("daemon_boot holds %d rows after the run (%v), want the %d before it", after, err, boots)
			}
			again, err := Open(ctx, st.Pool().Config().ConnString())
			if err != nil {
				t.Fatalf("open the store again after the refusal: %v", err)
			}
			defer again.Close()
			if version, err := again.SchemaVersion(ctx); err != nil || version != readmittedApprovalStepKeyVersion {
				t.Fatalf("the newer release reads schema version %d (%v) after the refusal, want %d", version, err, readmittedApprovalStepKeyVersion)
			}
		})
	}
}

func queueOutbox(t *testing.T, st *Store, kind, issue, payload string) int64 {
	t.Helper()
	var id int64
	if err := st.Pool().QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, now() + interval '1 hour', '') returning id`, kind, issue, payload).Scan(&id); err != nil {
		t.Fatalf("queue a %s row of %s: %v", kind, issue, err)
	}
	return id
}

func queued(t *testing.T, st *Store, id int64) bool {
	t.Helper()
	return slices.Equal(rowsAsText(t, st, `select 'queued' from outbox where id = `+strconv.FormatInt(id, 10)), []string{"queued"})
}

const generationOnly = `{"project":"%s","run":"74454551-20e9-4529-8d0b-2c63459e3788","changes":[{"field":"generation","old":1,"new":2}]}`

func TestTheRunnerRunsEachProcedureWhoseFeatureTheTargetLacks(t *testing.T) {
	t.Parallel()
	head := func(t *testing.T) []int { return runnerVersions(t, everyVersion) }
	belowTaskway := func(t *testing.T) []int { return runnerVersions(t, func(v int) bool { return v != 20261230032324 }) }

	t.Run("for every project where a way back runs", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		legion := queueOutbox(t, st, "state_change", "LEGION", fmt.Sprintf(generationOnly, "LEGION"))
		acme := queueOutbox(t, st, "state_change", "ACME", fmt.Sprintf(generationOnly, "ACME"))
		result, out := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(belowTaskway(t), "generation_way_back.sql")})
		if result.Code != waysback.ExitDone {
			t.Fatalf("the runner exited %d, want 0", result.Code)
		}
		if queued(t, st, legion) || queued(t, st, acme) {
			t.Errorf("a generation-only state change is still queued: LEGION %t, ACME %t", queued(t, st, legion), queued(t, st, acme))
		}
		i := slices.IndexFunc(result.Procedures, func(p waysback.ProcedureRun) bool { return p.File == "generation_way_back.sql" })
		if i < 0 || !slices.Contains(result.Procedures[i].Projects, "LEGION") || !slices.Contains(result.Procedures[i].Projects, "ACME") {
			t.Fatalf("the runner reports the procedures %+v, want generation_way_back.sql for LEGION and ACME", result.Procedures)
		}
		if !strings.Contains(out, "2f32bb827b3b2fb5e24eedeca618163c37b103e3") {
			t.Errorf("the output does not name generation_way_back.sql's feature commit")
		}
	})

	t.Run("for the named project where no way back runs", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		legion := queueOutbox(t, st, "state_change", "LEGION", fmt.Sprintf(generationOnly, "LEGION"))
		acme := queueOutbox(t, st, "state_change", "ACME", fmt.Sprintf(generationOnly, "ACME"))
		manifest := runnerManifest(head(t), "generation_way_back.sql")
		if result, out := runTheRunner(t, st, waysback.Options{Manifest: manifest}); result.Code != waysback.ExitRefused || !strings.Contains(out, "--project") {
			t.Fatalf("with no way back to run and no --project the runner exited %d, want 3 and a refusal that asks for --project", result.Code)
		}
		if !queued(t, st, legion) || !queued(t, st, acme) {
			t.Fatal("a refused run deleted a queued state change")
		}
		if result, _ := runTheRunner(t, st, waysback.Options{Manifest: manifest, Projects: []string{"LEGION"}}); result.Code != waysback.ExitDone {
			t.Fatalf("with --project LEGION the runner exited %d, want 0", result.Code)
		}
		if queued(t, st, legion) || !queued(t, st, acme) {
			t.Errorf("after a run for LEGION alone: LEGION's row queued %t, want false; ACME's queued %t, want true", queued(t, st, legion), queued(t, st, acme))
		}
	})

	t.Run("only where the target lacks the feature", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		// A target before 14bf4b8d moved deployment_roles_way_back.sql into the store lacks the file
		// and holds the deployment roles it takes back.
		held := queueOutbox(t, st, "controller_notice", "LEGION-1", `{"kind":"pod-wait-held","issue":"LEGION-1"}`)
		if result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(head(t)), Projects: []string{"LEGION"}}); result.Code != waysback.ExitDone || len(result.Procedures) != 0 {
			t.Fatalf("for a target that holds the deployment roles the runner exited %d and ran %+v, want 0 and no procedure", result.Code, result.Procedures)
		}
		if !queued(t, st, held) {
			t.Fatal("a procedure whose feature the target holds deleted a pod-wait-held notice")
		}
		if result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(head(t), "deployment_roles_way_back.sql"), Projects: []string{"LEGION"}}); result.Code != waysback.ExitDone {
			t.Fatalf("for a target before the deployment roles the runner exited %d, want 0", result.Code)
		}
		if queued(t, st, held) {
			t.Fatal("for a target before the deployment roles the pod-wait-held notice is still queued")
		}
	})

	t.Run("check_look once", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		for _, fixture := range []struct {
			key   string
			phase phase.Phase
		}{{"LEGION-208", phase.Testing}, {"LEGION-209", phase.Done}, {"OTHER-208", phase.Testing}} {
			project, _, _ := strings.Cut(fixture.key, "-")
			recordtest.Seed(t, st.Pool(), record.Issue{Key: fixture.key, Project: project, Tree: fixture.key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
				DefaultBranch: "main", Title: "check", Generation: 1, Status: "in_progress"}, fixture.phase)
			c := tmuxClaim(claim.Token("claim-" + fixture.key))
			c.Issue, c.Tree, c.Project = fixture.key, fixture.key, project
			c.ServingCheckLook = supervise.CheckLook{Look: 2, OpenedAt: time.Date(2026, 10, 19, 6, 0, 0, 0, time.UTC)}
			if _, err := st.PutClaim(t.Context(), c); err != nil {
				t.Fatal(err)
			}
		}
		if result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(head(t), "check_look_way_back.sql"), Projects: []string{"LEGION"}}); result.Code != waysback.ExitDone {
			t.Fatalf("the runner exited %d, want 0", result.Code)
		}
		if got, want := rowsAsText(t, st, `select issue || ' ' || serving_check_look || ' ' || (serving_check_opened_at is null) from claims order by issue`),
			[]string{"LEGION-208 0 true", "LEGION-209 2 false", "OTHER-208 2 false"}; !slices.Equal(got, want) {
			t.Fatalf("after one run the claims read %q, want %q", got, want)
		}
	})

	t.Run("undone by a later refusal", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		legion := queueOutbox(t, st, "state_change", "LEGION", fmt.Sprintf(generationOnly, "LEGION"))
		set := plantMigrations(t, st, plantWithTable(plantedVersion+1, "refusing", "runner_refusing", 1,
			"do $$ begin raise exception using errcode = 'LGW99', message = 'refuses after the procedures'; end $$;"))
		result, _ := runTheRunner(t, st, waysback.Options{Manifest: runnerManifest(head(t), "generation_way_back.sql"), Migrations: set})
		if result.Code != waysback.ExitRefused {
			t.Fatalf("the runner exited %d, want 3", result.Code)
		}
		if !queued(t, st, legion) {
			t.Fatal("the generation procedure's delete stayed after a later way back refused")
		}
	})

	t.Run("refused where the rules do not cover a file", func(t *testing.T) {
		t.Parallel()
		st := migratedStore(t)
		before := databaseState(t, st)
		missing := runnerManifest(head(t))
		missing.Procedures = slices.DeleteFunc(slices.Clone(missing.Procedures), func(p waysback.ProcedureAnswer) bool { return p.File == "todo_wake_way_back.sql" })
		moved := runnerManifest(head(t))
		for i := range moved.Procedures {
			if moved.Procedures[i].File == "generation_way_back.sql" {
				moved.Procedures[i].Feature = strings.Repeat("1", 40)
			}
		}
		extra := SQLFiles()
		extra["new_field_way_back.sql"] = "update outbox set payload = payload - 'new' where project = '<PROJECT>';\n"
		other := SQLFiles()
		other["notes.sql"] = "select 1;\n"
		for _, tc := range []struct {
			name     string
			options  waysback.Options
			refusing string
		}{
			{"a manifest with no answer for a procedure", waysback.Options{Manifest: missing, Projects: []string{"LEGION"}}, "todo_wake_way_back.sql"},
			{"a manifest of another feature commit", waysback.Options{Manifest: moved, Projects: []string{"LEGION"}}, "generation_way_back.sql"},
			{"a procedure with no entry of the table", waysback.Options{Manifest: runnerManifest(head(t)), SQLFiles: extra, Projects: []string{"LEGION"}}, "new_field_way_back.sql"},
			{"another SQL file with no rule", waysback.Options{Manifest: runnerManifest(head(t)), SQLFiles: other, Projects: []string{"LEGION"}}, "notes.sql"},
		} {
			if result, out := runTheRunner(t, st, tc.options); result.Code != waysback.ExitRefused || !strings.Contains(out, tc.refusing) {
				t.Errorf("%s: the runner exited %d, want 3 and a refusal naming %s", tc.name, result.Code, tc.refusing)
			}
		}
		if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
			t.Fatalf("a refused run changed the store: extra %q; missing %q", extra, missing)
		}
	})
}

func TestTheRunnerDeletesQueuedRowsOfKindsTheTargetDoesNotKnow(t *testing.T) {
	t.Parallel()
	belowTaskway := func(t *testing.T) []int { return runnerVersions(t, func(v int) bool { return v != 20261230032324 }) }
	for _, refused := range []bool{false, true} {
		t.Run("refused "+strconv.FormatBool(refused), func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			known := queueOutbox(t, st, "notice", "LEGION-1", `{}`)
			newer := queueOutbox(t, st, "kind_of_a_newer_release", "LEGION-1", `{}`)
			newerOther := queueOutbox(t, st, "kind_of_a_newer_release", "ACME-4", `{}`)
			o := waysback.Options{Manifest: runnerManifest(belowTaskway(t))}
			want := waysback.ExitDone
			if refused {
				o.Migrations = plantMigrations(t, st, plantWithTable(plantedVersion+1, "refusing", "runner_refusing", 1,
					"do $$ begin raise exception using errcode = 'LGW99', message = 'refuses after the deletes'; end $$;"))
				want = waysback.ExitRefused
			}
			result, out := runTheRunner(t, st, o)
			if result.Code != want {
				t.Fatalf("the runner exited %d, want %d", result.Code, want)
			}
			if !queued(t, st, known) {
				t.Error("the runner deleted a queued row of a kind the target knows")
			}
			if gone := !queued(t, st, newer) && !queued(t, st, newerOther); gone == refused {
				t.Errorf("rows of a kind the target does not know gone: %t; want %t", gone, !refused)
			}
			if !refused && (result.Deleted["kind_of_a_newer_release"] != 2 || !strings.Contains(out, "kind_of_a_newer_release")) {
				t.Errorf("the runner reports deleting %v, want the 2 rows of kind_of_a_newer_release", result.Deleted)
			}
		})
	}
}

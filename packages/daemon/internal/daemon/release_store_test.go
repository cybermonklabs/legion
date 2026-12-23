package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// releaseBeforeTheStepRuns is the last release before the step runs (20261207052831_step_runs),
// the steps that run together (20261203062644_plan_step_together, 20261203095600_join_reports) and
// the task attestations (20261206214137_task_attestations): the newest legion-v* tag on main's
// first-parent line that this head descends from, and none of those four migrations reached main
// before it.
const releaseBeforeTheStepRuns = "legion-v28.14.0"

// storeOfRelease is a database of the calling test's own holding the schema the release tag leaves,
// and its URL, for a test of what this head does with the records that release wrote. The test
// writes those records with plain SQL in that release's columns, then Store.Migrate applies every
// migration this head embeds and the tag does not, as a deployment's upgrade from the tag does. A
// migration added after the tag is never in the seeded schema, so a column it adds to a seeded
// table takes the value its upgrade gives an old row, not the default of a new one. No cut of the
// embedded set is any release's schema: a version is the moment its migration was written, not the
// moment it merged, so a release can lack a migration below others it holds.
//
// testdata/<tag> keeps what the tag embeds: migrations.txt, the name of each of its up-migrations
// with the sha256 of the tag's text of it once every line that is only an SQL comment is left out
// (the file's header gives the command that writes it), and the tag's own text of each listed
// migration whose statements this head has changed since. The tag of a release that lacks a
// migration is the last legion-v* tag on main's first-parent line before the commit that added
// it: git describe --tags --first-parent --match 'legion-v*' --abbrev=0 <commit>^.
func storeOfRelease(t *testing.T, tag string) (*store.Store, string) {
	t.Helper()
	head, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	return storeOfReleaseOver(t, tag, head)
}

// storeOfReleaseOver is storeOfRelease with head as the migrations this head embeds, which the
// helper's own test crafts.
func storeOfReleaseOver(t *testing.T, tag string, head []migrations.Migration) (*store.Store, string) {
	t.Helper()
	release := releaseMigrations(t, tag, head)
	dsn := testdb.Database(t, "legion_release")
	st, err := testpg.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("open the store %s leaves: %v", tag, err)
	}
	t.Cleanup(st.Close)
	applyMigrationsByHand(t, st, release)
	return st, dsn
}

// releaseMigrations is each migration testdata/<tag>/migrations.txt names, in version order, at
// the tag's text: the text the directory keeps of it, or else head's, whose statements must be
// the ones the list's digest names. A head whose statements of a listed migration changed since
// the tag fails the test rather than building a schema the tag never left, and so does a listed
// migration head does not embed under the same name, renamed or renumbered since.
func releaseMigrations(t *testing.T, tag string, head []migrations.Migration) []migrations.Migration {
	t.Helper()
	dir := filepath.Join("testdata", tag)
	listed, err := os.ReadFile(filepath.Join(dir, "migrations.txt"))
	if err != nil {
		t.Fatalf("read %s's migration list: %v", tag, err)
	}
	var release []migrations.Migration
	for line := range strings.Lines(string(listed)) {
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		name, digest, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			t.Fatalf("%s's migration list holds %q, not a file name and its digest", tag, line)
		}
		at := slices.IndexFunc(head, func(migration migrations.Migration) bool { return migration.Name == name })
		if at < 0 {
			t.Fatalf("%s embeds %s, which this head does not embed under that name", tag, name)
		}
		migration := head[at]
		kept, err := os.ReadFile(filepath.Join(dir, name))
		switch {
		case err == nil:
			migration.SQL = string(kept)
		case !errors.Is(err, fs.ErrNotExist):
			t.Fatalf("read %s's text of %s: %v", tag, name, err)
		}
		if got := migrationStatementsDigest(migration.SQL); got != digest {
			t.Fatalf("the statements of %s differ from %s's (sha256 %s, the list names %s): keep the tag's text at %s (git show %s:packages/daemon/internal/store/migrations/%s)",
				name, tag, got, digest, filepath.Join(dir, name), tag, name)
		}
		release = append(release, migration)
	}
	if len(release) == 0 {
		t.Fatalf("%s's migration list names no migration", tag)
	}
	slices.SortFunc(release, func(x, y migrations.Migration) int { return cmp.Compare(x.Version, y.Version) })
	return release
}

// migrationStatementsDigest is the hex sha256 of text with each line that is only an SQL comment
// left out, each kept line ending in a newline, as grep -v -E '^[[:space:]]*--' writes it. A
// comment changes no schema, and every migration's header has been rewritten since the oldest
// releases a test seeds.
func migrationStatementsDigest(text string) string {
	sum := sha256.New()
	for line := range strings.Lines(text) {
		if strings.HasPrefix(strings.TrimLeft(line, " \t\r\v\f"), "--") {
			continue
		}
		sum.Write([]byte(line))
		if !strings.HasSuffix(line, "\n") {
			sum.Write([]byte{'\n'})
		}
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// An old release's store holds no migration added after the release, so the upgrade gives the
// record seeded on it what a deployment's upgrade gives an old row. The seeded issue stands as the
// release before the task attestations left it at its owner's acceptance: the default plan's one
// task running at step 5, acceptance:owner, with the row of run_retros that release's start of the
// run wrote. A migration the test plants after every embedded one, as a later commit would add it,
// adds a column to run_retros that gives an existing row false and a new row true, as
// 20261206214137_task_attestations does to task_attestations. Neither column is in the seeded
// schema, and after the upgrade the seeded run reads false in both. The control is a run written
// after the upgrade, which reads true in both: a seed that landed on either column would read true.
func TestAnOldReleasesRunTakesTheUpgradesValueOfEachColumnAddedSince(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	head, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	version := head[len(head)-1].Version + 1
	planted := migrations.Migration{Version: version, Name: fmt.Sprintf("%d_planted_run_column.up.sql", version), SQL: `
alter table run_retros add column planted boolean not null default false;
alter table run_retros alter column planted set default true;`}
	st, _ := storeOfReleaseOver(t, releaseBeforeTheStepRuns, append(slices.Clone(head), planted))
	pool := st.Pool()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write %s: %v", what, err)
		}
	}
	const key = "LEGION-208"
	exec("the issue in the release's columns", `insert into issues (key, tree, project, title, phase, generation, status, rank,
		last_dispatch_seq, repo, default_branch, github_repo)
		values ($1, $1, 'LEGION', 'root', 'accepting', 1, 'needs_review', 'U', 1, 'acme/widgets', 'main', 'acme/widgets')`, key)
	exec("the default plan in the release's columns", `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 0, 'default', '', '', now() - interval '1 day')`, key)
	exec("its task in the release's columns", `insert into plan_tasks (issue, generation, task, plan_version, block_text,
		steps_by_default, state, running_kind, position, pass, branch)
		values ($1, 1, 'default', 0, 'The project''s default steps.', true, 'running', 'step', 5, 0, $2)`, key, "legion/"+key)
	exec("its branch in the release's columns", `insert into plan_branches (issue, generation, branch, one_task) values ($1, 1, $2, true)`,
		key, "legion/"+key)
	exec("its steps in the release's columns", `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
		($1, 1, 'default', 1, 'planner', 'planning', '', 'planner'),
		($1, 1, 'default', 2, 'implementer', 'implementation', '', 'implementer'),
		($1, 1, 'default', 3, 'tester', 'testing', '', 'tester'),
		($1, 1, 'default', 4, 'reviewer', 'review', '', 'reviewer'),
		($1, 1, 'default', 5, 'acceptance', 'review', 'owner', '')`, key)
	exec("the run's retro row in the release's columns", `insert into run_retros (issue, generation, tree, started_at)
		values ($1, 1, $1, now() - interval '1 day')`, key)
	var seeded []string
	rows, err := pool.Query(ctx, `select column_name from information_schema.columns
		where table_name = 'run_retros' and column_name in ('task_attestations', 'planted') order by 1`)
	if err != nil {
		t.Fatalf("read the columns of the seeded run_retros: %v", err)
	}
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatalf("read a column of the seeded run_retros: %v", err)
		}
		seeded = append(seeded, column)
	}
	if rows.Close(); rows.Err() != nil || len(seeded) != 0 {
		t.Fatalf("the seeded run_retros holds the columns %v (%v), want neither task_attestations nor planted", seeded, rows.Err())
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("upgrade the store %s left: %v", releaseBeforeTheStepRuns, err)
	}
	applyMigrationsByHand(t, st, []migrations.Migration{planted})
	exec("a run after the upgrade", `insert into run_retros (issue, generation, tree, started_at) values ($1, 2, $1, now())`, key)
	for generation, want := range map[int]bool{1: false, 2: true} {
		var attestations, plantedValue bool
		if err := pool.QueryRow(ctx, `select task_attestations, planted from run_retros where issue = $1 and generation = $2`,
			key, generation).Scan(&attestations, &plantedValue); err != nil {
			t.Fatalf("read run %d of %s: %v", generation, key, err)
		}
		if attestations != want || plantedValue != want {
			t.Fatalf("run %d of %s reads task_attestations %t and planted %t after the upgrade, want %t in both",
				generation, key, attestations, plantedValue, want)
		}
	}
}

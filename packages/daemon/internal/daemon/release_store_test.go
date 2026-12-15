package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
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
	st, err := store.Open(context.Background(), dsn)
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

//go:build cgo

package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const replayWaysBack = ".rollback-ways-back.json"

// writeReplayWaysBack writes, beside the candidate migrations, the way back of each one the previous
// release lacks, newest first: the ways back an operator runs before the previous release's own. It
// marks each way back that keeps its migration's schema_version row. The template's applier reads the
// whole candidate set through migrations.Load; this reads only its new files. pending names each new
// migration that the check found in git; a directory whose new migrations are not those stops the
// replay, so that no candidate way back is left out without a word.
func writeReplayWaysBack(candidateDir, previousDir string, pending []string) error {
	previous, err := migrationFileNames(previousDir)
	if err != nil {
		return err
	}
	candidate, err := migrationFileNames(candidateDir)
	if err != nil {
		return err
	}
	var names []string
	var added []migrations.Migration
	for _, name := range candidate {
		path := filepath.Join(candidateDir, name)
		if slices.Contains(previous, name) {
			continue
		}
		digits, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return fmt.Errorf("read the version of the candidate migration %s: %w", name, err)
		}
		sql, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		names = append(names, name)
		added = append(added, migrations.Migration{Version: version, Name: name, SQL: string(sql)})
	}
	if found := slices.Sorted(slices.Values(pending)); slices.ContainsFunc(found, func(name string) bool { return !slices.Contains(names, name) }) {
		return fmt.Errorf("the candidate's migrations directory and the check disagree on the new migrations: the directory holds %q that the previous release lacks, and the check found %q", names, found)
	}
	slices.SortFunc(added, func(a, b migrations.Migration) int { return cmp.Compare(b.Version, a.Version) })
	type wayBack struct {
		Version     int    `json:"version"`
		Name        string `json:"name"`
		Block       string `json:"block"`
		KeepsItsRow bool   `json:"keepsItsRow"`
	}
	newer := []wayBack{}
	for _, migration := range added {
		block, err := migrations.WayBackOf(migration)
		if errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read the candidate's way back of %s: %w", migration.Name, err)
		}
		newer = append(newer, wayBack{migration.Version, migration.Name, block, keepsItsRow(migration.Version, block)})
	}
	data, err := json.Marshal(newer)
	if err != nil {
		return err
	}
	// The candidate's tree can hold a file or link of this name, as it can of the index list's; a write
	// through a link to the index list would leave that list with no check.
	file, err := os.OpenFile(filepath.Join(candidateDir, replayWaysBack), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create the candidate's ways back for rollback replay: %w", err)
	}
	_, err = file.Write(data)
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("write the candidate's ways back for rollback replay: %w", err)
	}
	return nil
}

// migrationFileNames returns the name of each migration file in dir, sorted. It reads the directory
// itself, so a path that holds a pattern character, such as a TMPDIR with [b] in it, is read as it is.
func migrationFileNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".up.sql") {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// keepsItsRow reports whether the way back of version leaves its migration's schema_version row. A way
// back normally deletes that row, so a later chain on the same database asks and skips it.
func keepsItsRow(version int, block string) bool {
	deletes := regexp.MustCompile(`(?i)delete\s+from\s+(public\.)?schema_version\s+where\s+version\s*=\s*` + strconv.Itoa(version) + `\b`)
	return !deletes.MatchString(block)
}

// injectReplayWaysBack starts the previous release's chain of ways back with the candidate's own, as
// an operator rolls back a database the candidate migrated.
func injectReplayWaysBack(source string) (string, error) {
	const run = "func Run(t testing.TB, below, through int, projects []string, exec func(string) error) {\n\tt.Helper()\n"
	if strings.Count(source, run) != 1 {
		return "", errors.New("the previous daemon's way-back chain has no recognized testrollback.Run")
	}
	return strings.Replace(source, run, run+"\trollbackReplayWaysBack(t, projects, exec)\n", 1), nil
}

const replayWaysBackHook = "rollback_replay_ways_back.go"

// replayWaysBackSource runs, on the candidate-migrated run, the way back of each candidate migration
// the database records, newest first, before the chain of the previous release's ways back. It asks
// the database through exec, so a database that the candidate never migrated runs none of them. A way
// back that keeps its schema_version row leaves the database still recording its migration, so after it
// runs, the hook adds a mark of it to the database's comment, and the question skips a way back whose
// mark the database holds. The memory is the database's own: a second chain on that database skips the
// way back, and a second database, in the same test or another, runs it. A clone takes no comment from
// its template. Under Grouped, exec only gathers the blocks, so a second chain on a database that holds
// such a mark fails its group rather than skip the way back. A mark stays when a later way back deletes
// its migration's row, so a test that rolled that migration forward again on the database would skip
// its way back there; the replay rolls candidate migrations forward only on the template. It asks
// about every candidate migration before it runs the first way back, since a newer way back can delete
// an older migration's row. A project key is checked as Run checks it.
const replayWaysBackSource = `package testrollback

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// rollbackReplayComment is the comment that the database has now, or null.
const rollbackReplayComment = "shobj_description((select oid from pg_database where datname = current_database()), 'pg_database')"

type rollbackReplayWayBack struct {
	Version     int
	Name        string
	Block       string
	KeepsItsRow bool
}

// rollbackReplayMark is the mark, in a database's comment, of the way back of version that ran on it.
func rollbackReplayMark(version int) string {
	return "legion-rollback-replay-ran-" + strconv.Itoa(version)
}

func rollbackReplayWaysBack(t testing.TB, projects []string, exec func(string) error) {
	t.Helper()
	dir := os.Getenv("LEGION_ROLLBACK_MIGRATIONS")
	if dir == "" {
		return
	}
	data, err := os.ReadFile(filepath.Join(dir, "` + replayWaysBack + `"))
	if err != nil {
		t.Fatalf("rollback replay: read the candidate's ways back: %v", err)
	}
	var newer []rollbackReplayWayBack
	if err := json.Unmarshal(data, &newer); err != nil {
		t.Fatalf("rollback replay: read the candidate's ways back: %v", err)
	}
	var selected []rollbackReplayWayBack
	for _, wayBack := range newer {
		unrecorded := fmt.Sprintf("rollback replay: version %d is not recorded", wayBack.Version)
		ran := fmt.Sprintf("rollback replay: the way back of version %d ran on this database", wayBack.Version)
		probe := fmt.Sprintf("do $rollback_replay$ begin if not exists (select from schema_version where version = %d) then "+
			"raise exception '%s'; end if; if position(' %s ' in ' ' || coalesce(%s, '') || ' ') > 0 then "+
			"raise exception '%s'; end if; end $rollback_replay$;", wayBack.Version, unrecorded, rollbackReplayMark(wayBack.Version), rollbackReplayComment, ran)
		if err := exec(probe); err != nil {
			if strings.Contains(err.Error(), unrecorded) || strings.Contains(err.Error(), ran) {
				continue
			}
			t.Fatalf("rollback replay: ask whether the database records %s: %v", wayBack.Name, err)
		}
		selected = append(selected, wayBack)
	}
	for _, wayBack := range selected {
		blocks := []string{wayBack.Block}
		if strings.Contains(wayBack.Block, "<PROJECT>") {
			if len(projects) == 0 {
				t.Fatalf("rollback replay: the candidate's way back of %s names <PROJECT>, but the test supplied no project", wayBack.Name)
			}
			blocks = nil
			for _, project := range projects {
				if project == "" || strings.Contains(project, "<PROJECT>") {
					t.Fatalf("rollback replay: the candidate's way back of %s needs a project key, got %q", wayBack.Name, project)
				}
				blocks = append(blocks, strings.ReplaceAll(wayBack.Block, "<PROJECT>", project))
			}
		}
		for _, block := range blocks {
			if err := exec(block); err != nil {
				t.Fatalf("rollback replay: run the candidate's way back of %s before the previous release's: %v", wayBack.Name, err)
			}
		}
		if wayBack.KeepsItsRow {
			mark := "do $rollback_replay$ begin execute format('comment on database %I is %L', current_database(), " +
				"concat_ws(' ', " + rollbackReplayComment + ", '" + rollbackReplayMark(wayBack.Version) + "')); end $rollback_replay$;"
			if err := exec(mark); err != nil {
				t.Fatalf("rollback replay: mark the candidate's way back of %s as run on the database: %v", wayBack.Name, err)
			}
		}
	}
}
`

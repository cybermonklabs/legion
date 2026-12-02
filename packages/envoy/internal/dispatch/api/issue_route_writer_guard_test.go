//go:build !race

// The guard is static: it reads the repository's files, so the race detector adds nothing to it,
// and leaving it out of the -race run spares that job compiling the guard and running its scan.

package api

//ci:reads packages/envoy/**/*.sql !**/*.test.* `packages/envoy/internal/dispatch/api/issue_route_writer_guard_test.go#TestNoMigrationOrScriptWritesTheIssueRoute` walks packages/envoy, node_modules passed over, and reads each .sql, .sh, .py, .ts and .js file but one whose name holds .test., as text, for a write of an issue's route
//ci:reads packages/envoy/**/*.sh !**/*.test.* `packages/envoy/internal/dispatch/api/issue_route_writer_guard_test.go#TestNoMigrationOrScriptWritesTheIssueRoute` walks packages/envoy, node_modules passed over, and reads each .sql, .sh, .py, .ts and .js file but one whose name holds .test., as text, for a write of an issue's route
//ci:reads packages/envoy/**/*.py !**/*.test.* `packages/envoy/internal/dispatch/api/issue_route_writer_guard_test.go#TestNoMigrationOrScriptWritesTheIssueRoute` walks packages/envoy, node_modules passed over, and reads each .sql, .sh, .py, .ts and .js file but one whose name holds .test., as text, for a write of an issue's route
//ci:reads packages/envoy/**/*.[jt]s !**/*.test.* `packages/envoy/internal/dispatch/api/issue_route_writer_guard_test.go#TestNoMigrationOrScriptWritesTheIssueRoute` walks packages/envoy, node_modules passed over, and reads each .sql, .sh, .py, .ts and .js file but one whose name holds .test., as text, for a write of an issue's route

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/issuecolumns"
	"github.com/sjawhar/envoy/internal/lint/issueroute"
)

// moduleRoot is the envoy module's root, from this package.
const moduleRoot = "../../.."

// issuesColumnWrites matches a statement, lower-cased with its whitespace collapsed, that writes
// a column of Dispatch's issues table that columns names: an update that sets it, an insert or a
// copy that lists it. columns is one column's name, or a group of names such as (status|labels).
func issuesColumnWrites(columns string) []*regexp.Regexp {
	return []*regexp.Regexp{
		regexp.MustCompile(`\bupdate (only )?(public\.)?issues\b( (as )?\w+)? set\b[^;]{0,400}?\b` + columns + ` ?=`),
		regexp.MustCompile(`\binsert into (public\.)?issues ?\([^)]*\b` + columns + `\b`),
		regexp.MustCompile(`\bcopy (public\.)?issues ?\([^)]*\b` + columns + `\b`),
	}
}

// routeWrite matches a statement that writes the route column of Dispatch's issues table
// (issuesColumnWrites).
var routeWrite = issuesColumnWrites("route")

func writesRoute(statement string) bool {
	for _, pattern := range routeWrite {
		if pattern.MatchString(statement) {
			return true
		}
	}
	return false
}

// routeScanSkipped says which files of the module the text scan leaves out, and why: tests write
// rows directly on purpose, a fixture's or a red proof's; Go source is the code-rule analyzer
// issueroute's (internal/lint/issueroute), which reads each statement as the Go code assembles it;
// and documents and other data hold no writer.
func routeScanSkipped(path string, entry fs.DirEntry) bool {
	if entry.IsDir() {
		return entry.Name() == "node_modules"
	}
	if strings.HasSuffix(path, "_test.go") || strings.Contains(entry.Name(), ".test.") {
		return true
	}
	switch filepath.Ext(path) {
	case ".sql", ".sh", ".py", ".ts", ".js":
		return false
	}
	return true
}

// TestNoMigrationOrScriptWritesTheIssueRoute enforces, outside the module's Go code, what the
// order of a mention's copy behind an earlier event of its issue rests on when the issue's route
// moves: every write of an issue's route appends an event of that issue in its transaction.
// Appending it moves the issue's last_seq past the owed_seq of every earlier record, so each
// earlier unpublished event holds every copy of a later comment until a batch that read the move
// records it again, the new route among what it owes (owedAgain in internal/dispatch/outbox). A
// route written with no event moves no last_seq, so an earlier event's record recorded after the
// comment keeps naming the old route's session, and a later comment's copy for the new one passes
// it (TestARouteChangeKeepsAMentionCopyBehindAnEarlierEvent's control row).
//
// The PATCH of an issue is the one writer (issue_patch.go): it builds its update from
// set("route", ...) and appends issue.updated in the same transaction. The code-rule analyzer
// issueroute holds the module's Go code to that. This test holds every other file of the envoy
// module, which holds Dispatch's server, its migrations and the commands, scripts and seeds that
// write its database: SQL, shell, Python, TypeScript and JavaScript, read as written, migrations,
// seeds and scripts included, and no file may write the column (routeScanSkipped names what it
// leaves out). Outside the module, the Legion daemon's issues table is its own database's and has
// no route, and the web app's end-to-end fixtures seed a fresh database whose issues have no
// event yet. Its patterns and its skip rule are first held to what they must and must not count,
// so a pattern or a skip rule that missed a writer fails here.
func TestNoMigrationOrScriptWritesTheIssueRoute(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"insert into issues (key, project_key, route) values ('A-1', 'A', 'session:s1');",
		"COPY issues (key, route) FROM STDIN;",
		"update issues i set title = 'x', route = 'role:r' where i.key = 'A-1';",
		"update issues as i set route = $2 where i.key = $1;",
		"update only issues set route = $2 where key = $1;",
	} {
		if !writesRoute(sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")) {
			t.Errorf("the guard does not count %q as a route write", text)
		}
	}
	for _, text := range []string{
		"update issues set title = $2 where key = $1;",
		"select route from issues where key = $1;",
		"update issues set claimed_by = $2 where key = $1; select route from issues;",
	} {
		if writesRoute(sqlWhitespace.ReplaceAllString(strings.ToLower(text), " ")) {
			t.Errorf("the guard counts %q as a route write", text)
		}
	}
	if !routeScanSkipped("route_change_test.go", fakeFile("route_change_test.go")) ||
		!routeScanSkipped("issue_patch.go", fakeFile("issue_patch.go")) ||
		routeScanSkipped("20261117190118_events_owed_keys.up.sql", fakeFile("20261117190118_events_owed_keys.up.sql")) {
		t.Error("the text scan reads a test file or a Go file, or leaves out a migration")
	}
	if t.Failed() {
		return
	}
	var offences []string
	scanned := 0
	if err := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if routeScanSkipped(path, entry) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		scanned++
		if writesRoute(sqlWhitespace.ReplaceAllString(strings.ToLower(string(text)), " ")) {
			offences = append(offences, filepath.ToSlash(path))
		}
		return nil
	}); err != nil {
		t.Fatalf("scan the module: %v", err)
	}
	if len(offences) > 0 {
		t.Fatalf("only %s may write an issue's route, and these write it too:\n\t%s\n"+
			"Append an event of the issue in the same transaction, as the PATCH appends issue.updated: "+
			"a route written with no event lets a later mention's copy pass an earlier event whose record names the old route.",
			issueroute.Writer, strings.Join(offences, "\n\t"))
	}
	if scanned < 500 {
		t.Fatalf("the module scan read %d files, want the module: %s is not its root", scanned, moduleRoot)
	}
	t.Logf("%d files of the module read as text", scanned)
}

// fakeFile is a file entry named name, for routeScanSkipped.
type fakeFile string

func (f fakeFile) Name() string             { return string(f) }
func (fakeFile) IsDir() bool                { return false }
func (fakeFile) Type() fs.FileMode          { return 0 }
func (fakeFile) Info() (fs.FileInfo, error) { return nil, nil }

// TestNoServerPackageImportsTheFixtureWriters checks the one writer exempted in
// issuecolumns.Writers because no server package imports it. No function of the server's call
// graph (copyLockGraph, every package of the module that `go list -deps ./cmd/dispatch` lists,
// read from its source) is declared in the directory of that writer's file. A server package that
// imported it would let a request reach writes R26 never judges.
func TestNoServerPackageImportsTheFixtureWriters(t *testing.T) {
	t.Parallel()
	graph := copyLockGraph(t)
	exempt := 0
	for _, writer := range issuecolumns.Writers {
		if !strings.HasSuffix(writer.Reason, issuecolumns.ServerImportsNone) {
			continue
		}
		exempt++
		dir := filepath.Join(graph.root, filepath.FromSlash(filepath.Dir(writer.Path))) + string(filepath.Separator)
		for _, fn := range graph.functions {
			if strings.HasPrefix(fn.source.path, dir) {
				t.Errorf("the server's call graph holds %s, declared in %s's package, which issuecolumns.Writers exempts as imported by no package of the server",
					fn.name, writer.Path)
				break
			}
		}
	}
	if exempt != 1 {
		t.Fatalf("issuecolumns.Writers names %d writers as imported by no package of the server, want the one fixture", exempt)
	}
}

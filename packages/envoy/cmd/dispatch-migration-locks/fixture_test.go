package main

import (
	"bytes"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const migrationLocksTestParallelism = 20

func TestMain(m *testing.M) {
	if err := guardEnvironment(); err != nil {
		fmt.Fprintf(os.Stderr, "dispatch-migration-locks tests: %v\n", err)
		os.Exit(1)
	}
	if err := flag.Set("test.parallel", strconv.Itoa(migrationLocksTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Run(func() int {
		code := m.Run()
		shared := &sharedReleaseBase
		if shared.server != nil {
			if err := shared.server.close(); err != nil {
				fmt.Fprintf(os.Stderr, "dispatch-migration-locks tests: drop the shared release fixture's databases: %v\n", err)
				if code == 0 {
					code = 1
				}
			}
		}
		if shared.scratchDir != "" {
			if err := os.RemoveAll(shared.scratchDir); err != nil {
				fmt.Fprintf(os.Stderr, "dispatch-migration-locks tests: remove the shared release fixture's directory: %v\n", err)
				if code == 0 {
					code = 1
				}
			}
		}
		return code
	}))
}

const wrapperGit = "/opt/legion/bin/git"

func guardEnvironment() error {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if podVariable(name) {
			if err := os.Unsetenv(name); err != nil {
				return err
			}
		}
	}
	var kept []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if resolved, err := filepath.EvalSymlinks(filepath.Join(dir, "git")); err == nil && resolved == wrapperGit {
			continue
		}
		kept = append(kept, dir)
	}
	settings := files(
		"PATH", strings.Join(kept, string(os.PathListSeparator)),
		"GIT_CONFIG_NOSYSTEM", "1",
		"GIT_CONFIG_GLOBAL", os.DevNull,
		"GIT_ALLOW_PROTOCOL", "file",
		"GIT_TERMINAL_PROMPT", "0",
	)
	for name, value := range settings {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	return nil
}

func podVariable(name string) bool {
	switch {
	case strings.HasPrefix(name, "LEGION_TEST_"), name == "GITHUB_ACTIONS":
		return false
	case strings.HasPrefix(name, "LEGION_"), strings.HasPrefix(name, "GIT_"), strings.HasPrefix(name, "JJ_"),
		strings.HasPrefix(name, "GH_"), strings.HasPrefix(name, "GITHUB_"):
		return true
	}
	switch name {
	case "SSH_AUTH_SOCK", "SSH_ASKPASS", "OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_STORAGE", "OMP_SESSION_SQL_DSN":
		return true
	}
	return false
}

type fixtureRepo struct {
	t   *testing.T
	dir string
}

func newFixtureRepo(t *testing.T) *fixtureRepo {
	t.Helper()
	return newFixtureRepoAt(t, t.TempDir())
}

func newFixtureRepoAt(t *testing.T, dir string) *fixtureRepo {
	t.Helper()
	r := &fixtureRepo{t: t, dir: dir}
	r.git("init", "--quiet", "--initial-branch=main")
	return r
}

func (r *fixtureRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("git %s in the fixture: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func (r *fixtureRepo) change(message string, files map[string]string) string {
	r.t.Helper()
	for path, text := range files {
		full := filepath.Join(r.dir, filepath.FromSlash(path))
		if text == "" {
			if err := os.Remove(full); err != nil {
				r.t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "--all")
	r.git("commit", "--quiet", "--allow-empty", "-m", message)
	return r.git("rev-parse", "HEAD")
}

func migration(name string) string { return migrationsDir + "/" + name }

func files(pairs ...string) map[string]string {
	m := make(map[string]string, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		m[pairs[i]] = pairs[i+1]
	}
	return m
}

var baseFiles = files(
	migration("1_people.up.sql"), "create table people (email text primary key, member_kind text not null default 'full');\n",
	migration("2_messages.up.sql"), "create table messages (id bigserial primary key, body text not null);\n",
	migration("9_things.up.sql"), "create table things (id bigserial primary key, kind text);\n",
	migration("10_widgets.up.sql"), "create table widgets (id bigserial primary key, thing_id bigint references things (id));\nalter table messages add column widget_id bigint;\n",
	migration("10_widgets.down.sql"), "drop table widgets;\nalter table messages drop column widget_id;\n",
)

var releaseCode = files(
	"packages/envoy/internal/dispatch/api/inbox.go", "package api\n\nconst inbox = `select m.id from messages m join people p on p.email = $1`\n\nconst things = \"update things set kind = $1 where id = $2\"\n",
	"packages/envoy/internal/dispatch/api/inbox_test.go", "package api\n\nconst gadgets = \"select * from gadgets\"\n",
	"packages/envoy/internal/dispatch/store/storetest/storetest.go", "package storetest\n\nconst widgets = \"select * from widgets\"\n",
)

func releaseFixture(t *testing.T, head ...map[string]string) (*fixtureRepo, map[string]string) {
	t.Helper()
	return releaseFixtureAt(t, t.TempDir(), head...)
}

func releaseFixtureAt(t *testing.T, dir string, head ...map[string]string) (*fixtureRepo, map[string]string) {
	t.Helper()
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "build-dispatch-build.sh"))
	if err != nil {
		t.Fatalf("read the release script: %v", err)
	}
	r := newFixtureRepoAt(t, dir)
	commits := map[string]string{}
	floor := map[string]string{releaseScript: string(script)}
	for path, text := range baseFiles {
		if !strings.Contains(path, "10_widgets") {
			floor[path] = text
		}
	}
	commits["floor"] = r.change("the floor release", floor)
	r.git("tag", "legion-envoy-v30.11.0")
	commits["release"] = r.change("the release below the base", releaseCode)
	r.git("tag", "legion-envoy-v30.12.0")
	commits["base"] = r.change("the base", files(
		migration("10_widgets.up.sql"), baseFiles[migration("10_widgets.up.sql")],
		migration("10_widgets.down.sql"), baseFiles[migration("10_widgets.down.sql")],
		"packages/envoy/internal/dispatch/api/later.go", "package api\n\nconst later = \"select * from widgets\"\n",
	))
	commits["main"] = r.change("main after the base", map[string]string{
		migration("20261207090000_main_only.up.sql"): "create table main_only (id bigint);\n",
	})
	r.git("tag", "legion-envoy-v30.14.0")
	r.git("update-ref", "refs/remotes/origin/main", commits["main"])
	r.git("checkout", "--quiet", "-b", "change", commits["base"])
	for i, files := range head {
		commits[fmt.Sprintf("head%d", i+1)] = r.change(fmt.Sprintf("head %d", i+1), files)
		if i == 0 {
			r.git("tag", "legion-envoy-v30.13.0")
		}
	}
	commits["HEAD"] = r.git("rev-parse", "HEAD")
	return r, commits
}

type releaseFixtureBase struct {
	once       sync.Once
	server     *server
	template   string
	baseSet    fstest.MapFS
	release    releaseSource
	list       everyPageList
	scratchDir string
	err        error
}

var sharedReleaseBase releaseFixtureBase

func sharedReleaseFixtureBase(t *testing.T) *releaseFixtureBase {
	t.Helper()
	ctx := testwait.Context(t)
	rawURL := serverURL(t)
	shared := &sharedReleaseBase
	shared.once.Do(func() {
		shared.err = fmt.Errorf("the shared release fixture's setup in %s did not finish", t.Name())
		var err error
		if shared.server, err = openServer(ctx, rawURL); err != nil {
			shared.err = err
			return
		}
		if shared.list, err = readEveryPageList(everyPageTablesJSON); err != nil {
			shared.err = err
			return
		}
		if shared.scratchDir, err = os.MkdirTemp("", "dispatch-migration-locks-shared-"); err != nil {
			shared.err = err
			return
		}
		r, commits := releaseFixtureAt(t, shared.scratchDir)
		release, _, err := resolveRelease(ctx, r.dir)
		if err != nil {
			shared.err = err
			return
		}
		if shared.release, err = readReleaseSource(ctx, r.dir, release); err != nil {
			shared.err = err
			return
		}
		var migrations []pgmigrate.Migration
		if shared.baseSet, migrations, err = readBaseSet(ctx, r.dir, commits["base"]); err != nil {
			shared.err = err
			return
		}
		var out bytes.Buffer
		c := &checker{applyBinary: applyBinary(t), runnerTimeout: pgmigrate.LockTimeout,
			out: &out, list: shared.list, server: shared.server, release: shared.release, scratch: shared.scratchDir}
		if shared.template, err = c.buildBase(ctx, commits["base"], shared.baseSet, migrations); err != nil {
			shared.err = fmt.Errorf("%w\n%s", err, out.String())
			return
		}
		shared.err = nil
	})
	if shared.err != nil {
		t.Fatalf("build the shared release fixture: %v", shared.err)
	}
	return shared
}

var twoAddedMigrations = []map[string]string{
	files(migration("20261207120000_gadget_widgets.up.sql"),
		"set local lock_timeout = '500ms';\nalter table gadgets add column widget_id bigint references widgets (id);\n"),
	files(
		migration("20261207110000_gadgets.up.sql"), "create table gadgets (id bigserial primary key, name text);\n",
		migration("20261207110000_gadgets.down.sql"), "drop table gadgets;\n",
		migration("20261207110000_gadgets.census.sql"), "select 0\n",
		migration("10_widgets.up.sql"), "",
		migration("10_widgets.down.sql"), "",
	),
}

func serverURL(t *testing.T) string {
	t.Helper()
	server := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if server == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL names no PostgreSQL 18 server for the check's databases")
	}
	return server
}

func applyBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.Build(t, "dispatch-migration-locks")
}

func testChecker(t *testing.T, repository string, out *bytes.Buffer) *checker {
	t.Helper()
	ctx := testwait.Context(t)
	list, err := readEveryPageList(everyPageTablesJSON)
	if err != nil {
		t.Fatal(err)
	}
	s, err := openServer(ctx, serverURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.close(); err != nil {
			t.Errorf("drop the check's databases: %v", err)
		}
	})
	return &checker{repository: repository, applyBinary: applyBinary(t), runnerTimeout: pgmigrate.LockTimeout,
		out: out, list: list, server: s, scratch: t.TempDir()}
}

func databaseName(t *testing.T, rawURL string) string {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal("a test database's URL does not parse")
	}
	return strings.TrimPrefix(parsed.Path, "/")
}

func runCheckCommand(t *testing.T, repository, server string) (int, string) {
	t.Helper()
	cmd := exec.Command(applyBinary(t), "check", "--database-url", server)
	cmd.Dir = repository
	process := cmdtest.Start(t, "dispatch-migration-locks check", cmd)
	process.WaitExit(t, "its check of the fixture repository")
	return process.Cmd.ProcessState.ExitCode(), process.Output.String()
}

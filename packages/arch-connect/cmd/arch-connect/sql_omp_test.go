package main

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A table the pinned Oh My Pi creates is Oh My Pi's in the store whose socket the code hands Oh My
// Pi: every via to it there has owner "Oh My Pi's session store" and names Oh My
// Pi's CREATE, and the checkout's own CREATE of it says it is a second creation. A table Oh My Pi
// does not create (the evidence table) and the same name in another store stay the store's.
func TestSQLTableOhMyPiCreatesIsOhMyPisInTheStoreHandedToIt(t *testing.T) {
	omp := &sqlOmpSchema{tag: "v1.2.3", commit: "c0ffee", tables: map[string]int{"omp_session_files": 12}}
	handed := map[string]string{"sessions": "launcher.go:9 (writeCredential)"}
	rows := []row{
		{Kind: "sql", Via: []via{
			{Medium: "postgres", Store: "sessions", Name: "omp_session_files", Role: "read", How: "h"},
			{Medium: "postgres", Store: "sessions", Name: "evidence", Role: "write", How: "h"},
		}},
		{Kind: "sql", Via: []via{{Medium: "postgres", Store: "sessions", Name: "omp_session_files", Role: "create", How: "h"}}},
		{Kind: "sql", Via: []via{{Medium: "postgres", Store: "daemon", Name: "omp_session_files", Role: "read", How: "h"}}},
	}
	shared := rows[0].Via
	got := sqlOwners(rows, handed, omp)
	owner := func(r, v int) string { return got[r].Via[v].Owner }
	if owner(0, 0) != sqlOmpOwner || owner(1, 0) != sqlOmpOwner {
		t.Errorf("Oh My Pi's table in the handed store has owners %q and %q, want %q", owner(0, 0), owner(1, 0), sqlOmpOwner)
	}
	if owner(0, 1) != "" || owner(2, 0) != "" {
		t.Errorf("the evidence table and another store's table have owners %q and %q, want none", owner(0, 1), owner(2, 0))
	}
	for _, r := range []int{0, 1} {
		if how := got[r].Via[0].How; !strings.Contains(how, "Oh My Pi creates omp_session_files at "+sqlOmpStorage+":12 (cybermonklabs/oh-my-pi v1.2.3, commit c0ffee") ||
			!strings.Contains(how, "hands Oh My Pi at launcher.go:9 (writeCredential)") {
			t.Errorf("row %d: the how does not name Oh My Pi's CREATE and the hand-over: %s", r, how)
		}
	}
	if !strings.Contains(got[1].Via[0].How, "a second creation of Oh My Pi's table") || strings.Contains(got[0].Via[0].How, "second creation") {
		t.Errorf("only the checkout's CREATE says it is a second creation: %q, %q", got[0].Via[0].How, got[1].Via[0].How)
	}
	if shared[0].Owner != "" {
		t.Errorf("the owner was written into a via slice another row may share")
	}
}

// The handed store is the one whose socket's agent URL the code writes for Oh My Pi.
func TestSQLStoreHandedToOhMyPiIsTheSocketsStore(t *testing.T) {
	w := sqlModuleFiles(t, "github.com/sjawhar/legion/daemon", "", map[string]string{
		"internal/ompsessions/endpoint.go": `package ompsessions

import "path/filepath"

type Endpoint struct{ SocketDir, Database, User string }

func (e Endpoint) Socket() string { return filepath.Join(e.SocketDir, ".s.PGSQL.5432") }

func (e Endpoint) AgentURL() string { return "postgres://" + e.User + "@localhost/" + e.Database + "?path=" + e.Socket() }
`,
		"internal/launcher/launcher.go": `package launcher

import (
	"os"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
)

func writeCredential(path, content string) error { return os.WriteFile(path, []byte(content), 0o600) }

func Start(dir string) error {
	local := ompsessions.Endpoint{SocketDir: dir, Database: "sessions", User: "u"}
	return writeCredential(dir+"/dsn", local.AgentURL())
}
`,
	})
	_, handed := w.stores().linkRows()
	if len(handed) != 1 || !strings.HasPrefix(handed["internal/ompsessions"], "internal/launcher/launcher.go:13 (") {
		t.Errorf("handed stores %v, want internal/ompsessions handed over at launcher.go:13", handed)
	}
}

// The schema comes from the release Legion's .omp-pin names, tag v<version> (as Legion's worker
// image installs it), read by the TypeScript compiler: the table name is a default the storage's
// constructor passes through a helper that qualifies it with the PostgreSQL schema, so no string
// literal in the file holds a CREATE TABLE of it. Another commit tagged with the bare version
// creates another table. It needs bun and the typescript package in the node_modules directory
// ARCH_CONNECT_TS_DEPENDENCIES names.
func TestSQLOhMyPiSchemaIsTheCreateTablesOfThePinnedRelease(t *testing.T) {
	deps := os.Getenv("ARCH_CONNECT_TS_DEPENDENCIES")
	if deps == "" {
		t.Skip("ARCH_CONNECT_TS_DEPENDENCIES names no node_modules directory with the typescript package")
	}
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip("no bun on PATH")
	}
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.org"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	file := filepath.Join(repo, filepath.FromSlash(sqlOmpStorage))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	commit := func(table, tag string) {
		t.Helper()
		source := strings.ReplaceAll(`const DEFAULT_TABLE = "@NAME@";
const PG_SCHEMA = "public";

function quote(s: string): string {
	return `+"`\"${s.replaceAll('\"', '\"\"')}\"`"+`;
}

function buildQueries(adapter: string, name: string, schema?: string) {
	const relation = (n: string) => (schema ? `+"`${quote(schema)}.${n}`"+` : n);
	const table = relation(name);
	const parts = relation(`+"`${name}_parts`"+`);
	const mysql = adapter === "mysql";
	return {
		createTable: mysql
			? `+"`CREATE TABLE IF NOT EXISTS ${table} (path VARCHAR(512))`"+`
			: `+"`CREATE TABLE IF NOT EXISTS ${table} (path TEXT)`"+`,
		createParts: `+"`CREATE TABLE IF NOT EXISTS ${parts} (path TEXT)`"+`,
		read: `+"`SELECT path FROM ${table}`"+`,
	};
}

export class SqlSessionStorage {
	#adapter: string;
	#schema?: string;
	#q: unknown;
	constructor(adapter: string, options: { table?: string }) {
		this.#adapter = adapter;
		const table = options.table ?? DEFAULT_TABLE;
		this.#schema = this.#adapter === "postgres" ? PG_SCHEMA : undefined;
		this.#q = buildQueries(this.#adapter, table, this.#schema);
	}
}
`, "@NAME@", table)
		if err := os.WriteFile(file, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", ".")
		run("commit", "-q", "-m", table)
		run("tag", tag)
	}
	run("init", "-q")
	commit("omp_old_files", "1.2.3")
	commit("omp_fixture_files", "v1.2.3")
	got, err := sqlReadOmpSchema("github:cybermonklabs/oh-my-pi@1.2.3\n", repo, deps)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"omp_fixture_files": 16, "omp_fixture_files_parts": 17}
	if !maps.Equal(got.tables, want) || got.tag != "v1.2.3" {
		t.Errorf("tables %v at tag %s, want %v at v1.2.3", got.tables, got.tag, want)
	}
}

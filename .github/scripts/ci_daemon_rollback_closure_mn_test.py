"""plan's selection of the template replay by the Go closure of what the replay builds, with a real go.

ReplayClosureTest lists and dry-runs the builds of a Go workspace. So it runs apart from
ci_daemon_rollback_test.py, in the parts of //:ci_daemon_rollback_closure_test, each a small test.
"""
import io
import json
import os
import posixpath
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from ci_daemon_rollback_m_test import MIGRATION, RECORD, Repository, rollback

# A Go workspace in the daemon's layout, whose packages import only the standard library, so go lists
# and dry-runs its builds without a network. The checker's replayPackages are store and record; the
# checker imports pg and migrations, as store does, and pgdump, which nothing else imports. TESTPG holds
# only testdb, with no Go file above it.
DAEMON_MODULE = "github.com/sjawhar/legion/daemon"
CLOSURE_CHECKER = "packages/daemon/cmd/migration-rollback-check/"
REPLAY_GO = CLOSURE_CHECKER + "replay.go"
CHECKER_BUILD = CLOSURE_CHECKER + "BUILD.bazel"
CLOSURE_MAIN = CLOSURE_CHECKER + "main.go"
GO_MOD_PATH = "packages/daemon/go.mod"
STORE = "packages/daemon/internal/store/"
# A record test that reads a file in each form of path plan takes, from record's directory, where it runs.
READS_TEST = r'''package record

import (
	"os"
	"path/filepath"
	"testing"
)

var cwFixtures = filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-results")

// A regular expression, not a path. Its class holds a slash, so as a pattern of Glob its first element is
// malformed, and Glob matches nothing with it (the round-5 recount of Reviewer19718's R4-L2).
var sessionName = "^[^/]+/[^/]+$"

func TestReads(t *testing.T) {
	for _, path := range []string{
		filepath.Join("..", "..", "..", "contracts", "fixtures", "dedupe-keys.json"),
		filepath.Join(cwFixtures, "closed"+".json"),
		"../../../contracts/notes/one.txt",
		`../../../contracts/raw.json`,
		"..\x2f..\u002f..\057contracts/escaped.json",
		filepath.Join(
			"..", "..", // up to packages/daemon
			"..", /* packages */ "envoy", "text", "testdata", "cases.json"),
		// Reviewer19718's n2 of round 3: Join drops an empty element, a comment can stand before its (,
		// and go drops a carriage return in a raw literal.
		filepath.Join("", "..", "..", "..", "contracts", "empty-first.json"),
		filepath.Join /* the contracts */ ("..", "..", "..", "contracts", "commented.json"),
		`../../../contracts/<CR>bare.json`,
		// Reviewer19718's R4-L2 of round 4: a literal path that holds a pattern character.
		"../[v1]/x.json",
	} {
		if _, err := os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, pattern := range []string{
		filepath.Join("..", "..", "..", "contracts", "globbed", "*.json"),
		"../../../contracts/patterns/?.txt",
		// Reviewer19718's R4-L2 of round 4: a pattern whose directory is above the package's.
		"../../../*.json",
	} {
		if matches, err := filepath.Glob(pattern); err != nil || matches == nil {
			t.Fatal(pattern, err)
		}
	}
}
'''.replace("<CR>", "\r")
# A program that prints, as JSON, the paths filepath.Glob matches for each pattern it is given, from the
# directory its first argument names; none for a malformed pattern, where Glob matches nothing.
GLOB_PROGRAM = """package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

func main() {
	if err := os.Chdir(os.Args[1]); err != nil {
		panic(err)
	}
	globbed := [][]string{}
	for _, pattern := range os.Args[2:] {
		matches, err := filepath.Glob(pattern)
		if err != nil || matches == nil {
			matches = []string{}
		}
		globbed = append(globbed, matches)
	}
	if err := json.NewEncoder(os.Stdout).Encode(globbed); err != nil {
		panic(err)
	}
}
"""
# Non-test code of testdb that returns the path of a file of its own testdata, from its own directory.
SEED_SOURCE = """package testdb

import (
	"path/filepath"
	"runtime"
)

func seedPath() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "testdata", "seed.sql")
}
"""
PG = "packages/daemon/internal/platform/pg/"
PGDUMP = "packages/daemon/internal/platform/pgdump/dump.go"
UNRELATED = "packages/daemon/internal/unrelated/unrelated.go"
REPLAY_SOURCE = f"""package main

import "fmt"

const replayModule = "{DAEMON_MODULE}/"

var replayPackages = []string{{
\treplayModule + "internal/store",
\treplayModule + "internal/record",
}}

// replayed reads the list in each form the checker reads it.
func replayed() []error {{
\tproblems := make([]error, 0, len(replayPackages))
\tfor i, pkg := range replayPackages {{
\t\tproblems = append(problems, fmt.Errorf("run replay tests in %s: %s", replayPackages[i], pkg))
\t}}
\treturn problems
}}
"""
CHECKER_BUILD_SOURCE = """load("//bazel/go:defs.bzl", "go_binary", "go_library", "go_test")

go_library(
    name = "migration-rollback-check_lib",
    srcs = ["main.go", "replay.go"],
    importpath = "github.com/sjawhar/legion/daemon/cmd/migration-rollback-check",
    deps = [
        "//packages/daemon/internal/platform/pg",
        "//packages/daemon/internal/store/migrations",
        "@org_golang_google_protobuf//reflect/protoreflect",
    ],
)

go_binary(
    name = "migration-rollback-check",
    embed = [":migration-rollback-check_lib"],
)

go_test(
    name = "migration-rollback-check_test",
    srcs = ["rollback_test.go"],
    embed = [":migration-rollback-check_lib"],
    deps = ["//packages/daemon/internal/checkertest"],
)
"""
GO_TREE = {
    "README.md": "readme\n",
    "go.work": "go 1.24\n\nuse ./packages/daemon\n",
    GO_MOD_PATH: f"module {DAEMON_MODULE}\n\ngo 1.24\n",
    CLOSURE_MAIN: f'package main\n\nimport (\n\t"{DAEMON_MODULE}/internal/platform/pg"\n\t"{DAEMON_MODULE}/internal/platform/pgdump"\n'
                  f'\t"{DAEMON_MODULE}/internal/store/migrations"\n)\n\n'
                  'const daemon = "packages/daemon"\n\nfunc main() { pg.Open(daemon); pgdump.Dump(); migrations.All() }\n',
    PGDUMP: "package pgdump\n\nfunc Dump() {}\n",
    REPLAY_GO: REPLAY_SOURCE,
    CHECKER_BUILD: CHECKER_BUILD_SOURCE,
    CLOSURE_CHECKER + "rollback_test.go": f'package main\n\nimport _ "{DAEMON_MODULE}/internal/checkertest"\n',
    "packages/daemon/internal/checkertest/checkertest.go": "package checkertest\n",
    PG + "open.go": "package pg\n\nfunc Open(dsn string) {}\n",
    PG + "migrate.go": "package pg\n\nfunc Migrate() {}\n",
    PG + "tx.go": "package pg\n\nfunc begin() {}\n",
    PG + "pg_test.go": 'package pg\n\nimport "testing"\n\nfunc TestOpen(t *testing.T) { Open("") }\n',
    PG + "BUILD.bazel": 'go_library(name = "pg", srcs = ["migrate.go", "open.go", "tx.go"])\n',
    STORE + "migrations/migrations.go": 'package migrations\n\nimport "embed"\n\n//go:embed *.sql\nvar files embed.FS\n\nfunc All() embed.FS { return files }\n',
    MIGRATION: "alter table claims add column boot_relaunch_owed boolean not null default false;\n",
    STORE + "store.go": f'package store\n\nimport (\n\t"{DAEMON_MODULE}/internal/platform/pg"\n\t"{DAEMON_MODULE}/internal/store/migrations"\n)\n\n'
                        "type Store struct{}\n\nfunc Migrations() { migrations.All() }\n\nfunc (s *Store) Migrate() { Migrations(); pg.Migrate() }\n",
    STORE + "claim_indexes.go": "package store\n\nfunc (s *Store) BuildClaimIndexes() {}\n",
    STORE + "main_test.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\nvar migratedStoreTemplate testdb.Template\n',
    STORE + "store_test.go": 'package store\n\nimport "testing"\n\nfunc TestMigrateAppliesNothingASecondTime(t *testing.T) {}\n',
    STORE + "BUILD.bazel": 'go_library(name = "store", srcs = ["claim_indexes.go", "store.go"])\n',
    STORE + "testdata/golden.txt": "golden\n",
    "packages/daemon/internal/record/record.go": "package record\n",
    "packages/daemon/internal/record/record_test.go": f'package record\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\nvar template testdb.Template\n',
    "packages/daemon/internal/testpg/testdb/template.go": "package testdb\n\ntype Template struct{}\n",
    "packages/daemon/internal/testpg/testdb/template_test.go": 'package testdb\n\nimport "testing"\n\nfunc TestTemplate(t *testing.T) {}\n',
    UNRELATED: "package unrelated\n\nfunc Unrelated() {}\n",
    "packages/daemon/internal/unrelated/testdata/golden.txt": "golden\n",
}

# A go.sum line in the form go reads: a module, its version and a hash.
SUM_LINE = "golang.org/x/text v0.3.0 h1:g61tztE5qeGQ89tm6NTjjM9VPIm088od1l6aSorWRWg=\n"


def go_dry_run(module, *args):
    """The files go's dry run (-n) of `go *args` in module compiles or embeds, as absolute paths."""
    with tempfile.TemporaryDirectory() as out:
        args = [arg.replace("{out}", out) for arg in args]
        result = subprocess.run(["go", *args], cwd=module, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                text=True, env=os.environ | {"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "1"})
    if result.returncode:
        raise AssertionError(f"go {' '.join(args)}: {result.stdout[-2000:]}")
    files, here, embedcfg = set(), module, None
    for line in result.stdout.splitlines():
        if embedcfg is not None:
            embedcfg.append(line)
            if line.endswith("}EOF"):
                embedcfg[-1] = line[:-3]
                files.update(json.loads("\n".join(embedcfg))["Files"].values())
                embedcfg = None
        elif line.startswith("cd "):
            here = line[3:]
        elif re.match(r"cat >\S*/embedcfg << 'EOF'", line):
            embedcfg = []
        elif line.split(" ", 1)[0].endswith("/compile"):
            files.update(os.path.normpath(os.path.join(here, word)) for word in line.split() if word.endswith(".go"))
    return files


class ReplayClosureTest(unittest.TestCase):
    """plan selects the template replay by the Go closure of what the replay builds. The expected
    selection comes from the fixture's Go side: what go's dry run of the replay's build compiles, or a
    fixture edit that makes a replayed test reach a file; never from the script's own reading."""

    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        root = Path(scratch.name, "repository")
        root.mkdir()
        self.repo = Repository(str(root))
        cwd = os.getcwd()
        os.chdir(root)
        self.addCleanup(os.chdir, cwd)
        caches = Path(scratch.name, "go")
        go_env = {"GOCACHE": str(caches / "build"), "GOMODCACHE": str(caches / "mod"), "GOPATH": str(caches),
                  "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOFLAGS": "", "GOWORK": ""}
        patcher = patch.dict(os.environ, go_env)
        patcher.start()
        self.addCleanup(patcher.stop)
        self.real_go = shutil.which("go")
        self.assertIsNotNone(self.real_go, "these tests need go on PATH")
        self.base = self.repo.commit(GO_TREE, "base")
        self.scratch = scratch.name

    def templates(self, base, files=None, removed=()):
        """The merge of base and the change (files written, removed deleted): whether plan selects the
        template replay, and its reasons. plan must not select the migration jobs."""
        self.repo.git("checkout", "-q", "--detach", base)
        for path in removed:
            self.repo.git("rm", "-q", "-r", path)
        merge = self.repo.commit(files or {}, "later")
        migrations, templates, reasons = rollback.plan(base, merge)
        self.assertFalse(migrations, reasons)
        return templates, reasons

    def tree_edit(self, files, removed=()):
        """A new base: the fixture with an earlier change merged."""
        self.repo.git("checkout", "-q", "--detach", self.base)
        for path in removed:
            self.repo.git("rm", "-q", "-r", path)
        return self.repo.commit(files, "earlier")

    def assertSelects(self, base, files=None, removed=()):
        templates, reasons = self.templates(base, files, removed)
        self.assertTrue(templates, reasons)
        return reasons

    def assertSelectsNothing(self, base, files=None, removed=()):
        templates, reasons = self.templates(base, files, removed)
        self.assertFalse(templates, reasons)

    def replay_build(self, commit):
        """The repository paths that go's dry run of the builds the closure covers compiles or embeds at
        commit: the replay's `go test -c` of replayPackages, and `go build` of TESTPG's packages and of the
        checker, as release-check-daemon-rollback.sh builds it."""
        self.repo.git("checkout", "-q", "--detach", commit)
        root = os.path.realpath(self.repo.root)
        module = os.path.join(root, "packages/daemon")
        built = go_dry_run(module, "test", "-c", "-n", "-o", "{out}", "./internal/store", "./internal/record")
        built |= go_dry_run(module, "build", "-n", "./internal/testpg/...")
        built |= go_dry_run(module, "build", "-n", "-o", "{out}/checker", "./cmd/migration-rollback-check")
        return {os.path.relpath(path, root) for path in built if path.startswith(root + os.sep)}

    # Gaps found in #18617's lists (StalledPass18617, items 1, 3 and 4); each selected nothing at c860fe19.

    def test_renaming_a_test_the_replay_names_selects_the_template_replay(self):
        test = GO_TREE[STORE + "store_test.go"]
        self.assertSelects(self.base, {STORE + "store_test.go": test.replace("ASecondTime", "Twice")})

    def test_a_function_moved_out_of_its_file_and_changed_later_selects_the_template_replay(self):
        moved = self.tree_edit({
            STORE + "store.go": GO_TREE[STORE + "store.go"].replace("func Migrations() { migrations.All() }\n\n", ""),
            STORE + "migration_list.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/store/migrations"\n\n'
                                         "func Migrations() { migrations.All() }\n",
        })
        self.assertSelects(moved, {STORE + "migration_list.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/store/migrations"\n\n'
                                                                "func Migrations() { _ = migrations.All() }\n"})

    def test_code_the_template_setup_and_the_applier_call_selects_the_template_replay(self):
        for path, text in ((STORE + "claim_indexes.go", "package store\n\nfunc (s *Store) BuildClaimIndexes() { _ = 1 }\n"),
                           (PG + "tx.go", "package pg\n\nfunc begin() { _ = 1 }\n")):
            with self.subTest(path=path):
                self.assertSelects(self.base, {path: text})

    def test_a_template_made_through_an_alias_in_another_file_selects_the_template_replay(self):
        aliased = self.tree_edit({STORE + "helpers_test.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\n'
                                                             "type storeTemplate = testdb.Template\n"})
        self.assertSelects(aliased, {STORE + "claims_test.go": "package store\n\nvar stoppedAt storeTemplate\n"})

    # Terms of the ruling: test-only dependencies, the base's closure, and failed discovery.

    def test_a_helper_package_only_a_replayed_test_imports_selects_the_template_replay(self):
        helper = "packages/daemon/internal/storehelp/storehelp.go"
        used = self.tree_edit({helper: "package storehelp\n\nfunc Seed() {}\n",
                               STORE + "seed_test.go": f'package store_test\n\nimport "{DAEMON_MODULE}/internal/storehelp"\n\n'
                                                       "var _ = storehelp.Seed\n"})
        self.assertSelects(used, {helper: "package storehelp\n\nfunc Seed() { _ = 1 }\n"})
        # Control: before a replayed test imports it, the same package selects nothing.
        self.assertSelectsNothing(self.base, {helper: "package storehelp\n\nfunc Seed() { _ = 1 }\n"})

    def test_a_file_deleted_from_the_base_closure_selects_the_template_replay(self):
        # TESTPG's extra package reaches a helper; the merge deletes both, so the merge's closure holds neither.
        helper = "packages/daemon/internal/extrahelp/extrahelp.go"
        extra = "packages/daemon/internal/testpg/extra/extra.go"
        held = self.tree_edit({helper: "package extrahelp\n\nfunc Help() {}\n",
                               extra: f'package extra\n\nimport "{DAEMON_MODULE}/internal/extrahelp"\n\nvar _ = extrahelp.Help\n'})
        reasons = self.assertSelects(held, removed=[extra, helper])
        self.assertIn(helper, reasons[-1])
        # go's side: the base's builds compile the helper, and the merge's compile no file of either package.
        merge = self.repo.git("rev-parse", "HEAD")
        self.assertIn(helper, self.replay_build(held))
        built = self.replay_build(merge)
        for directory in (posixpath.dirname(extra), posixpath.dirname(helper)):
            self.assertFalse([path for path in built if posixpath.dirname(path) == directory], directory)

    def test_a_file_renamed_out_of_the_closure_selects_the_template_replay(self):
        # git's rename detection would name only the new path, which no closure holds.
        body = "".join(f"func claimAgent{n}() int {{ return {n} }}\n\n" for n in range(12))
        held = self.tree_edit({STORE + "claim_agent.go": "package store\n\n" + body})
        reasons = self.assertSelects(held, {"packages/daemon/internal/unrelated/claim_agent.go": "package unrelated\n\n" + body},
                                     removed=[STORE + "claim_agent.go"])
        self.assertIn(f"changes: {STORE}claim_agent.go", reasons[-1])
        # Control: git sees the change as a rename.
        self.assertEqual("R", self.repo.git("diff", "--name-status", "-M", held, "HEAD")[0])

    def assertUnknownRuns(self, later, broken):
        """Each earlier tree edit of broken makes the closure unknown, so the later change runs the template
        replay. Each group of edits is a test of its own, so that no part of //:ci_daemon_rollback_closure_test
        runs them all: in one test they took 7 s."""
        for case, files in broken.items():
            with self.subTest(case=case):
                reasons = self.assertSelects(self.tree_edit(files), later)
                self.assertIn("is unknown, so it runs", reasons[-1])

    def test_a_closure_go_cannot_list_runs_the_template_replay(self):
        later = {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"}
        # Control: with a closure go can list, the same change selects nothing.
        self.assertSelectsNothing(self.base, later)
        self.assertUnknownRuns(later, {
            "a go.mod go cannot read": {GO_MOD_PATH: f"module {DAEMON_MODULE}\n\ngo 1.24\n\nrequire (\n"},
            "a replayed package that is gone": {REPLAY_GO: REPLAY_SOURCE.replace('"internal/record"', '"internal/gone"')},
            # go parses the package clause and imports of each test file of a package it loads, also of one
            # whose tests the replay does not build (Reviewer19718's R2-L3 of round 2).
            "a test file the replay does not build with another package clause": {
                PG + "pg_test.go": GO_TREE[PG + "pg_test.go"].replace("package pg", "package wrong")},
            # go list reads a file only up to its imports. It keeps the Dir of a package whose import block
            # does not parse, and sets its Error and Incomplete.
            "a closure package whose import block does not parse": {PG + "tx.go": 'package pg\n\nimport (\n\t"fmt"\n\nfunc begin() {}\n'},
            # Reviewer19718's n1 of round 3: go list reads a file only up to its imports, and go refuses these
            # escapes when it compiles.
            **{f"a string literal with {form}": {STORE + "escape.go": f'package store\n\nvar escaped = "{escape}"\n'}
               for form, escape in (("an octal escape above 255", "\\400"), ("an escape of no code point", "\\U00110000"),
                                    ("an escape of a surrogate half", "\\uD800"),
                                    # Reviewer19718's n-b of round 4: escapes a string literal may not hold.
                                    ("an unknown escape", "\\q"), ("a hex escape of one digit", "\\x1"),
                                    ("a quote escape of a rune literal", "\\'"))},
        })

    def test_replayed_packages_plan_cannot_read_run_the_template_replay(self):
        later = {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"}
        # Control: the same change selects nothing when the checker reads replayPackages in each form of a
        # read that plan takes.
        reads = ('if replayPackages[0] == "x" { y := 1; _ = y }; x := replayPackages[0]; _ = x; '
                 'for i := 0; replayPackages[i] != ""; i++ { }; seen := map[string]bool{}; seen[replayPackages[0]] = true; '
                 'f := func(string, func()) {}; f(replayPackages[0], func() { x = "" }); '
                 '_ = []string{replayPackages[0]} // replayPackages = nil\n\tfmt.Println("replayPackages = nil")\n'
                 '\tz := replayPackages[0]\n\t_ = z\n'
                 # Reviewer19718's read of R3-L2, round 3: the element in an if's header, then an else.
                 '\tif replayPackages[0] != "" { } else if x := len("x"); x > 0 { }\n'
                 # Reviewer19718's R4-L1 of round 4: daemon and replayModule as operands, and an index of an
                 # element.
                 '\t_ = daemon + replayModule; _ = map[string]int{daemon: 1}; _ = daemon[0]; _ = len(daemon)\n'
                 '\t_ = []string{daemon, replayModule}; _ = replayPackages[0][1:]\n'
                 '\tswitch daemon {\n\tcase replayModule:\n\t}\n')
        # A method declared as len shadows no builtin: a call of it is x.len(...), which plan refuses.
        method = "\ntype lenT struct{}\n\nfunc (lenT) len(s []string) int { return len(s) }\n"
        with self.subTest(case="control: each form of a read"):
            self.assertSelectsNothing(self.tree_edit({CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + f"\nfunc init() {{ {reads} }}\n" + method}), later)
        self.assertUnknownRuns(later, {
            "replayPackages from a function": {REPLAY_GO: f'package main\n\nconst replayModule = "{DAEMON_MODULE}/"\n\n'
                                                          'var replayPackages = packages()\n\nfunc packages() []string { return nil }\n'},
            "replayPackages set again in another file": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + '\nfunc init() { replayPackages = append(replayPackages, "x") }\n'},
            **{f"replayPackages changed by {form}": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + f"\nfunc init() {{ {statement} }}\n"}
               for form, statement in (("an assignment of two values", 'replayPackages, _ = append(replayPackages, "x"), 0'),
                                       ("an element in an assignment of two", 'replayPackages[0], _ = "x", 0'),
                                       ("a copy into it", 'copy(replayPackages, []string{"x"})'),
                                       ("its address", 'p := &replayPackages; *p = nil'),
                                       ("an element's address", 'p := &replayPackages[0]; *p = "x"'),
                                       ("a slice of it", 's := replayPackages[:1]; s[0] = "x"'),
                                       ("a call that takes it whole", 'fill(replayPackages)'),
                                       # Reviewer19718's R2-L1 of round 2, and its deep review's forms.
                                       ("a parenthesized element", '(replayPackages[0]) = "x"'),
                                       ("the address of a parenthesized element", 'p := &(replayPackages[0]); *p = "x"'),
                                       ("an element, a comment and an assignment", 'replayPackages[0] /* c */ = "x"'),
                                       ("an element beside an index with a call", 'm := map[string]string{}; replayPackages[0], m[f()] = "x", "y"'),
                                       ("an if statement's assignment", 'var ok bool; if replayPackages[0], ok = os.LookupEnv("X"); ok { }'),
                                       ("a range clause's assignment", 'm := map[string]int{}; for replayPackages[0], _ = range m { }'),
                                       ("a select case's assignment", 'var ok bool; ch := make(chan string); select { case replayPackages[0], ok = <-ch: }'),
                                       ("a labeled assignment", 'var x int; L: replayPackages[0], x = "x", 1; goto L'),
                                       ("an assignment over two lines", 'var x int; replayPackages[0],\n\t\tx = "x", 1'),
                                       ("an assignment with an operator", 'replayPackages[0] += "x"'),
                                       # Reviewer19718's R3-L2 of round 3.
                                       ("a parenthesized element beside another assignment",
                                        'm := map[string]string{}; (replayPackages[0]), m["key"] = "x", "y"'))},
            # Reviewer19718's R3-L1 of round 3: another declaration of replayPackages, or a len that is not
            # the builtin, where the checker reads the list.
            **{f"replayPackages read through {form}": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + f"\n{text}\n"}
               for form, text in (("a local variable", 'func init() { var replayPackages = []string{"x"}; for _, p := range replayPackages { _ = p } }'),
                                  ("a parameter", "func use(replayPackages []string) int { return len(replayPackages) }"),
                                  ("a named result", "func use() (replayPackages []string) { return }"),
                                  ("a method named len", "type t struct{}\n\nfunc (t) len([]string) int { return 0 }\n\n"
                                                         "func init() { _ = t{}.len(replayPackages) }"),
                                  ("a function named len", 'func len(s []string) int { s[0] = "x"; return 0 }'),
                                  ("a variable named len", 'func init() { len := func(s []string) int { s[0] = "x"; return 0 }; _ = len(replayPackages) }'))},
            # Reviewer19718's R4-L1 of round 4, and forms of the same kind: another declaration of len,
            # replayPackages, daemon or replayModule that the round-4 reader took for a read.
            **{f"{name} declared as {form}": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN] + f"\n{text}\n"}
               for name, form, text in (
                   ("len", "a variable of a parenthesized type",
                    'func init() {\n\tvar len (func([]string) int) = func(s []string) int { s[0] = "x"; return 0 }\n\t_ = len(replayPackages)\n}'),
                   ("len", "a variable in a group",
                    'func init() {\n\tvar (\n\t\tlen (func([]string) int) = func(s []string) int { s[0] = "x"; return 0 }\n\t)\n\t_ = len(replayPackages)\n}'),
                   ("len", "a parameter of a parenthesized type", "func use(len (func([]string) int)) int { return len(replayPackages) }"),
                   ("replayPackages", "an array parameter", "func use(replayPackages [2]string) string { return replayPackages[0] }"),
                   ("replayPackages", "an array of arrays parameter", "func use(replayPackages [2][3]string) string { return replayPackages[0][1] }"),
                   ("replayPackages", "an array named result",
                    "func use() (replayPackages [1]string) {\n\tfor _, p := range replayPackages {\n\t\t_ = p\n\t}\n\treturn\n}"),
                   ("replayPackages", "an array in a group",
                    'func init() {\n\tvar (\n\t\treplayPackages [2]string = [2]string{"a", "b"}\n\t)\n\tfor _, p := range replayPackages {\n\t\t_ = p\n\t}\n}'),
                   ("daemon", "a local constant", 'func shadow() string { const daemon = "packages/other"; return daemon }'),
                   ("daemon", "a parameter", "func shadow(daemon string) string { return daemon }"),
                   ("daemon", "a parameter before another", "func shadow(daemon, other string) string { return daemon + other }"),
                   ("daemon", "a short variable", 'func shadow() string {\n\tdaemon := "packages/other"\n\treturn daemon\n}'),
                   ("daemon", "a variable in a group", 'func shadow() string {\n\tvar (\n\t\tother, daemon = "a", "b"\n\t)\n\treturn other + daemon\n}'),
                   ("daemon", "a named result", "func shadow() (daemon string) { return }"),
                   ("daemon", "a range variable", 'func shadow() {\n\tfor _, daemon := range []string{"x"} {\n\t\t_ = daemon\n\t}\n}'),
                   ("daemon", "a type parameter", "func shadow[daemon any]() {}"),
                   ("replayModule", "a local constant", 'func shadow() string { const replayModule = "x/"; return replayModule }'),
                   ("replayModule", "a function literal's parameter", "var shadow = func(replayModule string) string { return replayModule }"))},
            "no daemon directory": {CLOSURE_MAIN: GO_TREE[CLOSURE_MAIN].replace("const daemon", "var daemon")},
        })

    def test_the_replayed_packages_come_from_the_checker_s_code_not_a_comment(self):
        # Reviewer19718's R3-L1 of round 3: a block comment holds a declaration in gofmt's form that names
        # record alone; the code declares store and record on one line. So a change to store selects.
        declared = 'var replayPackages = []string{\n\treplayModule + "internal/store",\n\treplayModule + "internal/record",\n}\n'
        self.assertIn(declared, REPLAY_SOURCE)
        commented = '/*\nvar replayPackages = []string{\n\treplayModule + "internal/record",\n}\n*/\n\n'
        change = {STORE + "claim_indexes.go": "package store\n\nfunc (s *Store) BuildClaimIndexes() { _ = 1 }\n"}
        both = REPLAY_SOURCE.replace(declared, commented + 'var replayPackages = []string{replayModule + "internal/store", replayModule + "internal/record"}\n')
        reasons = self.assertSelects(self.tree_edit({REPLAY_GO: both}), change)
        self.assertIn(f"changes: {STORE}claim_indexes.go", reasons[-1])
        # Control: when the code names record alone, the same change selects nothing.
        record = REPLAY_SOURCE.replace(declared, commented + 'var replayPackages = []string{replayModule + "internal/record"}\n')
        self.assertSelectsNothing(self.tree_edit({REPLAY_GO: record}), change)

    def test_a_package_only_a_file_go_cannot_parse_imports_runs_the_template_replay(self):
        # Tester19718's case C4g: go keeps the Dir of store, whose unchanged file's import block does not
        # parse, so only Incomplete shows that go could not read that file's import of zzq, the package the
        # merge changes.
        zzq = "packages/daemon/internal/zzq/q.go"
        broken = self.tree_edit({zzq: "package zzq\n\nfunc Q() {}\n",
                                 STORE + "zzq.go": f'package store\n\nimport (\n\t"{DAEMON_MODULE}/internal/zzq"\n\nvar _ = zzq.Q\n'})
        reasons = self.assertSelects(broken, {zzq: "package zzq\n\nfunc Q() { _ = 1 }\n"})
        self.assertIn("is unknown, so it runs", reasons[-1])
        self.assertIn("cannot load", reasons[-1])

    def fake_go(self):
        """The environment that puts FAKE_GO before the real go on PATH."""
        tools = Path(self.scratch, "tools")
        if not tools.exists():
            tools.mkdir()
            fake = tools / "go"
            fake.write_text(f"#!{sys.executable} -I\n" + FAKE_GO)
            fake.chmod(0o755)
        return patch.dict(os.environ, {"PATH": f"{tools}{os.pathsep}{os.environ['PATH']}", "REAL_GO": self.real_go})

    def test_go_list_output_that_is_not_all_of_it_runs_the_template_replay(self):
        later = {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"}
        with self.fake_go():
            for mode in ("real", "truncated", "record dropped", "dependency dropped", "empty", "failed"):
                with self.subTest(mode=mode), patch.dict(os.environ, {"FAKE_GO": mode}):
                    if mode == "real":
                        # Control: the stand-in passes go's output through unchanged.
                        self.assertSelectsNothing(self.base, later)
                    else:
                        reasons = self.assertSelects(self.base, later)
                        self.assertIn("is unknown, so it runs", reasons[-1])

    def test_go_s_error_text_stays_on_one_line(self):
        # A line of go's error that starts with :: would be a command to GitHub Actions.
        with self.fake_go(), patch.dict(os.environ, {"FAKE_GO": "failed with a command"}):
            reasons = self.assertSelects(self.base, {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"})
        self.assertIn("\\n::error::planted", reasons[-1])
        self.assertNotIn("\n", "".join(reasons))

    def test_a_path_with_a_line_break_stays_on_one_line(self):
        # Reviewer19718's R2-n2 of round 2: git diff -z names a path with a line break whole, and each
        # reason that names it is printed.
        planted = "a\n::error::planted.txt"
        reasons = self.assertSelects(self.base, {STORE + "testdata/" + planted: "golden\n"})
        self.assertIn("changes: " + STORE + "testdata/a\\n::error::planted.txt", reasons[-1])
        self.assertNotIn("\n", "".join(reasons))
        # The reasons for a change to the check and to migrations too.
        self.repo.git("checkout", "-q", "--detach", self.base)
        merge = self.repo.commit({CLOSURE_CHECKER + planted: "x\n", rollback.MIGRATIONS + planted: "x\n"}, "later")
        migrations, templates, reasons = rollback.plan(self.base, merge)
        self.assertEqual((True, True, 2), (migrations, templates, len(reasons)), reasons)
        self.assertNotIn("\n", "".join(reasons))

    # Controls: what the closure does not hold selects nothing, and an import brings a package in.

    def test_a_closure_that_outlasts_its_limit_runs_the_template_replay(self):
        change = {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"}
        self.assertSelectsNothing(self.base, change)
        with patch.object(rollback, "CLOSURE_SECONDS", 0):
            reasons = self.assertSelects(self.base, change)
        self.assertIn("took more than 0 s", reasons[0])

    def test_a_failure_before_go_runs_runs_the_template_replay(self):
        self.repo.git("checkout", "-q", "--detach", self.base)
        merge = self.repo.commit({UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"}, "later")
        # Control: with nothing failing, the change selects nothing.
        self.assertEqual((False, []), rollback.replayed_changes(self.base, merge, [UNRELATED]))
        git = rollback.git

        def failing(step):
            def fail(*args, **kwargs):
                if args[0] == step:
                    raise subprocess.CalledProcessError(128, ["git", *args])
                return git(*args, **kwargs)
            return patch.object(rollback, "git", fail)

        failures = {"git ls-tree": failing("ls-tree"), "git hash-object": failing("hash-object"),
                    "no temporary directory": patch.object(tempfile, "tempdir", os.path.join(self.scratch, "gone"))}
        for failure, patcher in failures.items():
            with self.subTest(failure=failure), patcher:
                templates, reasons = rollback.replayed_changes(self.base, merge, [UNRELATED])
                self.assertTrue(templates, reasons)
                self.assertIn("is unknown, so it runs", reasons[-1])

    def test_a_change_outside_the_closure_selects_nothing(self):
        for path, text in ((UNRELATED, "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"),
                           ("packages/daemon/internal/unrelated/testdata/golden.txt", "changed\n"),
                           ("packages/daemon/internal/checkertest/checkertest.go", "package checkertest\n\nvar _ = 1\n"),
                           ("README.md", "changed\n")):
            with self.subTest(path=path):
                self.assertSelectsNothing(self.base, {path: text})

    def reads_tree(self):
        """Tester19718's finding: record's tests read packages/contracts/fixtures, where no Go package is,
        with paths such as filepath.Join("..", "..", "..", "contracts", "fixtures", "dedupe-keys.json"). The
        base's record test reads a file in each form of path (READS_TEST), and so does testdb's code, from the
        directory where the test runs."""
        return self.tree_edit({RECORD + "reads_test.go": READS_TEST, "packages/envoy/text/text.go": "package text\n",
                               "packages/daemon/internal/testpg/testdb/seed.go":
                                   'package testdb\n\n// seedFile names a file from the directory of the test that runs.\nconst seedFile = "../../../contracts/seed.sql"\n'})

    def assertNamedSelects(self, named):
        """Each path of named, by the form of path that names it, selects the template replay once the test
        names it (reads_tree). A form of its own is a test of its own, so that no part of
        //:ci_daemon_rollback_closure_test runs them all: in one test they took 13 s."""
        reads = self.reads_tree()
        for form, path in named.items():
            with self.subTest(form=form):
                reasons = self.assertSelects(reads, {path: "changed\n"})
                self.assertIn(f"changes: {path}", reasons[-1])
                # Control: before the test names it, the same change selects nothing.
                self.assertSelectsNothing(self.base, {path: "changed\n"})

    def test_a_file_a_replayed_test_names_selects_the_template_replay(self):
        self.assertNamedSelects({
            "a Join of literals": "packages/contracts/fixtures/dedupe-keys.json",
            "a file in a directory that a Join of literals names": "packages/contracts/fixtures/dispatch-results/closed.json",
            "a new file in that directory": "packages/contracts/fixtures/dispatch-results/new.json",
            "a Join over lines with a comment": "packages/envoy/text/testdata/cases.json",
            # Reviewer19718's n2 of round 3.
            "a Join whose first element is empty": "packages/contracts/empty-first.json",
            "a Join with a comment before its (": "packages/contracts/commented.json",
        })

    def test_a_file_a_replayed_test_names_in_one_literal_selects_the_template_replay(self):
        self.assertNamedSelects({
            "one literal": "packages/contracts/notes/one.txt",
            "a raw literal": "packages/contracts/raw.json",
            "a literal with escapes": "packages/contracts/escaped.json",
            "a literal in a package the replay runs no test of": "packages/contracts/seed.sql",
            # Tester19718's R5-L1 of round 5: a directory above a named file, and above no pattern's directory.
            "a .gitattributes above a named file": "packages/contracts/notes/.gitattributes",
            # Reviewer19718's n2 of round 3.
            "a raw literal with a carriage return": "packages/contracts/bare.json",
        })

    def test_a_file_a_pattern_a_replayed_test_names_matches_selects_the_template_replay(self):
        # Reviewer19718's R3-L3 of round 3 and R4-L2 of round 4: a pattern of filepath.Glob names the paths it
        # matches, element by element as Glob matches them, also where its directory is above the package's;
        # and a literal path names itself, also where it holds a pattern character.
        self.assertNamedSelects({
            "a file a pattern of a Join matches": "packages/contracts/globbed/one.json",
            "a file a pattern in one literal matches": "packages/contracts/patterns/a.txt",
            # Reviewer19718's R4-L2 of round 4.
            "a literal path with a pattern character": "packages/daemon/internal/[v1]/x.json",
            "a file a pattern above the package matches": "packages/payload.json",
            "a file in a directory a pattern matches": "packages/daemon/internal/v/x.json",
            "a .gitattributes in a directory a pattern matches": "packages/daemon/internal/v/.gitattributes",
        })

    def test_a_file_beside_one_a_replayed_test_names_selects_nothing(self):
        # Controls of the three tests above: files beside the named ones, which no test names, and one below
        # packages/daemon/internal, the directory above record that the test's ".." names before it joins more.
        reads = self.reads_tree()
        for path in ("packages/contracts/fixtures/other.json", "packages/contracts/notes/two.txt",
                     "packages/envoy/text/testdata/other.json", "packages/contracts/other/.gitattributes",
                     "packages/daemon/internal/unrelated/testdata/golden.txt", "packages/contracts/unglobbed/one.json",
                     "packages/payload.txt", "packages/daemon/internal/w/x.json", "packages/daemon/internal/w/.gitattributes"):
            with self.subTest(path=path):
                self.assertSelectsNothing(reads, {path: "changed\n"})

    def test_a_pattern_holds_the_paths_go_s_glob_matches(self):
        # Reviewer19718's R4-L2 of round 4: plan matches a pattern element by element, below the directory
        # that its elements before the first pattern element name, as filepath.Glob does. The expected matches
        # come from Glob itself, which go runs over a tree of files from record's directory, where record's
        # tests run. A file below a matched directory counts, as a file below a named path does.
        files = ["packages/payload.json", "packages/payload.txt", "packages/contracts/a.json", "packages/contracts/b.txt",
                 "packages/contracts/.hidden.json", "packages/contracts/[ab].json", "packages/contracts/star*.json",
                 "packages/contracts/é.json", "packages/contracts/sub/deep.json", "packages/daemon/internal/x.json",
                 "packages/daemon/internal/[v1]/x.json", "packages/daemon/internal/v/x.json", "packages/daemon/internal/1/x.json",
                 "packages/daemon/internal/w/x.json", RECORD + "r.json", "README.md", "docs/a.md", "docs/b.mdx"]
        patterns = ["../../../*.json", "../*.json", "../../../../*.md", "../../../contracts/*.json", "../[v1]/x.json",
                    "../[^v]/x.json", "../../../contracts/?.json", "../../../contracts/*/deep.json", "../../../contracts/\\[ab\\].json",
                    "../../../contracts/star\\*.json", "../../../contracts/[a-c].*", "../../../../docs/*.md*", "*.json", "../../*",
                    # Tester19718's round-4 gap: a pattern element after .. alone.
                    "../*/x.json",
                    # Malformed patterns, elements that no entry of a directory has, and a class that holds a slash,
                    # which Glob splits into two elements, the first malformed: Glob matches nothing.
                    "../../../contracts/[", "../[]]/x.json", "../[v-]/x.json", "../../../contracts/*.json\\",
                    "../../../*/..", "../../../contracts/*/", "../../../contracts/[^/]*.json", "../../../contracts/[/]"]
        tree = Path(self.scratch, "globbed")
        for path in files:
            Path(tree, path).parent.mkdir(parents=True, exist_ok=True)
            Path(tree, path).write_text("globbed\n")
        program = Path(self.scratch, "glob")
        program.mkdir()
        (program / "go.mod").write_text("module glob\n\ngo 1.21\n")
        (program / "main.go").write_text(GLOB_PROGRAM)
        ran = subprocess.run(["go", "run", ".", str(tree / RECORD), *patterns], cwd=program, env=os.environ | {"GOWORK": "off"},
                             stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        self.assertEqual(0, ran.returncode, ran.stderr[-2000:])
        globbed = json.loads(ran.stdout)
        # Control: Glob matched something for each of the first 15 patterns, and nothing for the others.
        self.assertEqual([True] * 15 + [False] * 8, [bool(matches) for matches in globbed])
        record = RECORD.rstrip("/")
        for pattern, matches in zip(patterns, globbed):
            matched = {posixpath.normpath(posixpath.join(record, match)) for match in matches}
            want = {path for path in files if any(path == match or path.startswith(match + "/") for match in matched)}
            with self.subTest(pattern=pattern):
                named = rollback.named_pattern(pattern, record)
                self.assertEqual(want, {path for path in files if named and rollback.pattern_holds(path, *named)})

    def test_data_of_a_replayed_package_and_the_files_it_builds_with_select_the_template_replay(self):
        for path, text in ((STORE + "testdata/golden.txt", "changed\n"),
                           (STORE + "fixtures/notes.json", "{}\n"),
                           (GO_MOD_PATH, GO_TREE[GO_MOD_PATH] + "\n// edited\n"),
                           ("go.work", GO_TREE["go.work"] + "\n// edited\n")):
            with self.subTest(path=path):
                self.assertSelects(self.base, {path: text})

    def test_a_file_the_replay_s_go_does_not_read_selects_nothing(self):
        # The replay builds the tests of replayPackages only, and go reads no Bazel file.
        built = self.replay_build(self.base)
        self.assertIn(STORE + "store_test.go", built)
        for path in (PG + "pg_test.go", "packages/daemon/internal/testpg/testdb/template_test.go"):
            with self.subTest(path=path):
                self.assertNotIn(path, built)
                self.assertSelectsNothing(self.base, {path: GO_TREE[path] + "\n// edited\n"})
        for path in (STORE + "BUILD.bazel", PG + "BUILD.bazel"):
            with self.subTest(path=path):
                self.assertSelectsNothing(self.base, {path: GO_TREE[path] + "# edited\n"})
        # A file that only pg's tests embed, from a directory of no closure package.
        embedded = PG + "assets/x.sql"
        base = self.tree_edit({PG + "assets/assets.go": "package assets\n", embedded: "select 1;\n",
                               PG + "embed_test.go": 'package pg\n\nimport _ "embed"\n\n//go:embed assets/x.sql\nvar x string\n'})
        with self.subTest(path=embedded):
            self.assertNotIn(embedded, self.replay_build(base))
            self.assertSelectsNothing(base, {embedded: "select 2;\n"})
        # Control: a test file of a replayed package, and a file its tests read, select.
        for path in (STORE + "store_test.go", STORE + "testdata/golden.txt"):
            with self.subTest(path=path):
                self.assertSelects(self.base, {path: GO_TREE[path] + "\n// edited\n"})

    def test_a_string_that_names_a_pattern_selects_no_bazel_file(self):
        # Tester19718's R5-L2 of round 5: plan takes a string such as NATS's subject "*" for a pattern of
        # Glob, from pg's directory and from each replayed package's. A Bazel file that it matches still
        # selects nothing, as go reads none.
        starred = self.tree_edit({PG + "subject.go": 'package pg\n\nconst subject = "*"\n'})
        for path in (STORE + "BUILD.bazel", PG + "BUILD.bazel"):
            with self.subTest(path=path):
                self.assertSelectsNothing(starred, {path: GO_TREE[path] + "# edited\n"})
        # Control: the pattern holds pg's test file, which the replay does not build and which selects nothing
        # without the pattern (test_a_file_the_replay_s_go_does_not_read_selects_nothing).
        with self.subTest(path=PG + "pg_test.go"):
            reasons = self.assertSelects(starred, {PG + "pg_test.go": GO_TREE[PG + "pg_test.go"] + "\n// edited\n"})
            self.assertIn(f"changes: {PG}pg_test.go", reasons[-1])
        # Control: a Bazel file that a Go string names as a path still selects, as a test can read it
        # (Reviewer19718's r6-n1 of round 6).
        named = self.tree_edit({PG + "names.go": 'package pg\n\nconst buildFile = "BUILD.bazel"\n'})
        with self.subTest(path=PG + "BUILD.bazel", named=True):
            reasons = self.assertSelects(named, {PG + "BUILD.bazel": GO_TREE[PG + "BUILD.bazel"] + "# edited\n"})
            self.assertIn(f"changes: {PG}BUILD.bazel", reasons[-1])

    def test_a_gitattributes_that_git_archive_reads_for_the_closure_selects_the_template_replay(self):
        # The replay's extractTree and plan's extract write the tree with git archive, which applies the
        # .gitattributes of the directory and each directory above.
        reasons = self.assertSelects(self.base, {".gitattributes": f"{PG}tx.go export-ignore\n"})
        self.assertIn("changes: .gitattributes", reasons[-1])
        archived = subprocess.run(["git", "archive", "HEAD"], cwd=self.repo.root, stdout=subprocess.PIPE, check=True).stdout
        with tarfile.open(fileobj=io.BytesIO(archived)) as tar:
            self.assertNotIn(PG + "tx.go", tar.getnames())
        reasons = self.assertSelects(self.base, {STORE + ".gitattributes": "claim_indexes.go export-ignore\n"})
        self.assertIn(f"changes: {STORE}.gitattributes", reasons[-1])
        # Control: a .gitattributes above no closure package.
        self.assertSelectsNothing(self.base, {"packages/daemon/internal/unrelated/.gitattributes": "unrelated.go export-ignore\n"})

    def test_a_gitattributes_below_a_closure_package_selects_the_template_replay(self):
        # Reviewer19718's cases (R2-M1 of round 2): git archive applies a .gitattributes to its own directory
        # and each one below, so one in store's testdata drops the file store's tests read, and one beside a
        # file pg embeds from another directory rewrites that file. go embeds only from a package's directory
        # and below it, and each file below store counts anyway (Reviewer19718's R3-L3 of round 3), so the
        # embedding package is pg, whose tests the replay does not run.
        with self.subTest(case="store/testdata/.gitattributes"):
            reasons = self.assertSelects(self.base, {STORE + "testdata/.gitattributes": "golden.txt export-ignore\n"})
            self.assertIn(f"changes: {STORE}testdata/.gitattributes", reasons[-1])
            archived = subprocess.run(["git", "archive", "HEAD"], cwd=self.repo.root, stdout=subprocess.PIPE, check=True).stdout
            with tarfile.open(fileobj=io.BytesIO(archived)) as tar:
                self.assertNotIn(STORE + "testdata/golden.txt", tar.getnames())
        assets = PG + "assets/"
        outside = {assets + "assets.go": "package assets\n", assets + "schema.sql": "-- $Format:%H$\n"}
        with self.subTest(case="pg/assets/.gitattributes beside an embedded file"):
            embedded = self.tree_edit(outside | {PG + "embed.go": 'package pg\n\nimport _ "embed"\n\n//go:embed assets/schema.sql\nvar schema string\n'})
            self.assertIn(assets + "schema.sql", self.replay_build(embedded))
            reasons = self.assertSelects(embedded, {assets + ".gitattributes": "schema.sql export-subst\n"})
            self.assertIn(f"changes: {assets}.gitattributes", reasons[-1])
        with self.subTest(case="control: the same .gitattributes when nothing embeds the file"):
            self.assertSelectsNothing(self.tree_edit(outside), {assets + ".gitattributes": "schema.sql export-subst\n"})

    # Guards that only a file outside every closure package's directory reaches (Reviewer19718's L1).

    def test_a_file_a_closure_package_embeds_from_another_package_selects_the_template_replay(self):
        # go embeds only from a package's directory and below it. Each file below a replayed package such as
        # store counts without embed detection (Reviewer19718's R3-L3 of round 3), so an embed of store, of its
        # tests or of its external tests tests nothing here, and this test has none (Reviewer19718's n-e of round
        # 4). pg's tests do not run in the replay, and its assets are another package, outside the closure, so
        # only embed detection holds the file that pg embeds from there.
        embed = '\n\nimport _ "embed"\n\n//go:embed assets/schema.sql\nvar schema string\n'
        assets = PG + "assets/"
        base = self.tree_edit({assets + "assets.go": "package assets\n", assets + "schema.sql": "select 1;\n",
                               PG + "embed.go": "package pg" + embed})
        self.assertIn(assets + "schema.sql", self.replay_build(base))
        reasons = self.assertSelects(base, {assets + "schema.sql": "select 2;\n"})
        self.assertIn(f"changes: {assets}schema.sql", reasons[-1])
        # Control: embedded by nothing, the file below pg is in a package outside the closure.
        self.assertSelectsNothing(self.tree_edit({assets + "assets.go": "package assets\n", assets + "schema.sql": "select 1;\n"}),
                                  {assets + "schema.sql": "select 2;\n"})

    def test_the_sums_a_closure_builds_with_select_the_template_replay(self):
        for path in ("packages/daemon/go.sum", "go.work.sum"):
            with self.subTest(path=path):
                reasons = self.assertSelects(self.base, {path: SUM_LINE})
                self.assertIn(f"changes: {path}", reasons[-1])
        # Control: the go.sum of no module of the workspace.
        self.assertSelectsNothing(self.base, {"packages/other/go.sum": SUM_LINE})

    def test_the_go_mod_of_a_replacement_in_the_tree_selects_the_template_replay(self):
        dep = "example.com/dep"
        replaced = self.tree_edit({
            "go.work": GO_TREE["go.work"] + f"\nreplace {dep} => ./packages/dep\n",
            GO_MOD_PATH: f"module {DAEMON_MODULE}\n\ngo 1.24\n\nrequire {dep} v0.0.0\n",
            "packages/dep/go.mod": f"module {dep}\n\ngo 1.24\n",
            "packages/dep/lib/lib.go": "package lib\n\nfunc Dep() {}\n",
            STORE + "dep.go": f'package store\n\nimport "{dep}/lib"\n\nvar _ = lib.Dep\n',
        })
        self.assertIn("packages/dep/lib/lib.go", self.replay_build(replaced))
        reasons = self.assertSelects(replaced, {"packages/dep/go.mod": f"module {dep}\n\ngo 1.24\n\n// edited\n"})
        self.assertIn("changes: packages/dep/go.mod", reasons[-1])

    def test_a_data_file_in_a_directory_go_ignores_belongs_to_the_package_above(self):
        for ignored in ("testdata", "_fixtures", ".hidden"):
            with self.subTest(ignored=ignored):
                helper, data = f"{STORE}{ignored}/helper.go", f"{STORE}{ignored}/golden.txt"
                base = self.tree_edit({helper: "package helper\n", data: "golden\n"})
                self.assertNotIn(helper, self.replay_build(base))
                reasons = self.assertSelects(base, {data: "changed\n"})
                self.assertIn(f"changes: {data}", reasons[-1])

    def test_testdata_of_a_package_whose_tests_the_replay_does_not_run_selects_nothing(self):
        # Tester19718's nit: a testdata file of pgplan selected, though the replay runs no testpg test. By go's
        # convention only a package's tests read its testdata. In the real tree pgplan's own code embeds
        # testdata/history-claims.sql, so that file still selects (EmbedFiles); this pgplan embeds nothing, and
        # testdata/seq-scan.out stands for a file that only pgplan's tests read (Reviewer19718's n3 of round 3).
        pgplan, testdb = "packages/daemon/internal/testpg/pgplan/", "packages/daemon/internal/testpg/testdb/"
        base = self.tree_edit({pgplan + "plan.go": "package pgplan\n", pgplan + "testdata/seq-scan.out": "Seq Scan\n",
                               pgplan + "include/plan.h": "#define PLAN 1\n", testdb + "testdata/seed.sql": "select 1;\n",
                               testdb + "seed.go": SEED_SOURCE})
        self.assertIn(pgplan + "plan.go", self.replay_build(base))
        for path in (pgplan + "testdata/seq-scan.out", pgplan + "testdata/.gitattributes"):
            with self.subTest(path=path):
                self.assertSelectsNothing(base, {path: "changed\n"})
        # Controls: pgplan's own directory, a directory below it that is not testdata, the testdata of a
        # replayed package, and testdata that testdb's code names from its own directory.
        for path in (pgplan + "plan.go", pgplan + "include/plan.h", pgplan + ".gitattributes", STORE + "testdata/golden.txt",
                     testdb + "testdata/seed.sql"):
            with self.subTest(path=path):
                reasons = self.assertSelects(base, {path: "package pgplan\n\nvar _ = 1\n" if path.endswith(".go") else "changed\n"})
                self.assertIn(f"changes: {path}", reasons[-1])
        # Control: as in the real tree, a testdata file that pgplan's own code embeds selects.
        embeds = self.tree_edit({pgplan + "plan.go": "package pgplan\n", pgplan + "testdata/history-claims.sql": "select 1;\n",
                                 pgplan + "fixture.go": 'package pgplan\n\nimport _ "embed"\n\n//go:embed testdata/history-claims.sql\nvar historyClaims string\n'})
        self.assertIn(pgplan + "testdata/history-claims.sql", self.replay_build(embeds))
        reasons = self.assertSelects(embeds, {pgplan + "testdata/history-claims.sql": "select 2;\n"})
        self.assertIn(f"changes: {pgplan}testdata/history-claims.sql", reasons[-1])

    def test_a_file_in_a_package_below_a_replayed_package_selects_the_template_replay(self):
        # Reviewer19718's R3-L3 of round 3: a replayed test runs in its package's directory and can read each
        # file below it, also in a package there that no build of the closure compiles.
        gen, beside = STORE + "internal/gen/", "packages/daemon/internal/gen/"
        base = self.tree_edit({gen + "gen.go": "package gen\n", gen + "data.json": "{}\n",
                               beside + "gen.go": "package gen\n", beside + "data.json": "{}\n"})
        # go's side: gen is no closure package.
        built = self.replay_build(base)
        self.assertNotIn(gen + "gen.go", built)
        for path in (gen + "data.json", gen + "gen.go"):
            with self.subTest(path=path):
                reasons = self.assertSelects(base, {path: "package gen\n\nvar _ = 1\n" if path.endswith(".go") else '{"x": 1}\n'})
                self.assertIn(f"changes: {path}", reasons[-1])
        # Control: the same package below no replayed package selects nothing.
        self.assertNotIn(beside + "gen.go", built)
        for path in (beside + "data.json", beside + "gen.go"):
            with self.subTest(path=path):
                self.assertSelectsNothing(base, {path: "package gen\n\nvar _ = 1\n" if path.endswith(".go") else '{"x": 1}\n'})

    def test_a_replace_in_another_workspace_module_selects_the_template_replay(self):
        # go builds a workspace with the replace lines of every module it uses: tools' go.mod chooses the
        # copy of example.com/dep that the replayed store compiles, though no replayed test imports tools.
        dep, tools_mod = "example.com/dep", "tools/go.mod"
        replaced = self.tree_edit({
            "go.work": "go 1.24\n\nuse (\n\t./packages/daemon\n\t./tools\n)\n",
            GO_MOD_PATH: f"module {DAEMON_MODULE}\n\ngo 1.24\n\nrequire {dep} v0.0.0\n",
            tools_mod: f"module example.com/tools\n\ngo 1.24\n\nreplace {dep} => ../packages/dep1\n",
            "tools/tool.go": "package tools\n",
            "packages/dep1/go.mod": f"module {dep}\n\ngo 1.24\n",
            "packages/dep1/lib/lib.go": "package lib\n\nfunc Dep() {}\n",
            "packages/dep2/go.mod": f"module {dep}\n\ngo 1.24\n",
            "packages/dep2/lib/lib.go": "package lib\n\nfunc Dep() {}\n",
            STORE + "dep.go": f'package store\n\nimport "{dep}/lib"\n\nvar _ = lib.Dep\n',
        })
        templates, reasons = self.templates(replaced, {tools_mod: f"module example.com/tools\n\ngo 1.24\n\nreplace {dep} => ../packages/dep2\n"})
        merge = self.repo.git("rev-parse", "HEAD")
        # go's side: the change moves the replay's build from one copy to the other.
        self.assertIn("packages/dep1/lib/lib.go", self.replay_build(replaced))
        self.assertIn("packages/dep2/lib/lib.go", self.replay_build(merge))
        self.assertNotIn("packages/dep1/lib/lib.go", self.replay_build(merge))
        self.assertTrue(templates, reasons)
        self.assertIn(f"changes: {tools_mod}", reasons[-1])
        reasons = self.assertSelects(replaced, {"tools/go.sum": SUM_LINE})
        self.assertIn("changes: tools/go.sum", reasons[-1])
        # Control: tools' own package, which no replayed test imports, is not in the closure.
        self.assertSelectsNothing(replaced, {"tools/tool.go": "package tools\n\nvar _ = 1\n"})

    def test_the_checker_s_roots_are_the_packages_its_go_source_imports(self):
        # The release check builds the checker with `go build`: a package only the checker imports is in
        # the closure, and go's dry run of that build compiles it.
        self.assertIn(PGDUMP, self.replay_build(self.base))
        reasons = self.assertSelects(self.base, {PGDUMP: "package pgdump\n\nfunc Dump() { _ = 1 }\n"})
        self.assertIn(f"changes: {PGDUMP}", reasons[-1])
        # Control: a package that only the checker's BUILD.bazel names is not, as Bazel does not build it.
        named = self.tree_edit({CHECKER_BUILD: CHECKER_BUILD_SOURCE.replace(
            '"//packages/daemon/internal/platform/pg",', '"//packages/daemon/internal/platform/pg",\n        "//packages/daemon/internal/unrelated",')})
        self.assertSelectsNothing(named, {UNRELATED: "package unrelated\n\nfunc Unrelated() { _ = 1 }\n"})

    def test_a_package_only_a_checker_file_that_git_archive_leaves_out_imports_selects_the_template_replay(self):
        # Reviewer19718's R2-L2 of round 2: the release check builds the checker in a checkout, which holds
        # a file that export-ignore leaves out of git archive's tree.
        only, extra = "packages/daemon/internal/checkeronly/only.go", CLOSURE_CHECKER + "extra.go"
        base = self.tree_edit({only: "package checkeronly\n\nfunc Only() {}\n",
                               extra: f'package main\n\nimport "{DAEMON_MODULE}/internal/checkeronly"\n\nvar _ = checkeronly.Only\n',
                               ".gitattributes": f"{extra} export-ignore\n"})
        # go's side: the checker's build in the checkout compiles the package, and git archive leaves out
        # the only file that imports it.
        self.assertIn(only, self.replay_build(base))
        archived = subprocess.run(["git", "archive", base], cwd=self.repo.root, stdout=subprocess.PIPE, check=True).stdout
        with tarfile.open(fileobj=io.BytesIO(archived)) as tar:
            self.assertNotIn(extra, tar.getnames())
        reasons = self.assertSelects(base, {only: "package checkeronly\n\nfunc Only() { _ = 1 }\n"})
        self.assertIn(f"changes: {only}", reasons[-1])
        # Control: the same package, which no file of the checker imports, selects nothing.
        alone = self.tree_edit({only: "package checkeronly\n\nfunc Only() {}\n", ".gitattributes": f"{extra} export-ignore\n"})
        self.assertSelectsNothing(alone, {only: "package checkeronly\n\nfunc Only() { _ = 1 }\n"})

    def perturb(self, edit, files):
        """Perturbation: after the earlier tree edit files, a later edit of each Go file and each embedded
        file selects the template replay exactly when go's dry run of the builds the closure covers
        (replay_build) compiles a file of that file's directory, or embeds the file. Return whether the
        later edit of UNRELATED selected it.

        The later edits are one change, and plan's reason names each path that it selects (replayed_changes).
        Each later edit adds a comment to a Go file or a line to an embedded file, which change no import, no
        name and no embed pattern, so the closure of the merge is the one it has with that edit alone. One
        plan for each file took 40 s for the 8 earlier edits, more than a part of
        //:ci_daemon_rollback_closure_test has."""
        base = self.tree_edit(files)
        built = self.replay_build(base)
        directories = {posixpath.dirname(path) for path in built if path.endswith(".go")}
        tested = {posixpath.dirname(path) for path in built if path.endswith("_test.go")}
        tracked = self.repo.git("ls-files").splitlines()
        self.assertIn(STORE + "store.go", built, "the dry run names no file the replay compiles")
        self.assertIn(MIGRATION, built, "the dry run names no file the replay embeds")
        wants, later = {}, {}
        for path in tracked:
            # The checker is CHECK, and a migration file selects the migration jobs: both select every job.
            if not (path.endswith(".go") or path in built) or path.startswith((CLOSURE_CHECKER, rollback.MIGRATIONS)):
                continue
            # A test file is compiled only where the dry run compiles the package's tests.
            wants[path] = path in built or posixpath.dirname(path) in (tested if path.endswith("_test.go") else directories)
            later[path] = Path(self.repo.root, path).read_text() + ("\n// edited\n" if path.endswith(".go") else "-- edited\n")
        self.assertIn(UNRELATED, later)
        templates, reasons = self.templates(base, later)
        named = "the template replay's Go closure changes: "
        selected = {path for reason in reasons if reason.startswith(named) for path in reason[len(named):].split(", ")}
        # Each reason names the closure's changes, or none does, as an unknown closure would.
        self.assertEqual(bool(selected), templates, reasons)
        for path, want in wants.items():
            with self.subTest(edit=edit, path=path, want=want):
                self.assertEqual(want, path in selected, reasons)
        return UNRELATED in selected

    def test_perturbation_with_no_earlier_edit(self):
        # Control: the instrument fires. The unrelated package selects nothing here, and selects once a replayed
        # test imports it (test_perturbation_after_a_replayed_test_imports_the_unrelated_package).
        self.assertIs(False, self.perturb("none", {}))

    def test_perturbation_after_a_test_the_replay_names_is_renamed(self):
        self.perturb("a test the replay names renamed",
                     {STORE + "store_test.go": GO_TREE[STORE + "store_test.go"].replace("ASecondTime", "Twice")})

    def test_perturbation_after_migrations_moves_to_another_file(self):
        self.perturb("Migrations moved to another file", {
            STORE + "store.go": GO_TREE[STORE + "store.go"].replace("func Migrations() { migrations.All() }\n\n", ""),
            STORE + "migration_list.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/store/migrations"\n\nfunc Migrations() {{ migrations.All() }}\n'})

    def test_perturbation_after_a_template_type_is_aliased(self):
        self.perturb("a template type aliased", {
            STORE + "helpers_test.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\ntype storeTemplate = testdb.Template\n'})

    def test_perturbation_after_a_template_is_embedded_in_a_struct_of_another_package(self):
        self.perturb("a template embedded in a struct of another package", {
            "packages/daemon/internal/fixtures/fixtures.go": f'package fixtures\n\nimport "{DAEMON_MODULE}/internal/testpg/testdb"\n\ntype Fixture struct{{ testdb.Template }}\n',
            "packages/daemon/internal/record/fixture_test.go": f'package record\n\nimport "{DAEMON_MODULE}/internal/fixtures"\n\nvar _ fixtures.Fixture\n'})

    def test_perturbation_after_a_replayed_test_imports_a_helper_package(self):
        self.perturb("a helper package a replayed test imports", {
            "packages/daemon/internal/storehelp/storehelp.go": "package storehelp\n\nfunc Seed() {}\n",
            STORE + "seed_test.go": f'package store_test\n\nimport "{DAEMON_MODULE}/internal/storehelp"\n\nvar _ = storehelp.Seed\n'})

    def test_perturbation_after_pg_open_moves_into_another_package(self):
        self.perturb("pg.Open moved into another package", {
            PG + "open.go": f'package pg\n\nimport "{DAEMON_MODULE}/internal/platform/pgopen"\n\nfunc Open(dsn string) {{ pgopen.Open(dsn) }}\n',
            "packages/daemon/internal/platform/pgopen/open.go": "package pgopen\n\nfunc Open(dsn string) {}\n"})

    def test_perturbation_after_a_replayed_test_imports_the_unrelated_package(self):
        # Control: see test_perturbation_with_no_earlier_edit.
        self.assertIs(True, self.perturb("the unrelated package imported by a replayed test", {
            STORE + "unrelated_test.go": f'package store\n\nimport "{DAEMON_MODULE}/internal/unrelated"\n\nvar _ = unrelated.Unrelated\n'}))


# A stand-in for go: it runs the real go (REAL_GO) and hands the output of its package listings on whole
# or in part (FAKE_GO).
FAKE_GO = """import json, os, subprocess, sys
result = subprocess.run([os.environ["REAL_GO"], *sys.argv[1:]], stdout=subprocess.PIPE)
out, mode = result.stdout, os.environ.get("FAKE_GO", "real")
if sys.argv[1:2] == ["list"] and "-deps" in sys.argv and mode != "real":
    if mode == "failed":
        sys.exit(1)
    if mode == "failed with a command":
        sys.stderr.write("go: failed\\n::error::planted\\n")
        sys.exit(1)
    if mode == "empty":
        out = b""
    elif mode == "truncated":
        out = out[: len(out) // 2]
    elif mode in ("record dropped", "dependency dropped"):
        # Each package of the root record, or pg, which only other packages name, in their Deps.
        if mode == "record dropped":
            kept = lambda path: "/internal/record" not in path
        else:
            kept = lambda path: not path.endswith("/internal/platform/pg")
        decoder, text, packages, position = json.JSONDecoder(), out.decode(), [], 0
        while position < len(text.rstrip()):
            package, end = decoder.raw_decode(text, position + len(text[position:]) - len(text[position:].lstrip()))
            if kept(package["ImportPath"]):
                packages.append(json.dumps(package))
            position = end
        out = "\\n".join(packages).encode()
sys.stdout.buffer.write(out)
sys.exit(result.returncode)
"""


if __name__ == "__main__":
    unittest.main()

"""bazel/casecap/prune_stale.py, run as its stale Go row error prints it, in a repository of fixtures."""

import os
import re
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock
from pathlib import Path
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
# The Bazel target names the built Go census by its runfiles path; the tool runs it from the
# fixture's directory, so the path is made absolute. Without it, the tool runs `go run` on its source.
if os.environ.get("LEGION_CASECAP_CENSUS") and not os.path.isabs(os.environ["LEGION_CASECAP_CENSUS"]):
    os.environ["LEGION_CASECAP_CENSUS"] = str(HERE.parents[1] / os.environ["LEGION_CASECAP_CENSUS"])
TABLE = "bazel/test-case-exceptions.tsv"
HEADER = "public_target\trunner\tcase_id\tcap_seconds\tfrom\n"
ROWS = (
    '//a:test\tgo\t["TestGone"]\t300\t-\n'
    '//a:test\tgo\t["TestKept"]\t300\t-\n'
    '//a:web\tbun\t["a/x.test.ts","TestGone"]\t300\t-\n'
    '//b:test\tgo\t["TestB"]\t900\t-\n'
    '//b:test\tgo\t["TestBGone"]\t900\t["//c:test","go",["TestC"]]\n'
)
FRAGMENTS = {
    "bazel/casecap/fragments/a/test.tsv": '["TestGone"]\t300\n["TestKept"]\t300\n',
    "bazel/casecap/fragments/a/web.tsv": '["a/x.test.ts","TestGone"]\t300\n',
    "bazel/casecap/fragments/b/test.tsv": '["TestB"]\t900\n["TestBGone"]\t900\n',
}
# The fixtures are one Go module, so the pinned go test can build their packages.
GO_MOD = "module example.com/fixture\n\ngo 1.22\n"
ALIAS = 'package a\n\nimport "testing"\n\ntype T = testing.T\n'
BARE_GONE = "package a\n\nfunc TestGone(t *T) {}\n"
ONLY_B_GONE = 'removed //b:test go ["TestBGone"]\nremoved 1 stale Go rows of 1 targets\n'


def go_file(package, names, extra=""):
    return (
        f'package {package}\n\nimport "testing"\n\n'
        + "".join(f"func {name}(t *testing.T) {{}}\n" for name in names)
        + extra
    )


def repository(root, files):
    """A repository at root that commits files and holds the tool, the inventory's parser that it
    imports, and the census, where they run."""
    for path, text in files.items():
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        (root / path).write_text(text, encoding="utf-8")
    subprocess.run(["git", "init", "-q", root], check=True)
    subprocess.run(["git", "-C", root, "add", "--", *files], check=True)
    subprocess.run(
        ["git", "-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
         "commit", "-qm", "fixture"],
        check=True,
    )
    for source in (
        "casecap/prune_stale.py", "casecap/graph.py", "casecap/census/main.go",
        "bazel_patterns.py", "ratchet_moves.py",
    ):
        (root / "bazel" / source).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(HERE.parent / source, root / "bazel" / source)


def native_cases(root, package, *flags):
    """The cases that the pinned go test lists in a package of the fixture, or None where it cannot
    build the package's test binary: the toolchain's own answer, which the census must agree with."""
    result = subprocess.run(
        ["go", "test", "-list", ".", *flags], cwd=root / package, capture_output=True, text=True,
        check=False, env={**os.environ, "GOWORK": "off", "CGO_ENABLED": "0"},
    )
    if result.returncode != 0:
        if "[build failed]" not in result.stdout + result.stderr:
            raise AssertionError(f"go test -list {package} failed before it built: {result.stdout}{result.stderr}")
        return None
    return sorted(line for line in result.stdout.splitlines() if re.fullmatch(r"(Test|Fuzz|Example)\w*", line))


def snapshot(root):
    return {path: (root / path).read_bytes() for path in (TABLE, *FRAGMENTS)}


def prune(root, cwd=None, env=None):
    """The printed command at the root, or the script by its path from another directory."""
    argv = ["python3", "bazel/casecap/prune_stale.py"] if cwd is None else [
        "python3", str(root / "bazel/casecap/prune_stale.py"),
    ]
    return subprocess.run(argv, cwd=cwd or root, capture_output=True, text=True, check=False, env=env)


def fixture(root, tests=None, rows=ROWS, fragments=None):
    files = {
        "go.mod": GO_MOD,
        "a/a_test.go": go_file("a", ["TestKept"]),
        "b/b_test.go": go_file("b", ["TestB"]),
        TABLE: HEADER + rows,
        **FRAGMENTS,
    }
    files.update(tests or {})
    files.update(fragments or {})
    repository(root, files)


class PruneStaleTests(unittest.TestCase):
    def assert_refused(self, root, before, *needles, env=None):
        result = prune(root, env=env)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        for needle in (*needles, "changed nothing"):
            self.assertIn(needle, result.stderr)
        self.assertEqual(snapshot(root), before)

    def test_removes_each_go_row_whose_case_no_tracked_test_file_declares_and_its_fragment_line(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root)
            result = prune(root, cwd=root / "a")
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(
                (root / TABLE).read_text(),
                HEADER
                + '//a:test\tgo\t["TestKept"]\t300\t-\n'
                + '//a:web\tbun\t["a/x.test.ts","TestGone"]\t300\t-\n'
                + '//b:test\tgo\t["TestB"]\t900\t-\n',
            )
            self.assertEqual((root / "bazel/casecap/fragments/a/test.tsv").read_text(), '["TestKept"]\t300\n')
            self.assertEqual(
                (root / "bazel/casecap/fragments/a/web.tsv").read_text(),
                FRAGMENTS["bazel/casecap/fragments/a/web.tsv"],
            )
            self.assertEqual((root / "bazel/casecap/fragments/b/test.tsv").read_text(), '["TestB"]\t900\n')
            self.assertEqual(
                result.stdout,
                'removed //a:test go ["TestGone"]\nremoved //b:test go ["TestBGone"]\n'
                "removed 2 stale Go rows of 2 targets\n",
            )

    def test_a_case_is_a_declaration_the_go_parser_reads_not_a_line_of_a_string(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            # TestGone appears only in a raw string. A comment stands between func and TestKept, and
            # the file imports testing by a raw string under another name.
            source = (
                "package a\n\nimport tt `testing`\n\nfunc /* note */ TestKept(t *tt.T) {}\n\n"
                "const text = `\nfunc TestGone(t *testing.T) {}\n`\n"
            )
            fixture(root, tests={
                "a/a_test.go": source,
                "b/b_test.go": go_file("b", ["TestB", "TestBGone"]),
            })
            result = prune(root)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(result.stdout, 'removed //a:test go ["TestGone"]\nremoved 1 stale Go rows of 1 targets\n')
            self.assertEqual((root / "bazel/casecap/fragments/a/test.tsv").read_text(), '["TestKept"]\t300\n')

    def test_a_case_of_a_file_behind_a_build_constraint_is_declared(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, tests={"b/tagged_test.go": "//go:build never\n\n" + go_file("b", ["TestBGone"])}, rows=(
                '//a:test\tgo\t["TestKept"]\t300\t-\n//b:test\tgo\t["TestB"]\t900\t-\n'
                '//b:test\tgo\t["TestBGone"]\t900\t-\n'
            ))
            before = snapshot(root)
            result = prune(root)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(result.stdout, "no stale Go rows\n")
            self.assertEqual(snapshot(root), before)

    def test_a_case_that_go_test_runs_is_declared(self):
        # go test runs a func with an empty result list or a parameter of a local alias of testing.T,
        # though the pinned rules_go test main does not, and some capped targets build their binary
        # with go test -c. A func that returns a value is a case of neither.
        for signature, removed in (
            ("(t *testing.T) () {}", []),
            ("(t *T) {}\n\ntype T = testing.T", []),
            ("(t *testing.T) int { return 0 }", ['//a:test go ["TestGone"]']),
        ):
            with self.subTest(signature=signature), TemporaryDirectory() as temp:
                root = Path(temp)
                fixture(root, tests={
                    "a/a_test.go": go_file("a", ["TestKept"], f"\nfunc TestGone{signature}\n"),
                })
                result = prune(root)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                removed_lines = [*removed, '//b:test go ["TestBGone"]']
                self.assertEqual(
                    result.stdout,
                    "".join(f"removed {line}\n" for line in removed_lines)
                    + f"removed {len(removed_lines)} stale Go rows of {len(removed_lines)} targets\n",
                )

    def test_a_bare_T_is_a_case_only_where_it_names_testing_T(self):
        # go test takes a parameter *T with no qualifier, then fails to build the package unless T is
        # testing.T: under a dot import of testing, or by a type alias of the package.
        kept, removed = [], ['//a:test go ["TestGone"]']
        for name, tests, gone in (
            ("a struct of the file", {"a/a_test.go": go_file("a", ["TestKept"], "\ntype T struct{}\n\nfunc TestGone(t *T) {}\n")}, removed),
            ("a defined type, not an alias", {"a/a_test.go": go_file("a", ["TestKept"], "\ntype T testing.T\n\nfunc TestGone(t *T) {}\n")}, removed),
            ("an alias in a file of the package that is no test file", {
                "a/a.go": 'package a\n\nimport "testing"\n\ntype T = testing.T\n',
                "a/a_test.go": go_file("a", ["TestKept"], "\nfunc TestGone(t *T) {}\n"),
            }, kept),
            ("an alias in another test file of the package", {
                "a/alias_test.go": 'package a\n\nimport tt "testing"\n\ntype T = tt.T\n',
                "a/a_test.go": go_file("a", ["TestKept"], "\nfunc TestGone(t *T) {}\n"),
            }, kept),
            ("an alias of an alias", {
                "a/a_test.go": go_file("a", ["TestKept"], "\ntype T = U\n\ntype U = testing.T\n\nfunc TestGone(t *T) {}\n"),
            }, kept),
            ("a dot import", {
                "a/a_test.go": 'package a\n\nimport . "testing"\n\nfunc TestKept(t *T) {}\n\nfunc TestGone(t *T) {}\n',
            }, kept),
            ("an alias of the package under test, not of the external test package", {
                "a/a.go": 'package a\n\nimport "testing"\n\ntype T = testing.T\n',
                "a/a_test.go": go_file("a", ["TestKept"]),
                "a/x_test.go": "package a_test\n\nfunc TestGone(t *T) {}\n",
            }, removed),
        ):
            with self.subTest(name), TemporaryDirectory() as temp:
                root = Path(temp)
                fixture(root, tests=tests)
                # go test lists TestGone exactly where the row stays.
                self.assertEqual("TestGone" in (native_cases(root, "a") or ()), not gone)
                result = prune(root)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                removed_lines = [*gone, '//b:test go ["TestBGone"]']
                self.assertEqual(
                    result.stdout,
                    "".join(f"removed {line}\n" for line in removed_lines)
                    + f"removed {len(removed_lines)} stale Go rows of {len(removed_lines)} targets\n",
                )

    def test_an_alias_that_a_build_tag_selects_names_testing_T_in_either_file_order(self):
        # Under rigalias T is testing.T, and without it T is int and TestGone's file is left out. The
        # alias of another build configuration cannot hide the one of TestGone's.
        for good, other in (("aa_good.go", "zz_other.go"), ("zz_good.go", "aa_other.go")):
            with self.subTest(good=good), TemporaryDirectory() as temp:
                root = Path(temp)
                fixture(root, tests={
                    "a/extra_test.go": "//go:build rigalias\n\n" + BARE_GONE,
                    f"a/{good}": "//go:build rigalias\n\n" + ALIAS,
                    f"a/{other}": "//go:build !rigalias\n\npackage a\n\ntype T = int\n",
                })
                self.assertEqual(native_cases(root, "a", "-tags", "rigalias"), ["TestGone", "TestKept"])
                self.assertEqual(native_cases(root, "a"), ["TestKept"])
                result = prune(root)
                self.assertEqual((result.returncode, result.stdout), (0, ONLY_B_GONE), result.stderr)
                self.assertEqual(
                    (root / "bazel/casecap/fragments/a/test.tsv").read_text(),
                    FRAGMENTS["bazel/casecap/fragments/a/test.tsv"],
                )

    def test_an_alias_of_another_packages_alias_names_testing_T(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, tests={
                "a/alias.go": 'package a\n\nimport "example.com/fixture/helper"\n\ntype T = helper.Alias\n',
                "a/gone_test.go": BARE_GONE,
                "helper/helper.go": 'package helper\n\nimport "testing"\n\ntype Alias = testing.T\n',
            })
            self.assertEqual(native_cases(root, "a"), ["TestGone", "TestKept"])
            result = prune(root)
            self.assertEqual((result.returncode, result.stdout), (0, ONLY_B_GONE), result.stderr)
            self.assertEqual(
                (root / "bazel/casecap/fragments/a/test.tsv").read_text(),
                FRAGMENTS["bazel/casecap/fragments/a/test.tsv"],
            )

    def test_refuses_when_a_go_file_beside_a_bare_T_is_outside_the_sparse_checkout(self):
        # a/types.go holds the alias that makes TestGone a case; a sparse checkout leaves it out.
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, tests={"a/types.go": ALIAS, "a/gone_test.go": BARE_GONE})
            self.assertEqual(native_cases(root, "a"), ["TestGone", "TestKept"])
            subprocess.run(["git", "-C", root, "update-index", "--skip-worktree", "--", "a/types.go"], check=True)
            (root / "a/types.go").unlink()
            self.assert_refused(root, snapshot(root), "UNKNOWN", "a/types.go", "outside the sparse checkout")

    def test_a_go_file_that_go_build_ignores_is_not_read(self):
        # go build skips a file whose name starts with _ or a dot, whatever it holds.
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, tests={"a/types.go": ALIAS, "a/gone_test.go": BARE_GONE})
            for name in ("_scratch.go", ".scratch.go"):
                (root / "a" / name).write_text("package a\n\nfunc (\n")
            self.assertEqual(native_cases(root, "a"), ["TestGone", "TestKept"])
            result = prune(root)
            self.assertEqual((result.returncode, result.stdout), (0, ONLY_B_GONE), result.stderr)

    def test_refuses_when_a_go_file_beside_a_bare_T_does_not_parse(self):
        # go build reads scratch.go, so it could hold the alias: no case of the package is known.
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, tests={"a/types.go": ALIAS, "a/gone_test.go": BARE_GONE})
            (root / "a/scratch.go").write_text("package a\n\nfunc (\n")
            self.assertIsNone(native_cases(root, "a"))
            self.assert_refused(root, snapshot(root), "UNKNOWN", "a/scratch.go")

    def test_keeps_a_bun_row_whose_title_holds_a_line_break_other_than_a_line_feed(self):
        # The inventory splits the table at line feeds alone, and its JSON leaves U+0085 as it is.
        title = '["a/x.test.ts","Gone\u0085next"]'
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(
                root,
                rows=ROWS.replace('["a/x.test.ts","TestGone"]', title),
                fragments={"bazel/casecap/fragments/a/web.tsv": f"{title}\t300\n"},
            )
            result = prune(root)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(
                (root / TABLE).read_bytes().decode(),
                HEADER
                + '//a:test\tgo\t["TestKept"]\t300\t-\n'
                + f"//a:web\tbun\t{title}\t300\t-\n"
                + '//b:test\tgo\t["TestB"]\t900\t-\n',
            )
            self.assertEqual(
                (root / "bazel/casecap/fragments/a/web.tsv").read_bytes().decode(), f"{title}\t300\n",
            )

    def test_refuses_a_table_that_the_inventorys_parser_rejects(self):
        # Each table and its fragments agree, so only the inventory's rules for a row refuse them.
        head = '//a:test\tgo\t["TestGone"]\t300\t-\n'
        tail = ROWS.removeprefix(head + '//a:test\tgo\t["TestKept"]\t300\t-\n')
        for name, cases, needle in (
            ("an empty Go identity", ['["TestKept"]', "[]"], "Go identity must name one top-level case"),
            ("a Go subtest", ['["TestKept","sub"]', '["TestKept"]'], "Go identity must name one top-level case"),
            ("unsorted rows", ['["TestKept"]', '["TestA"]'], "duplicate or unsorted exception"),
        ):
            with self.subTest(name=name), TemporaryDirectory() as temp:
                root = Path(temp)
                fixture(
                    root,
                    rows=head + "".join(f"//a:test\tgo\t{case}\t300\t-\n" for case in cases) + tail,
                    fragments={"bazel/casecap/fragments/a/test.tsv": "".join(
                        f"{case}\t300\n" for case in sorted(['["TestGone"]', *cases])
                    )},
                )
                self.assert_refused(root, snapshot(root), f"{TABLE}:", needle)

    def test_reads_the_working_tree_so_an_uncommitted_deletion_is_stale(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(
                root,
                rows='//b:test\tgo\t["TestB"]\t900\t-\n//b:test\tgo\t["TestKeep"]\t900\t-\n',
                fragments={"bazel/casecap/fragments/b/test.tsv": '["TestB"]\t900\n["TestKeep"]\t900\n'},
                tests={"b/b_test.go": go_file("b", ["TestB", "TestKeep"])},
            )
            # The change deletes TestB and has not committed yet.
            (root / "b/b_test.go").write_text(go_file("b", ["TestKeep"]))
            result = prune(root)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn('removed //b:test go ["TestB"]', result.stdout)
            self.assertEqual((root / TABLE).read_text(), HEADER + '//b:test\tgo\t["TestKeep"]\t900\t-\n')
            self.assertEqual((root / "bazel/casecap/fragments/b/test.tsv").read_text(), '["TestKeep"]\t900\n')

    def test_refuses_when_a_fragment_lacks_a_kept_rows_line(self):
        # A fragment that lacks only the stale rows' lines is the one a stopped run leaves: see
        # test_a_run_after_one_that_stopped_before_the_table_finishes.
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, fragments={"bazel/casecap/fragments/b/test.tsv": '["TestBGone"]\t900\n'})
            self.assert_refused(root, snapshot(root), "bazel/casecap/fragments/b/test.tsv: not the 2 lines")

    def test_refuses_when_a_fragment_holds_a_case_twice_in_place_of_another(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, fragments={
                "bazel/casecap/fragments/b/test.tsv": '["TestB"]\t900\n["TestB"]\t900\n',
            })
            self.assert_refused(root, snapshot(root), "bazel/casecap/fragments/b/test.tsv: not the 2 lines")

    def test_refuses_when_a_fragment_holds_a_line_that_is_no_row(self):
        for text in ('["TestGone"]\t300\n\n["TestKept"]\t300\n', '["TestGone"]\t300\n[TestKept]\t300\n'):
            with self.subTest(text=text), TemporaryDirectory() as temp:
                root = Path(temp)
                fixture(root, fragments={"bazel/casecap/fragments/a/test.tsv": text})
                self.assert_refused(root, snapshot(root), "bazel/casecap/fragments/a/test.tsv: not the 2 lines")

    def test_refuses_when_a_fragment_would_be_empty(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, tests={"b/b_test.go": go_file("b", ["TestOther"])})
            self.assert_refused(root, snapshot(root), "bazel/casecap/fragments/b/test.tsv", "would empty")

    def test_changes_nothing_when_a_later_file_cannot_be_written(self):
        # //a:test's fragment comes first, so a write in place would change it before the next fails.
        with self.subTest("a fragment that is not writable"), TemporaryDirectory() as temp:
            if os.geteuid() == 0:
                self.skipTest("root writes a file that is not writable")
            root = Path(temp)
            fixture(root)
            (root / "bazel/casecap/fragments/b/test.tsv").chmod(0o444)
            self.assert_refused(root, snapshot(root), "bazel/casecap/fragments/b/test.tsv: not writable")
            self.assertEqual(sorted(path.name for path in (root / "bazel/casecap/fragments/a").iterdir()),
                             ["test.tsv", "web.tsv"])
        with self.subTest("a fragment whose new text cannot be written beside it"), TemporaryDirectory() as temp:
            if os.geteuid() == 0:
                self.skipTest("root writes in a directory that is not writable")
            root = Path(temp)
            fixture(root)
            # The fragment can be written, but no new file can be made beside it.
            directory = root / "bazel/casecap/fragments/b"
            directory.chmod(0o555)
            try:
                self.assert_refused(root, snapshot(root), "bazel/casecap/fragments/b/test.tsv: cannot write it")
            finally:
                directory.chmod(0o755)
            self.assertEqual(sorted(path.name for path in directory.iterdir()), ["test.tsv"])
            self.assertEqual(sorted(path.name for path in (root / "bazel/casecap/fragments/a").iterdir()),
                             ["test.tsv", "web.tsv"])

    def test_changes_nothing_when_a_replacement_fails(self):
        # The fault replaces no file of //b:test, after the command replaced //a:test's fragment.
        hook = (
            "import os\n_replace = os.replace\n\n\n"
            "def replace(source, target, *args, **kwargs):\n"
            "    if str(target).endswith('fragments/b/test.tsv'):\n"
            "        raise PermissionError(13, 'injected fault', str(target))\n"
            "    return _replace(source, target, *args, **kwargs)\n\n\n"
            "os.replace = replace\n"
        )
        with TemporaryDirectory() as temp, TemporaryDirectory() as hooks:
            Path(hooks, "sitecustomize.py").write_text(hook)
            root = Path(temp)
            fixture(root)
            self.assert_refused(
                root, snapshot(root), "bazel/casecap/fragments/b/test.tsv: cannot replace it", "injected fault",
                env={**os.environ, "PYTHONPATH": hooks},
            )
            for directory, names in (("a", ["test.tsv", "web.tsv"]), ("b", ["test.tsv"])):
                self.assertEqual(
                    sorted(path.name for path in (root / "bazel/casecap/fragments" / directory).iterdir()), names,
                )

    def test_keeps_and_names_each_old_text_that_cannot_go_back(self):
        # The table's replacement fails after both fragments were replaced, and so does the first
        # fragment's restoration; the second fragment still goes back.
        hook = (
            "import os\n_replace = os.replace\n_calls = {}\n\n\n"
            "def replace(source, target, *args, **kwargs):\n"
            "    name = str(target)\n"
            "    _calls[name] = _calls.get(name, 0) + 1\n"
            "    if name.endswith('bazel/test-case-exceptions.tsv') or (\n"
            "        name.endswith('fragments/a/test.tsv') and _calls[name] == 2\n"
            "    ):\n"
            "        raise PermissionError(13, 'injected fault', name)\n"
            "    return _replace(source, target, *args, **kwargs)\n\n\n"
            "os.replace = replace\n"
        )
        with TemporaryDirectory() as temp, TemporaryDirectory() as hooks:
            Path(hooks, "sitecustomize.py").write_text(hook)
            root = Path(temp)
            fixture(root)
            before = snapshot(root)
            result = prune(root, env={**os.environ, "PYTHONPATH": hooks})
            self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
            for needle in (f"{TABLE}: cannot replace it", "injected fault", "run python3 bazel/casecap/prune_stale.py again"):
                self.assertIn(needle, result.stderr)
            kept = re.search(r"bazel/casecap/fragments/a/test\.tsv[^;]*?kept as (\S+?)[;,]", result.stderr)
            self.assertIsNotNone(kept, result.stderr)
            self.assertEqual((root / kept[1]).read_bytes(), before["bazel/casecap/fragments/a/test.tsv"])
            self.assertEqual((root / TABLE).read_bytes(), before[TABLE])
            self.assertEqual(
                (root / "bazel/casecap/fragments/b/test.tsv").read_bytes(), before["bazel/casecap/fragments/b/test.tsv"],
            )
            self.assertEqual((root / "bazel/casecap/fragments/a/test.tsv").read_text(), '["TestKept"]\t300\n')
            # Without the fault, the next run finishes.
            result = prune(root)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual((root / "bazel/casecap/fragments/b/test.tsv").read_text(), '["TestB"]\t900\n')

    def test_prunes_the_fragment_of_a_target_whose_name_is_long(self):
        # A fragment's name can take up to 255 bytes; the names written beside it must still fit.
        name = "t" * 250
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(
                root,
                rows=f'//a:{name}\tgo\t["TestGone"]\t300\t-\n//a:{name}\tgo\t["TestKept"]\t300\t-\n',
                fragments={f"bazel/casecap/fragments/a/{name}.tsv": '["TestGone"]\t300\n["TestKept"]\t300\n'},
            )
            result = prune(root)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual((root / f"bazel/casecap/fragments/a/{name}.tsv").read_text(), '["TestKept"]\t300\n')
            self.assertEqual(sorted(path.name for path in (root / "bazel/casecap/fragments/a").iterdir()),
                             sorted([f"{name}.tsv", "test.tsv", "web.tsv"]))

    def test_refuses_when_a_tracked_test_file_is_outside_the_sparse_checkout(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, tests={"b/b_test.go": go_file("b", ["TestB", "TestBGone"])})
            subprocess.run(["git", "-C", root, "update-index", "--skip-worktree", "--", "b/b_test.go"], check=True)
            (root / "b/b_test.go").unlink()
            self.assert_refused(root, snapshot(root), "UNKNOWN", "outside the sparse checkout", "b/b_test.go")

    def test_the_census_runs_by_an_absolute_path_from_any_directory(self):
        # The check at the change base runs the census in a directory of copies, so a root or a
        # census binary named relative to this directory must still find the census there.
        from casecap import prune_stale

        for binary, position in (("", 2), ("relative/census", 0)):
            with self.subTest(binary=binary), TemporaryDirectory() as temp, \
                    mock.patch.dict(os.environ, {"LEGION_CASECAP_CENSUS": binary}), \
                    mock.patch.object(prune_stale.subprocess, "run") as run:
                run.return_value = subprocess.CompletedProcess([], 0, b"", b"")
                prune_stale.run_census(Path("."), ["-declared"], b"", cwd=temp)
                command = run.call_args.args[0]
                self.assertTrue(os.path.isabs(command[position]), command)

    def test_a_run_after_one_that_stopped_before_the_table_finishes(self):
        # A run replaced //a:test's fragment and stopped before it replaced the table.
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, fragments={"bazel/casecap/fragments/a/test.tsv": '["TestKept"]\t300\n'})
            result = prune(root)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(
                (root / TABLE).read_text(),
                HEADER
                + '//a:test\tgo\t["TestKept"]\t300\t-\n'
                + '//a:web\tbun\t["a/x.test.ts","TestGone"]\t300\t-\n'
                + '//b:test\tgo\t["TestB"]\t900\t-\n',
            )
            self.assertEqual((root / "bazel/casecap/fragments/a/test.tsv").read_text(), '["TestKept"]\t300\n')
            self.assertEqual((root / "bazel/casecap/fragments/b/test.tsv").read_text(), '["TestB"]\t900\n')

    def test_refuses_a_fragment_that_is_a_symbolic_link(self):
        with TemporaryDirectory() as temp, tempfile.NamedTemporaryFile("w", suffix=".tsv") as outside:
            root = Path(temp)
            fixture(root)
            outside.write(FRAGMENTS["bazel/casecap/fragments/b/test.tsv"])
            outside.flush()
            link = root / "bazel/casecap/fragments/b/test.tsv"
            link.unlink()
            link.symlink_to(outside.name)
            self.assert_refused(root, snapshot(root), "bazel/casecap/fragments/b/test.tsv", "symbolic link")
            self.assertEqual(Path(outside.name).read_text(), FRAGMENTS["bazel/casecap/fragments/b/test.tsv"])

    def test_refuses_a_fragment_whose_directory_is_a_symbolic_link(self):
        with TemporaryDirectory() as temp, TemporaryDirectory() as elsewhere:
            root = Path(temp)
            fixture(root)
            directory = root / "bazel/casecap/fragments/b"
            shutil.copytree(directory, Path(elsewhere, "b"))
            shutil.rmtree(directory)
            directory.symlink_to(Path(elsewhere, "b"))
            self.assert_refused(root, snapshot(root), "bazel/casecap/fragments/b is a symbolic link")
            self.assertEqual(
                Path(elsewhere, "b/test.tsv").read_text(), FRAGMENTS["bazel/casecap/fragments/b/test.tsv"],
            )

    def test_refuses_when_it_reads_no_declared_go_case(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root)
            subprocess.run(["git", "-C", root, "rm", "-q", "--", "a/a_test.go", "b/b_test.go"], check=True)
            self.assert_refused(root, snapshot(root), "UNKNOWN", "found no case")

    def test_refuses_when_a_test_file_does_not_parse(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, tests={"b/broken_test.go": "package b\n\nfunc TestBGone(t *testing.T) {\n"})
            self.assert_refused(root, snapshot(root), "UNKNOWN", "broken_test.go")

    def test_a_table_without_stale_rows_is_left_as_it_is(self):
        with TemporaryDirectory() as temp:
            root = Path(temp)
            fixture(root, tests={
                "a/a_test.go": go_file("a", ["TestGone", "TestKept"]),
                "b/b_test.go": go_file("b", ["TestB", "TestBGone"]),
            })
            before = snapshot(root)
            result = prune(root)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(result.stdout, "no stale Go rows\n")
            self.assertEqual(snapshot(root), before)


if __name__ == "__main__":
    unittest.main()

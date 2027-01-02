#!/usr/bin/env python3
"""The rules that hold the Go test name lists of the Bazel targets current.

The Go test targets split a package's tests between them by name: a part (bazel/go/defs.bzl's
go_test_part) runs the tests its `-test.run` names, and its package's own `<dir>_test` skips
them (the alone rows, the plugin-pack tests, the store-form counts, the web fixture, the test
groups), or a plain part runs what the race build cannot run (the `!race` rows, the source
guards). The lists are written by hand, so a test that is
renamed, moved or added later would leave a list naming nothing, or would run in no target, and
stay green. This program holds the targets' lists, read from Bazel, to these rules, none of which
refuses a test that two targets run:

1. Each name of a part's `-test.run` is a test its package declares: a top-level Test, Fuzz or
   Example (TestMain apart) of a _test.go file that a linux/amd64 build compiles under some tag
   set of the listed packages' test files (go_build_tags.compiled_files), so a tagged part's names
   (the e2e rows) count. A slash-separated selector names its top-level test; the subtest names
   below it are not checked against the source. An alternative written as a pattern
   (`TestTable.*`) must match one. A target's args are tokenized as Bazel tokenizes them before
   its flags are read as Go reads them (target_args, read_args).
   So is each name a package's test_groups.bzl can give a group (TEST_GROUPS, group_names): its
   last group, which the package's own `<dir>_test` runs by skipping the others, is in no target's
   `-test.run` or `-test.skip`, so the args alone never show a name of it that no test declares.
   A `-test.run` of `^$` names no test: it is a benchmark part's (docs_bench_test), which runs
   its package's benchmarks once and no test, or a fuzz part's, and it must give a `-test.bench`
   or a `-test.fuzz`, since without one the target runs nothing. Each alternative of a target's
   `-test.bench`, up to its first `/` (top_levels), must match a Benchmark its package declares,
   as one of a `-test.run` must match a test (`.` matches each): go test runs no benchmark for a
   name that matches none, and passes.
   A `-test.fuzz` names one fuzz test, `^Name$` or `^(Name)$` with a name Go takes for one
   (fuzz_name, fuzz_test_name), that its binary registers once (fuzz_problem): Go fuzzes nothing,
   and passes, where the pattern matches no fuzz test, and fails without fuzzing where it matches
   two. A fuzz target gives no `-test.skip`: Python's re does not decide what Go's regexp skips.
   Its binary registers what rules_go's test main reads from the Go files that go list compiles
   under its gotags, local_test_tags and race setting (compiled_sources, built_as), of its srcs,
   through each filegroup, and of each go_library its embed holds (source_walk), its internal and
   external test package alike. The graph prints a select() as the values of all its branches, so
   the query that reads what a target runs (below) reads the binary, those rules and the
   config_settings they depend on with each select() kept too (fuzz_reach, fuzz_sources). A select()
   other than the control one of bazel/go/library.bzl, on a config_setting whose only setting is
   //bazel/control:library = the rule itself (control_default), a select() the build's settings
   decide in the binary's tags or race, a pure, msan, goos or goarch other than the listing's, a
   filegroup that gives an output group, a generated file, a rule other than a filegroup or
   go_library, a label no query can quote (quoted) or a query that gives no answer leaves the
   files unread, which is a problem of the target. A `-test.list` lists names and runs nothing, so
   no target gives one.
   Each level of a selector, below a slash too, is one this check reads (unread_filter), so no
   pattern stops the check.
2. Each test agentmodels_omp_test.go declares is a name of the plugin-pack part, whole and not by
   its subtests: that whole file is the plugin-pack part's.
3. A test only a plain run covers (race_impossible_tests_of: every test of a `//go:build !race`
   file, and every test whose own body reads raceEnabled) of a package a race target runs (a
   go_test with race = "on") is run by a plain target: one of the package with race not on that
   runs the package's tests with no -test.run (its `<dir>_test`, or a part that runs it whole),
   or a part of the package whose names match it whole, with no slash. A tagged wrapper runs only
   its tag's tests, so it covers none of these.
4. Each name of a target's `-test.skip` is a test its package declares, and all that it takes, a
   whole test or a subtest, is run by one other Go test target of the package by its `-test.run`
   and not excluded by its `-test.skip`, or by a model's Go test at the CI depth. So parts that
   each run a listed subtest do not cover a skip of the whole test, whose next subtest would run
   nowhere: the target skips the listed subtests. A subtest that the other target skips in turn
   needs a target of its own. A race target covers no test that only a plain run covers. Each
   model Go test's `run` must name declared tests too.
5. Each public `telemetry_containers_*_test` part reserves `resources:memory:1500` or more:
   a part whose store runs two ClickHouse replicas reserves more.
   When the package is present, the graph must contain at least one such public test, so an empty
   enumeration cannot pass.

The targets are every go_test, sh_test, service_test and timed_service_test, standalone
go_test_binary and by-hand sh_binary of //dispatch/..., //packages/... and //tools/...
(go_test_rules), read from the one answer every graph check reads (bazel_patterns.RuleGraph.load):
bazel/test-inventory.sh, which the ci job runs on each pull request and merge-bot staging push,
names through --rules FILE the answer its own graph checks read. Without --rules, or where FILE does
not exist yet, it asks Bazel for it. A go_test tagged ci-inner is the inner test of a wrapper
(bazel/go/defs.bzl, and packages/envoy/scripts/defs.bzl's two-build scenarios), which only the
wrapper's public test runs. A by-hand sh_binary owns the untagged binary its data holds too. Each
public entry point is read as its binary's package, race, gotags and sources with the effective
arguments it passes. A shell service test holds no inner Go test, so it is no target here either.

The graph prints a select() in a list as the values of all its branches, one after another, so the
args it shows give every word some build passes, but a flag of one branch can be hidden by a later
branch's. So each target whose args give a word that names a selector (gives_selector: a flag of
READ_FLAGS with one dash or two and any value, empty too, or a wrapper's --test or --tagged), and
each fuzz target, is read again by one more query, which keeps each select() (scoped_answer) and
which Bazel runs with --rules too. A select() the build's settings decide in its args, or in the
srcs, data, env, service or test by which it reaches its binary (GoTest.route, route_problem),
leaves this check unable to tell what it runs, and it checks no target of its package, as for a
Make variable in a target's args (make_variables), which Bazel expands from the build's settings.
A select() of //conditions:default alone, which Bazel makes of a plain value beside a select(), is
that value (conditional, unselected).

Two kinds of sh_test run several inner tests, and none of the rules above reads either as a target.
A leg of a Lean model names them in MODELS_DECLARED: check_model_leg holds that to the model
manifest, and the leg's Go tests to the case cap. A test of cmd/faultbinaries names them in its args:
check_fault_binaries wants each inner it holds there once. Both hold the package, race setting and
build_of of a planted fault's binary to those of the baseline it is compared with (check_fault_build), and
neither reads whether it holds the fault's patch.

One hole needs no rule here, since the targets cannot make it: a name an alone list holds that
another package declares too (each package's own target skips only its own list, not the
module's).

Usage: go_name_lists.py [--rules FILE] [--findings FILE]   (run from the repository's root)
BAZEL names the Bazel command to run (default: bazel). Prints each problem, and exits 1 on any.
--findings FILE writes the same problems framed by their lengths (write_findings), which a reader
takes back whole (read_findings) however a problem's own text reads.
"""

import ast
from functools import cache, partial
import io
import itertools
import json
import os
import re
import stat
import sys
import tokenize
import unicodedata
import zlib
from pathlib import Path
from typing import NamedTuple

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(Path(__file__).resolve().parent), str(REPO_ROOT / "bazel")]
import bazel_patterns  # noqa: E402
from bazel_patterns import LABEL_VARIABLE, bazel_args, flag_value, manifest_of, named_test_args, path_of  # noqa: E402
from go_build_tags import compiled, compiled_files  # noqa: E402



GOOS, GOARCH = "linux", "amd64"
PLUGIN_PACK_FILE = Path("packages/daemon/internal/daemon/agentmodels_omp_test.go")
PLUGIN_PACK_TARGET = "//packages/daemon/internal/daemon:daemon_plugin_pack_test"
TELEMETRY_PACKAGES = ("packages/envoy/internal/dispatch/telemetry", "dispatch/internal/telemetry")
TELEMETRY_MEMORY_MB = 1500
TELEMETRY_MEMORY_TAG = f"resources:memory:{TELEMETRY_MEMORY_MB}"
RESERVATION_TAG = "resources:memory:"

GO_TEST_FUNC = re.compile(r"^func ((?:Test|Fuzz|Example)(?:[^\Wa-z]\w*)?)\(", re.M)

GO_BENCHMARK_FUNC = re.compile(r"^func (Benchmark(?:[^\Wa-z]\w*)?)\(", re.M)
GO_BUILD_LINE = re.compile(r"^//go:build +(.+?) *$", re.M)
GO_TOP_FUNC = re.compile(r"^func\b", re.M)
GO_BRACE = re.compile(r"[{}]")
RACE_ENABLED = re.compile(r"\braceEnabled\b")
RACE_ENABLED_DECLARATION = re.compile(r"^const +raceEnabled\b|^\t*raceEnabled +=", re.M)




GO_NOT_CODE = re.compile(r"""//[^\n]*|/\*.*?(?:\*/|\Z)|"(?:[^"\\]|\\.?)*(?:"|\Z)|'(?:[^'\\]|\\.?)*(?:'|\Z)|`[^`]*(?:`|\Z)""",
                         re.S)
NOT_NEWLINE = re.compile(r"[^\n]")

problems: list[str] = []


RECORD = re.compile(rb"([0-9]{1,9}) ([0-9a-f]{8})\n")
HEADER = re.compile(rb"findings ([0-9]{1,9})\n")


def write_findings(path, found) -> None:
    """Write each problem of `found` to the file at `path`: a header naming how many problems
    follow, then each problem framed by its length and a check of its bytes, the count of its
    bytes, a space, the CRC-32 of them in hexadecimal, a line feed, those bytes, a line feed.

    No byte of a problem's own text can be read as the end of its record, so a problem holding a
    line feed, a carriage return, a NUL, a Unicode line separator or a count of its own stays one
    problem. A surrogate, which a file of bytes that are no UTF-8 text leaves in the text read
    from it, is written as its own bytes (surrogatepass) and read back as itself. The header lets
    a reader see a count that lies, and the CRC-32 of each record lets it see a changed byte that
    the counts still agree with: one digit of a length moved from one record to the next would
    otherwise leave the header's count, the record total and the file's length all right while
    two problems read as something else."""
    with open(path, "wb") as records:
        records.write(b"findings %d\n" % len(found))
        for problem in found:
            raw = problem.encode(errors="surrogatepass")
            records.write(b"%d %08x\n%s\n" % (len(raw), zlib.crc32(raw), raw))


def read_findings(path) -> list:
    """Each problem the framed file at `path` holds (write_findings), read back as it was written.

    The file is opened and read as a group file is (file_bytes), so a path this check cannot open
    or read, one a permission denies, a directory, a dangling symlink or a file removed before the
    open among them, is one refusal naming that path, and the inventory's other findings stand.

    The file says how many problems it holds, and each record says how many bytes it holds and
    what their CRC-32 is. All of it is checked: a header that is missing, a length this reader
    cannot read, a length whose bytes no line feed ends, a length the file cannot hold, bytes
    whose check does not match, and a run of records that is not the header's number. Each ends
    the reading with a refusal of its own naming the file, and the problems before it stand, so a
    changed byte anywhere gives back either what was written or a refusal, never another
    problem."""
    return read_spool(path)[0]


def read_spool(path) -> tuple:
    """(the problems the framed file at `path` holds, the warnings of reading it).

    A close that fails once every byte is read loses nothing, since the bytes are already in
    hand, so it is a warning naming the path rather than a refusal; a failure to open or read is
    a refusal, which read_findings gives back as the file's one problem."""
    raw, trouble = file_bytes(Path(path))
    if raw is None:
        return ([f"{path}: this check cannot read the findings of bazel/go/go_name_lists.py: {trouble}"], [])
    warnings = [] if trouble is None else [f"{path}: the findings of bazel/go/go_name_lists.py are read whole, and "
                                           f"{trouble}"]
    return (framed(raw, path), warnings)


def read_manifest(path) -> tuple:
    """(what the JSON file at `path` holds, why this check cannot read it or None, the warnings of
    reading it). The whole-file read behind it (read_manifest_text) reads the bytes once."""
    value, trouble, warnings, _text = read_manifest_text(path)
    return (value, trouble, warnings)


def read_manifest_text(path) -> tuple:
    """(what the JSON file at `path` holds, why this check cannot read it or None, the warnings of
    reading it, the text of its bytes or None). The value it gives is of the shape manifest_shape
    requires, with its workspaces a list of strings whichever of Bun's two forms the file writes,
    and the text is the file read once, for a caller that must give the same bytes to another check
    rather than let it read the file again.

    A manifest goes through the one opener (file_bytes), so a path this check cannot open or read,
    bytes that are no UTF-8 text, JSON it cannot parse and JSON of another shape each give no
    value and a reason naming the path, where json.loads(Path(path).read_text()) raised and ended
    the run. A close that fails once every byte is read loses none of them, so it is a warning."""
    raw, trouble = file_bytes(Path(path))
    if raw is None:
        return (None, f"{path}: this check cannot read it ({trouble})", [], None)
    warnings = [] if trouble is None else [f"{path}: it is read whole, and {trouble}"]
    text = raw.decode(errors="surrogateescape")
    try:
        readable = raw.decode()
    except UnicodeDecodeError as error:
        return (None, f"{path}: its bytes are no UTF-8 text ({error.reason})", warnings, text)
    data, wrong = manifest_of(path, readable)
    if wrong is not None:
        return (None, wrong, warnings, text)
    return (data, None, warnings, text)


class Manifests:
    """The one reader of every package.json a run needs: each path is opened, read and shaped
    once (read_manifest_text), and what it gave is kept, so every consumer takes the same answer
    and none opens a manifest itself.

    The invariant this holds up, with the rest of this program's readers: the single whole-run
    UNKNOWN is a graph query the inventory cannot ask or a root manifest it cannot read; every
    other failure is a reason naming its own path, with every other finding still reported; and
    no file is opened twice.

    `value(path)` is the validated manifest or None, `reason(path)` why it is None, `text(path)`
    the bytes as text or None, `rejected` the paths with no value, and `texts()` the text of every
    path this loader accepted, which a consumer that works on text takes whole. A path this loader
    was never asked for is read on the first ask and kept, so asking twice opens nothing twice."""

    def __init__(self):
        self.read = {}
        self.names = {}
        self.warnings = []

    def load(self, path):
        # Two spellings of one file, `./pkg/package.json` and `pkg/package.json` among them, are
        # one entry and one open: the key is the path the file system resolves (realpath), and
        # the name the caller gave is kept for the reason it reads.
        given = str(path)
        key = os.path.realpath(given)
        if key not in self.read:
            value, trouble, warnings, text = read_manifest_text(given)
            self.read[key] = (value, trouble, text)
            self.names[key] = given
            self.warnings += warnings
        return self.read[key]

    def value(self, path):
        return self.load(path)[0]

    def reason(self, path):
        return self.load(path)[1]

    def text(self, path):
        return self.load(path)[2]

    @property
    def rejected(self):
        return {self.names[key] for key, (value, _t, _x) in self.read.items() if value is None}

    def texts(self):
        return {self.names[key]: text for key, (value, _t, text) in self.read.items()
                if value is not None and text is not None}

    def workspace_manifests(self, root="package.json"):
        """Load the root and each workspace manifest it names, once each, and give their paths,
        one for each file: two spellings of one manifest, `./pkg` and `pkg` among a root's
        workspaces, give the one path this loader kept."""
        root_value = self.value(root)
        paths = [self.name(root)]
        for workspace in (root_value or {}).get("workspaces") or []:
            manifest = f"{workspace}/package.json"
            self.load(manifest)
            name = self.name(manifest)
            if name not in paths:
                paths.append(name)
        return paths

    def name(self, path):
        """The one name this loader keeps for the file at `path`, whatever spelling it is given."""
        self.load(path)
        return self.names[os.path.realpath(str(path))]


def logged(path) -> tuple:
    """(the bytes a run of this program wrote to `path` as its standard error, the problems of
    reading them, the warnings of reading them).

    The same rule as its findings: a path this check cannot open or read is one refusal naming it,
    and every finding already read still reports, where reading it with Path.read_bytes ended the
    whole run. A close that fails once the bytes are read loses none of them, so it is a warning
    naming the path."""
    raw, trouble = file_bytes(Path(path))
    if raw is None:
        return (b"", [f"{path}: this check cannot read what bazel/go/go_name_lists.py wrote to its standard "
                      f"error: {trouble}"], [])
    if trouble is None:
        return (raw, [], [])
    return (raw, [], [f"{path}: what bazel/go/go_name_lists.py wrote to its standard error is read whole, and "
                      f"{trouble}"])


def framed(raw: bytes, path) -> list:
    """Each problem the framed bytes `raw`, written by write_findings for the file at `path`,
    hold."""
    header = HEADER.match(raw)
    if header is None:
        shown = raw[:40].decode(errors="replace").replace("\x00", "?")
        return [f"{path}: this check cannot read the findings of bazel/go/go_name_lists.py: the file opens with "
                f"{shown!r}, which is no header of theirs, so none of them is read"]
    read, at, wanted = [], header.end(), int(header.group(1))
    while at < len(raw):
        record = RECORD.match(raw, at)
        if record is None:
            shown = raw[at:at + 40].decode(errors="replace").replace("\x00", "?")
            read.append(f"{path}: this check cannot read a record of bazel/go/go_name_lists.py: it opens with "
                        f"{shown!r}, which is no length and check, so the problems after it are unread")
            break
        start, length = record.end(), int(record.group(1))
        if start + length + 1 > len(raw) or raw[start + length:start + length + 1] != b"\n":
            read.append(f"{path}: this check cannot read a record of bazel/go/go_name_lists.py: it says {length} "
                        "bytes, which no line feed ends, so the problems after it are unread")
            break
        held = raw[start:start + length]
        if b"%08x" % zlib.crc32(held) != record.group(2):
            read.append(f"{path}: this check cannot read a record of bazel/go/go_name_lists.py: its {length} bytes "
                        f"do not match the check {record.group(2).decode()} written with them, so they are not what "
                        "the run wrote and the problems after them are unread")
            break
        try:
            read.append(held.decode(errors="surrogatepass"))
        except UnicodeDecodeError:
            read.append(f"{path}: this check cannot read a record of bazel/go/go_name_lists.py: its bytes match "
                        "their check but are no text this program writes, so the problems after them are unread")
            break
        at = start + length + 1
    else:
        if len(read) != wanted:
            read.append(f"{path}: the findings of bazel/go/go_name_lists.py read as {len(read)} problems, where "
                        f"their header names {wanted}, so the file is not what that run wrote")
        return read
    if len(read) - 1 > wanted:
        read.append(f"{path}: the findings of bazel/go/go_name_lists.py read as more records than the {wanted} of "
                    "their header")
    return read


def verdict(path, status: int) -> tuple:
    """(the problems of a run of this program, the warnings beside them), from the
    framed file it wrote and the status it exited with.

    The file is the result. A run that ends badly after writing a complete file, a run whose
    output it could not print among them, is a warning beside its problems, never a verdict of its
    own, and a file this check cannot open, read or frame is a refusal of that path, which fails
    the inventory beside everything else it found. Nothing here is UNKNOWN: only the inventory
    failing to run at all, a Bazel query it cannot ask among them, leaves the lists unchecked."""
    found, warnings = read_spool(path)
    if status not in (0, 1):
        warnings.append(f"bazel/go/go_name_lists.py exited {status}, where its findings file holds {len(found)} "
                        "problems: the exit is a warning, and the file is the result")
    return (found, warnings)


def emit(found, findings_file=None) -> None:
    """Write the framed file, then print each problem for a person to read. The file is written
    first and on its own, so a problem this output cannot print or cannot write, a surrogate of a
    file whose bytes are no UTF-8 text among them, costs a warning on standard error and no
    finding: the file holds every problem of the run whatever printing does."""
    if findings_file is not None:
        write_findings(findings_file, found)
    for problem in found:
        try:
            print(problem)
        except (UnicodeEncodeError, OSError) as error:
            print(f"go_name_lists.py: this output cannot print one problem ({error}); it stands in the findings "
                  "file", file=sys.stderr)


def field(problem: str) -> str:
    """`problem` as the inventory's finding fields can hold it: they are NUL-separated UTF-8, so a
    NUL of the problem's own text becomes a question mark and a surrogate, which bytes that are no
    UTF-8 text leave, becomes U+FFFD. The problem stays one finding; only those characters change."""
    return problem.encode(errors="replace").decode().replace("\x00", "?")


def go_code_only(text: str) -> str:
    """Blank comments, strings and rune literals, preserving offsets and newlines."""
    def blank(found):
        part = found.group()
        return NOT_NEWLINE.sub(" ", part) if "\n" in part else " " * len(part)

    return GO_NOT_CODE.sub(blank, text)


def tests_of(code: str) -> list:
    """(offset, name) of each test `code` (go_code_only) declares, TestMain apart."""
    return [(m.start(), m.group(1)) for m in GO_TEST_FUNC.finditer(code) if m.group(1) != "TestMain"]


def top_level_spans(code: str, path) -> list:
    """Each top-level function declaration of `code` as (start, end): its `func` and the `}` that
    closes its own body. A declaration whose braces never balance is a problem of the file."""
    starts = [m.start() for m in GO_TOP_FUNC.finditer(code)]
    spans = []
    for i, start in enumerate(starts):
        limit = starts[i + 1] if i + 1 < len(starts) else len(code)
        opened = code.find("{", start, limit)
        if opened < 0:
            continue
        depth = 0
        for brace in GO_BRACE.finditer(code, opened):
            depth += 1 if brace.group() == "{" else -1
            if depth == 0:
                spans.append((start, brace.start()))
                break
        else:
            raise ValueError(f"{path}:{code.count(chr(10), 0, start) + 1}: the braces of this top-level "
                             "declaration never balance, so its body cannot be read")
    return spans


def race_impossible_tests_of(path: Path) -> set:
    """The tests of one _test.go file that only a plain run covers: every test of a file tagged
    `!race`, `!race && testhooks` or `linux && !race && testhooks`, and every test whose own body
    reads raceEnabled. The constant's declaration, and a mention in a comment or a string, count
    for nothing. A `//go:build` that names race in another form, and a raceEnabled no top-level
    test encloses (a helper's, which a later test may be the one caller of), are problems of the file."""
    text = path.read_text(errors="replace")
    found = GO_BUILD_LINE.search(text)
    constraint = found.group(1) if found else ""
    if constraint in ("!race && testhooks", "linux && !race && testhooks"):
        constraint = "!race"
    if constraint not in ("", "race", "!race") and re.search(r"\brace\b", constraint):
        raise ValueError(f"{path}: `//go:build {constraint}` names race in a form this check does not read; "
                         "teach race_impossible_tests_of() the form, or the plain run loses the file's tests")
    if constraint != "!race" and not RACE_ENABLED.search(text):
        return set()
    code = go_code_only(text)
    tests = [] if constraint == "race" else tests_of(code)
    names = {name for _, name in tests} if constraint == "!race" else set()
    enclosing = dict(tests)
    spans = top_level_spans(code, path)
    declarations = [(m.start(), code.find("\n", m.start())) for m in RACE_ENABLED_DECLARATION.finditer(code)]
    for use in RACE_ENABLED.finditer(code):
        if any(start <= use.start() < (len(code) if end < 0 else end) for start, end in declarations):
            continue
        holder = next((start for start, end in spans if start <= use.start() <= end), None)
        if holder not in enclosing:
            raise ValueError(f"{path}:{code.count(chr(10), 0, use.start()) + 1}: raceEnabled is read where no "
                             "top-level test encloses it, so no test can be named as the one that runs smaller "
                             "under the detector; move the read into that test, or teach this check the idiom")
        names.add(enclosing[holder])
    return names


def module_of(directory: Path) -> Path:
    """The directory of the go.mod nearest above `directory`."""
    for candidate in [directory, *directory.parents]:
        if (candidate / "go.mod").is_file():
            return candidate
    raise ValueError(f"{directory} is in no Go module")


@cache
def file_test_names(path: Path) -> tuple[frozenset[str], frozenset[str]]:
    """(the test names, the benchmark names) the file at `path` declares, each file parsed once."""
    code = go_code_only(path.read_text(errors="replace"))
    return frozenset(name for _, name in tests_of(code)), frozenset(GO_BENCHMARK_FUNC.findall(code))


def declared_by_package(packages: set) -> tuple:
    """({package: frozenset of declared test names}, {package: frozenset of declared benchmark
    names}) for each package of `packages` (rules 1 and 4).

    `packages` are the packages that hold a name list (a target's -test.run, -test.skip or
    -test.bench, or a test_groups.bzl). Their test files are listed with `go list` under the tag
    sets those files need (go_build_tags.compiled_files), with CGO_ENABLED=1.
    """
    by_module: dict = {}
    for package in sorted(packages):
        directory = Path(package)
        if directory.is_dir():
            by_module.setdefault(module_of(directory), []).append(directory)
    built: set = set()
    for module, dirs in by_module.items():
        built |= compiled_files(module, GOOS, GOARCH, dirs, CGO_ENABLED="1")
    declared, benchmarks = {}, {}
    for package in sorted(packages):
        names, benches = set(), set()
        for path in sorted(Path(package).glob("*_test.go")):
            if str(path.resolve()) in built:
                tests, benchmarks_in_file = file_test_names(path)
                names.update(tests)
                benches.update(benchmarks_in_file)
        declared[package] = frozenset(names)
        benchmarks[package] = frozenset(benches)
    return declared, benchmarks


def built_tests(builds: set) -> dict:
    """{(package, gotags, race): frozenset of test names} for each build of `builds`: the tests of the
    package's _test.go files that `go list` lists under the build's gotags, and under the race tag too
    for a race build, as the race build sets it, with CGO_ENABLED=1. A test of a `//go:build !race`
    file is no test of a race build, a test of a file of another tag is none of an untagged build, and
    a test that a race file and a !race file both declare is one of each. The daemon Go Job
    (scripts/e2e/lib/daemon-go-job-envoy.py) reads it, and main does for the model manifest's Go tests."""
    listing = {build: (module_of(Path(build[0])), tuple(sorted({*build[1], *(("race",) if build[2] else ())})))
               for build in builds if Path(build[0]).is_dir()}
    dirs: dict = {}
    for (package, _, _), key in listing.items():
        dirs.setdefault(key, set()).add(Path(package))
    listed = {key: compiled(key[0], GOOS, GOARCH, list(key[1]), sorted(held), CGO_ENABLED="1")
              for key, held in dirs.items()}
    tests = {}
    for build in builds:
        names = set()
        for path in sorted(Path(build[0]).glob("*_test.go")) if build in listing else ():
            resolved = str(path.resolve())
            if resolved in listed[listing[build]]:
                names.update(file_test_names(path)[0])
        tests[build] = frozenset(names)
    return tests


TEST_GROUPS = "**/test_groups.bzl"
GROUP_NAME = re.compile(r"(?:Test|Fuzz|Example)\w*")
GROUP_LINE = re.compile(r'^\s*"((?:Test|Fuzz|Example)\w*)",\s*$')


class Unsupported(Exception):
    """A construct of a test_groups.bzl this reader does not read."""


def group_value(node):
    """The value of a group expression `node`: a string literal, a list or tuple of such values, or
    an addition of string literals. Unsupported for every other expression, since Starlark and
    Python give some of them different values (`type([])`, `True == 1`), and this reader evaluates
    neither language: a group it cannot read is refused, never guessed."""
    if isinstance(node, ast.Constant) and isinstance(node.value, str):
        return node.value
    if isinstance(node, (ast.List, ast.Tuple)):
        return [group_value(item) for item in node.elts]
    if isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add):
        # Read a chain of additions along its left spine, so a concatenation of any length costs
        # one call of this reader for each of its parts.
        parts, walk = [], node
        while isinstance(walk, ast.BinOp) and isinstance(walk.op, ast.Add):
            parts.append(walk.right)
            walk = walk.left
        parts.append(walk)
        held = [group_value(part) for part in reversed(parts)]
        if all(isinstance(part, str) for part in held):
            return "".join(held)
        raise Unsupported(f"an addition of line {node.lineno} that is no addition of strings")
    raise Unsupported(f"the expression {ast.unparse(node)}")


def literal_default(node) -> bool:
    """Whether `node` is a literal a def can take as a parameter default without evaluating
    anything: a string, number, boolean or None, or a list or tuple of such literals. Starlark
    evaluates a default where the def stands, even for a function nothing calls, so a default of
    any other shape could change a group."""
    if isinstance(node, ast.Constant):
        return isinstance(node.value, (str, int, float, bool)) or node.value is None
    return isinstance(node, (ast.List, ast.Tuple)) and all(literal_default(item) for item in node.elts)


def load_calls(text: str) -> list:
    """(line, the tokens of its arguments, the span it covers) for each load() that starts a
    top-level statement. Python's grammar takes no positional argument after a keyword one, which
    Starlark's load() does, so a load() is read from its tokens and left out of what Python parses."""
    starts, offset = [], 0
    for line in text.splitlines(keepends=True):
        starts.append(offset)
        offset += len(line)
    skipped = {tokenize.COMMENT, tokenize.NL, tokenize.NEWLINE, tokenize.INDENT, tokenize.DEDENT,
               tokenize.ENCODING}
    tokens = [token for token in tokenize.generate_tokens(io.StringIO(text).readline)
              if token.type not in skipped]
    calls, at = [], 0
    while at + 1 < len(tokens):
        token = tokens[at]
        if not (token.type == tokenize.NAME and token.string == "load" and token.start[1] == 0
                and tokens[at + 1].string == "("):
            at += 1
            continue
        depth, end = 0, at + 1
        while end < len(tokens):
            depth += tokens[end].string in ("(", "[", "{")
            if tokens[end].string in (")", "]", "}"):
                depth -= 1
                if depth == 0:
                    break
            end += 1
        if end == len(tokens):
            break
        calls.append((token.start[0], tokens[at + 2:end],
                      (starts[token.start[0] - 1] + token.start[1],
                       starts[tokens[end].start[0] - 1] + tokens[end].start[1] + 1)))
        at = end + 1
    return calls


def load_refusal(tokens) -> str | None:
    """Why Starlark refuses the load() whose argument tokens these are, or None where it takes it.
    Starlark's rule (its specification's load statement, and Bazel's parser): the first argument is
    a string label of the file to load, and every argument after it is either a string naming one
    of that file's symbols or a name bound to such a string, in any order. One trailing comma is
    allowed and an empty argument is not; a symbol that begins with an underscore is private and
    loads nowhere; a load() that names no symbol is an error; and an argument that is no string,
    a bytes or a number among them, is no load() argument."""
    arguments, held = [], []
    for token in tokens:
        if token.type == tokenize.OP and token.string == ",":
            arguments.append(held)
            held = []
        else:
            held.append(token)
    arguments.append(held)
    if arguments and not arguments[-1]:
        arguments.pop()
    if not arguments:
        return "it names no module to load"
    read = []
    for argument in arguments:
        if not argument:
            return "it holds an argument that is empty, between two commas"
        written = " ".join(token.string for token in argument)
        if len(argument) == 1 and argument[0].type == tokenize.STRING:
            name, source = None, argument[0].string
        elif (len(argument) == 3 and argument[0].type == tokenize.NAME and argument[1].string == "="
                and argument[2].type == tokenize.STRING):
            name, source = argument[0].string, argument[2].string
        else:
            return f"the argument {written} is no string and no name = string"
        try:
            value = ast.literal_eval(source)
        except (ValueError, SyntaxError, MemoryError, RecursionError):
            return f"the argument {written} is no string this check can read"
        if not isinstance(value, str):
            return f"the argument {written} is no string"
        read.append((name, value))
    label_name, label = read[0]
    if label_name is not None:
        return f"its first argument {label_name} = {label!r} is an alias, where the module's label stands"
    if not label.startswith(("//", "@", ":")):
        return f"its first argument {label!r} is no label"
    if len(read) == 1:
        return "it names no symbol to load"
    for _, value in read[1:]:
        if not value:
            return "a symbol is empty"
        if value.startswith("_"):
            return f"the symbol {value!r} is private, so it loads nowhere"
    return None





def strings_in(value) -> set:
    """Every string a list of `value` holds, at any depth; none of a bare string."""
    if not isinstance(value, list):
        return set()
    return {item for item in value if isinstance(item, str)}.union(*map(strings_in, value))


def group_names(path: Path) -> tuple:
    """((line, name) of each test name the test_groups.bzl at `path` gives a group, (line, the
    construct) of each statement this reader does not read).

    A name is counted where it stands as a string of the file, outside a docstring, where a line
    holds it alone as a group's line (GROUP_LINE), so a name written inside another string counts
    too, and where a top-level assignment's value (group_value) holds it, so a name two literals
    build counts. The file is never run, as Python or as Starlark.

    Four top-level forms are read, and no other: a docstring; a load() of the shape Starlark takes
    (load_calls, which reads each one from its tokens, and load_refusal); a def that carries no decorator and whose parameter defaults are literals
    (literal_default); and an assignment to plain names of a value this reader reads whole
    (group_value). Every other statement is refused with its file, line and construct, since a name
    it gives a group would otherwise go unchecked: an assignment to a subscript or an attribute, an
    augmented assignment, an annotated assignment, a loop, a conditional, a bare call, a pass, a
    decorator, a load() Starlark refuses, and a parameter default that is no literal, which
    Starlark evaluates where its def stands. The line reader (line_names) runs before any of this,
    and a failure of this reader, of Python's parser or of the file's own bytes becomes a refusal
    of its own (read_group_file, read_statement), so no input ends this check by raising and no
    refusal stands in for a name: the names a file's lines hold are reported whatever else it
    holds. Everything this check does with one file, the open, the stat, the read, the close and
    the decode of the bytes read, stands inside one guard, so an OSError from any of them, and a
    path that is no regular file, a directory, a dangling or looping symlink or a named pipe among
    them, is a refusal of that path (file_bytes) and no path raises: the other files' findings
    stand. A failure decides only what is still unread, so a file whose open, stat or read fails
    is a refusal alone, and a file whose close fails keeps the names of the bytes already read,
    with the refusal beside them."""
    try:
        raw, refusal = file_bytes(path)
        refused = [(1, refusal)] if refusal else []
        if raw is None:
            return [], refused
        try:
            text = raw.decode()
        except UnicodeDecodeError as error:
            return sorted(line_names(raw.decode(errors="replace"))), refused + [
                (1, f"bytes this check cannot read as UTF-8 text ({error.reason})")]
    except OSError as error:
        return [], [(1, f"a path this check cannot read ({error.strerror or type(error).__name__})")]
    names = line_names(text)
    try:
        built, unread = read_group_file(text, path, {name for _, name in names})
    except Exception as error:
        return sorted(names), refused + [(1, f"a file this check cannot read ({type(error).__name__}: {error})")]
    return sorted(names | built), refused + unread


def file_bytes(path: Path) -> tuple:
    """(the bytes of the regular file at `path`, why this check refuses the path or None).

    A failure decides only what this check has not read yet. The open, the stat of the descriptor
    and the read come before the content, so a failure of one of them gives no bytes and the file
    is a refusal alone. The close comes after it, so a close that fails gives the bytes read and
    the refusal beside them, and the file's own names stand.

    It opens the path before it asks anything of it, and asks the descriptor it holds (os.fstat),
    so no answer about the path can go stale between the question and the read: a path replaced by
    a pipe after the look is still read as the file this descriptor holds, or refused. The open
    takes O_NONBLOCK, so a pipe that wins that race opens and is refused rather than holding the
    run. Each refusal names the path's shape or the system's own words."""
    try:
        descriptor = os.open(path, os.O_RDONLY | os.O_NONBLOCK)
    except OSError as error:
        return None, f"a path this check cannot open ({error.strerror or type(error).__name__})"
    read, refusal = [], None
    try:
        held = os.fstat(descriptor)
        if not stat.S_ISREG(held.st_mode):
            read = None
            refusal = "a path that is no regular file (a directory, a pipe, a socket or a device)"
        else:
            while piece := os.read(descriptor, 1 << 20):
                read.append(piece)
    except OSError as error:
        read = None
        refusal = f"a path this check cannot read ({error.strerror or type(error).__name__})"
    try:
        os.close(descriptor)
    except OSError as error:
        refusal = refusal or f"a path this check cannot close ({error.strerror or type(error).__name__})"
    return (None if read is None else b"".join(read)), refusal


def line_names(text: str) -> set:
    """(line, name) of each line that holds a test name alone as a group's line, as the line reader
    this check replaces read them. It runs before anything else reads the file, and no refusal
    below stands in for it, so a file this check cannot read still names each missing test."""
    return {(number, found.group(1)) for number, line in enumerate(text.splitlines(), 1)
            if (found := GROUP_LINE.match(line))}


def read_group_file(text: str, path: Path, literal: set) -> tuple:
    """(the names the statements of `text` give a group, (line, the construct) of each statement
    this reader does not read). `literal` are the names its lines already gave, which it does not
    name twice."""
    names, unread, rest = set(), [], text
    try:
        calls = load_calls(text)
    except (tokenize.TokenError, IndentationError, SyntaxError, ValueError):
        calls = []
    for line, tokens, (start, end) in calls:
        refusal = load_refusal(tokens)
        if refusal is not None:
            unread.append((line, f"the load() of line {line}, which Starlark refuses: {refusal}"))
        rest = rest[:start] + "".join(" " if letter != "\n" else "\n" for letter in rest[start:end]) + rest[end:]
    try:
        tree = ast.parse(rest, str(path))
    except SyntaxError as error:
        unread.append((error.lineno or 1, f"a statement Python's parser, whose grammar holds Starlark's, "
                                          f"cannot read ({error.msg})"))
        return names, unread
    docstrings = {id(node.body[0].value) for node in ast.walk(tree)
                  if isinstance(node, (ast.Module, ast.FunctionDef, ast.ClassDef)) and node.body
                  and isinstance(node.body[0], ast.Expr) and isinstance(node.body[0].value, ast.Constant)}
    names |= {(node.lineno, node.value) for node in ast.walk(tree)
              if isinstance(node, ast.Constant) and isinstance(node.value, str) and id(node) not in docstrings
              and GROUP_NAME.fullmatch(node.value)}
    literal = literal | {name for _, name in names}
    for statement in tree.body:
        try:
            names |= read_statement(statement, docstrings, literal, unread)
        except Exception as error:
            unread.append((statement.lineno, f"the statement of line {statement.lineno}, which this check cannot "
                                             f"read ({type(error).__name__})"))
    return names, unread


def read_statement(statement, docstrings: set, literal: set, unread: list) -> set:
    """The names the top-level `statement` gives a group, with each construct it holds that this
    reader does not read added to `unread`."""
    if isinstance(statement, ast.FunctionDef):
        unread += [(decorator.lineno, f"the decorator {ast.unparse(decorator)} of {statement.name}")
                   for decorator in statement.decorator_list]
        unread += [(default.lineno, f"the default {ast.unparse(default)} of {statement.name}")
                   for default in [*statement.args.defaults,
                                   *(given for given in statement.args.kw_defaults if given is not None)]
                   if not literal_default(default)]
        return set()
    if isinstance(statement, ast.Expr):
        if id(statement.value) not in docstrings:
            unread.append((statement.lineno, f"the statement {ast.unparse(statement)}"))
        return set()
    if not isinstance(statement, ast.Assign):
        unread.append((statement.lineno, f"the statement {ast.unparse(statement).splitlines()[0]}"))
        return set()
    outside = [target for target in statement.targets if not isinstance(target, ast.Name)]
    if outside:
        unread.append((statement.lineno,
                       f"the assignment to {', '.join(ast.unparse(target) for target in outside)}"))
        return set()
    try:
        value = group_value(statement.value)
    except Unsupported as error:
        unread.append((statement.lineno, str(error)))
        return set()
    built = strings_in(value) | ({value} if isinstance(value, str) else set())
    return {(statement.lineno, name) for name in built if GROUP_NAME.fullmatch(name) and name not in literal}






GO_TEST_KIND = re.compile(r"(?:(go|sh|service|timed_service)_test|go_test_binary|sh_binary|service_test_binary) rule")
GO_TEST_ROOTS = ("//dispatch/", "//packages/", "//packages:", "//tools/", "//tools:")


def load_graph(saved=None):
    """The graph the other graph checks read (bazel_patterns.RuleGraph.load, from the file `saved`
    names where bazel/test-inventory.sh shares one); a query that gives no answer ends the run."""
    try:
        return bazel_patterns.RuleGraph.load(saved)
    except bazel_patterns.QueryFailed as error:
        raise SystemExit(f"go_name_lists.py: {error}") from None


def go_test_rules(graph) -> dict:
    """{label: rule as the query prints it} for each Go test target (GO_TEST_KIND) of `graph`, the
    graph the other graph checks read (bazel_patterns.RuleGraph.load), not a query of its own:
    kind("(go|sh|service|timed_service)_test|go_test_binary|sh_binary|service_test_binary rule",
    //dispatch/... + //packages/... + //tools/...)."""
    return {name: {"name": name, "ruleClass": rule.kind, "attribute": list(rule.attrs.values())}
            for name, rule in graph.rules.items()
            if name.startswith(GO_TEST_ROOTS) and GO_TEST_KIND.search(f"{rule.kind} rule")}


FAULT_BINARIES = "//tools/models/cmd/faultbinaries:faultbinaries"
TEST2JSON = "//bazel/go:test2json"
FAULT_FLAGS = ["--test2json", f"$(rootpath {TEST2JSON})", "--import-path", "--run", "--baseline"]
GO_WRAPPER = "//bazel/go:wrapper.sh"
MODELS_RUN = ["bash", "tests/models/matrix-leg.sh", "run", "$${TEST_SRCDIR}/_main/$(rootpath //tools/models/cmd/models)"]
ROOT_PATH = re.compile(r"\$\(rootpath ([^)\s]+)\)")
RLOCATION_PATH = re.compile(r"\$\(rlocationpath ([^)\s]+)\)")
GO_IDENT = "[A-Za-z_][A-Za-z0-9_]*"
FAULT_RUN = re.compile(rf"\^(?:({GO_IDENT})|\(({GO_IDENT}(?:\|{GO_IDENT})*)\))\$")
fault_runs: list = []


class GoTest(NamedTuple):
    """A public Go test run: its binary's package, effective arguments, race setting, wrapper
    tag, gotags and sources, its srcs as the graph prints them. opt_in marks a by-hand entry point,
    and a target tagged ci-excluded: CI runs neither. A tagged wrapper runs only the tests its tag
    adds. binary is the label of the go_test or go_test_binary that builds it. route names each
    (rule, attribute) that decides what the target runs: its args, and the srcs, data, env, service
    and test by which a wrapper or a service reaches the binary (route_problem)."""

    package: str
    args: list
    race: bool
    tag: str | None
    gotags: tuple
    sources: tuple = ()
    opt_in: bool = False
    binary: str | None = None
    route: tuple = ()


def absolute(label: str, package: str) -> str:
    """A label written in a BUILD file of `package` (`:name`, `name`, `//p`, `//p:name`), as
    //p:name; another repository's label as written."""
    if label.startswith(("@//", "@@//")):
        label = label.lstrip("@")
    if label.startswith("@"):
        return label
    if label.startswith("//"):
        path, colon, name = label[2:].partition(":")
        return f"//{path}:{name if colon else path.rsplit('/', 1)[-1]}"
    return f"//{package}:{label.removeprefix(':')}"


def attributes_of(rule: dict) -> dict:
    return {a.get("name"): a for a in rule.get("attribute", [])}


def strings(attributes: dict, name: str) -> list:
    return attributes.get(name, {}).get("stringListValue", [])


def env_of(attributes: dict) -> dict:
    """A rule's env, a string dict, as streamed_jsonproto prints it."""
    return {entry.get("key"): entry.get("value", "") for entry in attributes.get("env", {}).get("stringDictValue", [])}


def check_model_inner(label, package, data, held, inners, rules, raw):
    """Precompiled model tests take their selection from the CI model manifest, and the gotags of the declared
    binary hold the tags that the declaration gives it. The declaration gives each field once, in small letters,
    as that of a leg does (declared_object), and a name in its faults is any text."""
    try:
        declaration = json.loads(raw, object_pairs_hook=declared_object)
        tags = declaration.get("tags")
        if not all(re.fullmatch("[a-z0-9_]+", name) for name in declaration):
            raise ValueError("a field of the declaration is not in small letters, digits and _ alone")
        if tags is not None and not (isinstance(tags, list) and all(isinstance(tag, str) for tag in tags)):
            raise ValueError("the declaration's tags are no list of strings")
    except (AttributeError, ValueError):
        problems.append(f"{label}: its MODELS_GO_TEST_BINARY cannot be read: it is an object that gives each field "
                        "once and in small letters, digits and _ alone, and its tags are a list of strings")
        return
    try:
        binary = LABEL_VARIABLE.fullmatch(declaration["binary"])
        converter = LABEL_VARIABLE.fullmatch(declaration["test2json"])
        model_package = (Path(declaration["module"]) / declaration["package"]).as_posix()
        model = declaration["model"]
        if (
            len(held) == 1 and binary and converter
            and absolute(binary.group(1), package) == held[0]
            and absolute(converter.group(1), package) in data
            and inners[held[0]].package == model_package
            and any(key == model and path == model_package and in_ci
                    for key, _, path, _, in_ci, _ in model_go_tests())
        ):
            missing = sorted(set(tags or ()) - set(build_of(attributes_of(rules[held[0]]))[0]))
            if missing:
                problems.append(f"{label}: MODELS_GO_TEST_BINARY gives {held[0]} the tags {', '.join(missing)}, "
                                "which its gotags do not hold")
            return
    except (KeyError, TypeError, ValueError):
        pass
    problems.append(f"{label}: MODELS_GO_TEST_BINARY does not name its held inner and converter "
                    "for a CI Go test in the model manifest")


def model_leg(label, attributes):
    """The <model>/<leg> that a test runs with the models command, exactly as lean_model_tests
    (//bazel/lean:defs.bzl) declares it, or None where the test runs anything else."""
    words, env = target_args(label, strings(attributes, "args")), env_of(attributes)
    if (strings(attributes, "srcs") == ["//bazel/tools:with-tools.sh"]
            and env.get("LEGION_WRAPPED_TEST") == "$(rlocationpath //bazel/sh:checkout.sh)"
            and "MODELS_GO_TEST_BINARY" not in env
            and words[:-6] in (["--"], ["--", "bash", "bazel/lean/expect-failure.sh"])
            and words[-6:-2] == MODELS_RUN and words[-1] == "ci"):
        return words[-2]
    return None


def declared_object(pairs):
    """An object of MODELS_DECLARED or MODELS_GO_TEST_BINARY, with each name once. The models command, which is
    Go, merges a field given twice and takes its name in any case, some letters outside ASCII included, and
    Bazel expands a $(rootpath ...) in a name. So check_model_leg and check_model_inner take a field of small
    letters, digits and _ alone: another spelling would give a binary or a tag that only the models command
    reads. What Bazel expands inside a value, such as a Make variable in an import path, is not read here."""
    held = dict(pairs)
    if len(held) != len(pairs):
        raise ValueError("an object of the declaration gives a name twice")
    return held


def check_model_leg(label, package, attributes, held, inners, rules):
    """A Lean model's leg test runs the binaries that MODELS_DECLARED names, and its data holds those of
    the whole model. So the declaration gives the Go tests that the model's ci legs and planted faults
    need, and each Go fault with its patch and go_test, as the model manifest does; the inner tests in
    data are exactly these; the binary of a Go test has the build tags that the manifest gives it, and that
    of a fault is held to that of its go_test (check_fault_build); the converter, which starts each binary,
    is TEST2JSON; and a leg that runs Go tests runs them under the case cap."""
    env, data = env_of(attributes), strings(attributes, "data")

    def labelled(text):
        return absolute(RLOCATION_PATH.fullmatch(text)[1], package)

    selected = model_leg(label, attributes)
    if selected is None:
        problems.append(f"{label}: sets MODELS_DECLARED and runs no leg of a model as lean_model_tests does, so "
                        "what it does with its inner tests cannot be read")
        return
    try:
        declaration = json.loads(env["MODELS_DECLARED"], object_pairs_hook=declared_object)
        for record in (declaration, *declaration["go_tests"].values(), *declaration["go_faults"].values()):
            if not all(re.fullmatch("[a-z0-9_]+", name) for name in record):
                raise ValueError("a field of the declaration is not in small letters, digits and _ alone")
        model, converter = declaration["model"], labelled(declaration["test2json"])
        binaries = {test: labelled(entry["binary"]) for test, entry in declaration["go_tests"].items()}
        faults = {fault: (entry["patch"], entry["baseline"]) for fault, entry in declaration["go_faults"].items()}
        outputs = {fault: labelled(entry["binary"]) for fault, entry in declaration["go_faults"].items()}
        copies = {fault: [labelled(copy) for copy in entry["files"].values()]
                  for fault, entry in declaration["go_faults"].items() if entry.get("files")}
        run = None
        if "MODELS_LEG_GO_RUN" in env:
            declared_run = json.loads(env["MODELS_LEG_GO_RUN"])
            run = (labelled(declared_run["binary"]), declared_run["run"].replace("$$", "$"))
    except (AttributeError, KeyError, TypeError, ValueError):
        problems.append(f"{label}: its MODELS_DECLARED or MODELS_LEG_GO_RUN cannot be read: they give each binary, the "
                        "converter and each patched copy as $(rlocationpath <label>), the form the models command finds "
                        "them by, each Go fault its patch and baseline, and each field once, in small letters, digits "
                        "and _ alone")
        return
    try:
        legs, go_faults, tests = lean_model(model)
        needed = {test for names in legs.values() for test in names} | {test for _, test in go_faults.values()}
    except (AttributeError, KeyError, TypeError) as error:
        problems.append(f"{label}: this check cannot read what the model manifest gives {model} ({type(error).__name__}: {error})")
        return
    named, _, leg = selected.partition("/")
    if named != model or leg not in legs:
        problems.append(f"{label}: runs {selected}, which is no ci leg that the model manifest gives the Lean model {model}")
        return
    if not needed <= tests.keys():
        problems.append(f"{label}: the model manifest names the Go tests {', '.join(sorted(needed - tests.keys()))} in a ci "
                        f"leg or a property of {model}, and its go_tests do not hold them")
        return
    if binaries.keys() != needed:
        problems.append(f"{label}: MODELS_DECLARED names the Go tests {', '.join(sorted(binaries)) or 'none'}, and the ci "
                        f"legs and Go faults of {model} in the model manifest run {', '.join(sorted(needed)) or 'none'}")
        return
    if faults != go_faults:
        wrong = sorted(fault for fault in faults.keys() | go_faults.keys() if faults.get(fault) != go_faults.get(fault))
        problems.append(f"{label}: MODELS_DECLARED and the model manifest differ in the Go faults {', '.join(wrong)}: "
                        "each needs the manifest's patch, and as baseline the go_test of the property it violates")
        return
    runs = [(output, test) for test, output in binaries.items()]
    used = set(binaries.values())
    for fault, output in outputs.items():
        baseline = faults[fault][1]
        if fault in copies:
            if output != binaries[baseline]:
                problems.append(f"{label}: Go fault {fault} patches only files, so it runs the binary of its go_test")
        elif output in used:
            problems.append(f"{label}: MODELS_DECLARED gives Go fault {fault} the output {output}, which another "
                            "fault or Go test of the model already uses")
        else:
            used.add(output)
            runs.append((output, baseline))
    if set(held) != used:
        problems.append(f"{label}: its data and MODELS_DECLARED differ in the inner tests "
                        f"{', '.join(sorted(set(held) ^ used))}")
        return
    if converter != TEST2JSON:
        problems.append(f"{label}: MODELS_DECLARED names the converter {converter}, and it runs each test binary, so it "
                        f"is {TEST2JSON}")
    others = [converter, *(copy for files in copies.values() for copy in files)]
    shared = {output for output in others if others.count(output) > 1 or output in used}
    if shared:
        problems.append(f"{label}: MODELS_DECLARED gives {', '.join(sorted(shared))} more than one use, and each patched "
                        "copy belongs to one file of one Go fault")
    unheld = set(others) - set(data)
    if unheld:
        problems.append(f"{label}: MODELS_DECLARED names {', '.join(sorted(unheld))}, which its data does not hold")
    for output, test in runs:
        if inners[output].package != tests[test][0]:
            problems.append(f"{label}: MODELS_DECLARED runs the go_test {test} of {tests[test][0]} in {output}")
        elif output != binaries[test]:
            check_fault_build(label, output, binaries[test], rules)
        elif missing := sorted(set(tests[test][2]) - set(build_of(attributes_of(rules[output]))[0])):
            problems.append(f"{label}: MODELS_DECLARED runs the go_test {test} in {output}, whose gotags do not hold "
                            f"{', '.join(missing)}, which the model manifest gives that test")
    patterns = "|".join(sorted(tests[test][1] for test in legs[leg]))
    if {run} != ({(binaries[test], patterns) for test in legs[leg]} or {None}):
        problems.append(f"{label}: its go_runs differ from the Go tests the model manifest gives its leg")
    if legs[leg] and ("go-case-cap" not in strings(attributes, "tags") or GO_WRAPPER not in data
                      or env.get("LEGION_MODELS_GO_EXEC") != f"$(rlocationpath {GO_WRAPPER})"):
        problems.append(f"{label}: its leg runs Go tests without {GO_WRAPPER} and the tag go-case-cap "
                        "(model_go_case_cap), so no case of them has a time limit")


def build_of(attributes):
    """What a go_test compiles its binary with beside its sources and race: its gotags, as a set, since
    their order changes nothing, its gc_goopts and its x_defs."""
    x_defs = {entry.get("key"): entry.get("value", "") for entry in attributes.get("x_defs", {}).get("stringDictValue", [])}
    return (tuple(sorted(set(bazel_patterns.built_gotags(strings(attributes, "gotags"))))), tuple(strings(attributes, "gc_goopts")),
            tuple(sorted(x_defs.items())))


def check_fault_build(label, fault, baseline, rules):
    """The binary of a planted fault has the package, race setting and build_of of the baseline it is compared
    with. In another build a test can fail without the patch, and that would count as a caught fault. The graph
    gives these as a run without --config builds them, and the race setting is read as written, since auto and
    off differ under --config=race. It prints a race setting that is a select() of several values with no
    value, which is refused here. It prints any other select() without its conditions, x_defs is read with one
    value for each name, and tags that hold testhooks twice are read as testhooks alone (built_gotags), so a
    different build written in one of these ways can read as the same, and the same build as a different one
    where only a branch that is not taken differs. No other option, such as gc_linkopts, is read."""
    builds = []
    for binary in (fault, baseline):
        attributes = attributes_of(rules[binary])
        race = attributes.get("race", {}).get("stringValue")
        builds.append((binary[2:].partition(":")[0], race, *build_of(attributes)))
    differ = [name for name, planted, plain in zip(("package", "race", "gotags", "gc_goopts", "x_defs"), *builds)
              if planted is None or planted != plain]
    if differ:
        problems.append(f"{label}: the binary of a planted fault, {fault}, and its baseline {baseline} are not seen to "
                        f"have the same {', '.join(differ)}, so a test that fails in the first can fail without the "
                        "fault's patch")


def check_fault_binaries(label, package, args, held, inners, rules):
    """A test of cmd/faultbinaries runs one pattern in a baseline and in the binary of each planted
    fault. Its flags stand first, since it reads none after its first plain word, and --baseline is the
    last. The words from there on are those binaries, each as $(rootpath <label>), the path the test
    starts it by, so they name each inner it holds once, and each fault's is held to the baseline
    (check_fault_build). Its --import-path is not empty, and its --run is ^Name$ or ^(Name|Name)$, as
    the program reads it; fault_runs keeps those names, which main holds to the baseline's build."""
    words = target_args(label, args)
    binaries = [ROOT_PATH.fullmatch(word) for word in words[7:]]
    if (words[:3] + words[4:7:2] != FAULT_FLAGS or len(binaries) < 2 or not all(binaries)
            or sorted(absolute(binary[1], package) for binary in binaries) != sorted(held)):
        problems.append(f"{label}: its args do not name a baseline and then each other inner test it holds once, "
                        f"each as $(rootpath <label>), after {', '.join(FAULT_FLAGS)} in that order, so the binaries "
                        "it compares cannot be read")
        return
    baseline, *faults = (absolute(binary[1], package) for binary in binaries)
    for fault in faults:
        check_fault_build(label, fault, baseline, rules)
    run = FAULT_RUN.fullmatch(words[5].replace("$$", "$"))
    if not words[3] or run is None:
        wrong = "its --import-path is empty" if not words[3] else f"its --run {words[5]!r} is no ^Name$ or ^(Name|Name)$"
        problems.append(f"{label}: {wrong}, so cmd/faultbinaries refuses to run")
        return
    fault_runs.append((label, inners[baseline], (run[1] or run[2]).split("|")))


def target_args(label: str, args) -> list:
    """A target's args as Bazel tokenizes them. Quoting Bazel refuses is a problem of the target, and
    its words stand as they are written."""
    try:
        return bazel_args(args)
    except ValueError as error:
        problems.append(f"{label}: Bazel cannot tokenize its args: {error}")
        return list(args)


def executable_label(word, package):
    """Read a runfile expansion used as a shell executable."""
    variable = LABEL_VARIABLE.fullmatch(word.removeprefix("./"))
    return absolute(variable.group(1), package) if variable else None


def service_executable_index(args, dispatch, package):
    """Skip the options consumed by the declared runner."""
    if dispatch:
        widths = {
            "--declare": 2, "--base-build": 2, "--tool": 2, "--wrapper": 2,
            "--tagged": 4, "--check": 2, "--test": 2,
        }
    else:
        widths = {"--tagged": 4, "--shard": 3, "--check": 2, "--native": 2}
    wrapper = not dispatch
    at = 0
    while at < len(args) and (option := args[at]) in widths:
        if option == "--wrapper":
            wrapper = (at + 1 < len(args)
                       and executable_label(args[at + 1], package) == "//bazel/go:wrapper.sh")
        at += widths[option]
    if not wrapper:
        return len(args)
    if dispatch and at < len(args) and args[at] == "--":
        at += 1
    return at


def go_tests(saved=None, *, graph=None, whole=None) -> dict:
    """Each public Go test run, including by-hand entry points, by label: label -> GoTest.

    A caller can supply an already evaluated, scoped graph instead of the full CI inventory.
    whole says the graph is the whole inventory, which must hold the telemetry parts; by default
    it is where go_tests loads the graph itself (load_graph).

    A go_test not tagged ci-inner is itself. An sh_test holds its inner in data and names it in
    its args or LEGION_WRAPPED_TEST. A by-hand sh_binary owns its untagged go_test_binary the
    same way. A service_test or timed_service_test holds the inner in data; its args are the Go
    arguments, or the tagged/checked wrapper's arguments. A timed service has the deadline and
    service executable before those arguments. Known Go runners take the inner as their first
    positional argument. Internal service and runner tests are not independent targets; the model
    declaration or the fault comparison of one is checked all the same, and so is the
    MODELS_GO_TEST_BINARY of a service rule, where deadline_test with services puts it.
    """
    whole = graph is None if whole is None else whole
    graph = load_graph(saved) if graph is None else graph
    tests, inners, wrappers, services = {}, {}, [], []
    internal, rules = set(), go_test_rules(graph)
    fault_runs.clear()
    by_hand = {label for label, rule in rules.items()
               if rule.get("ruleClass") == "sh_binary"
               and "//bazel/go:by-hand.sh" in strings(attributes_of(rule), "srcs")}
    held_by_hand = {
        inner
        for label in by_hand
        for item in strings(attributes_of(rules[label]), "data")
        if (inner := absolute(item, label[2:].partition(":")[0])) in rules
        and rules[inner].get("ruleClass") == "go_test_binary"
    }
    opt_in = by_hand | {label for label, rule in rules.items()
                        if "ci-excluded" in strings(attributes_of(rule), "tags")}
    telemetry_parts = 0
    for label, rule in rules.items():
        package = label[2:].partition(":")[0]
        attributes = attributes_of(rule)

        srcs = strings(attributes, "srcs")
        tags = strings(attributes, "tags")
        if (label.startswith(tuple(f"//{place}:telemetry_containers_" for place in TELEMETRY_PACKAGES))
                and label.endswith("_test") and "ci-inner" not in tags):
            telemetry_parts += 1
            reserved = [int(tag[len(RESERVATION_TAG):]) for tag in tags
                        if tag.startswith(RESERVATION_TAG) and tag[len(RESERVATION_TAG):].isdigit()]
            if max(reserved, default=0) < TELEMETRY_MEMORY_MB:
                problems.append(f"{label}: its public target lacks {TELEMETRY_MEMORY_TAG} or more")
        if rule.get("ruleClass") in ("go_test", "go_test_binary"):
            test = GoTest(package, strings(attributes, "args"),
                          attributes.get("race", {}).get("stringValue") == "on", None,
                          bazel_patterns.built_gotags(strings(attributes, "gotags")),
                          tuple(srcs), binary=label)
            if "ci-inner" in tags or label in held_by_hand:
                inners[label] = test
            else:
                tests[label] = test._replace(args=target_args(label, test.args), route=((label, "args"),))
        elif rule.get("ruleClass") in ("service_test", "timed_service_test", "service_test_binary"):
            kind = rule["ruleClass"]
            for attr in ("test", "service"):
                value = attributes.get(attr, {}).get("stringValue")
                if value:
                    internal.add(absolute(value, package))
            services.append((label, package, kind, strings(attributes, "args"), strings(attributes, "data")))
        elif rule.get("ruleClass") == "sh_test" or label in by_hand:
            env = env_of(attributes)
            variable = LABEL_VARIABLE.fullmatch(env.get("LEGION_WRAPPED_TEST", ""))
            wrapped_label = absolute(variable.group(1), package) if variable else None
            wrappers.append((label, package, strings(attributes, "args"), strings(attributes, "data"),
                             wrapped_label, env.get("MODELS_GO_TEST_BINARY"), attributes))
    for label, package, args, data, wrapped_label, model_binary, attributes in wrappers:
        held = [item for item in data if item in inners]
        if "MODELS_DECLARED" in env_of(attributes):
            check_model_leg(label, package, attributes, held, inners, rules)
            continue
        if model_binary is not None:
            check_model_inner(label, package, data, held, inners, rules, model_binary)
            continue
        if strings(attributes, "srcs") == [FAULT_BINARIES]:
            check_fault_binaries(label, package, args, held, inners, rules)
            continue
        if label in internal:
            continue
        if not held:
            continue
        args = target_args(label, args)
        named = [(at, target)
                 for at, word in enumerate(args)
                 if (variable := LABEL_VARIABLE.fullmatch(word))
                 and (target := absolute(variable.group(1), package)) in held]
        in_env = wrapped_label if wrapped_label in held else None
        if len(named) + bool(in_env) != 1:
            how = ("in no $(rootpath ...) and its env in no LEGION_WRAPPED_TEST" if not named and not in_env
                   else "in more than one $(rootpath ...)" if len(named) > 1
                   else "in a $(rootpath ...) and its env in LEGION_WRAPPED_TEST too")
            problems.append(f"{label}: its data holds the inner test {', '.join(held)}, and its args name it {how}, "
                            "so what it passes the inner cannot be read: name the inner once, ahead of the "
                            "inner's arguments")
            continue
        route = tuple((label, name) for name in ("args", "srcs", "data", "env"))
        if in_env is not None:
            if len(args) > 1 and args[0].isdigit() and LABEL_VARIABLE.fullmatch(args[1]):
                args = args[2:]
            inner = inners[in_env]
            tests[label] = inner._replace(args=args, route=route)
            continue
        at, inner_label = named[0]
        inner = inners[inner_label]
        before, passed = args[:at], args[at + 1:]
        tag = None
        if "--tagged" in before and before.index("--tagged") + 2 < len(before):
            tag = before[before.index("--tagged") + 2]
        tests[label] = inner._replace(args=named_test_args(before) + passed, tag=tag, route=route)
    for label, package, kind, args, data in services:
        held = [item for item in data if item in inners]
        model_binary = env_of(attributes_of(rules[label])).get("MODELS_GO_TEST_BINARY")
        if model_binary is not None:
            check_model_inner(label, package, data, held, inners, rules, model_binary)
        if label in internal:
            continue
        service_label = label
        if kind == "timed_service_test":
            declared = attributes_of(rules[label]).get("service", {}).get("stringValue", "")
            service_label = absolute(declared, package) if declared else ""
        service = rules.get(service_label, {})
        service_package = service_label[2:].partition(":")[0]
        service_attrs = attributes_of(service)
        runner_ref = service_attrs.get("test", {}).get("stringValue", "")
        runner_label = absolute(runner_ref, service_package) if runner_ref else ""
        runner = rules.get(runner_label, {})
        runner_package = runner_label[2:].partition(":")[0]
        runner_attrs = attributes_of(runner)
        sources = {absolute(src, runner_package) for src in strings(runner_attrs, "srcs")}
        with_tools = "//bazel/tools:with-tools.sh" in sources
        wrapped = None
        if with_tools:
            wrapped = executable_label(env_of(service_attrs).get("LEGION_WRAPPED_TEST", ""), service_package)
            sources = {wrapped}
        dispatch = "//packages/envoy/scripts:dispatch-build-test.sh" in sources
        wraps_go = dispatch or bool(sources & {"//bazel/go:wrapper.sh", "//bazel/go:service-test-run.sh"})
        if not held and not wraps_go and wrapped not in inners:
            continue
        args = target_args(label, args)
        if kind == "timed_service_test":
            if (len(args) < 2 or not re.fullmatch(r"[1-9][0-9]*", args[0])
                    or not service_label or executable_label(args[1], package) != service_label):
                problems.append(f"{label}: timed service arguments lack the deadline and service executable")
                continue
            args = args[2:]
        if (service.get("ruleClass") not in ("service_test", "service_test_binary")
                or runner.get("ruleClass") not in ("sh_test", "sh_binary")):
            problems.append(f"{label}: its service does not name a runner holding the inner Go test")
            continue
        if wraps_go:
            at = service_executable_index(args, dispatch, package)
            selected = executable_label(args[at], package) if at < len(args) else None
            if selected not in held:
                problems.append(f"{label}: its data holds {len(held)} inner Go tests, expected one named in its args")
                continue
            named = [at]
        elif with_tools and wrapped in held:
            selected, named = wrapped, []
        elif len(held) == 1 and (not with_tools or (
                wrapped and wrapped.endswith(".sh")
                and wrapped in {absolute(item, runner_package) for item in strings(runner_attrs, "data")})):
            selected = held[0]
            if args and args[0] in {"--tagged", "--shard", "--check", "--native"}:
                at = service_executable_index(args, False, package)
                if at >= len(args) or executable_label(args[at], package) != selected:
                    problems.append(f"{label}: its service wrapper arguments do not name the inner Go test")
                    continue
                named = [at]
            else:
                end, _ = go_terminator(args)
                named = [at for at, word in enumerate(args[:end]) if executable_label(word, package) == selected]
        else:
            problems.append(f"{label}: its service runner does not identify a Go executable in its direct data")
            continue
        if selected not in {absolute(item, runner_package) for item in strings(runner_attrs, "data")}:
            problems.append(f"{label}: its service does not name a runner holding the inner Go test")
            continue
        inner = inners[selected]
        if len(named) > 1:
            problems.append(f"{label}: its args name the inner Go test more than once")
            continue
        tag = None
        if named:
            at = named[0]
            before, args = args[:at], args[at + 1:]
            if "--tagged" in before and before.index("--tagged") + 2 < len(before):
                tag = before[before.index("--tagged") + 2]
            if dispatch or not wraps_go:
                args = named_test_args(before) + args
        route = ((label, "args"), (label, "data"), (label, "env"),
                 *(((label, "service"),) if kind == "timed_service_test" else ()),
                 (service_label, "test"), (service_label, "env"),
                 (runner_label, "srcs"), (runner_label, "data"), (runner_label, "env"))
        tests[label] = inner._replace(args=args, tag=tag, route=tuple(dict.fromkeys(route)))
    telemetry = [place for place in TELEMETRY_PACKAGES if Path(place).is_dir()]
    if whole and telemetry and not telemetry_parts:
        problems.append(f"//{telemetry[0]}: no container parts were found in the test graph")
    return {label: test._replace(opt_in=label in opt_in) for label, test in tests.items()}


def alternatives(pattern: str) -> list:
    """The alternatives of an anchored `^(A|B)$` (bazel/go/defs.bzl's anchored) or `^(?:A|B)$`, else the
    pattern."""
    whole = re.fullmatch(r"\^\((?:\?:)?(?!\?)([^(]*)\)\$", pattern)
    return whole.group(1).split("|") if whole else [pattern]


PATTERN_ERRORS = (re.error, OverflowError, RecursionError)


def unread_filter(pattern: str) -> str | None:
    """Why this check cannot read a Go testing selector, or None where it can. Go takes a list whose group
    has a flag or a name (`^(?i:A|B)$`), which alternatives does not split, so a name of it that no test
    has would pass; and forms that Python's re does not compile, at any level of the selector: Go
    compiles each level below a slash too, and exits before it runs anything where one is no regular
    expression."""
    for top in top_levels(pattern):
        if re.fullmatch(r"\^\(\?(?!:)[^(]*\)\$", top):
            return "a group with a flag or a name, whose names it does not look up one by one"
        for alternative in alternatives(top):
            if PLAIN_NAME.fullmatch(alternative):
                continue
            try:
                re.compile(alternative)
            except PATTERN_ERRORS as error:
                return str(error) if alternative == pattern else f"{error} of {alternative!r}"
    for _, *below in selector_levels(pattern):
        for level in below:
            try:
                re.compile(level)
            except PATTERN_ERRORS as error:
                return f"{error} of the level {level!r}"
    return None


def matched(pattern: str, names: set) -> set:
    return {name for name in names if re.search(pattern, name)}


def select_go_names(names: set, run: str | None, skip: str | None) -> set:
    """Apply a Go target's run and skip patterns to the candidate top-level names."""
    selected = set().union(*(matched(top, names) for top in top_levels(run))) if run else set(names)
    return {name for name in selected if not skipped_selection(name, (), skip)}




PLAIN_NAME = re.compile(r"\w+")


NO_TESTS = "^$"


@cache
def selector_levels(pattern: str) -> tuple:
    """Split Go testing selectors at slashes and alternatives outside brackets and parentheses. A
    list of exact names below the top level gives one selection for each name (exact_names)."""
    selections, levels, start, brackets, parens, i = [], [], 0, 0, 0, 0
    while i < len(pattern):
        character = pattern[i]
        if character == "[":
            brackets += 1
        elif character == "]":
            brackets = max(brackets - 1, 0)
        elif character in "()" and brackets == 0:
            parens += 1 if character == "(" else -1
        elif character == "\\":
            i += 1
        elif character in "/|" and brackets == parens == 0:
            levels.append(pattern[start:i])
            start = i + 1
            if character == "|":
                selections.append(tuple(levels))
                levels = []
        i += 1
    selections.append(tuple(levels + [pattern[start:]]))
    return tuple((top, *names) for top, *below in selections
                 for names in itertools.product(*map(exact_names, below)))


def top_levels(pattern: str) -> list:
    """The top-level pattern of each alternative of a Go testing selector, each pattern once."""
    return list(dict.fromkeys(levels[0] for levels in selector_levels(pattern)))


@cache
def literal_pattern(pattern: str) -> str | None:
    """Read an anchored exact name; leave patterns Go would rewrite unresolved."""
    if (not pattern.startswith("^") or not pattern.endswith("$")
            or any(character.isspace() or not character.isprintable() for character in pattern)):
        return None
    body, literal, at = pattern[1:-1], [], 0
    while at < len(body):
        character = body[at]
        if character == "\\":
            at += 1
            if at == len(body) or body[at].isalnum():
                return None
            literal.append(body[at])
        elif character == "[" and at + 2 < len(body) and body[at + 2] == "]":
            if body[at + 1] in "^-\\":
                return None
            literal.append(body[at + 1])
            at += 2
        elif character in ".+*?()|[]{}^$":
            return None
        else:
            literal.append(character)
        at += 1
    return "".join(literal)


def exact_names(level: str) -> list:
    """`^one$` and `^two$` for `^(one|two)$` or `^(?:one|two)$`, else the level as it is written."""
    listed = alternatives(level)
    if listed == [level]:
        return [level]
    names = [f"^{name}$" for name in listed]
    return names if all(literal_pattern(name) is not None for name in names) else [level]


def patterns_overlap(first: str, second: str) -> bool:
    """Only distinct exact names prove two level patterns disjoint."""
    left, right = literal_pattern(first), literal_pattern(second)
    return left is None or right is None or left == right


def selection_covers(outer, inner) -> bool:
    """Whether an outer selector certainly includes every case of an inner selector."""
    return len(outer) <= len(inner) and all(
        left == right or (literal_pattern(left) is not None
                          and literal_pattern(left) == literal_pattern(right))
        for left, right in zip(outer, inner))


def skipped_selection(name: str, selection: tuple, skip: str | None) -> bool:
    """Whether a skip excludes every case a subtest selection can run. Go reads the first alternative
    that matches a case, and one deeper than the case leaves it running."""
    for top, *below in selector_levels(skip) if skip else ():
        if not re.search(top, name) or not all(map(patterns_overlap, below, selection)):
            continue
        if len(below) > len(selection):
            return False
        if selection_covers(below, selection):
            return True
    return False


def skip_takes_part(name: str, selection: tuple, skip: str | None) -> bool:
    """Whether a skip no deeper than a subtest selection can exclude a case of it."""
    return any(re.search(top, name) and len(below) <= len(selection)
               and all(map(patterns_overlap, below, selection))
               for top, *below in (selector_levels(skip) if skip else ()))


def case_name(name: str, selection: tuple) -> str:
    """A test's selection for a person to read: `TestA/one`, with a level that is no exact name as it
    is written."""
    return "/".join((name, *(literal_pattern(level) or level for level in selection)))


def named(pattern: str, have: set) -> list:
    """(alternative, the tests of `have` it names) for each alternative of a `-test.run`,
    `-test.skip` or `-test.bench`: an anchored list names each test whole; another pattern
    (`^TestXidWindow`) is go test's own unanchored match. A name alone (PLAIN_NAME) is looked up in
    `have`: running its regular expression over every test of the package is slow."""
    listed = alternatives(pattern)
    if listed == [pattern]:
        return [(pattern, matched(pattern, have))]
    return [(alternative, {alternative} & have if PLAIN_NAME.fullmatch(alternative)
             else matched(f"^(?:{alternative})$", have)) for alternative in listed]


def undeclared(pattern: str, have: set) -> list:
    """The top-level alternatives of a Go testing selector that name nothing of `have`."""
    return [alternative for top in top_levels(pattern) for alternative, hit in named(top, have) if not hit]


def selections(pattern: str, have: set) -> dict:
    """What a Go testing selector takes of each test of `have` it names: test -> the levels below it
    of each alternative, () for the whole test."""
    found: dict = {}
    for top, *below in selector_levels(pattern):
        for _, hit in named(top, have):
            for name in hit:
                found.setdefault(name, []).append(tuple(below))
    return found


GO_TEST_BOOL_FLAGS = frozenset({"test.artifacts", "test.benchmem", "test.failfast", "test.fullpath", "test.fuzzworker",
                                "test.paniconexit0", "test.short", "test.v"})
GO_BOOLS = frozenset({"1", "t", "T", "TRUE", "true", "True", "0", "f", "F", "FALSE", "false", "False"})
# -test.v is no plain bool: testing's chattyFlag takes these three words and refuses every other.
GO_TEST_V = frozenset({"true", "false", "test2json"})
GO_TEST_VALUE_FLAGS = frozenset({
    "test.bench", "test.benchtime", "test.blockprofile", "test.blockprofilerate", "test.count", "test.coverprofile",
    "test.cpu", "test.cpuprofile", "test.fuzz", "test.fuzzcachedir", "test.fuzzminimizetime", "test.fuzztime",
    "test.gocoverdir", "test.list", "test.memprofile", "test.memprofilerate", "test.mutexprofile",
    "test.mutexprofilefraction", "test.outputdir", "test.parallel", "test.run", "test.shuffle", "test.skip",
    "test.testlogfile", "test.timeout", "test.trace"})
NAME_FLAGS = ("-test.run", "-test.skip", "-test.bench")
READ_FLAGS = (*NAME_FLAGS, "-test.fuzz", "-test.list")


def go_flag(args, flag: str) -> str | None:
    """The word Go's flag package gives `flag` (`-test.run`) in a test binary run with `args`, or
    None, with Bazel's `$$` read as `$`: one leading dash or two, `flag=value` or the next word, the
    last assignment kept, the word a flag of the testing package takes as its value (GO_TEST_*_FLAGS)
    no flag of its own, and no flag read after `--` or after the first word that is no flag.
    ValueError where Go refuses the words: a bool flag of the testing package (GO_TEST_BOOL_FLAGS)
    whose `=value` is no bool of Go's (GO_BOOLS), or a -test.v whose value is none of GO_TEST_V,
    the three words its own flag takes, each of which makes a test binary exit 2 before it runs,
    or a word that is no flag at all. ValueError too where a flag of no known kind written without
    `=` comes before a spelling of `flag`, since whether it takes the next word decides what Go
    reads. The value of a flag that takes one is passed on unread: only a bool's is checked."""
    want, value, words = flag.lstrip("-"), None, list(args)
    spellings = (f"-{want}", f"--{want}")
    at = 0
    while at < len(words):
        word = words[at]
        if word == "--" or word == "-" or not word.startswith("-"):
            break
        name, equals, given = word.removeprefix("-").removeprefix("-").partition("=")
        if not name or name.startswith("-"):
            raise ValueError(f"Go refuses the flag {word}")
        if equals:
            if name == "test.v" and given not in GO_TEST_V:
                raise ValueError(f'invalid boolean value "{given}" for -test.v, which takes '
                                 f"{', '.join(sorted(GO_TEST_V))}")
            if name in GO_TEST_BOOL_FLAGS - {"test.v"} and given not in GO_BOOLS:
                raise ValueError(f'invalid boolean value "{given}" for -{name}')
            value = given if name == want else value
        elif name in GO_TEST_VALUE_FLAGS:
            if at + 1 == len(words):
                raise ValueError(f"{word} has no value")
            at += 1
            value = words[at] if name == want else value
        elif name not in GO_TEST_BOOL_FLAGS:
            if any(later in spellings or later.startswith(tuple(f"{s}=" for s in spellings))
                   for later in words[at + 1:]):
                raise ValueError(f"{word} is no flag of the testing package, so whether it takes the next word, "
                                 f"and so what Go reads for {flag}, is unknown: write it as {word}=<value>")
            break
        at += 1
    return None if value is None else value.replace("$$", "$")


def go_terminator(args):
    """Locate the first `--` outside a known flag value and record whether its role is ambiguous."""
    at, unknown_flag = 0, False
    while at < len(args):
        word = args[at]
        if word == "--":
            return at, unknown_flag
        name = word.removeprefix("-").removeprefix("-")
        takes_value = word.startswith("-") and name in GO_TEST_VALUE_FLAGS
        if word.startswith("-") and name and "=" not in name and not takes_value and name not in GO_TEST_BOOL_FLAGS:
            unknown_flag = True
        at += 2 if takes_value else 1
    return len(args), False


def read_args(label: str, args) -> list | None:
    """Give the Go selectors to the inventory. Keep the plain scan for diagnostics when Go's
    reading differs. Where a custom flag might consume `--`, withhold the target from coverage
    if the words beyond it could change the selection."""
    end, ambiguous = go_terminator(args)
    primary = args[:end]
    words = args if ambiguous else primary
    read, found, refused = [], [], False
    for flag in READ_FLAGS:
        plain = flag_value(primary, flag)
        try:
            value = go_flag(words, flag)
        except ValueError as error:
            found.append(f"{label}: Go cannot read its args: {error}")
            if ambiguous and any(flag_value(args[end + 1:], spelling) is not None for spelling in (flag, "-" + flag)):
                refused = True
            value = plain
        if plain is not None and value != plain:
            found.append(f"{label}: Go reads its {flag} as {value!r} and a scan of its words as {plain!r}: give "
                         f"{flag} once, ahead of every word that is no flag, and write each other flag's value "
                         "with =")
            value = plain
        if value is not None:
            read += [flag, value.replace("$", "$$")]
    problems.extend(dict.fromkeys(found))
    return None if refused else read


WRAPPER_SELECTORS = ("--test", "--tagged")


def names_selector(word: str) -> bool:
    """Whether `word` names a flag that decides what a target runs: one of READ_FLAGS with one dash or
    two, as Go's flag package takes either, with or without `=value`, or a wrapper's --test
    (named_test_args) or --tagged (bazel/go/wrapper.sh)."""
    name = word.partition("=")[0]
    return name in WRAPPER_SELECTORS or name in READ_FLAGS or name.removeprefix("-") in READ_FLAGS


def gives_selector(graph, label: str) -> bool:
    """Whether the args of the target `label`, as the graph prints them, give a word that names_selector
    takes, or quoting Bazel refuses. The graph prints a select() in a list as the values of all its
    branches, one after another, so args that give no such word pass none in any build."""
    try:
        words = bazel_args(strings(graph.rules[label].attrs, "args"))
    except ValueError:
        return True
    return any(map(names_selector, words))


def make_variables(args) -> list:
    """Each Make variable of `args` as Bazel's TemplateExpander reads it: $(NAME), $(f x) with f no
    function of LABEL_VARIABLE, and $@, $< and $^; $$ is a $. Bazel expands them from the build's
    settings and toolchains before it splits the words."""
    found = []
    for argument in args:
        at = argument.find("$")
        while at >= 0:
            following = argument[at + 1:at + 2]
            if following == "(":
                end = argument.find(")", at)
                if end < 0:
                    break
                if not LABEL_VARIABLE.fullmatch(argument[at:end + 1]):
                    found.append(argument[at:end + 1])
            else:
                end = at + 1
                if following and following in "@<^":
                    found.append(argument[at:end + 1])
            at = argument.find("$", end + 1)
    return found


@cache
def models_manifest() -> dict:
    """tests/models/manifest.json, read once in a run: model_go_tests and lean_model, for each leg, read it."""
    return json.loads(Path("tests/models/manifest.json").read_text())


def model_go_tests() -> list:
    """The model manifest's Go test patterns, whether a CI property runs each one, and the build tags of
    each, () where the manifest gives none."""
    manifest = models_manifest()
    tests = []
    for model in manifest["models"]:
        ci_tests = {prop["go_test"] for prop in model["properties"]
                    if prop.get("go_test") and (not prop.get("depths") or "ci" in prop["depths"])}
        for test in model.get("go_tests", []):
            package = (Path(test["module"]) / test["package"]).as_posix()
            tests.append((model["id"], test["name"], package, test["run"], test["name"] in ci_tests,
                          tuple(test.get("tags") or ())))
    return tests


def lean_model(model) -> tuple:
    """What the model manifest gives a Lean model, the one kind for which the models command reads
    MODELS_DECLARED: the Go tests of each ci leg, {leg: [go_test]}; the planted faults that a Go test
    must catch, whose property has a go_test and no theorem, {fault: (patch, go_test)}; and the package,
    the pattern and the build tags of each Go test, {go_test: (package, run, tags)}."""
    manifest = models_manifest()
    entry = next((entry for entry in manifest["models"] if entry["id"] == model and entry.get("kind") == "lean"), {})
    legs = {leg["name"]: leg.get("go_tests", []) for leg in entry.get("depths", {}).get("ci", {}).get("legs", [])}
    caught = {prop["name"]: prop["go_test"] for prop in entry.get("properties", [])
              if prop.get("go_test") and not prop.get("theorem")}
    faults = {fault["name"]: (fault["patch"], caught[fault["violates"]])
              for fault in entry.get("faults", []) if fault.get("violates") in caught}
    tests = {test["name"]: ((Path(test["module"]) / test["package"]).as_posix(), test["run"],
                            tuple(test.get("tags") or ()))
             for test in entry.get("go_tests", [])}
    texts = [*tests, *faults, *caught.values(), *(test for names in legs.values() for test in names),
             *(run for _, run, _ in tests.values()), *(tag for _, _, tags in tests.values() for tag in tags),
             *(patch for patch, _ in faults.values())]
    if not all(isinstance(text, str) for text in texts):
        raise TypeError("a name, a run pattern, a build tag or a patch is no string")
    return legs, faults, tests


GO_FUZZ_TEST = re.compile(r"^[ \t]*func\s+(Fuzz\w*)\s*\(\s*(?:\w+\s+)?\*\s*\w+\s*\.\s*F\s*,?\s*\)[ \t]*(?:\{|$)", re.M)


@cache
def registered_fuzz_tests(path: Path) -> tuple:
    """The name of each fuzz test that rules_go's test main (go/tools/builders/generate_test_main.go)
    registers from the Go file at `path`, once for each declaration: a top-level func whose name
    starts with Fuzz, whose one parameter is a *<package>.F and that returns nothing, in the package
    under test or in its _test package alike. Comments and strings hold none (go_code_only)."""
    return tuple(GO_FUZZ_TEST.findall(go_code_only(path.read_text(errors="replace"))))


def fuzz_name(pattern: str) -> str | None:
    """The one name an exactly anchored selector takes, `^Name$`, `^(Name)$` or `^(?:Name)$`, read
    literally (literal_pattern), or None for any other selector: a level below a slash, a second
    alternative or a metacharacter can take more than one name."""
    levels = selector_levels(pattern)
    listed = alternatives(pattern)
    if len(levels) != 1 or len(levels[0]) != 1 or len(listed) != 1:
        return None
    return literal_pattern(pattern if listed == [pattern] else f"^{listed[0]}$")


def go_identifier(name: str) -> bool:
    """Whether `name` is a Go identifier (the Go specification's Identifiers): a letter, a rune of a
    Unicode category L or _, then letters and decimal digits, the category Nd, so a superscript two is
    none."""
    return bool(name) and all(rune == "_" or unicodedata.category(rune).startswith("L")
                              or (index and unicodedata.category(rune) == "Nd")
                              for index, rune in enumerate(name))


def fuzz_test_name(name: str) -> bool:
    """Whether Go takes `name` for the name of a fuzz test (cmd/go's isTest): a Go identifier that is
    Fuzz alone, or Fuzz and a rune that is no lower-case letter of any script (Go's unicode.IsLower,
    the category Ll), so Fuzzy is none."""
    return go_identifier(name) and name.startswith("Fuzz") and (len(name) == 4 or unicodedata.category(name[4]) != "Ll")


FOLLOWED = {("srcs", "filegroup"): ("srcs",), ("embed", "go_library"): ("srcs", "embed")}
SCOPED_QUERY_FLAGS = ("--noproto:locations", "--noproto:rule_inputs_and_outputs", "--proto:flatten_selects=false",
                      "--proto:output_rule_attrs=srcs,embed,output_group,values,define_values,flag_values,"
                      "constraint_values,args,data,env,test,service,gotags,local_test_tags,race,pure,msan,goos,goarch")
DEFAULT_CONDITION = "//conditions:default"
CONTROL_SETTING = "//bazel/control:library"
LISTED_MODES = {"race": ("auto", "off", "on"), "pure": ("auto", "off"), "msan": ("auto", "off"),
                "goos": ("auto", GOOS), "goarch": ("auto", GOARCH)}


def source_walk(graph, binary: str, values) -> tuple:
    """(the paths of the files that the go_test or go_test_binary `binary` compiles from its srcs and
    embed, the labels of the rules that name them, each reason this check cannot name some of them),
    with values(label, attribute) giving a rule's srcs or embed as labels, or why this check cannot
    read it. A filegroup in srcs gives its srcs, and a go_library in embed its srcs and embed, as rules_go
    merges an embedded library's sources into the test's (go/private/context.bzl). Any other rule, a file
    a build generates and another repository's target hold files this check cannot read without a build;
    the walk goes on past them, so that it reaches every rule."""
    files, rules, reasons = set(), {binary}, []
    walk = [(binary, "srcs"), (binary, "embed")]
    while walk:
        owner, attribute = walk.pop(0)
        held = values(owner, attribute)
        if isinstance(held, str):
            reasons.append(held)
            continue
        package = owner[2:].partition(":")[0]
        for label in (absolute(item, package) for item in held):
            rule = graph.rules.get(label)
            followed = FOLLOWED.get((attribute, rule.kind if rule else None))
            if followed and label not in rules:
                rules.add(label)
                walk += [(label, name) for name in followed]
            elif followed:
                continue
            elif rule is not None:
                reasons.append(f"{label}, in the {attribute} of {owner}, is a {rule.kind}, whose files this check "
                               "cannot read without a build")
            elif attribute == "embed" or label in graph.dependencies or path_of(label) is None:
                reasons.append(f"{label}, in the {attribute} of {owner}, is a target of another repository or a file "
                               "a build generates, which this check cannot read")
            else:
                files.add(Path(path_of(label)))
    return tuple(sorted(files)), rules, reasons


def flattened_values(graph, label: str, attribute: str):
    """The labels the srcs or embed `attribute` of the rule `label` holds as the graph prints it, each
    select() with the labels of all its branches."""
    rule = graph.rules.get(label)
    return list(bazel_patterns.values(rule.attrs.get(attribute))) if rule else f"the graph has no {label}"


def quoted(label: str) -> str | None:
    """`label` as one word of a query, between quotes it does not hold, or None where it holds both:
    Bazel's lexer reads '...' or "..." up to the next such quote, with no escapes (Lexer.quotedWord)."""
    return next((quote + label + quote for quote in "\"'" if quote not in label), None)


def unnamed(label: str) -> str | None:
    """Why no query can name `label` (quoted), or None where one can."""
    if quoted(label):
        return None
    return f"{label} holds both quote characters, so no query can name it and this check cannot read it"


def unflattened_sources(labels) -> dict:
    """{label: rule (bazel_patterns.Rule)} for each rule of `labels` that a query can name (quoted), its
    srcs, embed, output_group, the settings of a config_setting, the args, data, env, service and test by
    which a target runs its binary (GoTest.route) and the tags and build mode of a binary (built_as) as
    one query prints them with each select() kept (--proto:flatten_selects=false), run as the graph's
    query is (bazel_patterns.query_lines, BAZEL), so in the same server. There an attribute whose value
    holds a select() has the type SELECTOR_LIST and its branches in selectorList (Bazel's build.proto,
    Attribute), where the graph's query gives the values of all its branches and no sign of it."""
    answer = {}
    text = "set(" + " ".join(filter(None, map(quoted, sorted(labels)))) + ")"
    for line in bazel_patterns.query_lines(text, "streamed_jsonproto", SCOPED_QUERY_FLAGS):
        record = json.loads(line)
        if record.get("type") == "RULE":
            rule = record["rule"]
            attributes = {a["name"]: a for a in rule.get("attribute", [])}
            answer[rule["name"]] = bazel_patterns.Rule(rule["ruleClass"], attributes, line)
    return answer


def scoped_answer(labels) -> dict | str:
    """unflattened_sources(labels), or Bazel's error where the query gives no answer."""
    try:
        return unflattened_sources(labels)
    except (bazel_patterns.QueryFailed, ValueError, KeyError) as error:
        return str(error)


def conditional(held: dict) -> bool:
    """Whether the attribute `held`, as unflattened_sources prints it, holds a select() whose value the
    build's settings decide: one with a condition other than //conditions:default, or whose default takes
    the rule's default value, which the query does not print (isDefaultValue). Bazel writes a plain value
    beside a select() as a select() of //conditions:default alone (BuildType.java, SelectorList), which
    is that value in every build."""
    if held.get("type") != "SELECTOR_LIST":
        return False
    elements = held.get("selectorList", {}).get("elements", [])
    return not elements or any(not element.get("entries") or any(
        entry.get("label") != DEFAULT_CONDITION or entry.get("isDefaultValue") for entry in element["entries"])
        for element in elements)


def unselected(held: dict) -> dict:
    """`held` as unflattened_sources prints it, as the plain attribute of its type where it holds no select()
    the build's settings decide (conditional): the default values of its select()s, one after another."""
    if held.get("type") != "SELECTOR_LIST" or conditional(held):
        return held
    selects = held["selectorList"]
    values = [element["entries"][0] for element in selects["elements"]]
    if selects.get("type", "").endswith("LIST"):
        return {"type": selects["type"], "stringListValue": [item for value in values
                                                            for item in value.get("stringListValue", [])]}
    return {"type": selects.get("type"), "stringValue": "".join(value.get("stringValue", "") for value in values)}


def route_problem(answer: dict, test: GoTest) -> str | None:
    """Why this check cannot tell what `test` runs in each build, as `answer` (unflattened_sources) prints
    the rules of its route (GoTest.route), or None. The graph prints a select() in a list as the values of
    all its branches, one after another (ProtoOutputFormatter, AggregatingAttributeMapper), and one with
    several values in a scalar as none, so a flag it shows may be one that no build passes, or be hidden by
    another branch's later one, and a data item, an env entry or a runner it shows may not be the one a
    build runs."""
    for owner, name in test.route:
        if reason := unnamed(owner):
            return reason
        if owner not in answer:
            return f"the query with each select() kept printed no {owner}"
        if conditional(answer[owner].attrs.get(name, {})):
            return f"{owner} has a select() that the build's settings decide in its {name}"
    return None


def control_condition(answer: dict, condition: str, label: str) -> bool:
    """Whether the rule `condition`, as `answer` (unflattened_sources) prints it, is a config_setting whose
    only setting is //bazel/control:library = `label`, as bazel/go/library.bzl's _control_selects writes
    it: flag_values that one entry, and values, define_values and constraint_values, the other settings
    a config_setting matches (Bazel's ConfigRuleClasses), empty."""
    rule = answer.get(condition)
    wanted = {"flag_values": ("LABEL_KEYED_STRING_DICT", "labelKeyedStringDictValue",
                              [{"key": CONTROL_SETTING, "value": label}]),
              "values": ("STRING_DICT", "stringDictValue", []), "define_values": ("STRING_DICT", "stringDictValue", []),
              "constraint_values": ("LABEL_LIST", "stringListValue", [])}
    return rule is not None and rule.kind == "config_setting" and all(
        rule.attrs.get(name, {}).get("type") == kind and rule.attrs[name].get(field, []) == value
        for name, (kind, field, value) in wanted.items())


def control_default(answer: dict, label: str, attribute: str, selects: dict) -> list | str:
    """The labels of the default branch of `selects`, the selectorList of the srcs `attribute` of the
    rule `label`, where it is the select() that bazel/go/library.bzl's _control_selects writes for the
    rule: one condition, a config_setting whose only setting is //bazel/control:library = `label`
    (control_condition), and //conditions:default; else why this check cannot tell which files a build
    compiles. Only a control run's transition sets //bazel/control:library, which is empty in every
    other build, so every other build compiles the default branch."""
    elements = selects.get("elements", [])
    entries = {entry.get("label"): entry for entry in elements[0].get("entries", [])} if len(elements) == 1 else {}
    default = entries.pop("//conditions:default", None)
    if default is None or len(entries) != 1:
        return f"the {attribute} of {label} holds a select(), so this check cannot tell which files a build compiles"
    [condition] = entries
    if reason := unnamed(condition):
        return reason
    if not control_condition(answer, condition, label):
        return (f"the {attribute} of {label} holds a select() on {condition}, which is no config_setting whose only "
                f"setting is {CONTROL_SETTING} = {label}, so this check cannot tell which files a build compiles")
    return [] if default.get("isDefaultValue") else default.get("stringListValue", [])


def exact_values(answer: dict, label: str, attribute: str):
    """The labels the srcs or embed `attribute` of the rule `label` holds in every build but a control
    run's, as `answer` (unflattened_sources) prints it, or why this check cannot tell: a select() other
    than the control one (control_default) can name files a build does not compile, or leave out ones
    it does, and a filegroup with an output_group gives that output group of its srcs, not their files
    (Bazel's Filegroup)."""
    if reason := unnamed(label):
        return reason
    if label not in answer:
        return f"the query of the fuzz targets' srcs and embed printed no {label}"
    rule = answer[label]
    group = rule.attrs.get("output_group", {}) if rule.kind == "filegroup" else {}
    if group.get("type") == "SELECTOR_LIST":
        return f"the output_group of {label} holds a select(), so this check cannot tell which files it gives"
    if group.get("stringValue"):
        return (f"{label} gives the output group {group['stringValue']!r} of its srcs, whose files this check "
                "cannot read without a build")
    held = rule.attrs.get(attribute)
    if held is None:
        return []
    if held.get("type") != "SELECTOR_LIST":
        return held.get("stringListValue", [])
    return control_default(answer, label, attribute, held.get("selectorList", {}))


def built_as(answer: dict, binary: str) -> tuple | str:
    """The tags go list selects the files of `binary`, a fuzz target's go_test or go_test_binary, under,
    as `answer` (unflattened_sources) prints that rule, or why this check cannot tell. rules_go compiles
    the test package with its gotags and its local_test_tags (bazel/patches/rules_go-local-test-tags.patch),
    and race only where race is "on", outside a --config=race run. A select() in those that the build's
    settings decide (conditional) leaves this check unable to tell what the target fuzzes, as a pure or
    msan that is on, or a goos or goarch other than the listing's, does (LISTED_MODES). The args, data and
    env by which the target runs the binary are its route's (route_problem)."""
    if reason := unnamed(binary):
        return reason
    if binary not in answer:
        return f"the query of the fuzz targets' srcs and embed printed no {binary}"
    attributes, tags = {name: unselected(held) for name, held in answer[binary].attrs.items()}, set()
    for name in ("gotags", "local_test_tags", *LISTED_MODES):
        if attributes.get(name, {}).get("type") == "SELECTOR_LIST":
            return f"the {name} of {binary} holds a select(), so this check cannot tell what the target fuzzes"
    for name in ("gotags", "local_test_tags"):
        held = attributes.get(name, {"type": "STRING_LIST"})
        if held.get("type") != "STRING_LIST":
            return (f"the {name} of {binary} is printed as {held.get('type')}, no string list, so this check "
                    "cannot read it")
        tags |= set(held.get("stringListValue", []))
    for name, listed in LISTED_MODES.items():
        held = attributes.get(name, {"type": "STRING", "stringValue": "auto"})
        if held.get("type") != "STRING" or held.get("stringValue") not in listed:
            return (f"the {name} of {binary} is {held.get('stringValue')!r}, and this check lists files for "
                    f"{GOOS}/{GOARCH} with cgo and without msan, with race only where race is 'on'")
    if attributes.get("race", {}).get("stringValue") == "on":
        tags.add("race")
    return tuple(sorted(tags))


def fuzz_reach(graph, tests: dict) -> set:
    """The rules the fuzz check of `tests` reads with each select() kept: each binary, each rule the walk
    over the graph (source_walk) reaches from it and each config_setting those rules depend on, their
    conditions among them. The graph prints each select() flattened, so it cannot read them itself."""
    reached = set().union(set(), *(source_walk(graph, test.binary, partial(flattened_values, graph))[1]
                                   for test in tests.values()))
    return reached | {label for rule in reached for label in graph.dependencies.get(rule, ())
                      if label in graph.rules and graph.rules[label].kind == "config_setting"}


def fuzz_sources(graph, tests: dict, answer: dict | str) -> dict:
    """{label: (the paths of the files that the binary of each test of `tests` compiles from its srcs and
    embed (source_walk), the tags it compiles them under (built_as)), or why this check cannot name
    them}, as `answer` (scoped_answer, of fuzz_reach among others) prints the rules, or gives Bazel's error
    for."""
    if isinstance(answer, str):
        return dict.fromkeys(tests, f"the query of their srcs and embed gave no answer: {answer}")
    found = {}
    for label, test in tests.items():
        files, _, reasons = source_walk(graph, test.binary, partial(exact_values, answer))
        tags = built_as(answer, test.binary)
        found[label] = reasons[0] if reasons else tags if isinstance(tags, str) else (files, tags)
    return found


def compiled_sources(tests: dict, sources: dict) -> dict:
    """{label: the Go files of sources[label] (fuzz_sources) that go list compiles for linux/amd64 with
    CGO_ENABLED=1 under the tags sources[label] gives, or why this check cannot tell} for each test of
    `tests`, a dict of GoTest by label. Each file is listed in its own directory, so a file of another
    package counts where that directory compiles it, and one listing serves the directories of a module
    under one tag set."""
    found, held = {}, {}
    for label in tests:
        if isinstance(sources[label], str):
            found[label] = sources[label]
            continue
        files, tags = sources[label]
        try:
            held[label] = [(path, (module_of(path.parent), tags)) for path in files
                           if path.suffix == ".go" and path.parent.is_dir()]
        except ValueError as error:
            found[label] = str(error)
    dirs: dict = {}
    for paths in held.values():
        for path, key in paths:
            dirs.setdefault(key, set()).add(path.parent)
    listed = {key: compiled(key[0], GOOS, GOARCH, list(key[1]), sorted(parents), CGO_ENABLED="1")
              for key, parents in dirs.items()}
    for label, paths in held.items():
        found[label] = frozenset(path for path, key in paths if str(path.resolve()) in listed[key])
    return found


def fuzz_problem(test: GoTest, fuzz: str, compiled_files) -> str | None:
    """Why the nonempty -test.fuzz `fuzz` of `test` does not fuzz exactly one fuzz test, or None where it
    does; `compiled_files` is what compiled_sources gives for the test. Go fuzzes the one fuzz test that
    its binary registers and the pattern matches, and it fuzzes nothing, and passes, where the pattern
    matches none (testing's runFuzzing). A -test.skip can skip that fuzz test in ways Python's re does
    not read as Go's regexp does, so a fuzz target gives none."""
    if skip := flag_value(test.args, "-test.skip"):
        return f"this check does not judge a -test.skip on a fuzz target, and it gives {skip!r}: take the skip out"
    name = fuzz_name(fuzz)
    if name is None:
        return "it is no exact name: give one name as ^Name$ or ^(Name)$, with no level below a slash"
    if not fuzz_test_name(name):
        return f"{name} is no fuzz test's name, which is Fuzz alone or Fuzz and a rune that is no lower-case letter"
    if isinstance(compiled_files, str):
        return f"this check cannot read what its binary compiles and runs: {compiled_files}"
    found = [path.as_posix() for path in sorted(compiled_files) for held in registered_fuzz_tests(path) if held == name]
    if len(found) != 1:
        return f"its binary registers {len(found)} fuzz tests named {name}" + (f", in {', '.join(found)}" if found else "")
    return None


def main() -> str | None:
    """Run every check, leaving each problem in `problems`. Returns the path of --findings, where a
    caller asked for the problems framed (write_findings), else None."""
    args = sys.argv[1:]
    given = {}
    while len(args) >= 2 and args[0] in ("--rules", "--findings"):
        given[args[0]] = args[1]
        args = args[2:]
    if args:
        raise SystemExit("usage: go_name_lists.py [--rules FILE] [--findings FILE]")
    graph = load_graph(given.get("--rules"))
    tests = go_tests(graph=graph, whole=True)
    rules = {label: test._replace(args=parsed)
             for label, test in tests.items() if (parsed := read_args(label, test.args)) is not None}
    group_files = sorted(Path("packages").glob(TEST_GROUPS))
    model_tests = model_go_tests()
    # The targets of a package are held against one another, so without one of them the rules below would
    # find faults in the others that are none.
    refused = set()
    for label, test in sorted(rules.items()):
        for flag in READ_FLAGS:
            if (pattern := flag_value(test.args, flag)) and (reason := unread_filter(pattern)):
                problems.append(f"{label}: this check cannot read its {flag} {pattern!r} ({reason}), so it checks no "
                                f"target of {test.package}: write the list with anchored() of bazel/go/defs.bzl")
                refused.add(test.package)
    for model, name, package, pattern, _, _ in model_tests:
        if reason := unread_filter(pattern):
            problems.append(f"tests/models/manifest.json: this check cannot read the run {pattern!r} of {model} "
                            f"go_tests {name} ({reason}), so it checks no target of {package}: write the names as "
                            "^(TestA|TestB)$")
            refused.add(package)
    any_race = any(test.race for test in tests.values())
    for label, test in sorted(rules.items()):
        if variables := make_variables(strings(graph.rules[label].attrs, "args")):
            problems.append(f"{label}: its args hold {variables[0]}, which Bazel expands from the build's settings, so "
                            f"this check cannot tell what it runs, and it checks no target of {test.package}: write "
                            "the words out")
            refused.add(test.package)
    fuzzed = {label: test for label, test in rules.items()
              if test.package not in refused and flag_value(test.args, "-test.fuzz")}
    candidates = {label: test for label, test in rules.items() if label in fuzzed or gives_selector(graph, label)}
    answer = {}
    if candidates:
        answer = scoped_answer({owner for test in candidates.values() for owner, _ in test.route}
                               | fuzz_reach(graph, fuzzed))
    if isinstance(answer, str):
        problems.append("the query of the Go test targets whose args give a selector, with each select() kept, gave "
                        f"no answer, so this check cannot tell whether a select() decides what they run: {answer}")
    for label, test in sorted(candidates.items()):
        if isinstance(answer, dict) and (reason := route_problem(answer, test)):
            problems.append(f"{label}: this check cannot tell what it runs in each build, as {reason}, so it checks "
                            f"no target of {test.package}")
            refused.add(test.package)
    rules = {label: test for label, test in rules.items() if test.package not in refused}
    model_tests = [test for test in model_tests if test[2] not in refused]
    runs = [run for run in fault_runs if run[1].package not in refused]
    needed = {
        test.package
        for test in rules.values()
        if any(flag_value(test.args, flag) is not None for flag in NAME_FLAGS)
    } | {groups.parent.as_posix() for groups in group_files}
    declared, benchmarks = declared_by_package(needed)
    # The manifest gives a model's Go tests their tags and no race setting, so each is read in a plain build; the
    # names a test of cmd/faultbinaries runs are read in the build of its baseline.
    model_built = built_tests({(package, tags, False) for _, _, package, _, _, tags in model_tests}
                              | {(test.package, test.gotags, test.race) for _, test, _ in runs})
    fuzzed = {label: test for label, test in fuzzed.items() if test.package not in refused}
    fuzz_files = compiled_sources(fuzzed, fuzz_sources(graph, fuzzed, answer))
    selections_of: dict = {}

    for label, test in sorted(rules.items()):
        package, args = test.package, test.args
        if listing := flag_value(args, "-test.list"):
            problems.append(f"{label}: its -test.list {listing!r} lists names and runs no test, benchmark or fuzz "
                            "test: take it out of the target's args")
            continue
        bench = flag_value(args, "-test.bench")
        for alternative in undeclared(bench, benchmarks[package]) if bench else ():
            problems.append(f"{label}: its -test.bench names {alternative}, which no _test.go file of "
                            f"{package} that a linux/amd64 build compiles declares as a benchmark, so it runs "
                            "none: follow the rename, or take the name out of the list")
        fuzz = flag_value(args, "-test.fuzz")
        if fuzz and (reason := fuzz_problem(test, fuzz, fuzz_files[label])):
            problems.append(f"{label}: its -test.fuzz {fuzz!r} must select one fuzz test that its binary "
                            f"registers: {reason}")
        pattern = flag_value(args, "-test.run")
        if pattern is None:
            continue
        if pattern == NO_TESTS:
            if not bench and not fuzz:
                problems.append(f"{label}: its -test.run ^$ runs no test, and it gives no -test.bench or -test.fuzz, "
                                "so it runs nothing: give it a benchmark or fuzz selector, or a list of its tests")
            continue
        for alternative in undeclared(pattern, declared[package]):
            problems.append(f"{label}: its -test.run names {alternative}, which no _test.go file of {package} "
                            "that a linux/amd64 build compiles declares as a test: follow the rename, or take "
                            "the name out of the list")
        skip = flag_value(args, "-test.skip")
        selections_of[label] = {}
        for name, found in selections(pattern, declared[package]).items():
            if kept := [selection for selection in found if not skipped_selection(name, selection, skip)]:
                selections_of[label][name] = kept
    whole_of = {label: {name for name, found in selected.items() if () in found}
                for label, selected in selections_of.items()}

    for groups in group_files:
        package = groups.parent.as_posix()
        listed, unread = group_names(groups)
        for number, construct in unread:
            problems.append(f"{groups}:{number}: this check does not read {construct}, so a name it gives a group is "
                            "unchecked: write the group as lists of names")
        for number, name in listed:
            if name not in declared[package]:
                problems.append(f"{groups}:{number}: its group names {name}, which no _test.go file of {package} "
                                "that a linux/amd64 build compiles declares as a test: follow the rename, or take "
                                "the name out of the group")

    if not PLUGIN_PACK_FILE.is_file():
        problems.append(f"{PLUGIN_PACK_FILE} is gone: follow the plugin-pack tests in this check")
    elif PLUGIN_PACK_FILE.parent.as_posix() not in refused:
        whole = {name for _, name in tests_of(go_code_only(PLUGIN_PACK_FILE.read_text()))}
        for name in sorted(whole - whole_of.get(PLUGIN_PACK_TARGET, set())):
            problems.append(f"{PLUGIN_PACK_FILE} declares {name}, which {PLUGIN_PACK_TARGET} does not name: the "
                            "whole file is the plugin-pack part's, so its list names every test of it")
    for label, test, names in runs:
        for name in names:
            if name not in model_built[test.package, test.gotags, test.race]:
                problems.append(f"{label}: its --run names {name}, which no _test.go file of {test.package} that the "
                                "build of its baseline compiles declares as a test")
    model_selections: dict = {}
    for model, name, package, pattern, in_ci, tags in model_tests:
        built = model_built[package, tags, False]
        build = f"linux/amd64 build with the tags {', '.join(tags)}" if tags else "linux/amd64 build"
        for alternative in undeclared(pattern, built):
            problems.append(f"tests/models/manifest.json: {model} go_tests {name} names {alternative}, which "
                            f"no _test.go file of {package} that a {build} compiles declares")
        if in_ci:
            for test, found in selections(pattern, built).items():
                model_selections.setdefault((package, test), []).extend(found)

    race = {label for label, test in rules.items() if test.race}
    if not any_race:
        problems.append('no go_test of //dispatch/..., //packages/... or //tools/... sets race = "on", so the rule of the tests '
                        "only a plain run covers reads no race target")
    plain_only: dict = {}
    for package in sorted({rules[label].package for label in race}):
        try:
            plain_only[package] = set().union(*map(race_impossible_tests_of, sorted(Path(package).glob("*_test.go"))))
        except ValueError as error:
            problems.append(str(error))

    for label, (package, args, *_) in sorted(rules.items()):
        pattern = flag_value(args, "-test.skip")
        if not pattern:
            continue
        for alternative in undeclared(pattern, declared[package]):
            problems.append(f"{label}: its -test.skip names {alternative}, which no _test.go file of {package} "
                            "that a linux/amd64 build compiles declares as a test: follow the rename, or take "
                            "the name out of the list")
        parts = [part for part in selections_of if rules[part].package == package]
        for name, found in sorted(selections(pattern, declared[package]).items()):
            routes = [(selection, flag_value(rules[part].args, "-test.skip")) for part in parts
                      if not (rules[part].race and name in plain_only.get(package, ()))
                      for selection in selections_of[part].get(name, ())]
            routes += [(selection, None) for selection in model_selections.get((package, name), ())]
            for taken in dict.fromkeys(found):
                if not any(selection_covers(selection, taken) and not skip_takes_part(name, taken, skip)
                           for selection, skip in routes):
                    problems.append(f"{label}: its -test.skip takes {case_name(name, taken)}, which no other Go test "
                                    f"target of {package} runs by its -test.run without skipping it and no CI model "
                                    "test runs, so all or part of it runs in no target: name all of it in the part "
                                    "that runs it, or take it out of the skip")

    plain = {label for label, test in rules.items() if not test.race and test.tag is None}
    for package, only_plain in plain_only.items():
        if not only_plain:
            continue


        covered = set()
        for label in plain:
            if rules[label].package != package:
                continue
            if flag_value(rules[label].args, "-test.run") is None:
                skip = flag_value(rules[label].args, "-test.skip")
                covered |= select_go_names(only_plain, None, skip)
            else:
                covered |= whole_of.get(label, set())
        race_labels = ", ".join(sorted(label for label in race if rules[label].package == package))
        for name in sorted(only_plain - covered):
            problems.append(f"//{package}: {name} runs only in a plain build (`//go:build !race`, or its body reads "
                            f"raceEnabled), the race build of {race_labels} runs the package, and no plain target "
                            "runs it: name it in a plain part of the package (its _norace_test)")

    return given.get("--findings")


if __name__ == "__main__":
    emit(problems, main())
    sys.exit(1 if problems else 0)

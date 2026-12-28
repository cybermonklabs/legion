#!/usr/bin/env python3
"""The rules that hold the Go test name lists of the Bazel targets current.

The Go test targets split a package's tests between them by name: a part (bazel/go/defs.bzl's
go_test_part) runs the tests its `-test.run` names, and its package's own `<dir>_test` skips
them (the alone rows, the plugin-pack tests, the store-form counts, the web fixture, the test
groups), or a plain part runs what the race build cannot run (the `!race` rows, the source
guards, the pg_stat_statements rows). The lists are written by hand, so a test that is
renamed, moved or added later would leave a list naming nothing, or would run in no target or in
two, and stay green. This program holds the targets' lists, read from Bazel, to these rules:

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
   its package's benchmarks once and no test, and it must give a `-test.bench`, since without
   one the target runs nothing. Each alternative of a target's `-test.bench`, up to its first
   `/` (top_levels), must match a Benchmark its package declares, as one of a `-test.run` must
   match a test (`.` matches each): go test runs no benchmark for a name that matches none,
   and passes.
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
5. A test a part names by its `-test.run` runs in no other Go test target of the package in the
   same build (run_of: the race setting, what the gotags change in the program (program_change),
   gc_goopts and x_defs, and the run's -test.count, -test.cpu and -test.fuzz): no other part of
   that build names it, and a target of that build that runs the package with no -test.run and
   hands tests to its parts by a `-test.skip` takes it in that skip, every part's names, not only
   those it hands over by name.
   Parts may share a top-level test when their selectors and skips prove their subtests disjoint:
   each names other subtests, or one runs the whole test and skips the subtests the other names.
   Unresolved regular-expression overlap is treated as duplicate work rather than assumed
   disjoint.
   Rule 4 holds the skip to the parts' lists from the other side, so a list dropped from the skip,
   or a name two lists take, runs once, not twice. A part of another build runs a test again on
   purpose (pmdoc's tables without inlining, the stamped merge-order tests, a program with the
   server's `testhooks`), and the race build compiles no test of a `//go:build !race` file. Two
   parts may both name a test where each starts a server the other does not and the two servers
   come from one package (other_servers), as PostgreSQL 17 and PostgreSQL 18 do. The skip has no
   such server exception.
   `TestRegistryMoves` in `//tools/moves/registry` also runs in `registry_test`, `registry_fold_test`
   and `registry_format_test`, dispatching disjoint map partitions via Bazel's `TEST_TARGET`
   (`registryTargetOf`). This exception requires both approved public labels and the effective
   Go package `tools/moves/registry`; it exempts no other test or package.
   What rule 5 does not check: a target with no -test.skip runs every test of its package, its
   parts' too, so a skip deleted whole goes unseen; two targets that both run the package with no
   -test.run are not compared; a tagged wrapper (--tagged) is no part, since two of them may run
   one program against different earlier builds, which only their env names, and its own -test.skip
   is not held to its parts, so a name dropped from that skip runs twice unseen; and a build is read
   from the target's attributes and every _test.go file of its directory, not its srcs, env or data.
   A service group is compared by its own label, so a group and one of its members read as two
   servers.
6. Each public `telemetry_containers_*_test` part reserves `resources:memory:1500` or more:
   a part whose store runs two ClickHouse replicas reserves more.
   When the package is present, the graph must contain at least one such public test, so an empty
   enumeration cannot pass.

The targets are every go_test, sh_test, service_test and timed_service_test, standalone
go_test_binary and by-hand sh_binary of //packages/... and //tools/... (go_test_rules), read from
the one answer every graph check reads (bazel_patterns.RuleGraph.load): bazel/test-inventory.sh,
which the ci job runs on each pull request and merge-bot staging push, names through --rules FILE
the answer its own graph checks read. Without --rules, or where FILE does not exist yet, it asks
Bazel. A go_test tagged ci-inner is the inner test of a wrapper (bazel/go/defs.bzl, and
packages/envoy/scripts/defs.bzl's two-build scenarios), which only the wrapper's public test runs.
A by-hand sh_binary owns the untagged binary its data holds too. Each public entry point is read
as its binary's package, race, build and sources with the effective arguments it passes. A shell
service test holds no inner Go test, so it is no target here either.

Two kinds of sh_test run several inner tests, and none of the rules above reads either as a target.
A leg of a Lean model names them in MODELS_DECLARED: check_model_leg holds that to the model
manifest, and the leg's Go tests to the case cap. A test of cmd/faultbinaries names them in its args:
check_fault_binaries wants each inner it holds there once. Both hold the package, race setting and
build_of of a planted fault's binary to those of the baseline it is compared with (check_fault_build), and
neither reads whether it holds the fault's patch.

Two holes need no rule here, since the targets cannot make them: a name an alone list holds that
another package declares too (each package's own target skips only its own list, not the
module's), and a by-name file (a _test.go file whose tests a plain part's -test.run names, such as
the pg_stat_statements rows') that lost its `//go:build !race` (its tests
would then run twice, in the race target and in their part, not nowhere).

Usage: go_name_lists.py [--rules FILE] [--findings FILE]   (run from the repository's root)
BAZEL names the Bazel command to run (default: bazel). Prints each problem, and exits 1 on any.
--findings FILE writes the same problems framed by their lengths (write_findings), which a reader
takes back whole (read_findings) however a problem's own text reads.
"""

import ast
from functools import cache
import io
import itertools
import json
import os
import re
import stat
import sys
import tokenize
import zlib
from pathlib import Path
from typing import NamedTuple

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(Path(__file__).resolve().parent), str(REPO_ROOT / "bazel")]
import bazel_patterns  # noqa: E402
from bazel_patterns import LABEL_VARIABLE, bazel_args, flag_value, manifest_of, named_test_args  # noqa: E402
from go_build_tags import compiled, compiled_files  # noqa: E402
from go_build_tags import decode_stream, go  # noqa: E402



GOOS, GOARCH = "linux", "amd64"
PLUGIN_PACK_FILE = Path("packages/daemon/internal/daemon/agentmodels_omp_test.go")
PLUGIN_PACK_TARGET = "//packages/daemon/internal/daemon:daemon_plugin_pack_test"
TELEMETRY_PACKAGE = "packages/envoy/internal/dispatch/telemetry"
TELEMETRY_MEMORY_MB = 1500
TELEMETRY_MEMORY_TAG = f"resources:memory:{TELEMETRY_MEMORY_MB}"
RESERVATION_TAG = "resources:memory:"
REGISTRY_MAP_TEST = "TestRegistryMoves"
REGISTRY_MAP_TARGETS = frozenset({
    "//tools/moves/registry:registry_test",
    "//tools/moves/registry:registry_fold_test",
    "//tools/moves/registry:registry_format_test",
})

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
    """`text` with every comment, string and rune literal (GO_NOT_CODE) blanked out and its
    newlines kept, in one substitution in the regular expression engine: over the 231 M characters
    of every .go file git tracks, a Python loop over each character took 35 s, this 7 s."""
    return GO_NOT_CODE.sub(lambda found: NOT_NEWLINE.sub(" ", found.group()), text)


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
    """Parse each compiled source once for the declared and build-specific name checks."""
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


@cache
def program_files(package: str, gotags: tuple) -> dict:
    """{directory: frozenset of Go files} of the test program of `package` under `gotags`: the
    package with its tests, and each package of this repository that they import. A package of
    another module is left out, since a runner need not hold that module."""
    module = module_of(Path(package))
    listing = go(module, ["list", "-e", "-deps", "-test", "-json=Dir,GoFiles,CgoFiles", "-tags", ",".join(gotags),
                          f"./{Path(package).resolve().relative_to(module.resolve()).as_posix()}"],
                 GOOS=GOOS, GOARCH=GOARCH, GOPROXY="off", CGO_ENABLED="1")
    files: dict = {}
    for listed in decode_stream(listing):
        directory = Path(listed.get("Dir") or "/").resolve()
        if directory.is_relative_to(REPO_ROOT):
            files.setdefault(directory, set()).update(
                name for field in ("GoFiles", "CgoFiles") for name in listed.get(field) or [] if "/" not in name)
    if not files:
        raise ValueError(f"{package}: go list names no Go file of its tests under the tags {','.join(gotags) or 'none'}")
    return {directory: frozenset(names) for directory, names in files.items()}


@cache
def program_change(package: str, gotags: tuple) -> frozenset:
    """What `gotags` change in the test program of `package` (rule 5): each (directory, file) that
    the program holds without them and loses, and each that a package of it gains and that is no
    _test.go file. Two tag lists that change the same files make one build, whatever the tags are
    called. An added test file counts as no change, though its init or TestMain can alter how the
    other tests run, as cmd/dispatch's `memory` file sets their parallelism: they are still the
    same tests of the same code."""
    if not gotags:
        return frozenset()
    without, held = program_files(package, ()), program_files(package, gotags)
    return frozenset((directory, name) for directory, files in without.items()
                     for name in files ^ held.get(directory, frozenset())
                     if name in files or not name.endswith("_test.go"))


def built_tests(builds: set) -> dict:
    """{(package, gotags, race): frozenset of test names} for each build of `builds` (rule 5): the
    tests of the package's _test.go files that `go list` lists under the build's gotags, and under
    the race tag too for a race build, as the race build sets it, with CGO_ENABLED=1. A test of a
    `//go:build !race` file is no test of a race build, a test of a file of another tag is none of
    an untagged build, and a test that a race file and a !race file both declare is one of each."""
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
GO_TEST_ROOTS = ("//packages/", "//packages:", "//tools/", "//tools:")


def go_test_rules(saved=None, *, graph=None) -> dict:
    """{label: rule as the query prints it} for each Go test target (GO_TEST_KIND), read from the
    graph the other graph checks read (bazel_patterns.RuleGraph.load, from the file `saved` names
    where bazel/test-inventory.sh shares one), not from a query of its own:
    kind("(go|sh|service|timed_service)_test|go_test_binary|sh_binary|service_test_binary rule",
    //packages/... + //tools/...) except labels(binaries, kind("^rig_binaries rule$",
    //packages/...)), and except the service and test of each service test that leaves out, and
    of theirs."""
    if graph is None:
        try:
            graph = bazel_patterns.RuleGraph.load(saved)
        except bazel_patterns.QueryFailed as error:
            raise SystemExit(f"go_name_lists.py: {error}") from None
    rig = {label for name, rule in graph.rules.items()
           if rule.kind == "rig_binaries" and name.startswith(("//packages/", "//packages:"))
           for label in graph.values(name, "binaries")}



    walk = list(rig)
    while walk:
        label = walk.pop()
        if label in graph.rules and graph.rules[label].kind in ("service_test", "timed_service_test", "service_test_binary"):
            package = label[2:].partition(":")[0]
            for attr in ("service", "test"):
                for value in graph.values(label, attr):
                    if (part := absolute(value, package)) not in rig:
                        rig.add(part)
                        walk.append(part)
    return {name: {"name": name, "ruleClass": rule.kind, "attribute": list(rule.attrs.values())}
            for name, rule in graph.rules.items()
            if name.startswith(GO_TEST_ROOTS) and GO_TEST_KIND.search(f"{rule.kind} rule") and name not in rig}


FAULT_BINARIES = "//tools/models/cmd/faultbinaries:faultbinaries"
TEST2JSON = "//bazel/go:test2json"
FAULT_FLAGS = ["--test2json", f"$(rootpath {TEST2JSON})", "--import-path", "--run", "--baseline"]
GO_WRAPPER = "//bazel/go:wrapper.sh"
MODELS_RUN = ["bash", "tests/models/matrix-leg.sh", "run", "$${TEST_SRCDIR}/_main/$(rootpath //tools/models/cmd/models)"]


class GoTest(NamedTuple):
    """A public Go test run: its binary's package, effective arguments, race setting, wrapper
    tag, build options, sources and servers. opt_in marks a by-hand entry point, and a target
    tagged ci-excluded: CI runs neither. A tagged wrapper runs only the tests its tag adds."""

    package: str
    args: list
    race: bool
    tag: str | None
    build: tuple
    sources: tuple = ()
    opt_in: bool = False
    services: frozenset = frozenset()


def absolute(label: str, package: str) -> str:
    """A label written in a BUILD file of `package` (`:name`, `name`, `//p`, `//p:name`), as
    //p:name; another repository's label as written."""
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
    return string_dict(attributes, "env")


def string_dict(attributes: dict, name: str) -> dict:
    return {entry.get("key"): entry.get("value", "") for entry in attributes.get(name, {}).get("stringDictValue", [])}


def build_of(attributes: dict) -> tuple:
    """What a go_test compiles its binary with beside its sources and race (rule 5): its gotags, as
    a set, since their order changes nothing, its gc_goopts and its x_defs. Two builds that differ in
    the last two are two programs, so a test may run in each: pmdoc's tables with inlining and
    without it, the merge-order shape tests stamped and unstamped. Two that differ in their gotags
    are two only where program_change tells them apart."""
    return (tuple(sorted(set(bazel_patterns.built_gotags(strings(attributes, "gotags"))))), tuple(strings(attributes, "gc_goopts")),
            tuple(sorted(string_dict(attributes, "x_defs").items())))


def check_model_inner(label, package, data, held, inners, raw):
    """Precompiled model tests take their selection from the CI model manifest."""
    try:
        declaration = json.loads(raw)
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
                    for key, _, path, _, in_ci in model_go_tests())
        ):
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
    """An object of MODELS_DECLARED, with each name once. The models command, which is Go, merges a field given
    twice and takes its name in any case, some letters outside ASCII included, and Bazel expands a
    $(rootpath ...) in a name. So check_model_leg takes a field of small letters, digits and _ alone: another
    spelling would name a binary that only the models command reads. What Bazel expands inside a value, such
    as a Make variable in an import path, is not read here."""
    held = dict(pairs)
    if len(held) != len(pairs):
        raise ValueError("an object of the declaration gives a name twice")
    return held


def check_model_leg(label, package, attributes, held, inners, rules):
    """A Lean model's leg test runs the binaries that MODELS_DECLARED names, and its data holds those of
    the whole model. So the declaration gives the Go tests that the model's ci legs and planted faults
    need, and each Go fault with its patch and go_test, as the model manifest does; the inner tests in
    data are exactly these; the binary of a fault is held to that of its go_test (check_fault_build); the
    converter, which starts each binary, is TEST2JSON; and a leg that runs Go tests runs them under the
    case cap."""
    env, data = env_of(attributes), strings(attributes, "data")

    def labelled(text):
        return absolute(LABEL_VARIABLE.fullmatch(text)[1], package)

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
        problems.append(f"{label}: its MODELS_DECLARED or MODELS_LEG_GO_RUN cannot be read: each Go test and Go fault "
                        "needs the label of its binary, and a Go fault its patch and baseline, with each field given "
                        "once and in small letters, digits and _ alone")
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
    patterns = "|".join(sorted(tests[test][1] for test in legs[leg]))
    if {run} != ({(binaries[test], patterns) for test in legs[leg]} or {None}):
        problems.append(f"{label}: its go_runs differ from the Go tests the model manifest gives its leg")
    if legs[leg] and ("go-case-cap" not in strings(attributes, "tags") or GO_WRAPPER not in data
                      or env.get("LEGION_MODELS_GO_EXEC") != f"$(rlocationpath {GO_WRAPPER})"):
        problems.append(f"{label}: its leg runs Go tests without {GO_WRAPPER} and the tag go-case-cap "
                        "(model_go_case_cap), so no case of them has a time limit")


def check_fault_build(label, fault, baseline, rules):
    """The binary of a planted fault has the package, race setting and build_of of the baseline it is compared
    with. In another build a test can fail without the patch, and that would count as a caught fault. The graph
    gives these as a run without --config builds them. It prints a race setting that is a select() of several
    values with no value, which is refused here. It prints any other select() without its conditions, x_defs is
    read with one value for each name, and tags that hold testhooks twice are read as testhooks alone
    (built_gotags), so a different build written in one of these ways can read as the same, and the same
    build as a different one where only a branch that is not taken differs. No other option, such as
    gc_linkopts, is read."""
    builds = []
    for binary in (fault, baseline):
        attributes = attributes_of(rules[binary])
        race = attributes.get("race", {}).get("stringValue")
        builds.append((binary[2:].partition(":")[0], race and race == "on", *build_of(attributes)))
    differ = [name for name, planted, plain in zip(("package", "race", "gotags", "gc_goopts", "x_defs"), *builds)
              if planted is None or planted != plain]
    if differ:
        problems.append(f"{label}: the binary of a planted fault, {fault}, and its baseline {baseline} are not seen to "
                        f"have the same {', '.join(differ)}, so a test that fails in the first can fail without the "
                        "fault's patch")


def check_fault_binaries(label, package, args, held, rules):
    """A test of cmd/faultbinaries runs one pattern in a baseline and in the binary of each planted
    fault. Its flags stand first, since it reads none after its first plain word, and --baseline is the
    last. The words from there on are those binaries, so they name each inner it holds once, and each
    fault's is held to the baseline (check_fault_build)."""
    words = target_args(label, args)
    binaries = [LABEL_VARIABLE.fullmatch(word) for word in words[7:]]
    if (words[:3] + words[4:7:2] != FAULT_FLAGS or len(binaries) < 2 or not all(binaries)
            or sorted(absolute(binary[1], package) for binary in binaries) != sorted(held)):
        problems.append(f"{label}: its args do not name a baseline and then each other inner test it holds once, "
                        f"after {', '.join(FAULT_FLAGS)} in that order, so the binaries it compares cannot be read")
        return
    baseline, *faults = (absolute(binary[1], package) for binary in binaries)
    for fault in faults:
        check_fault_build(label, fault, baseline, rules)


def target_args(label: str, args) -> list:
    """A target's args as Bazel tokenizes them. Quoting Bazel refuses is a problem of the target, and
    its words stand as they are written."""
    try:
        return bazel_args(args)
    except ValueError as error:
        problems.append(f"{label}: Bazel cannot tokenize its args: {error}")
        return list(args)


def go_tests(saved=None, *, graph=None) -> dict:
    """Each public Go test run, including by-hand entry points, by label: label -> GoTest.

    A caller can supply an already evaluated, scoped graph instead of the full CI inventory.

    A go_test not tagged ci-inner is itself. An sh_test holds its inner in data and names it in
    its args or LEGION_WRAPPED_TEST. A by-hand sh_binary owns its untagged go_test_binary the
    same way. A service_test or timed_service_test holds the inner in data; its args are the Go
    arguments, or the tagged/checked wrapper's arguments. A timed service has the deadline and
    service executable before those arguments. Internal service and runner tests are not
    independent targets.
    """
    tests, inners, wrappers, services = {}, {}, [], []
    internal, rules = set(), go_test_rules(saved, graph=graph)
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

        if "//bazel/go:shard-partition-check.sh" in strings(attributes, "srcs"):
            continue
        tags = strings(attributes, "tags")
        if (label.startswith(f"//{TELEMETRY_PACKAGE}:telemetry_containers_")
                and label.endswith("_test") and "ci-inner" not in tags):
            telemetry_parts += 1
            reserved = [int(tag[len(RESERVATION_TAG):]) for tag in tags
                        if tag.startswith(RESERVATION_TAG) and tag[len(RESERVATION_TAG):].isdigit()]
            if max(reserved, default=0) < TELEMETRY_MEMORY_MB:
                problems.append(f"{label}: its public target lacks {TELEMETRY_MEMORY_TAG} or more")
        if rule.get("ruleClass") in ("go_test", "go_test_binary"):
            test = GoTest(package, strings(attributes, "args"),
                          attributes.get("race", {}).get("stringValue") == "on", None, build_of(attributes),
                          tuple(strings(attributes, "srcs")))
            if "ci-inner" in tags or label in held_by_hand:
                inners[label] = test
            else:
                tests[label] = test._replace(args=target_args(label, test.args))
        elif rule.get("ruleClass") in ("service_test", "timed_service_test", "service_test_binary"):
            kind = rule["ruleClass"]
            for attr in ("test", "service"):
                value = attributes.get(attr, {}).get("stringValue")
                if value:
                    internal.add(absolute(value, package))
            services.append((label, package, kind, strings(attributes, "args"), strings(attributes, "data")))
        elif rule.get("ruleClass") == "sh_test" or label in by_hand:
            env = env_of(attributes)
            wrappers.append((label, package, strings(attributes, "args"), strings(attributes, "data"),
                             env.get("LEGION_WRAPPED_TEST", ""), env.get("MODELS_GO_TEST_BINARY"), attributes))
    for label, package, args, data, wrapped, model_binary, attributes in wrappers:
        if label in internal:
            continue
        held = [item for item in data if item in inners]
        if "MODELS_DECLARED" in env_of(attributes):
            check_model_leg(label, package, attributes, held, inners, rules)
            continue
        if strings(attributes, "srcs") == [FAULT_BINARIES]:
            check_fault_binaries(label, package, args, held, rules)
            continue
        if model_binary is not None:
            check_model_inner(label, package, data, held, inners, model_binary)
            continue
        if not held:
            continue
        args = target_args(label, args)
        named = [(at, target)
                 for at, word in enumerate(args)
                 if (variable := LABEL_VARIABLE.fullmatch(word))
                 and (target := absolute(variable.group(1), package)) in held]
        variable = LABEL_VARIABLE.fullmatch(wrapped)
        in_env = absolute(variable.group(1), package) if variable else None
        in_env = in_env if in_env in held else None
        if len(named) + bool(in_env) != 1:
            how = ("in no $(rootpath ...) and its env in no LEGION_WRAPPED_TEST" if not named and not in_env
                   else "in more than one $(rootpath ...)" if len(named) > 1
                   else "in a $(rootpath ...) and its env in LEGION_WRAPPED_TEST too")
            problems.append(f"{label}: its data holds the inner test {', '.join(held)}, and its args name it {how}, "
                            "so what it passes the inner cannot be read: name the inner once, ahead of the "
                            "inner's arguments")
            continue
        if in_env is not None:
            if len(args) > 1 and args[0].isdigit() and LABEL_VARIABLE.fullmatch(args[1]):
                args = args[2:]
            inner = inners[in_env]
            tests[label] = inner._replace(args=args)
            continue
        at, inner_label = named[0]
        inner = inners[inner_label]
        before, passed = args[:at], args[at + 1:]
        tag = None
        if "--tagged" in before and before.index("--tagged") + 2 < len(before):
            tag = before[before.index("--tagged") + 2]
        tests[label] = inner._replace(args=named_test_args(before) + passed, tag=tag)
    for label, package, kind, args, data in services:
        if label in internal:
            continue
        held = [item for item in data if item in inners]
        if not held:
            continue
        if len(held) != 1:
            problems.append(f"{label}: its data holds {len(held)} inner Go tests, expected one")
            continue
        args = target_args(label, args)
        service = rules.get(label, {})
        if kind == "timed_service_test":
            service_label = attributes_of(service).get("service", {}).get("stringValue", "")
            service = rules.get(absolute(service_label, package), {}) if service_label else {}
        runner_label = attributes_of(service).get("test", {}).get("stringValue", "")
        runner = rules.get(absolute(runner_label, package), {}) if runner_label else {}
        if (service.get("ruleClass") not in ("service_test", "service_test_binary")
                or runner.get("ruleClass") not in ("sh_test", "sh_binary")
                or held[0] not in strings(attributes_of(runner), "data")):
            problems.append(f"{label}: its service does not name a runner holding the inner Go test")
            continue
        inner = inners[held[0]]
        if kind == "timed_service_test":
            if len(args) < 2 or not args[0].isdigit() or not LABEL_VARIABLE.fullmatch(args[1]):
                problems.append(f"{label}: timed service arguments lack the deadline and service executable")
                continue
            args = args[2:]
        named = [at for at, word in enumerate(args)
                 if (variable := LABEL_VARIABLE.fullmatch(word)) and absolute(variable.group(1), package) == held[0]]
        if len(named) > 1:
            problems.append(f"{label}: its args name the inner Go test more than once")
            continue
        if not named and ("--tagged" in args or "--check" in args):
            problems.append(f"{label}: its service wrapper arguments do not name the inner Go test")
            continue
        tag = None
        if named:
            at = named[0]
            before, args = args[:at], args[at + 1:]
            if "--tagged" in before and before.index("--tagged") + 2 < len(before):
                tag = before[before.index("--tagged") + 2]
            args = named_test_args(before) + args
        servers = frozenset(absolute(item, package) for item in strings(attributes_of(service), "services"))
        tests[label] = inner._replace(args=args, tag=tag, services=servers)
    if graph is None and Path(TELEMETRY_PACKAGE).is_dir() and not telemetry_parts:
        problems.append(f"//{TELEMETRY_PACKAGE}: no container parts were found in the test graph")
    return {label: test._replace(opt_in=label in opt_in) for label, test in tests.items()}


def alternatives(pattern: str) -> list:
    """The alternatives of an anchored `^(A|B)$` (bazel/go/defs.bzl's anchored) or `^(?:A|B)$`, else the
    pattern."""
    whole = re.fullmatch(r"\^\((?:\?:)?(?!\?)([^(]*)\)\$", pattern)
    return whole.group(1).split("|") if whole else [pattern]


def unread_filter(pattern: str) -> str | None:
    """Why this check cannot read a Go testing selector, or None where it can. Go takes a list whose group
    has a flag or a name (`^(?i:A|B)$`), which alternatives does not split, so a name of it that no test
    has would pass; and forms that Python's re does not compile."""
    for top in top_levels(pattern):
        if re.fullmatch(r"\^\(\?(?!:)[^(]*\)\$", top):
            return "a group with a flag or a name, whose names it does not look up one by one"
        for alternative in alternatives(top):
            try:
                re.compile(alternative)
            except re.error as error:
                return str(error) if alternative == pattern else f"{error} of {alternative!r}"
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


def run_same_case(name: str, first, first_skip, second, second_skip) -> bool:
    """Whether two parts, each given by its selections of the test `name` and its skip, can run the
    same case of it."""
    return any(all(patterns_overlap(left, right) for left, right in zip(a, b))
               and not skipped_selection(name, b, first_skip) and not skipped_selection(name, a, second_skip)
               for a in first for b in second)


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
READ_FLAGS = ("-test.run", "-test.skip", "-test.bench", "-test.count", "-test.cpu", "-test.fuzz")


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


def read_args(label: str, args) -> list:
    """The flags of READ_FLAGS `args` give a Go test binary, as args that flag_value reads: Go's
    reading (go_flag). Where that reading fails, or differs from flag_value's plain scan of the
    words, the target has a problem, and the scan's reading stands, so that what the scan finds
    is still checked."""
    read, found = [], []
    for flag in READ_FLAGS:
        plain = flag_value(args, flag)
        try:
            value = go_flag(args, flag)
        except ValueError as error:
            found.append(f"{label}: Go cannot read its args: {error}")
            value = plain
        if plain is not None and value != plain:
            found.append(f"{label}: Go reads its {flag} as {value!r} and a scan of its words as {plain!r}: give "
                         f"{flag} once, ahead of every word that is no flag, and write each other flag's value "
                         "with =")
            value = plain
        if value is not None:
            read += [flag, value.replace("$", "$$")]
    problems.extend(dict.fromkeys(found))
    return read


def run_of(test: GoTest) -> tuple:
    """What two targets of one package must share for a test both run to run twice (rule 5): the race
    build, the rest of the build (build_of), and the run's shape: its -test.count, where 1, go
    test's default, is none; its -test.cpu, where an empty one is go test's default; and its
    -test.fuzz, where an empty one fuzzes nothing. A test run ten times, on other GOMAXPROCS
    values, or fuzzed is another run of it. Of the gotags, only what they change in the program
    counts (program_change), so no target leaves the comparison by a tag's name."""
    count = flag_value(test.args, "-test.count")
    count = None if count is None or count.strip() == "1" else count.strip()
    gotags, *options = test.build
    build = (program_change(test.package, gotags), *options)
    return (test.race, build, count, (flag_value(test.args, "-test.cpu") or "").strip() or None,
            flag_value(test.args, "-test.fuzz") or None)


def shared_registry_map_test(package: str, name: str, first: str, second: str) -> bool:
    """Whether registry targets share their package's TestRegistryMoves by dispatching disjoint maps."""
    return (package == "tools/moves/registry" and name == REGISTRY_MAP_TEST
            and first in REGISTRY_MAP_TARGETS and second in REGISTRY_MAP_TARGETS)


def other_servers(first: GoTest, second: GoTest) -> bool:
    """Whether each of two targets starts a server the other does not and the two come from one
    package, as two versions of PostgreSQL do, so a test both run is run against each on purpose
    (rule 5). A target that only adds a server to the other's runs the test again on the same one."""
    def packages(services: frozenset) -> set:
        return {service.rpartition(":")[0] for service in services}

    return not packages(first.services - second.services).isdisjoint(packages(second.services - first.services))


def model_go_tests() -> list:
    """The model manifest's Go test patterns and whether a CI property runs each one."""
    manifest = json.loads(Path("tests/models/manifest.json").read_text())
    tests = []
    for model in manifest["models"]:
        ci_tests = {prop["go_test"] for prop in model["properties"]
                    if prop.get("go_test") and (not prop.get("depths") or "ci" in prop["depths"])}
        for test in model.get("go_tests", []):
            package = (Path(test["module"]) / test["package"]).as_posix()
            tests.append((model["id"], test["name"], package, test["run"], test["name"] in ci_tests))
    return tests


def lean_model(model) -> tuple:
    """What the model manifest gives a Lean model, the one kind for which the models command reads
    MODELS_DECLARED: the Go tests of each ci leg, {leg: [go_test]}; the planted faults that a Go test
    must catch, whose property has a go_test and no theorem, {fault: (patch, go_test)}; and the package
    and pattern of each Go test, {go_test: (package, run)}."""
    manifest = json.loads(Path("tests/models/manifest.json").read_text())
    entry = next((entry for entry in manifest["models"] if entry["id"] == model and entry.get("kind") == "lean"), {})
    legs = {leg["name"]: leg.get("go_tests", []) for leg in entry.get("depths", {}).get("ci", {}).get("legs", [])}
    caught = {prop["name"]: prop["go_test"] for prop in entry.get("properties", [])
              if prop.get("go_test") and not prop.get("theorem")}
    faults = {fault["name"]: (fault["patch"], caught[fault["violates"]])
              for fault in entry.get("faults", []) if fault.get("violates") in caught}
    tests = {test["name"]: ((Path(test["module"]) / test["package"]).as_posix(), test["run"])
             for test in entry.get("go_tests", [])}
    texts = [*tests, *faults, *caught.values(), *(test for names in legs.values() for test in names),
             *(run for _, run in tests.values()), *(patch for patch, _ in faults.values())]
    if not all(isinstance(text, str) for text in texts):
        raise TypeError("a name, a run pattern or a patch is no string")
    return legs, faults, tests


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
    rules = {label: test._replace(args=read_args(label, test.args))
             for label, test in go_tests(given.get("--rules")).items()}
    group_files = sorted(Path("packages").glob(TEST_GROUPS))
    model_tests = model_go_tests()
    # The targets of a package are held against one another, so without one of them the rules below would
    # find faults in the others that are none.
    refused = set()
    for label, test in sorted(rules.items()):
        for flag in ("-test.run", "-test.skip", "-test.bench"):
            if (pattern := flag_value(test.args, flag)) and (reason := unread_filter(pattern)):
                problems.append(f"{label}: this check cannot read its {flag} {pattern!r} ({reason}), so it checks no "
                                f"target of {test.package}: write the list with anchored() of bazel/go/defs.bzl")
                refused.add(test.package)
    for model, name, package, pattern, _ in model_tests:
        if reason := unread_filter(pattern):
            problems.append(f"tests/models/manifest.json: this check cannot read the run {pattern!r} of {model} "
                            f"go_tests {name} ({reason}), so it checks no target of {package}: write the names as "
                            "^(TestA|TestB)$")
            refused.add(package)
    any_race = any(test.race for test in rules.values())
    rules = {label: test for label, test in rules.items() if test.package not in refused}
    model_tests = [test for test in model_tests if test[2] not in refused]
    needed = {test[2] for test in model_tests}
    needed |= {
        test.package
        for test in rules.values()
        if any(flag_value(test.args, flag) is not None for flag in ("-test.run", "-test.skip", "-test.bench"))
    } | {groups.parent.as_posix() for groups in group_files}
    declared, benchmarks = declared_by_package(needed)
    selections_of: dict = {}

    for label, test in sorted(rules.items()):
        package, args = test.package, test.args
        bench = flag_value(args, "-test.bench")
        for alternative in undeclared(bench, benchmarks[package]) if bench else ():
            problems.append(f"{label}: its -test.bench names {alternative}, which no _test.go file of "
                            f"{package} that a linux/amd64 build compiles declares as a benchmark, so it runs "
                            "none: follow the rename, or take the name out of the list")
        pattern = flag_value(args, "-test.run")
        if pattern is None:
            continue
        if pattern == NO_TESTS:
            if not bench:
                problems.append(f"{label}: its -test.run ^$ runs no test, and it gives no -test.bench, so it runs "
                                "nothing: give it the benchmarks it runs, or a list of its tests")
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
    model_selections: dict = {}
    for model, name, package, pattern, in_ci in model_tests:
        for alternative in undeclared(pattern, declared[package]):
            problems.append(f"tests/models/manifest.json: {model} go_tests {name} names {alternative}, which "
                            f"no _test.go file of {package} that a linux/amd64 build compiles declares")
        if in_ci:
            for test, found in selections(pattern, declared[package]).items():
                model_selections.setdefault((package, test), []).extend(found)

    race = {label for label, test in rules.items() if test.race}
    if not any_race:
        problems.append('no go_test of //packages/... or //tools/... sets race = "on", so the rule of the tests '
                        "only a plain run covers reads no race target")
    plain_only: dict = {}
    for package in sorted({rules[label].package for label in race}):
        try:
            plain_only[package] = set().union(*map(race_impossible_tests_of, sorted(Path(package).glob("*_test.go"))))
        except ValueError as error:
            problems.append(str(error))

    for label, (package, args, *_) in sorted(rules.items()):
        pattern = flag_value(args, "-test.skip")
        if pattern is None:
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

    parts_of: dict = {}
    for label, test in sorted(rules.items()):
        if test.tag is None and label in selections_of:
            parts_of.setdefault(test.package, []).append(label)
    build_tests = built_tests({(test.package, test.build[0], test.race)
                               for test in rules.values() if test.tag is None and test.package in parts_of})
    runs = {label: selections_of[label].keys() & build_tests[(rules[label].package, rules[label].build[0], rules[label].race)]
            for parts in parts_of.values() for label in parts}
    for package, parts in sorted(parts_of.items()):
        for label, test in sorted(rules.items()):
            skip = flag_value(test.args, "-test.skip")
            if test.package != package or test.tag is not None or label in selections_of or skip is None:
                continue
            compiled_here = build_tests[(package, test.build[0], test.race)]
            for part in parts:
                if run_of(rules[part]) != run_of(test):
                    continue
                for name in sorted(runs[part] & compiled_here):
                    left = [case_name(name, selection) for selection in selections_of[part][name]
                            if not skipped_selection(name, selection, skip)]
                    if not left or shared_registry_map_test(package, name, label, part):
                        continue
                    problems.append(f"{label}: its -test.skip does not take {', '.join(left)}, which {part} runs by its "
                                    "-test.run in the same build, so CI runs it in both: take it in the skip, or out of "
                                    "the part's list")
        for first, second in itertools.combinations(parts, 2):
            if run_of(rules[first]) == run_of(rules[second]) and not other_servers(rules[first], rules[second]):
                for name in sorted(runs[first] & runs[second]):
                    if shared_registry_map_test(package, name, first, second):
                        continue
                    if not run_same_case(name, selections_of[first][name], flag_value(rules[first].args, "-test.skip"),
                                         selections_of[second][name], flag_value(rules[second].args, "-test.skip")):
                        continue
                    problems.append(f"//{package}: {name} is in the -test.run of both {first} and {second}, which "
                                    "run it in the same build, so CI runs it twice: take it out of one of the lists")
    return given.get("--findings")


if __name__ == "__main__":
    emit(problems, main())
    sys.exit(1 if problems else 0)

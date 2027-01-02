"""The daemon rollback check of a pull request (.github/workflows/daemon-rollback.yaml).

plan BASE MERGE   says which of the workflow's checks the merge needs, as migrations= and
                  templates= lines in GITHUB_OUTPUT (else on standard output).
fixture MERGE     commits one migration after the merge, which changes nothing a test reads, and
                  checks that commit out: the successor of the template replay.
wait              in ci.yaml's ci job: when the tested merge needs a check, waits for the Daemon
                  rollback run of the pull request's head and passes only when each job the
                  merge needs passed. It reads the run's title and jobs from the merge's
                  daemon-rollback.yaml, the file the run used.
"""

import collections
import datetime
import http.client
import json
import os
import posixpath
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

MIGRATIONS = "packages/daemon/internal/store/migrations/"
WORKFLOW = "daemon-rollback.yaml"
WORKFLOW_PATH = ".github/workflows/" + WORKFLOW
# The checker that the static check and both replays build.
CHECKER = "packages/daemon/cmd/migration-rollback-check/"
# The check itself: a change to it runs every job, so the pull request shows what the change does.
# images.MODULE.bazel holds the PostgreSQL image that the replays run on.
CHECK = (
    CHECKER,
    ".github/scripts/ci-daemon-rollback.py",
    ".github/scripts/release-check-daemon-rollback.sh",
    ".github/scripts/release-plan.sh",
    ".github/scripts/release-rollback-target.sh",
    WORKFLOW_PATH,
    "bazel/images/images.MODULE.bazel",
)
# ci.yaml's step that runs the wait is part of the check too. ci.yaml is not in CHECK, because most of
# its changes are not to that step: plan compares the step at the base and at the merge.
CI = ".github/workflows/ci.yaml"
CI_JOB = "ci"
WAIT_STEP = "Wait for the daemon rollback check"
REGULAR_FILE = (b"100644", b"100755")
# The plan job's outputs, in the order plan returns them. Each gates the jobs whose if: reads it. ci's wait
# runs the base's copy, which refuses a job gated by a key it does not give, and a true key that gates no
# job: a new key takes two pull requests. The first adds it here, to plan, which gives it false, and to the
# plan job's outputs, and lets WorkflowTest's check that each key gates a job leave it out; the second
# gates a job on it, gives it its value, and drops that exception. Removing a key also takes two: while the
# base gives it, the wait needs a job gated on it, and a pull request that changes this check makes every
# key true. The first drops it here and from plan, keeps it among the plan job's outputs set to another
# key's step output, so the job it gates still runs, and lets WorkflowTest's checks leave it out; the
# second gates that job on another key or removes it, removes the output, and drops that exception. A
# rename is an addition, then a removal.
OUTPUTS = ("migrations", "templates")
# The run-name the wait can read: a ready pull request's run title of its number and head, and a draft's
# with a suffix, so that the wait cannot take a draft's run, whose jobs are all skipped.
RUN_NAME = re.compile(
    r"\s*\$\{\{\s*format\(\s*'((?:[^']|'')*)'\s*,\s*github\.event\.pull_request\.number\s*,\s*"
    r"github\.event\.pull_request\.head\.sha\s*,\s*github\.event\.pull_request\.draft\s*&&\s*'((?:[^']|'')*)'"
    r"\s*\|\|\s*''\s*\)\s*\}\}\s*")
# The title's fields: the number, the head and the draft suffix, each needed, and no other brace.
TITLE_FIELDS = {"{0}", "{1}", "{2}"}
# ci's wait runs the base's copy, which reads the merge's WORKFLOW_PATH and waits for that file's runs. A
# concurrency group is shared by every workflow of the repository: the new file needs one of its own, or
# the two runs of each push cancel each other. ci_daemon_rollback_test.py reads the file at its own
# WORKFLOW_PATH, and Bazel gives that test only the files in its data.
WORKFLOW_MOVE = (f"ci's wait runs the base's copy of .github/scripts/ci-daemon-rollback.py, which reads {WORKFLOW_PATH} "
                 "at the merge and waits for its runs: move it in three pull requests. Add the new file, with a "
                 "concurrency group of its own, and keep this one; then set WORKFLOW to the new file's name and "
                 "WORKFLOW_PATH in .github/scripts/ci_daemon_rollback_test.py to its path from the repository root, "
                 "and add the new file to that test's data in BUILD.bazel; then delete this one and its entry in that "
                 "data, and update the docs and comments that name it.")
# The if: of a job that a plan output gates.
GATE = re.compile(r"\s*(?:\$\{\{\s*)?needs\.plan\.outputs\.(\w+)\s*==\s*'true'\s*(?:\}\}\s*)?")

FIXTURE_SLUG = "rollback_check_fixture"
FIXTURE_SQL = """-- The daemon rollback check's fixture (.github/scripts/ci-daemon-rollback.py): the one migration
-- of the template replay, which only daemon-rollback.yaml commits. It changes nothing a test reads.
--
-- begin;
-- comment on table schema_version is null;
-- delete from schema_version where version = {version};
-- commit;
comment on table schema_version is 'the daemon rollback check''s fixture';
"""
IDENTITY = {"GIT_AUTHOR_NAME": "CI", "GIT_AUTHOR_EMAIL": "ci@invalid",
            "GIT_COMMITTER_NAME": "CI", "GIT_COMMITTER_EMAIL": "ci@invalid"}
TIMESTAMP = "%Y%m%d%H%M%S"
# A migration whose version is a TIMESTAMP, such as 20261230195906_claims_boot_relaunch_owed.up.sql.
STAMPED_MIGRATION = re.compile(r"([0-9]{14})_.*\.up\.sql")

# One read a minute: GITHUB_TOKEN's hourly budget is the repository's, shared by every job.
POLL_SECONDS = 60
START_SECONDS = 600
WAIT_SECONDS = 84 * 60

# The template replay runs `go test -c` over replayPackages in the checker's module (replay.go,
# replayMigrations), and each template those tests make takes one more migration. A change to any file
# that build reads can break the next release's replay with no migration of its own (#18075's head
# e5661271: a second template, stopped at an old version, applied 33 of 1). plan selects the template
# replay for a change to the Go dependency closure of: replayPackages with their tests, read from the
# checker's own source; each package under TESTPG, the test-database setup; and the checker, which
# applies the migrations and which release-check-daemon-rollback.sh builds with `go build`, not Bazel, in
# a checkout. `go list -deps` closes the set, in each of the base's and the merge's trees, so a file that
# the merge deletes from the base's closure counts: the replay's packages in the tree git archive writes,
# as the replay's extractTree does, and the checker in the tree a checkout writes (check_out). When the set
# cannot be computed, plan selects the template replay. The closure holds the files go reads to build, and
# the .gitattributes files that git archive reads to write the tree. It also holds the files the replayed
# tests read when they run: each file in the directory of a replayed package or below it, also in a package
# there that no build compiles, and each path that the Go files of the closure name with a string literal,
# or with the string literals that start a call of a Join function, from the directory of that file's
# package or of a replayed package, where the test binary runs. So record's filepath.Join("..", "..", "..",
# "contracts", "fixtures", "dedupe-keys.json") holds that fixture. A path outside those directories that a
# test makes in another way, such as from a walk of the tree or a variable between the literals of a Join,
# is not held.
TESTPG = "packages/daemon/internal/testpg/"
REPLAY_SOURCE = CHECKER + "replay.go"
# The declarations of the checker that name what the replay builds, read from its Go tokens at the package
# level, so a comment or a string that holds one is none (Reviewer19718's R3-L1): `const replayModule =
# "..."`, `const daemon = "..."`, and `var replayPackages = []string{...}`, each element a string literal or
# replayModule + a string literal. Each string literal holds no escape. Each name must have one such
# declaration; any other form leaves the closure unknown.
REPLAY_CONSTANTS = ("replayModule", "daemon")
# Each other mention of those names in the checker's non-test files must only read it (Reviewer19718's
# R4-L1 of round 4): one of replayModule or daemon is an operand, and one of replayPackages is `range
# replayPackages {`, `len(replayPackages)`, or an element `replayPackages[i]` whose address the code does not
# take, through parentheses or not, that no type follows, and that no assignment or increment follows at the
# level of the element's statement, before the statement ends. Any other mention leaves the closure unknown:
# an assignment to it or to an element, a copy into it, a slice of it, its address, a call that takes it
# whole, or another declaration of the name, such as a local variable or constant, a parameter, a result, a
# receiver or a type parameter, also of an array type. So does each len of the checker that is not a call
# of the builtin: a function, a method, a variable or a parameter named len could take the list whole; a
# method declared as len is none of those. A comment or a string that names one is no mention, and neither
# is a field or a method of that name, after a dot, but for len.
REPLAY_PACKAGES_NAME = "replayPackages"
REPLAY_PACKAGES_TYPE = ["=", "[", "]", "string", "{"]
GO_NAME = re.compile(r"[^\W\d]\w*")
# The keywords after which a name is one being declared.
GO_DECLARE = {"var", "const", "type", "func", "import"}
# The tokens that start a type after a name, besides a name or a keyword (GO_NAME): a name that a type
# follows is one being declared, as a parameter, a result, a field or a variable. No operand is followed by
# one of these in code that go compiles but for a product such as replayPackages[0][1] * 2, which then
# leaves the closure unknown.
GO_TYPE_START = {"*", "(", "<-", "..."}
GO_TOKEN = re.compile(r"""
    (?P<space>[ \t\r]+)
  | (?P<newline>\n)
  | (?P<comment>//[^\n]*|/\*.*?\*/)
  | (?P<literal>`[^`]*`|"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)*'|\.?[0-9](?:[eEpP][-+]|[\w.])*)
  | (?P<name>[^\W\d]\w*)
  | (?P<operator>\.\.\.|<<=|>>=|&\^=|&&|\|\||<-|\+\+|--|==|!=|<=|>=|:=|<<|>>|&\^|[-+*/%&|^]=|[-+*/%&|^<>=!~()\[\]{},;.:])
""", re.X | re.S)
# The tokens after which go ends a statement at a line's end (the Go specification, Semicolons).
GO_STATEMENT_END = {"break", "continue", "fallthrough", "return", "++", "--", ")", "]", "}"}
GO_KEYWORDS = {"break", "case", "chan", "const", "continue", "default", "defer", "else", "fallthrough", "for", "func",
               "go", "goto", "if", "import", "interface", "map", "package", "range", "return", "select", "struct",
               "switch", "type", "var"}
GO_ASSIGNMENT = {"=", ":=", "++", "--", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "<<=", ">>=", "&^="}
# The build the replay's runner makes, whatever runs plan: ubuntu's amd64 runner with cgo. An empty GOFLAGS
# is unset to go, which then reads GOFLAGS from its env file (`go env -w`); no runner writes one.
GO_ENV = {"GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "1", "GOFLAGS": ""}
GO_LIST_FIELDS = "ImportPath,Dir,Standard,Module,Match,Deps,Incomplete,Error,DepsErrors,EmbedFiles,GoFiles,CgoFiles"
# The longest the closure of both trees may take, in the plan job and again in ci's wait; then it is
# unknown, and the template replay runs. On GitHub's runner the plan job's took 35 to 80.6 s with go's
# module cache empty, and 7 to 51 s after an earlier listing; ci's wait's took 7 to 42.3 s, and 7 to
# 16 s after an earlier listing (#19718, with Tester19718's runs 53196046592 and 53196046604).
CLOSURE_SECONDS = 300
# git archive, which writes both the replay's tree and plan's, applies each directory's attributes, such
# as export-ignore, to that directory and the directories below it.
GIT_ATTRIBUTES = ".gitattributes"
JSON_SPACE = re.compile(r"\s*")
# Space and comments between Go tokens. A block comment matches in one way only, so space and comments
# before a token that is not there take linear time to refuse (Reviewer19718's R4-L3 of round 4): a lazy
# /\*.*?\*/ in the repeated group matched n adjacent comments in 2^n ways.
GO_GAP = r"(?:\s|//[^\n]*\n|/\*[^*]*\*+(?:[^/*][^*]*\*+)*/)*"
# In Go source: a comment, a rune literal, or a string literal (group 1); or the start of a call of a function
# named Join (group 2), such as filepath.Join, also with a comment before its ( (Reviewer19718's n2 of round
# 3) or space around its dot (Reviewer19718's n-a of round 4). Comments and rune literals are matched only to
# skip them.
GO_STRING = r"""(`[^`]*`|"(?:[^"\\\n]|\\.)*")"""
GO_LITERAL = re.compile(r"""//[^\n]*|/\*.*?\*/|'(?:[^'\\\n]|\\.)*'|""" + GO_STRING + r"|(\." + GO_GAP + "Join" + GO_GAP + r"\()", re.S)
# One argument of such a call that is a string literal alone, and the comma or parenthesis after it.
JOIN_ARGUMENT = re.compile(GO_GAP + GO_STRING + GO_GAP + "([,)])", re.S)
# An escape of an interpreted string literal (the Go specification, String literals), or any other backslash
# and the character after it (group 6), which go refuses there: such as \q, \x1, or \', which only a rune
# literal may hold.
GO_ESCAPE = re.compile(r"""\\(?:([abfnrtv\\"])|([0-7]{3})|x([0-9a-fA-F]{2})|u([0-9a-fA-F]{4})|U([0-9a-fA-F]{8})|(.?))""", re.S)
GO_ESCAPED = {"a": 7, "b": 8, "f": 12, "n": 10, "r": 13, "t": 9, "v": 11, "\\": 92, '"': 34}
# The characters that make a path element a pattern of filepath.Match, as filepath.Glob reads it.
GLOB_PATTERN = re.compile(r"[*?\[\\]")
# The files and directories of a closure, and what it reads, as frozensets: the directories of its packages;
# the files it embeds or builds with (go.mod, go.sum, go.work, go.work.sum); the directories of the packages
# whose tests the replay builds and runs; the paths its Go files name, which those tests may read when they
# run (named_paths); and the patterns its Go files name, which a test may match with filepath.Glob, each as
# (a directory, the patterns of the path elements below it) (named_pattern).
Closure = collections.namedtuple("Closure", "directories files tested reads patterns")


def git(*args, env=None, data=None):
    result = subprocess.run(["git", *args], check=True, stdout=subprocess.PIPE, input=data,
                            env=None if env is None else os.environ | env)
    return result.stdout


def changed_paths(base, merge):
    out = git("diff", "--name-only", "--no-renames", "-z", base, merge)
    return [path for path in os.fsdecode(out).split("\0") if path]


def blobs(commit, paths):
    """Return {path: bytes} for each of paths that commit holds; a path it lacks is left out.

    It reads only what the clone holds, so a file that cannot be read raises: it must not read as a
    file that holds nothing."""
    if not paths:
        return {}
    wanted, oids = set(paths), {}
    for entry in git("--literal-pathspecs", "ls-tree", "-r", "-z", "--full-tree", commit, "--", *paths).split(b"\0"):
        if entry:
            meta, name = entry.split(b"\t", 1)
            path = os.fsdecode(name)
            if path in wanted:
                _, kind, oid = meta.split()
                if kind != b"blob":
                    raise subprocess.CalledProcessError(128, ["git", "ls-tree", commit, "--", path], output=entry)
                oids[path] = oid
    if not oids:
        return {}
    request = b"".join(oid + b"\n" for oid in oids.values())
    out, read = git("cat-file", "--batch", env={"GIT_NO_LAZY_FETCH": "1"}, data=request), {}
    position = 0
    for path in oids:
        end = out.index(b"\n", position)
        header = out[position:end].split()
        if header[-1] == b"missing":
            raise subprocess.CalledProcessError(128, ["git", "cat-file", "--batch"], output=out[position:end])
        size = int(header[2])
        read[path] = out[end + 1:end + 1 + size]
        position = end + 1 + size + 1
    return read


def wait_steps(source):
    """The steps named WAIT_STEP of ci.yaml's CI_JOB in source. Raise ValueError, saying why, when source
    does not parse or has no such job with steps."""
    import yaml

    try:
        document = yaml.safe_load(source)
    except yaml.YAMLError as error:
        raise ValueError(f"does not parse ({error})") from None
    jobs = document.get("jobs") if isinstance(document, dict) else None
    job = jobs.get(CI_JOB) if isinstance(jobs, dict) else None
    steps = job.get("steps") if isinstance(job, dict) else None
    if not isinstance(steps, list):
        raise ValueError(f"has no job {CI_JOB!r} with steps")
    return [step for step in steps if isinstance(step, dict) and step.get("name") == WAIT_STEP]


class ClosureError(Exception):
    """Why the template replay's package closure at a commit is unknown."""


def go_directories(commit):
    """Return (the directories that hold a Go file, the directories that hold a go.mod) at commit."""
    packages, modules = set(), set()
    for name in os.fsdecode(git("ls-tree", "-r", "-z", "--name-only", "--full-tree", commit)).split("\0"):
        if name.endswith(".go"):
            packages.add(posixpath.dirname(name))
        elif posixpath.basename(name) == "go.mod":
            modules.add(posixpath.dirname(name))
    return packages, modules


def ignored_by_go(directory):
    """Whether go never makes a package of directory: it is in a testdata directory, or in one whose name
    starts with a dot or an underscore."""
    return any(part == "testdata" or part.startswith((".", "_")) for part in directory.split("/") if part)


def package_directory(path, packages, modules, closure=frozenset()):
    """Return the directory of the package that path belongs to, or None when it belongs to none.

    A file belongs to the package of the nearest directory above it that holds a Go file or a go.mod,
    outside the directories go ignores, so a data file in a subdirectory belongs to the package above it.
    A directory in closure, which go listed, is a package's."""
    directory = posixpath.dirname(path)
    while True:
        if directory in closure or ((directory in packages or directory in modules) and not ignored_by_go(directory)):
            return directory
        if not directory:
            return None
        directory = posixpath.dirname(directory)


def go_string(literal):
    """The value of a Go string literal, as go reads it: a raw one without its carriage returns, and an
    interpreted one with its escapes decoded, its bytes read as UTF-8. Raise ClosureError for an escape that
    go refuses: one that the specification does not give a string literal, such as \\q, \\x1 or \\'
    (Reviewer19718's n-b of round 4), or one of a byte above 255 or of no Unicode code point (Reviewer19718's
    n1 of round 3)."""
    if literal[0] == "`":
        return literal[1:-1].replace("\r", "")
    text, value, start = literal[1:-1], bytearray(), 0
    for escape in GO_ESCAPE.finditer(text):
        value += text[start:escape.start()].encode()
        named, octal, byte, short, long, other = escape.groups()
        code = None if other is not None else GO_ESCAPED[named] if named else int(octal, 8) if octal else int(byte or short or long, 16)
        if code is None or (octal and code > 255) or ((short or long) and (code > 0x10FFFF or 0xD800 <= code <= 0xDFFF)):
            raise ClosureError(f"the string literal {literal[:80]!r} holds an escape that go refuses: {escape[0]!r}")
        if short or long:
            value += chr(code).encode()
        else:
            value.append(code)
        start = escape.end()
    value += text[start:].encode()
    return value.decode("utf-8", "surrogateescape")


def named_paths(source):
    """The relative paths that source, Go code, may name: each string literal, and the string literals that
    start the arguments of a call of a Join function, joined with slashes without the empty ones, as Go's
    Join drops them."""
    names = set()
    for match in GO_LITERAL.finditer(source):
        literal, join = match.groups()
        if literal:
            names.add(go_string(literal))
        elif join:
            parts, position = [], match.end()
            while argument := JOIN_ARGUMENT.match(source, position):
                parts.append(go_string(argument[1]))
                position = argument.end()
                if argument[2] == ")":
                    break
            if len(parts) > 1:
                names.add("/".join(part for part in parts if part))
    return names


def named_path(name, directory):
    """The repository path that name, taken from directory, names. None for directory itself or a directory
    above it, to which a test joins more before it reads a file, and for a path outside the repository. A
    name that holds a pattern character names this path too, for a test that reads it as it is; as a
    pattern it names what named_pattern gives, also where the pattern's directory is directory or one above
    it, as for "../*/x.json" (Tester19718's round-4 gap)."""
    if not name or name.startswith("/") or "\0" in name:
        return None
    path = posixpath.normpath(posixpath.join(directory, name))
    if path in (".", "..") or path.startswith("../") or path == directory or directory.startswith(path + "/"):
        return None
    return path


def named_pattern(name, directory):
    """(the directory, the patterns of the path elements below it) that name, taken from directory, names as
    a pattern of filepath.Glob (Reviewer19718's R4-L2 of round 4). Glob reads the directory that the elements
    before the first pattern element name, which may be directory itself or one above it, and matches each
    element from there on against the names in one directory, as filepath.Match does (pattern_holds). None
    for a name that holds no pattern element, an absolute one, one outside the repository, or one that Glob
    matches nothing with: a malformed pattern, or an empty, . or .. element after a pattern element, which
    no entry of a directory has. Glob checks the whole pattern with Match(pattern, ""), and each directory
    that it globs, whose last element is one of these, the same way; it splits the pattern at each slash,
    also one in a class, so the regular expression "^[^/]+$" is whole but its element "^[^" is malformed."""
    if name.startswith("/") or "\0" in name or not GLOB_PATTERN.search(name):
        return None
    parts = name.split("/")
    first = next(at for at, part in enumerate(parts) if GLOB_PATTERN.search(part))
    patterns = tuple(parts[first:])
    if any(part in ("", ".", "..") for part in patterns):
        return None
    try:
        for pattern in (name, *patterns):
            go_match(pattern, "")
    except ValueError:
        return None
    path = posixpath.normpath(posixpath.join(directory, *(part for part in parts[:first] if part)))
    if path == ".." or path.startswith("../"):
        return None
    return "" if path == "." else path, patterns


def pattern_holds(path, directory, patterns, partial=False):
    """Whether a Glob of patterns below directory (named_pattern) matches path, or a directory above it. With
    partial, whether a file that the Glob matches may be in or below the directory path: path is at or above
    directory, or below it with each of its elements there that patterns reach matched."""
    if directory and path != directory and not path.startswith(directory + "/"):
        return partial and (not path or directory.startswith(path + "/"))
    rest = path[len(directory):].lstrip("/")
    elements = rest.split("/") if rest else []
    if len(elements) < len(patterns) and not partial:
        return False
    return all(go_match(pattern, element) for pattern, element in zip(patterns, elements))


def go_match(pattern, name):
    """Go's filepath.Match on Linux (path/filepath/match.go): whether name matches the shell pattern, each
    read as the UTF-8 bytes go holds. Raise ValueError where go gives ErrBadPattern. After a part that fails
    to match, also read the rest of the pattern and raise for a malformed part there, as path.Match does and
    filepath.Match does not: so go_match(element, "") checks a whole element for named_pattern."""
    pattern, name = (text.encode("utf-8", "surrogateescape") for text in (pattern, name))
    while pattern:
        star, chunk, pattern = scan_chunk(pattern)
        if star and not chunk:
            # A trailing * matches the rest of the name unless it holds a /.
            return b"/" not in name
        rest, ok = match_chunk(chunk, name)
        # The last chunk must use up the name; else a star before it may match it further on.
        if ok and (not rest or pattern):
            name = rest
            continue
        skipped = False
        if star:
            # The star takes one byte more each time, but no /.
            for at in range(len(name)):
                if name[at:at + 1] == b"/":
                    break
                rest, ok = match_chunk(chunk, name[at + 1:])
                if ok and (pattern or not rest):
                    name, skipped = rest, True
                    break
        if skipped:
            continue
        while pattern:
            _, chunk, pattern = scan_chunk(pattern)
            match_chunk(chunk, b"")
        return False
    return not name


def scan_chunk(pattern):
    """Go's scanChunk: (whether stars start pattern, the chunk after them up to the next star outside a
    class, the rest)."""
    star = False
    while pattern[:1] == b"*":
        pattern, star = pattern[1:], True
    inside, end = False, 0
    while end < len(pattern):
        byte = pattern[end:end + 1]
        if byte == b"\\":
            end += end + 1 < len(pattern)
        elif byte == b"[":
            inside = True
        elif byte == b"]":
            inside = False
        elif byte == b"*" and not inside:
            break
        end += 1
    return star, pattern[:end], pattern[end:]


def match_chunk(chunk, text):
    """Go's matchChunk: (the rest of text, True) when chunk, which holds no star, matches its start, else
    (b"", False). Raise ValueError for a malformed chunk, which it reads to its end also after a mismatch."""
    failed = False
    while chunk:
        failed = failed or not text
        byte = chunk[:1]
        if byte == b"[":
            rune = 0
            if not failed:
                rune, size = decode_rune(text)
                text = text[size:]
            chunk = chunk[1:]
            negated = chunk[:1] == b"^"
            chunk = chunk[negated:]
            matched, ranges = False, 0
            while not (chunk[:1] == b"]" and ranges):
                low, chunk = class_rune(chunk)
                high = low
                if chunk[:1] == b"-":
                    high, chunk = class_rune(chunk[1:])
                matched = matched or low <= rune <= high
                ranges += 1
            chunk = chunk[1:]
            failed = failed or matched == negated
        elif byte == b"?":
            if not failed:
                failed = text[:1] == b"/"
                text = text[decode_rune(text)[1]:]
            chunk = chunk[1:]
        else:
            if byte == b"\\":
                chunk = chunk[1:]
                if not chunk:
                    raise ValueError("a pattern that ends in a backslash")
            if not failed:
                failed = chunk[:1] != text[:1]
                text = text[1:]
            chunk = chunk[1:]
    return (b"", False) if failed else (text, True)


def class_rune(chunk):
    """Go's getEsc: (the rune, the rest of chunk) of one end of a range in a class, or ValueError."""
    if chunk[:1] in (b"", b"-", b"]"):
        raise ValueError("a class with an empty range")
    if chunk[:1] == b"\\":
        chunk = chunk[1:]
        if not chunk:
            raise ValueError("a class that ends in a backslash")
    rune, size = decode_rune(chunk)
    if (rune == 0xFFFD and size == 1) or not chunk[size:]:
        raise ValueError("a class that does not end")
    return rune, chunk[size:]


def decode_rune(data):
    """Go's utf8.DecodeRune: (the rune that data starts with, its size in bytes); (U+FFFD, 1) where data
    starts with no valid UTF-8 sequence, and (U+FFFD, 0) for no data."""
    if not data:
        return 0xFFFD, 0
    for size in (1, 2, 3, 4):
        try:
            return ord(data[:size].decode("utf-8")), size
        except UnicodeDecodeError:
            continue
    return 0xFFFD, 1


def seconds_left(deadline):
    """The seconds before deadline, a time.monotonic() value; raise ClosureError when none are left."""
    left = deadline - time.monotonic()
    if left <= 0:
        raise ClosureError(f"listing the closure took more than {CLOSURE_SECONDS} s")
    return left


def extract(commit, tree, beside, deadline):
    """Write commit's files into the new directory tree, as the replay's extractTree writes a tree."""
    # A blob:none clone, as the plan job's, holds few of the files, and fetches each file it reads by
    # itself. A diff that counts lines fetches the files that beside lacks in one request first.
    subprocess.run(["git", "--literal-pathspecs", "diff", "--numstat", "--no-renames", "--no-textconv", beside,
                    commit], check=True, stdout=subprocess.DEVNULL, timeout=seconds_left(deadline))
    os.mkdir(tree)
    archive = subprocess.Popen(["git", "archive", "--format=tar", commit], stdout=subprocess.PIPE,
                               env=os.environ | {"GIT_NO_LAZY_FETCH": "1"})
    try:
        unpacked = subprocess.run(["tar", "-x", "-C", tree], stdin=archive.stdout, timeout=seconds_left(deadline))
    finally:
        archive.stdout.close()
        archived = archive.wait()
    if archived or unpacked.returncode:
        raise ClosureError(f"git archive {commit} exited {archived}, and tar {unpacked.returncode}")


def check_out(commit, tree, deadline):
    """Write commit's files into the new directory tree as a checkout writes them, as the release check
    builds the checker, when git archive writes any of them another way: it leaves out a path that
    export-ignore applies to, and rewrites a file that export-subst applies to (Reviewer19718's R2-L2).
    Return whether it wrote the tree; when not, the tree that extract writes holds the same files."""
    env = os.environ | {"GIT_INDEX_FILE": tree + ".index", "GIT_NO_LAZY_FETCH": "1"}

    def run(*args, data=None):
        return subprocess.run(["git", *args], env=env, input=data, stdout=subprocess.PIPE, check=True,
                              timeout=seconds_left(deadline)).stdout

    run("read-tree", commit)
    paths = [path for path in run("ls-files", "-z").split(b"\0") if path]
    # git archive asks for the attributes of each directory too, named with a slash at its end.
    folders = set()
    for path in paths:
        end = path.rfind(b"/")
        while end > 0 and path[:end + 1] not in folders:
            folders.add(path[:end + 1])
            end = path.rfind(b"/", 0, end)
    # check-attr -z prints a path, an attribute and its state for each pair; archive acts on "set" alone.
    states = run("check-attr", "--cached", "-z", "--stdin", "export-ignore", "export-subst",
                 data=b"".join(path + b"\0" for path in [*paths, *sorted(folders)])).split(b"\0")[2::3]
    if b"set" not in states:
        return False
    os.mkdir(tree)
    run("--work-tree=" + tree, "checkout-index", "--all", "--force")
    return True


def replay_roots(tree):
    """Return (the directory the replay builds in, the packages it builds as it names them), from the
    checker's non-test Go files in tree."""
    checker = os.path.join(tree, CHECKER)
    found = {name: [] for name in (*REPLAY_CONSTANTS, REPLAY_PACKAGES_NAME)}
    for name in sorted(os.listdir(checker)):
        if name.endswith(".go") and not name.endswith("_test.go"):
            tokens = go_tokens(read_text(os.path.join(checker, name)))
            depths = bracket_depths(tokens)
            for declared, value in replay_declarations(tokens, depths):
                found[declared].append(value)
            replay_names_read(tokens, depths)
    for name, values in found.items():
        if len(values) != 1:
            raise ClosureError(f"{CHECKER} holds {len(values)} package-level declarations of {name} in the form plan reads, not 1")
    module = found["replayModule"][0]
    packages = [(module if prefixed else "") + value for prefixed, value in found[REPLAY_PACKAGES_NAME][0]]
    if not packages:
        raise ClosureError(f"{CHECKER}: replayPackages names no package")
    # replay.go: build = append(build, "./"+strings.TrimPrefix(pkg, replayModule)), in tree/daemon.
    return found["daemon"][0], ["./" + (pkg[len(module):] if pkg.startswith(module) else pkg) for pkg in packages]


def bracket_depths(tokens):
    """The number of parentheses, brackets and braces open before each of tokens."""
    depths, depth = [], 0
    for word in tokens:
        depths.append(depth)
        depth += (word in ("(", "[", "{")) - (word in (")", "]", "}"))
    return depths


def plain_string(word):
    """The value of word when it is a Go string literal in double quotes with no escape, else None."""
    return word[1:-1] if len(word) >= 2 and word[0] == word[-1] == '"' and "\\" not in word else None


def replay_declarations(tokens, depths):
    """Yield (name, value) for each package-level declaration in tokens in a form that replay_roots reads
    (REPLAY_CONSTANTS): a constant's string, or the (replayModule starts it, string) of each element of
    replayPackages. Raise ClosureError for a declaration of replayPackages whose value is not in that form."""
    for at, word in enumerate(tokens):
        if depths[at] or tokens[at - 1:at] != [";"] or word not in ("const", "var"):
            continue
        name = tokens[at + 1] if at + 1 < len(tokens) else ""
        if word == "const" and name in REPLAY_CONSTANTS and tokens[at + 2:at + 3] == ["="] and tokens[at + 4:at + 5] == [";"]:
            value = plain_string(tokens[at + 3])
            if value is not None and (value or name != "daemon"):
                yield name, value
        elif word == "var" and name == REPLAY_PACKAGES_NAME and tokens[at + 2:at + 7] == REPLAY_PACKAGES_TYPE:
            end = tokens.index("}", at + 7) if "}" in tokens[at + 7:] else len(tokens)
            if tokens[end + 1:end + 2] != [";"]:
                raise ClosureError(f"{CHECKER} declares replayPackages in a form plan does not read: "
                                   f"{' '.join(tokens[at:end + 3])[:200]!r}")
            # The elements between the braces, each ended by a comma; gofmt ends the last one with a comma too.
            body = tokens[at + 7:end]
            elements, element = [], []
            for token in body + ([","] if body and body[-1] != "," else []):
                if token != ",":
                    element.append(token)
                    continue
                prefixed = element[:2] == ["replayModule", "+"]
                value = plain_string(element[-1]) if len(element) == 1 + 2 * prefixed else None
                if not value:
                    raise ClosureError(f"{CHECKER}: replayPackages holds {' '.join(element)!r}, not a string literal")
                elements.append((prefixed, value))
                element = []
            yield name, elements


def go_tokens(source):
    """The tokens of source, Go code, without its comments, and with the semicolons that go inserts at the
    end of a line (GO_STATEMENT_END). Raise ClosureError where source holds no Go token."""
    tokens, position, ends = [], 0, False
    while position < len(source):
        match = GO_TOKEN.match(source, position)
        if not match:
            raise ClosureError(f"{CHECKER} holds text that is no Go token: {source[position:position + 40]!r}")
        position, kind, word = match.end(), match.lastgroup, match[0]
        if kind in ("newline", "comment") and "\n" in word:
            if ends:
                tokens.append(";")
            ends = False
        elif kind not in ("space", "comment"):
            tokens.append(word)
            ends = kind == "literal" or word in GO_STATEMENT_END or (kind == "name" and word not in GO_KEYWORDS)
    return tokens


def replay_names_read(tokens, depths):
    """Raise ClosureError unless each mention of replayModule, daemon or replayPackages in tokens, a non-test
    Go file of the checker, other than its package-level declaration, only reads it, and each len is a call
    of the builtin (REPLAY_PACKAGES_NAME)."""
    signatures = signature_tokens(tokens)
    for at, word in enumerate(tokens):
        if word != "len" and word != REPLAY_PACKAGES_NAME and word not in REPLAY_CONSTANTS:
            continue
        before, after = tokens[at - 1] if at else "", tokens[at + 1] if at + 1 < len(tokens) else ""
        if before == "." and word != "len":
            continue
        declared = before in GO_DECLARE or at in signatures or spec_name(tokens, depths, at) or assigned(tokens, at)
        if word == "len":
            read = not declared and before != "." and after == "("
        elif word in REPLAY_CONSTANTS:
            read = package_constant(tokens, depths, at) or not (declared or typed(tokens, at))
        else:
            read = ((not depths[at] and before == "var" and tokens[at + 1:at + 6] == REPLAY_PACKAGES_TYPE)
                    or (not declared and ((before == "range" and after == "{")
                                          or (at >= 2 and tokens[at - 2] == "len" and before == "(" and after == ")")
                                          or (after == "[" and tokens[at + 2:at + 3] != ["]"] and element_read(tokens, at)))))
        if not read:
            raise ClosureError(f"{CHECKER} uses {word} in a form plan does not read: {' '.join(tokens[max(at - 3, 0):at + 8])!r}")


def package_constant(tokens, depths, at):
    """Whether tokens[at] names a package-level constant in the form that replay_declarations reads."""
    return (not depths[at] and at >= 2 and tokens[at - 2:at] == [";", "const"] and tokens[at + 1:at + 2] == ["="]
            and at + 2 < len(tokens) and plain_string(tokens[at + 2]) is not None and tokens[at + 3:at + 4] == [";"])


def following(tokens, at):
    """The position of the first token from at on that is outside the indexes that start at at."""
    while tokens[at:at + 1] == ["["]:
        depth = 0
        for at in range(at, len(tokens)):
            depth += (tokens[at] in ("(", "[", "{")) - (tokens[at] in (")", "]", "}"))
            if not depth:
                break
        at += 1
    return at


def typed(tokens, at):
    """Whether a type follows the name at tokens[at], after any index of it: the name is one being declared."""
    after = following(tokens, at + 1)
    return after < len(tokens) and (GO_NAME.fullmatch(tokens[after]) is not None or tokens[after] in GO_TYPE_START)


def assigned(tokens, at):
    """Whether the name at tokens[at] is one that an assignment or a short variable declaration sets: an
    assignment follows it, or follows a list of names after it."""
    after = at + 1
    while tokens[after:after + 1] == [","] and after + 1 < len(tokens) and GO_NAME.fullmatch(tokens[after + 1]):
        after += 2
    return after < len(tokens) and tokens[after] in GO_ASSIGNMENT


def spec_name(tokens, depths, at):
    """Whether tokens[at] is in the names or the type of a var, const or import spec, before its =: a name
    there is one being declared. The spec starts at its keyword, or in a group of them, after its ( or ;."""
    depth, spec = depths[at], at - 1
    while spec >= 0 and depths[spec] >= depth:
        if depths[spec] == depth:
            if tokens[spec] in GO_ASSIGNMENT:
                return False
            if tokens[spec] in ("var", "const", "import"):
                return True
            if tokens[spec] == ";":
                break
        spec -= 1
    while spec >= 0 and depths[spec] >= depth:
        spec -= 1
    return spec > 0 and tokens[spec] == "(" and tokens[spec - 1] in ("var", "const", "import")


def signature_tokens(tokens):
    """The positions of the tokens in the receiver, the type parameters, the parameters and the parenthesized
    results of each func: a function's, a method's, a function literal's or a function type's. A name there
    is one being declared, or a type."""
    def close(start):
        depth = 0
        for end in range(start, len(tokens)):
            depth += (tokens[end] in ("(", "[", "{")) - (tokens[end] in (")", "]", "}"))
            if not depth:
                return end
        return len(tokens) - 1

    inside = set()
    for at, word in enumerate(tokens):
        if word != "func":
            continue
        groups, start = [], at + 1
        if tokens[start:start + 1] == ["("]:
            end = close(start)
            # A method's receiver, then its name and its parameters; else a function literal's parameters.
            if end + 2 < len(tokens) and GO_NAME.fullmatch(tokens[end + 1]) and tokens[end + 2] == "(":
                groups.append((start, end))
                start = end + 2
        elif start < len(tokens) and GO_NAME.fullmatch(tokens[start]):
            start += 1
            if tokens[start:start + 1] == ["["]:
                end = close(start)
                groups.append((start, end))
                start = end + 1
        # The parameters, then the results when they are in parentheses.
        for _ in range(2):
            if tokens[start:start + 1] != ["("]:
                break
            end = close(start)
            groups.append((start, end))
            start = end + 1
        for start, end in groups:
            inside.update(range(start, end + 1))
    return inside


def element_read(tokens, at):
    """Whether the element of replayPackages that starts at tokens[at] is one its statement only reads."""
    before = at - 1
    while before >= 0 and tokens[before] == "(":
        before -= 1
    if before >= 0 and tokens[before] == "&":
        return False
    depth, end = 0, at + 1
    # The index, up to its ]: a : in it makes a slice.
    for end in range(at + 1, len(tokens)):
        depth += (tokens[end] in ("(", "[", "{")) - (tokens[end] in (")", "]", "}"))
        if tokens[end] == ":" and depth == 1:
            return False
        if not depth:
            break
    if depth:
        return False
    # A type after the index makes the name a type's, as in a parameter `replayPackages [2]string`
    # (Reviewer19718's R4-L1 of round 4).
    if typed(tokens, at):
        return False
    # The rest of the statement, at the element's level or outside its parentheses: the ( skipped above
    # are open (Reviewer19718's R3-L2). A ] or } that closes a bracket or brace around the element ends it:
    # the element is an index, or in a composite literal or a block, and what the statement assigns is not
    # it. So does an else: the element was in the header of an if.
    depth = at - 1 - before
    for word in tokens[end + 1:]:
        if depth <= 0 and word in GO_ASSIGNMENT:
            return False
        if depth <= 0 and word in (";", "else"):
            return True
        depth += (word in ("(", "[", "{")) - (word in (")", "]", "}"))
        if depth < 0 and word in ("]", "}"):
            return True
    return True


def go_values(out, what):
    """The JSON values go printed one after another in out; raise ClosureError when out is not such a list."""
    decoder, values, position = json.JSONDecoder(), [], 0
    try:
        while (position := JSON_SPACE.match(out, position).end()) < len(out):
            value, position = decoder.raw_decode(out, position)
            values.append(value)
    except json.JSONDecodeError as error:
        raise ClosureError(f"go list printed {len(out)} characters that are not a list of {what}: {error}") from None
    return values


def go_list(directory, deadline, *args):
    """Run go in directory with the replay runner's build, as the replay's go finds its workspace."""
    env = {name: value for name, value in os.environ.items() if name not in ("GOWORK", *GO_ENV)} | GO_ENV
    try:
        result = subprocess.run(["go", *args], cwd=directory, env=env, stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, timeout=seconds_left(deadline))
    except (OSError, subprocess.SubprocessError) as error:
        raise ClosureError(f"go {args[0]}: {error}") from None
    if result.returncode:
        raise ClosureError(f"go {args[0]} exited {result.returncode}: {os.fsdecode(result.stderr).strip()[-2000:]}")
    return os.fsdecode(result.stdout)


def replay_closure(tree, checkout, deadline):
    """Return the Closure of a commit, as repository paths, from two trees of its files: tree, which git
    archive wrote, where the replay builds; and checkout, which a checkout wrote, where
    release-check-daemon-rollback.sh builds the checker (tree itself when the two hold the same files).
    Raise ClosureError when go cannot list all of it."""
    try:
        directory, packages = replay_roots(checkout)
    except (OSError, UnicodeError) as error:
        raise ClosureError(f"the checker's source cannot be read: {error}") from None
    directories, files, tested, names, scanned = set(), set(), set(), {}, set()

    def inside(path, where):
        root, path = os.path.realpath(where) + os.sep, os.path.realpath(path)
        return path[len(root):].replace(os.sep, "/") if path.startswith(root) else None

    def listing(where, roots, replayed=False):
        """List roots and what they reach, in the tree where; with their tests, and as the packages whose
        tests the replay runs, when replayed (Reviewer19718's n6 of round 3)."""
        listed = go_values(go_list(os.path.join(where, directory), deadline, "list", "-e", "-deps", *(["-test"] if replayed else []),
                                   "-json=" + GO_LIST_FIELDS, *roots), "packages")
        matched = set()
        for package in listed:
            # A package go cannot find has no Dir. A package it finds but cannot load, such as one with a
            # file whose import block does not parse, keeps its Dir, and go sets its Error or DepsErrors and
            # Incomplete. go list reads a file only up to its imports.
            if not isinstance(package, dict) or not package.get("ImportPath") or not package.get("Dir"):
                raise ClosureError(f"go list printed a package without its import path or directory: {package!r:.200}")
            if package.get("Incomplete") or package.get("Error") or package.get("DepsErrors"):
                problems = [package.get("Error")] + (package.get("DepsErrors") or [])
                raise ClosureError(f"go list cannot load {package['ImportPath']}: {problems!r:.1000}")
            matched.update(package.get("Match") or [])
            if package.get("Standard"):
                continue
            place = inside(package["Dir"], where)
            if place is not None:
                directories.add(place)
                if replayed and package.get("Match"):
                    tested.add(place)
                # With -test, go lists each replayed package's test variants, whose EmbedFiles hold what its
                # tests embed. Another package's TestEmbedFiles and XTestEmbedFiles name what its tests embed,
                # and the replay builds no test of it.
                for name in package.get("EmbedFiles") or []:
                    files.add(posixpath.join(place, name))
                # The files go compiles into the package. A test variant's GoFiles hold its test files too.
                for name in (package.get("GoFiles") or []) + (package.get("CgoFiles") or []):
                    source = os.path.join(package["Dir"], name)
                    if source not in scanned and inside(source, where) is not None:
                        scanned.add(source)
                        try:
                            found = named_paths(read_text(source))
                        except ClosureError as error:
                            raise ClosureError(f"{inside(source, where)}: {error}") from None
                        for named in found:
                            names.setdefault(named, set()).add(place)
            # Outside vendor mode, go gives a replaced module the GoMod of its replacement (modload/build.go).
            if (go_mod := (package.get("Module") or {}).get("GoMod")) and (go_mod := inside(go_mod, where)) is not None:
                files.update((go_mod, posixpath.join(posixpath.dirname(go_mod), "go.sum")))
        if missing := [pattern for pattern in roots if pattern not in matched]:
            raise ClosureError(f"go list listed no package for {', '.join(missing)}")
        # -deps prints each package that a listed package names in its Deps.
        imports = {package["ImportPath"] for package in listed}
        if unlisted := sorted({name for package in listed for name in package.get("Deps") or [] if name not in imports}):
            raise ClosureError(f"go list printed no package for {len(unlisted)} of the dependencies it names, such as {unlisted[0]}")

    def module_files(where):
        module = os.path.join(where, directory)
        workspace = go_list(module, deadline, "env", "GOWORK").strip()
        if workspace not in ("", "off"):
            if (work := inside(workspace, where)) is None:
                raise ClosureError(f"go uses the workspace {workspace}, outside the tree")
            files.update((work, work + ".sum"))
        # Each module of the workspace, or the one main module. In workspace mode go builds with the replace
        # lines of every workspace module's go.mod (modload/init.go), and checks sums in each one's go.sum.
        for main in go_values(go_list(module, deadline, "list", "-m", "-json"), "modules"):
            go_mod = main.get("GoMod") if isinstance(main, dict) else None
            if not go_mod or (go_mod := inside(go_mod, where)) is None:
                raise ClosureError(f"go list -m printed a module without a go.mod in the tree: {main!r:.200}")
            files.update((go_mod, posixpath.join(posixpath.dirname(go_mod), "go.sum")))

    # The replay builds replayPackages with their tests, and with them TESTPG's packages. The release check
    # builds the checker, as release-check-daemon-rollback.sh does with `go build`. Neither builds the tests
    # of TESTPG or of the checker.
    checker = [os.path.join(checkout, CHECKER.rstrip("/"))]
    listing(tree, packages, replayed=True)
    # Each listing names at least one package: go list with none lists the current directory, here the
    # daemon module's root, which holds no Go files, and its error makes the closure unknown. Where an
    # export-ignore or export-subst moves the checker to its own listing in the checkout, TESTPG alone keeps
    # this one from being empty (Tester19718's second gap of round 4, a fault that removed TESTPG).
    listing(tree, [os.path.join(tree, TESTPG) + "..."] + (checker if checkout == tree else []))
    module_files(tree)
    if checkout != tree:
        listing(checkout, checker)
        module_files(checkout)
    # A test binary runs in the directory of its replayed package, and code finds the directory of its own
    # file with runtime.Caller: plan takes each name from both.
    reads = {path for named, places in names.items() for place in places | tested if (path := named_path(named, place))}
    patterns = {pattern for named, places in names.items() for place in places | tested if (pattern := named_pattern(named, place))}
    return Closure(frozenset(directories), frozenset(files), frozenset(tested), frozenset(reads), frozenset(patterns))


def holds(path, packages, modules, closure):
    """Whether closure holds path: a file it embeds or builds with; a path its Go files name, or a file below
    one; a path a pattern its Go files name matches, or a file below one (Reviewer19718's R4-L2); a file in
    or below the directory of a replayed package, where the replay runs its test binary, also in a package
    below it that is not in the closure (Reviewer19718's R3-L3); a file in or below the directory of another
    closure package, but for its test files and its testdata, which by go's convention only its tests read,
    and the replay runs none of them; or a .gitattributes that git archive applies to such a file, or to a
    file in a directory at or below it that holds a closure package, an embedded file, a named path or a
    file a named pattern may match (Reviewer19718's fix). go reads no Bazel file: one counts only as a file
    the closure builds with, a path a Go file names, or a file below one. A pattern does not hold it, as any
    string with *, ?, [ or a backslash names a pattern, and strings such as NATS's "*" held each Bazel file
    below their directories (Tester19718's R5-L2). go compiles none of those test files, but it parses the
    package clause and imports of each: one it cannot parse makes go list fail, and the closure is unknown."""
    if path in closure.files:
        return True
    above = path
    while above:
        if above in closure.reads:
            return True
        above = posixpath.dirname(above)
    name = posixpath.basename(path)
    if name in ("BUILD.bazel", "BUILD") or name.endswith(".bzl"):
        return False
    if any(pattern_holds(path, *pattern) for pattern in closure.patterns):
        return True
    above = posixpath.dirname(path)
    while above:
        if above in closure.tested:
            return True
        above = posixpath.dirname(above)
    directory = package_directory(path, packages, modules, closure.directories)
    if name == GIT_ATTRIBUTES:
        above = posixpath.dirname(path)
        places = closure.directories | closure.reads | {posixpath.dirname(file) for file in closure.files}
        if (any(not above or place == above or place.startswith(above + "/") for place in places)
                or any(pattern_holds(above, *pattern, partial=True) for pattern in closure.patterns)):
            return True
    if directory not in closure.directories or name.endswith("_test.go"):
        return False
    return "testdata" not in posixpath.dirname(path)[len(directory):].split("/")


def read_text(path):
    """The text of the file at path, with its carriage returns as they are: go drops one in a raw string
    literal, and keeps a line's end at its line feed alone (Reviewer19718's n2 of round 3)."""
    with open(path, encoding="utf-8", newline="") as file:
        return file.read()


def replayed_changes(base, merge, paths, unknown=True):
    """Return (whether the merge needs the template replay for its Go closure, reasons).

    A changed path needs it when the base's or the merge's closure holds it (closure_changes). A failure
    to compute either closure, at any step, leaves it unknown, and the result is unknown: True, so the
    template replay runs, in the plan job, and in ci's wait on a re-merge on a newer base, whose closure no
    run listed; None in ci's wait on the event's merge commit, which the run's plan job listed (run_wait)."""
    try:
        selected = [path for path in closure_changes(base, merge, paths) if not path.endswith("_test.go")]
    except (ClosureError, OSError, subprocess.SubprocessError, UnicodeError) as error:
        then = "so it runs" if unknown else "so the wait needs the template replay where the Daemon rollback run ran it"
        return unknown, [f"the template replay's Go closure is unknown, {then}: {error}"]
    if not selected:
        return False, []
    return True, ["the template replay's Go closure changes: " + ", ".join(selected)]


def one_line(reason):
    """reason on one line: a line of go's error text, or of a path, that starts with :: would be a command
    to GitHub Actions in the log that prints it."""
    return reason.replace("\r", "\\r").replace("\n", "\\n")


def closure_changes(base, merge, paths):
    """Return the paths that the base's or the merge's closure holds (holds). A replayed test can name any
    path, so each change but an empty one lists both closures."""
    if not paths:
        return []
    listings = {commit: go_directories(commit) for commit in (base, merge)}
    selected, deadline = [], time.monotonic() + CLOSURE_SECONDS
    with tempfile.TemporaryDirectory() as scratch:
        beside = git("hash-object", "-t", "tree", "--stdin", data=b"").decode().strip()
        for commit in (merge, base):
            tree = os.path.join(scratch, commit)
            try:
                extract(commit, tree, beside, deadline)
                checkout = tree + "-checkout" if check_out(commit, tree + "-checkout", deadline) else tree
                closure = replay_closure(tree, checkout, deadline)
            except (ClosureError, OSError, subprocess.SubprocessError, UnicodeError) as error:
                raise ClosureError(f"at {commit}: {error}") from None
            beside = commit
            selected += [path for path in paths if path not in selected and holds(path, *listings[commit], closure)]
            shutil.rmtree(tree, ignore_errors=True)
            shutil.rmtree(tree + "-checkout", ignore_errors=True)
    return selected


def plan(base, merge, unknown=True):
    """Return (migrations, templates, reasons): which checks the merge needs, and why, each reason on one line.

    The template replay runs with the migration jobs: a pull request that adds a migration usually adds
    a store test of it, which the next release's replay runs over one more migration. It also runs alone
    for a change to the Go closure of what it builds (replayed_changes). templates is unknown, None, only
    when unknown is None and the closure is unknown."""
    paths = changed_paths(base, merge)
    reasons = []
    check = [path for path in paths if path.startswith(CHECK)]
    migrations = [path for path in paths if path.startswith(MIGRATIONS)]
    if CI in paths:
        # A blob:none clone, as the plan job's, fetches each file it reads by itself: a diff that counts
        # lines fetches ci.yaml at both commits in one request first.
        git("--literal-pathspecs", "diff", "--numstat", "--no-renames", "--no-textconv", base, merge, "--", CI)
        # A step that is missing, doubled or renamed on either side counts as changed: the plan job, which
        # runs the merge's copy, refuses it at the merge, and ci's wait, which runs the base's, needs that job.
        try:
            before, after = [wait_steps(blobs(commit, [CI]).get(CI, b"")) for commit in (base, merge)]
            changed = len(before) != 1 or before != after
        except ValueError:
            changed = True
        if changed:
            check.append(f"{CI}'s step {WAIT_STEP!r}")
    if check:
        reasons.append("the rollback check changes: " + ", ".join(check))
    if migrations:
        reasons.append("daemon migrations change: " + ", ".join(migrations))
    needed = bool(check or migrations)
    replayed = False
    if not needed:
        replayed, closure = replayed_changes(base, merge, paths, unknown)
        reasons += closure
    templates = True if needed else replayed
    return needed, templates, [one_line(reason) for reason in reasons]


def list_faults(merge):
    """Return why the merge does not hold what MIGRATIONS, CHECK and WAIT_STEP name, or [].

    plan selects a check by these paths. A path that the merge lacks or holds as another kind selects
    nothing for a later change at the place it moved to. MIGRATIONS is a directory; a CHECK entry is a
    directory when it ends in a slash and a file otherwise; a file is a regular file, not a symbolic link
    or a submodule. ci.yaml's CI_JOB has one step named WAIT_STEP. The plan job, which runs the merge's
    copy of this script, refuses such a merge. ci's wait runs the base's copy, and a merge that changes a
    path these name needs the plan job there."""
    named = [("MIGRATIONS", MIGRATIONS, "directory")]
    named += [("CHECK", path, "directory" if path.endswith("/") else "file") for path in CHECK]
    named += [("CI", CI, "file")]
    found = {}
    # -t: a listed directory that holds another listed path is shown, not only gone through.
    out = git("--literal-pathspecs", "ls-tree", "-t", "-z", "--full-tree", merge, "--",
              *(path.rstrip("/") for _, path, _ in named))
    for entry in out.split(b"\0"):
        if entry:
            meta, name = entry.split(b"\t", 1)
            mode, kind, _ = meta.split()
            found[os.fsdecode(name)] = (
                "directory" if kind == b"tree" else "file" if mode in REGULAR_FILE
                else "symbolic link" if mode == b"120000" else "submodule" if mode == b"160000"
                else f"{kind.decode()} {mode.decode()}")
    faults = []
    for name, path, want in named:
        there = found.get(path.rstrip("/"))
        if there == want:
            continue
        held = f" ({'an' if there[0] in 'aeiou' else 'a'} {there} is there)" if there else ""
        remedy = WORKFLOW_MOVE if path == WORKFLOW_PATH else "name where it moved."
        faults.append(f"{name} in .github/scripts/ci-daemon-rollback.py names {path}, but the merge has no {want} "
                      f"there{held}: {remedy}")
    if found.get(CI) == "file":
        # A blob:none clone, as the plan job's, holds no file the merge does not change, and blobs reads
        # with fetching off: a diff from the empty tree that counts lines fetches the file first.
        empty = git("hash-object", "-t", "tree", "--stdin", data=b"").decode().strip()
        git("--literal-pathspecs", "diff", "--numstat", "--no-renames", "--no-textconv", empty, merge, "--", CI)
        try:
            steps = wait_steps(blobs(merge, [CI]).get(CI, b""))
            problem = None if len(steps) == 1 else f"has {len(steps)} steps named {WAIT_STEP!r} in its job {CI_JOB!r}"
        except ValueError as error:
            problem = str(error)
        if problem:
            faults.append(f"{CI} {problem}; its job {CI_JOB!r} must have one step named {WAIT_STEP!r}, which the "
                          "daemon rollback check reads: name that step WAIT_STEP in .github/scripts/ci-daemon-rollback.py "
                          "and OWN_ROLLBACK_WAIT in .github/scripts/check-ci-workflow-steps.sh.")
    return faults


def output(lines):
    target = os.environ.get("GITHUB_OUTPUT")
    if target:
        with open(target, "a") as file:
            file.write("".join(f"{line}\n" for line in lines))
    else:
        print("\n".join(lines))


def run_plan(base, merge):
    # The lists first: plan reads ci.yaml, and a listed file of another kind cannot be read.
    faults = list_faults(merge)
    if faults:
        sys.exit("\n".join(faults))
    migrations, templates, reasons = plan(base, merge)
    for reason in reasons or ["no daemon migration, rollback check or Go closure of the template replay changes"]:
        print(f"{merge} against {base}: {reason}")
    output([f"{key}={str(value).lower()}" for key, value in zip(OUTPUTS, (migrations, templates))])


def fixture_version(names):
    stamps = [int(stamped[1]) for name in names if (stamped := STAMPED_MIGRATION.fullmatch(name))]
    if not stamps:
        sys.exit("The merge holds no timestamped daemon migration to follow.")
    newest = datetime.datetime.strptime(str(max(stamps)), TIMESTAMP)
    return int((newest + datetime.timedelta(seconds=1)).strftime(TIMESTAMP))


def run_fixture(merge):
    out = git("ls-tree", "--name-only", "-z", f"{merge}:{MIGRATIONS.rstrip('/')}")
    names = os.fsdecode(out).split("\0")
    version = fixture_version(names)
    path = f"{MIGRATIONS}{version}_{FIXTURE_SLUG}.up.sql"
    sha = git("hash-object", "-w", "--stdin", data=FIXTURE_SQL.format(version=version).encode()).decode().strip()
    with tempfile.TemporaryDirectory() as scratch:
        index = {"GIT_INDEX_FILE": os.path.join(scratch, "index")}
        git("read-tree", merge, env=index)
        git("update-index", "--add", "--cacheinfo", f"100644,{sha},{path}", env=index)
        tree = git("write-tree", env=index).decode().strip()
    date = git("show", "-s", "--format=%ct", merge).decode().strip()
    stamp = {"GIT_AUTHOR_DATE": f"@{date} +0000", "GIT_COMMITTER_DATE": f"@{date} +0000"}
    message = f"The daemon rollback check's fixture migration {version}"
    commit = git("commit-tree", "--no-gpg-sign", tree, "-p", merge, "-m", message, env=IDENTITY | stamp).decode().strip()
    git("checkout", "--quiet", "--detach", commit)
    print(f"Fixture migration {path} at {commit}, after {merge}")
    output([f"commit={commit}"])


def client(env):
    api = env.get("GITHUB_API_URL", "https://api.github.com")
    headers = {
        "Accept": "application/vnd.github+json",
        "Authorization": f"Bearer {env['GH_TOKEN']}",
        "X-GitHub-Api-Version": "2022-11-28",
    }

    def call(path):
        request = urllib.request.Request(api + path, headers=headers)
        with urllib.request.urlopen(request, timeout=30) as response:
            return json.loads(response.read())

    return call


def api_items(call, path, key):
    items = []
    separator = "&" if "?" in path else "?"
    for page in range(1, 11):
        batch = call(f"{path}{separator}per_page=100&page={page}")[key]
        if not isinstance(batch, list):
            raise ValueError(f"{key} is not a list")
        items.extend(batch)
        if len(batch) < 100:
            return items
    return items


class WorkflowError(Exception):
    """The merge's daemon-rollback.yaml is not of the form the wait reads."""


def github_format(template, *args):
    """GitHub's format() of a template whose only braces are {N} fields: {N} is argument N."""
    return re.sub(r"\{(\d+)\}", lambda match: str(args[int(match[1])]), template)


def parse_workflow(text, where):
    """Return (title, jobs, plan_step) of daemon-rollback.yaml's text: title(number, head) is a ready pull
    request's run title; jobs is [(name, key)], where key is the plan output that gates the job, or None for
    a job that each merge needs; and plan_step(merge) is (the plan job's name, the name that its step with id
    plan has where it plans merge), the step's name None when the step does not name the merge it plans
    once (PLAN_MERGE). So the wait reads the merge's workflow once (Reviewer19718's n-c of round 4). Raise
    WorkflowError, naming where, when the text is not of that form."""
    import yaml

    try:
        document = yaml.safe_load(text)
    except yaml.YAMLError as error:
        raise WorkflowError(f"cannot parse {where}: {error}") from None
    if not isinstance(document, dict) or not isinstance(document.get("jobs"), dict) or "plan" not in document["jobs"]:
        raise WorkflowError(f"{where} has no job plan")
    form = RUN_NAME.fullmatch(document["run-name"]) if isinstance(document.get("run-name"), str) else None
    if not form:
        raise WorkflowError(f"{where}: run-name is not ${{{{ format('<title>', github.event.pull_request.number, "
                            "github.event.pull_request.head.sha, github.event.pull_request.draft && '<suffix>' || '') }}")
    template, suffix = (part.replace("''", "'") for part in form.groups())
    # The title names the pull request and its head: without the number, two pull requests at one head would
    # share a title, and the wait could take the other's run. Braces other than the fields are not read.
    if set(re.findall(r"\{\d*\}|[{}]", template)) != TITLE_FIELDS or re.search(r"[{}]", suffix):
        raise WorkflowError(f"{where}: run-name's title must hold {{0}}, {{1}} and {{2}}, the pull request's "
                            "number, head and draft suffix, and no other brace")
    ready, draft = (github_format(template, 5, "a" * 40, tail) for tail in ("", suffix))
    if ready == draft:
        raise WorkflowError(f"{where}: run-name gives a draft's run the title of a ready pull request's run")
    jobs = []
    for key, job in document["jobs"].items():
        name = job.get("name") if isinstance(job, dict) else None
        if not isinstance(name, str) or not name:
            raise WorkflowError(f"{where}: job {key} has no name")
        if "${{" in name:
            raise WorkflowError(f"{where}: job {key}'s name is an expression, which the wait cannot read")
        condition = job.get("if")
        if key == "plan" or condition is None:
            jobs.append((name, None))
        elif isinstance(condition, str) and (gate := GATE.fullmatch(condition)):
            jobs.append((name, gate[1]))
        else:
            raise WorkflowError(f"{where}: job {key}'s if: is not needs.plan.outputs.<key> == 'true': {condition!r}")
    names = [name for name, _ in jobs]
    if len(set(names)) != len(names):
        raise WorkflowError(f"{where}: two jobs have one name, and the wait reads one result for each name")
    plan = document["jobs"]["plan"]
    steps = [step.get("name") for step in plan.get("steps") or [] if isinstance(step, dict) and step.get("id") == "plan"]
    step = steps[0] if len(steps) == 1 and isinstance(steps[0], str) and steps[0].count(PLAN_MERGE) == 1 else None
    return ((lambda number, head: github_format(template, number, head, "")), jobs,
            lambda merge: (plan["name"], step and step.replace(PLAN_MERGE, merge)))


def read_workflow(merge):
    """parse_workflow of the merge's daemon-rollback.yaml: the file the pull request's run used."""
    where = f"{WORKFLOW_PATH} at {merge}"
    try:
        text = git("show", f"{merge}:{WORKFLOW_PATH}")
    except subprocess.CalledProcessError as error:
        raise WorkflowError(f"cannot read {where}: {error}. {WORKFLOW_MOVE}") from None
    return parse_workflow(text, where)


def pull_request_runs(call, repository, head, number, title):
    path = f"/repos/{repository}/actions/workflows/{WORKFLOW}/runs?event=pull_request&head_sha={head}"
    wanted = title(number, head)
    return [run for run in api_items(call, path, "workflow_runs") if run.get("display_title") == wanted]


def retry_delay(error):
    if not isinstance(error, urllib.error.HTTPError):
        return POLL_SECONDS
    headers = error.headers or {}
    retry_after = headers.get("Retry-After", "")
    rate_limited = headers.get("X-RateLimit-Remaining") == "0"
    if error.code == 403 and not (retry_after or rate_limited):
        try:
            body = error.read(1024) if error.fp is not None else b""
        except (OSError, http.client.HTTPException):
            return POLL_SECONDS
        return POLL_SECONDS if b"secondary rate limit" in body.lower() else None
    if error.code not in (403, 404, 408, 429) and not 500 <= error.code < 600:
        return None
    reset = headers.get("X-RateLimit-Reset", "")
    if rate_limited and reset.isdecimal():
        return max(POLL_SECONDS, int(reset) + 1 - time.time())
    return max(POLL_SECONDS, int(retry_after)) if retry_after.isdecimal() else POLL_SECONDS


def needed_jobs(jobs, outputs):
    """The names of the jobs that the merge needs: each job that no output gates, and each job that a true
    output gates. outputs is {key: value} of the base's plan; jobs is parse_workflow's, of the merge. A job
    that a None output gates is not here: the merge needs it only where the run ran it (ran_jobs)."""
    needed = []
    for name, key in jobs:
        if key is not None and key not in outputs:
            raise WorkflowError(f"job {name!r} of {WORKFLOW_PATH} is gated by the plan output {key!r}, which the "
                                f"base's plan does not give ({', '.join(outputs)})")
        if key is None or outputs[key]:
            needed.append(name)
    for key, value in outputs.items():
        if value and all(gate != key for _, gate in jobs):
            raise WorkflowError(f"no job of {WORKFLOW_PATH} runs on the plan output {key!r}, which this merge needs")
    return needed


def ran_jobs(jobs, outputs):
    """The names of the jobs that an unknown (None) output gates: the merge needs each where the run ran it.

    Only the template replay's output is unknown, in ci's wait, when the wait cannot list the Go closure of
    the merge that ci tests, and that merge is the event's merge commit, GITHUB_SHA (run_wait). The run's plan
    job skips the template replay only when its listing succeeded and found no change, and else runs it; the
    wait takes that plan only where its step names the same merge (parse_workflow's plan_step)."""
    return [name for name, key in jobs if key is not None and key in outputs and outputs[key] is None]


# The plan job's step that lists the closure names the merge it plans, `${{ github.sha }}`, which GitHub's jobs
# API gives with the commit in it (run 53212329644). Where the wait cannot list the closure, it takes the run's
# plan only when that step names the merge that ci tests: a later event at the head, on a newer base, plans
# another merge (Tester19718's Low of round 3).
PLAN_MERGE = "${{ github.sha }}"


def planned(jobs, attempt, name, step):
    """Whether the newest job named name, of the run's attempts up to attempt, has a step named step."""
    found = [job for job in jobs if job.get("name") == name and job.get("run_attempt", 1) <= attempt]
    newest = max(found, key=lambda job: job.get("run_attempt", 1), default=None)
    return step is not None and newest is not None and any(part.get("name") == step for part in newest.get("steps") or [])


def judge(run, jobs, needed, ran=()):
    """Return the problems of a completed Daemon rollback run, or [] when the merge passes: each needed job
    passed, and each job of ran is in the run and passed or was skipped."""
    url = run.get("html_url", f"run {run['id']}")
    latest = {}
    attempt = run.get("run_attempt", 1)
    for job in jobs:
        name = job["name"]
        job_attempt = job.get("run_attempt", 1)
        if job_attempt <= attempt and (name not in latest or job_attempt > latest[name].get("run_attempt", 1)):
            latest[name] = job
    problems = []
    for name in needed:
        if name not in latest:
            problems.append(f"{url} has no job {name!r}, which this merge needs")
        elif (conclusion := latest[name].get("conclusion")) != "success":
            problems.append(f"{url}: job {name!r}, which this merge needs, concluded {conclusion}")
    for name in ran:
        # The run lists each job of its workflow, a skipped one too: a job it lacks is no plan of it.
        if name not in latest:
            problems.append(f"{url} has no job {name!r}, which this merge needs if the run ran it")
        elif (conclusion := latest[name].get("conclusion")) not in ("success", "skipped"):
            problems.append(f"{url}: job {name!r}, which the run ran for this merge, concluded {conclusion}")
    if not problems and run.get("conclusion") != "success":
        problems.append(f"{url} concluded {run.get('conclusion')}")
    return problems


def run_wait(env=os.environ, call=None, sleep=time.sleep, clock=time.monotonic):
    # Where the wait cannot list the template replay's Go closure of the merge that the run's plan job listed,
    # the event's merge commit, it takes the run's plan for that job (ran_jobs): a cause outside the merge,
    # such as Go's module proxy, fails no pull request whose run skipped the job. A re-run of ci after the
    # base moved tests another merge (ci-merge.py), whose closure no run listed: an unknown closure of that
    # merge needs the job (Reviewer19718's R3-M1). So does a run whose plan step has another name than the one
    # that plans the merge ci tests (parse_workflow's plan_step, planned; Tester19718's Low of round 3).
    tested = env["TESTED_SHA"]
    migrations, templates, reasons = plan(env["LEGION_BASE_SHA"], tested, unknown=None if tested == env.get("GITHUB_SHA") else True)
    if not reasons:
        print("The daemon rollback check does not apply: the merge changes no daemon migration, rollback check or "
              "Go closure of the template replay.")
        return 0
    for reason in reasons:
        print(f"The daemon rollback check applies: {reason}")
    try:
        title, jobs, plan_step = read_workflow(env["TESTED_SHA"])
        outputs = dict(zip(OUTPUTS, (migrations, templates)))
        needed, ran = needed_jobs(jobs, outputs), ran_jobs(jobs, outputs)
        plan_name, plan_merge = plan_step(tested) if ran else (None, None)
    except WorkflowError as error:
        print(f"::error::{error}")
        return 1
    print(f"{WORKFLOW_PATH} at the merge names the jobs {', '.join(repr(name) for name, _ in jobs)}; "
          f"this merge needs {', '.join(repr(name) for name in needed)}"
          + "".join(f", and {name!r} if the run ran it" for name in ran))
    call = call or client(env)
    repository, head, number = env["GITHUB_REPOSITORY"], env["PR_HEAD"], int(env["PR_NUMBER"])
    started = clock()
    run = None
    deadline = started + START_SECONDS
    backoff = POLL_SECONDS
    while clock() < deadline:
        delay = POLL_SECONDS
        try:
            runs = pull_request_runs(call, repository, head, number, title)
            if runs:
                run = max(runs, key=lambda item: (item["run_number"], item.get("run_attempt", 1)))
                deadline = started + WAIT_SECONDS
                if run["status"] == "completed":
                    jobs = api_items(call, f"/repos/{repository}/actions/runs/{run['id']}/jobs?filter=all", "jobs")
                    # A re-run can start between the reads, before its jobs show: judge only an attempt
                    # that is still the run's newest and completed after its jobs were read.
                    current = call(f"/repos/{repository}/actions/runs/{run['id']}")
                    attempt = run.get("run_attempt", 1)
                    if (current["status"] != "completed" or current.get("run_attempt", 1) != attempt
                            or any(job.get("run_attempt", 1) > attempt for job in jobs)):
                        print(f"Waiting for {run['html_url']}: an attempt after attempt {attempt} started")
                    else:
                        if ran and not planned(jobs, attempt, plan_name, plan_merge):
                            step = repr(plan_merge) if plan_merge else "that names the merge it plans"
                            print(f"{run['html_url']} planned another merge than {tested}: its job {plan_name!r} has no "
                                  f"step {step}, so this merge needs {', '.join(repr(name) for name in ran)}")
                            needed, ran = needed + ran, []
                        problems = judge(run, jobs, needed, ran)
                        for problem in problems:
                            print(f"::error::{problem}")
                        if problems:
                            print("Fix the refusal and push: a push plans the merge again. A job that failed for a "
                                  "cause outside the merge can be re-run, then this job; a skipped job runs only "
                                  "after a push. Push a new head also when the base moved after the Daemon rollback "
                                  "run: a re-run of ci plans the head merged into the newest base, and that merge "
                                  "can need a job that the run skipped.")
                            return 1
                        print(f"{run['html_url']} passed: {', '.join(needed)}"
                              + "".join(f", and {name} where the run ran it" for name in ran))
                        return 0
                else:
                    print(f"Waiting for {run['html_url']} ({run['status']}), which must pass: {', '.join(needed)}")
        except (OSError, http.client.HTTPException, UnicodeError, json.JSONDecodeError) as error:
            delay = retry_delay(error)
            if delay is None:
                print(f"::error::Could not read the Daemon rollback result: {error}")
                return 1
            print(f"::warning::Could not read the Daemon rollback result, retrying: {error}")
            delay = max(delay, backoff)
            backoff = min(backoff * 2, START_SECONDS)
        except (KeyError, TypeError, ValueError) as error:
            print(f"::error::GitHub returned an invalid Daemon rollback response: {error}")
            return 1
        else:
            backoff = POLL_SECONDS
        sleep(min(delay, max(0, deadline - clock())))
    if run is None:
        print(f"::error::Could not find a Daemon rollback run for pull request #{number} at head {head} "
              f"within {START_SECONDS} s. Check the pull request's Actions runs.")
    else:
        print(f"::error::Timed out reading the Daemon rollback result at {run['html_url']}.")
    return 1


def main(argv):
    match argv:
        case ["plan", base, merge]:
            run_plan(base, merge)
        case ["fixture", merge]:
            run_fixture(merge)
        case ["wait"]:
            return run_wait()
        case _:
            sys.exit(__doc__)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
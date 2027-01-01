"""Compare native Bun timeouts with the trusted change base and the case cap list."""

import ast
import contextlib
import fnmatch
import hashlib
import json
import os
import posixpath
import re
import shlex
import subprocess
import sys
import threading
import tomllib
from collections import defaultdict
from pathlib import Path, PurePosixPath

from bazel_patterns import manifest_of, path_of
from casecap.graph import EXCEPTIONS, read_rows
from casecap.registrations import base_case_budgets

DEFAULT_MS = 5_000
MAX_MS = 60_000
ONE_TEST = re.compile(r"bun[ \t]+test(?:[ \t]+[^\s;&|<>()`$'\"\\]+)*")
BLACKHOLE = "bash e2e/__tests__/with-blackhole-network.sh "
SOURCE = re.compile(r"\.[cm]?[jt]sx?$")
CHECKER = Path(__file__).resolve().parent
FLAGS = frozenset(("--retry", "--rerun-each", "--reporter", "--reporter-outfile", "--dots", "--test-worker", "--config", "-c", "--cwd", "--"))
VALUE_FLAGS = frozenset(("--timeout", "--preload", "-t", "--test-name-pattern", "--path-ignore-patterns", "--timings", "--parallel", "--parallel-delay", "--max-concurrency", "--shard", "--seed"))
_CHECK_PATH = "bazel/casecap/bun_timeouts.py"
_RECORDER_PATHS = ("bazel/bun/registration-mode.sh", "bazel/bun/registrations.ts")
_LAUNCH_FILES = frozenset((
    "BUILD", "BUILD.bazel", "MODULE.bazel", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel",
    ".bazelrc", "bun.lock", "bunfig.toml", "package.json", "test-case-exceptions.tsv",
))


def registration_scope(changed, *, introduced):
    """A changed launch can alter the inherited limits of unchanged sources."""
    if not introduced or any(
        path.endswith((".bzl", ".bazelrc"))
        or path.rsplit("/", 1)[-1] in _LAUNCH_FILES
        or path.startswith(("bazel/bun/", ".github/workflows/"))
        or path in (_CHECK_PATH, "bazel/casecap/bun-timeout-ast.cjs")
        for path in changed
    ):
        return None
    return {path for path in changed if SOURCE.search(path)}


def command_words(command, manifest):
    if command[:2] == ["bun", "test"]:
        return command[2:]
    if len(command) < 3 or command[:2] != ["bun", "run"]:
        raise ValueError("expected one `bun test` or `bun run <test script>` command")
    # The manifest comes shaped (bazel_patterns.manifest_shape), so its scripts are an object of
    # strings or absent; a text no reader shaped, which only a caller of this function alone can
    # give, is passed over here rather than ending the run.
    shaped = manifest_of("a manifest", manifest)[0] or {}
    script = shaped.get("scripts", {}).get(command[2])
    if isinstance(script, str):
        script = script.removeprefix(BLACKHOLE)
    if not isinstance(script, str) or not ONE_TEST.fullmatch(script.strip()):
        raise ValueError(f"{command[2]!r} is not one literal bun test command")
    return shlex.split(script)[2:] + command[3:]


def command_timeout(words, *, enforce=True):
    timeout = DEFAULT_MS
    args = iter(words)
    for arg in args:
        flag, equals, value = arg.partition("=")
        if flag in FLAGS and enforce:
            raise ValueError(f"{flag} is not allowed in a capped Bun run")
        if flag in VALUE_FLAGS and not equals:
            value = next(args, "")
        if flag == "--timeout":
            if not re.fullmatch(r"[1-9][0-9]{0,9}", value) or int(value) >= 2**32:
                raise ValueError(f"--timeout must be a positive integer literal, got {value!r}")
            if enforce and int(value) > MAX_MS:
                raise ValueError(f"--timeout exceeds {MAX_MS} ms: {value}")
            timeout = int(value)
    return timeout


def track_words(words):
    """Bun's paths, path ignores, and preloads, not operands of other flags."""
    includes, excludes, preloads = [], [], []
    args = iter(words)
    for word in args:
        flag, equals, value = word.partition("=")
        if flag in VALUE_FLAGS and not equals:
            value = next(args, "")
        if flag == "--path-ignore-patterns":
            excludes.append(value)
        elif flag == "--preload":
            preloads.append(value)
        elif not word.startswith("-"):
            includes.append(word.lstrip("./"))
    return includes, excludes, preloads


def manifest_object(text, path="a manifest"):
    """The manifest a text holds, of the shape every check reads (bazel_patterns.manifest_shape),
    or None where it is no such manifest: JSON of another shape, an array or scripts that are a
    list among them, and a consumer passes it over rather than raising on it. One rule judges
    both sides, so a manifest of the change base, which no one can fix, is passed over here and
    recorded by its reader (shaped_manifests), never the end of the run."""
    return manifest_of(path, text)[0]


def shaped_manifests(files, problems, where):
    """`files` without the manifests this check cannot read, with a reason for each named against
    its path and `where` (the head, or the change base it came from). The files that are not
    manifests stand as they are."""
    kept = {}
    for path, text in files.items():
        if PurePosixPath(path).name != "package.json":
            kept[path] = text
            continue
        manifest, wrong = manifest_of(f"{where}{path}", text)
        if manifest is None:
            problems.append(f"{wrong}, so this comparison reads none of it, and every other finding stands")
            continue
        kept[path] = text
    return kept


# The conditions pinned Bun activates when it resolves an import, beside "default", which always
# matches. Read from Bun 1.4.5 on 2026-12-26 by resolving an export whose only key is each
# condition in turn: default, import, bun, node and node-addons matched; require, module-sync,
# browser, development, production and worker did not. (`bun -e 'import("probe")'` over a package
# whose exports name one condition.)
BUN_CONDITIONS = frozenset(("import", "bun", "node", "node-addons"))


NO_MATCH = object()


def export_target(value, conditions=BUN_CONDITIONS):
    """The `./` string target a package export's value resolves to for a reader whose active
    conditions are `conditions`, or None where it resolves to nothing.

    This is Bun's own conditional resolution, read from Bun 1.4.5 on this box by importing a
    package whose exports hold each shape (`bun -e 'import("probe")'`), and held to it by a
    differential case of the harness, which asks Bun for every shape it generates:

    * a condition object is read in its declared order, and each key of the active set is an
      alternative: the first that resolves to a target or a block answers, and one that resolves
      to no match at all, a nested object with no active key among them, goes on to the next,
      the enclosing object's later keys included.
    * a null is a block, never a miss: `{"node": null, "default": "./x.js"}` with node active
      resolves to nothing.
    * a fallback array is read in its own order, and an empty one blocks, as Bun's resolver
      does; a string that is no relative path blocks; a number or a boolean blocks.
    * only an object with no active key, and nothing else, is no match.

    The inventory does not ask Bun itself: a manifest of the change base names files that this
    working tree does not hold, and Bun's resolver answers only for a file that exists, so the
    base's exports could not be resolved by it at all.

    An explicit stack walks it, so no nesting can overflow a call stack, and nothing here refuses
    a manifest or raises: the rule is strict only in the target it reads."""
    stack = [value]
    while stack:
        current = stack.pop(0)
        if isinstance(current, str):
            return current if current.startswith("./") else None
        if current is None:
            return None
        if isinstance(current, dict):
            matched = [held for name, held in current.items()
                       if isinstance(name, str) and (name == "default" or name in conditions)]
            stack[0:0] = matched
            continue
        if isinstance(current, list):
            if not current:
                return None
            stack[0:0] = current
            continue
        return None
    return None


def workspace_exports(files):
    exports = {}
    for path, text in files.items():
        if not path.endswith("/package.json"):
            continue
        manifest = manifest_object(text)
        if manifest is None:
            continue
        name = manifest.get("name")
        entries = manifest.get("exports")
        if not name:
            continue
        if not isinstance(entries, dict) or not any(isinstance(key, str) and key.startswith(".") for key in entries):
            entries = {".": entries or manifest.get("module") or manifest.get("main")}
        for key, entry in entries.items():
            target = export_target(entry)
            if isinstance(key, str) and key.startswith(".") and target is not None:
                suffix = "" if key == "." else key.removeprefix(".")
                exports[name + suffix] = posixpath.normpath(posixpath.join(posixpath.dirname(path), target))
    return exports


def preload_paths(directory, words, files, exports):
    config = str(PurePosixPath(directory) / "bunfig.toml")
    declared = tomllib.loads(files.get(config, "")).get("test", {}).get("preload", [])
    if isinstance(declared, str):
        declared = [declared]
    if not isinstance(declared, list) or any(not isinstance(name, str) for name in declared):
        raise ValueError(f"{config}: Bun test preload must name source files")
    paths = []
    for name in (*declared, *track_words(words)[2]):
        if name in exports:
            paths.append(exports[name])
        elif SOURCE.search(name) and not name.startswith(("@", "/")):
            paths.append(posixpath.normpath(posixpath.join(directory, name)))
    return tuple(dict.fromkeys(paths))


def inherited_default(words, limit, preloads, ids, scanned, problems, *, historical=False, base_preload_ids=None):
    # In serial mode Bun resets setDefaultTimeout between files, so do not assume
    # all registrations share that preload's limit. Parallel workers load it anew.
    if not any(word == "--parallel" or word.startswith("--parallel=") for word in words):
        return limit
    for path in preloads:
        source = ids.get(path)
        unchanged = source is not None and base_preload_ids is not None and base_preload_ids.get(path) == source
        field = "resolved" if historical or unchanged else "literal"
        for call in scanned.get(source, {}).get("calls", ()):
            if call["kind"] != "default":
                continue
            value = call[field]
            if base_preload_ids is not None and field == "literal" and (value is None or not 0 < value < 2**32):
                problems.append(
                    f"{path}:{call['line']}: Bun preload timeout must be a positive integer literal, got {call['raw']}"
                )
            elif value is not None and call.get("preloadMode") in ("always", "parallel"):
                limit = value
    return limit


def ast_answers(compiler, batch):
    """Run the syntax-tree script over one batch of [file, text] inputs."""
    return json.loads(subprocess.check_output(
        ["node", str(CHECKER / "bun-timeout-ast.cjs"), str(compiler)],
        input=json.dumps(batch), text=True,
    ))


def parse_sources(sources, compiler):
    return ast_answers(compiler, sources) if sources else {}


def timeout_compiler():
    local = Path("node_modules/typescript/lib/typescript.js")
    if os.environ.get("GITHUB_ACTIONS") != "true" and local.is_file():
        return local.resolve()
    bazel = os.environ.get("BAZEL", "bazel")
    subprocess.run([bazel, "build", "//bazel/bun:typescript"], check=True, stdout=sys.stderr)
    output = subprocess.check_output([bazel, "info", "bazel-bin"], text=True).strip()
    return Path(output) / "bazel/bun/typescript.cjs"


def tracked_files(base=None):
    args = ["ls-tree", "-r", "--name-only", "-z", base] if base else ["ls-files", "-z"]
    return set(subprocess.check_output(["git", *args], text=True).rstrip("\0").split("\0")) - {""}


_OCTAL = frozenset(b"01234567")


def tree_entries(tree, size, where):
    """Yield the (mode, name, object id) of each entry of the bytes of a Git tree whose ids take `size` bytes, as
    git's tree reader reads them (decode_tree_entry in tree-walk.c). The mode is the canonical one that `git ls-tree`
    prints, as six octal digits: 040000 for a directory, 100644 or 100755 for a file, 120000 for a symbolic link
    and 160000 for anything else. An entry that git refuses raises ValueError naming `where`: an entry cut short,
    a mode that is empty or not octal, or an empty name."""
    position = 0
    while position < len(tree):
        space = tree.find(b" ", position)
        end = tree.find(b"\0", position)
        if end < 0 or end + 1 + size > len(tree):
            raise ValueError(f"{where} is cut short")
        if not position < space < end or not set(tree[position:space]) <= _OCTAL:
            raise ValueError(f"{where} has a malformed mode in an entry")
        if space + 1 == end:
            raise ValueError(f"{where} has an entry with an empty name")
        # git keeps the mode in 16 bits, then makes it canonical (canon_mode in cache.h).
        mode = int(tree[position:space], 8) & 0xFFFF
        kind = mode & 0o170000
        if kind == 0o100000:
            mode = 0o100755 if mode & 0o100 else 0o100644
        elif kind not in (0o120000, 0o040000):
            mode = 0o160000
        else:
            mode = kind
        yield b"%06o" % mode, tree[space + 1:end], tree[end + 1:end + 1 + size].hex()
        position = end + 1 + size


class GitProcessError(subprocess.CalledProcessError):
    """`git cat-file --batch` ended, or wrote an answer that GitRevisions cannot follow. It is a CalledProcessError,
    so the checks report it as they report a git command that failed: as an UNKNOWN of the whole run, which fails
    in every package, and not as an UNKNOWN about one target."""

    def __init__(self, message, returncode=None):
        super().__init__(returncode, list(GitRevisions.COMMAND))
        self.message = message

    def __str__(self):
        return self.message


class GitRevisions:
    """Read Git revisions through one `git cat-file --batch -z` process, started at the first read.

    The action check reads its two revisions in about fifteen steps: their file lists, the files it compares,
    the tree ids, the recorder and the changed paths. A git process for each step took up to a second to start
    on a loaded machine. Use it as a context manager or call close(), which ends the process. The names go to git
    ended by NUL bytes (`-z`), so a name that holds a newline or ends in a carriage return reads as itself."""

    COMMAND = ("git", "cat-file", "--batch", "-z")
    _OBJECT = re.compile(rb"([0-9a-f]{40}|[0-9a-f]{64}) (blob|tree|commit|tag) ([0-9]+)\n")
    # From Git 2.51, git answers a path that names a gitlink with `<oid> submodule` (builtin/cat-file.c).
    _GITLINK = re.compile(rb"(?:[0-9a-f]{40}|[0-9a-f]{64}) submodule\n")

    def __init__(self):
        self.process = None
        self.listings = {}

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()

    def close(self):
        if self.process is not None:
            self._discard()

    def _discard(self):
        """Stop using the process and return its exit status. Its pipes close before the wait, so a process that
        still has answers to write ends instead of waiting for a reader."""
        process, self.process = self.process, None
        with contextlib.suppress(OSError):
            process.stdin.close()
        process.stdout.close()
        return process.wait()

    def objects(self, names):
        """The (kind, id, bytes) of each object that a name of `names` gives, in order. A name that gives no
        object raises ValueError, after every answer of the batch is read, so the process stays in step with its
        answers. When git ends, or writes an answer this reader cannot follow, the process is killed and
        GitProcessError is raised."""
        names = list(names)
        if not names:
            return []
        if any("\0" in name for name in names):
            raise ValueError("git cannot read a name that holds a NUL byte")
        if self.process is None:
            self.process = subprocess.Popen(self.COMMAND, stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        process = self.process
        # git answers each name before it reads the next one, and stops while its output pipe is full. A writer
        # thread sends the names while this thread reads the answers, so a batch larger than a pipe cannot stop
        # both processes.
        writer = threading.Thread(target=self._send, args=(process, "".join(f"{name}\0" for name in names).encode()))
        writer.start()
        try:
            answers = [self._receive(process, name) for name in names]
        except BaseException as error:
            # The answers after this one cannot be matched to their names any more. Kill the process, so that
            # neither the writer nor close() waits for it.
            process.kill()
            writer.join()
            returncode = self._discard()
            if isinstance(error, GitProcessError):
                error.returncode = returncode
            raise
        writer.join()
        for answer in answers:
            if isinstance(answer, ValueError):
                raise answer
        return answers

    @staticmethod
    def _send(process, data):
        try:
            process.stdin.write(data)
            process.stdin.flush()
        except BrokenPipeError:
            pass  # _receive reports that the process ended.

    def _receive(self, process, name):
        echo = name.encode()
        header = process.stdout.readline()
        if b"\n" in echo and header == echo.partition(b"\n")[0] + b"\n":
            # git echoes a name that gives no object, newlines and all: read the rest of the echo.
            for _ in range(echo.count(b"\n")):
                line = process.stdout.readline()
                header += line
                if not line.endswith(b"\n"):
                    break
        if not header.endswith(b"\n"):
            raise GitProcessError(f"git cat-file ended before it read {name}")
        if header in (echo + b" missing\n", echo + b" ambiguous\n") or self._GITLINK.fullmatch(header):
            return ValueError(f"{name}: {header.rsplit(b' ', 1)[1].decode().strip()}")
        answer = self._OBJECT.fullmatch(header)
        if answer is None:
            raise GitProcessError(f"git cat-file answered {name} with {header[:200]!r}, which this reader cannot "
                                  "follow")
        oid, kind, size = answer[1], answer[2], int(answer[3])
        data = process.stdout.read(size + 1)
        if len(data) != size + 1:
            raise GitProcessError(f"git cat-file ended inside {name}")
        if not data.endswith(b"\n"):
            raise GitProcessError(f"git cat-file wrote more than the {size} bytes it gave for {name}")
        return kind.decode(), oid.decode(), data[:-1]

    def tree_id(self, revision):
        return self.objects([f"{revision}^{{tree}}"])[0][1]

    def listing(self, revision):
        """Map each path in the tree of `revision`, below every directory, to its mode and object id: the
        paths and the canonical modes that `git ls-tree -r` lists. A tree that git's tree reader refuses raises
        ValueError, as do a directory entry that names no tree and a path whose name is no UTF-8 text."""
        [(_, root, data)] = self.objects([f"{revision}^{{tree}}"])
        if root not in self.listings:
            result, level = {}, [("", root, data)]
            while level:
                directories = []
                for prefix, oid, tree in level:
                    for mode, name, entry in tree_entries(tree, len(root) // 2, f"{revision}: tree {oid}"):
                        path = prefix + name.decode()
                        if mode == b"040000":
                            directories.append((f"{path}/", entry))
                        else:
                            result[path] = mode, entry
                answers = self.objects(entry for _, entry in directories)
                for (path, entry), (kind, _, _) in zip(directories, answers, strict=True):
                    if kind != "tree":
                        raise ValueError(f"{revision}: {path} names {kind} {entry}, not a tree")
                level = [(prefix, entry, tree) for (prefix, entry), (_, _, tree) in zip(directories, answers)]
            self.listings[root] = result
        return self.listings[root]

    def tracked(self, revision):
        return set(self.listing(revision))

    def changed(self, base, head):
        """The paths whose mode or object differ between the two revisions, or that only one of them has:
        the paths that `git diff --name-only --no-renames` lists."""
        before, after = self.listing(base), self.listing(head)
        return {path for path in before.keys() | after.keys() if before.get(path) != after.get(path)}

    def files(self, revision, paths, problems=None):
        """The text of each path of `paths` at `revision`, read as the head's files are read: bytes whose
        text this check cannot read are a reason naming that path, recorded in `problems` where a
        caller gives one, and the file is left out rather than ending the run. The base is history
        and no one can fix it."""
        paths = sorted(paths)
        result = {}
        for path, (kind, _, raw) in zip(paths, self.objects(f"{revision}:{path}" for path in paths), strict=True):
            if kind != "blob":
                raise ValueError(f"{revision}:{path}: expected a blob")
            try:
                result[path] = raw.decode()
            except UnicodeDecodeError as error:
                if problems is None:
                    raise ValueError(f"{revision}:{path}: its bytes are no UTF-8 text ({error.reason})") from None
                problems.append(f"{revision}:{path}: its bytes are no UTF-8 text ({error.reason}), so this "
                                "comparison reads none of it, and every other finding stands")
        return result

    def blobs(self, revision, paths):
        """The bytes of each path of `paths` at `revision`, in order."""
        answers = self.objects(f"{revision}:{path}" for path in paths)
        for path, (kind, _, _) in zip(paths, answers, strict=True):
            if kind != "blob":
                raise ValueError(f"{revision}:{path}: expected a blob")
        return [raw for _, _, raw in answers]


def git_files(base, paths, problems=None):
    """The text of each path of `paths` at `base`, as `GitRevisions.files` reads it."""
    with GitRevisions() as revisions:
        return revisions.files(base, paths, problems)


def source_candidates():
    result = subprocess.run(
        ["git", "grep", "-l", "-z", "-F", "-e", "bun:test", "--",
         "*.ts", "*.tsx", "*.mts", "*.cts", "*.js", "*.jsx", "*.mjs", "*.cjs"],
        check=False, capture_output=True, text=True,
    )
    if result.returncode not in (0, 1):
        raise ValueError(f"could not enumerate Bun test callers: {result.stderr.strip()}")
    return set(result.stdout.rstrip("\0").split("\0")) - {""}


def syntax_inputs(old_files, old, head):
    paths = old.keys() | head.keys()
    result, before, after = {}, {}, {}
    for path in paths:
        if not SOURCE.search(path):
            continue
        current = head.get(path)
        prior = old.get(path, current if path in old_files else None)
        for rev, text, ids in (("base", prior, before), ("head", current, after)):
            if text is not None and ("bun:test" in text or "setDefaultTimeout" in text or "jest.setTimeout" in text):
                unique = path if prior == current else f"{rev}:{path}"
                result[unique] = [path, text]
                ids[path] = unique
    return result, before, after


def build_calls(source):
    """Starlark BUILD call syntax is a Python expression subset; never evaluate it."""
    tree = ast.parse(source)
    for call in ast.walk(tree):
        if not isinstance(call, ast.Call) or not isinstance(call.func, ast.Name) or call.func.id not in ("bun_test", "bun_script_test"):
            continue
        yield call.func.id, {item.arg: item.value for item in call.keywords}, call.lineno


def expanded_bun_runner(graph, public):
    if graph.rules[public].kind != "timed_service_test":
        return public
    service, = graph.values(public, "service")
    if graph.rules[service].kind != "service_test_binary":
        raise ValueError(f"{service} is not the runner of {public}")
    return service


def runner_command(graph, runner, files):
    args = graph.values(runner, "args")
    directory = args[args.index("$(rlocationpath @bun//:bun)") + 2]
    manifest = str(PurePosixPath(directory) / "package.json")
    return directory, command_words(list(args[args.index("--") + 1:]), files.get(manifest, "{}"))


def runner_env(graph, runner):
    return {row["key"]: row["value"] for row in graph.rules[runner].attrs.get("env", {}).get("stringDictValue", ())}


def graph_commands(graph, files, problems):
    for rule in graph.tests():
        if "--junit" not in graph.values(rule, "args"):
            continue
        try:
            runner = expanded_bun_runner(graph, rule)
            directory, words = runner_command(graph, rule, files)
            label = runner_env(graph, runner).get("LEGION_CASE_CAP_TARGET", rule)
            if label == rule and rule.endswith("_service") and graph.rules[rule].kind == "service_test":
                label = rule.removesuffix("_service")
            yield label, directory, words
        except (ValueError, KeyError, IndexError) as error:
            problems.append(f"{rule}: {error}")


def manifest_commands(files):
    for path, text in files.items():
        if PurePosixPath(path).name != "package.json":
            continue
        manifest = manifest_object(text)
        if manifest is None:
            continue
        for name, script in (manifest.get("scripts") or {}).items():
            if not isinstance(script, str) or "bun test" not in script:
                continue
            lexer = shlex.shlex(script, posix=True, punctuation_chars=";&|")
            lexer.whitespace_split = True
            words = list(lexer)
            occurrence = 0
            for i, word in enumerate(words[:-1]):
                if word == "bun" and words[i + 1] == "test":
                    end = next((j for j in range(i + 2, len(words)) if words[j] in ("&&", "||", ";", "&", "|")), len(words))
                    yield (path, name, occurrence), command_timeout(words[i + 2:end], enforce=False)
                    occurrence += 1


def config_values(files):
    for path, text in files.items():
        if PurePosixPath(path).name == "bunfig.toml":
            config = tomllib.loads(text).get("test", {})
            for flag in ("retry", "repeat", "repeats", "rerunEach"):
                if flag in config:
                    raise ValueError(f"{path}: Bun retries/repeats are not allowed")
            if "timeout" in config:
                timeout = config["timeout"]
                if type(timeout) is not int or timeout <= 0:
                    raise ValueError(f"{path}: test.timeout is not a positive integer literal")
                yield path, timeout


def read_caps(text, commands):
    cases = defaultdict(list)
    targets = {command[0] for command in commands}
    for (target, runner, case), row in read_rows(text.encode(), EXCEPTIONS, labels=targets).items():
        if runner == "bun":
            cases[(target, *json.loads(case))].append(row.cap * 1000)
    return cases


def applies(path, directory, words):
    rel = PurePosixPath(path)
    try:
        rel = str(rel.relative_to(PurePosixPath(directory)))
    except ValueError:
        return False
    includes, excludes, preloads = track_words(words)
    discovered = re.search(r"[._](?:test|spec)\.[cm]?[jt]sx?$", rel)
    picked = any(include in rel for include in includes) if includes else discovered
    return (picked or rel in preloads) and not any(fnmatch.fnmatch(rel, pattern) for pattern in excludes)


_BUN_BINARY = "$(rlocationpath @bun//:bun)"


def bun_command(graph, name, wrappers=()):
    """(directory, words after `--`) of the Bun runner `name`, from its own args or, where a
    service wrapper passes them (bazel/sh/defs.bzl's service_runner_test), from those of the
    `wrappers` whose args name the pinned Bun; None where no args name it, or two commands do."""
    holders = [name] if _BUN_BINARY in graph.values(name, "args") else [
        wrapper for wrapper in wrappers if _BUN_BINARY in graph.values(wrapper, "args")]
    commands = set()
    for holder in holders:
        args = list(graph.values(holder, "args"))
        start = args.index(_BUN_BINARY)
        if "--" in args[start + 3:]:
            commands.add((args[start + 2], tuple(args[args.index("--", start + 3) + 1:])))
    return next(iter(commands)) if len(commands) == 1 else None


def files_run(graph, name, manifest_text, tracked, wrappers=()):
    """The tracked files the Bun runner `name` runs, read from its command as this check reads a
    capped command (command_words, then applies), or None where the test files of its data count
    as run (bazel/test-inventory.sh).

    A `bun test` command, or `bun run` of a script that is one literal `bun test`, runs the files
    of its srcs and data that applies picks: those its path filters name, or Bun's test file names
    under its directory where it names none, less its ignore patterns. A file it names that the
    target does not declare is not in its sandbox, so this target does not run it. Another command
    that runs Bun (a type check, a lint) is no test run: it reads only the declared files it names.
    A command that runs a shell script may run the test files of its data, as
    codegraph-text-test.sh does, so it gives None; so does a capped run whose command this module
    cannot read, which graph_commands reports. manifest_text(path) is the text of the package.json
    at path, or None. wrappers are the service wrappers that start `name` (bun_command)."""
    if not graph.listed(name, "tags", r"\bbun-runner\b"):
        return None
    found = bun_command(graph, name, wrappers)
    if found is None or found[1][:1] != ("bun",):
        return None
    directory, command = found[0], list(found[1])
    declared = {path for path in map(path_of, graph.values(name, "srcs") + graph.values(name, "data"))
                if path in tracked}
    try:
        words = command_words(command, manifest_text(str(PurePosixPath(directory) / "package.json")) or "{}")
    except ValueError:
        if graph.listed(name, "tags", r"\bbun-case-cap\b"):
            return None
        return {posixpath.normpath(posixpath.join(directory, word)) for word in command} & declared
    return {path for path in declared if applies(path, directory, words)}


def effective(calls, command_default, target, *, previous):
    timeout = command_default
    for call in calls:
        bound = call.get("map", {}).get(target) if call.get("map") is not None else call["literal"]
        if bound is None and previous:
            bound = call.get("resolved")
        if call["kind"] == "default" and bound is not None:
            timeout = bound
        yield call, timeout if bound is None else bound


def compare_sources(path, prior, current, commands, caps, problems, *, table_bounds=None, moved=None,
                    base_budgets=None):
    """Append to `problems` each timeout of `current` that rose from `prior`. `base_budgets` maps a
    `casecap.registrations.case_key` to the lowest budget the base receipts register that case at."""
    if not commands:
        commands = [("", DEFAULT_MS, DEFAULT_MS)]
    comparisons = [
        (
            target,
            moved_values(moved or {}, target, after)
            | {site(item): value for item, value in effective(prior, before, target, previous=True)},
            {site(item): value for item, value in effective(current, after, target, previous=False)},
            after,
        )
        for target, before, after in commands
    ]
    records = {site(item): item for item in prior}
    for call in current:
        where = f"{path}:{call['line']}: Bun {call['kind']} {call['key']}"
        key = site(call)
        old = records.get(key)
        bound = call["literal"]
        certified_table = (
            table_bounds.get(tuple(json.loads(call["key"])))
            if table_bounds and call["table"] and bound is not None else None
        )
        if call["raw"] is not None and call.get("map") is None and (bound is None or not 0 < bound < 2**32):
            # Introducing change: a pre-existing opaque legacy registration can neither be
            # copied nor edited. New or changed declarations must be reviewable literals.
            if (
                not old or old["raw"] != call["raw"] or old.get("resolved") != call.get("resolved")
                or old.get("rawText") != call.get("rawText")
            ):
                problems.append(f"{where}: timeout must be a positive integer literal, got {call['raw']}")
            continue
        if mapping := call.get("map"):
            prior_mapping = old.get("map") if old else None
            budgets = {target: before for target, before, _ in commands}
            for target, value in mapping.items():
                allowed = (prior_mapping or {}).get(target, budgets.get(target))
                if not old or allowed is None or value > allowed:
                    problems.append(f"{where}: hook timeout for {target} rose from {allowed} to {value} ms")
        # A case the base registered through code this scan cannot read, and that this change
        # registers at a new site under the same literal title path, keeps its base receipts' budget.
        # A table's or a computed name is not a literal title path.
        receipted = base_budgets is not None and call["kind"] == "row" and call.get("computed") is False
        for target, before_map, after_map, after in comparisons:
            value = after_map[key]
            previous = certified_table if certified_table is not None else before_map.get(key, after)
            recorded = base_budgets.get((target, *call["id"])) if receipted and key not in before_map else None
            if recorded is not None:
                previous = max(previous, recorded)
            allowed = max(caps.get((target, *call["id"]), [0])) if call["kind"] == "row" else 0
            legacy = (old and old.get("resolved", old["literal"]) == value) or recorded == value
            # A table's template is not a JUnit case ID. Its existing source site
            # may retain the prior native bound; JUnit enforces listed rows only.
            old_table = old and old["table"] and call["table"]
            unlisted = call["kind"] == "row" and value > allowed and not (legacy or old_table or certified_table is not None)
            if value > previous or (bound is not None and value > MAX_MS and (call["kind"] == "default" or unlisted)):
                problems.append(f"{where}: timeout rose from {previous} to {value} ms or is not listed")
                break


# The static scanner cannot execute guarded defaults registered by imported helpers.
# For these four first-adoption sites, fingerprint only the audited timeout inputs.
_TABLE_PACKAGE = "packages/pi-legion/"
_TABLE_FIXTURES = "packages/test-fixtures/"
_TABLE_LAUNCHES = frozenset(("bun_test", "bun_test_plugin"))
_TABLE_LAUNCH_ARGS = frozenset((
    "name", "script", "bun_args", "directory", "deadline", "timeout", "size",
    "services", "env", "before", "install", "store_in_copy",
))
_TABLE_DECISIVE_FILES = (
    ".bun-version",
    "bazel/bun/runner.sh",
    _TABLE_PACKAGE + "bunfig.toml",
    _TABLE_PACKAGE + "test-timeout-preload.ts",
    _TABLE_PACKAGE + "test/omp-logs.ts",
    _TABLE_PACKAGE + "test/prewarm-omp.ts",
    _TABLE_PACKAGE + "scripts/skill-scenarios/rig.test.ts",
    _TABLE_PACKAGE + "scripts/skill-scenarios/test-limit.ts",
    _TABLE_PACKAGE + "src/controller-session.test.ts",
    _TABLE_FIXTURES + "src/deadline.ts",
    _TABLE_FIXTURES + "src/row-clock.ts",
    _TABLE_FIXTURES + "src/row-deadline.ts",
    "packages/contracts/src/held-secrets-test-preload.ts",
    "scripts/e2e/lib/row-waits.ts",
)
_TABLE_PROJECTED_FILES = (
    _TABLE_PACKAGE + "package.json",
    _TABLE_FIXTURES + "package.json",
    _TABLE_PACKAGE + "BUILD.bazel",
    "bazel/bun/defs.bzl",
)
_TABLE_HEAD_FILES = (".bun-version", _TABLE_PACKAGE + "test/prewarm-omp.ts")
_TABLE_GRAPH_ATTRS = ("args", "env_inherit", "service", "services", "test", "size", "timeout")


def resolved_table_launch_inputs(graph, files):
    resolved = {}
    exports = workspace_exports(files)
    for name in sorted(_TABLE_LAUNCHES):
        public = f"//{_TABLE_PACKAGE.rstrip('/')}:{name}"
        runner = expanded_bun_runner(graph, public)
        if runner == public or runner_env(graph, runner).get("LEGION_CASE_CAP_TARGET") != public:
            raise ValueError(f"{public}: audited Bun launch does not resolve to its capped service")
        for label in (public, runner):
            attrs = {key: graph.values(label, key) for key in _TABLE_GRAPH_ATTRS}
            if not attrs["args"]:
                raise ValueError(f"{label}: no expanded arguments for the audited Bun launch")
            attrs["env"] = runner_env(graph, label)
            resolved[label] = compact_timeout_input(attrs)
        directory, words = runner_command(graph, public, files)
        preloads = preload_paths(directory, words, files, exports)
        if not preloads:
            raise ValueError(f"{public}: no resolved audited Bun preloads")
        resolved[public + " resolved preloads"] = compact_timeout_input(preloads)
    return resolved


def referenced_bindings(source, expressions):
    """Include the trusted base's bindings behind audited launch expressions."""
    definitions = {}
    for statement in ast.parse(source).body:
        if isinstance(statement, ast.Assign) and len(statement.targets) == 1:
            target = statement.targets[0]
            if isinstance(target, ast.Name):
                definitions[target.id] = statement.value
    def names(nodes):
        return {item.id for node in nodes for item in ast.walk(node) if isinstance(item, ast.Name)}
    pending = names(expressions) & definitions.keys()
    selected = {}
    while pending:
        name = pending.pop()
        value = definitions[name]
        selected[name] = ast.dump(value)
        pending.update(names((value,)) & (definitions.keys() - selected.keys()))
    return selected


def table_timeout_inputs(base, graph, launch_files):
    files = git_files(base, set(_TABLE_DECISIVE_FILES + _TABLE_PROJECTED_FILES))
    missing = set(_TABLE_DECISIVE_FILES + _TABLE_PROJECTED_FILES) - files.keys()
    if missing:
        raise ValueError(f"UNKNOWN: audited Bun timeout input missing: {min(missing)}")
    selected = {path: files[path] for path in _TABLE_DECISIVE_FILES}
    try:
        pi_manifest = _TABLE_PACKAGE + "package.json"
        fixture_manifest = _TABLE_FIXTURES + "package.json"
        selected[pi_manifest] = json.loads(files[pi_manifest])["scripts"]["test:main"]
        exports = json.loads(files[fixture_manifest])["exports"]
        selected[fixture_manifest] = compact_timeout_input({
            name: exports[name] for name in ("./deadline", "./row-clock", "./row-deadline")
        })
        build = _TABLE_PACKAGE + "BUILD.bazel"
        launches = sorted(
            (name, {key: value for key, value in attrs.items() if key in _TABLE_LAUNCH_ARGS})
            for kind, attrs, _ in build_calls(files[build])
            if kind == "bun_test" and isinstance(attrs.get("name"), ast.Constant)
            and (name := attrs["name"].value) in _TABLE_LAUNCHES
        )
        if [name for name, _ in launches] != sorted(_TABLE_LAUNCHES):
            raise ValueError("cannot resolve both audited public Bun launches")
        selected[build] = compact_timeout_input({
            "launches": [(name, {key: ast.dump(value) for key, value in attrs.items()}) for name, attrs in launches],
            "bindings": referenced_bindings(files[build], [value for _, attrs in launches for value in attrs.values()]),
        })
        macro = "bazel/bun/defs.bzl"
        functions = {node.name: ast.dump(node) for node in ast.parse(files[macro]).body if isinstance(node, ast.FunctionDef)}
        selected[macro] = compact_timeout_input({name: functions[name] for name in ("_runner_test", "bun_test")})
        selected.update(resolved_table_launch_inputs(graph, launch_files))
        selected.update({f"replay:{path}": launch_files[path] for path in _TABLE_HEAD_FILES})
    except (IndexError, KeyError, SyntaxError, TypeError, ValueError) as error:
        raise ValueError(f"UNKNOWN: cannot resolve audited Bun timeout inputs: {error}") from error
    return {path: hashlib.sha256(value.encode()).hexdigest() for path, value in selected.items()}


def compact_timeout_input(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"))


def require_table_bootstrap_inputs(base, graph, launch_files):
    data = (CHECKER / "bun-table-timeout-inputs.json").read_bytes()
    expected = "09e0cf646528390ac653e91673c51195439cd4f4542c167b400e21eb95c1f165"
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError("UNKNOWN: Bun table bootstrap input manifest does not match the audited census")
    audited = json.loads(data)
    actual = table_timeout_inputs(base, graph, launch_files)
    changed = sorted(path for path in audited.keys() | actual.keys() if audited.get(path) != actual.get(path))
    if changed:
        raise ValueError(
            f"UNKNOWN: audited Bun table timeout inputs differ at {len(changed)} "
            f"path(s); first: {changed[0]}"
        )


def bootstrap_table_bounds(base, sources, graph, launch_files, *, adopted):
    # The case list in the trusted base ends the bootstrap. Compare that base
    # directly, without reading or using any recorded historical allowances.
    if adopted:
        return {}
    require_table_bootstrap_inputs(base, graph, launch_files)
    data = (CHECKER / "bun-table-timeout-bootstrap.json").read_bytes()
    expected = "5d7fa8169353f636c8ab9d31b2820a8402a77bdbe707b0be9e32eae706d8bc70"
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError("Bun table bootstrap bounds do not match the audited census")
    result = defaultdict(dict)
    for path, identity, digests, cap, native in json.loads(data):
        old = sources.get(path)
        if old is None or hashlib.sha256(old.encode()).hexdigest() not in digests:
            raise ValueError(f"{path}: trusted Bun table source does not match the audited census")
        site_key = tuple(identity)
        if site_key in result[path] or not 60_000 < cap <= native < 2**32:
            raise ValueError(f"{path}: invalid or duplicate Bun table bootstrap timeout for {identity}")
        result[path][site_key] = cap
    return result


def bootstrap_bounds(base):
    # The first comparison reads the measured native operands at the seed. A
    # later change compares literal syntax with literal syntax and ignores this file.
    existing = subprocess.check_output(
        ["git", "ls-tree", base, "--", _CHECK_PATH], text=True,
    )
    if existing:
        return {}
    data = (CHECKER / "bun-timeout-bootstrap.json").read_bytes()
    expected = "608af9b0117496e7c969810b1da53a74c2eb13b5057b5f4aa67f581c457e4ca9"
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError("Bun bootstrap bounds do not match the audited seed")
    rows = json.loads(data)
    bounds = {}
    for path, kind, operand, milliseconds in rows:
        key = (path, kind, operand)
        if key in bounds or type(milliseconds) is not int or not 0 < milliseconds < 2**32:
            raise ValueError(f"{path}: invalid or duplicate Bun bootstrap timeout for {operand}")
        bounds[key] = milliseconds
    return bounds


def apply_bootstrap_bounds(path, calls, bounds):
    for call in calls:
        if call["raw"] is None or call.get("resolved") is not None:
            continue
        if (value := bounds.get((path, call["kind"], call["raw"]))) is not None:
            call["resolved"] = value

def site(call):
    return call["kind"], call["key"]


def declaration(call):
    return call["kind"], tuple(json.loads(call["key"])[:-1]), call["text"]


def allocate_moves(added, deleted, kept, unusable=frozenset(), runners=None):
    base_runners, head_runners = runners if runners else ({}, {})
    holders = defaultdict(list)
    for path, answer in sorted(deleted.items()):
        for index, call in enumerate(answer["calls"]):
            holders[declaration(call)].append((path, index, call.get("plain")))
    blocked = {declaration(call) for calls in kept.values() for call in calls}

    def holder(call, taken, destination):
        found = holders.get(declaration(call), [])
        paths = {path for path, _, _ in found}
        if not call.get("plain") or declaration(call) in blocked or len(paths) != 1 or paths & unusable:
            return None
        # A donor's limit may reach no more target registrations than it already had: a file two
        # targets run would give each of them the one target's limit, which the comparison refuses.
        if len(head_runners.get(destination, ())) > len(base_runners.get(next(iter(paths)), ())):
            return None
        return next(((path, index) for path, index, plain in found if plain and (path, index) not in taken), None)

    used, moves, sources = set(), {}, {}
    for path, calls in sorted(added.items()):
        rows = [call for call in calls if call["kind"] not in ("default", "hook")]
        sources[path] = set()
        for call in rows:
            found = holder(call, used, path)
            if found is None:
                sources[path].add(None)
                continue
            used.add(found)
            sources[path].add(found[0])
            moves.setdefault(path, {})[site(call)] = (deleted[found[0]], found[1])
    for path, calls in sorted(added.items()):
        if None in sources[path] or len(sources[path]) > 1:
            continue
        used_here = set()
        for call in calls:
            if call["kind"] not in ("default", "hook"):
                continue
            found = holder(call, used_here, path)
            if found is None or (sources[path] and found[0] not in sources[path]):
                continue
            used_here.add(found)
            moves.setdefault(path, {})[site(call)] = (deleted[found[0]], found[1])
    return moves


def moved_values(moved, target, after):
    values, cache = {}, {}
    for key, (answer, index) in moved.items():
        if id(answer) not in cache:
            cache[id(answer)] = prior_values(answer["calls"], target, answer.get("setterValue"))
        values[key] = max(cache[id(answer)][index], after)
    return values


def prior_values(calls, target, setter_value=False):
    def bound_of(call):
        bound = call.get("map", {}).get(target) if call.get("map") is not None else call["literal"]
        return call.get("resolved") if bound is None else bound

    floor = min(
        (bound_of(call) or 0 for call in calls if call["kind"] == "default" and not call.get("plain")),
        default=None,
    )
    if setter_value:
        floor = 0
    timeout, values = DEFAULT_MS, []
    for call in calls:
        bound = bound_of(call)
        if call["kind"] == "default" and call.get("plain"):
            timeout = bound or 0
        if bound is None:
            values.append(timeout if floor is None else min(timeout, floor))
        else:
            values.append(bound)
    return values


def literal_rows(answer):
    """The rows a scanned file registers under a literal name, or None where the file registers a
    name the code computes: only a complete census of a file can prove a name went away, and a
    file with a computed name has none, however many literal names it holds beside it."""
    if not answer or answer.get("computedNames"):
        return None
    return answer.get("staticRows")


def stale_source_rows(previous, current, existing):
    """Only a complete literal registration census can prove a name went away."""
    if previous is None or current is None:
        return []
    return sorted(set(existing) & {tuple(row) for row in previous} - {tuple(row) for row in current})


def head_texts(paths, preloaded=None, rejected=frozenset()):
    """The text of each path of `paths` at this head: the inventory's loader read every manifest
    once and gives it here (`preloaded`), and a path it rejected (`rejected`) is left out rather
    than opened again. Only a path no loader read is opened here.

    A path is matched by what the file system resolves it to, so another spelling of a file the
    loader read, `./pkg/package.json` beside `pkg/package.json`, is that file, not a second one."""
    preloaded = preloaded or {}
    by_file = {os.path.realpath(path): text for path, text in preloaded.items()}
    refused = {os.path.realpath(path) for path in rejected}
    read = {}
    for path in paths:
        real = os.path.realpath(path)
        if real in by_file:
            read[path] = by_file[real]
        elif real not in refused and Path(path).is_file():
            read[path] = Path(path).read_text()
    return read


def recorder_digest(ref, revisions=None):
    """The digest of the Bun registration recorder at `ref`, as the receipts it captures name it. `revisions`
    is the GitRevisions to read it with, by default one of its own."""
    if revisions is None:
        with GitRevisions() as revisions:
            return recorder_digest(ref, revisions)
    return hashlib.sha256(b"\0".join(revisions.blobs(ref, _RECORDER_PATHS))).hexdigest()


def base_receipt_budgets(base):
    """The budgets of `casecap.registrations.base_case_budgets` from the workflow artifact that the
    inventory step names, or None. Without them a newly visible row keeps its target default, so a
    missing or unreadable artifact can only make this check stricter."""
    root = os.environ.get("LEGION_BUN_RECEIPTS")
    if not root:
        return None
    try:
        tree = subprocess.check_output(["git", "rev-parse", "--verify", f"{base}^{{tree}}"], text=True).strip()
        budgets = base_case_budgets(Path(root), tree, recorder_digest=recorder_digest(base))
    except (OSError, KeyError, TypeError, ValueError, subprocess.CalledProcessError) as error:
        print(f"Bun timeout ratchet: did not read the base receipts ({error}); "
              "a newly visible row keeps its target default")
        return None
    print(f"Bun timeout ratchet: the base receipts register {len(budgets)} cases")
    return budgets


def check(graph, base, previous_graph, problems, preloaded=None, rejected=frozenset()):
    try:
        has_trusted_base = bool(base)
        if not base:
            # Local graphs without a CI comparison still enforce declarations against HEAD.
            if os.environ.get("GITHUB_ACTIONS") == "true":
                raise ValueError("trusted change base is missing")
            base = "HEAD"
        head_files, old_files = tracked_files(), tracked_files(base)
        changed = set(subprocess.check_output(["git", "diff", "--name-only", "--no-renames", "-z", base, "--"], text=True).split("\0"))
        introduced = has_trusted_base and _CHECK_PATH in old_files
        scope = registration_scope(changed, introduced=introduced)
        manifests = {"package.json", "test-case-exceptions.tsv", "bunfig.toml"}
        if scope is None:
            relevant = source_candidates() | {path for path in changed if SOURCE.search(path)}
            if str(EXCEPTIONS) not in old_files:
                manifests.update(("BUILD.bazel", "BUILD"))
        else:
            relevant = scope.copy()
        relevant.update(
            path for path in head_files | old_files
            if path.rsplit("/", 1)[-1] in manifests
        )
        if str(EXCEPTIONS) not in old_files:
            relevant.update(_TABLE_HEAD_FILES)
        head = head_texts(relevant & head_files, preloaded, rejected)
        old = {path: text for path, text in head.items() if path in old_files and path not in changed}
        old.update(git_files(base, (changed | (old_files - head_files)) & relevant & old_files, problems))
        # The base is read to compare, not to judge: a manifest of it this check cannot read is a
        # reason naming it, and every finding of the head still reports. No one can fix history.
        head = shaped_manifests(head, problems, "")
        old = shaped_manifests(old, problems, f"{base}:")
        current_commands = list(graph_commands(graph, head, problems))
        if not current_commands:
            if any(graph.values(rule, "tags") and "bun-case-cap" in graph.values(rule, "tags") for rule in graph.tests()):
                raise ValueError("no commands for Bun case-cap actions")
            return
        old_commands = {}
        commands_changed = False
        new_targets = set()
        if previous_graph is not None:
            compared_commands = list(graph_commands(previous_graph, old, problems))
            old_commands = {target: (directory, words) for target, directory, words in compared_commands}
            commands_changed = sorted(compared_commands) != sorted(current_commands)
            if scope is not None and not scope and not commands_changed and not problems:
                print(f"Bun timeout ratchet: no launch inputs or registration sources changed from {base}")
                return
            new_targets = {target for target, _, _ in current_commands} - old_commands.keys()
        old_exports, head_exports = workspace_exports(old), workspace_exports(head)
        preload_sources = set()
        file_commands = []
        for target, directory, words in current_commands:
            after = command_timeout(words)
            before_dir, before_words = old_commands.get(target, (directory, () if target in new_targets else words))
            before = command_timeout(before_words, enforce=False)
            if target not in new_targets and after > before:
                problems.append(f"{target}: --timeout rose from {before} to {after} ms")
            held = graph.sources(graph.deps([target]))
            members = {label[2:].replace(":", "/", 1).lstrip("/") for label in held}
            old_preloads = preload_paths(before_dir, before_words, old, old_exports)
            new_preloads = preload_paths(directory, words, head, head_exports)
            preload_sources.update(old_preloads + new_preloads)
            file_commands.append((target, directory, words, before_dir, before_words, before, after, members, old_preloads, new_preloads))
        if scope is not None and (commands_changed or changed & preload_sources):
            scope = None  # Other sources can inherit the changed command default.
            preload_sources.update(source_candidates())
        additional = preload_sources - relevant
        head.update(shaped_manifests(head_texts(additional & head_files, preloaded, rejected), problems, ""))
        old.update({path: head[path] for path in additional & head.keys() & old_files - changed})
        old.update(shaped_manifests(
            git_files(base, (changed | (old_files - head_files)) & additional & old_files, problems),
            problems, f"{base}:"))
        for read in (manifest_commands, config_values):
            current, previous = dict(read(head)), dict(read(old))
            for key in current.keys() | previous.keys():
                after, before = current.get(key, DEFAULT_MS), previous.get(key, DEFAULT_MS)
                if after > MAX_MS or (key in previous and after > before):
                    problems.append(f"{key}: Bun default rose from {before} to {after} ms or exceeds {MAX_MS} ms")
        inputs, before_ids, after_ids = syntax_inputs(old_files, old, head)
        if not inputs and scope is None:
            raise ValueError("no Bun registration source files found")
        scanned = parse_sources(inputs, timeout_compiler()) if inputs else {}
        caps = read_caps(head.get(str(EXCEPTIONS), ""), current_commands)
        by_file = defaultdict(list)
        if introduced:
            for target, path, *parts in caps:
                by_file[path].append((target, (path, *parts)))
        old_bounds = {} if introduced else bootstrap_bounds(base)
        old_tables = bootstrap_table_bounds(base, old, graph, head, adopted=str(EXCEPTIONS) in old_files)
        for path, source in before_ids.items():
            apply_bootstrap_bounds(path, scanned[source]["calls"], old_bounds)
        effective = []
        for target, directory, words, old_dir, old_words, before, after, members, old_preloads, new_preloads in file_commands:
            old_limit = inherited_default(old_words, before, old_preloads, before_ids, scanned, problems, historical=True)
            base_preload_ids = None
            if previous_graph is not None:
                base_preload_ids = (
                    {path: before_ids[path] for path in old_preloads if path in before_ids and path not in changed}
                    if target in old_commands else {}
                )
            new_limit = inherited_default(words, after, new_preloads, after_ids, scanned, problems, base_preload_ids=base_preload_ids)
            if target not in new_targets and new_limit > old_limit:
                problems.append(f"{target}: inherited Bun default rose from {old_limit} to {new_limit} ms")
            effective.append((target, directory, words, old_dir, old_words, old_limit, new_limit, members))
        # A new target has no earlier limit of its own: an existing row keeps the highest limit that a
        # target of the base gave its file.
        given = {}
        reused = {
            path for target, directory, words, *_, members in effective if target in new_targets
            for path in members & before_ids.keys() if applies(path, directory, words)
        }
        for target, (directory, words) in old_commands.items():
            ran = {path for path in reused if applies(path, directory, words)}
            if ran:
                limit = inherited_default(
                    words, command_timeout(words, enforce=False), preload_paths(directory, words, old, old_exports),
                    before_ids, scanned, problems, historical=True,
                )
                held = previous_graph.sources(previous_graph.deps([target]))
                for path in ran & {label[2:].replace(":", "/", 1).lstrip("/") for label in held}:
                    given[path] = max(given.get(path, 0), limit)
        deleted = {path: scanned[key] for path, key in before_ids.items() if path not in head_files}
        checked = after_ids if scope is None else {
            path: key for path, key in after_ids.items() if path in scope
        }
        added = {path: scanned[key]["calls"] for path, key in checked.items() if path not in old_files}
        moves = {}
        if deleted and added:
            kept = {
                path: scanned[key]["calls"] for path, key in before_ids.items() if path in head_files and path in changed
            }
            base_runners, head_runners = defaultdict(set), defaultdict(set)
            for target, (directory, words) in old_commands.items():
                for label in previous_graph.sources(previous_graph.deps([target])):
                    path = label[2:].replace(":", "/", 1).lstrip("/")
                    if path in deleted and applies(path, directory, words):
                        base_runners[path].add(target)
            for target, directory, words, old_dir, old_words, old_limit, new_limit, members in effective:
                for path in members & added.keys():
                    if applies(path, directory, words):
                        head_runners[path].add(target)
            moves = allocate_moves(
                added, deleted, kept,
                {path for path in deleted if old_tables.get(path) or path not in base_runners},
                runners=(base_runners, head_runners),
            )
        base_budgets = base_receipt_budgets(base) if has_trusted_base and checked else None
        for path, key in checked.items():
            current = scanned[key]
            prior = scanned.get(before_ids.get(path), {"calls": [], "problems": []})
            maps = {target for call in current["calls"] + prior["calls"] for target in (call.get("map") or {})}
            comparisons = set()
            direct = set()
            for target, directory, words, old_dir, old_words, before, after, members in effective:
                if path not in members and target not in maps:
                    continue
                comparison = (target, given.get(path, before) if target in new_targets else before, after)
                if target in maps or (applies(path, directory, words) and applies(path, old_dir, old_words)):
                    direct.add(comparison)
                elif not re.search(r"[._](?:test|spec)\.[cm]?[jt]sx?$", path):
                    comparisons.add(comparison)
            if direct:
                comparisons = direct
            elif comparisons:
                comparisons = {max(comparisons, key=lambda command: command[1])}
            problems.extend(current["problems"] if path in changed else set(current["problems"]) - set(prior["problems"]))
            compare_sources(
                path, prior["calls"], current["calls"], sorted(comparisons), caps, problems,
                table_bounds=old_tables.get(path),
                moved=moves.get(path),
                base_budgets=base_budgets,
            )
        for path in changed & by_file.keys():
            prior = literal_rows(scanned.get(before_ids.get(path)))
            current = (
                literal_rows(scanned.get(after_ids.get(path))) if path in head_files else []
            )
            lost = set(stale_source_rows(prior, current, [case for _, case in by_file[path]]))
            for target, case in by_file[path]:
                if case in lost:
                    problems.append(f"{target} bun {json.dumps(case, ensure_ascii=False)}: stale row: remove it")
        if problems:
            problems[:] = sorted(set(problems))
            return
        population = "registration sources" if scope is None else "changed registration sources"
        print(f"Bun timeout ratchet: compared {len(current_commands)} commands and {len(checked)} {population} with {base}")
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        problems.append(str(error))

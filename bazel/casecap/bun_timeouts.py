"""Compare native Bun timeouts with the trusted change base and the case cap list."""

import ast
import fnmatch
import hashlib
import json
import os
import posixpath
import re
import shlex
import subprocess
import sys
import tomllib
from collections import Counter, defaultdict
from pathlib import Path, PurePosixPath

from bazel_patterns import bazel_args, manifest_of
from casecap.graph import EXCEPTIONS, read_rows
from casecap.registrations import compare_target, milliseconds, read_bundle, source_positions, source_site, workflow_identity

DEFAULT_MS = 5_000
MAX_MS = 60_000
ONE_TEST = re.compile(r"bun[ \t]+test(?:[ \t]+[^\s;&|<>()`$'\"\\]+)*")
BLACKHOLE = "bash e2e/__tests__/with-blackhole-network.sh "
SOURCE = re.compile(r"\.[cm]?[jt]sx?$")
CHECKER = Path(__file__).resolve().parent
FLAGS = frozenset(("--retry", "--rerun-each", "--reporter", "--reporter-outfile", "--dots", "--test-worker", "--config", "-c", "--cwd", "--"))
VALUE_FLAGS = frozenset((
    "--timeout", "--preload", "-r", "--require", "-t", "--test-name-pattern", "--path-ignore-patterns",
    "--timings", "--parallel-delay", "--max-concurrency", "--shard", "--seed", "--env-file", "--loader",
    "--define", "--conditions", "--coverage-dir", "--coverage-reporter", "--concurrent-test-glob",
    "--tsconfig-override",
))
_CHECK_PATH = "bazel/casecap/bun_timeouts.py"
_RECEIPT_DRIVER = "bazel/casecap/capture_bun_registrations.py"
_RECORDER_PATHS = ("bazel/bun/registration-mode.sh", "bazel/bun/registrations.ts")
_LAUNCH_FILES = frozenset((
    "BUILD", "BUILD.bazel", "MODULE.bazel", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel",
    ".bazelrc", "bun.lock", "bunfig.toml", "package.json", "test-case-exceptions.tsv",
))
_PROCESS_FIXTURE_CONTEXT = '[["processRowWithSetup",1]]'
_FIXTURE_HOOK_BOUNDS = {
    ("packages/activity/server/process-row.ts", _PROCESS_FIXTURE_CONTEXT, ("", "beforeEach")): 30_000,
    ("packages/activity/server/process-row.ts", _PROCESS_FIXTURE_CONTEXT, ("", "afterEach")): 30_000,
    ("packages/activity/server/surfaces/overview/deploys.test.ts", None, ("beforeAll",)): 20_000,
}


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
        elif flag in ("--preload", "-r", "--require"):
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
    settings = tomllib.loads(files.get(config, ""))
    declared = settings.get("test", {}).get("preload", settings.get("preload", []))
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
    try:
        width = worker_count(words)
    except ValueError:
        return limit
    if not width:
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
            elif value is not None and (call.get("preloadMode") == "always"
                                        or (width > 1 and call.get("preloadMode") == "parallel")):
                limit = value
    return limit


def parse_sources(sources, compiler):
    if not sources:
        return {}
    raw = subprocess.check_output(
        ["node", str(CHECKER / "bun-timeout-ast.cjs"), str(compiler)],
        input=json.dumps(sources), text=True,
    )
    return json.loads(raw)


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


def git_files(base, paths, problems=None):
    """The text of each path of `paths` at `base`, read as the head's files are read: bytes whose
    text this check cannot read are a reason naming that path, recorded in `problems` where a
    caller gives one, and the file is left out rather than ending the run. The base is history
    and no one can fix it."""
    paths = sorted(paths)
    if not paths:
        return {}
    output = subprocess.check_output(["git", "cat-file", "--batch"], input="".join(f"{base}:{path}\n" for path in paths).encode())
    result, pos = {}, 0
    for path in paths:
        end = output.index(b"\n", pos)
        _, kind, size = output[pos:end].split()
        if kind != b"blob":
            raise ValueError(f"{base}:{path}: expected a blob")
        start, size = end + 1, int(size)
        raw = output[start:start + size]
        pos = start + size + 1
        try:
            result[path] = raw.decode()
        except UnicodeDecodeError as error:
            if problems is None:
                raise ValueError(f"{base}:{path}: its bytes are no UTF-8 text ({error.reason})") from None
            problems.append(f"{base}:{path}: its bytes are no UTF-8 text ({error.reason}), so this comparison reads "
                            "none of it, and every other finding stands")
    return result


def source_candidates():
    result = subprocess.run(
        ["git", "grep", "-l", "-z", "-F", "-e", "bun:test", "--",
         "*.ts", "*.tsx", "*.mts", "*.cts", "*.js", "*.jsx", "*.mjs", "*.cjs"],
        check=False, capture_output=True, text=True,
    )
    if result.returncode not in (0, 1):
        raise ValueError(f"could not enumerate Bun test callers: {result.stderr.strip()}")
    return set(result.stdout.rstrip("\0").split("\0")) - {""}


def syntax_inputs(old_files, old, head, *, positions=None):
    before_points, after_points = positions or ({}, {})
    paths = old.keys() | head.keys()
    result, before, after = {}, {}, {}
    for path in paths:
        if not SOURCE.search(path):
            continue
        current = head.get(path)
        prior = old.get(path, current if path in old_files else None)
        for rev, text, ids, points in (
            ("base", prior, before, before_points), ("head", current, after, after_points),
        ):
            requested = points.get(path, ())
            if text is not None and (requested or "bun:test" in text
                                     or "setDefaultTimeout" in text or "jest.setTimeout" in text):
                unique = path if prior == current else f"{rev}:{path}"
                previous = result.get(unique, [path, text, ()])
                result[unique] = [path, text, sorted(set(previous[2]) | set(requested)), prior != current]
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


_BUN_RUNFILE = "$(rlocationpath @bun//:bun)"
_RUNFILE_WORD = re.compile(r"\$\(rlocationpath [^()\s]+\)")
_RUNNER_OPTIONS = {
    "--junit": 0, "--case-cap-checker": 3, "--check": 1, "--tmpdir-left-empty": 0,
    "--output-file": 1, "--checkout": 0, "--git-index": 1, "--git-index-ids": 0,
    "--runfile-kinds": 1, "--store-in-copy": 0, "--overlay": 1,
}


def literal_bazel_words(arguments):
    """Apply Bazel's Bourne tokenizer after expanding only literal `$$` references."""
    words = []
    for argument in arguments:
        # Hide escaped dollars from bazel_args' preservation of location expressions.
        if "\0" in argument:
            raise ValueError("NUL in a Bun command argument")
        literal = argument.replace("$$", "\0")
        if "$" in literal:
            raise ValueError(f"unresolved Bazel expansion in Bun command argument {argument!r}")
        words.extend(word.replace("\0", "$") for word in bazel_args((literal,)))
    return words


def runner_argv(graph, runner):
    """Find the command boundary after consuming the runner's own option operands."""
    raw = graph.values(runner, "args")
    args = []
    for attribute in raw[raw.index(_BUN_RUNFILE):]:
        if _RUNFILE_WORD.fullmatch(attribute):
            args.append((attribute, True))
        else:
            args.extend((word, False) for word in literal_bazel_words((attribute,)))
    if len(args) < 5 or args[2][1] or not args[2][0]:
        raise ValueError("Bun runner has no literal directory and command")
    index = 3
    while index < len(args) and args[index] != ("--", False):
        option, expansion = args[index]
        if expansion or option not in _RUNNER_OPTIONS:
            raise ValueError(f"unproved Bun runner option {option!r}")
        index += 1 + _RUNNER_OPTIONS[option]
    if index >= len(args) - 1:
        raise ValueError("Bun runner has no command after --")
    command = args[index + 1:]
    if any(expansion for _, expansion in command):
        raise ValueError("unresolved Bazel runfile expansion in Bun command")
    return args[2][0], [word for word, _ in command], tuple(args[:index])


def runner_command(graph, runner, files):
    directory, command, _ = runner_argv(graph, runner)
    manifest = str(PurePosixPath(directory) / "package.json")
    return directory, command_words(command, files.get(manifest, "{}"))


def launch_proof(graph, target, command, preloads):
    """Include wrapper words alongside the native command and its resolved preloads."""
    if graph is None:
        return None
    try:
        _, _, wrapper = runner_argv(graph, target)
        environment = runner_env(graph, expanded_bun_runner(graph, target))
    except (ValueError, KeyError, IndexError):
        return None
    return wrapper, environment, command, preloads


def runner_env(graph, runner):
    return {row["key"]: row["value"] for row in graph.rules[runner].attrs.get("env", {}).get("stringDictValue", ())}


def graph_commands(graph, files, problems, *, unresolved=None, side=""):
    for rule in graph.tests():
        if ("--junit" not in graph.values(rule, "args")
                and "bun-case-cap" not in graph.values(rule, "tags")):
            continue
        label = rule
        try:
            runner = expanded_bun_runner(graph, rule)
            label = runner_env(graph, runner).get("LEGION_CASE_CAP_TARGET", rule)
            if label == rule and rule.endswith("_service") and graph.rules[rule].kind == "service_test":
                label = rule.removesuffix("_service")
            directory, words = runner_command(graph, rule, files)
            yield label, directory, words
        except (ValueError, KeyError, IndexError) as error:
            if unresolved is not None:
                unresolved.add(label)
            problems.append(f"UNKNOWN: {side}{label}: {error}")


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


def read_caps(text, targets):
    cases = defaultdict(list)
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


def effective(calls, command_default, target, *, previous):
    timeout = command_default
    for call in calls:
        bound = call.get("map", {}).get(target) if call.get("map") is not None else call["literal"]
        if bound is None and previous:
            bound = call.get("resolved")
        if call["kind"] == "default" and bound is not None:
            timeout = bound
        yield call, timeout if bound is None else bound


def fixture_family(path, call):
    if call["kind"] != "hook" or not call.get("directStatement"):
        return None
    return path, call.get("registrationContext"), tuple(json.loads(call["key"])[:-1])


def fixture_site_bound(call, family, fixture_limit, family_counts):
    if fixture_limit is not None and family_counts[family] == 1:
        expected = json.dumps([[title, 1] for title in family[2][:-1]], separators=(",", ":"))
        if call.get("suitePlacement") == expected and json.loads(call["key"])[-1] == 1:
            return fixture_limit
    return None


def fixture_placements(path, calls):
    families = [fixture_family(path, call) for call in calls]
    counts = Counter(families)
    grants = {}
    for call, family in zip(calls, families, strict=True):
        bound = fixture_site_bound(call, family, _FIXTURE_HOOK_BOUNDS.get(family), counts)
        if bound is not None:
            grants[(path, call["line"], call["column"])] = family, bound
    return grants


def source_evidence(ids, scanned):
    anchors, grants, hooks, phase_anchors = {}, {}, {}, {}
    for path, key in ids.items():
        answer = scanned[key]
        for address, anchor in answer["anchors"].items():
            line, column = map(int, address.split(":"))
            anchors[path, line, column] = anchor
        for address, anchor in answer["phaseAnchors"].items():
            line, column = map(int, address.split(":"))
            phase_anchors[path, line, column] = anchor
        placements = fixture_placements(path, answer["calls"]) if any(
            fixture[0] == path for fixture in _FIXTURE_HOOK_BOUNDS
        ) else {}
        declarations = Counter()
        for call in answer["calls"]:
            if call["kind"] != "hook":
                continue
            callback = tuple(call["hookCallback"]) if call["hookCallback"] is not None else None
            declaration = (path, call["registrationContext"], tuple(json.loads(call["key"])[:-1]),
                           call["directStatement"], callback)
            declarations[declaration] += 1
            address = path, call["line"], call["column"]
            hooks[address] = declaration, declarations[declaration]
            if address in placements and milliseconds(call["literal"]):
                family, bound = placements[address]
                scope = call.get("scopeSite")
                if scope is not None or len(family[2]) == 1:
                    grants[address] = family, bound, call["literal"], (path, *scope) if scope else None
    return anchors, grants, hooks, phase_anchors


def receipt_tree(ref):
    return subprocess.check_output(["git", "rev-parse", "--verify", f"{ref}^{{tree}}"], text=True).strip()


def recorder_digest(ref):
    members = [subprocess.check_output(["git", "show", f"{ref}:{name}"]) for name in _RECORDER_PATHS]
    return hashlib.sha256(b"\0".join(members)).hexdigest()


def action_sources(graph, target):
    return {label[2:].replace(":", "/", 1).lstrip("/") for label in graph.sources(graph.deps([target]))}


def worker_count(words):
    width = 0
    arguments = iter(enumerate(words))
    for index, argument in arguments:
        flag, equals, value = argument.partition("=")
        if flag == "--parallel":
            if width or (equals and not re.fullmatch(r"[1-9][0-9]{0,8}", value)):
                raise ValueError("unsupported Bun parallel width")
            if not equals and index + 1 < len(words) and words[index + 1].isdigit():
                raise ValueError("separated numeric --parallel operand is unsupported")
            width = int(value) if equals else 2
        elif flag in VALUE_FLAGS and not equals:
            next(arguments, None)
    return width


def committed_setters(path, preload, worker, ids, scanned):
    for call in scanned.get(ids.get(path), {}).get("calls", ()):
        if call["kind"] != "default":
            continue
        mode = call.get("preloadMode")
        if mode == "parallel" and not worker:
            continue
        bound = call["resolved"]
        if mode not in {"always", "parallel"} or not milliseconds(bound):
            raise ValueError(f"{path}:{call['line']}: unsupported dynamic Bun default")
        yield (path, call["line"], call["column"]), preload, bound


def leading_imported_default(graph, target, entry, record, rows, ids, scanned):
    """Prove a single default transition before the first registration in the entry."""
    if graph is None or not rows or record["setters"][0]["position"] != 0 or any(row["preload"] for row in rows):
        return None
    leading = scanned.get(ids.get(entry), {}).get("leadingImport")
    if leading is None:
        return None
    module, name = leading["binding"]
    if not module.startswith(("./", "../")):
        return None
    members = action_sources(graph, target)
    if entry not in members:
        return None
    stem = posixpath.normpath(posixpath.join(posixpath.dirname(entry), module))
    suffixes = (".ts", ".tsx", ".js", ".jsx", ".mjs", ".mts", ".cjs", ".cts", ".json")
    matches = members & ({stem} | {stem + suffix for suffix in suffixes} |
                         {f"{stem}/index{suffix}" for suffix in suffixes})
    if len(matches) != 1:
        return None
    helper, = matches
    exports = scanned.get(ids.get(helper), {}).get("phaseExports")
    if not exports or name not in exports["functions"]:
        return None
    function = exports["functions"][name]
    bound = leading["number"]
    const = leading["constant"]
    if const is not None and const[0] == module:
        bound = exports["constants"].get(const[1])
    first = rows[0]
    if (not milliseconds(bound) or first["kind"] != "hook" or first["name"] != function["name"]
            or first["suite"] or source_site(first) != (helper, *function["hook"])
            or first["caller"] != [entry, *leading["caller"]]):
        return None
    origins = {row["site"][0] for row in rows if row["site"] is not None}
    if not origins <= members:
        return None
    return [((helper, *function["setter"]), False, bound)], origins - {entry}


def committed_registrations(paths, ids, scanned, setters, *, later_sources=None):
    calls, required = {}, {}
    for path in (*paths, *sorted(later_sources or ())):
        preload = path in paths[:-1]
        setters_in_phase = [site for site, is_preload, _ in setters if is_preload == preload]
        for call in scanned.get(ids.get(path), {}).get("calls", ()):
            if call["kind"] not in {"row", "hook"}:
                continue
            declaration = path, call["line"], call["column"]
            execution = call["phaseRegistration"]
            table = execution["table"]
            site = (path, *table["site"]) if table is not None else declaration
            calls[site] = call
            if path not in paths:
                continue
            if setters_in_phase:
                count = execution["calls"]
                if count == 0:
                    required[site] = 0
                    continue
                # Bun can evaluate a suite callback after the surrounding module statements.
                deferred = execution["scopes"] and (
                    preload or any(setter[0] == path and declaration < setter for setter in setters_in_phase)
                )
                if count is None or deferred or (call["table"] and table is None):
                    if later_sources is not None and not preload:
                        continue
                    raise ValueError(f"{path}:{call['line']}: cannot establish committed {call['kind']} "
                                     "registrations against the Bun default setters")
                required[site] = table["count"] if table is not None else count
            elif not call["table"] and call["directStatement"] and call["suitePlacement"] == "[]":
                required[site] = 1
    return calls, required


def registration_origin(row, calls, required, setters, *, single_phase=False):
    origin = source_site(row)
    call = calls.get(origin)
    if (call is None or (not single_phase and call["registrationContext"] is not None) or call["kind"] != row["kind"]
            or (row["kind"] == "hook" and json.loads(call["key"])[-2] != row["name"])
            or (row["kind"] == "row" and not (call["computed"] or call["table"])
                and call["id"][-1] != row["name"])):
        site = setters[0][0]
        raise ValueError(f"{row['entry']}: cannot establish registration order against the Bun default setter at "
                         f"{site[0]}:{site[1]}")
    if origin in required:
        committed_scope = [(origin[0], *position) for position in call["phaseRegistration"]["scopes"]]
        if committed_scope != [source_site(scope) for scope in row["suite"]]:
            raise ValueError(f"{origin[0]}:{origin[1]}: recorded registration has a different committed suite")
    declared = call["resolved"]
    if (call["raw"] is not None and not milliseconds(declared)) or declared != row["operand"]:
        raise ValueError(f"{origin[0]}:{origin[1]}: recorded registration operand differs from the committed call")
    return origin


def position_before(row, origin, setter, files_by_phase):
    site, preload, _ = setter
    origin_is_preload = origin[0] in files_by_phase[True]
    if row["preload"] != origin_is_preload:
        raise ValueError(f"{row['entry']}: recorded registration differs from its committed preload phase")
    if origin_is_preload != preload:
        return origin_is_preload
    order = files_by_phase[preload]
    if origin[0] != site[0]:
        return order[origin[0]] < order[site[0]]
    return tuple(origin[1:]) < site[1:]


def action_defaults(receipt, command, preloads, ids, scanned, *, graph=None):
    directory, words = command
    if ("" if directory == "." else directory, list(words)) != (receipt["directory"], receipt["arguments"]):
        raise ValueError("discovered Bun command differs from the committed rule graph")
    initial = command_timeout(words, enforce=False)
    width = worker_count(words)
    multiple = len(receipt["entries"]) > 1
    if multiple and "--no-isolate" in words:
        raise ValueError("shared worker state after --no-isolate is unsupported")
    worker = multiple and width > 1
    preload_events = [event for path in preloads for event in committed_setters(path, True, worker, ids, scanned)]
    if multiple and not width and preload_events:
        raise ValueError("serial Bun resets the preload default between entries")
    rows_by_entry = defaultdict(list)
    for row in receipt["rows"]:
        rows_by_entry[row["entry"]].append(row)
    schedules, phases = {}, {}
    for record in receipt["defaults"]:
        entry = record["entry"]
        if record["worker"] != worker:
            raise ValueError(f"{entry}: observed Bun worker mode differs from the command and selection")
        if entry in preloads:
            raise ValueError(f"{entry}: selected Bun entry also runs as a preload")
        expected = preload_events + list(committed_setters(entry, False, worker, ids, scanned))
        actual = [(tuple(item["site"]), item["preload"], item["timeout"]) for item in record["setters"]]
        rows = rows_by_entry[entry]
        later_sources = None
        if not expected and not multiple and len(actual) == 1:
            proof = leading_imported_default(graph, receipt["target"], entry, record, rows, ids, scanned)
            if proof is not None:
                expected, later_sources = proof
        if actual != expected:
            raise ValueError(f"{entry}: Bun default setters differ from the committed source and preload order")
        schedules[entry] = expected
        setter_files = {
            preload: tuple(site[0] for site, phase, _ in expected if phase == preload)
            for preload in (False, True)
        }
        if expected:
            paths = (*preloads, entry)
            extra = None if later_sources is None else later_sources - set(paths)
            calls, required = committed_registrations(paths, ids, scanned, expected, later_sources=extra)
            files_by_phase = {True: {path: index for index, path in enumerate(preloads)}, False: {entry: 0}}
            origins = [registration_origin(row, calls, required, expected, single_phase=later_sources is not None)
                       for row in rows]
            counts = Counter(origins)
            for site, count in required.items():
                if counts[site] != count:
                    raise ValueError(f"{entry}: missing or repeated committed {calls[site]['kind']} registrations at "
                                     f"{site[0]}:{site[1]}")
        for index, row in enumerate(rows):
            seen = 1 if later_sources is not None else 0
            if not seen:
                for event, item in zip(expected, record["setters"], strict=True):
                    precedes = not position_before(row, origins[index], event, files_by_phase)
                    if precedes != (item["position"] <= index):
                        raise ValueError(f"{entry}: recorded registration has a different phase or order from its "
                                         "committed Bun default setter")
                    seen += precedes
            limit = expected[seen - 1][2] if seen else initial
            if row["default"] != limit:
                raise ValueError(f"{entry}: recorded Bun default {row['default']} ms differs from {limit} ms "
                                 "at the registration")
            preload = row["preload"]
            if setter_files[preload]:
                phases[id(row)] = setter_files[preload], sum(event[1] == preload for event in expected[:seen])
    return initial, preload_events, schedules, phases


def phase_limits(prior, current, head):
    initial, preloads, before_schedules, _ = prior or current
    _, _, head_schedules, head_phases = current
    limits = {}
    for row in head["rows"]:
        preload = row["preload"]
        old = before_schedules.get(row["entry"], preloads)
        new = head_schedules[row["entry"]]
        start = initial if preload or not preloads else preloads[-1][2]
        before = [event for event in old if event[1] == preload]
        after = [event for event in new if event[1] == preload]
        if [event[0][0] for event in before] == [event[0][0] for event in after]:
            phase = head_phases.get(id(row))
            seen = phase[1] if phase is not None else 0
            limits[id(row)] = before[seen - 1][2] if seen else start
        else:
            # A newly added or removed transition has no prior positional
            # match. Only bounds that hold in every plausible phase can apply.
            limits[id(row)] = min([start, *(event[2] for event in before)])
    return limits


def phase_evidence(receipt, phases, hooks):
    evidence = {}
    same_declaration = defaultdict(lambda: defaultdict(list))
    for row in receipt["rows"]:
        identity = id(row)
        phase = phases.get(identity)
        if phase is None:
            continue
        site = source_site(row) if row["kind"] == "hook" else None
        declaration = hooks.get(site)
        if declaration is None:
            evidence[identity] = phase, site
        else:
            key, ordinal = declaration
            same_declaration[row["entry"], phase, key][ordinal].append(identity)
    # A newly inserted hook in another phase must not change the ordinal of
    # a retained declaration. Use the committed declaration order within its phase.
    for (_, phase, key), ordinals in same_declaration.items():
        for occurrence, ordinal in enumerate(sorted(ordinals), start=1):
            for identity in ordinals[ordinal]:
                evidence[identity] = phase, (key, occurrence)
    return evidence


def statement_positions(path, evidence):
    contexts, statements = [], []
    executable_context = 0
    for text, registration, hoisted in evidence["statements"]:
        statements.append((path, executable_context, text))
        if not registration:
            contexts.append(text)
            if not hoisted:
                executable_context += 1
    sites = {}
    for address, (statement, offset) in evidence["sites"].items():
        line, column = map(int, address.split(":"))
        sites[path, line, column] = (*statements[statement], offset)
    return contexts, sites


def source_rule_positions(before_ids, after_ids, scanned):
    identical = set()
    prior, current = {}, {}
    for path in before_ids.keys() & after_ids.keys():
        before, after = before_ids[path], after_ids[path]
        if before == after:
            identical.add(path)
            continue
        left, right = scanned[before]["topLevel"], scanned[after]["topLevel"]
        if left is None or right is None:
            continue
        old_context, old_sites = statement_positions(path, left)
        new_context, new_sites = statement_positions(path, right)
        if old_context == new_context:
            prior.update(old_sites)
            current.update(new_sites)
    return identical, prior, current


def action_source_proofs(graph, receipt, identical, statements):
    members = action_sources(graph, receipt["target"])
    sites = {}
    for row in receipt["rows"]:
        for record in (row, *row["suite"]):
            for address in (record["site"], record["caller"]):
                if address is not None and address[0] in members:
                    site = tuple(address)
                    if site[0] in identical:
                        sites[site] = site
                    elif site in statements:
                        sites[site] = statements[site]
    return sites


def action_callback_proofs(graph, receipt, preloads, anchors):
    """Use only direct callback evidence backed by the action's source inputs."""
    members = action_sources(graph, receipt["target"])
    return {site: anchors[site] for row in receipt["rows"]
            if (site := source_site(row)) in anchors and site[0] in members
            and (site[0] in preloads if row["preload"] else site[0] == row["entry"])}


def runtime_findings(receipts, commands, before_sources, after_sources, scanned, *,
                     graphs=(None, None), same_tree=False):
    base_graph, head_graph = graphs
    before_ids, old_launches = before_sources
    after_ids, new_launches = after_sources
    base, head = receipts
    before_anchors, before_grants, before_hooks, before_phase_anchors = source_evidence(before_ids, scanned)
    head_anchors, head_grants, head_hooks, head_phase_anchors = source_evidence(after_ids, scanned)
    identical, old_statements, new_statements = source_rule_positions(before_ids, after_ids, scanned)
    prior = {}
    for target, receipt in base.items():
        command, preloads = old_launches[target]
        try:
            prior[target] = action_defaults(receipt, command, preloads, before_ids, scanned, graph=base_graph)
        except ValueError as error:
            yield f"UNKNOWN: base {target}: {error}"
    for target, receipt in head.items():
        command, preloads = new_launches[target]
        try:
            current = action_defaults(receipt, command, preloads, after_ids, scanned, graph=head_graph)
            if target in base and target not in prior:
                continue
            previous = prior.get(target)
            limits = phase_limits(previous, current, receipt)
            before_evidence = phase_evidence(base[target], previous[3], before_hooks) if previous is not None else None
            before, after = commands.get(target, ((previous or current)[0], current[0]))
            callback_proofs = {}, {}
            source_proofs = {}, {}
            same_inputs = False
            if previous is not None:
                old_command, old_preloads = old_launches[target]
                before_launch = launch_proof(base_graph, target, old_command, old_preloads)
                after_launch = launch_proof(head_graph, target, command, preloads)
                if before_launch is not None and before_launch == after_launch:
                    same_inputs = same_tree
                    callback_proofs = (
                        action_callback_proofs(base_graph, base[target], old_preloads, before_phase_anchors),
                        action_callback_proofs(head_graph, receipt, preloads, head_phase_anchors),
                    )
                if before_launch is not None and after_launch is not None:
                    source_proofs = (
                        action_source_proofs(base_graph, base[target], identical, old_statements),
                        action_source_proofs(head_graph, receipt, identical, new_statements),
                    )
            yield from compare_target(
                base.get(target), receipt, before, after, before_anchors, head_anchors,
                before_grants, head_grants, before_hooks=before_hooks, head_hooks=head_hooks,
                fallback_limits=limits,
                phase_anchors=callback_proofs,
                source_proofs=source_proofs, same_inputs=same_inputs,
                before_evidence=before_evidence, head_evidence=phase_evidence(receipt, current[3], head_hooks),
            )
        except ValueError as error:
            yield str(error) if str(error).startswith("UNKNOWN:") else f"UNKNOWN: head {target}: {error}"


def receipt_packages():
    path = os.environ.get("LEGION_BUN_RECEIPT_PACKAGES")
    if path is None:
        return None
    packages = json.loads(Path(path).read_bytes())
    if not isinstance(packages, list) or not all(isinstance(package, str) for package in packages):
        raise ValueError("UNKNOWN: invalid Bun registration package scope")
    return set(packages)


def runtime_targets(targets, packages):
    return {target for target in targets if packages is None or target[2:].partition(":")[0] in packages}



def compare_sources(path, prior, current, commands, caps, problems, *, table_bounds=None, runtime=False):
    if not commands:
        commands = [("", DEFAULT_MS, DEFAULT_MS)]
    comparisons = [
        (
            target,
            {site(item): value for item, value in effective(prior, before, target, previous=True)},
            {site(item): value for item, value in effective(current, after, target, previous=False)},
            after,
        )
        for target, before, after in commands
    ]
    records = {site(item): item for item in prior}
    placements = fixture_placements(path, current)
    for call in current:
        where = f"{path}:{call['line']}: Bun {call['kind']} {call['key']}"
        key = site(call)
        old = records.get(key)
        family = fixture_family(path, call)
        fixture_limit = _FIXTURE_HOOK_BOUNDS.get(family)
        grant = placements.get((path, call["line"], call["column"]))
        if old and (runtime or call["kind"] == "hook") and (
            old.get("registrationContext") != call.get("registrationContext")
            or old.get("directStatement") != call.get("directStatement")
            or (fixture_limit is not None and old.get("suitePlacement") != call.get("suitePlacement"))
        ):
            old = None
        bound = call["literal"]
        if grant is not None and not milliseconds(bound):
            operand = call["raw"] if call["raw"] is not None else "no timeout"
            problems.append(f"{where}: fixture timeout must be a positive integer literal, got {operand}")
            continue
        certified_table = (
            table_bounds.get(tuple(json.loads(call["key"])))
            if table_bounds and call["table"] and bound is not None and call.get("registrationContext") is None
            else None
        )
        if call["raw"] is not None and call.get("map") is None and (bound is None or not 0 < bound < 2**32):
            # Introducing change: a pre-existing opaque legacy registration can neither be
            # copied nor edited. New or changed declarations must be reviewable literals.
            if not old or old["raw"] != call["raw"] or old.get("resolved") != call.get("resolved"):
                problems.append(f"{where}: timeout must be a positive integer literal, got {call['raw']}")
            continue
        if mapping := call.get("map"):
            prior_mapping = old.get("map") if old else None
            budgets = {target: before for target, before, _ in commands}
            for target, value in mapping.items():
                allowed = (prior_mapping or {}).get(target, budgets.get(target))
                if not old or allowed is None or value > allowed:
                    problems.append(f"{where}: hook timeout for {target} rose from {allowed} to {value} ms")
        if runtime and call["kind"] != "default":
            continue
        for target, before_map, after_map, after in comparisons:
            value = after_map[key]
            previous = before_map[key] if old else after
            if grant is not None:
                previous = min(previous, grant[1]) if old else grant[1]
            elif certified_table is not None:
                previous = certified_table
            elif fixture_limit is not None:
                previous = min(previous, after, DEFAULT_MS)
            allowed = max(caps.get((target, *call["id"]), [0])) if call["kind"] == "row" else 0
            legacy = old and old.get("resolved", old["literal"]) == value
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


def check(graph, base, previous_graph, problems, preloaded=None, rejected=frozenset()):
    try:
        has_trusted_base = bool(base)
        if not base:
            # Local graphs without a CI comparison still enforce declarations against HEAD.
            if os.environ.get("GITHUB_ACTIONS") == "true":
                raise ValueError("trusted change base is missing")
            base = "HEAD"
        receipt_root = os.environ.get("LEGION_BUN_RECEIPTS")
        head_files = tracked_files("HEAD") if receipt_root is not None else tracked_files()
        old_files = tracked_files(base)
        revisions = (base, "HEAD") if receipt_root is not None else (base,)
        changed = set(subprocess.check_output(
            ["git", "diff", "--name-only", "--no-renames", "-z", *revisions, "--"], text=True,
        ).split("\0"))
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
        def candidate_files(paths):
            if receipt_root is not None:
                return git_files("HEAD", paths, problems)
            return head_texts(paths, preloaded, rejected)

        head = candidate_files(relevant & head_files)
        old = {path: text for path, text in head.items() if path in old_files and path not in changed}
        old.update(git_files(base, (changed | (old_files - head_files)) & relevant & old_files, problems))
        # The base is read to compare, not to judge: a manifest of it this check cannot read is a
        # reason naming it, and every finding of the head still reports. No one can fix history.
        head = shaped_manifests(head, problems, "")
        old = shaped_manifests(old, problems, f"{base}:")
        unresolved_head, unresolved_base = set(), set()
        current_commands = list(graph_commands(graph, head, problems, unresolved=unresolved_head, side="head "))
        current_targets = {target for target, _, _ in current_commands} | unresolved_head
        if not current_targets:
            if any(graph.values(rule, "tags") and "bun-case-cap" in graph.values(rule, "tags") for rule in graph.tests()):
                raise ValueError("no commands for Bun case-cap actions")
            return
        old_commands = {}
        receipts = None
        commands_changed = False
        new_targets = set()
        if previous_graph is not None:
            compared_commands = list(graph_commands(previous_graph, old, problems, unresolved=unresolved_base, side="base "))
            old_commands = {target: (directory, words) for target, directory, words in compared_commands}
            commands_changed = sorted(compared_commands) != sorted(current_commands)
            if receipt_root is None and scope is not None and not scope and not commands_changed and not problems:
                print(f"Bun timeout ratchet: no launch inputs or registration sources changed from {base}")
                return
            new_targets = current_targets - old_commands.keys() - unresolved_base
        positions = None
        if receipt_root is not None:
            if previous_graph is None:
                raise ValueError("UNKNOWN: the prior Bun rule graph is missing")
            packages = receipt_packages()
            recorded_before = runtime_targets(old_commands.keys() | unresolved_base, packages)
            recorded_head = runtime_targets(current_targets, packages)
            bundle = Path(receipt_root)
            workflow_file = bundle / "workflow.json"
            identity = workflow_identity() if workflow_file.exists() or workflow_file.is_symlink() else None
            base_tree, head_tree = receipt_tree(base), receipt_tree("HEAD")
            receipts = read_bundle(
                bundle, os.environ.get("LEGION_BUN_RECEIPT_SIDE"), base_tree,
                head_tree, recorded_before, recorded_head,
                recorder_digest=recorder_digest(base if _RECEIPT_DRIVER in old_files else "HEAD"),
                allow_empty=packages is not None, workflow=identity,
            )
            unavailable = unresolved_base | unresolved_head
            receipts = tuple({target: receipt for target, receipt in side.items() if target not in unavailable}
                             for side in receipts)
            positions = source_positions(*receipts)
        old_exports, head_exports = workspace_exports(old), workspace_exports(head)
        preload_sources = set()
        file_commands = []
        for target, directory, words in current_commands:
            try:
                after = command_timeout(words)
            except ValueError as error:
                problems.append(f"{target}: {error}")
                continue
            if target in unresolved_base:
                continue
            before_dir, before_words = old_commands.get(target, (directory, () if target in new_targets else words))
            try:
                before = command_timeout(before_words, enforce=False)
            except ValueError as error:
                problems.append(f"UNKNOWN: base {target}: {error}")
                continue
            if target not in new_targets and after > before:
                problems.append(f"{target}: --timeout rose from {before} to {after} ms")
            members = action_sources(graph, target)
            old_preloads = preload_paths(before_dir, before_words, old, old_exports)
            new_preloads = preload_paths(directory, words, head, head_exports)
            preload_sources.update(old_preloads + new_preloads)
            file_commands.append((target, directory, words, before_dir, before_words, before, after, members, old_preloads, new_preloads))
        if receipts is not None:
            old_launches = {
                target: (old_commands[target], preload_paths(*old_commands[target], old, old_exports))
                for target in receipts[0]
            }
            new_launches = {
                target: ((directory, words), preload_paths(directory, words, head, head_exports))
                for target, directory, words in current_commands if target in receipts[1]
            }
            preload_sources.update(path for _, paths in old_launches.values() for path in paths)
        if scope is not None and (commands_changed or changed & preload_sources):
            scope = None  # Other sources can inherit the changed command default.
            preload_sources.update(source_candidates())
        additional = preload_sources - relevant
        if positions is not None:
            extra = positions[0].keys() | positions[1].keys() | {key[0] for key in _FIXTURE_HOOK_BOUNDS}
            additional.update(extra - relevant)
        head.update(shaped_manifests(candidate_files(additional & head_files), problems, ""))
        old.update({path: head[path] for path in additional & head.keys() & old_files - changed})
        old.update(shaped_manifests(
            git_files(base, (changed | (old_files - head_files)) & additional & old_files, problems),
            problems, f"{base}:"))
        for read in (manifest_commands, config_values):
            current, previous = dict(read(head)), dict(read(old))
            for key in current.keys() | previous.keys():
                after, before = current.get(key, DEFAULT_MS), previous.get(key, DEFAULT_MS)
                if after > MAX_MS or (key in previous and after > before):
                    description = "configured Bun timeout" if read is config_values else "Bun default"
                    problems.append(f"{key}: {description} rose from {before} to {after} ms or exceeds {MAX_MS} ms")
        inputs, before_ids, after_ids = syntax_inputs(old_files, old, head, positions=positions)
        if not inputs and scope is None:
            raise ValueError("no Bun registration source files found")
        scanned = parse_sources(inputs, timeout_compiler()) if inputs else {}
        if receipts is not None:
            command_limits = {target: (before, after) for target, _, _, _, _, before, after, *_ in file_commands}
            problems.extend(runtime_findings(receipts, command_limits, (before_ids, old_launches),
                                             (after_ids, new_launches), scanned, graphs=(previous_graph, graph),
                                             same_tree=base_tree == head_tree))
        caps = read_caps(head.get(str(EXCEPTIONS), ""), current_targets)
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
        checked = after_ids if scope is None else {
            path: key for path, key in after_ids.items() if path in scope
        }
        for path, key in checked.items():
            current = scanned[key]
            prior = scanned.get(before_ids.get(path), {"calls": [], "problems": []})
            maps = {target for call in current["calls"] + prior["calls"] for target in (call.get("map") or {})}
            comparisons = set()
            direct = set()
            for target, directory, words, old_dir, old_words, before, after, members in effective:
                if path not in members and target not in maps:
                    continue
                comparison = (target, before, after)
                if target in maps or (applies(path, directory, words) and applies(path, old_dir, old_words)):
                    direct.add(comparison)
                elif not re.search(r"[._](?:test|spec)\.[cm]?[jt]sx?$", path):
                    comparisons.add(comparison)
            if direct:
                comparisons = direct
            elif comparisons:
                comparisons = {max(comparisons, key=lambda command: command[1])}
            problems.extend(set(current["problems"]) - set(prior["problems"]))
            unrecorded = {command for command in comparisons if receipts is not None and command[0] not in receipts[1]}
            compare_sources(
                path, prior["calls"], current["calls"],
                sorted(unrecorded or comparisons), caps, problems, table_bounds=old_tables.get(path),
                runtime=receipts is not None and not unrecorded,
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
        if receipts is not None:
            print(f"Bun registrations: compared {len(receipts[0])} base and {len(receipts[1])} head receipts")
            if packages is not None:
                print(f"Bun registrations: runtime capture scoped to {len(packages)} touched packages")
        if problems:
            problems[:] = sorted(set(problems))
            return
        population = "registration sources" if scope is None else "changed registration sources"
        print(f"Bun timeout ratchet: compared {len(current_commands)} commands and {len(checked)} {population} with {base}")
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        problems.append(str(error))

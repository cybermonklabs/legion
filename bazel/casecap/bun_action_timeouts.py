"""Check recorded Bun action budgets against the trusted comparison base."""

import argparse
import html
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

from bazel_patterns import RuleGraph, bazel_args, manifest_of, path_of
from casecap.bun_timeouts import (
    DEFAULT_MS, MAX_MS, SOURCE, GitRevisions, command_words, expanded_bun_runner, git_files, recorder_digest,
    runner_env, shaped_manifests, timeout_compiler, workspace_exports,
)
from casecap.capture_bun_registrations import GLOBAL_LAUNCH_INPUTS, UNKNOWN_FAILS_PACKAGES
from casecap.graph import EXCEPTIONS, read_rows
from casecap.registrations import (
    Unknown, compare_target, milliseconds, read_bundle, source_positions, source_site, workflow_identity,
)

CHECKER = Path(__file__).resolve().parent
FLAGS = frozenset(("--retry", "--rerun-each", "--reporter", "--reporter-outfile", "--dots", "--test-worker", "--config", "-c", "--cwd", "--"))
VALUE_FLAGS = frozenset((
    "--timeout", "--preload", "-r", "--require", "-t", "--test-name-pattern", "--path-ignore-patterns",
    "--timings", "--parallel-delay", "--max-concurrency", "--shard", "--seed", "--env-file", "--loader",
    "--define", "--conditions", "--coverage-dir", "--coverage-reporter", "--concurrent-test-glob",
    "--tsconfig-override",
))
_RECEIPT_DRIVER = "bazel/casecap/capture_bun_registrations.py"
_PACKAGE_PATH = re.compile(r"[a-z0-9][a-z0-9._-]*(?:/[a-z0-9][a-z0-9._-]*)*")
_FIXTURE_HOOK_BOUNDS = {
    ("packages/activity/server/surfaces/overview/deploys.test.ts", None, ("beforeAll",)): 20_000,
}


def command_timeout(words, *, enforce=True, runtime=False):
    timeout = DEFAULT_MS
    args = iter(words)
    for arg in args:
        flag, equals, value = arg.partition("=")
        if flag in FLAGS and enforce:
            raise ValueError(f"{flag} is not allowed in a capped Bun run")
        if flag in VALUE_FLAGS and not equals:
            value = next(args, "")
            if value.partition("=")[0] == "--timeout":
                raise ValueError(f"{flag} expects its value before --timeout")
        if flag == "--timeout":
            if not re.fullmatch(r"[1-9][0-9]{0,9}", value) or int(value) >= 2**32:
                raise ValueError(f"--timeout must be a positive integer literal, got {value!r}")
            if enforce and not runtime and int(value) > MAX_MS:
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


def ast_answers(compiler, batch, ownership=False):
    """Run the syntax-tree script over one batch of [file, text] or [file, text, positions] inputs."""
    return json.loads(subprocess.check_output(
        ["node", str(CHECKER / "bun-action-timeout-ast.cjs"), str(compiler),
         *(["--ownership-inputs"] if ownership else [])],
        input=json.dumps(batch), text=True,
    ))


def parse_sources(sources, compiler):
    return ast_answers(compiler, sources) if sources else {}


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
                result[unique] = [path, text, sorted(set(previous[2]) | set(requested))]
                ids[path] = unique
    return result, before, after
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


_BUN_TEST = re.compile(r"(?<![\w-])bun[ \t]+test(?![\w-])")
# Bun's own options that take the next word as their value, before or after `run`.
_BUN_VALUE_OPTIONS = frozenset((
    "--cwd", "--env-file", "--preload", "-r", "--require", "--import", "--config", "-c", "--tsconfig-override",
    "--define", "-d", "--drop", "--loader", "-l", "--main-fields", "--conditions", "--filter", "-F", "--shell",
    "--port", "--elide-lines", "--extension-order", "--jsx-factory", "--jsx-fragment", "--jsx-import-source",
    "--jsx-runtime", "--console-depth", "--user-agent", "--fetch-preconnect", "--unhandled-rejections",
))
# Bun's built-in commands other than `test` and `run`. Any other first word names a package script or a file.
_BUN_COMMANDS = frozenset((
    "a", "add", "audit", "build", "c", "create", "exec", "i", "info", "init", "install", "link", "outdated", "patch",
    "patch-commit", "pm", "publish", "remove", "repl", "rm", "unlink", "update", "upgrade", "why", "x",
))
_REDIRECTION = re.compile(r"[0-9]*(?:<|<<|>|>>|>&|<&|&>|&>>|>\|)")
_SEPARATORS = frozenset(";&|()`")
# After these characters, outside quotes, a `#` starts a comment.
_WORD_BREAKS = frozenset(" \t;&|()<>`")


def _uncommented(line):
    """`line` without its comment. The shell starts a comment at a `#` that begins a word outside quotes; shlex
    would also start one at a `#` inside a word, as in `a#b`."""
    quote, escaped, starts_word = None, False, True
    for index, char in enumerate(line):
        if escaped:
            escaped, starts_word = False, False
        elif char == "\\" and quote != "'":
            escaped = True
        elif quote:
            quote = None if char == quote else quote
        elif char in "'\"":
            quote, starts_word = char, False
        elif char == "#" and starts_word:
            return line[:index]
        else:
            starts_word = char in _WORD_BREAKS
    return line


def script_commands(script):
    """The simple commands of a package script, as lists of words, split at the shell's list and pipe operators
    and at backquotes. A line that ends in a backslash continues on the next one. A line the shell tokenizer cannot
    read yields None."""
    for line in script.replace("\\\n", "").splitlines():
        lexer = shlex.shlex(_uncommented(line), posix=True, punctuation_chars=";&|()<>`")
        lexer.whitespace_split = True
        lexer.commenters = ""
        words, redirected = [], False
        try:
            for token in lexer:
                if redirected:
                    redirected = False
                elif _REDIRECTION.fullmatch(token):
                    redirected = True
                elif token and set(token) <= _SEPARATORS:
                    yield words
                    words = []
                else:
                    words.append(token)
        except ValueError:
            yield None
            continue
        yield words


def _after_options(words, index):
    """The index of the first word at or after `index` that is not a Bun option or an option's value."""
    while index < len(words) and words[index].startswith("-") and words[index] != "--":
        option = words[index]
        index += 2 if option in _BUN_VALUE_OPTIONS and "=" not in option else 1
    return index


def _command_runs_bun_test(words, scripts, seen):
    """Whether a simple command runs `bun test`. Each `bun` word may start the command that runs, because the words
    before it can be assignments or a command that runs the rest: `cross-env CI=1`, `timeout 600`, `nice -n 5`,
    `env -u CI`, `xvfb-run`, `if`. Each word that holds a blank is read as a script, as `sh -c`, `env -S` and
    `bun exec` run it."""
    for index, word in enumerate(words):
        if any(char.isspace() for char in word) and _text_runs_bun_test(word, scripts, seen):
            return True
        if posixpath.basename(word) == "bun" and _bun_runs_test(words[index + 1:], scripts, seen):
            return True
    return False


def _bun_runs_test(arguments, scripts, seen):
    """Whether `bun` with these arguments runs `bun test`."""
    index = _after_options(arguments, 0)
    if index >= len(arguments) or arguments[index] in _BUN_COMMANDS:
        return False
    if arguments[index] == "test":
        return True
    if arguments[index] == "run":
        index = _after_options(arguments, index + 1)
        if index >= len(arguments) or arguments[index] == "test" and "test" not in scripts:
            return False
    name = arguments[index]
    # `bun run unit` and `bun unit` run the script `unit`, with its `preunit` and `postunit` scripts.
    return any(_script_runs_bun_test(script, scripts, seen) for script in (f"pre{name}", name, f"post{name}"))


def _text_runs_bun_test(text, scripts, seen):
    for words in script_commands(text):
        # When the tokenizer cannot read a line, the text counts if it names `bun test` anywhere: it fails safe.
        if words is None:
            if _BUN_TEST.search(text):
                return True
        elif _command_runs_bun_test(words, scripts, seen):
            return True
    return False


def _script_runs_bun_test(name, scripts, seen):
    script = scripts.get(name)
    if name in seen or not isinstance(script, str):
        return False
    return _text_runs_bun_test(script, scripts, seen | {name})


def runs_bun_test(command, manifest):
    """Whether a Bun runner's command runs `bun test`: as itself, or in the package script it names with
    `bun run <script>` or `bun <script>`, following the scripts that script runs. Bun's options before and after
    `run` are passed over. A script runs each simple command of its lines, so `biome check . && bun test` counts
    and `biome check . # bun test` does not. The check reads more than runs rather than less: a `bun` word after any
    other words counts, and so does a quoted word that runs `bun test`, also in `echo "bun test"`."""
    scripts = (manifest_of("a manifest", manifest)[0] or {}).get("scripts", {})
    return _command_runs_bun_test(command, scripts if isinstance(scripts, dict) else {}, frozenset())


def graph_commands(graph, files, problems, *, unresolved=None, side="", places=None, bare_runs=True):
    """Yield the label, Bun directory and `bun test` words of each JUnit Bun test. A test whose Bun runner runs
    `bun test` without JUnit records no receipts, so with `bare_runs` it is an UNKNOWN. With `places`, record each
    Bun directory."""
    for rule in graph.tests():
        args = graph.values(rule, "args")
        if "--junit" not in args and "bun-case-cap" not in graph.values(rule, "tags"):
            if not bare_runs or _BUN_RUNFILE not in args:
                continue
            try:
                directory, command, _ = runner_argv(graph, rule)
            except (ValueError, KeyError, IndexError):
                continue
            if runs_bun_test(command, files.get(str(PurePosixPath(directory) / "package.json"), "{}")):
                if places is not None:
                    places[rule].add(directory)
                problems.append(Unknown(f"UNKNOWN: {side}{rule}: runs bun test without JUnit, so this check "
                                        "records and compares none of its timeouts", rule))
            continue
        label = rule
        try:
            runner = expanded_bun_runner(graph, rule)
            label = runner_env(graph, runner).get("LEGION_CASE_CAP_TARGET", rule)
            if label == rule and rule.endswith("_service") and graph.rules[rule].kind == "service_test":
                label = rule.removesuffix("_service")
            directory, words = runner_command(graph, rule, files)
            if places is not None:
                places[label].add(directory)
            yield label, directory, words
        except (ValueError, KeyError, IndexError) as error:
            if unresolved is not None:
                unresolved.add(label)
            problems.append(Unknown(f"UNKNOWN: {side}{label}: {error}", label))


def read_caps(text, targets):
    cases = defaultdict(list)
    for (target, runner, case), row in read_rows(text.encode(), EXCEPTIONS, labels=targets).items():
        if runner == "bun":
            cases[(target, *json.loads(case))].append(row.cap * 1000)
    return cases


def fixture_family(path, call):
    if call["kind"] != "hook" or not call.get("directStatement"):
        return None
    return path, call.get("registrationContext"), tuple(json.loads(call["key"])[:-1])


def fixture_site_bound(call, family, fixture_limit):
    if fixture_limit is not None:
        expected = json.dumps([[title, 1] for title in family[2][:-1]], separators=(",", ":"))
        if call.get("suitePlacement") == expected and json.loads(call["key"])[-1] == 1:
            return fixture_limit
    return None


def fixture_placements(path, calls):
    grants = {}
    for call in calls:
        family = fixture_family(path, call)
        bound = fixture_site_bound(call, family, _FIXTURE_HOOK_BOUNDS.get(family))
        if bound is not None:
            grants[(path, call["line"], call["column"])] = family, bound
    return grants


def fixture_hook_grants(ids, scanned, *, legacy_families=()):
    grants = {}
    for path in {key[0] for key in _FIXTURE_HOOK_BOUNDS} & ids.keys():
        calls = scanned[ids[path]]["calls"]
        placements = fixture_placements(path, calls)
        for call in calls:
            address = path, call["line"], call["column"]
            if address not in placements:
                continue
            family, bound = placements[address]
            operand = call["literal"]
            if not milliseconds(operand):
                if family not in legacy_families:
                    continue
                operand = None
            scope = call.get("scopeSite")
            if scope is not None or len(family[2]) == 1:
                grants[address] = family, bound, operand, (path, *scope) if scope else None
    return grants


def action_sources(graph, target):
    return {label[2:].replace(":", "/", 1).lstrip("/") for label in graph.sources(graph.deps([target]))}


def action_input_delta(target, graphs, changed_paths):
    """Compare each saved rule closure and report its changed committed files."""
    base, head = graphs
    if base is None or head is None:
        return base is not head, set()
    before, after = (graph.deps([target]) for graph in graphs)
    members = {path_of(label) for label in base.sources(before) | head.sources(after)}
    changed = members & changed_paths
    if before != after:
        return True, changed
    build_packages = {path.rpartition("/")[0] for path in changed_paths
                      if path.rsplit("/", 1)[-1] in {"BUILD", "BUILD.bazel"}}
    if build_packages and any(label.startswith("//") and label[2:].partition(":")[0] in build_packages
                              and (label in base.rules or label in head.rules) for label in before):
        return True, changed
    for label in before:
        old, new = base.rules.get(label), head.rules.get(label)
        if (base.dependencies.get(label) != head.dependencies.get(label)
                or (old is None) != (new is None)
                or (old is not None and (old.kind, old.attrs) != (new.kind, new.attrs))):
            return True, changed
    return False, changed


def literal_registration_sites(ids, scanned):
    """Return the proved literal sites and their imported forwarding calls.

    The fifth member of each site is the callback's body token. It is not part of the site's
    identity. It names what the callback can run: its text with the fixed local functions it
    reaches and the modules it imports, or the whole entry when a name it reads is not fixed.
    """
    sites = {}
    dispatches = {}
    for path, source in ids.items():
        context = scanned[source].get("literalContext")
        for call in scanned[source]["calls"]:
            if call.get("literalCallback") is None or call.get("dispatch", False):
                continue
            _, *titles, _ = call["id"]
            name, _, lexical_path = call["literalCallback"]
            scopes = tuple((path, *scope) for scope in call["phaseRegistration"]["scopes"])
            site = path, call["line"], call["column"]
            body = call.get("bodyInputs")
            token = (("body", body["text"], tuple(body["modules"])) if body is not None
                     else ("entry", context) if context is not None else ("unknown", object()))
            sites[site] = call["kind"], tuple(titles), name, scopes, token, tuple(lexical_path)
            if call.get("importedDispatch"):
                dispatches[site] = call["importedDispatch"]
    return sites, dispatches


_MODULE_EXTENSIONS = (".tsx", ".jsx", ".ts", ".mjs", ".js", ".cjs", ".json", ".mts", ".cts")


class OwnershipSources:
    """Cache the static input facts for the committed files a comparison reaches."""

    def __init__(self, tracked, files, load, compiler):
        self.tracked = tracked
        self.exports = workspace_exports(files)
        self.load = load
        self.compiler = compiler
        self.cache = {}

    def facts(self, paths):
        missing = paths - self.cache.keys()
        if missing:
            files = self.load(missing)
            batch = {path: [path, text] for path, text in files.items()}
            self.cache.update(dict.fromkeys(missing))
            if batch:
                self.cache.update(ast_answers(self.compiler, batch, ownership=True))
        return {path: self.cache[path] for path in paths}

    def module_paths(self, importer, specifier, declared):
        if specifier.startswith("."):
            path = posixpath.normpath(posixpath.join(posixpath.dirname(importer), specifier))
        elif specifier in self.exports:
            path = self.exports[specifier]
        else:
            return set() if specifier.startswith(("bun:", "node:")) else None
        candidates = {path}
        stem, extension = posixpath.splitext(path)
        if extension in (".js", ".jsx", ".mjs", ".cjs"):
            candidates.update(stem + suffix for suffix in (".ts", ".tsx", ".mts", ".cts"))
        if not extension:
            candidates.update(path + suffix for suffix in _MODULE_EXTENSIONS)
            candidates.update(posixpath.join(path, "index" + suffix) for suffix in _MODULE_EXTENSIONS)
        return (candidates & declared) or None

    def proves_calls(self, importer, calls, declared, seen=frozenset()):
        """A local import keeps its callback only if the reached export has a fixed body."""
        for specifier, name in calls:
            paths = self.module_paths(importer, specifier, declared)
            if paths == set() and specifier.startswith(("bun:", "node:")):
                continue
            if paths is None or not paths <= self.tracked:
                return False
            for path, facts in self.facts(paths).items():
                key = path, name
                called = facts.get("functions", {}).get(name) if facts else None
                if called is None or key in seen or not self.proves_calls(path, called, declared, seen | {key}):
                    return False
        return True

    def closure(self, roots, declared, directory):
        pending = set(roots)
        if not pending <= declared:
            return None
        seen, inputs = set(), set()
        while pending:
            if not pending <= self.tracked:
                return None
            seen.update(pending)
            inputs.update(pending)
            facts = self.facts({path for path in pending if SOURCE.search(path)})
            pending = set()
            for path, summary in facts.items():
                if summary is None or summary["open"]:
                    return None
                for specifier in summary["modules"]:
                    resolved = self.module_paths(path, specifier, declared)
                    if resolved is None:
                        return None
                    pending.update(resolved - seen)
                for literal in summary["reads"]:
                    if literal.startswith("/") or ":" in literal:
                        return None
                    read = posixpath.normpath(posixpath.join(directory, literal))
                    if read not in declared or read not in self.tracked:
                        return None
                    inputs.add(read)
        return inputs


def ownership_impact(launches, declared, sources, changed_inputs, launch_changed):
    """Bind unresolved rows to changed paths in their recorded registration inputs."""
    if launch_changed:
        changed_inputs = changed_inputs | {""}
    cache = {}

    def affected(row, side):
        if not changed_inputs or sources is None or launch_changed:
            return changed_inputs
        command, preloads = launches[side]
        related = {row["entry"], *preloads}
        for site in (row, *row["suite"]):
            if site["site"] is not None:
                related.add(site["site"][0])
            if site["caller"] is not None:
                related.add(site["caller"][0])
        key = side, frozenset(related)
        if key not in cache:
            evidence = sources[side]
            inputs = evidence.closure(related, declared[side], command[0])
            cache[key] = changed_inputs if inputs is None else changed_inputs & inputs
        return cache[key]

    return affected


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


def committed_setters(path, preload, worker, ids, scanned, *, suite_scopes=None):
    calls = [call for call in scanned.get(ids.get(path), {}).get("calls", ()) if call["kind"] == "default"]
    for call in sorted(calls, key=lambda item: item["phaseRegistration"]["scopes"]):
        mode = call.get("preloadMode")
        if mode == "parallel" and not worker:
            continue
        bound = call["resolved"]
        site = path, call["line"], call["column"]
        if mode == "suite" and suite_scopes is not None:
            suite_scopes[site] = call["phaseRegistration"]["scopes"]
        elif mode not in {"always", "parallel"}:
            raise ValueError(f"{path}:{call['line']}: unsupported dynamic Bun default")
        if not milliseconds(bound):
            raise ValueError(f"{path}:{call['line']}: unsupported dynamic Bun default")
        yield site, preload, bound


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


def committed_registrations(paths, ids, scanned, setters, *, later_sources=None, suite_order=False):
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
                deferred = (len(execution["scopes"]) > 1 if suite_order and not preload else
                            execution["scopes"] and (
                                preload or any(setter[0] == path and declaration < setter for setter in setters_in_phase)
                            ))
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


def position_before(row, origin, setter, files_by_phase, suite_scopes):
    site, preload, _ = setter
    origin_is_preload = origin[0] in files_by_phase[True]
    if row["preload"] != origin_is_preload:
        raise ValueError(f"{row['entry']}: recorded registration differs from its committed preload phase")
    if origin_is_preload != preload:
        return origin_is_preload
    order = files_by_phase[preload]
    if origin[0] != site[0]:
        return order[origin[0]] < order[site[0]]
    if not preload and suite_scopes:
        return (suite_scopes.get(origin, []), origin[1:]) < (suite_scopes.get(site, []), site[1:])
    return tuple(origin[1:]) < site[1:]


def action_defaults(receipt, command, preloads, ids, scanned, *, graph=None):
    directory, words = command
    if ("" if directory == "." else directory, list(words)) != (receipt["directory"], receipt["arguments"]):
        raise ValueError("discovered Bun command differs from the committed rule graph")
    initial = min(command_timeout(words, enforce=False), MAX_MS)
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
    for record in receipt["defaults"]:
        entry = record["entry"]
        if record["worker"] != worker:
            raise ValueError(f"{entry}: observed Bun worker mode differs from the command and selection")
        if entry in preloads:
            raise ValueError(f"{entry}: selected Bun entry also runs as a preload")
        suite_scopes = {}
        expected = preload_events + list(committed_setters(entry, False, worker, ids, scanned,
                                                           suite_scopes=suite_scopes))
        actual = [(tuple(item["site"]), item["preload"], item["timeout"]) for item in record["setters"]]
        rows = rows_by_entry[entry]
        later_sources = None
        if not expected and not multiple and len(actual) == 1:
            proof = leading_imported_default(graph, receipt["target"], entry, record, rows, ids, scanned)
            if proof is not None:
                expected, later_sources = proof
        if actual != expected:
            raise ValueError(f"{entry}: Bun default setters differ from the committed source and preload order")
        if expected:
            paths = (*preloads, entry)
            extra = None if later_sources is None else later_sources - set(paths)
            calls, required = committed_registrations(paths, ids, scanned, expected, later_sources=extra,
                                                       suite_order=bool(suite_scopes))
            if suite_scopes:
                suite_scopes.update((site, call["phaseRegistration"]["scopes"]) for site, call in calls.items())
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
                    precedes = not position_before(row, origins[index], event, files_by_phase, suite_scopes)
                    if precedes != (item["position"] <= index):
                        raise ValueError(f"{entry}: recorded registration has a different phase or order from its "
                                         "committed Bun default setter")
                    seen += precedes
            limit = expected[seen - 1][2] if seen else initial
            if row["default"] != limit:
                raise ValueError(f"{entry}: recorded Bun default {row['default']} ms differs from {limit} ms "
                                 "at the registration")
    return preload_events[-1][2] if preload_events else initial


def runtime_findings(receipts, before_sources, after_sources, scanned, *, graphs=(None, None), caps=(None, None),
                     changed_paths=(), ownership_sources=None):
    base_graph, head_graph = graphs
    before_ids, old_launches = before_sources
    after_ids, new_launches = after_sources
    unchanged_sources = {path for path, source in before_ids.items() if after_ids.get(path) == source}
    changed_paths = set(changed_paths) | ((before_ids.keys() | after_ids.keys()) - unchanged_sources)
    global_changes = (bool(changed_paths & (GLOBAL_LAUNCH_INPUTS | {".bun-version", "bun.lock", "package.json"}))
                      or any(path.endswith(".bzl") for path in changed_paths))
    literal_sites = tuple(literal_registration_sites(ids, scanned) for ids in (before_ids, after_ids))
    base, head = receipts
    hook_grants = fixture_hook_grants(after_ids, scanned)
    prior_hook_grants = fixture_hook_grants(
        before_ids, scanned, legacy_families={grant[0] for grant in hook_grants.values()},
    )
    prior_caps, head_caps = caps
    thresholds = {}
    for target, receipt in base.items():
        command, preloads = old_launches[target]
        try:
            thresholds[target] = action_defaults(receipt, command, preloads, before_ids, scanned, graph=base_graph)
        except ValueError as error:
            yield Unknown(f"UNKNOWN: base {target}: {error}", target)
    for target, receipt in head.items():
        command, preloads = new_launches[target]
        try:
            limit = action_defaults(receipt, command, preloads, after_ids, scanned, graph=head_graph)
        except ValueError as error:
            # The comparison below takes the base default, so it can still prove a rise in this target.
            # Only its definite findings are added to this UNKNOWN.
            limit = None
            yield head_unknown(target, error)
        if target in base and target not in thresholds:
            continue
        threshold = thresholds.get(target, DEFAULT_MS)
        if limit is not None and limit > threshold:
            yield f"{target}: inherited Bun default rose from {threshold} to {limit} ms"
        try:
            prior = base.get(target)
            old_launch = old_launches.get(target)
            selected_paths = source_positions({target: prior} if prior else {}, {target: receipt})
            sources = selected_paths[0].keys() | selected_paths[1].keys() | set(preloads)
            graph_changed, changed_inputs = action_input_delta(target, graphs, changed_paths)
            changed_inputs.update(sources & changed_paths)
            launch_changed = global_changes or old_launch != new_launches[target] or graph_changed
            proof = None
            affected = None
            if launch_changed or changed_inputs:
                declared = tuple(action_sources(graph, target) if graph is not None else set()
                                 for graph in graphs)
                proof = []
                for (sites, dispatches), positions, graph, paths, evidence in zip(
                        literal_sites, selected_paths, graphs, declared,
                        ownership_sources or (None, None), strict=True):
                    proved = {}
                    for path, points in positions.items():
                        if graph is not None and path not in paths:
                            continue
                        for point in points:
                            site = path, *point
                            calls = dispatches.get(site)
                            if site in sites and (not calls or evidence is not None
                                                  and evidence.proves_calls(path, calls, paths)):
                                proved[site] = sites[site]
                    proof.append(proved)
                affected = ownership_impact((old_launch, new_launches[target]), declared,
                                            ownership_sources, changed_inputs, launch_changed)
            findings = compare_target(
                prior, receipt, threshold, hook_grants=hook_grants, case_caps=head_caps,
                prior_hook_grants=prior_hook_grants, prior_case_caps=prior_caps,
                unchanged_sources=unchanged_sources, literal_sites=proof, affected=affected)
        except ValueError as error:
            if limit is not None:
                yield head_unknown(target, error)
            continue
        yield from (finding for finding in findings if limit is not None or not isinstance(finding, Unknown))


def head_unknown(target, error):
    """An UNKNOWN about `target` from comparing its head. The prefix test decides only the message text."""
    message = str(error)
    return Unknown(message if message.startswith("UNKNOWN:") else f"UNKNOWN: head {target}: {message}", target)


def receipt_packages():
    path = os.environ.get("LEGION_BUN_RECEIPT_PACKAGES")
    if path is None:
        return None
    packages = json.loads(Path(path).read_bytes())
    if not isinstance(packages, list) or not all(isinstance(package, str) for package in packages):
        raise ValueError("UNKNOWN: invalid Bun registration package scope")
    return set(packages)


def target_package(target):
    return target[2:].partition(":")[0]


def runtime_targets(targets, packages):
    return {target for target in targets if packages is None or target_package(target) in packages}


def unknown_fails_packages(revisions, tracked, read=git_files):
    """The packages where an UNKNOWN fails: those listed at either revision. `read` gives the text of paths at a
    revision, as git_files does.

    A change can add its own package to the list. It cannot remove one, because the list at the
    base still applies to that change. A listed path covers the Bazel packages below it."""
    packages = set()
    for revision, paths in zip(revisions, tracked, strict=True):
        if UNKNOWN_FAILS_PACKAGES not in paths:
            continue
        text = read(revision, {UNKNOWN_FAILS_PACKAGES})[UNKNOWN_FAILS_PACKAGES]
        for number, line in enumerate(text.splitlines(), 1):
            package = line.strip()
            if not package or package.startswith("#"):
                continue
            if not _PACKAGE_PATH.fullmatch(package):
                raise ValueError(f"{revision}:{UNKNOWN_FAILS_PACKAGES}:{number}: "
                                 f"expected a package path, got {package!r}")
            packages.add(package)
    return packages


def enforced_package(package, enforced):
    return any(package == listed or package.startswith(f"{listed}/") for listed in enforced)


def launch_inputs(graph, files, problems, side, places=None):
    """The `bun test` words of each JUnit Bun test of one graph, and the targets whose words it cannot read. A
    `bun test` run without JUnit is reported for the head graph only: the base's copy says nothing new, and a change
    that removes such a rule must not fail for it."""
    unknown = set()
    commands = {
        target: (directory, words)
        for target, directory, words in graph_commands(graph, files, problems, unresolved=unknown, side=f"{side} ",
                                                       places=places, bare_runs=side == "head")
    }
    if not commands and not unknown:
        raise ValueError(f"no Bun commands in the {side} graph")
    return commands, unknown


def route_findings(findings, enforced, problems, notices, places=None):
    """Send each finding to `problems`, or to `notices` when it is an UNKNOWN whose targets all lie
    outside the `enforced` packages. A target lies in each package that holds its label, its Bun
    directory or one of its entry files; `places` maps a target to that directory and those files.
    A timeout that rose, an UNKNOWN that names no target and an UNKNOWN of the run itself always fail."""
    places = places or {}
    for finding in findings:
        if (notices is not None and enforced is not None and isinstance(finding, Unknown) and finding.targets
                and not any(enforced_package(path, enforced) for target in finding.targets
                            for path in (target_package(target), *places.get(target, ())))):
            notices.append(finding)
        else:
            problems.append(finding)


def check(graph, base, previous_graph, problems, notices=None):
    """Append failing findings to `problems`. With a `notices` list, an UNKNOWN about targets
    outside the listed packages goes there instead and does not fail the check."""
    findings, enforced, places = [], None, defaultdict(set)
    git = GitRevisions()
    try:
        if not base or previous_graph is None:
            raise ValueError("the trusted base or its Bun rule graph is missing")
        receipt_root = os.environ.get("LEGION_BUN_RECEIPTS")
        if not receipt_root:
            raise ValueError("the required Bun registration artifact is missing")

        revisions = base, "HEAD"
        tracked = tuple(git.tracked(revision) for revision in revisions)
        enforced = unknown_fails_packages(revisions, tracked, git.files)
        manifests = {"package.json", "test-case-exceptions.tsv", "bunfig.toml"}
        old, head = (
            shaped_manifests(git.files(revision, {path for path in paths if PurePosixPath(path).name in manifests},
                                       findings), findings, f"{revision}:")
            for revision, paths in zip(revisions, tracked, strict=True)
        )
        graphs = previous_graph, graph
        before_commands, unresolved_base = launch_inputs(previous_graph, old, findings, "base", places)
        after_commands, unresolved_head = launch_inputs(graph, head, findings, "head", places)
        for target, (_, words) in after_commands.items():
            if target in unresolved_base:
                continue
            try:
                before = command_timeout(before_commands.get(target, ("", ()))[1], enforce=False)
                after = command_timeout(words, runtime=True)
            except ValueError as error:
                findings.append(f"{target}: {error}")
                continue
            if after > before:
                findings.append(f"{target}: --timeout rose from {before} to {after} ms")

        packages = receipt_packages()
        selected = (runtime_targets(commands.keys() | unknown, packages) for commands, unknown in (
            (before_commands, unresolved_base), (after_commands, unresolved_head)
        ))
        bundle = Path(receipt_root)
        workflow_file = bundle / "workflow.json"
        identity = workflow_identity() if workflow_file.exists() or workflow_file.is_symlink() else None
        if identity is None and os.environ.get("GITHUB_ACTIONS") == "true":
            raise ValueError("the Bun artifact has no workflow binding")
        receipts = read_bundle(
            bundle, os.environ.get("LEGION_BUN_RECEIPT_SIDE"),
            *(git.tree_id(revision) for revision in revisions), *selected,
            recorder_digest=recorder_digest(base if _RECEIPT_DRIVER in tracked[0] else "HEAD", git),
            allow_empty=packages is not None, workflow=identity,
        )
        unavailable = unresolved_base | unresolved_head
        receipts = tuple({target: receipt for target, receipt in side.items() if target not in unavailable}
                         for side in receipts)
        for side in receipts:
            for target, receipt in side.items():
                places[target].update(receipt["entries"])
        positions = source_positions(*receipts)
        sources = positions[0].keys() | positions[1].keys() | {key[0] for key in _FIXTURE_HOOK_BOUNDS}
        launches = []
        for commands, side, files in zip((before_commands, after_commands), receipts, (old, head), strict=True):
            exports = workspace_exports(files)
            launch = {target: (commands[target], preload_paths(*commands[target], files, exports)) for target in side}
            sources.update(path for _, preloads in launch.values() for path in preloads)
            launches.append(launch)
        for revision, paths, files in zip(revisions, tracked, (old, head), strict=True):
            files.update(git.files(revision, sources & paths, findings))
        inputs, before_ids, after_ids = syntax_inputs(tracked[0], old, head, positions=positions)
        compiler = timeout_compiler() if inputs else None
        scanned = parse_sources(inputs, compiler) if inputs else {}
        ownership_sources = tuple(OwnershipSources(paths, files, lambda wanted, ref=revision: git.files(ref, wanted),
                                                   compiler)
                                  for revision, paths, files in zip(revisions, tracked, (old, head), strict=True))
        caps = (read_caps(old.get(str(EXCEPTIONS), ""), before_commands.keys() | unresolved_base),
                read_caps(head.get(str(EXCEPTIONS), ""), after_commands.keys() | unresolved_head))
        changed_paths = git.changed(*revisions)
        findings.extend(runtime_findings(receipts, (before_ids, launches[0]), (after_ids, launches[1]),
                                         scanned, graphs=graphs, caps=caps, changed_paths=changed_paths,
                                         ownership_sources=ownership_sources))
        if packages is not None:
            print(f"Bun registrations: runtime capture scoped to {len(packages)} touched packages")
        print(f"Bun registrations: compared {len(receipts[0])} base and {len(receipts[1])} head receipts")
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        message = str(error)
        findings.append(message if message.startswith("UNKNOWN:") else f"UNKNOWN: {message}")
    finally:
        git.close()
    route_findings(findings, enforced, problems, notices, places)


def read_rules(path):
    if not path.is_absolute():
        raise ValueError(f"Bun rule graph needs an absolute path: {path}")
    with open(path, encoding="utf-8") as rules:
        return RuleGraph(line for line in rules if line.strip())


def command_text(message):
    return message.replace("%", "%25").replace("\r", "%0D").replace("\n", "%0A")


def notice_package(notice):
    return ", ".join(sorted({target_package(target) for target in notice.targets}))


def report_notices(notices):
    """Print each finding the check does not enforce, and count them per package."""
    if not notices:
        return
    packages = Counter(notice_package(notice) for notice in notices)
    for notice in notices:
        print(f"::notice::Bun action budget (not enforced in {notice_package(notice)}): {command_text(notice)}")
    counts = ", ".join(f"{package} {count}" for package, count in sorted(packages.items()))
    one = len(notices) == 1
    print(f"Bun action budget: {len(notices)} UNKNOWN {'notice' if one else 'notices'} outside the packages in "
          f"{UNKNOWN_FAILS_PACKAGES}, which {'does' if one else 'do'} not fail this check: {counts}")
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if not summary:
        return
    rows = "".join(f"| {html.escape(package)} | {count} |\n" for package, count in sorted(packages.items()))
    items = "".join(f"- {html.escape(notice)}\n" for notice in notices)
    these = ("This finding in another package does not" if one
             else f"These {len(notices)} findings in other packages do not")
    with open(summary, "a", encoding="utf-8") as stream:
        stream.write(
            "### Bun action budget notices\n\n"
            f"An UNKNOWN fails this check only in the packages listed in `{UNKNOWN_FAILS_PACKAGES}`. "
            f"{these}. A timeout that rose fails in every package.\n\n"
            f"| Package | Notices |\n| --- | ---: |\n{rows}\n"
            f"<details><summary>Notices</summary>\n\n{items}\n</details>\n\n"
        )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--rules", type=Path, required=True)
    parser.add_argument("--base-rules", type=Path, required=True)
    args = parser.parse_args()
    problems, notices = [], []
    try:
        check(read_rules(args.rules), os.environ.get("LEGION_BASE_SHA"), read_rules(args.base_rules), problems,
              notices)
    except (OSError, ValueError) as error:
        problems.append(f"UNKNOWN: {error}")
    with open(os.environ["LEGION_INVENTORY_FINDINGS"], "w", encoding="utf-8") as findings:
        for message in problems:
            findings.write(json.dumps({"file": "", "message": message}) + "\n")
            print(f"::error::Bun action budget: {command_text(message)}")
    report_notices(notices)
    print("test inventory: complete")
    return bool(problems)


if __name__ == "__main__":
    sys.exit(main())

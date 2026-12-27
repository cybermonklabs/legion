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
from collections import defaultdict
from functools import partial
from pathlib import Path, PurePosixPath

from bazel_patterns import manifest_of
from casecap.graph import EXCEPTIONS, read_rows

DEFAULT_MS = 5_000
MAX_MS = 60_000
ONE_TEST = re.compile(r"bun[ \t]+test(?:[ \t]+[^\s;&|<>()`$'\"\\]+)*")
BLACKHOLE = "bash e2e/__tests__/with-blackhole-network.sh "
SOURCE = re.compile(r"\.[cm]?[jt]sx?$")
MODULE_SUFFIXES = (".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs")
MODULE_INPUT = re.compile(r"\.(?:[cm]?[jt]sx?|json|toml)$")
MOCK_SYNTAX = re.compile(r"""\b(?:mock|jest|vi|plugin)\b|["']bun["']|\bBun\s*(?:\[|\?\.)|\\u""")
# A source whose `if (import.meta.main)` may hold a module loader names `main`, or escapes the name.
MAIN_SYNTAX = re.compile(r"\bmain\b|\\u")
BINDING_PATTERN = re.compile(r"\b(?:const|let|var)\s*[\[{]")
IMPORT = re.compile(r"""(?:\bfrom|\bimport|\brequire)\s*\(?\s*(?:["']([^"'\n]+)["']|`([^`$\n]+)`)""")
REGISTRATION = re.compile(
    r"bun(?::|\\u003[aA]|\\x3[aA]|\\u\{0*3[aA]\})test|setDefaultTimeout|jest\.setTimeout"
    r"|(?<![\w$.])(?:test|it|describe|beforeAll|beforeEach|afterAll|afterEach)\s*(?:\.|\()"
)
DISCOVERY = re.compile(r"[._](?:test|spec)\.[cm]?[jt]sx?$")
CHAIN_ROUNDS = 6
CHECKER = Path(__file__).resolve().parent
FLAGS = frozenset(("--retry", "--rerun-each", "--reporter", "--reporter-outfile", "--dots", "--test-worker", "--config", "-c", "--cwd", "--conditions", "--"))
VALUE_FLAGS = frozenset(("--timeout", "--preload", "-t", "--test-name-pattern", "--path-ignore-patterns", "--timings", "--parallel", "--parallel-delay", "--max-concurrency", "--shard", "--seed", "--define", "-d", "-r", "--require", "--import"))
# Bun's names for `--preload`.
PRELOAD_FLAGS = frozenset(("--preload", "-r", "--require", "--import"))
_CHECK_PATH = "bazel/casecap/bun_timeouts.py"
_LAUNCH_FILES = frozenset((
    "BUILD", "BUILD.bazel", "MODULE.bazel", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel",
    ".bazelrc", "bun.lock", "bunfig.toml", "package.json", "test-case-exceptions.tsv", "tsconfig.json", "jsconfig.json",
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
        if word.startswith("-r") and len(word) > 2 and word[2] != "=":
            word = "-r=" + word[2:]  # Bun also reads `-r./pre.ts` as a preload.
        flag, equals, value = word.partition("=")
        if flag in VALUE_FLAGS and not equals:
            value = next(args, "")
        if flag == "--path-ignore-patterns":
            excludes.append(value)
        elif flag in PRELOAD_FLAGS:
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
WORKSPACE_CONDITIONS = frozenset(("import", "bun"))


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
    """The workspace packages that the root package.json lists, as Bun links them."""
    exports, owners = {}, {}
    root = manifest_object(files.get("package.json", "{}"), "package.json") or {}
    for workspace in root.get("workspaces", ()):
        path = f"{workspace}/package.json"
        if path not in files:
            continue
        manifest = manifest_object(files[path], path)
        if manifest is None:
            continue
        name = manifest.get("name")
        entries = manifest.get("exports", manifest.get("module") or manifest.get("main"))
        if not name:
            continue
        if name in owners:
            raise ValueError(f"UNKNOWN: workspaces {owners[name]} and {workspace} are both named {name}")
        owners[name] = workspace
        if not isinstance(entries, dict) or not any(key.startswith(".") for key in entries):
            entries = {".": entries}
        for key, entry in entries.items():
            if not key.startswith("."):
                continue
            target = export_target(entry)
            # The timeout scan reads imports and requires without assuming Node-specific conditions.
            if target is not None and target != export_target(entry, WORKSPACE_CONDITIONS):
                target = None
            suffix = "" if key == "." else key.removeprefix(".")
            exports[name + suffix] = posixpath.normpath(posixpath.join(workspace, target)) if target else None
    return exports


def preload_paths(directory, words, files, tree: "Tree"):
    config = str(PurePosixPath(directory) / "bunfig.toml")
    declared = tomllib.loads(files.get(config, "")).get("test", {}).get("preload", [])
    if isinstance(declared, str):
        declared = [declared]
    if not isinstance(declared, list) or any(not isinstance(name, str) for name in declared):
        raise ValueError(f"{config}: Bun test preload must name source files")
    paths = []
    for name in (*declared, *track_words(words)[2]):
        specifier = name
        if name not in tree.exports and SOURCE.search(name) and not name.startswith((".", "@", "/")):
            specifier = f"./{name}"
        path = tree.resolve(config, specifier)
        if path is None or not SOURCE.search(path):
            raise ValueError(f"{config}: UNKNOWN: Bun preload {name!r} does not name one tracked source")
        paths.append(path)
    return tuple(dict.fromkeys(paths))


def inherited_default(words, limit, preloads, ids, scanned):
    # In serial mode Bun resets setDefaultTimeout between files, so do not assume
    # all registrations share that preload's limit. Parallel workers load it anew.
    if not any(word == "--parallel" or word.startswith("--parallel=") for word in words):
        return limit
    for path in preloads:
        for call in scanned.get(ids.get(path), {}).get("calls", ()):
            if call.get("preloadMode") in ("always", "parallel") and call["resolved"] is not None:
                limit = call["resolved"]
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


def tree_objects(base):
    entries = subprocess.check_output(["git", "ls-tree", "-rz", base], text=True).split("\0")
    return {path: metadata.rsplit(" ", 1)[1]
            for entry in entries if entry for metadata, path in (entry.split("\t", 1),)}


def git_files(base, paths, problems=None, *, objects=None):
    """The text of each path of `paths` at `base`, read as the head's files are read: bytes whose
    text this check cannot read are a reason naming that path, recorded in `problems` where a
    caller gives one, and the file is left out rather than ending the run. The base is history
    and no one can fix it."""
    paths = sorted(paths)
    if not paths:
        return {}
    names = (objects[path] if objects is not None else f"{base}:{path}" for path in paths)
    output = subprocess.check_output(["git", "cat-file", "--batch", "--buffer"],
                                     input="".join(f"{name}\n" for name in names).encode())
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


JSON_STRING = r'"(?:\\.|[^"\\])*"'
JSON_COMMENT = re.compile(rf"({JSON_STRING})|//[^\r\n]*|/\*[\s\S]*?\*/")
JSON_TRAILING_COMMA = re.compile(rf"({JSON_STRING})|,(?=\s*[}}\]])")


def jsonc(text):
    without_comments = JSON_COMMENT.sub(lambda match: match[1] or "", text)
    return json.loads(JSON_TRAILING_COMMA.sub(lambda match: match[1] or "", without_comments))


class Tree:
    """One revision's tracked files, resolved as Bun resolves a relative or workspace import."""

    def __init__(self, paths, read, manifests):
        self.paths, self.read, self.exports = paths, read, workspace_exports(manifests)
        self._texts, self._imports = dict(manifests), {}
        self._specifiers = {}
        self._nearest_configs, self._configs = {}, {}

    def texts(self, paths):
        if missing := [path for path in paths if path not in self._texts]:
            self._texts.update(self.read(missing))
        return {path: self._texts[path] for path in paths if path in self._texts}

    def nearest_configs(self, directory):
        if directory not in self._nearest_configs:
            paths = tuple(path for name in ("tsconfig.json", "jsconfig.json")
                          if (path := posixpath.join(directory, name)) in self.paths)
            self._nearest_configs[directory] = paths or (
                self.nearest_configs(posixpath.dirname(directory)) if directory else ()
            )
        return self._nearest_configs[directory]

    def config_at(self, directory):
        paths = self.nearest_configs(directory)
        return self.config(paths[0]) if len(paths) == 1 else (paths, None, {}, bool(paths))

    def config(self, path, parents=()):
        if path is None:
            return (), None, {}, False
        if path in parents:
            return (path,), None, {}, True
        if path not in self._configs:
            raw = jsonc(self.texts([path])[path])
            directory = posixpath.dirname(path)
            extends = raw.get("extends", [])
            inputs, base_url, aliases, unknown = [path], None, {}, False
            for specifier in [extends] if isinstance(extends, str) else extends:
                stem = posixpath.normpath(posixpath.join(directory, specifier))
                parent = next((p for p in (stem, stem + ".json", posixpath.join(stem, "tsconfig.json")) if p in self.paths), None)
                if not specifier.startswith(".") or parent is None:
                    unknown = True
                    continue
                used, inherited_url, inherited_aliases, unresolved = self.config(parent, (*parents, path))
                inputs.extend(used)
                base_url, aliases, unknown = inherited_url, inherited_aliases, unknown or unresolved
            options = raw.get("compilerOptions", {})
            if "baseUrl" in options:
                base_url = posixpath.normpath(posixpath.join(directory, options["baseUrl"]))
            if "paths" in options:
                root = base_url if base_url is not None else directory
                aliases = {key: tuple(posixpath.join(root, value) for value in values)
                           for key, values in options["paths"].items()}
            self._configs[path] = tuple(inputs), base_url, aliases, unknown
        return self._configs[path]

    def module_files(self, target):
        stem = re.sub(r"\.[cm]?jsx?$", "", target)
        names = (target, *(stem + suffix for suffix in MODULE_SUFFIXES),
                 *(f"{target}/index{suffix}" for suffix in MODULE_SUFFIXES), f"{target}/package.json")
        return [name for name in names if name in self.paths]

    def candidates(self, importer, specifier):
        directory = posixpath.dirname(importer)
        if specifier.startswith("."):
            return list(dict.fromkeys(self.module_files(posixpath.normpath(posixpath.join(directory, specifier)))))
        if specifier.startswith(("bun:", "node:")):
            return None
        _, base_url, aliases, unknown = self.config_at(directory)
        if unknown:
            return []
        found = []
        for key, values in aliases.items():
            prefix, star, suffix = key.partition("*")
            if (star and specifier.startswith(prefix) and specifier.endswith(suffix)
                    and len(specifier) >= len(prefix) + len(suffix)):
                middle = specifier[len(prefix):len(specifier) - len(suffix)]
            elif key == specifier:
                middle = ""
            else:
                continue
            for value in values:
                found.extend(self.module_files(posixpath.normpath(value.replace("*", middle))))
        if base_url is not None:
            found.extend(self.module_files(posixpath.normpath(posixpath.join(base_url, specifier))))
        target = self.exports.get(specifier)
        if target is not None:
            found.extend(self.module_files(target))
        return list(dict.fromkeys(found)) if found or specifier in self.exports else None

    def resolve(self, importer, specifier):
        """The one module an import loads; None when Bun's choice among several files is not read here."""
        found = self.candidates(importer, specifier)
        return found[0] if found and len(found) == 1 and not found[0].endswith("/package.json") else None

    def imports(self, paths):
        """Each source's repository imports, read with a pattern: a TypeScript run per module costs too much."""
        for path, text in self.texts(sorted(path for path in paths if path not in self._imports and SOURCE.search(path))).items():
            specifiers = self._specifiers[path] = {quoted or template for quoted, template in IMPORT.findall(text)}
            modules = set().union(*(self.candidates(path, specifier) or () for specifier in specifiers))
            if any(not specifier.startswith((".", "node:", "bun:")) for specifier in specifiers):
                modules.update(self.config_at(posixpath.dirname(path))[0])
            self._imports[path] = modules
        return {path: self._imports.get(path, set()) for path in paths}

    def closure(self, paths):
        seen, todo = set(), set(paths)
        while todo:
            seen |= todo
            todo = set().union(*self.imports(todo).values()) - seen
        return seen

    def reaching(self, sources, targets):
        """The sources that import a target, directly or not."""
        importers = defaultdict(set)
        seen, todo = set(), set(sources)
        while todo:
            seen |= todo
            for path, modules in self.imports(todo).items():
                for module in modules:
                    importers[module].add(path)
            todo = set().union(*(self._imports.get(path, set()) for path in todo)) - seen
        reached, todo = set(), set(targets)
        while todo:
            reached |= todo
            todo = set().union(*(importers[module] for module in todo)) - reached
        return reached & set(sources)


def mocked_modules(tree, mockers):
    """The modules that `mock.module` calls in these scans replace; {"*"} when one cannot be named."""
    mocked = set()
    for path, scan in mockers.items():
        for specifier in scan.get("mocks", ()):
            found = None if specifier is None else tree.candidates(path, specifier)
            if specifier is None or (found is not None and len(found) > 1):
                return {"*"}
            mocked.update(found or ())
    return mocked


def defines_names(directory, words, tree):
    """Whether a command passes `--define` (`-d`), or reads a bunfig.toml with a `define` table.
    Either can make `import.meta.main` true in every file."""
    if any(word.partition("=")[0] == "--define" or (word.startswith("-d") and not word.startswith("--"))
           for word in words):
        return True
    config = str(PurePosixPath(directory) / "bunfig.toml")
    if config not in tree.paths:
        return False
    try:
        data = tomllib.loads(tree.texts({config}).get(config, ""))
    except tomllib.TOMLDecodeError:
        return True
    test = data.get("test")
    return "define" in data or (isinstance(test, dict) and "define" in test)


def command_mock_inputs(trees, commands):
    """For each (rev, target): the sources the command loads that may change how modules load; the
    sources Bun may run as the main file, which are its preloads and each test file it selects with
    no `--path-ignore-patterns` applied, a superset, or every source it loads when it defines names;
    and, when a source the command only imports names `main` and may change how modules load, every
    source the command loads."""
    roots, entries, defining = {}, {}, set()
    for target, directory, words, old_dir, old_words, _, _, members, old_preloads, new_preloads in commands:
        for rev, cwd, args, preloads in (("base", old_dir, old_words, old_preloads),
                                         ("head", directory, words, new_preloads)):
            selects = source_selector(cwd, args)
            may_run = source_selector(cwd, args, excluding=False)
            roots[rev, target] = set(preloads) | {path for path in members & trees[rev].paths if selects(path)}
            entries[rev, target] = set(preloads) | {path for path in members & trees[rev].paths if may_run(path)}
            if defines_names(cwd, args, trees[rev]):
                defining.add((rev, target))
    result, closures = {}, {}
    for rev, tree in trees.items():
        runs = {target: paths for (at, target), paths in roots.items() if at == rev}
        reachable = tree.closure(set().union(*runs.values()))
        texts = tree.texts({p for p in reachable if SOURCE.search(p)})
        mockers = {path for path, text in texts.items()
                   if MOCK_SYNTAX.search(text) or ("bun:test" in text and BINDING_PATTERN.search(text))}
        named = {path for path, text in texts.items() if MAIN_SYNTAX.search(text)}
        for target, paths in runs.items():
            loaded = tree.closure(paths)
            result[rev, target] = loaded & mockers
            if (rev, target) in defining:
                entries[rev, target] = entries[rev, target] | loaded
            guarded = (loaded & mockers & named) - entries[rev, target]
            closures[rev, target] = {path for path in loaded if SOURCE.search(path)} if guarded else set()
    return result, entries, closures


def command_mocks(trees, commands, mock_inputs, entries, closures, parsed, ids, changed, problems, compiler):
    """What the mocks and loaders that each command loads replace.

    Bun sets `import.meta.main` only in the file it runs. A source the command only imports is read
    without what runs under its `if (import.meta.main)`, unless a source the command loads may make
    that test true: it writes `Bun.main` or passes Bun on, by a way this reader follows (`Bun`, the
    `bun` module, a global object's `Bun` member, or an alias of one of them). Each such source
    makes the command read in full. A key or a module name the reader cannot read is not followed:
    the reader does not follow those ways to a module loader outside any guard either."""
    needed = defaultdict(set)
    for (rev, _), paths in closures.items():
        needed[rev].update(paths - ids[rev].keys())
    unscanned = parse_sources({
        f"{rev}#main#{path}": [path, text]
        for rev, paths in needed.items() for path, text in trees[rev].texts(paths).items()
    }, compiler)

    def scans(rev, target):
        run = entries[rev, target]
        full = {path: parsed[ids[rev][path]] if path in ids[rev] else unscanned[f"{rev}#main#{path}"]
                for path in mock_inputs[rev, target] | closures[rev, target]}
        imported = {path: scan if path in run else scan["onImport"] for path, scan in full.items()}
        opened = any(imported[path][key] for path in closures[rev, target]
                     for key in ("writesBunMain", "transformsModules"))
        return full if opened else imported

    replaced, virtual, changes = defaultdict(set), defaultdict(set), defaultdict(dict)
    for target, *_, members, old_preloads, new_preloads in commands:
        files = {"base": mock_inputs["base", target], "head": mock_inputs["head", target]}
        loaded = {rev: scans(rev, target) for rev in files}
        for path in sorted(files["head"]):
            if loaded["head"][path]["transformsModules"]:
                problems.append(f"{target}: Bun module loader in {path} is UNKNOWN")
        by_mock = {rev: {path: mocked_modules(trees[rev], {path: loaded[rev][path]}) for path in paths}
                   for rev, paths in files.items()}
        by_virtual = {rev: {path: loaded[rev][path]["virtualModules"] for path in paths} for rev, paths in files.items()}
        old, new = files["base"], files["head"]
        # A mocker whose effect differs between the revisions, though its text did not change: a
        # source that changed made the command read it in full, or no longer.
        flipped = {path for path in old & new
                   if by_mock["base"][path] != by_mock["head"][path]
                   or sorted(by_virtual["base"][path]) != sorted(by_virtual["head"][path])}
        touched = ((old | new) & changed) | (old ^ new) | flipped
        for rev, preloads in (("base", old_preloads), ("head", new_preloads)):
            modules = set().union(*by_mock[rev].values())
            names = set().union(*by_virtual[rev].values())
            if modules or names:
                touched_mocks = [path for path in touched & files[rev] if by_mock[rev][path] or by_virtual[rev][path]]
                for member in (members | set(preloads)) & ids[rev].keys():
                    replaced[rev, member].update(modules)
                    virtual[rev, member].update(names)
                    for path in touched_mocks:
                        paths, specifiers = changes[member].setdefault(path, (set(), set()))
                        paths.update(by_mock[rev][path])
                        specifiers.update(by_virtual[rev][path])
    return replaced, virtual, changes


def wrap_imports(scanned, inputs, ids, trees, compiler):
    """Read the registration wrappers each source imports and scan it again with them, so that
    a call of one is compared at the caller. Returns the wrappers each (rev, path) received."""
    wanted = defaultdict(set)
    for rev, table in ids.items():
        for path, key in table.items():
            for specifier, name in scanned[key]["importedCallees"]:
                if (module := trees[rev].resolve(path, specifier)) is not None:
                    wanted[(rev, module)].add(name)
    texts = {rev: tree.texts(sorted(module for at, module in wanted if at == rev)) for rev, tree in trees.items()}
    results = parse_sources({
        f"{rev}#{module}": [module, texts[rev][module], {}, [], {}, sorted(names)]
        for (rev, module), names in wanted.items() if REGISTRATION.search(texts[rev][module])
    }, compiler)
    given = {}
    for rev, table in ids.items():
        for path, key in table.items():
            for specifier, name in scanned[key]["importedCallees"]:
                module = trees[rev].resolve(path, specifier)
                alias = results.get(f"{rev}#{module}", {}).get("wrappers", {}).get(name)
                if alias:
                    given.setdefault((rev, path), {}).setdefault(specifier, {})[name] = alias
    rescan = {f"{rev}:{path}": [path, inputs[ids[rev][path]][1], {}, [], wrappers] for (rev, path), wrappers in given.items()}
    for key, result in parse_sources(rescan, compiler).items():
        rev, path = key.split(":", 1)
        inputs[key] = rescan[key][:2]
        scanned[key] = result
        ids[rev][path] = key
    return given

def modeled_wrappers(tree, scanned, ids, given, revision):
    result = {}
    for (rev, path), wrappers in given.items():
        if rev != revision:
            continue
        unread = scanned[ids[path]]["unmodeledImports"]
        if "*" not in unread:
            result[path] = {tree.resolve(path, specifier) for specifier in wrappers} - {
                candidate for specifier in unread for candidate in tree.candidates(path, specifier) or ()
            }
    return result



def callers_of(trees, changed):
    """Each module that a changed source imports, directly or not, with those sources."""
    callers = defaultdict(set)
    for tree in trees:
        for source in sorted(path for path in changed & tree.paths if SOURCE.search(path)):
            for module in tree.closure({source}) - {source}:
                callers[module].add(source)
    return callers


def reduce_imports(scanned, inputs, ids, trees, compiler, mocked, wrappers, virtual):
    """Reduce the exported constants that timeouts import, in each revision on its own.

    A source that reads one is scanned again per revision with the reduced values, so an
    unchanged test sees a constant raised in its home module. A value whose chain of modules
    `mocked[(rev, path)]` holds stays unreduced in that source."""
    wanted, values, reads, dirty = defaultdict(set), {}, {}, set()
    readers = defaultdict(set)
    external = defaultdict(lambda: defaultdict(dict))

    def request(rev, importer, needs):
        for specifier, name in needs:
            module = trees[rev].resolve(importer, specifier)
            if module is None:
                continue
            readers[(rev, module, name)].add((importer, specifier))
            if (rev, module, name) in values:
                external[(rev, importer)][specifier][name] = values[(rev, module, name)]
            if name not in wanted[(rev, module)]:
                wanted[(rev, module)].add(name)
                dirty.add((rev, module))

    def replaced_chain(rev, module, name, seen, paths, specifiers):
        if module in paths:
            return True
        if (module, name) in seen:
            return False
        seen.add((module, name))
        for specifier, read in reads.get((rev, module, name), ()):
            if specifier in specifiers:
                return True
            if (target := trees[rev].resolve(module, specifier)) is not None and replaced_chain(
                rev, target, read, seen, paths, specifiers
            ):
                return True
        return False

    for rev, table in ids.items():
        for path, key in table.items():
            request(rev, path, [need for call in scanned[key]["calls"] for need in call["needs"]])
    for _ in range(CHAIN_ROUNDS):
        if not dirty:
            break
        batch, dirty = sorted(dirty), set()
        texts = {rev: tree.texts([path for at, path in batch if at == rev]) for rev, tree in trees.items()}
        results = parse_sources({
            f"{rev}>{path}": [path, texts[rev][path], external[(rev, path)], sorted(wanted[(rev, path)])]
            for rev, path in batch
        }, compiler)
        for rev, path in batch:
            for name, item in results[f"{rev}>{path}"]["exports"].items():
                request(rev, path, item["needs"])
                reads[(rev, path, name)] = item["reads"]
                if item["value"] is None or values.get((rev, path, name)) == item["value"]:
                    continue
                values[(rev, path, name)] = item["value"]
                for importer, specifier in readers[(rev, path, name)]:
                    external[(rev, importer)][specifier][name] = item["value"]
                    if (rev, importer) in wanted:
                        dirty.add((rev, importer))
    rescan = {}
    for rev, table in ids.items():
        for path, key in table.items():
            replaced = mocked.get((rev, path), set())
            replaced_names = virtual.get((rev, path), set())
            given = {
                specifier: kept for specifier, names in external.get((rev, path), {}).items()
                if specifier not in replaced_names and (kept := {
                    name: value for name, value in names.items()
                    if "*" not in replaced
                    and not ((replaced or replaced_names) and replaced_chain(
                        rev, trees[rev].resolve(path, specifier), name, set(), replaced, replaced_names
                    ))
                })
            }
            if given:
                rescan[f"{rev}:{path}"] = [path, inputs[key][1], given, [], wrappers.get((rev, path), {})]
    for key, result in parse_sources(rescan, compiler).items():
        rev, path = key.split(":", 1)
        scanned[key] = result
        ids[rev][path] = key
    return scanned


def opaque_reason(trees, changed, preloads, callers, modeled, path, call, *, mock_changes=()):
    """Why main's run of an operand the ratchet cannot reduce no longer vouches for it.

    `callers` holds, for each module, the changed sources that import it; `modeled` holds, for
    each source, the modules whose wrappers its scan applied."""
    if call["passthrough"]:
        unmodeled = sorted(source for source in callers.get(path, ()) if path not in modeled.get(source, ()))
        return f"a file that calls it changed: {unmodeled[0]}" if unmodeled else None
    if path in changed:
        return "its file changed"
    if call["escapes"] and (found := sorted(callers.get(path, ()))):
        return f"a file that calls it changed: {found[0]}"
    touched_preloads = sorted(preloads & changed)
    if touched_preloads and not any(names for _, (_, names) in mock_changes):
        return f"a preload of its command changed: {touched_preloads[0]}"
    closures = []
    specifiers = set(call["reach"])
    for tree in trees:
        modules = set()
        for specifier in call["reach"]:
            found = tree.candidates(path, specifier)
            if found is not None and (len(found) != 1 or found[0].endswith("/package.json")):
                return f"it reads {specifier}, which the check cannot resolve to one file"
            modules.update(found or ())
        closures.append(tree.closure(modules))
        if mock_changes:
            specifiers.update(specifier for module in closures[-1] for specifier in tree._specifiers.get(module, ()))
    if any(closure != closures[0] for closure in closures):
        return "what it reads resolves to other files than at the base"
    reads = set().union(*closures)
    for mocker, (replaced, virtual) in sorted(mock_changes):
        if ("*" in replaced and call["reach"]) or reads & replaced or specifiers & virtual:
            return f"a file that mocks a module of its command changed: {mocker}"
    if touched_preloads:
        return f"a preload of its command changed: {touched_preloads[0]}"
    if touched := sorted(reads & changed):
        return f"it reads {touched[0]}, which changed"
    return None


def source_candidates(tree):
    return {path for path, text in tree.texts({p for p in tree.paths if SOURCE.search(p)}).items()
            if DISCOVERY.search(path) or REGISTRATION.search(text)}


def syntax_inputs(old_files, old, head, always):
    """The sources to scan: each that the text could register in, and each path in `always`."""
    paths = old.keys() | head.keys()
    result, before, after = {}, {}, {}
    for path in paths:
        if not SOURCE.search(path):
            continue
        current = head.get(path)
        prior = old.get(path, current if path in old_files else None)
        for rev, text, ids in (("base", prior, before), ("head", current, after)):
            if text is not None and (path in always or REGISTRATION.search(text)):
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
            for name in dict.fromkeys((rule, runner)):
                if "BUN_OPTIONS" in runner_env(graph, name) or "BUN_OPTIONS" in graph.values(name, "env_inherit"):
                    raise ValueError("BUN_OPTIONS can set Bun's timeout, so a capped run takes none")
            label = runner_env(graph, runner).get("LEGION_CASE_CAP_TARGET", rule)
            if label == rule and rule.endswith("_service") and graph.rules[rule].kind == "service_test":
                label = rule.removesuffix("_service")
            yield label, directory, words
        except (ValueError, KeyError, IndexError) as error:
            problems.append(f"{rule}: {error}")


def bun_commands(graph, files, problems):
    """A scan that parses no --junit Bun command compared nothing, so it cannot pass."""
    if commands := list(graph_commands(graph, files, problems)):
        return commands
    raise ValueError("\n".join(("UNKNOWN: no --junit test target gave a Bun command to compare", *problems)))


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


def source_selector(directory, words, *, excluding=True):
    """Whether Bun selects a path. `excluding=False` leaves `--path-ignore-patterns` out, for a
    superset: fnmatch lets `*` match `/`, and Bun's glob does not."""
    directory = posixpath.normpath(directory)
    prefix = "" if directory == "." else directory.rstrip("/") + "/"
    includes, excludes, preloads = track_words(words)
    if not excluding:
        excludes = []

    def selects(path):
        if not path.startswith(prefix):
            return False
        rel = path[len(prefix):]
        picked = any(include in rel for include in includes) if includes else DISCOVERY.search(rel)
        return (picked or rel in preloads) and not any(fnmatch.fnmatchcase(rel, pattern) for pattern in excludes)

    return selects


def source_problems(path, before, after, changed):
    prior = () if path in changed and path != "bazel/bun/case-caps.ts" else before
    return sorted(set(after).difference(prior))


def effective(calls, command_default, target):
    timeout = command_default
    for call in calls:
        bound = call["map"].get(target) if call.get("map") is not None else call["resolved"]
        if call["kind"] == "default" and bound is not None:
            timeout = bound
        yield call, timeout if bound is None else bound


def compare_sources(path, prior, current, commands, caps, problems, *, opaque, table_bounds=None):
    """`opaque(call)` says why an operand the ratchet cannot reduce must be refused, or None."""
    if not commands:
        commands = [("", DEFAULT_MS, DEFAULT_MS)]
    comparisons = [
        (
            target,
            {site(item): value for item, value in effective(prior, before, target)},
            {site(item): value for item, value in effective(current, after, target)},
            after,
        )
        for target, before, after in commands
    ]
    records = {site(item): item for item in prior}
    for call in current:
        where = f"{path}:{call['line']}: Bun {call['kind']} {call['key']}"
        key = site(call)
        old = records.get(key)
        bound = call["resolved"]
        certified_table = (
            table_bounds.get(tuple(json.loads(call["key"])))
            if table_bounds and call["table"] and bound is not None else None
        )
        if call["raw"] is not None and call.get("map") is None:
            if bound is None:
                if reason := opaque(call):
                    problems.append(
                        f"{where}: timeout is UNKNOWN: {' '.join(call['raw'].split())} is not an integer "
                        f"literal, a same-file helper over literals or an imported constant, and {reason}"
                    )
                continue
            if not 0 < bound < 2**32:
                problems.append(f"{where}: timeout must be a positive integer literal, got {' '.join(call['raw'].split())}")
                continue
        if mapping := call.get("map"):
            prior_mapping = old.get("map") if old else None
            budgets = {target: before for target, before, _ in commands}
            for target, value in mapping.items():
                allowed = (prior_mapping or {}).get(target, budgets.get(target))
                if not old or allowed is None or value > allowed:
                    problems.append(f"{where}: hook timeout for {target} rose from {allowed} to {value} ms")
        for target, before_map, after_map, after in comparisons:
            value = after_map[key]
            previous = certified_table if certified_table is not None else before_map.get(key, after)
            allowed = max(caps.get((target, *call["id"]), [0])) if call["kind"] == "row" else 0
            legacy = old and old["resolved"] is not None and value <= old["resolved"]
            # A table's template is not a JUnit case ID. Its existing source site
            # may retain the prior native bound; JUnit enforces listed rows only.
            old_table = old and old["table"] and call["table"]
            unlisted = call["kind"] == "row" and value > allowed and not (legacy or old_table or certified_table is not None)
            if value > previous or (bound is not None and value > MAX_MS and ((call["kind"] == "default" and not legacy) or unlisted)):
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


def resolved_table_launch_inputs(graph, files, tree: Tree):
    resolved = {}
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
        preloads = preload_paths(directory, words, files, tree)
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


def table_timeout_inputs(base, graph, launch_files, launch_tree: Tree):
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
        selected.update(resolved_table_launch_inputs(graph, launch_files, launch_tree))
        selected.update({f"replay:{path}": launch_files[path] for path in _TABLE_HEAD_FILES})
    except (IndexError, KeyError, SyntaxError, TypeError, ValueError) as error:
        raise ValueError(f"UNKNOWN: cannot resolve audited Bun timeout inputs: {error}") from error
    return {path: hashlib.sha256(value.encode()).hexdigest() for path, value in selected.items()}


def compact_timeout_input(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"))


def require_table_bootstrap_inputs(base, graph, launch_files, launch_tree: Tree):
    data = (CHECKER / "bun-table-timeout-inputs.json").read_bytes()
    expected = "09e0cf646528390ac653e91673c51195439cd4f4542c167b400e21eb95c1f165"
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError("UNKNOWN: Bun table bootstrap input manifest does not match the audited census")
    audited = json.loads(data)
    actual = table_timeout_inputs(base, graph, launch_files, launch_tree)
    changed = sorted(path for path in audited.keys() | actual.keys() if audited.get(path) != actual.get(path))
    if changed:
        raise ValueError(
            f"UNKNOWN: audited Bun table timeout inputs differ at {len(changed)} "
            f"path(s); first: {changed[0]}"
        )


def bootstrap_table_bounds(base, sources, graph, launch_files, launch_tree: Tree, *, adopted):
    # The case list in the trusted base ends the bootstrap. Compare that base
    # directly, without reading or using any recorded historical allowances.
    if adopted:
        return {}
    require_table_bootstrap_inputs(base, graph, launch_files, launch_tree)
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
    # later change compares statically reduced timeouts and ignores this file.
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
        objects = tree_objects(base)
        old_files = set(objects)
        changed = set(subprocess.check_output(["git", "diff", "--name-only", "--no-renames", "-z", base, "--"], text=True).split("\0"))
        introduced = has_trusted_base and _CHECK_PATH in old_files
        scope = registration_scope(changed, introduced=introduced)
        if scope is not None and not any(MODULE_INPUT.search(path) for path in changed):
            print(f"Bun timeout ratchet: no launch inputs or registration sources changed from {base}")
            return
        head_files = tracked_files()
        head_files -= {path for path in changed & head_files if not Path(path).is_file()}
        new_paths = changed | (head_files - old_files)
        old_paths = changed | (old_files - head_files)
        manifests = {"package.json", "test-case-exceptions.tsv", "bunfig.toml"}
        if str(EXCEPTIONS) not in old_files:
            manifests.update(("BUILD.bazel", "BUILD"))
        files = head_files | old_files
        manifest_paths = {path for path in files if path.rsplit("/", 1)[-1] in manifests}
        selected = manifest_paths | {path for path in files if SOURCE.search(path)
                                     or fnmatch.fnmatchcase(path.rsplit("/", 1)[-1], "[tj]sconfig*.json")}
        if str(EXCEPTIONS) not in old_files:
            selected.update(_TABLE_HEAD_FILES)
        packages = {path for path in manifest_paths if PurePosixPath(path).name == "package.json"}
        head_manifests = shaped_manifests(head_texts(packages & head_files, preloaded, rejected), problems, "")
        base_inputs = selected & old_files
        base_texts = {path: text for path, text in head_manifests.items() if path in old_files and path not in changed}
        base_texts.update(git_files(base, base_inputs - base_texts.keys(), problems, objects=objects))
        base_texts = shaped_manifests(base_texts, problems, f"{base}:")
        old_files -= base_inputs - base_texts.keys()
        head_files -= packages - head_manifests.keys()
        read_head = dict(head_manifests)
        read_head.update({path: text for path, text in base_texts.items()
                          if path in head_files and path not in new_paths and path not in packages})
        read_head.update({path: Path(path).read_text() for path in selected & head_files & new_paths - packages})
        head_tree = Tree(head_files, lambda paths: {path: Path(path).read_text() for path in paths}, read_head)
        base_tree = Tree(
            old_files, lambda paths: {
                **head_tree.texts(set(paths) - old_paths),
                **git_files(base, set(paths) & old_paths, problems, objects=objects),
            }, base_texts,
        )
        callers = callers_of((head_tree, base_tree), changed)
        candidates = source_candidates(head_tree)
        if scope is not None:
            scope |= head_tree.reaching(candidates, changed) | base_tree.reaching(candidates & old_files, changed)
            scope |= callers.keys() & candidates
        if scope is None:
            relevant = candidates | {path for path in changed if SOURCE.search(path)}
        else:
            relevant = scope.copy()
        relevant.update(manifest_paths)
        if str(EXCEPTIONS) not in old_files:
            relevant.update(_TABLE_HEAD_FILES)
        head = head_tree.texts(relevant & head_files)
        old = base_tree.texts(relevant & old_files)
        trees = {"base": base_tree, "head": head_tree}
        current_commands = bun_commands(graph, head, problems)
        old_commands = {
            label: (directory, words)
            for label, directory, words in graph_commands(previous_graph, old, problems)
        } if previous_graph is not None else {}
        preload_sources = set()
        file_commands = []
        for target, directory, words in current_commands:
            after = command_timeout(words)
            before_dir, before_words = old_commands.get(target, (directory, words))
            before = command_timeout(before_words, enforce=False)
            if after > before:
                problems.append(f"{target}: --timeout rose from {before} to {after} ms")
            held = graph.sources(graph.deps([target]))
            members = {label[2:].replace(":", "/", 1).lstrip("/") for label in held if SOURCE.search(label)}
            old_preloads = preload_paths(before_dir, before_words, old, base_tree)
            new_preloads = preload_paths(directory, words, head, head_tree)
            preload_sources.update(old_preloads + new_preloads)
            file_commands.append((target, directory, words, before_dir, before_words, before, after, members, old_preloads, new_preloads))
        affected_commands = file_commands
        if scope is not None:
            affected_preloads = set().union(*(tree.reaching(preload_sources & tree.paths, changed) for tree in trees.values()))
            if affected_preloads:
                scope = None
                preload_sources.update(candidates)
            else:
                affected_commands = []
                for command in file_commands:
                    _, directory, words, before_dir, before_words, _, _, members, _, _ = command
                    if not (changed_sources := scope & members):
                        continue
                    selects = source_selector(directory, words)
                    selected_before = source_selector(before_dir, before_words)
                    if any(selects(path) or selected_before(path) for path in changed_sources):
                        affected_commands.append(command)
        mock_inputs, mock_entries, mock_closures = command_mock_inputs(trees, affected_commands)
        mock_sources = set().union(*mock_inputs.values())
        if scope is not None:
            for target, *_, members, _, _ in affected_commands:
                before, after = mock_inputs["base", target], mock_inputs["head", target]
                loaded = mock_closures["base", target] | mock_closures["head", target]
                if (before ^ after) or changed & (before | after | loaded):
                    scope.update(members & candidates)
        additional = (preload_sources | mock_sources | (scope or set())) - relevant
        head.update(head_tree.texts(additional & head_files))
        old.update(base_tree.texts(additional & old_files))
        for read in (manifest_commands, config_values):
            current, previous = dict(read(head)), dict(read(old))
            for key in current.keys() | previous.keys():
                after, before = current.get(key, DEFAULT_MS), previous.get(key, DEFAULT_MS)
                if after > MAX_MS or (key in previous and after > before):
                    problems.append(f"{key}: Bun default rose from {before} to {after} ms or exceeds {MAX_MS} ms")
        members = set().union(*(command[7] for command in file_commands))
        always = {
            path for path in changed
            if SOURCE.search(path) and (DISCOVERY.search(path) or path in preload_sources or path in members)
        }
        always.update(mock_sources)
        inputs, before_ids, after_ids = syntax_inputs(old_files, old, head, always)
        if not inputs and scope is None:
            raise ValueError("no Bun registration source files found")
        compiler = timeout_compiler() if inputs else None
        ids = {"base": before_ids, "head": after_ids}
        parsed = parse_sources(inputs, compiler) if inputs else {}
        given = wrap_imports(parsed, inputs, ids, trees, compiler)
        modeled = modeled_wrappers(head_tree, parsed, after_ids, given, "head")
        preloads = {rev: defaultdict(set) for rev in ids}
        for *_, members, old_preloads, new_preloads in file_commands:
            for path in members:
                preloads["base"][path].update(old_preloads)
                preloads["head"][path].update(new_preloads)
        mocked, virtual, mock_changes = command_mocks(
            trees, affected_commands, mock_inputs, mock_entries, mock_closures, parsed, ids, changed, problems, compiler)
        for rev, tree in trees.items():
            for path, key in ids[rev].items():
                mocked[rev, path].update(mocked_modules(tree, {path: parsed[key]}))
        scanned = reduce_imports(parsed, inputs, ids, trees, compiler, mocked, given, virtual)
        caps = read_caps(head.get(str(EXCEPTIONS), ""), current_commands)
        by_file = defaultdict(list)
        if introduced:
            for target, path, *parts in caps:
                by_file[path].append((target, (path, *parts)))
        old_bounds = {} if introduced else bootstrap_bounds(base)
        old_tables = bootstrap_table_bounds(base, old, graph, head, head_tree, adopted=str(EXCEPTIONS) in old_files)
        for path, source in before_ids.items():
            apply_bootstrap_bounds(path, scanned[source]["calls"], old_bounds)
        effective = []
        for target, directory, words, old_dir, old_words, before, after, members, old_preloads, new_preloads in file_commands:
            old_limit = inherited_default(old_words, before, old_preloads, before_ids, scanned)
            new_limit = inherited_default(words, after, new_preloads, after_ids, scanned)
            if new_limit > old_limit:
                problems.append(f"{target}: inherited Bun default rose from {old_limit} to {new_limit} ms")
            effective.append((target, source_selector(directory, words), source_selector(old_dir, old_words),
                              old_limit, new_limit, members))
        checked = after_ids if scope is None else {
            path: key for path, key in after_ids.items() if path in scope
        }
        for path, key in checked.items():
            current = scanned[key]
            prior = scanned.get(before_ids.get(path), {"calls": [], "problems": []})
            maps = {target for call in current["calls"] + prior["calls"] for target in (call.get("map") or {})}
            comparisons = set()
            direct = set()
            for target, selects, selected_before, before, after, members in effective:
                if path not in members and target not in maps:
                    continue
                comparison = (target, before, after)
                if target in maps or (selects(path) and selected_before(path)):
                    direct.add(comparison)
                elif not DISCOVERY.search(path):
                    comparisons.add(comparison)
            if direct:
                comparisons = direct
            elif comparisons:
                comparisons = {max(comparisons, key=lambda command: command[1])}
            problems.extend(source_problems(path, prior["problems"], current["problems"], changed))
            compare_sources(
                path, prior["calls"], current["calls"], sorted(comparisons), caps, problems,
                opaque=partial(opaque_reason, (head_tree, base_tree), changed,
                               preloads["base"][path] | preloads["head"][path], callers, modeled, path,
                               mock_changes=mock_changes[path].items()),
                table_bounds=old_tables.get(path),
            )
        for path in changed & by_file.keys():
            prior = scanned.get(before_ids.get(path), {}).get("staticRows")
            current = (
                scanned.get(after_ids.get(path), {}).get("staticRows") if path in head_files else []
            )
            lost = set(stale_source_rows(prior, current, [case for _, case in by_file[path]]))
            for target, case in by_file[path]:
                if case in lost:
                    problems.append(f"{target} bun {json.dumps(case, ensure_ascii=False)}: stale row: remove it")
        if problems:
            problems[:] = sorted({" ".join(problem.splitlines()) for problem in problems})
            return
        population = "registration sources" if scope is None else "registration sources the change reaches"
        print(f"Bun timeout ratchet: compared {len(current_commands)} commands and {len(checked)} {population} with {base}")
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        problems[:] = sorted(set(problems) | set(str(error).splitlines() or [type(error).__name__]))

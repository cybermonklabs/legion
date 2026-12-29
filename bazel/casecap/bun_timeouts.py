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

from bazel_patterns import manifest_of
from casecap.graph import EXCEPTIONS, read_rows

DEFAULT_MS = 5_000
MAX_MS = 60_000
ONE_TEST = re.compile(r"bun[ \t]+test(?:[ \t]+[^\s;&|<>()`$'\"\\]+)*")
BLACKHOLE = "bash e2e/__tests__/with-blackhole-network.sh "
SOURCE = re.compile(r"\.[cm]?[jt]sx?$")
CHECKER = Path(__file__).resolve().parent
FLAGS = frozenset(("--retry", "--rerun-each", "--reporter", "--reporter-outfile", "--dots", "--test-worker", "--config", "-c", "--cwd", "--"))
VALUE_FLAGS = frozenset(("--timeout", "--preload", "-t", "--test-name-pattern", "--path-ignore-patterns", "--timings", "--parallel", "--parallel-delay", "--max-concurrency", "--shard", "--seed"))
_CHECK_PATH = "bazel/casecap/bun_timeouts.py"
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


def parse_sources(sources, compiler, *, module_facts=False):
    if not sources:
        return {}
    command = ["node", str(CHECKER / "bun-timeout-ast.cjs"), str(compiler)]
    if module_facts:
        command.append("module-facts")
    raw = subprocess.check_output(
        command,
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


def syntax_inputs(old_files, old, head, *, module_sources=()):
    paths = old.keys() | head.keys()
    result, before, after = {}, {}, {}
    for path in paths:
        if not SOURCE.search(path):
            continue
        current = head.get(path)
        prior = old.get(path, current if path in old_files else None)
        for rev, text, ids in (("base", prior, before), ("head", current, after)):
            if text is not None and (path in module_sources or "bun:test" in text or "setDefaultTimeout" in text or "jest.setTimeout" in text):
                unique = path if prior == current else f"{rev}:{path}"
                result[unique] = [path, text]
                ids[path] = unique
    return result, before, after


_MODULE_SUFFIXES = (".tsx", ".ts", ".jsx", ".js", ".mts", ".cts", ".mjs", ".cjs")


def module_path(importer, specifier, tracked, exports):
    if specifier.startswith(("./", "../")):
        path = posixpath.normpath(posixpath.join(posixpath.dirname(importer), specifier))
    elif specifier in exports:
        path = exports[specifier]
    else:
        return None
    stem, suffix = posixpath.splitext(path)
    candidates = [path]
    if suffix in (".js", ".jsx", ".mjs", ".cjs"):
        candidates.append(stem + {".js": ".ts", ".jsx": ".tsx", ".mjs": ".mts", ".cjs": ".cts"}[suffix])
    if not SOURCE.search(path):
        candidates.extend(path + extension for extension in _MODULE_SUFFIXES)
        candidates.extend(f"{path}/index{extension}" for extension in _MODULE_SUFFIXES)
    return next((candidate for candidate in candidates if candidate in tracked), None)


def graph_closure(roots, edges):
    seen = set()
    queue = list(roots)
    while queue:
        path = queue.pop()
        if path not in seen:
            seen.add(path)
            queue.extend(edges.get(path, ()))
    return seen


class RuntimeModules:
    def __init__(self, roots, tracked, exports, read, parse_facts):
        self.roots = roots
        self.packages = {self.package_name(name) for name in exports}
        self.facts = {}
        self.edges = {}
        self.stamps = {}
        self.parents = defaultdict(set)
        self.bindings = {}
        pending = set().union(*roots.values())
        while pending:
            text = read(pending)
            facts = parse_facts(text)
            if set(facts) != pending:
                raise ValueError(f"UNKNOWN: cannot read tracked Bun module {min(pending - facts.keys())}")
            self.facts.update(facts)
            self.stamps.update({path: hashlib.sha256(source.encode()).digest() for path, source in text.items()})
            for path, info in facts.items():
                self.edges[path] = {
                    name: module_path(path, name, tracked, exports) for name in info["edges"]
                }
            pending = set()
            for path in facts:
                for provider in self.edges[path].values():
                    if provider is not None:
                        self.parents[provider].add(path)
                        if provider not in self.facts:
                            pending.add(provider)

        self.dependencies = {
            path: tuple(provider for provider in imports.values() if provider is not None)
            for path, imports in self.edges.items()
        }
        self.registration_paths = graph_closure(
            (path for path, imports in self.edges.items()
             if "bun:test" in imports or self.facts[path]["dynamic"]
             or any(provider is None and self.local_specifier(name)
                    and (SOURCE.search(name) or not posixpath.splitext(name)[1])
                    for name, provider in imports.items())),
            self.parents,
        )

    @staticmethod
    def package_name(specifier):
        return "/".join(specifier.split("/")[:2]) if specifier.startswith("@") else specifier.partition("/")[0]

    def reachable(self, target):
        return graph_closure(self.roots.get(target, ()), self.dependencies)

    def local_specifier(self, specifier):
        return not specifier or specifier.startswith(("./", "../")) or self.package_name(specifier) in self.packages

    def unresolved_evidence(self, path):
        return tuple((source, self.stamps[source]) for source in sorted(graph_closure((path,), self.dependencies)))

    def terminal(self, path, name, visiting=frozenset()):
        key = path, name
        if key in self.bindings:
            return self.bindings[key]
        if key in visiting or path not in self.facts or name == "*":
            return None
        info = self.facts[path]
        explicit = [(local, specifier) for exported, local, specifier in info["exported"] if exported == name]
        if len(explicit) == 1:
            local, specifier = explicit[0]
            if specifier is None:
                aliases = set()
                while local in info["localAliases"] and local not in aliases:
                    aliases.add(local)
                    local = info["localAliases"][local]
                if local in info["imported"]:
                    specifier, local = info["imported"][local]
            if specifier is None:
                result = None if local in info["opaque"] else (path, local)
            else:
                result = self.terminal(self.edges[path].get(specifier), local, visiting | {key})
        elif not explicit and name != "default":
            candidates = {
                self.terminal(self.edges[path].get(specifier), name, visiting | {key})
                for exported, _, specifier in info["exported"] if exported == "*"
            } - {()}
            result = next(iter(candidates)) if len(candidates) == 1 else (None if candidates else ())
        else:
            result = None if explicit else ()
        if result is not None:
            self.bindings[key] = result
        return result


def compare_imported_rows(path, target, revisions, problems):
    def collect(source, targets, revision, seen=frozenset()):
        modules, parsed, default, previous = revision
        rows = defaultdict(list)
        evidence = []
        for specifier, name in targets:
            provider = modules.edges.get(source, {}).get(specifier)
            if provider is None and not modules.local_specifier(specifier):
                continue
            terminal = modules.terminal(provider, name)
            if terminal:
                evidence.append(terminal)
                if terminal not in seen:
                    for identity, values in envelope(terminal, revision, seen | {terminal}, evidence).items():
                        rows[identity].extend(values)
                else:
                    evidence.append(None)
            elif provider in modules.registration_paths or provider is None:
                evidence.append(None)
                if provider is not None:
                    evidence.append(modules.unresolved_evidence(provider))
        return rows, evidence

    def envelope(binding, revision, seen, evidence):
        _, parsed, default, previous = revision
        source, owner = binding
        data = parsed.get(source, {})
        rows = defaultdict(list)
        registration_calls = data.get("calls", ())
        family_counts = Counter(fixture_family(source, call) for call in registration_calls)
        for call, value in effective(registration_calls, default, target, previous=previous):
            occurrences = call["routeOwners"].count(owner)
            if not occurrences:
                continue
            family = fixture_family(source, call)
            grant = fixture_site_bound(call, family, _FIXTURE_HOOK_BOUNDS.get(family), family_counts)
            if grant is not None and call["literal"] is not None and 0 < call["literal"] <= grant:
                continue
            identity = call["kind"], tuple(json.loads(call["key"])[:-1])
            limit = value if call["resolved"] is None else call["resolved"]
            rows[identity].extend([limit] * occurrences)
        for call in data.get("importedCalls", ()):
            occurrences = call["owners"].count(owner)
            if occurrences:
                nested, route = collect(source, call["targets"], revision, seen)
                evidence.extend(route)
                for identity, values in nested.items():
                    rows[identity].extend(values * occurrences)
        return rows

    def sites(revision):
        _, parsed, _, _ = revision
        for call in parsed.get(path, {}).get("importedCalls", ()):
            rows, evidence = collect(path, call["targets"], revision)
            if not evidence:
                continue
            scopes = [suite_keys(tuple(map(tuple, scope)))[1] for scope in call["scopes"]]
            locator = tuple(scopes) or tuple(dict.fromkeys(call["owners"]))
            yield (locator, call["name"] or call["expression"]), ({
                identity: sorted(values) for identity, values in rows.items()
            }, evidence, call)

    def direct_rows(revision, previous):
        _, parsed, default = revision
        direct = defaultdict(list)
        for row, value in effective(parsed.get(path, {}).get("calls", ()), default, target, previous=previous):
            if row["kind"] not in ("row", "hook") or row["table"] or row["registrationContext"] is not None:
                continue
            for scope in caller_occurrences(row):
                native = row["resolved"]
                direct[row["kind"], suite_keys(scope)[1], row["registrationName"]].append(value if native is None else native)
        return direct

    def take_direct_limits(direct, kind, scopes, names, count):
        keys = dict.fromkeys((kind, scope, name) for scope in scopes for name in names)
        buckets = [direct[key] for key in keys if key in direct]
        limits = [value for bucket in buckets for value in bucket]
        for bucket in buckets:
            used = min(count, len(bucket))
            del bucket[:used]
            count -= used
        return limits

    def signature(entry):
        rows, evidence, call = entry
        return rows, evidence, call["evidence"], call["targets"]

    before, after = revisions
    prior = defaultdict(list)
    prior_direct, current_direct = direct_rows(before, True), direct_rows(after, False)
    for key, limits in prior_direct.items():
        prior_direct[key] = list((Counter(limits) - Counter(current_direct.get(key, ()))).elements())
    for key, entry in sites((*before, True)):
        prior[key].append(entry)
    pending = []
    for key, entry in sites((*after, False)):
        matches = prior[key]
        retained = next((index for index, previous in enumerate(matches) if signature(previous) == signature(entry)), None)
        if retained is None:
            pending.append((key, entry))
        else:
            matches.pop(retained)
    for key, (rows, evidence, call) in pending:
        possibilities = tuple(prior[key])
        if possibilities:
            prior[key].pop(0)
        scopes = tuple(suite_keys(tuple(map(tuple, scope)))[1] for scope in call["scopes"])
        bindings = ", ".join(
            f"{name} from {specifier or '<computed module>'!r}" for specifier, name in call["targets"]
        )
        where = f"{path}:{call['line']}: Bun callback {call['expression']} ({bindings})"
        if None in evidence or any(None in old_route for _, old_route, _ in possibilities):
            problems.append(f"{where}: UNKNOWN: cannot bound the changed imported callback")
            continue
        for (kind, identity), limits in rows.items():
            matched_direct = take_direct_limits(prior_direct, kind, scopes, {None, identity[-1], call["name"]}, len(limits))
            matched_imports = [old_rows.get((kind, identity), ()) for old_rows, _, _ in possibilities]
            allowed = matched_direct + [min(values or [before[2]]) for values in matched_imports]
            matched_count = len(matched_direct) + min(map(len, matched_imports), default=0)
            new_occurrences = len(limits) - matched_count
            ceiling = min(allowed, default=before[2])
            value = max(limits)
            if new_occurrences > 0 and limits[new_occurrences - 1] > before[2]:
                ceiling, value = before[2], limits[new_occurrences - 1]
            if value > ceiling:
                label = json.dumps(identity, ensure_ascii=False)
                problems.append(f"{where}: {kind} {label} timeout rose from {ceiling} to {value} ms")


def prepare_runtime_modules(base, compiler, file_commands, before, after, changed):
    old_files, old_text, old_exports = before
    head_files, head_text, head_exports = after
    observed = {}

    def parse_facts(texts):
        missing = {path: [path, text] for path, text in texts.items() if (path, text) not in observed}
        for path, info in parse_sources(missing, compiler, module_facts=True).items():
            observed[path, texts[path]] = info
        return {path: observed[path, text] for path, text in texts.items()}

    def read_head(paths):
        head_text.update({path: Path(path).read_text() for path in paths - head_text.keys() if Path(path).is_file()})
        return {path: head_text[path] for path in paths if path in head_text}

    def read_old(paths):
        missing = paths - old_text.keys()
        old_text.update(read_head((missing & head_files) - changed))
        old_text.update(git_files(base, missing - old_text.keys()))
        return {path: old_text[path] for path in paths}

    old_roots, head_roots = {}, {}
    old_sources = {path for path in old_files if SOURCE.search(path)}
    head_sources = {path for path in head_files if SOURCE.search(path)}
    for target, directory, words, old_dir, old_words, _, _, members, old_preloads, head_preloads in file_commands:
        old_roots[target] = (old_sources & set(old_preloads)) | {
            path for path in members & old_sources if applies(path, old_dir, old_words)
        }
        head_roots[target] = (head_sources & set(head_preloads)) | {
            path for path in members & head_sources if applies(path, directory, words)
        }
    old_modules = RuntimeModules(old_roots, old_sources, old_exports, read_old, parse_facts)
    head_modules = RuntimeModules(head_roots, head_sources, head_exports, read_head, parse_facts)
    graph_paths = old_modules.facts.keys() | head_modules.facts.keys()
    modified = graph_paths & changed
    modified.update(path for path in graph_paths if old_modules.edges.get(path) != head_modules.edges.get(path))
    impacted = graph_closure(modified, old_modules.parents) | graph_closure(modified, head_modules.parents)
    affected = {}
    selected = set()
    for target in head_roots:
        reachable = old_modules.reachable(target) | head_modules.reachable(target)
        if not reachable & impacted:
            continue
        affected[target] = reachable & impacted
        selected.update(reachable)
    if selected:
        read_old(selected & old_sources)
        read_head(selected & head_sources)
    return old_modules, head_modules, affected, selected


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


def effective(calls, command_default, target, *, previous):
    timeout = command_default
    for call in calls:
        bound = call.get("map", {}).get(target) if call.get("map") is not None else call["literal"]
        if bound is None and previous:
            bound = call.get("resolved")
        if call["kind"] == "default" and bound is not None:
            timeout = bound
        yield call, timeout if bound is None else bound


def caller_occurrences(call):
    return Counter(tuple(tuple(part) for part in scope) for scope in call.get("callerSites", ()))


def suite_keys(scope):
    return (
        ("position", tuple(position for _, position, _ in scope)),
        ("title", tuple((title, ordinal) for title, _, ordinal in scope)),
        ("titled position", tuple((title, position) for title, position, _ in scope)),
    )


def title_occurrences(scopes):
    titles = Counter()
    for scope, count in scopes.items():
        _, title, _ = suite_keys(scope)
        titles[title] += count
    return titles


def new_unresolved_suites(before, after):
    def occurrences(sites):
        return Counter(
            (tuple(map(tuple, scope)), expression, evidence, unbounded)
            for scope, expression, evidence, unbounded in sites
        )

    old_sites, new_sites = map(occurrences, (before, after))
    old_titles, new_titles = (
        Counter((suite_keys(scope)[1], expression, evidence, unbounded)
                for scope, expression, evidence, unbounded in sites.elements())
        for sites in (old_sites, new_sites)
    )
    old_expressions = {(suite_keys(scope)[1], expression) for scope, expression, _, _ in old_sites}
    added_titles = new_titles - old_titles
    suites = defaultdict(list)
    for scope, expression, evidence, unbounded in new_sites - old_sites:
        position, title, titled_position = suite_keys(scope)
        changed_selection = (
            (title, expression) in old_expressions
            and (title, expression, evidence, unbounded) not in old_titles
        )
        keys = (position, title) if (title, expression, evidence, unbounded) in added_titles else (titled_position,)
        for key in keys:
            suites[key].append((scope, expression, unbounded, changed_selection, evidence))
    return suites


def unresolved_ceiling(call, scopes, selections, unlocated, prior, before_map, previous):
    name = call.get("registrationName")
    ceiling = previous
    cause = None
    for item, selection in selections:
        if name is not None and item.get("registrationName") not in (name, None):
            continue
        value = before_map[site(item)]
        if value < ceiling:
            ceiling, cause = value, selection
    if unlocated is not None and not scopes:
        # A changed opaque selector can have no proven edge to any of the rows it
        # could register. Use the lower compatible prior limit in that case.
        values = [
            before_map[site(item)]
            for item in prior
            if item["kind"] == "row" and (name is None or item.get("registrationName") in (name, None))
        ]
        if values and min(values) < ceiling:
            ceiling, cause = min(values), unlocated
    return ceiling, cause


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


def compare_sources(
    path, prior, current, commands, caps, problems, *, table_bounds=None, unresolved_sites=((), ()),
):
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
    current_records = {site(item): item for item in current}
    suites_with_new_unresolved_calls = new_unresolved_suites(*unresolved_sites)
    prior_suites = defaultdict(list)
    for key, item in records.items():
        retained = title_occurrences(caller_occurrences(current_records.get(key, {})))
        for scope, count in caller_occurrences(item).items():
            position, title, titled_position = suite_keys(scope)
            prior_suites[item["kind"], title].append(item)
            if count > retained[title]:
                prior_suites[item["kind"], position].append(item)
                prior_suites[item["kind"], titled_position].append(item)
    prior_rows_at_unresolved_sites = [
        (item, selection)
        for suite, selections in suites_with_new_unresolved_calls.items()
        for item in prior_suites.get(("row", suite), ())
        for selection in selections
    ]
    unlocated = next((
        selection
        for selections in suites_with_new_unresolved_calls.values()
        for selection in selections
        if selection[2] and selection[3] and selection[4] != "[]"
    ), None)
    families = [fixture_family(path, call) for call in current]
    family_counts = Counter(families)
    for call, family in zip(current, families, strict=True):
        where = f"{path}:{call['line']}: Bun {call['kind']} {call['key']}"
        key = site(call)
        old = records.get(key)
        fixture_limit = _FIXTURE_HOOK_BOUNDS.get(family)
        if old and call["kind"] in ("hook", "row") and (
            old.get("registrationContext") != call.get("registrationContext")
            or (fixture_limit is not None and old.get("suitePlacement") != call.get("suitePlacement"))
            or old.get("directStatement") != call.get("directStatement")
        ):
            old = None
        scopes = caller_occurrences(call)
        prior_scopes = caller_occurrences(old or {})
        added_scopes = scopes - prior_scopes
        added_titles = title_occurrences(scopes) - title_occurrences(prior_scopes)
        new_unknown = call.get("unknownCaller") and not (old and old.get("unknownCaller"))
        name = call.get("registrationName")
        bound = call["literal"]
        fixture_bound = fixture_site_bound(call, family, fixture_limit, family_counts)
        if fixture_bound is not None and (bound is None or not 0 < bound < 2**32):
            operand = call["raw"] if call["raw"] is not None else "no timeout"
            problems.append(f"{where}: fixture timeout must be a positive integer literal, got {operand}")
            continue
        certified_table = (
            table_bounds.get(tuple(json.loads(call["key"])))
            if table_bounds and call["table"] and bound is not None
            and call.get("registrationContext") is None else None
        )
        if call["raw"] is not None and call.get("map") is None and (bound is None or not 0 < bound < 2**32):
            # Introducing change: a pre-existing opaque legacy registration can neither be
            # copied nor edited. New or changed declarations must be reviewable literals.
            changed_site = added_titles or any(
                name is None or item.get("registrationName") in (name, None)
                for scope in added_scopes
                for item in prior_suites.get((call["kind"], suite_keys(scope)[2]), ())
            )
            if (not old or old["raw"] != call["raw"] or old.get("resolved") != call.get("resolved")
                    or changed_site or new_unknown):
                problems.append(f"{where}: timeout must be a positive integer literal, got {call['raw']}")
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
            previous = before_map[key] if old else after
            scope_detail = ""
            unknown_detail = ""
            if fixture_bound is not None:
                previous = min(previous, fixture_bound) if old else fixture_bound
            elif certified_table is not None:
                previous = certified_table
            else:
                if new_unknown or fixture_limit is not None:
                    previous = min(previous, after, DEFAULT_MS)
                if call["kind"] == "row" and call.get("unknownCaller"):
                    ceiling, selection = unresolved_ceiling(
                        call, scopes, prior_rows_at_unresolved_sites, unlocated, prior, before_map, previous,
                    )
                    if value > ceiling and selection is not None:
                        previous = ceiling
                        scope, expression, unbounded, changed_selection, _ = selection
                        titles = [title for title, _, _ in scope]
                        scope_detail = f" in suite {json.dumps(titles, ensure_ascii=False)}"
                        if unbounded and changed_selection:
                            unknown_detail = f"UNKNOWN: cannot bound callback {expression}; "
                for scope in sorted(added_scopes):
                    position, title, titled_position = suite_keys(scope)
                    new_title = title in added_titles
                    prior_bounds = (
                        before_map[site(item)]
                        for suite in (title, position if new_title else titled_position)
                        for item in prior_suites[call["kind"], suite]
                        if name is None or item.get("registrationName") in (name, None)
                    )
                    default = after if new_title else previous
                    ceiling = min([default, *prior_bounds])
                    if value > ceiling and ceiling <= previous:
                        previous = ceiling
                        titles = [title for title, _, _ in scope]
                        scope_detail = f" in suite {json.dumps(titles, ensure_ascii=False)}"
                        if any(
                            [title for title, _, _ in earlier] == titles
                            and suite_keys(earlier)[1] != title
                            for earlier in prior_scopes
                        ):
                            scope_detail += " with ambiguous suite identity"
            allowed = (
                max(caps.get((target, *call["id"]), [0]))
                if call["kind"] == "row" and call.get("registrationContext") is None and not call.get("unknownCaller")
                else 0
            )
            legacy = old and old.get("resolved", old["literal"]) == value
            # A table's template is not a JUnit case ID. Its existing source site
            # may retain the prior native bound; JUnit enforces listed rows only.
            old_table = old and old["table"] and call["table"]
            unlisted = call["kind"] == "row" and value > allowed and not (legacy or old_table or certified_table is not None)
            if value > previous or (bound is not None and value > MAX_MS and (call["kind"] == "default" or unlisted)):
                problems.append(f"{where}: {unknown_detail}timeout rose from {previous} to {value} ms or is not listed{scope_detail}")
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
        runtime = any(SOURCE.search(path) for path in changed) or old_exports != head_exports
        compiler = timeout_compiler() if inputs or runtime else None
        if runtime:
            old_runtime, head_runtime = old.copy(), head.copy()
            old_modules, head_modules, affected, selected = prepare_runtime_modules(
                base, compiler, file_commands, (old_files, old_runtime, old_exports),
                (head_files, head_runtime, head_exports), changed,
            )
            old_runtime = {path: old_runtime[path] for path in selected & old_runtime.keys()}
            head_runtime = {path: head_runtime[path] for path in selected & head_runtime.keys()}
            module_inputs, module_before, module_after = syntax_inputs(
                old_files, old_runtime, head_runtime, module_sources=selected,
            )
            inputs.update(module_inputs)
        scanned = parse_sources(inputs, compiler)
        caps = read_caps(head.get(str(EXCEPTIONS), ""), current_commands)
        by_file = defaultdict(list)
        if introduced:
            for target, path, *parts in caps:
                by_file[path].append((target, (path, *parts)))
        old_bounds = {} if introduced else bootstrap_bounds(base)
        old_tables = bootstrap_table_bounds(base, old, graph, head, adopted=str(EXCEPTIONS) in old_files)
        for path, source in before_ids.items():
            apply_bootstrap_bounds(path, scanned[source]["calls"], old_bounds)
        if runtime:
            for path, source in module_before.items():
                apply_bootstrap_bounds(path, scanned[source]["calls"], old_bounds)
            old_runtime_data = {path: scanned[key] for path, key in module_before.items()}
            head_runtime_data = {path: scanned[key] for path, key in module_after.items()}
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
            if runtime:
                for path in affected.get(target, ()):
                    compare_imported_rows(path, target, (
                        (old_modules, old_runtime_data, old_limit),
                        (head_modules, head_runtime_data, new_limit),
                    ), problems)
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
            compare_sources(
                path, prior["calls"], current["calls"], sorted(comparisons), caps, problems,
                table_bounds=old_tables.get(path),
                unresolved_sites=(prior.get("unresolvedSites", ()), current.get("unresolvedSites", ())),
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

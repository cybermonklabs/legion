"""Compare native Bun timeouts with the trusted change base and the case cap list."""

import ast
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
from itertools import islice
from pathlib import Path, PurePosixPath

from bazel_patterns import manifest_of, path_of
from casecap.graph import EXCEPTIONS, read_rows

DEFAULT_MS = 5_000
MAX_MS = 60_000
ONE_TEST = re.compile(r"bun[ \t]+test(?:[ \t]+[^\s;&|<>()`$'\"\\]+)*")
BLACKHOLE = "bash e2e/__tests__/with-blackhole-network.sh "
SOURCE = re.compile(r"\.[cm]?[jt]sx?$")
CHECKER = Path(__file__).resolve().parent
# The flags a capped Bun run refuses (bazel/bun/case-timeout.sh refuses the same ones).
FLAGS = frozenset(("--retry", "--rerun-each", "--reporter", "--reporter-outfile", "--dots", "--test-worker", "--config", "-c", "--cwd", "--"))
# The flags of pinned Bun 1.4.4's `bun test`: those its `bun test --help` lists and those of `bun run --help` that
# it also reads. bun_timeouts_test holds these tables to the pinned Bun's help, and the lists of
# bazel/bun/case-timeout.sh to these tables. VALUE_FLAGS take the next word, whatever it is, as their value
# where no `=` gives one, so `-t --timeout=60000` gives -t that value. The help shows `=<val>` after the flags of
# VALUE_FLAGS and EQUALS_FLAGS alike, so bun_flag_probe_test runs the pinned Bun on each flag: each flag of
# VALUE_FLAGS with a next word that starts with `-`, and the flags whose value Bun checks also with a value of their
# kind. It fails where a flag takes the next word or leaves it as its table does not say: move each such flag, or
# change how both readers take that word.
PRELOAD_FLAGS = frozenset(("--preload", "-r", "--require", "--import"))
VALUE_FLAGS = PRELOAD_FLAGS | frozenset((
    "--conditions", "--console-depth", "--coverage-dir", "--coverage-reporter", "--cpu-prof-dir",
    "--cpu-prof-interval", "--cpu-prof-name", "--cron-period", "--cron-title", "--cwd", "-d", "--define",
    "--disable-warning", "--dns-result-order", "--drop", "-e", "--env-file", "--eval", "--extension-order",
    "--feature", "--fetch-preconnect", "--heap-prof-dir", "--heap-prof-interval", "--heap-prof-name", "--install",
    "--jsx-factory", "--jsx-fragment", "--jsx-import-source", "--jsx-runtime", "-l", "--loader", "--main-fields",
    "--max-concurrency", "--max-http-header-size", "-p", "--parallel-delay", "--path-ignore-patterns", "--port",
    "--print", "--redirect-warnings", "--reporter", "--reporter-outfile", "--rerun-each", "--retry", "--seed",
    "--shard", "-t", "--test-name-pattern", "--timeout", "--timings", "--title", "--tsconfig-override",
    "--unhandled-rejections", "--user-agent", "--watch-kill-signal",
))
# EQUALS_FLAGS take a value only after `=`: the word after one of them alone is a path or a filter.
EQUALS_FLAGS = frozenset(("--bail", "-c", "--changed", "--config", "--inspect", "--inspect-brk", "--inspect-wait", "--parallel"))
# PLAIN_FLAGS take no value: Bun exits 1 where `=` gives one a value.
PLAIN_FLAGS = frozenset((
    "--check", "--concurrent", "--coverage", "--cpu-prof", "--cpu-prof-md", "--dots", "--experimental-http2-fetch",
    "--experimental-http3-fetch", "--experimental-stream-iter", "--expose-gc", "-h", "--heap-prof",
    "--heap-prof-md", "--help", "--hot", "-i", "--if-present", "--ignore-dce-annotations",
    "--insecure-http-parser", "--interactive", "--isolate", "--jsx-side-effects", "--no-addons",
    "--no-clear-screen", "--no-deprecation", "--no-env-file", "--no-ffi-cc", "--no-install", "--no-isolate",
    "--no-macros", "--no-orphans", "--no-warnings", "--only", "--only-failures", "--pass-with-no-tests",
    "--pending-deprecation", "--prefer-latest", "--prefer-offline", "--preserve-symlinks",
    "--preserve-symlinks-main", "--randomize", "--redis-preconnect", "--smol", "--sql-preconnect", "--test-worker",
    "--throw-deprecation", "--tls-max-v1.2", "--tls-max-v1.3", "--tls-min-v1.0", "--tls-min-v1.1",
    "--tls-min-v1.2", "--tls-min-v1.3", "--todo", "--trace-deprecation", "--trace-warnings", "-u",
    "--update-snapshots", "--update-timings", "--use-bundled-ca", "--use-openssl-ca", "--use-system-ca", "--watch",
    "--zero-fill-buffers",
))
# A word that starts with `-` and that none of these tables holds, or a PLAIN_FLAGS flag given `=`, is one these
# readers do not read (bun_words): a flag Bun 1.4.4's `bun test` does not read, such as `bun run`'s --filter,
# which Bun passes over or refuses, or short flags written as one word, such as `-ut` or `-tname`, which Bun
# reads as -u and -t with a value. A capped run refuses it, here (command_timeout) and in case-timeout.sh, and
# files_run does not judge a command that gives one (Unjudged).
# UNREAD_FLAGS pick the files Bun runs in a way files_run does not read: --shard and --changed run some of
# them, --cwd moves the directory that the words are read from, and -h, --help and --test-worker run none.
UNREAD_FLAGS = frozenset(("--shard", "--changed", "--cwd", "--test-worker", "-h", "--help"))
_CHECK_PATH = "bazel/casecap/bun_timeouts.py"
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


class Unjudged(ValueError):
    """files_run cannot tell which files a Bun command runs; the message says why."""


def bun_words(words):
    """Bun 1.4.4's reading of the words of a `bun test` command, in order: ("flag", flag, value, taken) for
    each flag of VALUE_FLAGS, EQUALS_FLAGS or PLAIN_FLAGS, with its value, None where it has none, and the
    words it takes; ("word", word, None, (word,)) for each word that is no flag and no flag's value, a path
    or a filter; and ("unknown", word, None, (word,)) for each word that starts with `-` and that no table
    holds, or that gives a PLAIN_FLAGS flag a value after `=`. `-` alone is a filter, and so is each word
    after `--`."""
    read = []
    args = iter(words)
    for word in args:
        flag, equals, value = word.partition("=")
        if word == "-" or not word.startswith("-"):
            read.append(("word", word, None, (word,)))
        elif word == "--":
            read.append(("flag", word, None, (word,)))
            read += [("word", after, None, (after,)) for after in args]
        elif flag in VALUE_FLAGS and not equals:
            taken = (word, *islice(args, 1))
            read.append(("flag", flag, taken[1] if len(taken) == 2 else None, taken))
        elif flag in VALUE_FLAGS or flag in EQUALS_FLAGS or flag in PLAIN_FLAGS and not equals:
            read.append(("flag", flag, value if equals else None, (word,)))
        else:
            read.append(("unknown", word, None, (word,)))
    return read


def command_timeout(words, *, enforce=True):
    """The --timeout of a Bun command (bun_words), or DEFAULT_MS where it gives none. Where enforce, as for a
    capped run, it refuses what bazel/bun/case-timeout.sh refuses: a flag of FLAGS, a word these readers do
    not read, a flag of VALUE_FLAGS with no word left to take, and a --timeout above MAX_MS."""
    timeout = DEFAULT_MS
    for kind, flag, value, _ in bun_words(words):
        if kind == "unknown" and enforce:
            raise ValueError(f"{flag} is no flag that Bun 1.4.4's bun test reads, so a capped Bun run refuses it")
        if kind != "flag":
            continue
        if flag in FLAGS and enforce:
            raise ValueError(f"{flag} is not allowed in a capped Bun run")
        if flag in VALUE_FLAGS and value is None and enforce:
            raise ValueError(f"{flag} requires a value")
        if flag == "--timeout":
            value = value or ""
            if not re.fullmatch(r"[1-9][0-9]{0,9}", value) or int(value) >= 2**32:
                raise ValueError(f"--timeout must be a positive integer literal, got {value!r}")
            if enforce and int(value) > MAX_MS:
                raise ValueError(f"--timeout exceeds {MAX_MS} ms: {value}")
            timeout = int(value)
    return timeout


def track_words(words):
    """Bun's paths, path ignores, and preloads (bun_words), not the values of other flags. A word these
    readers do not read is passed over, as Bun 1.4.4 passes over a long flag that it does not read."""
    includes, excludes, preloads = [], [], []
    for kind, flag, value, _ in bun_words(words):
        if kind == "word":
            includes.append(flag.lstrip("./"))
        elif flag == "--path-ignore-patterns" and value is not None:
            excludes.append(value)
        elif flag in PRELOAD_FLAGS and value is not None:
            preloads.append(value)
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


def parse_sources(sources, compiler):
    if not sources:
        return {}
    raw = subprocess.check_output(
        ["node", str(CHECKER / "bun-timeout-ast.cjs"), str(compiler)],
        input=json.dumps(sources), text=True,
    )
    return json.loads(raw)


HELPER_SUFFIXES = (".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs")
INHERIT = {"inherit": True}
UNREAD = {"opaque": "an argument after a spread", "resolved": None, "rawText": None}


def helper_module(path, specifier, tracked, exports):
    """The tracked source file that `specifier`, imported by the file at `path`, names: a relative path,
    with or without its extension or as a directory's index, a `.js` name standing for its `.ts` source,
    or an export of a workspace package (workspace_exports). None for any other module."""
    if specifier.startswith(("./", "../")) or specifier in (".", ".."):
        stem = posixpath.normpath(posixpath.join(posixpath.dirname(path), specifier))
        names = [stem, re.sub(r"\.([cm]?)js(x?)$", r".\1ts\2", stem)]
        names += [stem + suffix for suffix in HELPER_SUFFIXES]
        names += [f"{stem}/index{suffix}" for suffix in HELPER_SUFFIXES]
    else:
        names = [exports.get(specifier)]
    return next((name for name in names if name in tracked and SOURCE.search(name)), None)


def helper_argument(arguments, index):
    """The argument that a call gives a helper's parameter at index, as bun-timeout-ast.cjs reads it, or
    None where the call gives none. Where a spread comes first, which argument that is is unknown."""
    if any("spread" in argument for argument in arguments[:index + 1]):
        return {"raw": "...", "guard": UNREAD}
    return arguments[index] if index < len(arguments) else None


def bound_part(part, arguments):
    """A part of the name of a helper's case (its title, or the title of a describe around it) for a call
    with these arguments: a parameter takes the call's argument."""
    if "param" not in part:
        return part
    argument = helper_argument(arguments, part["param"])
    if argument is None:
        return {"text": "undefined"}
    if "param" in argument:
        return {"param": argument["param"]}
    if "title" in argument:
        return {"literal": argument["title"]}
    return {"text": argument["raw"]}


def bound_guard(guard, arguments, defaults):
    """The guard of a helper's case for a call with these arguments. A parameter takes the call's
    argument, or its default where the call gives none or gives undefined; `fallback` is the guard where
    that is undefined too, as a parameter of an inner helper whose default then applies."""
    if "param" not in guard:
        return guard
    index = guard["param"]
    default = defaults[index] if index < len(defaults) else None
    fallback = default if default and "inherit" not in default else guard.get("fallback", INHERIT)
    argument = helper_argument(arguments, index)
    if argument is None:
        return fallback
    if "param" in argument:
        return {"param": argument["param"], "fallback": fallback}
    view = argument["guard"] if "guard" in argument else {
        "opaque": json.dumps(argument["title"], ensure_ascii=False), "resolved": None, "rawText": None}
    if "param" in view:
        return {"param": view["param"], "fallback": INHERIT}
    return fallback if "inherit" in view else view


def compact(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":"))


def helper_case(path, site, row, defaults):
    """The row that a helper call (site) registers in the file at path, as the scan reads a row written
    there: the describe path around the call, the helper's describe path and title for the call's
    arguments, and the guard the helper gives it (bound_guard). A guard the helper fixes, a literal or a
    constant, is that number at the call; a number the call passes is a literal; anything else is one
    this scan cannot read, which only an unchanged call may keep."""
    arguments = site["args"]
    parts = [*(bound_part(part, arguments) for part in row["scopes"]), bound_part(row["title"], arguments)]
    guard = bound_guard(row["guard"], arguments, defaults)
    if "param" in guard:
        guard = UNREAD
    labels = [*site["scopes"], *(part.get("literal", part.get("text", "")) for part in parts)]
    value = guard.get("value")
    raw = None if "inherit" in guard else guard.get("raw", guard.get("opaque")) or "?"
    case = {
        "kind": "row",
        "table": False,
        "computed": site["computed"] or any("literal" not in part for part in parts),
        "identity": labels,
        "id": [path, *labels],
        "raw": raw,
        "literal": value,
        "resolved": value if value is not None else guard.get("resolved"),
        "preloadMode": None,
        "map": None,
        "line": site["line"],
        "order": site["order"],
        "helper": list(row["index"]),
        "rawText": guard.get("rawText"),
        "plain": site["plain"],
    }
    case["text"] = hashlib.sha256(
        compact([site["text"], case["helper"], labels, raw, value, case["rawText"]]).encode()).hexdigest()
    return case


def with_helper_cases(answer, cases):
    """A copy of a scanned answer with the rows its helper calls register (helper_case) among its calls, in
    the order of the source. Each row of a describe path and title that a helper call registers too is
    numbered again in that order, as Bun numbers the cases of one name."""
    if not cases:
        return answer
    pending = sorted(cases, key=lambda case: (case["order"], case["helper"]))
    merged, at = [], 0
    for call in answer["calls"]:
        while at < len(pending) and pending[at]["order"] < call["order"]:
            merged.append(dict(pending[at]))
            at += 1
        merged.append(dict(call))
    merged += [dict(case) for case in pending[at:]]
    shared = {compact(["row", *case["identity"]]) for case in cases}
    counts = defaultdict(int)
    for call in merged:
        identity = call.pop("identity") if "identity" in call else json.loads(call["key"])[:-1]
        tag = compact([call["kind"], *identity])
        if tag in shared:
            counts[tag] += 1
            call["key"] = compact([*identity, counts[tag]])
    return {
        **answer,
        "calls": merged,
        "computedNames": answer.get("computedNames") or any(case["computed"] for case in cases),
        "staticRows": [*answer.get("staticRows", ()), *(case["id"] for case in cases if not case["computed"])],
    }


class HelperCases:
    """The rows that calls of helpers register. A helper is a function, declared or bound to a const, whose
    body registers Bun cases (bun-timeout-ast.cjs); a call of one at the top of a file or in a describe
    callback registers those cases where it is called, with the guard the helper gives them. So each such
    row is compared where it is called, as a row written there is. A helper may be in the same file or in
    one that the file imports (helper_module), directly or through re-exports, and may call other helpers;
    the files that hold them are read at the side (base or head) of the call even where nothing else reads
    them. A call of a function this scan does not find, in a file it cannot read or of a shape it does
    not take (a method, a function that a call returns), registers nothing here."""

    def __init__(self, scanned, before_ids, after_ids, contexts, fetch, parse, changed=frozenset()):
        self.contexts, self.changed, self.modules = contexts, changed, {}
        self.sides = {"base": before_ids, "head": after_ids}
        self.answers = {(side, path): scanned[key] for side, ids in self.sides.items() for path, key in ids.items()}
        read = set()
        for _ in range(64):
            self.missing = set()
            self.reach()
            wanted = self.missing - read
            if not wanted:
                break
            read |= wanted
            self.read(wanted, fetch, parse)
        else:
            raise ValueError("UNKNOWN: the helpers that register Bun cases import each other more than 64 files deep")
        self.templates = {}
        self.cases = {(side, path): self.site_cases(side, path) for side, ids in self.sides.items() for path in ids}
        self.scanned, self.before, self.after = dict(scanned), dict(before_ids), dict(after_ids)
        for path in before_ids.keys() | after_ids.keys():
            keys = {side: self.sides[side].get(path) for side in self.sides}
            linked = {
                side: with_helper_cases(scanned[key], self.cases[(side, path)])
                for side, key in keys.items() if key is not None
            }
            if keys["base"] is not None and keys["base"] == keys["head"] and linked["base"] != linked["head"]:
                keys = {side: f"linked-{side}:{path}" for side in self.sides}
                self.before[path], self.after[path] = keys["base"], keys["head"]
            for side, answer in linked.items():
                self.scanned[keys[side]] = answer

    def reach(self):
        """Look up every helper that a call at the top of a file calls, directly or through other helpers,
        and every helper a changed file exports; self.missing then holds the files not read yet."""
        found = []
        for (side, path), answer in list(self.answers.items()):
            if self.sides[side].get(path) is None:
                continue
            helpers = answer.get("helpers") or {}
            refs = [site["callee"] for site in helpers.get("sites", ())]
            if path in self.changed:
                refs += helpers.get("exports", {}).values()
            found += [(side, self.function(side, path, ref)) for ref in refs]
        seen = set()
        while found:
            side, helper = found.pop()
            if helper is None or (side, *helper[:2]) in seen:
                continue
            seen.add((side, *helper[:2]))
            found += [(side, self.function(side, helper[0], registration["callee"]))
                      for registration in helper[2]["registrations"] if registration["kind"] == "call"]

    def module(self, side, path, specifier):
        place = (side, path, specifier)
        if place not in self.modules:
            self.modules[place] = helper_module(path, specifier, *self.contexts[side])
        return self.modules[place]

    def read(self, wanted, fetch, parse):
        texts = {side: fetch(side, {path for other, path in wanted if other == side}) for side in self.sides}
        inputs, keys = {}, {}
        for side, path in wanted:
            text = texts[side].get(path)
            if text is None:
                continue
            twin = texts["head" if side == "base" else "base"].get(path)
            keys[(side, path)] = f"helper:{path}" if twin == text else f"helper-{side}:{path}"
            inputs[keys[(side, path)]] = [path, text]
        found = parse(inputs)
        for place, key in keys.items():
            self.answers[place] = found[key]

    def answer(self, side, path):
        found = self.answers.get((side, path))
        if found is None:
            self.missing.add((side, path))
        return found

    def function(self, side, path, ref, depth=0):
        """(file, name, helper) of the helper that ref names in the file at path, or None."""
        if depth > 64:
            return None
        if "local" in ref:
            answer = self.answer(side, path)
            found = answer and (answer.get("helpers") or {}).get("functions", {}).get(ref["local"])
            return (path, ref["local"], found) if found else None
        module = self.module(side, path, ref["module"])
        return None if module is None else self.export(side, module, ref["name"], depth + 1)

    def export(self, side, path, name, depth):
        answer = self.answer(side, path)
        helpers = (answer or {}).get("helpers") or {}
        if name in helpers.get("exports", {}):
            return self.function(side, path, helpers["exports"][name], depth)
        for star in helpers.get("stars", ()) if name != "default" and depth <= 64 else ():
            module = self.module(side, path, star)
            found = module and self.export(side, module, name, depth + 1)
            if found:
                return found
        return None

    def template(self, side, path, name, helper, stack=()):
        """The rows a helper registers, in its order, with the names and guards its parameters give them.
        A helper that a helper it calls calls again adds no rows the second time."""
        place = (side, path, name)
        if not stack and place in self.templates:
            return self.templates[place]
        rows = []
        for index, registration in enumerate(helper["registrations"]):
            if registration["kind"] == "row":
                rows.append({"index": (index,), "scopes": registration["scopes"], "title": registration["title"],
                             "guard": registration["guard"]})
                continue
            found = self.function(side, path, registration["callee"])
            if found is None or (side, found[0], found[1]) in (*stack, place):
                continue
            arguments, defaults = registration["args"], found[2].get("defaults", [])
            for row in self.template(side, *found, (*stack, place)):
                rows.append({
                    "index": (index, *row["index"]),
                    "scopes": registration["scopes"] + [bound_part(part, arguments) for part in row["scopes"]],
                    "title": bound_part(row["title"], arguments),
                    "guard": bound_guard(row["guard"], arguments, defaults),
                })
        if not stack:
            self.templates[place] = rows
        return rows

    def site_cases(self, side, path):
        cases = []
        for site in (self.answers[(side, path)].get("helpers") or {}).get("sites", ()):
            found = self.function(side, path, site["callee"])
            if found is not None:
                cases += [helper_case(path, site, row, found[2].get("defaults", []))
                          for row in self.template(side, *found)]
        return cases

    def hands_on(self):
        """Whether a changed file gives other files a helper that registers Bun cases, at either side: then
        the rows that its callers register can change with no change to those callers."""
        for (side, path), answer in list(self.answers.items()):
            if path not in self.changed or self.sides[side].get(path) is None:
                continue
            helpers = answer.get("helpers") or {}
            if helpers.get("stars"):
                return True
            for ref in helpers.get("exports", {}).values():
                found = self.function(side, path, ref)
                if found is not None and self.template(side, *found):
                    return True
        return False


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
    return preloaded(rel, preloads) or picked and not ignored(rel, excludes)


def preloaded(rel, preloads):
    """Whether the file at rel (from Bun's working directory) is one of the preload values
    (`--preload`, `-r`, `--require`, `--import`), which Bun loads whatever the ignore patterns
    say. Bun finds a preload by a path that starts with `./`, `../` or `/`: `./setup.ts` is
    setup.ts, and a bare `--preload setup.ts` makes Bun 1.4.4 exit 1 (preload not found)
    before it runs any file."""
    return rel in {posixpath.normpath(preload) for preload in preloads}


def _glob(pattern):
    """(negated, expression) of a Bun glob: `*` and `?` stop at `/`; `**` as a whole segment
    matches any number of directories; `[...]` is one character of a set; `{a,b}` is either text;
    each leading `!` turns the pattern round."""
    negated = False
    while pattern.startswith("!"):
        negated, pattern = not negated, pattern[1:]
    out, depth, at = [], 0, 0
    while at < len(pattern):
        char = pattern[at]
        if pattern.startswith("**", at) and pattern[at - 1:at] in ("", "/") and pattern[at + 2:at + 3] in ("", "/"):
            out.append(".*" if at + 2 == len(pattern) else "(?:.*/)?")
            at += 3
            continue
        if char == "[" and "]" in pattern[at + 2:]:
            end = pattern.index("]", at + 2)
            body = pattern[at + 1:end]
            out.append(f"[^/{body[1:]}]" if body[0] in "!^" else f"[{body}]")
            at = end + 1
            continue
        if char == "\\" and at + 1 < len(pattern):
            at += 1
            out.append(re.escape(pattern[at]))
        elif char == "{":
            out.append("(?:")
            depth += 1
        elif char in "}," and depth:
            out.append(")" if char == "}" else "|")
            depth -= char == "}"
        else:
            out.append({"*": "[^/]*", "?": "[^/]"}.get(char) or re.escape(char))
        at += 1
    return negated, re.compile("".join(out) + ")" * depth)


def ignored(rel, patterns):
    """Whether Bun skips the file at rel (from its working directory) for its
    --path-ignore-patterns: where a pattern, read as a glob (_glob), matches rel or a directory
    above it, as Bun drops a directory it matches with all it holds."""
    parts = rel.split("/")
    heads = ["/".join(parts[:end]) for end in range(1, len(parts) + 1)]
    for pattern in patterns:
        negated, expression = _glob(pattern)
        if any(bool(expression.fullmatch(head)) != negated for head in heads):
            return True
    return False


_BUN_BINARY = "$(rlocationpath @bun//:bun)"
_TEST_NAME = re.compile(r"[._](?:test|spec)\.[cm]?[jt]sx?$")


def path_words(words):
    """(paths, filters, other words) of a Bun command, as Bun 1.4.4 reads its positional words
    (bun_words: those that are no flag and no flag's value). Where one of them starts with `./`,
    `../` or `/`, Bun reads each of them as a path: it runs the one file a path names, whatever its
    name, or the test files its scan of the directory a path names finds (bun_scan), and skips a
    path that names nothing. Where none does, it reads each as a filter and runs the test files its
    scan of its working directory finds whose path from there holds one; `.`, `..` and `-` alone
    are filters. A command that gives a word these readers do not read is not judged (Unjudged)."""
    positional, rest = [], []
    for kind, word, _, taken in bun_words(words):
        if kind == "unknown":
            raise Unjudged(f"{word} is no flag that Bun 1.4.4's bun test reads (bun_words)")
        if kind == "word":
            positional.append(word)
        else:
            rest += taken
    if any(word.startswith(("./", "../", "/")) for word in positional):
        return positional, [], rest
    return [], positional, rest


def bun_scan(files, directory, roots):
    """The files of `files` (paths from the repository root) that Bun 1.4.4 finds where it scans
    each of roots (paths from the repository root, `.` for the root) in turn from its working
    directory `directory`: a root that is one of the files, whatever its name, or else the test
    files of the directory a root names and of each directory below it that the scan walks to.
    The scan walks to no directory named node_modules or whose name starts with `.`, and to no
    directory that Bun has read: it reads its working directory and each directory above it before
    the first scan, and each directory a scan walks to. So a root above the working directory does
    not run the test files of the directory below it that holds the working directory. A root that
    Bun has read is scanned only while no scan has met a file or directory (any entry, one the scan
    passes over too), so `./sub ..` and `./sub .` run the test files of sub alone.

    This tree holds only `files`: a directory is one that holds one of them. Bun's tree also holds
    what they do not, such as a file the target generates, a directory that only such files fill,
    or what an absolute path names. So where a root names none of `files` and no directory that
    holds one, whether Bun's scan of it met an entry is UNKNOWN, and a later root that Bun has read
    is not judged (Unjudged): `./gen .` runs the test files of the working directory where gen does
    not exist and none of them where gen holds a file."""

    def entries(folder):
        prefix = "" if folder == "." else folder + "/"
        return {prefix + path[len(prefix):].split("/")[0] for path in files if path.startswith(prefix)}

    parts = [] if directory == "." else directory.split("/")
    read = {"/".join(parts[:end]) or "." for end in range(len(parts) + 1)}
    found, met, dark = set(), False, None
    for root in roots:
        if root in files:
            found.add(root)
        elif root not in read or not met:
            if root in read and dark is not None:
                raise Unjudged(f"{dark} names no declared file and no directory that holds one, and Bun scans "
                               f"{root} only where no earlier scan met a file or directory")
            read.add(root)
            folders = [root]
            for folder in folders:
                for entry in sorted(entries(folder)):
                    met = True
                    name = entry.rsplit("/", 1)[-1]
                    if entry in files:
                        if _TEST_NAME.search(entry):
                            found.add(entry)
                    elif not (name.startswith(".") or name.lower() == "node_modules" or entry in read):
                        read.add(entry)
                        folders.append(entry)
            if not met:
                dark = dark or root
    return found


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
    """The tracked files the Bun runner `name` runs, read from its command as Bun 1.4.4 reads it
    (command_words, then path_words), or None where the test files of its data count as run
    (bazel/test-inventory.sh).

    A `bun test` command, or `bun run` of a script that is one literal `bun test`, runs the files
    of its srcs and data that its words pick: its preloads; less its ignore patterns (ignored),
    the file that a path names, or the test files that Bun's scan of the directory a path names
    finds, or the test files that its scan of its directory finds whose path holds a filter, or
    all of those where it names neither (bun_scan, over the declared files). A file it names that
    the target does not declare is not in its sandbox, so this target does not run it. Another
    command whose first word is `bun` (a type check, a lint) is no test run: it reads only the
    declared files it names. A command whose first word is another program, such as a shell
    script, may run the test files of its data, as codegraph-text-test.sh does, so it gives None;
    so does a capped run whose command this module cannot read, which graph_commands reports.
    It reads no bunfig.toml: not its test preloads, which Bun loads too, nor a test root, which
    would narrow Bun's scan.

    It does not judge (Unjudged) a `bun test` command that gives a word these readers do not read
    (bun_words), a flag of UNREAD_FLAGS, or a path that names none of the declared files before a
    path that Bun scans only where no scan has met a file or directory (bun_scan): held_files says
    what the inventory does then. manifest_text(path) is the text of the package.json at path, or
    None. wrappers are the service wrappers that start `name` (bun_command)."""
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
    paths, filters, rest = path_words(words)
    unread = [flag for kind, flag, _, _ in bun_words(rest) if kind == "flag" and flag in UNREAD_FLAGS]
    if unread:
        raise Unjudged(f"{unread[0]} picks the files Bun runs in a way that this reader does not read")
    _, excludes, preloads = track_words(rest)
    scanned = bun_scan(declared, directory or ".", [
        posixpath.normpath(posixpath.join(directory, path)) for path in paths] or [directory or "."])

    def picked(path):
        rel = posixpath.relpath(path, directory or ".")
        if preloaded(rel, preloads):
            return True
        if ignored(rel, excludes):
            return False
        return path in scanned and (not filters or any(word in rel for word in filters))

    return {path for path in declared if picked(path)}


def held_files(graph, name, manifest_text, tracked, wrappers, problems):
    """files_run, for bazel/test-inventory.sh. Where files_run does not judge the command (Unjudged),
    the target holds none of its data and problems names it and why: the inventory fails, and counts
    as run no file that Bun may not run."""
    try:
        return files_run(graph, name, manifest_text, tracked, wrappers)
    except Unjudged as error:
        problems.append(f"{name}: the inventory cannot tell which files its Bun command runs: {error}; so it "
                        "counts none of the target's data as run")
        return set()


def effective(calls, command_default, target, *, previous):
    timeout = command_default
    for call in calls:
        bound = call.get("map", {}).get(target) if call.get("map") is not None else call["literal"]
        if bound is None and previous:
            bound = call.get("resolved")
        if call["kind"] == "default" and bound is not None:
            timeout = bound
        yield call, timeout if bound is None else bound


def compare_sources(path, prior, current, commands, caps, problems, *, table_bounds=None, moved=None):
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
        for target, before_map, after_map, after in comparisons:
            value = after_map[key]
            previous = certified_table if certified_table is not None else before_map.get(key, after)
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

        def read_sources(paths):
            head.update(shaped_manifests(head_texts(paths & head_files, preloaded, rejected), problems, ""))
            old.update({path: head[path] for path in paths & head.keys() & old_files - changed})
            old.update(shaped_manifests(
                git_files(base, (changed | (old_files - head_files)) & paths & old_files, problems),
                problems, f"{base}:"))

        read_sources(preload_sources - relevant)
        for read in (manifest_commands, config_values):
            current, previous = dict(read(head)), dict(read(old))
            for key in current.keys() | previous.keys():
                after, before = current.get(key, DEFAULT_MS), previous.get(key, DEFAULT_MS)
                if after > MAX_MS or (key in previous and after > before):
                    problems.append(f"{key}: Bun default rose from {before} to {after} ms or exceeds {MAX_MS} ms")
        inputs, before_ids, after_ids = syntax_inputs(old_files, old, head)
        if not inputs and scope is None:
            raise ValueError("no Bun registration source files found")
        compilers = []

        def parse(sources):
            if sources and not compilers:
                compilers.append(timeout_compiler())
            return parse_sources(sources, compilers[0]) if sources else {}

        def fetch(side, paths):
            if side == "head":
                return head_texts(paths & head_files, preloaded, rejected)
            unchanged = (paths & old_files & head_files) - changed
            texts = head_texts(unchanged, preloaded, rejected)
            texts.update(git_files(base, (paths & old_files) - unchanged, problems))
            return texts

        contexts = {"base": (old_files, old_exports), "head": (head_files, head_exports)}
        linked = HelperCases(parse(inputs), before_ids, after_ids, contexts, fetch, parse, changed)
        if scope is not None and linked.hands_on():
            scope = None
            read_sources(source_candidates() - head.keys())
            inputs, before_ids, after_ids = syntax_inputs(old_files, old, head)
            linked = HelperCases(parse(inputs), before_ids, after_ids, contexts, fetch, parse, changed)
        scanned, before_ids, after_ids = linked.scanned, linked.before, linked.after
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

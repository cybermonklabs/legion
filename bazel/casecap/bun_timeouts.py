"""Compare native Bun timeouts with the trusted change base and the case cap list."""

import ast
import csv
import fnmatch
import hashlib
import json
import os
import re
import shlex
import subprocess
import sys
import tomllib
from collections import defaultdict
from pathlib import Path, PurePosixPath

DEFAULT_MS = 5_000
MAX_MS = 60_000
ONE_TEST = re.compile(r"bun[ \t]+test(?:[ \t]+[^\s;&|<>()`$'\"\\]+)*")
BLACKHOLE = "bash e2e/__tests__/with-blackhole-network.sh "
SOURCE = re.compile(r"\.[cm]?[jt]sx?$")
CHECKER = Path(__file__).resolve().parent
FLAGS = frozenset(("--retry", "--rerun-each", "--reporter", "--reporter-outfile", "--dots", "--test-worker", "--config", "-c", "--cwd", "--"))
VALUE_FLAGS = frozenset(("--timeout", "--preload", "-t", "--test-name-pattern", "--path-ignore-patterns", "--timings", "--parallel", "--parallel-delay", "--max-concurrency", "--shard", "--seed"))


def command_words(command, manifest):
    if command[:2] == ["bun", "test"]:
        return command[2:]
    if len(command) < 3 or command[:2] != ["bun", "run"]:
        raise ValueError("expected one `bun test` or `bun run <test script>` command")
    script = json.loads(manifest).get("scripts", {}).get(command[2])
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
    if local.is_file():
        return local.resolve()
    bazel = os.environ.get("BAZEL", "bazel")
    subprocess.run([bazel, "build", "//bazel/bun:typescript"], check=True, stdout=sys.stderr)
    output = subprocess.check_output([bazel, "info", "bazel-bin"], text=True).strip()
    return Path(output) / "bazel/bun/typescript.js"


def tracked_files(base=None):
    args = ["ls-tree", "-r", "--name-only", "-z", base] if base else ["ls-files", "-z"]
    return set(subprocess.check_output(["git", *args], text=True).rstrip("\0").split("\0")) - {""}


def git_files(base, paths):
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
        result[path] = output[start:start + size].decode()
        pos = start + size + 1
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


def syntax_inputs(old_files, head_files, old, head):
    paths = set(old_files) | set(head_files)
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


def literal_args(node, bindings):
    if node is None:
        return []
    if isinstance(node, ast.BinOp) and isinstance(node.op, ast.Add):
        return literal_args(node.left, bindings) + literal_args(node.right, bindings)
    if isinstance(node, ast.ListComp):
        # Repository macros use this for globs of test paths, never for flags.
        return []
    if isinstance(node, ast.List):
        value = [bindings.get(arg.id) if isinstance(arg, ast.Name) else ast.literal_eval(arg) for arg in node.elts]
    else:
        value = bindings.get(node.id) if isinstance(node, ast.Name) else ast.literal_eval(node)
    if not isinstance(value, list) or not all(isinstance(arg, str) for arg in value):
        raise ValueError("Bun args must be a literal list of strings")
    return value


def source_commands(files):
    budgets = {}
    for path, source in files.items():
        if path.rsplit("/", 1)[-1] not in ("BUILD.bazel", "BUILD") or "bun_test(" not in source:
            continue
        pkg = str(PurePosixPath(path).parent)
        bindings = {}
        for statement in ast.parse(source).body:
            if isinstance(statement, ast.Assign) and len(statement.targets) == 1 and isinstance(statement.targets[0], ast.Name):
                try:
                    bindings[statement.targets[0].id] = ast.literal_eval(statement.value)
                except (ValueError, TypeError):
                    continue
        for kind, attrs, _line in build_calls(source):
            if kind != "bun_test":
                continue
            try:
                name = ast.literal_eval(attrs["name"])
                directory = ast.literal_eval(attrs["directory"]) if "directory" in attrs else pkg
                script = ast.literal_eval(attrs["script"]) if "script" in attrs else "test"
                args = literal_args(attrs.get("bun_args"), bindings)
            except (KeyError, ValueError):
                continue  # The expanded head graph still reads generated commands.
            command = ["bun", "run", script, *args] if script else ["bun", "test", *args]
            manifest = str(PurePosixPath(directory or ".") / "package.json")
            words = command_words(command, files.get(manifest, "{}"))
            budgets[f"//{pkg if pkg != '.' else ''}:{name}"] = (directory, words)
    return budgets


def graph_commands(graph, files, problems):
    for rule in graph.tests():
        args = graph.values(rule, "args")
        if "--junit" not in args or graph.rules[rule].kind == "timed_service_test":
            continue
        try:
            i = args.index("--")
            directory = args[args.index("$(rlocationpath @bun//:bun)") + 2]
            words = command_words(list(args[i + 1:]), files.get(str(PurePosixPath(directory) / "package.json"), "{}"))
            attrs = graph.rules[rule].attrs.get("env", {})
            label = next((row["value"] for row in attrs.get("stringDictValue", ()) if row["key"] == "LEGION_CASE_CAP_TARGET"), rule)
            if label == rule and rule.endswith("_service") and graph.rules[rule].kind == "service_test":
                label = rule.removesuffix("_service")
            yield label, directory, words
        except (ValueError, KeyError, IndexError) as error:
            problems.append(f"{rule}: {error}")


def manifest_commands(files, *, enforce):
    for path, text in files.items():
        if PurePosixPath(path).name != "package.json":
            continue
        for name, script in (json.loads(text).get("scripts") or {}).items():
            if not isinstance(script, str) or "bun test" not in script:
                continue
            lexer = shlex.shlex(script, posix=True, punctuation_chars=";&|")
            lexer.whitespace_split = True
            words = list(lexer)
            occurrence = 0
            for i, word in enumerate(words[:-1]):
                if word == "bun" and words[i + 1] == "test":
                    end = next((j for j in range(i + 2, len(words)) if words[j] in ("&&", "||", ";", "&", "|")), len(words))
                    yield (path, name, occurrence), command_timeout(words[i + 2:end], enforce=enforce)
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


def read_caps(text):
    cases = defaultdict(list)
    if text:
        for row in csv.DictReader(text.split("\n"), delimiter="\t"):
            if row["runner"] == "bun":
                cases[(row["public_target"], *json.loads(row["case_id"]))].append(int(row["cap_seconds"]) * 1000)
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


def compare_sources(path, prior, current, commands, caps, problems, *, table_bounds=None):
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


def require_table_bootstrap_inputs(base):
    data = (CHECKER / "bun-table-timeout-inputs.json").read_bytes()
    expected = "3bf21ea45dbec51b5b1ac7df739cd391f1af16973c9b37aab544cc9cc19bb8b1"
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError("UNKNOWN: Bun table bootstrap input manifest does not match the audited census")
    rows = json.loads(data)
    paths = {row[0] for row in rows}
    if not paths or len(paths) != len(rows):
        raise ValueError("UNKNOWN: Bun table bootstrap input paths missing or not unique")
    actual = {}
    for entry in subprocess.check_output(
        ["git", "ls-tree", "--full-tree", "-r", "-z", base],
    ).split(b"\0"):
        if entry:
            attrs, raw_path = entry.split(b"\t", 1)
            path = os.fsdecode(raw_path)
            if path in paths:
                mode, _, digest = attrs.decode("ascii").split()
                actual[path] = f"{mode}:{digest}"
    mismatches = [
        [path for path, *digests in rows if actual.get(path) != digests[profile]]
        for profile in (0, 1)
    ]
    if all(mismatches):
        changed = min(mismatches, key=len)
        raise ValueError(
            f"UNKNOWN: audited Bun table timeout inputs differ at {len(changed)} "
            f"path(s); first: {changed[0]}"
        )


def bootstrap_table_bounds(base, sources, *, adopted):
    # The case list in the trusted base ends the bootstrap. Compare that base
    # directly, without reading or using any recorded historical allowances.
    if adopted:
        return {}
    require_table_bootstrap_inputs(base)
    data = (CHECKER / "bun-table-timeout-bootstrap.json").read_bytes()
    expected = "915b4af742548963e481ca389282abfbf605702e413479621e03cb7e0ff64bf3"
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
        ["git", "ls-tree", base, "--", "bazel/casecap/bun_timeouts.py"], text=True,
    )
    if existing:
        return {}
    rows = json.loads((CHECKER / "bun-timeout-bootstrap.json").read_text())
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


def trusted_base():
    if base := os.environ.get("LEGION_BASE_SHA"):
        return base
    if (temp := os.environ.get("RUNNER_TEMP")) and (path := Path(temp) / "ci-targets/base.txt").is_file():
        return path.read_text().strip()
    return None



def check(graph, scratch, base):
    """Called with the existing rule graph and the target-budget gate's trusted base."""
    try:
        if not base:
            # Local graphs without a CI comparison still enforce declarations against HEAD.
            if os.environ.get("GITHUB_ACTIONS") == "true":
                raise ValueError("trusted change base is missing")
            base = "HEAD"
        head_files, old_files = tracked_files(), tracked_files(base)
        changed = set(subprocess.check_output(["git", "diff", "--name-only", "--no-renames", "-z", base, "--"], text=True).split("\0"))
        relevant = source_candidates() | {path for path in changed if SOURCE.search(path)}
        relevant.update(
            path for path in head_files | old_files
            if PurePosixPath(path).name in ("BUILD.bazel", "BUILD", "package.json", "bunfig.toml", "test-case-exceptions.tsv")
        )
        head = {path: Path(path).read_text() for path in relevant & head_files if Path(path).is_file()}
        old = {path: text for path, text in head.items() if path in old_files and path not in changed}
        old.update(git_files(base, (changed | (old_files - head_files)) & relevant & old_files))
        problems = []
        current_commands = list(graph_commands(graph, head, problems))
        if not current_commands:
            if any(graph.values(rule, "tags") and "bun-case-cap" in graph.values(rule, "tags") for rule in graph.tests()):
                raise ValueError("no commands for Bun case-cap actions")
            return
        old_commands = source_commands(old)
        file_commands = []
        for target, directory, words in current_commands:
            after = command_timeout(words)
            before_dir, before_words = old_commands.get(target, (directory, words))
            before = command_timeout(before_words, enforce=False)
            if after > before:
                problems.append(f"{target}: --timeout rose from {before} to {after} ms")
            held = graph.sources(graph.deps([target]))
            members = {str(PurePosixPath(label[2:].replace(":", "/", 1))) for label in held}
            file_commands.append((target, directory, words, before_dir, before_words, before, after, members))
        for current, previous in ((dict(manifest_commands(head, enforce=True)), dict(manifest_commands(old, enforce=False))), (dict(config_values(head)), dict(config_values(old)))):
            for key in current.keys() | previous.keys():
                after, before = current.get(key, DEFAULT_MS), previous.get(key, DEFAULT_MS)
                if after > MAX_MS or (key in previous and after > before):
                    problems.append(f"{key}: Bun default rose from {before} to {after} ms or exceeds {MAX_MS} ms")
        inputs, before_ids, after_ids = syntax_inputs(old_files, head_files, old, head)
        if not inputs:
            raise ValueError("no Bun registration source files found")
        scanned = parse_sources(inputs, timeout_compiler())
        caps = read_caps(head.get("bazel/test-case-exceptions.tsv", ""))
        old_bounds = bootstrap_bounds(base)
        old_tables = bootstrap_table_bounds(base, old, adopted="bazel/test-case-exceptions.tsv" in old_files)
        for path, key in after_ids.items():
            current = scanned[key]
            prior = scanned.get(before_ids.get(path), {"calls": [], "problems": []})
            apply_bootstrap_bounds(path, prior["calls"], old_bounds)
            maps = {target for call in current["calls"] + prior["calls"] for target in (call.get("map") or {})}
            comparisons = set()
            direct = set()
            for target, directory, words, old_dir, old_words, before, after, members in file_commands:
                if path not in members and target not in maps:
                    continue
                if directory == "packages/pi-legion" and any(word.startswith("--parallel") for word in words):
                    preload = f"{directory}/test-timeout-preload.ts"
                    old_declarations = scanned.get(before_ids.get(preload), {}).get("calls", ())
                    new_declarations = scanned.get(after_ids.get(preload), {}).get("calls", ())
                    before = max([before, *(c.get("resolved") or before for c in old_declarations if c["kind"] == "default")])
                    after = max([after, *(c["literal"] or after for c in new_declarations if c["kind"] == "default")])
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
            compare_sources(path, prior["calls"], current["calls"], sorted(comparisons), caps, problems, table_bounds=old_tables.get(path))
        if problems:
            raise ValueError("\n".join(sorted(set(problems))))
        print(f"Bun timeout ratchet: compared {len(current_commands)} commands and {len(after_ids)} registration sources with {base}")
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        print(f"::error::Bun timeout ratchet: {error}", file=sys.stderr)
        raise SystemExit(1) from error

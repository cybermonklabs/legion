"""Configured Bazel populations, ordered target patterns, and native graph queries.

The catalog is the only target-membership source. Each pattern set is read left to right,
and subtraction in one set never removes a target supplied by another set.
Independent readers retain query_lines, query, expression, path_of, flag_value, wrappers,
wrapped_test, runner_tests and Graph.
"""

import json
import os
import re
import subprocess
import tempfile


class QueryFailed(Exception):
    """A `bazel query` that gave no answer. `reason` is the last ERROR: line of its stderr, else its
    last line, else its exit status, or why Bazel did not start; the message names the query too."""

    def __init__(self, text, reason):
        super().__init__(f"bazel query {text[:200]} failed: {reason}")
        self.reason = reason


CONFIGURATIONS = ".github/ci/configurations.json"
SOURCE = re.compile(r"([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+)")


class ConfigurationsFailed(Exception):
    """The configured population catalog is missing or malformed."""


def pattern_sets(root):
    """(caller, unit, patterns, pattern_set, configuration), in catalog order."""
    path = os.path.join(root, CONFIGURATIONS)
    try:
        with open(path, encoding="utf-8") as handle:
            document = json.load(handle)
        configurations = document["configurations"]
        if not isinstance(configurations, list) or not configurations:
            raise ValueError("no configurations")
        found, names = [], set()
        for configuration in configurations:
            name = configuration["name"]
            if name in names:
                raise ValueError(f"duplicate configuration {name}")
            names.add(name)
            if not configuration["pattern_sets"]:
                raise ValueError(f"{name}: no pattern sets")
            executor = configuration["executor"]
            if (not executor["workflow"] or not executor["job"]
                    or not executor["matrix"] or executor["deadline_minutes"] < 1):
                raise ValueError(f"{name}: incomplete executor reference")
            for pattern_set in configuration["pattern_sets"]:
                source, patterns = pattern_set["from"], pattern_set["patterns"]
                match = SOURCE.fullmatch(source)
                if (not match or not isinstance(patterns, list) or not patterns
                        or any(not isinstance(p, str) or not p or p == "-" for p in patterns)
                        or patterns[0].startswith("-")):
                    raise ValueError(f"{name}: invalid pattern set from {source!r}")
                found.append((match[1], match[2], patterns, pattern_set, configuration))
        return found
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        raise ConfigurationsFailed(f"{CONFIGURATIONS}: {error}") from error


def configured_units(root):
    """Inventory projection for evidence, cache-fill and partition readers, not selection.

    Workflow setup steps supply cache shapes; commands, patterns, flags and source legs come
    only from the catalog. No query or workflow target-membership declaration is read here.
    """
    import yaml
    import sys
    sys.path.insert(0, os.path.join(os.path.dirname(os.path.realpath(__file__)), "..", ".github", "scripts"))
    from workflow_expressions import Evaluator, Refused, input_enabled, interpolate, workflow_inputs

    try:
        with open(os.path.join(root, ".github/workflows/ci.yaml"), encoding="utf-8") as handle:
            router = yaml.safe_load(handle)
    except (OSError, yaml.YAMLError) as error:
        raise ConfigurationsFailed(str(error)) from error

    units, documents = {}, {}
    for caller, unit, patterns, _, configuration in pattern_sets(root):
        executor = configuration["executor"]
        path = executor["workflow"]
        try:
            if path not in documents:
                with open(os.path.join(root, path), encoding="utf-8") as handle:
                    documents[path] = yaml.safe_load(handle)
            job = documents[path]["jobs"][executor["job"]]
            setup = [step for step in job.get("steps", [])
                     if step.get("uses") == "./.github/actions/setup-bazel"]
            entry = units.setdefault(caller, {}).setdefault(
                unit, {"legs": len(executor["matrix"]), "patterns": patterns, "runs": []})
            if entry["patterns"] != patterns or entry["legs"] != len(executor["matrix"]):
                raise ValueError(f"{caller}/{unit}: conflicting configured populations")
            for matrix in executor["matrix"]:
                given = (router.get("jobs", {}).get(caller) or {}).get("with") or {}
                inputs = workflow_inputs(documents[path], given, {})
                evaluator = Evaluator({"inputs": inputs, "matrix": matrix})
                calls = []
                for step in setup:
                    supplied = step.get("with") or {}
                    calls.append({
                        "restore_cache": input_enabled(interpolate(supplied.get("restore-cache", "true"), evaluator)),
                    })
                entry["runs"].append({
                    "workflow": path, "job": executor["job"], "matrix": matrix,
                    "runs_on": executor["runner"], "setup_bazel": bool(setup),
                    "restore_cache": any(call["restore_cache"] for call in calls),
                    "setup_bazel_calls": calls,
                    "steps": ([{"command": configuration["command"],
                               "flags": configuration["flags"]}]
                              if configuration["execution"] == "bazel" else []),
                })
        except (OSError, KeyError, TypeError, ValueError, yaml.YAMLError, Refused) as error:
            raise ConfigurationsFailed(f"{configuration['name']}: {error}") from error
    return units


def parse_attempt(value):
    """Parse a canonical positive GitHub run attempt string ('1', '2', ...)."""
    if not isinstance(value, str) or not value or not value.isascii() or not value.isdigit() or value.startswith("0"):
        raise ValueError(f"invalid run_attempt {value!r}")
    return int(value)


def normalize_workflow(value):
    """Validate and normalize a repository-relative workflow path."""
    from pathlib import PurePosixPath

    if not isinstance(value, str) or not value or "\\" in value:
        raise ValueError(f"invalid workflow path {value!r}")
    path = PurePosixPath(value)
    if path.is_absolute() or ".." in path.parts or not path.parts or path == PurePosixPath("."):
        raise ValueError(f"invalid workflow path {value!r}")
    return path.as_posix()


def read_configured_plan(path, head, run_id, attempt):
    """Read digest-bound requested groups, separating plan-producer attempt from current attempt."""
    import hashlib
    from pathlib import Path

    path = Path(path)
    try:
        raw = path.read_bytes()
        plan = json.loads(raw.decode("utf-8"))
        if not isinstance(plan, dict) or "plan_sha256" in plan:
            raise ValueError("malformed configured plan")
        plan_attempt = parse_attempt(plan["run_attempt"])
        current_attempt = parse_attempt(attempt)
        if (plan["schema"] != 1 or not head or plan["head"] != head
                or not run_id or plan["run_id"] != run_id
                or plan_attempt > current_attempt
                or plan["selection_complete"] is not True
                or not isinstance(plan["entries"], list)
                or not isinstance(plan["requested"], dict)):
            raise ValueError("missing, wrong-head, wrong-run or incomplete configured plan")
        failed = plan["outputs"]["planner_failed"]
        if (failed not in ("true", "false") or bool(plan.get("placement_error")) != (failed == "true")
                or plan["profile"] not in ("full", "pull-request")):
            raise ValueError("inconsistent planning verdict/profile")
        seen, selected = set(), {}
        for entry in plan["entries"]:
            identity = entry["entry"]
            workflow = normalize_workflow(entry["workflow"])
            entry["workflow"] = workflow
            if identity in seen or type(entry["selected"]) is not bool or not entry["groups"]:
                raise ValueError(f"duplicate or incomplete group {identity}")
            seen.add(identity)
            for group in entry["groups"]:
                relative = Path(group["labels_file"])
                if relative.is_absolute() or ".." in relative.parts:
                    raise ValueError("labels file escapes plan")
                body = (path.parent / relative).read_bytes()
                labels = body.decode().split()
                if (hashlib.sha256(body).hexdigest() != group["labels_sha256"]
                        or group["count"] != len(labels) or labels != sorted(set(labels))
                        or any(not label.startswith("//") or ":" not in label for label in labels)
                        or entry["selected"] and not labels):
                    raise ValueError(f"invalid requested labels of {identity}")
                group["labels"] = labels
            if entry["selected"]:
                selected.setdefault(entry["caller"], {}).setdefault(entry["unit"], []).append(entry["leg"])
        if selected != plan["requested"]:
            raise ValueError("requested inventory and selected groups differ (missing group)")
        plan["plan_sha256"] = hashlib.sha256(raw).hexdigest()
        return plan
    except (OSError, KeyError, TypeError, ValueError, UnicodeError) as error:
        raise ConfigurationsFailed(f"{path}: {error}") from error


def query_lines(text, output="label"):
    """Yield each non-empty stripped line `bazel query --output=<output>` prints for the query text,
    in Bazel's order, streaming stdout so large formats (`streamed_jsonproto`) are not buffered
    whole. The text is passed in a --query_file, so no command line limits how long it is (a query
    of every unit's patterns at once)."""
    bazel = os.environ.get("BAZEL", "bazel")
    with tempfile.NamedTemporaryFile("w", suffix=".query", delete=False) as handle:
        handle.write(text + "\n")
    try:
        with tempfile.TemporaryFile("w+") as errors:
            try:
                process = subprocess.Popen(
                    [bazel, "query", f"--output={output}", f"--query_file={handle.name}"],
                    stdout=subprocess.PIPE, stderr=errors, text=True,
                )
            except OSError as error:
                raise QueryFailed(text, f"{bazel} does not run: {error}") from error
            try:
                for line in process.stdout:
                    stripped = line.strip()
                    if stripped:
                        yield stripped
            finally:
                process.stdout.close()
                rc = process.wait()
            if rc != 0:
                errors.seek(0)
                lines = [line for line in errors.read().splitlines() if line.strip()]
                error_lines = [line for line in lines if line.startswith("ERROR:")]
                raise QueryFailed(text, (error_lines or lines or [f"exit {rc}"])[-1])
    finally:
        os.unlink(handle.name)


def query(text, output="label"):
    """The lines `bazel query --output=<output>` prints for the query text, each stripped, blank
    ones left out, in Bazel's order."""
    return list(query_lines(text, output=output))


def expression(patterns):
    """The patterns as one query, read left to right as a command line reads them."""
    text = ""
    for pattern in patterns:
        word = json.dumps(pattern[1:] if pattern.startswith("-") else pattern)
        text = f"({text} {'-' if pattern.startswith('-') else '+'} {word})" if text else word
    return text


def path_of(label):
    """package/name for //package:name, the file's path in the repository; None for a label of
    another repository."""
    if not label.startswith("//"):
        return None
    package, _, name = label[2:].partition(":")
    return f"{package}/{name}" if package else name


def flag_value(args, flag):
    """The last scalar flag value, as two words or `flag=value`, or None when absent.
    Go test and database-skips.sh both replace earlier assignments; keep empty values too.
    Bazel's `$$` is read as `$`."""
    value = None
    for i, arg in enumerate(args):
        if arg == flag and i + 1 < len(args):
            value = args[i + 1].replace("$$", "$")
        elif arg.startswith(flag + "="):
            value = arg.split("=", 1)[1].replace("$$", "$")
    return value


WITH_TOOLS = "//bazel/tools:with-tools.sh"
RLOCATIONPATH = re.compile(r"\$\(rlocationpath ([^()\s]+)\)")


def wrappers(text):
    """The query of the with_tools_test targets (bazel/tools/defs.bzl) among the targets of the
    query text: those whose one src is with-tools.sh."""
    return rf'attr(srcs, "^\[//bazel/tools:with-tools\.sh\]$", {text})'


def wrapped_test(rule):
    """The label of what a with_tools_test (bazel/tools/defs.bzl) runs, read off its rule as
    `bazel query --output=streamed_jsonproto` prints it: with-tools.sh, its one src, execs the
    runfile LEGION_WRAPPED_TEST names with the wrapper's args. The wrapper's data also holds
    files and tests it does not run, so only that variable says what runs. The label is canonical,
    //package:name, as the query names rules and source files: a go_test's <name>_inner, or a
    runner such as //bazel/bun:runner.sh. None for a rule that is no with_tools_test; ValueError
    for one whose LEGION_WRAPPED_TEST names no label."""
    attributes = {attribute.get("name"): attribute for attribute in rule.get("attribute", [])}
    if attributes.get("srcs", {}).get("stringListValue") != [WITH_TOOLS]:
        return None
    env = {pair.get("key"): pair.get("value", "") for pair in attributes.get("env", {}).get("stringDictValue", [])}
    found = RLOCATIONPATH.fullmatch(env.get("LEGION_WRAPPED_TEST", ""))
    if not found:
        raise ValueError(f"{rule.get('name')}: it runs {WITH_TOOLS}, and its LEGION_WRAPPED_TEST names no "
                         "$(rlocationpath <label>), so what it runs cannot be read")
    label, package = found[1], rule["name"][2:].partition(":")[0]
    if label.startswith(":"):
        return f"//{package}{label}"
    if not label.startswith(("//", "@")):
        return f"//{package}:{label}"
    if label.startswith("//") and ":" not in label:
        return f"{label}:{label.rsplit('/', 1)[-1]}"
    return label


def runner_tests(runner):
    """Public test labels that execute a source-file runner directly or through with_tools_test.
    A runner declared as data alone does not execute."""
    candidates = f'attr(srcs, "{re.escape(runner)}", tests(//...)) + {wrappers("tests(//...)")}'
    found = set()
    for line in query_lines(candidates, output="streamed_jsonproto"):
        rule = json.loads(line).get("rule") or {}
        if not rule:
            continue
        srcs = next((a.get("stringListValue", []) for a in rule.get("attribute", [])
                     if a.get("name") == "srcs"), [])
        if srcs == [runner] or wrapped_test(rule) == runner:
            found.add(rule["name"])
    return sorted(found)


class Graph:
    """Labels of the main repository, indexed by package, so a target pattern is read against them
    rather than asked of Bazel once a pattern: each `bazel query` costs a second or two of its own
    on a runner, and a reader of every unit would ask hundreds."""

    def __init__(self, labels):
        self.labels = set(labels)
        self.packages = {}
        for label in self.labels:
            if label.startswith("//"):
                self.packages.setdefault(label[2:].partition(":")[0], set()).add(label)

    def names(self, pattern):
        """The labels a target pattern names, read as a command line reads it: //p/... and //...
        (with :all, :* or :all-targets or without), //p:all, //p:*, //p:all-targets, //p:name and
        //p, which is //p:<its last part>. None for a pattern of another shape."""
        if not pattern.startswith("//"):
            return None
        path, colon, target = pattern[2:].partition(":")
        if path == "..." or path.endswith("/..."):
            if target not in ("", "all", "*", "all-targets"):
                return None
            root = path[: -len("...")].rstrip("/")
            return {
                label
                for package, labels in self.packages.items()
                if not root or package == root or package.startswith(root + "/")
                for label in labels
            }
        if "..." in path:
            return None
        if not colon:
            target = path.rsplit("/", 1)[-1]
        if target in ("all", "*", "all-targets"):
            return set(self.packages.get(path, ()))
        label = f"//{path}:{target}"
        return {label} & self.labels

    def evaluate(self, patterns, every_positive_names=False):
        """The labels the patterns name, read left to right (a leading - subtracts). None where a
        pattern is of a shape names() does not read, and, with every_positive_names, where a
        positive pattern names nothing here (a test_suite, a file, an external target or a bad
        pattern): the caller asks bazel query those."""
        held = set()
        for pattern in patterns:
            negative = pattern.startswith("-")
            named = self.names(pattern[1:] if negative else pattern)
            if named is None or (every_positive_names and not negative and not named):
                return None
            held = held - named if negative else held | named
        return held


if __name__ == "__main__":
    import sys
    if sys.argv[1:] != ["inventory"]:
        raise SystemExit("usage: python3 bazel/bazel_patterns.py inventory")
    try:
        print(json.dumps(configured_units(".")))
    except ConfigurationsFailed as error:
        raise SystemExit(str(error))

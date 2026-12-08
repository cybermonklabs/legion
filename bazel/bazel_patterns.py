"""Bazel target patterns, read as Bazel's command line reads them, the pattern sets of
.github/ci/configurations.json, and `bazel query`.

A pattern set's patterns (a leading - subtracting:
.github/ci-notes/ci.md#what-the-changes-job-does-the-image-copy-and-the-shard-plan) are read left to
right, as `bazel test <patterns>` reads them, so `//a/... -//a/b/... //a/b:c_test`
holds //a/b:c_test. Every script that reads them reads them here, so none comes to read a set
otherwise than Bazel and bazel-shards do: bazel/coverage-list.py reads the sets through
pattern_sets, and .github/scripts/go_name_lists.py and .github/scripts/ci-bazel-jobs.test.sh read
each set of the file with expression and Graph.

BAZEL names the Bazel command (default: bazel).
"""

import json
import os
import re
import subprocess
import tempfile

# The required build and test configurations of ci.yaml, from the root of a checkout.
CONFIGURATIONS = ".github/ci/configurations.json"
# A pattern set's `from`: the job and the unit it names, `<job>/<unit>`.
SOURCE = re.compile(r"([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+)")


class QueryFailed(Exception):
    """A `bazel query` that gave no answer. `reason` is the last ERROR: line of its stderr, else its
    last line, else its exit status, or why Bazel did not start; the message names the query too."""

    def __init__(self, text, reason):
        super().__init__(f"bazel query {text[:200]} failed: {reason}")
        self.reason = reason


class ConfigurationsFailed(Exception):
    """The pattern sets of a checkout's .github/ci/configurations.json cannot be read."""


def pattern_sets(root):
    """(job, unit, patterns, pattern_set, configuration) for each pattern set of the configurations
    file under root, in the file's order: job and unit are the set's `from`, patterns is its
    target-pattern list, pattern_set is the complete set object, and configuration holds it.
    ConfigurationsFailed where the file cannot be read, a set's `from` is no `<job>/<unit>`, or
    its patterns name no target, with every such set named."""
    path = os.path.join(root, CONFIGURATIONS)
    try:
        with open(path, encoding="utf-8") as handle:
            configurations = json.load(handle)["configurations"]
    except (OSError, ValueError, KeyError, TypeError) as error:
        raise ConfigurationsFailed(f"{CONFIGURATIONS} cannot be read: {error}") from error
    found, problems = [], []
    for configuration in configurations:
        for pattern_set in configuration.get("pattern_sets") or []:
            source = str(pattern_set.get("from", ""))
            where = f"configuration {configuration.get('name')!r} pattern set from {source!r}"
            patterns = [str(pattern) for pattern in pattern_set.get("patterns") or []]
            match = SOURCE.fullmatch(source)
            if not match:
                problems.append(f"{where}: its from is no <job>/<unit>")
            elif not patterns or patterns[0].startswith("-"):
                problems.append(f"{where}: its patterns name no target")
            else:
                found.append((match.group(1), match.group(2), patterns, pattern_set, configuration))
    if problems:
        raise ConfigurationsFailed(f"{CONFIGURATIONS}: " + "; ".join(problems))
    return found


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


def query_rules(text, fields):
    """Rules keyed by label, retaining their kind and the requested string-list attributes.
    Stream one rule at a time; callers that only need tags do not retain sources or data."""
    rules = {}
    for line in query_lines(text, output="streamed_jsonproto"):
        target = json.loads(line)
        rule = target.get("rule")
        if target.get("type") != "RULE" or not rule:
            continue
        attributes = {a["name"]: a.get("stringListValue", []) for a in rule.get("attribute", [])
                      if a["name"] in fields}
        rules[rule["name"]] = {"kind": rule.get("ruleClass"), **{k: attributes.get(k, []) for k in fields}}
    return rules


def expression(patterns, target_tag=None):
    """The patterns as one query, optionally restricted to one exact Bazel target tag."""
    text = ""
    for pattern in patterns:
        word = json.dumps(pattern[1:] if pattern.startswith("-") else pattern)
        text = f"({text} {'-' if pattern.startswith('-') else '+'} {word})" if text else word
    if target_tag:
        tag = "(^|[^a-z0-9-])" + target_tag + "($|[^a-z0-9-])"
        text = f'attr(tags, "{tag}", {text})'
    return text


def named_labels(configuration):
    """Positive, non-wildcard labels across all sets, as Configuration.NamedLabels reads them."""
    named = set()
    for pattern_set in configuration["pattern_sets"]:
        for pattern in pattern_set["patterns"]:
            if pattern.startswith("-") or "..." in pattern:
                continue
            package, colon, name = pattern.partition(":")
            if not colon:
                name = package.rsplit("/", 1)[-1]
            if name not in ("all", "*", "all-targets", ""):
                named.add(f"{package}:{name}")
    return named


def path_of(label):
    """package/name for //package:name, the file's path in the repository; None for a label of
    another repository."""
    if not label.startswith("//"):
        return None
    package, _, name = label[2:].partition(":")
    return f"{package}/{name}" if package else name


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

    def tests(self, patterns, named, manual):
        """Test labels requested for execution or compilation, with the planner's manual rule.
        A suite or an unfamiliar pattern falls back to Bazel; an unreadable query raises
        QueryFailed. `named` spans the configuration, not just this pattern set."""
        labels = self.evaluate(patterns, every_positive_names=True)
        if labels is None:
            labels = set(query(f"tests({expression(patterns)})"))
        return labels - (manual - named)

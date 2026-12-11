"""Bazel target patterns, read as Bazel's command line reads them, and `bazel query`.

A unit's patterns (BAZEL_TARGETS, whitespace-separated, a leading - subtracting:
.github/ci-notes/ci.md#how-the-changes-job-selects-jobs-and-targets-with-bazel) are read left to
right, as `bazel test <patterns>` reads them, so `//a/... -//a/b/... //a/b:c_test`
holds //a/b:c_test. Every script that reads them reads them here, so none comes to read a unit
otherwise than Bazel and the first job do: bazel/bazel-select.sh, bazel/coverage-list.py,
.github/scripts/go_name_lists.py, .github/scripts/ci-bazel-jobs.test.sh and
.github/scripts/ci_unit_results.py.
.github/scripts/check-image-trigger-paths.sh takes only its query and path_of, and
packages/envoy/scripts/database-skips-targets.py only its query and flag_value.
The result capture adapter, .github/scripts/bazel-target-capture.sh, reads configurations.

BAZEL names the Bazel command (default: bazel).
"""

import json
import os
import subprocess
import tempfile


class QueryFailed(Exception):
    """A `bazel query` that gave no answer. `reason` is the last ERROR: line of its stderr, else its
    last line, else its exit status, or why Bazel did not start; the message names the query too."""

    def __init__(self, text, reason):
        super().__init__(f"bazel query {text[:200]} failed: {reason}")
        self.reason = reason


class UnitsFailed(Exception):
    """`bazel/bazel-select.sh units` exited non-zero."""

    def __init__(self, returncode, stderr):
        lines = [line for line in stderr.splitlines() if line.strip()]
        self.returncode = returncode
        self.stderr = stderr
        self.reason = lines[-1] if lines else f"exit {returncode}"
        super().__init__(f"bazel/bazel-select.sh units failed: {self.reason}")


def read_units(cwd=None):
    """The unit map `bazel/bazel-select.sh units` prints, parsed from JSON."""
    script = os.path.join(os.path.dirname(os.path.realpath(__file__)), "bazel-select.sh")
    done = subprocess.run([script, "units"], cwd=cwd, capture_output=True, text=True)
    if done.returncode != 0:
        raise UnitsFailed(done.returncode, done.stderr)
    return json.loads(done.stdout)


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


def configurations(args):
    """The invocation's declared --config set, excluding the common ci wrapper."""
    found = set()
    index = 0
    while index < len(args):
        argument = args[index]
        name = None
        if argument == "--config":
            index += 1
            if index == len(args):
                raise ValueError("--config has no declared name")
            name = args[index]
        elif argument.startswith("--config="):
            name = argument.split("=", 1)[1]
        if name is not None:
            if not name or any(character.isspace() for character in name):
                raise ValueError("a declared --config name is empty or contains whitespace")
            if name != "ci":
                found.add(name)
        index += 1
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

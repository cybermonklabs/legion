"""The Bazel queries of targets.py: each runs `bazel query --keep_going`, and a failed one, a partial
result among them, refuses with Bazel's own ERROR lines. BAZEL names the Bazel command (default:
bazel)."""

import os
import re
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET


class Refusal(Exception):
    pass


def bazel():
    return os.environ.get("BAZEL", "bazel")


def quoted_set(labels):
    return "set(" + " ".join(f'"{label}"' for label in sorted(labels)) + ")"


def run_query(expression, output=("--output=xml", "--noxml:default_values")):
    """`bazel query --keep_going` over expression, through --query_file, since an impacted set can
    hold thousands of labels, answering as output says (XML without default values, unless asked
    otherwise). With --keep_going, Bazel reports every missing label and broken package of the query,
    not only the first, and exits 3 where errors left the result partial
    (QueryEnvironmentBasedCommand, Bazel 8.9.0); every caller refuses that partial result."""
    with tempfile.NamedTemporaryFile("w", suffix=".query", delete=False) as handle:
        handle.write(expression + "\n")
        path = handle.name
    try:
        return subprocess.run([bazel(), "query", "--keep_going", *output, f"--query_file={path}"],
                              capture_output=True, text=True)
    finally:
        os.unlink(path)


# A line of Bazel's stderr that names what broke the query: a label the graph does not hold, and the
# rule whose attribute names it ("no such target '//x:gone': ... and referenced by '//x:test'").
QUERY_FAULT = re.compile(r"no such (target|package)|referenced by '")
MISSING_TARGET = re.compile(r"no such target '([^']+)'")
MISSING_PACKAGE = re.compile(r"no such package '([^']+)'")
# Bazel's closing lines of a failed query, which name nothing the lines before them do not, whole.
# Under --keep_going Bazel also reports each fault it handled as `ERROR: Evaluation of query
# "<subexpression>" failed: <fault>` (AbstractBlazeQueryEnvironment.java:430-443, Bazel 8.9.0), a
# line that names the missing label, which this does not match, so it is kept.
QUERY_SUMMARY = re.compile(r'ERROR: Evaluation of query (".*" )?failed'
                           r'(: errors were encountered while computing transitive closure| due to BUILD file errors)?')


class QueryFailed(Refusal):
    """A failed bazel query's refusal, with the labels and packages Bazel named missing."""

    def __init__(self, message, targets, packages):
        super().__init__(message)
        self.targets, self.packages = targets, packages


def error_lines(stderr):
    """Bazel's ERROR lines, each joined with the lines after it that start with whitespace (Bazel
    breaks a missing package's message before its "and referenced by '<rule>'", and a Starlark
    traceback indents its frames), and with the `Error in <fn>: ` or `Error: ` line that closes a
    Starlark traceback at column 0 (EvalException.formatCallStack), without Bazel's closing summary,
    each once in order."""
    joined = []
    for line in stderr.splitlines():
        closes_trace = (line.startswith(("Error in ", "Error: ")) and joined
                        and "Traceback (most recent call last):" in joined[-1])
        if (line[:1].isspace() or closes_trace) and joined:
            joined[-1] = f"{joined[-1]} {line.strip()}"
        else:
            joined.append(line.strip())
    kept = []
    for line in joined:
        if line.startswith("ERROR:") and not QUERY_SUMMARY.fullmatch(line) and line not in kept:
            kept.append(line)
    return kept


def query_failure(result, expression, what="bazel query"):
    """The refusal of a failed query: Bazel's whole stderr to the log, and Bazel's ERROR lines, which
    --keep_going makes name every missing label and broken package of the query, in the message."""
    sys.stderr.write(result.stderr)
    lines = error_lines(result.stderr)
    shown = lines or [line.strip() for line in result.stderr.splitlines() if line.startswith("ERROR:")]
    partial = "; Bazel's result is partial, so it is refused" if result.returncode == 3 else ""
    unnamed = "" if any(QUERY_FAULT.search(line) for line in lines) else "; Bazel's stderr names no missing label"
    text = " ".join(lines)
    return QueryFailed(f"{what} exited {result.returncode} on {one_line(expression)}: "
                       f"{'; '.join(shown) or 'Bazel printed no ERROR line'}{partial}{unnamed}",
                       set(MISSING_TARGET.findall(text)), set(MISSING_PACKAGE.findall(text)))


def query_labels(expression, what="bazel query"):
    """The labels `bazel query --output=label` answers for expression, one a line. A failed query, a
    partial result among them, refuses (query_failure)."""
    result = run_query(expression, output=("--output=label",))
    if result.returncode != 0:
        raise query_failure(result, expression, what)
    return result.stdout.splitlines()


def query_xml(expression):
    """The rules `bazel query` answers for expression, by label: kind, tags, data, env_inherit,
    exec_properties, local, and size and timeout, each None (local False) where the rule sets none
    (--noxml:default_values prints no attribute its BUILD file leaves at its default, so an absent
    one is the default). A filegroup's data holds its srcs too: they reach a test's runfiles as its
    data does, and //packages/dispatch:e2e_harness_data holds targets.py's PLAYWRIGHT_DATA in its
    srcs alone. Another rule's srcs are its own sources (a test's script, a binary's code), which
    targets.py's data_reach does not follow.
    A failed query, a partial result among them, refuses (QueryFailed, query_failure)."""
    result = run_query(expression)
    if result.returncode != 0:
        raise query_failure(result, expression)
    rules = {}
    for element in ET.fromstring(result.stdout):
        if element.tag != "rule":
            continue
        lists = {item.get("name"): item for item in element.findall("list")}
        tags = [value.get("value") for value in lists["tags"].findall("string")] if "tags" in lists else []
        data = [value.get("value") for value in lists["data"].findall("label")] if "data" in lists else []
        if element.get("class") == "filegroup" and "srcs" in lists:
            data += [value.get("value") for value in lists["srcs"].findall("label")]
        env_inherit = ([value.get("value") for value in lists["env_inherit"].findall("string")]
                       if "env_inherit" in lists else [])
        strings = {item.get("name"): item.get("value") for item in element.findall("string")}
        # A string_dict prints as <dict name=...><pair><string value=key/><string value=value/></pair>.
        exec_properties = {}
        for item in element.findall("dict"):
            if item.get("name") == "exec_properties":
                for pair in item.findall("pair"):
                    key, value = (string.get("value") for string in pair.findall("string"))
                    exec_properties[key] = value
        local = any(item.get("name") == "local" and item.get("value") == "true" for item in element.findall("boolean"))
        rules[element.get("name")] = {"kind": element.get("class"), "tags": tags, "data": data,
                                      "env_inherit": env_inherit, "exec_properties": exec_properties,
                                      "local": local, "size": strings.get("size"),
                                      "timeout": strings.get("timeout")}
    return rules


def one_line(text, limit=200):
    text = " ".join(text.split())
    return text if len(text) <= limit else text[:limit] + "…"

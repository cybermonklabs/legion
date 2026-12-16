"""Native Bazel graph queries and the readers of their answers.

query_lines and query run `bazel query`, QueryFailed says why one gave no answer, expression writes
ordered target patterns as one query, path_of reads a source label as a file's path, flag_value
reads a scalar flag of a test's args, Graph reads target patterns against labels already queried,
values reads a rule's attribute as RuleGraph's query prints it, and RuleGraph reads what reaches
what in the main repository from one query of every rule.
"""

import json
import os
import re
import subprocess
import tempfile
from collections import defaultdict, namedtuple


class QueryFailed(Exception):
    """A `bazel query` that gave no answer. `reason` is the last ERROR: line of its stderr, else its
    last line, else its exit status, or why Bazel did not start; `stderr` is the whole of its
    stderr; the message names the query too."""

    def __init__(self, text, reason, stderr=""):
        super().__init__(f"bazel query {text[:200]} failed: {reason}")
        self.reason = reason
        self.stderr = stderr


def query_lines(text, output="label", flags=()):
    """Yield each non-empty stripped line `bazel query --output=<output>` prints for the query text,
    in Bazel's order, streaming stdout so large formats (`streamed_jsonproto`) are not buffered
    whole. The text is passed in a --query_file, so no command line limits how long it is (a query
    of thousands of labels); flags go on the command line before it."""
    bazel = os.environ.get("BAZEL", "bazel")
    with tempfile.NamedTemporaryFile("w", suffix=".query", delete=False) as handle:
        handle.write(text + "\n")
    try:
        with tempfile.TemporaryFile("w+") as errors:
            try:
                process = subprocess.Popen(
                    [bazel, "query", f"--output={output}", *flags, f"--query_file={handle.name}"],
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
                stderr = errors.read()
                lines = [line for line in stderr.splitlines() if line.strip()]
                error_lines = [line for line in lines if line.startswith("ERROR:")]
                raise QueryFailed(text, (error_lines or lines or [f"exit {rc}"])[-1], stderr)
    finally:
        os.unlink(handle.name)


def query(text, output="label", flags=()):
    """The lines `bazel query --output=<output>` prints for the query text, each stripped, blank
    ones left out, in Bazel's order."""
    return list(query_lines(text, output=output, flags=flags))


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


class Graph:
    """Labels of the main repository, indexed by package, so a target pattern is read against them
    rather than asked of Bazel once a pattern: each `bazel query` costs a second or two of its own
    on a runner, and a reader of many pattern lists would ask hundreds."""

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


# The fields of an attribute, as RuleGraph's query prints it, that say what it is, not what it holds,
# and those that hold its value, each of which values() reads.
ATTRIBUTE_METADATA = frozenset({"name", "type", "explicitlySpecified", "nodep", "sourceAspectName"})
ATTRIBUTE_VALUES = frozenset({"stringValue", "stringListValue", "labelKeyedStringDictValue", "stringDictValue"})


class UnreadAttribute(ValueError):
    """An attribute that holds a value in a field values() does not read; its message names the
    attribute and the field."""


def values(attribute):
    """Every value an attribute of a rule takes, as RuleGraph's query prints it:
    - a string or a label (stringValue): its one value;
    - a list of strings or labels (stringListValue): its list, which for a select() holds the
      values of every branch, as a query's labels() reads them;
    - a label-keyed string dict (labelKeyedStringDictValue, such as rig_binaries' binaries): its
      labels, the keys, as a query's labels() reads them;
    - a string dict (stringDictValue, such as env): each entry as KEY=VALUE.
    () for None, for an empty list or dict, which the query prints with no value, and for a scalar
    whose select() gives more than one value, which it prints with none (RuleGraph says why). Any
    other field that holds a value, alone or beside one of these, raises UnreadAttribute naming
    it, so that an attribute of a kind read nowhere here never reads as empty or half read. A
    tuple, so that no caller changes the answer it reads."""
    if attribute is None:
        return ()
    unread = sorted(set(attribute) - ATTRIBUTE_METADATA - ATTRIBUTE_VALUES)
    if unread:
        raise UnreadAttribute(f"attribute {attribute.get('name')} holds {', '.join(unread)}, a kind of value this "
                              "reader does not read")
    if "stringValue" in attribute:
        return (attribute["stringValue"],)
    if "stringListValue" in attribute:
        return tuple(attribute["stringListValue"])
    if "labelKeyedStringDictValue" in attribute:
        return tuple(entry["key"] for entry in attribute["labelKeyedStringDictValue"])
    if "stringDictValue" in attribute:
        return tuple(f"{entry['key']}={entry.get('value', '')}" for entry in attribute["stringDictValue"])
    return ()


# A rule of the graph: its class; each attribute of ATTRIBUTES it has, by name, as values() reads it;
# and the names of those its BUILD file sets (explicitlySpecified).
Rule = namedtuple("Rule", "kind values explicit")


class RuleGraph:
    """Every rule of the main repository as one query prints it (`bazel query //...
    --output=streamed_jsonproto`): its class, the attributes asked for, its direct inputs
    (ruleInput) and its output files (ruleOutput). What reaches what is read here rather than asked
    of Bazel: a query's deps() or rdeps() over the tests loads every package of their transitive
    closure first, fetching each external repository in it, which in a fresh output base is every
    Go module and the Bun install. The answer names each input as its rule does, so no package of
    an input is loaded for it. Only the main repository's rules are in it, so a path through
    another repository's target is no path here: a check that a target holds a file can fail where
    the file reaches the target only that way, and never passes where it does not.

    The query flattens each select() and prints each rule's inputs and outputs, as Bazel does by
    default; load() asks for both all the same, so that no rc file changes the shapes read here.
    A flattened list attribute holds the values of every branch, as a query's labels() and attr()
    read them, and a scalar one with more than one value holds none, where labels() reads each. No
    check here reads such a scalar: the test of a service_test and the service of a
    timed_service_test are plain labels (bazel/go/defs.bzl, bazel/sh/defs.bzl).

    The query asks for ATTRIBUTES, every attribute a reader of the graph reads (the test inventory,
    the graph-input audit and the Go name lists), so that one answer serves them all: load(saved)
    reads the file `saved` names where it holds an answer, and otherwise asks Bazel and writes the
    answer there for the next reader. graph-checks.sh hands each of the three checks it runs the
    same new file (their --rules option), so one run enumerates the graph once; a check run by
    itself asks Bazel, and no environment of a caller can hand it an old answer.

    Each attribute of ATTRIBUTES is read once, at load, through values(): an attribute that holds a
    value in a field values() does not read refuses the whole graph there (UnreadAttribute, naming
    the rule, the attribute and the field), so no reader of the graph reads any attribute another
    way. Reading an attribute that is not in ATTRIBUTES raises ValueError, since the answer leaves
    it out of every rule and it would read as empty. `rules` is each rule by label; `dependencies`
    is each rule's direct inputs and each output file's rule; `dependents` is the reverse: the
    rules that hold a label, and a rule's output files."""

    QUERY = "//..."
    ATTRIBUTES = ("srcs", "tags", "target_compatible_with", "env", "env_inherit", "args", "data", "size", "timeout",
                  "test", "service", "race", "binaries")
    FLAGS = ("--noproto:locations", "--proto:rule_inputs_and_outputs", "--proto:flatten_selects",
             f"--proto:output_rule_attrs={','.join(ATTRIBUTES)}")

    def __init__(self, lines):
        self.rules = {}
        self.dependencies = {}
        self.dependents = defaultdict(list)
        for line in lines:
            record = json.loads(line)
            if record.get("type") != "RULE":
                continue
            rule = record["rule"]
            name = rule["name"]
            asked = [a for a in rule.get("attribute", []) if a["name"] in self.ATTRIBUTES]
            try:
                read = {a["name"]: values(a) for a in asked}
            except UnreadAttribute as error:
                raise UnreadAttribute(f"{name}: {error}") from None
            self.rules[name] = Rule(rule["ruleClass"], read, frozenset(a["name"] for a in asked if a.get("explicitlySpecified")))
            self.dependencies[name] = rule.get("ruleInput", [])
            for label in self.dependencies[name]:
                self.dependents[label].append(name)
            for output in rule.get("ruleOutput", []):
                self.dependencies[output] = [name]
                self.dependents[name].append(output)

    @classmethod
    def load(cls, saved=None):
        """The graph: from the file `saved` names where it exists, else from the query itself (each
        rule's inputs and outputs, each select() flattened, no locations), written to `saved`, where
        given, once the whole answer is read. QueryFailed where Bazel gives no answer, and then
        nothing is written."""
        if saved and os.path.isfile(saved):
            with open(saved) as answer:
                return cls(line for line in answer if line.strip())
        lines = list(query_lines(cls.QUERY, "streamed_jsonproto", cls.FLAGS))
        if saved:
            partial = f"{saved}.{os.getpid()}"
            with open(partial, "w") as answer:
                answer.writelines(f"{line}\n" for line in lines)
            os.replace(partial, saved)
        return cls(lines)

    def _asked(self, attribute):
        if attribute not in self.ATTRIBUTES:
            raise ValueError(f"the query of the graph asks for no attribute {attribute}, only {', '.join(self.ATTRIBUTES)}")

    def has(self, name, attribute):
        """Whether the rule's class has the attribute, which the answer prints for every rule of it."""
        self._asked(attribute)
        return attribute in self.rules[name].values

    def values(self, name, attribute):
        """The attribute of the rule as values() read it at load; () where its class has none."""
        self._asked(attribute)
        return self.rules[name].values.get(attribute, ())

    def explicit(self, name, attribute):
        """Whether the rule's BUILD file sets the attribute (explicitlySpecified)."""
        self._asked(attribute)
        return attribute in self.rules[name].explicit

    def listed(self, name, attribute, pattern):
        """Whether pattern matches the attribute as a query's attr() matches a list, "[a, b]"; False
        where the rule's class has no such attribute, which attr() discards."""
        return self.has(name, attribute) and re.search(pattern, "[" + ", ".join(self.values(name, attribute)) + "]") is not None

    def tests(self):
        """Each test, a manual one too: a rule whose class ends in _test, as Bazel requires of a
        test rule and of no other."""
        return [name for name, rule in self.rules.items() if rule.kind.endswith("_test")]

    @staticmethod
    def closure(labels, edges):
        """The labels and every label reached from them, directly or through others, along edges."""
        seen = set(labels)
        walk = list(seen)
        while walk:
            for label in edges.get(walk.pop(), ()):
                if label not in seen:
                    seen.add(label)
                    walk.append(label)
        return seen

    def reaching(self, label):
        """The label and every rule and output file that holds it, directly or through others:
        rdeps()."""
        return self.closure([label], self.dependents)

    def deps(self, labels):
        """The labels and every label they hold, directly or through others: deps()."""
        return self.closure(labels, self.dependencies)

    def sources(self, labels):
        """Those of the labels that name a source file of the main repository: a label no rule is
        and no rule generates."""
        return {label for label in labels if label.startswith("//") and label not in self.dependencies}

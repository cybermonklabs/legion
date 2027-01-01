"""Native Bazel graph queries and the readers of their answers.

query_lines and query run `bazel query`, QueryFailed says why one gave no answer, expression writes
ordered target patterns as one query, path_of reads a source label as a file's path, label_parts
reads a whole label, bazel_args tokenizes a rule's args with Bazel's Bourne-shell quoting, flag_value
reads a scalar flag of a test's args, named_test_args reads the one test a wrapper's `--test` names,
Graph reads target patterns against labels already queried, values reads a rule's attribute as
RuleGraph's query prints it, and RuleGraph reads what reaches what in the main repository from one
query of every rule.
"""

import json
import os
import re
import shlex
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


def query_lines(text, output="label", flags=(), *, startup_flags=()):
    """Yield each non-empty stripped line `bazel query --output=<output>` prints for the query text,
    in Bazel's order, streaming stdout so large formats (`streamed_jsonproto`) are not buffered
    whole. The text is passed in a --query_file, so no command line limits how long it is (a query
    of thousands of labels); flags go on the command line before it. Startup flags go before
    `query`, for callers that need a batch invocation rather than a persistent Bazel server."""
    bazel = os.environ.get("BAZEL", "bazel")
    with tempfile.NamedTemporaryFile("w", suffix=".query", delete=False) as handle:
        handle.write(text + "\n")
    try:
        with tempfile.TemporaryFile("w+") as errors:
            try:
                process = subprocess.Popen(
                    [bazel, *startup_flags, "query", f"--output={output}", *flags, f"--query_file={handle.name}"],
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


# One part of a label's package or name: ASCII letters, digits and _ . + ~ = , @ -, each of which Bazel allows. Bazel
# allows more (spaces, quotes, brackets, non-ASCII names), and never a backslash, a colon or a control character.
LABEL_PART = r"[A-Za-z0-9_.+~=,@-]+"
LABEL = re.compile(rf"(?:@@?([A-Za-z0-9_.~+-]*))?//((?:{LABEL_PART}(?:/{LABEL_PART})*)?):({LABEL_PART}(?:/{LABEL_PART})*)")


def label_parts(label):
    """(repository, package, name) of a whole label as a query prints one: //package:name, or with @repository or
    @@repository before it; "" is the main repository's, which @// and @@// name too. Only a narrow form is read:
    each part of the package and the name of the characters LABEL_PART allows. None for anything else: no string, a
    relative label, a label with no name, any other character, or a part that is `.` or `..`."""
    match = LABEL.fullmatch(label) if isinstance(label, str) else None
    if match is None:
        return None
    repository, package, name = match.groups()
    if any(part in (".", "..") for part in [*package.split("/"), *name.split("/")]):
        return None
    return repository or "", package, name


MANIFEST_FIELDS = ("dependencies", "devDependencies", "optionalDependencies", "scripts")
MANIFEST_NAMES = ("name", "version", "main", "module")


def manifest_shape(path, data) -> str | None:
    """Why the JSON `data` of the package manifest at `path` is not a shape the checks read, or
    None.

    The rule is strict only in what a reader reads and joins or prints, and silent about the rest.
    So it names: an object; its "workspaces", where it has one, a list of strings or an object
    whose "packages" is one, as Bun writes them; each of its dependencies, devDependencies,
    optionalDependencies and scripts, where it has one, an object of string to string; and its
    name, version, main and module, where it has one, a string. A null, like any other value, is
    no object and no string where one is named, so it is refused there.

    It says nothing of exports: the reader of entry points (casecap.bun_timeouts.workspace_exports)
    walks exports for the string targets it uses and skips every other value, so no shape of
    exports refuses the manifest or ends the run, and the grammar needs no rule here. JSON of
    another shape at a field this rule does name is as unread as a file of broken bytes. The same
    rule judges a manifest of the change base, which no one can fix, so a base that was once wrong
    is a reason naming it rather than the end of the run."""
    if not isinstance(data, dict):
        return f"{path}: its JSON is {naming(data)}, where a manifest is an object"
    if "workspaces" in data:
        workspaces = data["workspaces"]
        if isinstance(workspaces, dict):
            if "packages" not in workspaces:
                return f"{path}: its workspaces object names no packages"
            workspaces = workspaces["packages"]
        if not (isinstance(workspaces, list) and all(isinstance(name, str) for name in workspaces)):
            return f"{path}: its workspaces are {naming(workspaces)}, where a manifest names a list of strings"
    for field in MANIFEST_FIELDS:
        if field not in data:
            continue
        held = data[field]
        if not isinstance(held, dict) or not all(isinstance(name, str) and isinstance(spec, str)
                                                 for name, spec in held.items()):
            return f"{path}: its {field} are {naming(held)}, where a manifest names an object of names to strings"
    for field in MANIFEST_NAMES:
        if field in data and not isinstance(data[field], str):
            return f"{path}: its {field} is {naming(data[field])}, where a manifest names a string"
    return None


def naming(value) -> str:
    """What a value is, for a reason a person reads: a null is named as one, not as NoneType."""
    return "null" if value is None else type(value).__name__


def manifest_of(path, text) -> tuple:
    """(the manifest the text at `path` holds, why it is no manifest or None): the JSON it parses
    to, of the shape manifest_shape requires, with its workspaces a list of strings whichever of
    Bun's two forms it writes."""
    try:
        data = json.loads(text)
    except ValueError as error:
        return (None, f"{path}: it is no JSON this check can read ({error})")
    wrong = manifest_shape(path, data)
    if wrong is not None:
        return (None, wrong)
    workspaces = data.get("workspaces")
    if isinstance(workspaces, dict):
        data = {**data, "workspaces": workspaces["packages"]}
    return (data, None)


LABEL_VARIABLE = re.compile(r"\$\((?:rootpaths?|locations?|execpaths?|rlocationpaths?) ([^)\s]+)\)")


def bazel_args(args) -> list:
    """Tokenize a rule's `args` with Bazel's Bourne-shell quoting, preserving label expansions.
    Raises ValueError on unreadable quoting."""
    words = []
    for argument in args:
        if argument and not any(character in argument for character in "'\"\\ \t"):
            words.append(argument)
            continue
        variables = [match[0] for match in LABEL_VARIABLE.finditer(argument)]
        protected = argument
        for index, variable in enumerate(variables):
            protected = protected.replace(variable, f"\x00{index}\x00", 1)
        lexer = shlex.shlex(protected, posix=True)
        lexer.whitespace = " \t"
        lexer.whitespace_split = True
        lexer.commenters = ""
        tokens = list(lexer)
        for token in tokens:
            for index, variable in enumerate(variables):
                token = token.replace(f"\x00{index}\x00", variable)
            words.append(token)
    return words


def flag_value(args, flag):
    """The last scalar flag value, as two words or `flag=value`, or None when absent.
    Go test and packages/envoy/scripts/database-skips-check.sh, which reads a target's
    -test.run and -test.skip, both replace earlier assignments; keep empty values too.
    Bazel's `$$` is read as `$`."""
    value = None
    for i, arg in enumerate(args):
        if arg == flag and i + 1 < len(args):
            value = args[i + 1].replace("$$", "$")
        elif arg.startswith(flag + "="):
            value = arg.split("=", 1)[1].replace("$$", "$")
    return value


def named_test_args(before):
    """The arguments a wrapper gives its inner Go test for the `--test NAME` in the words before it:
    packages/envoy/scripts/dispatch-build-test.sh runs that one test. They go ahead of the inner's
    own, so a -test.run of the inner replaces them. [] where the words name no test."""
    name = flag_value(before, "--test")
    return ["-test.run", f"^{name}$"] if name else []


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


def values(attribute):
    """Every value a string, label or list attribute of a rule takes, as RuleGraph's query prints
    it: its list, which for a select() holds the values of every branch, as a query's labels()
    reads them, or its one value. () for None, and for a scalar whose select() gives more than one
    value, which the query prints with none (RuleGraph says why). A tuple, so that no caller
    changes the answer it reads."""
    if attribute is None:
        return ()
    if "stringValue" in attribute:
        return (attribute["stringValue"],)
    if "labelKeyedStringDictValue" in attribute:
        return tuple(entry["key"] for entry in attribute["labelKeyedStringDictValue"])
    return tuple(attribute.get("stringListValue", ()))


# What a flattened query prints for the gotags that bazel/go/defs.bzl's _module_gotags gives a test
# with no tags of its own, in a package whose tests compile with testhooks: a select() of testhooks
# beside each .bazelrc configuration's tag, printed as the values of every branch, testhooks once for
# each branch. No list written out names testhooks twice (_module_gotags adds it only where it is missing).
BUILT_GOTAGS_SELECT_MARK = "testhooks"


def built_gotags(gotags):
    """A go_test's gotags, as a flattened query prints them, read as the build outside a --config
    run compiles them: the default branch, testhooks alone, for the select() of
    BUILT_GOTAGS_SELECT_MARK; else the list as written. A run under a configuration adds that
    configuration's tag, as rules_go then compiles the select()'s branch of it."""
    gotags = tuple(gotags)
    return (BUILT_GOTAGS_SELECT_MARK,) if gotags.count(BUILT_GOTAGS_SELECT_MARK) > 1 else gotags


Rule = namedtuple("Rule", "kind attrs line")


def strings(value):
    return isinstance(value, list) and all(isinstance(each, str) for each in value)


def entries(value):
    return isinstance(value, list) and all(
        isinstance(entry, dict) and isinstance(entry.get("key"), str) and isinstance(entry.get("value"), str)
        for entry in value)


# Each key of an attribute that a reader of RuleGraph reads, what it holds and how to tell: bazel_patterns.values,
# size_ratchet (given, shard_count, the native refill's shape), slow_tests, casecap (env_of, bun_timeouts.runner_env,
# stale), go_name_lists, tools/inventory/plan.py, and the jq of bazel/test-inventory.sh. An integer is no bool.
PAYLOADS = {
    "stringValue": ("string", lambda value: isinstance(value, str)),
    "stringListValue": ("list of strings", strings),
    "stringDictValue": ("list of entries that each hold a string key and a string value", entries),
    "labelKeyedStringDictValue": ("list of entries that each hold a string key and a string value", entries),
    "intValue": ("integer", lambda value: type(value) is int),
    "booleanValue": ("boolean", lambda value: type(value) is bool),
    "explicitlySpecified": ("boolean", lambda value: type(value) is bool),
    "nodep": ("boolean", lambda value: type(value) is bool),
    "type": ("string", lambda value: isinstance(value, str)),
    "sourceAspectName": ("string", lambda value: isinstance(value, str)),
    "selectorList": ("object", lambda value: isinstance(value, dict)),
}


# A backslash, a control character or DEL, which Bazel refuses in each part of every label (LabelValidator).
BAZEL_REFUSED = re.compile(r"[\\\x00-\x1f\x7f]")
# The JSON escape of a UTF-16 surrogate. Only such an escape, or a character outside ASCII, gives a line a string that
# is no Unicode text, such as a lone surrogate, which UTF-8 cannot write.
SURROGATE_ESCAPE = re.compile(r"\\u[dD][89a-fA-F]")


def unicode_text(record):
    """Whether each string of record is Unicode text, which UTF-8 can write."""
    try:
        json.dumps(record, ensure_ascii=False).encode()
    except UnicodeEncodeError:
        return False
    return True


def record_problem(record):
    """Why record is no record of a query's answer that RuleGraph reads, or None: an object, whose rule, where its type
    is RULE, is an object with a name and a ruleClass that are strings, a list of attributes that each have a name and
    hold each key of PAYLOADS that they have as PAYLOADS says, and lists of labels as its ruleInput and ruleOutput,
    where it has them. Its name, its inputs and its outputs hold no character that Bazel refuses in a label."""
    if not isinstance(record, dict):
        return "it is no object"
    if record.get("type") != "RULE":
        return None
    rule = record.get("rule")
    if not isinstance(rule, dict) or not isinstance(rule.get("name"), str) or not isinstance(rule.get("ruleClass"), str):
        return "its rule is no object with a name and a ruleClass"
    attributes = rule.get("attribute", [])
    if not isinstance(attributes, list) or not all(isinstance(each, dict) and isinstance(each.get("name"), str)
                                                   for each in attributes):
        return "its attribute is no list of attributes that each have a name"
    for attribute in attributes:
        for key, (what, holds) in PAYLOADS.items():
            if key in attribute and not holds(attribute[key]):
                shown = json.dumps(attribute[key])
                shown = shown if len(shown) <= 40 else f"{shown[:40]}..."
                return f"its attribute {attribute['name']} gives {key} as {shown}, which is no {what}"
    for key in ("ruleInput", "ruleOutput"):
        held = rule.get(key, [])
        if not strings(held):
            return f"its {key} is no list of labels"
    for label in (rule["name"], *rule.get("ruleInput", []), *rule.get("ruleOutput", [])):
        if BAZEL_REFUSED.search(label):
            return f"it names {json.dumps(label)}, which holds a character that Bazel refuses in a label"
    return None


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

    The query asks for ATTRIBUTES, every attribute the graph checks and program readers use,
    so that one answer serves them all: bazel/test-inventory.sh reads it once for its checks and
    names the same file to go_name_lists.py through --rules. A check run by itself asks Bazel
    unless it names a saved answer explicitly.

    Reading an attribute that is not in ATTRIBUTES raises ValueError, since the answer leaves it
    out of every rule and it would read as empty. `rules` is each rule by label; `dependencies` is
    each rule's direct inputs and each output file's rule; `dependents` is the reverse: the rules
    that hold a label, and a rule's output files."""

    QUERY = "//..."
    ATTRIBUTES = ("srcs", "tags", "target_compatible_with", "env", "env_inherit", "args", "data", "size", "timeout",
                  "test", "service", "services", "race", "binaries", "gotags", "gc_goopts", "x_defs", "importpath",
                  "embedsrcs", "shard_count", "embed")
    FLAGS = ("--noproto:locations", "--proto:rule_inputs_and_outputs", "--proto:flatten_selects",
             f"--proto:output_rule_attrs={','.join(ATTRIBUTES)}")

    def __init__(self, lines):
        """ValueError for a line that is no JSON, holds a string that is no Unicode text, or is no record of the shape
        record_problem reads."""
        self.rules = {}
        self.dependencies = {}
        self.dependents = defaultdict(list)
        for line in lines:
            record = json.loads(line)
            if (not line.isascii() or SURROGATE_ESCAPE.search(line)) and not unicode_text(record):
                problem = "it holds a string that is no Unicode text"
            else:
                problem = record_problem(record)
            if problem:
                raise ValueError(f"the rule graph holds {line[:80]!r}, which is no record of a query's answer: {problem}")
            if record.get("type") != "RULE":
                continue
            rule = record["rule"]
            name = rule["name"]
            self.rules[name] = Rule(rule["ruleClass"], {a["name"]: a for a in rule.get("attribute", [])}, line)
            self.dependencies[name] = rule.get("ruleInput", [])
            for label in self.dependencies[name]:
                self.dependents[label].append(name)
            for output in rule.get("ruleOutput", []):
                self.dependencies[output] = [name]
                self.dependents[name].append(output)

    @classmethod
    def load(cls, saved=None, pattern=QUERY, *, startup_flags=()):
        """The graph: from the file `saved` names where it exists, else from the query over
        pattern (each rule's inputs and outputs, each select() flattened, no locations), written
        to `saved`, where given, once the whole answer is read. QueryFailed where Bazel gives no
        answer, and then nothing is written."""
        if saved and os.path.isfile(saved):
            with open(saved) as answer:
                return cls(line for line in answer if line.strip())
        lines = list(query_lines(pattern, "streamed_jsonproto", cls.FLAGS, startup_flags=startup_flags))
        if saved:
            partial = f"{saved}.{os.getpid()}"
            with open(partial, "w") as answer:
                answer.writelines(f"{line}\n" for line in lines)
            os.replace(partial, saved)
        return cls(lines)

    def _attribute(self, name, attribute):
        """The attribute of the rule as the answer prints it, None where its class has none."""
        if attribute not in self.ATTRIBUTES:
            raise ValueError(f"the query of the graph asks for no attribute {attribute}, only {', '.join(self.ATTRIBUTES)}")
        return self.rules[name].attrs.get(attribute)

    def values(self, name, attribute):
        return values(self._attribute(name, attribute))

    def listed(self, name, attribute, pattern):
        """Whether pattern matches the attribute as a query's attr() matches a list, "[a, b]"; False
        where the rule's class has no such attribute, which attr() discards."""
        held = self._attribute(name, attribute)
        return held is not None and re.search(pattern, "[" + ", ".join(values(held)) + "]") is not None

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

"""Native Bazel graph queries and the readers of their answers.

query_lines and query run `bazel query`, QueryFailed says why one gave no answer, expression writes
ordered target patterns as one query, path_of reads a source label as a file's path, bazel_args
tokenizes a rule's args with Bazel's Bourne-shell quoting, flag_value reads a scalar flag of a
test's args, named_test_args reads the one test a wrapper's `--test` names, Graph reads target
patterns against labels already queried, values reads a rule's attribute as RuleGraph's query prints
it, and RuleGraph reads what reaches what in the main repository from one query of every rule.
empty_unloaded makes a change base whose packages do not load readable, for the change that repairs
it; .github/scripts/ci-steps/select-affected-targets.sh and bazel/check-inventory.sh run it as

  bazel_patterns.py empty-unloaded TESTED_TREE [STARTUP_FLAG...]
"""

import ast
import io
import json
import os
import re
import shlex
import signal
import subprocess
import sys
import tempfile
import tokenize
from collections import defaultdict, deque, namedtuple
from contextlib import contextmanager
from pathlib import Path

BUILD_FILES = ("BUILD.bazel", "BUILD")
# Bazel's exit status for a query whose packages do not load, and for one whose repository it could
# not fetch. A full disk, a crash, a signal and a wrong flag each have another.
LOADING_FAILED = 7


class QueryFailed(Exception):
    """A `bazel query` that gave no answer. `reason` is the last ERROR: line of its stderr, else its
    last line, else its exit status, or why Bazel did not start; `stderr` is the whole of its
    stderr; `status` is its exit status, None where it did not start; the message names the query
    too."""

    def __init__(self, text, reason, stderr="", status=None):
        super().__init__(f"bazel query {text[:200]} failed: {reason}")
        self.reason = reason
        self.stderr = stderr
        self.status = status


def query_lines(text, output="label", flags=(), *, startup_flags=()):
    """Yield each non-empty stripped line `bazel query --output=<output>` prints for the query text,
    in Bazel's order, streaming stdout so large formats (`streamed_jsonproto`) are not buffered
    whole. The text is passed in a --query_file, so no command line limits how long it is (a query
    of thousands of labels); flags go on the command line before it. Startup flags go before
    `query`, for callers that need a batch invocation rather than a persistent Bazel server. Where
    an exception stops the read (a signal handler's SystemExit, a reader that stops early), the
    query gets SIGTERM before the wait: a signal that reached only the caller does not reach it."""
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
                rc = process.wait()
            except BaseException:
                process.terminate()
                raise
            finally:
                process.stdout.close()
                if process.poll() is None:
                    try:
                        process.wait(timeout=3)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait()
            if rc != 0:
                errors.seek(0)
                stderr = errors.read()
                lines = [line for line in stderr.splitlines() if line.strip()]
                error_lines = [line for line in lines if line.startswith("ERROR:")]
                raise QueryFailed(text, (error_lines or lines or [f"exit {rc}"])[-1], stderr, rc)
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
    that hold a label, and a rule's output files. `unloaded` names the packages (//package) that
    empty_unloaded emptied before the query, which a saved answer holds as UNLOADED records."""

    QUERY = "//..."
    ATTRIBUTES = ("srcs", "tags", "target_compatible_with", "env", "env_inherit", "args", "data", "size", "timeout",
                  "test", "service", "services", "race", "gotags", "gc_goopts", "x_defs", "importpath",
                  "embedsrcs", "shard_count", "embed")
    FLAGS = ("--noproto:locations", "--proto:rule_inputs_and_outputs", "--proto:flatten_selects",
             f"--proto:output_rule_attrs={','.join(ATTRIBUTES)}")

    def __init__(self, lines):
        self.rules = {}
        self.dependencies = {}
        self.dependents = defaultdict(list)
        self.unloaded = set()
        for line in lines:
            record = json.loads(line)
            if record.get("type") == "UNLOADED":
                self.unloaded.add(record["package"])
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


def package_of(directory):
    """The package of the checkout in the working directory that holds the directory, or None."""
    for place in (directory, *directory.parents):
        if any((place / name).is_file() for name in BUILD_FILES):
            return place
    return None


def load_labels(text):
    """Read literal load labels from the lexical prefix, even if later code is broken."""
    if "load" not in text:
        return
    tokens = deque([(tokenize.NEWLINE, "")], maxlen=5)
    try:
        for token in tokenize.generate_tokens(io.StringIO(text).readline):
            if token.type in {tokenize.COMMENT, tokenize.NL}:
                continue
            tokens.append((token.type, token.string))
            if token.string != "," or len(tokens) != 5:
                continue
            previous, keyword, opener, literal, _ = tokens
            if (previous[0] != tokenize.NEWLINE and previous != (tokenize.OP, ";")
                    or keyword != (tokenize.NAME, "load") or opener != (tokenize.OP, "(")
                    or literal[0] != tokenize.STRING):
                continue
            try:
                label = ast.literal_eval(literal[1])
            except (SyntaxError, ValueError):
                continue
            if isinstance(label, str):
                yield label
    except (tokenize.TokenError, IndentationError):
        return


def root_repository_alias():
    """Read the apparent name of the main repository from its module declaration."""
    module = Path("MODULE.bazel")
    if not module.is_file():
        return ""
    for statement in ast.parse(module.read_text(), filename=str(module)).body:
        match statement:
            case ast.Expr(value=ast.Call(func=ast.Name(id="module"), keywords=keywords)):
                args = {keyword.arg: keyword.value for keyword in keywords}
                if None in args:
                    raise ValueError(f"Cannot read the root repository name from {module}")
                for key in ("repo_name", "name"):
                    value = args.get(key, ast.Constant(""))
                    if not isinstance(value, ast.Constant) or not isinstance(value.value, str):
                        raise ValueError(f"Expected a literal {key} in {module}")
                    if value.value:
                        return value.value
                return ""
    return ""


def loaded_file(label, directory, root_alias):
    """Resolve a local load label to its tracked file path."""
    if label.startswith(("@//", "@@//", f"@{root_alias}//")):
        label = label[label.index("//"):]
    if label.startswith("//"):
        package, colon, name = label[2:].partition(":")
        return Path(package) / (name if colon else Path(package).name)
    if label.startswith("@") or ":" in label.removeprefix(":"):
        return None
    package = package_of(directory)
    return package / label.removeprefix(":") if package is not None else None


def touched_packages(changes):
    """The packages of the checkout in the working directory whose loading reads a path of
    `changes`, which maps each changed path to git's status letter.

    Loading a package reads its BUILD file, the .bzl files that file loads, directly or through
    others, and, for its globs and its borders, which files and packages lie below it."""
    tracked = subprocess.check_output(
        ["git", "ls-files", "-z", "--", *(f":(glob)**/{name}" for name in (*BUILD_FILES, "*.bzl"))], text=True)
    root_alias = root_repository_alias()
    loaders = defaultdict(list)
    for path in tracked.split("\0")[:-1]:
        for label in load_labels(Path(path).read_text()):
            loaded = loaded_file(label, Path(path).parent, root_alias)
            if loaded is not None:
                loaders[str(loaded)].append(path)
    packages = {package_of(Path(path).parent) for path in RuleGraph.closure(changes, loaders)
                if Path(path).name in BUILD_FILES}
    for path, status in changes.items():
        if status != "M":
            directory = Path(path).parent
            packages.add(package_of(directory))
            if Path(path).name in BUILD_FILES:
                packages.add(package_of(directory.parent))
    return sorted(package for package in packages if package is not None)


def fail_to_load(package, startup_flags):
    """Return whether this package fails to load, and raise if Bazel gives no conclusive answer."""
    with tempfile.TemporaryDirectory() as scratch:
        events = Path(scratch, "events.json")
        try:
            for _ in query_lines(f"{package}:all",
                                 flags=(f"--build_event_json_file={events}",), startup_flags=startup_flags):
                pass
        except QueryFailed as error:
            if error.status != LOADING_FAILED or not events.is_file():
                raise
            records = list(map(json.loads, events.read_text().splitlines()))
            if not records or records[-1].get("lastMessage") is not True:
                raise
            finished = [
                event.get("finished", {}).get("exitCode", {}).get("code")
                for event in records if "buildFinished" in event["id"]
            ]
            external_failure = any(
                "aborted" in event and event["id"].get("unconfiguredLabel", {}).get("label", "").startswith("//external:")
                for event in records
            )
            if finished != [LOADING_FAILED] or external_failure:
                raise
            return True
    return False


def stop_probe_server(flags, output):
    server = output / "server"

    def identity():
        try:
            pid = (server / "server.pid.txt").read_text().strip()
        except FileNotFoundError:
            return None
        try:
            stamp = (server / "server.starttime").read_text().strip()
        except FileNotFoundError:
            stamp = ""
        return pid, stamp

    started = identity()
    try:
        subprocess.run([os.environ.get("BAZEL", "bazel"), *flags, "shutdown"],
                       stdout=subprocess.DEVNULL, check=True, timeout=6)
    finally:
        running = started or identity()
        if running is not None:
            helper = Path(__file__).absolute().parents[1] / ".github/scripts/ci-comparison.sh"
            subprocess.run(["bash", "-ec", 'source "$1"; ci_comparison_force_stop "$2" "$3" "$4"',
                            "base-probes", str(helper), *running, str(output)], check=True)


@contextmanager
def package_probe_flags(startup_flags, package_count):
    """Own the query client and any server used for probes in the scratch base."""
    if not package_count:
        yield startup_flags
        return

    with tempfile.TemporaryDirectory(prefix="base-probes-") as private:
        flags = startup_flags
        if package_count > 1 and "--batch" in flags:
            flags = tuple(flag for flag in flags if flag != "--batch") + ("--nobatch", "--max_idle_secs=60")
        output_flags = [flag.split("=", 1)[1] for flag in flags if flag.startswith("--output_base=")]
        output = Path(output_flags[-1] if output_flags else private).resolve()
        flags = tuple(flag for flag in flags if not flag.startswith("--output_base="))
        flags += (f"--output_base={output}",)
        persistent = "--batch" not in flags
        cleanup_started = False

        def cleanup_server():
            nonlocal cleanup_started
            mask = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGTERM})
            cleanup_started = True
            try:
                stop_probe_server(flags, output)
            finally:
                signal.pthread_sigmask(signal.SIG_SETMASK, mask)

        def interrupted(signum, _frame):
            raise SystemExit(128 + signum)

        handler = signal.signal(signal.SIGTERM, interrupted)
        try:
            try:
                yield flags
            finally:
                if persistent:
                    cleanup_server()
        except SystemExit:
            if persistent and not cleanup_started:
                cleanup_server()
            raise
        finally:
            signal.signal(signal.SIGTERM, handler)


def empty_unloaded(tested, startup_flags=()):
    """Empty the BUILD files of the packages that keep the checkout in the working directory from
    loading, and return those packages (//package). Leave every package intact if a probe is
    inconclusive.

    The checkout is a scratch copy of a change base, and `tested` is the tree of the change, which
    loads. So whatever keeps the base from loading is something the change repairs: the packages in
    question are those whose loading reads a path that differs in `tested`. Bazel must find that they
    do not load. An emptied package still ends its parent's globs. The caller reads the base again,
    and that query succeeds only if nothing else was wrong with it."""
    base = subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip()
    words = subprocess.check_output(
        ["git", "-C", str(tested), "diff", "--name-status", "--no-renames", "-z", base, "--"], text=True).split("\0")
    touched = touched_packages(dict(zip(words[1::2], words[::2])))
    unloaded = {}
    with package_probe_flags(startup_flags, len(touched)) as probe_flags:
        for package in touched:
            label = f"//{'' if package == Path() else package}"
            if fail_to_load(label, probe_flags):
                unloaded[label] = package
    for package in unloaded.values():
        for name in BUILD_FILES:
            if (package / name).is_file():
                (package / name).write_text("")
    return list(unloaded)


if __name__ == "__main__":
    if len(sys.argv) < 3 or sys.argv[1] != "empty-unloaded":
        sys.exit("usage: bazel_patterns.py empty-unloaded TESTED_TREE [STARTUP_FLAG...]")
    try:
        emptied = empty_unloaded(sys.argv[2], sys.argv[3:])
    except QueryFailed as error:
        sys.exit(str(error))
    if not emptied:
        sys.exit("The change repairs no package that keeps its base from loading, so the base stays unread.")
    print("\n".join(emptied))

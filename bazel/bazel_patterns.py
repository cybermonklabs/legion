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

BAZEL names the Bazel command (default: bazel).
"""

from contextlib import ExitStack, closing, contextmanager
import filecmp
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


class QueryFailed(Exception):
    """A `bazel query` that gave no answer. `reason` is the last ERROR: line of its stderr, else its
    last line, else its exit status, or why Bazel did not start; the message names the query too."""

    def __init__(self, text, reason, returncode=None, stderr=b""):
        super().__init__(f"bazel query {text[:200]} failed: {reason}")
        self.reason = reason
        self.returncode = returncode
        self.stderr = stderr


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


class BackendUnusable(Exception):
    """The query boundary cannot supply a native answer, not a native query refusal."""


class RecordMissing(BackendUnusable):
    """The record does not contain the requested native invocation."""


class RecordInvalid(BackendUnusable):
    """A published record is incomplete or does not describe the requested invocation."""


class RecordingFailed(BackendUnusable):
    """A live invocation could not be recorded completely and consistently."""

    def __init__(self, reason):
        # A checker can catch this exception or print a traceback; preparation must still know
        # its answers are incomplete. A dot-entry also prevents repository publication.
        if os.environ.get("BAZEL_PATTERNS_BACKEND") == "record":
            staging = os.environ.get("BAZEL_PATTERNS_STAGING")
            if staging and Path(staging).is_absolute():
                try:
                    root = Path(staging)
                    root.mkdir(parents=True, exist_ok=True)
                    with (root / ".recording-failed").open("a") as marker:
                        marker.write(reason + "\n")
                except OSError as error:
                    reason += f" (cannot write recording failure marker: {error})"
        super().__init__(reason)


# Bazel 8.9.0: https://bazel.build/versions/8.9.0/run/scripts#exit-codes
# Record only a completed answer about the queried tree:
#   0 success; 3 partial query success with BUILD errors; 7 command/query failure.
# These describe a broken invocation, not a query refusal:
#   1 build failure (not a query answer); 2 bad CLI/environment; 8 interruption;
#   9 server lock; 32 external environment; 33 OOM; 36 local environment;
#   37 internal error; 38/45 BES error; 39 remote-cache blob eviction.
# Reserved codes (34/35, 41-44, 47, 49), signals and every unknown code are also
# unusable. Live mode deliberately retains its historical QueryFailed behavior.
QUERY_RECORD_STATUSES = frozenset((0, 3, 7))


def _backend():
    mode = os.environ.get("BAZEL_PATTERNS_BACKEND", "live")
    staging = os.environ.get("BAZEL_PATTERNS_STAGING")
    record = os.environ.get("BAZEL_PATTERNS_RECORD")
    if mode not in ("live", "record", "replay"):
        raise BackendUnusable(f"invalid BAZEL_PATTERNS_BACKEND: {mode!r}")
    if staging is not None and mode != "record":
        raise BackendUnusable("BAZEL_PATTERNS_STAGING is record-only")
    if record is not None and mode != "replay":
        raise BackendUnusable("BAZEL_PATTERNS_RECORD is replay-only")
    if mode == "record":
        if not staging or not Path(staging).is_absolute():
            raise BackendUnusable("record mode requires an absolute BAZEL_PATTERNS_STAGING")
        return mode, Path(staging)
    if mode == "replay":
        if not record or Path(record).is_absolute() or ".." in Path(record).parts:
            raise BackendUnusable("replay mode requires a relative BAZEL_PATTERNS_RECORD without '..'")
        return mode, Path(record)
    return mode, None


def _request(tool, args, text):
    request = json.dumps(
        {"tool": tool, "args": list(args), "input": text},
        sort_keys=True, separators=(",", ":"), ensure_ascii=True,
    ).encode("ascii")
    return request, hashlib.sha256(request).hexdigest()


def _record_status(tool, status):
    # Failed Git inventory or HEAD reads supply no tree answer; record only successful calls.
    return status in QUERY_RECORD_STATUSES if tool == "bazel" else status == 0


def _record_entry(root, request, key, tool):
    entry = root / key
    description = f"{request.decode('ascii')} (key {key})"
    try:
        if not entry.exists():
            raise RecordMissing(f"{root}: missing native request {description}")
        if not entry.is_dir():
            raise RecordInvalid(f"{entry}: not a record directory for {description}")
        if (entry / "request").read_bytes() != request:
            raise RecordInvalid(f"{entry}: request differs from {description}")
        status_bytes = (entry / "status").read_bytes()
        status = int(status_bytes)
        if status_bytes != f"{status}\n".encode("ascii") or not _record_status(tool, status):
            raise RecordInvalid(f"{entry}: invalid native status for {description}")
        expected = {"request", "status", "stdout"} | ({"stderr"} if status else set())
        if {path.name for path in entry.iterdir()} != expected:
            raise RecordInvalid(f"{entry}: incomplete or unexpected files for {description}")
        stderr = (entry / "stderr").read_bytes() if status else b""
        return entry, status, stderr
    except (OSError, ValueError) as error:
        raise RecordInvalid(f"{entry}: unreadable native record for {description}: {error}") from error


def _publish(partial, root, request, key, tool):
    entry = root / key
    try:
        os.rename(partial, entry)
        return
    except OSError:
        if not entry.exists():
            raise
    # Another invocation may have published this request, but it must still have run live.
    # Compare file contents in chunks, never buffer a whole-repository stdout.
    try:
        _record_entry(root, request, key, tool)
    except BackendUnusable as error:
        raise RecordingFailed(f"cannot repeat native request {key}: {error}") from error
    names = {path.name for path in partial.iterdir()}
    if {path.name for path in entry.iterdir()} != names:
        raise RecordingFailed(f"native status/stderr changed for {request.decode('ascii')} (key {key})")
    for name in names:
        if not filecmp.cmp(partial / name, entry / name, shallow=False):
            raise RecordingFailed(
                f"native bytes changed in {name} for {request.decode('ascii')} (key {key})"
            )


class _RecordingReader(io.RawIOBase):
    """Tee exact bytes as readers consume stdout; EOF distinguishes completion from close."""

    def __init__(self, source, sink=None):
        super().__init__()
        self.source = source
        self.sink = sink
        self.eof = False

    def readable(self):
        return True

    def readinto(self, buffer):
        count = self.source.readinto1(buffer)
        if not count:
            self.eof = True
            return 0
        if self.sink is not None and self.sink.write(memoryview(buffer)[:count]) != count:
            raise RecordingFailed("short write while recording native stdout")
        return count


class _Answer:
    def __init__(self, stdout):
        self.stdout = stdout
        self.returncode = None
        self.stderr = b""


@contextmanager
def _answer(tool, args, text):
    mode, root = _backend()
    request, key = _request(tool, args, text) if mode != "live" else (None, None)
    try:
        with ExitStack() as stack:
            if mode == "replay":
                entry, status, stderr = _record_entry(root, request, key, tool)
                try:
                    source = stack.enter_context((entry / "stdout").open("rb"))
                except OSError as error:
                    raise RecordInvalid(f"{entry}: unreadable stdout: {error}") from error
                answer = _Answer(source)
                yield answer
                answer.returncode, answer.stderr = status, stderr
                return

            partial = None
            sink = None
            if mode == "record":
                root.mkdir(parents=True, exist_ok=True)
                partial = Path(stack.enter_context(tempfile.TemporaryDirectory(
                    prefix=f".{key}.partial-", dir=root,
                )))
                (partial / "request").write_bytes(request)
                sink = stack.enter_context((partial / "stdout").open("wb"))
                errors = stack.enter_context((partial / "stderr").open("w+b"))
            else:
                errors = stack.enter_context(tempfile.TemporaryFile("w+b"))
            command = [os.environ.get("BAZEL", "bazel") if tool == "bazel" else tool, *args]
            if tool == "bazel":
                handle = stack.enter_context(tempfile.NamedTemporaryFile("w", suffix=".query"))
                handle.write(text + "\n")
                handle.flush()
                command.append(f"--query_file={handle.name}")
            try:
                process = subprocess.Popen(command, stdout=subprocess.PIPE, stderr=errors)
            except OSError as error:
                if mode == "record":
                    raise RecordingFailed(f"{command[0]} does not run for request {key}: {error}") from error
                if tool == "bazel":
                    raise QueryFailed(text, f"{command[0]} does not run: {error}") from error
                raise
            reader = _RecordingReader(process.stdout, sink)
            output = io.BufferedReader(reader)
            answer = _Answer(output)
            try:
                yield answer
                if not reader.eof:
                    return
                answer.returncode = process.wait()
                if answer.returncode:
                    errors.seek(0)
                    answer.stderr = errors.read()
                if mode == "record":
                    if not _record_status(tool, answer.returncode):
                        raise RecordingFailed(
                            f"unusable native exit {answer.returncode} for "
                            f"{request.decode('ascii')} (key {key})"
                        )
                    sink.close()
                    errors.close()
                    if not answer.returncode:
                        (partial / "stderr").unlink()
                    (partial / "status").write_bytes(f"{answer.returncode}\n".encode("ascii"))
                    _publish(partial, root, request, key, tool)
            finally:
                # The graph checks exhaust query()/query_lines() (closures walks every edge).
                # An early close is incomplete, not an answer to replay. Do not drain a producer
                # that may never finish: mark it before reaping, while live mode stays unchanged.
                if mode == "record" and not reader.eof:
                    RecordingFailed(f"stdout closed before EOF for {request.decode('ascii')} (key {key})")
                output.close()
                process.stdout.close()
                if process.poll() is None:
                    process.kill()
                process.wait()
    except OSError as error:
        if mode == "record":
            raise RecordingFailed(f"cannot record {request.decode('ascii')} (key {key}): {error}") from error
        if mode == "replay":
            raise RecordInvalid(f"cannot replay {request.decode('ascii')} (key {key}): {error}") from error
        raise


def rule_attr_options(attrs):
    """Query options for only the named rule attributes, without source locations."""
    return ("--noproto:locations", "--proto:output_rule_attrs=" + ",".join(attrs))


def require_rule_attrs(rule, names):
    """The required attribute objects, including objects whose native values are empty."""
    attributes = {attribute.get("name"): attribute for attribute in rule.get("attribute", [])}
    required = {}
    for name in names:
        if name not in attributes:
            raise ValueError(f"{rule.get('name', '')}: query rule is missing required attribute object {name!r}")
        required[name] = attributes[name]
    return required


def _query_args(output, options):
    if isinstance(options, str):
        raise BackendUnusable("query options must be a sequence of arguments, not a string")
    options = tuple(options)
    if any(not isinstance(option, str) for option in options):
        raise BackendUnusable(f"invalid query options: {options!r}")
    return ("query", f"--output={output}", *options)


def _check_query(text, answer):
    if answer.returncode:
        with io.TextIOWrapper(io.BytesIO(answer.stderr)) as errors:
            lines = [line for line in errors.read().splitlines() if line.strip()]
        error_lines = [line for line in lines if line.startswith("ERROR:")]
        raise QueryFailed(
            text, (error_lines or lines or [f"exit {answer.returncode}"])[-1],
            answer.returncode, answer.stderr,
        )


def query_output(text, output="label", options=()):
    """Yield unstripped text lines, including empty root-package lines, with native refusals."""
    with _answer("bazel", _query_args(output, options), text) as answer:
        with io.TextIOWrapper(answer.stdout) as stdout:
            yield from stdout
    _check_query(text, answer)


def query_lines(text, output="label", options=()):
    """Yield non-empty stripped lines in native order, streaming even large query outputs.

    The exact expression is transported in a query file, without command-line length limits.
    Close an unfinished iterator to reap its subprocess; record mode marks that run incomplete.
    """
    with closing(query_output(text, output=output, options=options)) as lines:
        for line in lines:
            stripped = line.strip()
            if stripped:
                yield stripped


def query(text, output="label", options=()):
    """The stripped, non-empty query lines in Bazel's order, retaining duplicates."""
    return list(query_lines(text, output=output, options=options))


def git_ls_files():
    """Git's native quoted inventory, as text, through the same live/record/replay boundary."""
    with _answer("git", ("ls-files",), "") as answer:
        with io.TextIOWrapper(answer.stdout) as stdout:
            text = stdout.read()
    if answer.returncode:
        raise subprocess.CalledProcessError(answer.returncode, ["git", "ls-files"], text, answer.stderr)
    return text


def git_head():
    """Git's verified HEAD, as native text, through the live/record/replay boundary."""
    args = ("rev-parse", "--verify", "HEAD")
    with _answer("git", args, "") as answer:
        with io.TextIOWrapper(answer.stdout) as stdout:
            text = stdout.read()
    if answer.returncode:
        raise subprocess.CalledProcessError(answer.returncode, ["git", *args], text, answer.stderr)
    return text


def _main(argv):
    """Raw-byte shell interface. Only native exits can take the shell's refusal fallback."""
    try:
        if argv == ["ls-files"]:
            tool, args, text = "git", ("ls-files",), ""
        elif argv == ["head"]:
            tool, args, text = "git", ("rev-parse", "--verify", "HEAD"), ""
        elif argv and argv[0] == "query" and "--" in argv:
            separator = argv.index("--")
            flags, expressions = argv[1:separator], argv[separator + 1:]
            if len(expressions) != 1:
                raise BackendUnusable("query requires one expression after '--'")
            output = "label"
            options = []
            for flag in flags:
                if flag.startswith("--output="):
                    output = flag.split("=", 1)[1]
                else:
                    options.append(flag)
            tool, args, text = "bazel", _query_args(output, options), expressions[0]
        else:
            raise BackendUnusable("usage: bazel_patterns.py query [--output=FORMAT] [OPTION...] -- TEXT | ls-files | head")
        with _answer(tool, args, text) as answer:
            shutil.copyfileobj(answer.stdout, sys.stdout.buffer)
            sys.stdout.buffer.flush()
        if answer.stderr:
            sys.stderr.buffer.write(answer.stderr)
            sys.stderr.buffer.flush()
        if answer.returncode < 0:
            raise BackendUnusable(f"native process died from signal {-answer.returncode}")
        return answer.returncode
    except KeyboardInterrupt:
        print("bazel_patterns.py: native invocation interrupted", file=sys.stderr)
        return 70
    except Exception as error:
        print(f"bazel_patterns.py: {error}", file=sys.stderr)
        return 70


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
    sys.exit(_main(sys.argv[1:]))

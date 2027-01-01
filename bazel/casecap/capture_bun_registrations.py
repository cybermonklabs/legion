"""Capture Bun registrations from public Bazel test actions at two Git snapshots."""

import argparse
from contextlib import contextmanager, suppress
import fcntl
from hashlib import sha256
from inspect import signature
import json
import os
from pathlib import Path, PurePosixPath
import re
import runpy
import signal
import stat
import subprocess
import sys
import tempfile
import threading
from urllib.parse import unquote, urlsplit
from uuid import uuid4


DRIVER = "bazel/casecap/capture_bun_registrations.py"
GRAPH_READER = "bazel/bazel_patterns.py"
RECEIPT_READER = "bazel/casecap/registrations.py"
WORKFLOW_FILES = ("base.snapshot", "head.snapshot", "manifest.json", "packages.json")
GRAPH_QUERY = "//..."
BUN_VERSION = "1.4.4"
OUTPUT = "test.outputs/registrations.json"
DISCOVERY_OUTPUT = "test.outputs/discovery.json"
DISCOVERY_ENV = "LEGION_BUN_REGISTRATION_DISCOVERY"
DISCOVERY_METADATA = "LEGION_BUN_DISCOVERY"
EVIDENCE_FIELDS = {"format", "target", "bun", "directory", "arguments", "entries"}
RECORDER = ("bazel/bun/registration-mode.sh", "bazel/bun/registrations.ts")
TRUSTED_TIMEOUT = "bazel/bun/case-timeout.sh"
GLOBAL_LAUNCH_INPUTS = {"MODULE.bazel", "MODULE.bazel.lock", "REPO.bazel", "WORKSPACE", "WORKSPACE.bazel", ".bazelrc", ".bazelversion"}
# The packages where an UNKNOWN fails the action check. Elsewhere it is a notice.
UNKNOWN_FAILS_PACKAGES = "bazel/casecap/unknown-fails-packages.txt"
LEGACY_DIGESTS = {
    "bazel/bun/runner.sh": "0982136ddf2211c102f3b10fd6234365b53238c6b59993aeec7d2d0992476076",
    "bazel/bun/defs.bzl": "4918e37d80f547bb7f4312be7ccf96d1363f149acc2524cea7bff371c4f9e718",
    "bazel/bun/BUILD.bazel": "1885b669dbb4c778b781bb8a71715298a5483dfff0b9c1c8d482f08140cb1188",
}
MODE_CALL = (b'  source "${case_preload%/*}/case-timeout.sh"\n', b'  capped_command "$@" || exit $?\n')
BRIDGE_REGIONS = {
    "bazel/bun/runner.sh": (
        (b'  echo "runner.sh: --check reads the run\'s JUnit report, so it takes --junit" >&2\n  exit 2\nfi\n',
         b'  [[ -x "$case_checker" && -f "$case_preload" && -n "${LEGION_CASE_CAP_TARGET:-}" ]] ||\n'),
        (b'  excludes=()\n  if [ "$junit" = true ]; then\n',
         b'      if [[ "$path" == "$TEST_SRCDIR/_main/"* ]]; then\n'),
        (b'if [ -n "${BUN_RUNNER_BEFORE:-}" ]; then\n', b'cd "$ws/$directory"\n'),
        MODE_CALL,
    ),
    "bazel/bun/defs.bzl": (
        (b'    if junit:\n        for key in ', b'    if before:\n        env["BUN_RUNNER_BEFORE"]'),
        (b'    named = {}\n', b'    case_data.append("//bazel/bun:case-hook.ts")\n'),
    ),
    "bazel/bun/BUILD.bazel": (
        (b'        "proof_sdk_offline.bzl",\n',
         b'        "testdata/registry.mjs",\n    ],\n    visibility = ["//visibility:public"],\n'),
    ),
}
RUNNER = "//bazel/bun:runner.sh"
BUN = "$(rlocationpath @bun//:bun)"
PUBLIC_LABEL = "LEGION_CASE_CAP_TARGET"


class CaptureError(Exception):
    """Evidence is absent, inconsistent, or outside the supported capture protocol."""


_OCTAL = frozenset(b"01234567")


def tree_entries(tree, size, where):
    """Yield the (mode, name, object id) of each entry of the bytes of a Git tree whose ids take `size` bytes, as
    git's tree reader reads them (decode_tree_entry in tree-walk.c). The mode is the canonical one that `git ls-tree`
    prints, as six octal digits: 040000 for a directory, 100644 or 100755 for a file, 120000 for a symbolic link
    and 160000 for anything else. An entry that git refuses raises ValueError naming `where`: an entry cut short,
    a mode that is empty or not octal, or an empty name."""
    position = 0
    while position < len(tree):
        space = tree.find(b" ", position)
        end = tree.find(b"\0", position)
        if end < 0 or end + 1 + size > len(tree):
            raise ValueError(f"{where} is cut short")
        if not position < space < end or not set(tree[position:space]) <= _OCTAL:
            raise ValueError(f"{where} has a malformed mode in an entry")
        if space + 1 == end:
            raise ValueError(f"{where} has an entry with an empty name")
        # git keeps the mode in 16 bits, then makes it canonical (canon_mode in cache.h).
        mode = int(tree[position:space], 8) & 0xFFFF
        kind = mode & 0o170000
        if kind == 0o100000:
            mode = 0o100755 if mode & 0o100 else 0o100644
        elif kind not in (0o120000, 0o040000):
            mode = 0o160000
        else:
            mode = kind
        yield b"%06o" % mode, tree[space + 1:end], tree[end + 1:end + 1 + size].hex()
        position = end + 1 + size


class GitProcessError(subprocess.CalledProcessError):
    """`git cat-file --batch` ended, or wrote an answer that GitRevisions cannot follow. It is a CalledProcessError,
    so the checks report it as they report a git command that failed: as an UNKNOWN of the whole run, which fails
    in every package, and not as an UNKNOWN about one target."""

    def __init__(self, message, returncode=None):
        super().__init__(returncode, list(GitRevisions.COMMAND))
        self.message = message

    def __str__(self):
        return self.message


class GitRevisions:
    """Read Git revisions through one `git cat-file --batch -z` process, started at the first read, in the
    repository of the directory `root` (by default the working directory).

    The action check reads its two revisions in about fifteen steps: their file lists, the files it compares,
    the tree ids, the recorder and the changed paths. This driver reads its snapshots in as many: their ids, file
    lists and changed paths, and the trusted files it runs. A git process for each step took up to a second to
    start on a loaded machine. The class lives here because this driver runs alone, copied out of the trusted base
    with `python3 -I`, and the checks import it from here. Use it as a context manager or call close(), which ends
    the process. The names go to git ended by NUL bytes (`-z`), so a name that holds a newline or ends in a
    carriage return reads as itself."""

    COMMAND = ("git", "cat-file", "--batch", "-z")
    _OBJECT = re.compile(rb"([0-9a-f]{40}|[0-9a-f]{64}) (blob|tree|commit|tag) ([0-9]+)\n")
    # From Git 2.51, git answers a path that names a gitlink with `<oid> submodule` (builtin/cat-file.c).
    _GITLINK = re.compile(rb"(?:[0-9a-f]{40}|[0-9a-f]{64}) submodule\n")

    def __init__(self, root=None):
        self.root = root
        self.process = None
        self.listings = {}

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()

    def close(self):
        if self.process is not None:
            self._discard()

    def _discard(self):
        """Stop using the process and return its exit status. Its pipes close before the wait, so a process that
        still has answers to write ends instead of waiting for a reader."""
        process, self.process = self.process, None
        with suppress(OSError):
            process.stdin.close()
        process.stdout.close()
        return process.wait()

    def objects(self, names):
        """The (kind, id, bytes) of each object that a name of `names` gives, in order. A name that gives no
        object raises ValueError, after every answer of the batch is read, so the process stays in step with its
        answers. When git ends, or writes an answer this reader cannot follow, the process is killed and
        GitProcessError is raised."""
        names = list(names)
        if not names:
            return []
        if any("\0" in name for name in names):
            raise ValueError("git cannot read a name that holds a NUL byte")
        if self.process is None:
            self.process = subprocess.Popen(self.COMMAND, cwd=self.root, stdin=subprocess.PIPE,
                                            stdout=subprocess.PIPE)
        process = self.process
        # git answers each name before it reads the next one, and stops while its output pipe is full. A writer
        # thread sends the names while this thread reads the answers, so a batch larger than a pipe cannot stop
        # both processes.
        writer = threading.Thread(target=self._send, args=(process, "".join(f"{name}\0" for name in names).encode()))
        writer.start()
        try:
            answers = [self._receive(process, name) for name in names]
        except BaseException as error:
            # The answers after this one cannot be matched to their names any more. Kill the process, so that
            # neither the writer nor close() waits for it.
            process.kill()
            writer.join()
            returncode = self._discard()
            if isinstance(error, GitProcessError):
                error.returncode = returncode
            raise
        writer.join()
        for answer in answers:
            if isinstance(answer, ValueError):
                raise answer
        return answers

    @staticmethod
    def _send(process, data):
        try:
            process.stdin.write(data)
            process.stdin.flush()
        except BrokenPipeError:
            pass  # _receive reports that the process ended.

    def _receive(self, process, name):
        echo = name.encode()
        header = process.stdout.readline()
        if b"\n" in echo and header == echo.partition(b"\n")[0] + b"\n":
            # git echoes a name that gives no object, newlines and all: read the rest of the echo.
            for _ in range(echo.count(b"\n")):
                line = process.stdout.readline()
                header += line
                if not line.endswith(b"\n"):
                    break
        if not header.endswith(b"\n"):
            raise GitProcessError(f"git cat-file ended before it read {name}")
        if header in (echo + b" missing\n", echo + b" ambiguous\n") or self._GITLINK.fullmatch(header):
            return ValueError(f"{name}: {header.rsplit(b' ', 1)[1].decode().strip()}")
        answer = self._OBJECT.fullmatch(header)
        if answer is None:
            raise GitProcessError(f"git cat-file answered {name} with {header[:200]!r}, which this reader cannot "
                                  "follow")
        oid, kind, size = answer[1], answer[2], int(answer[3])
        data = process.stdout.read(size + 1)
        if len(data) != size + 1:
            raise GitProcessError(f"git cat-file ended inside {name}")
        if not data.endswith(b"\n"):
            raise GitProcessError(f"git cat-file wrote more than the {size} bytes it gave for {name}")
        return kind.decode(), oid.decode(), data[:-1]

    def tree_id(self, revision):
        return self.objects([f"{revision}^{{tree}}"])[0][1]

    def listing(self, revision):
        """Map each path in the tree of `revision`, below every directory, to its mode and object id: the
        paths and the canonical modes that `git ls-tree -r` lists. A tree that git's tree reader refuses raises
        ValueError, as do a directory entry that names no tree and a path whose name is no UTF-8 text."""
        [(_, root, data)] = self.objects([f"{revision}^{{tree}}"])
        if root not in self.listings:
            result, level = {}, [("", root, data)]
            while level:
                directories = []
                for prefix, oid, tree in level:
                    for mode, name, entry in tree_entries(tree, len(root) // 2, f"{revision}: tree {oid}"):
                        path = prefix + name.decode()
                        if mode == b"040000":
                            directories.append((f"{path}/", entry))
                        else:
                            result[path] = mode, entry
                answers = self.objects(entry for _, entry in directories)
                for (path, entry), (kind, _, _) in zip(directories, answers, strict=True):
                    if kind != "tree":
                        raise ValueError(f"{revision}: {path} names {kind} {entry}, not a tree")
                level = [(prefix, entry, tree) for (prefix, entry), (_, _, tree) in zip(directories, answers)]
            self.listings[root] = result
        return self.listings[root]

    def tracked(self, revision):
        return set(self.listing(revision))

    def changed(self, base, head):
        """The paths whose mode or object differ between the two revisions, or that only one of them has:
        the paths that `git diff --name-only --no-renames` lists."""
        before, after = self.listing(base), self.listing(head)
        return {path for path in before.keys() | after.keys() if before.get(path) != after.get(path)}

    def files(self, revision, paths, problems=None):
        """The text of each path of `paths` at `revision`, read as the head's files are read: bytes whose
        text this check cannot read are a reason naming that path, recorded in `problems` where a
        caller gives one, and the file is left out rather than ending the run. The base is history
        and no one can fix it."""
        paths = sorted(paths)
        result = {}
        for path, (kind, _, raw) in zip(paths, self.objects(f"{revision}:{path}" for path in paths), strict=True):
            if kind != "blob":
                raise ValueError(f"{revision}:{path}: expected a blob")
            try:
                result[path] = raw.decode()
            except UnicodeDecodeError as error:
                if problems is None:
                    raise ValueError(f"{revision}:{path}: its bytes are no UTF-8 text ({error.reason})") from None
                problems.append(f"{revision}:{path}: its bytes are no UTF-8 text ({error.reason}), so this "
                                "comparison reads none of it, and every other finding stands")
        return result

    def blobs(self, revision, paths):
        """The bytes of each path of `paths` at `revision`, in order."""
        answers = self.objects(f"{revision}:{path}" for path in paths)
        for path, (kind, _, _) in zip(paths, answers, strict=True):
            if kind != "blob":
                raise ValueError(f"{revision}:{path}: expected a blob")
        return [raw for _, _, raw in answers]


def git(root, *args):
    return subprocess.check_output(["git", "-C", root, *args])


def git_id(revisions, revision, kind):
    """The id of the `kind` object that `revision` names, as `git rev-parse --verify <revision>^{<kind>}` prints
    it, read through `revisions`, a GitRevisions."""
    [(_, oid, _)] = revisions.objects([f"{revision}^{{{kind}}}"])
    return oid


def listed_mode(revisions, commit, name):
    """The mode of the entry that `git ls-tree <commit> -- <name>` lists: a file's canonical mode, 040000 for a
    directory, or None where `commit` has no `name`."""
    listing = revisions.listing(commit)
    if name in listing:
        return listing[name][0]
    return b"040000" if any(path.startswith(f"{name}/") for path in listing) else None


def read_blob(revisions, commit, name):
    mode = listed_mode(revisions, commit, name)
    if mode is None:
        raise CaptureError(f"{name} is missing at {commit}")
    if mode not in (b"100644", b"100755"):
        raise CaptureError(f"{name} at {commit} is not a regular file")
    [(_, _, data)] = revisions.objects([revisions.listing(commit)[name][1]])
    return data


def region(source, before, after, name):
    if source.count(before) != 1 or source.count(after) != 1:
        raise CaptureError(f"{name} does not have the supported instrumentation anchors")
    start = source.index(before) + len(before)
    end = source.index(after)
    if start > end:
        raise CaptureError(f"{name} has out-of-order instrumentation anchors")
    return start, end


def packages_at(revisions, commit):
    return {path.rpartition("/")[0] for path in revisions.listing(commit)
            if path.rpartition("/")[2] in ("BUILD", "BUILD.bazel")}


def unknown_list(revisions, commit):
    """The package paths that the UNKNOWN list names at `commit`, none when it is absent. The action check
    reads and validates the same lines."""
    if listed_mode(revisions, commit, UNKNOWN_FAILS_PACKAGES) is None:
        return set()
    lines = (line.strip() for line in read_blob(revisions, commit, UNKNOWN_FAILS_PACKAGES).decode().splitlines())
    return {line for line in lines if line and not line.startswith("#")}


def changed_packages(revisions, base, head, package_sets, graphs):
    # The paths that `git diff --name-only --no-renames <base> <head>` lists.
    changed = revisions.changed(base, head)
    packages = set()
    # An UNKNOWN fails in a package that the change adds to the list, so that package's actions are compared.
    # Taking a package off the list changes nothing, because the base's list still applies.
    added = (unknown_list(revisions, head) - unknown_list(revisions, base) if UNKNOWN_FAILS_PACKAGES in changed
             else set())
    for known, graph in zip(package_sets, graphs, strict=True):
        packages.update(package for package in known
                        if any(package == path or package.startswith(f"{path}/") for path in added))
        seeds = set()
        tests = set(graph.tests())
        build_packages = set()
        for path in changed:
            if path in GLOBAL_LAUNCH_INPUTS or path.endswith(".bzl") and path not in BRIDGE_REGIONS:
                packages.update(label[2:].partition(":")[0] for label in tests if label.startswith("//"))
            directory = PurePosixPath(path).parent
            for parent in (directory, *directory.parents):
                package = "/".join(parent.parts)
                if package not in known:
                    continue
                packages.add(package)
                label = f"//{package}:{PurePosixPath(path).relative_to(parent)}"
                if path not in BRIDGE_REGIONS and path not in RECORDER and path != TRUSTED_TIMEOUT:
                    seeds.add(label)
                if PurePosixPath(path).name in {"BUILD.bazel", "BUILD"} and path not in BRIDGE_REGIONS:
                    build_packages.add(package)
                break
        seeds.update(label for label in graph.rules if label[2:].partition(":")[0] in build_packages)
        packages.update(label[2:].partition(":")[0]
                        for label in graph.closure(seeds, graph.dependents) & tests if label.startswith("//"))
    return packages


def graph_query(reader, startup, query_file):
    flags = (flag + ",local" if flag.startswith("--proto:output_rule_attrs=") else flag
             for flag in reader.FLAGS)
    return [*startup, "query", "--output=streamed_jsonproto", *flags, f"--query_file={query_file}"]


def query_packages(reader, tree, startup, packages, query_file):
    if not packages:
        return reader(())
    patterns = " ".join(json.dumps(f"//{package}:all") for package in sorted(packages))
    query_file.write_text(f"set({patterns})\n", encoding="utf-8")
    lines = run_bazel(graph_query(reader, startup, query_file), cwd=tree, stdout=subprocess.PIPE, text=True)
    graph = reader(line for line in lines.splitlines() if line.strip())
    for label in graph.rules:
        if not label.startswith("//") or label[2:].partition(":")[0] not in packages:
            raise CaptureError(f"scoped rule graph returned {label} outside the requested packages")
    return graph


def bridge(name, plain, instrumented):
    if sha256(plain).hexdigest() != LEGACY_DIGESTS[name]:
        raise CaptureError(f"{name} does not match the checked legacy preimage")
    for before, after in BRIDGE_REGIONS[name]:
        old_start, old_end = region(plain, before, after, name)
        new_start, new_end = region(instrumented, before, after, name)
        trusted_region = instrumented[new_start:new_end]
        if plain[old_start:old_end] == trusted_region:
            raise CaptureError(f"{name} has an incomplete legacy registration bridge")
        plain = plain[:old_start] + trusted_region + plain[old_end:]
    return plain


def checked_path(tree, name):
    path = tree / name
    if path.parent.resolve(strict=True) != path.parent or path.is_symlink():
        raise CaptureError(f"unsafe instrumentation path {name}")
    return path


def install_recorder(revisions, tree, trusted, recorder, side, *, legacy):
    for name, anchors in BRIDGE_REGIONS.items():
        path = checked_path(tree, name)
        source = path.read_bytes()
        instrumented = read_blob(revisions, trusted, name)
        if legacy:
            path.write_bytes(bridge(name, source, instrumented))
        else:
            normalized = source
            for before, after in anchors:
                start, end = region(normalized, before, after, name)
                trusted_start, trusted_end = region(instrumented, before, after, name)
                trusted_region = instrumented[trusted_start:trusted_end]
                if normalized[start:end] == trusted_region:
                    continue
                if (before, after) != MODE_CALL:
                    raise CaptureError(f"{name} has an incompatible registration interface on {side}")
                normalized = normalized[:start] + trusted_region + normalized[end:]
            if name in ("bazel/bun/runner.sh", "bazel/bun/defs.bzl") and normalized != instrumented:
                raise CaptureError(f"{name} differs outside the trusted registration bridge on {side}")
            if normalized != source:
                path.write_bytes(normalized)
    for name, source in zip(RECORDER, recorder):
        path = checked_path(tree, name)
        if legacy and path.exists():
            raise CaptureError(f"the legacy base already contains {name}")
        if not path.is_file() or path.read_bytes() != source:
            path.write_bytes(source)
    timeout = checked_path(tree, TRUSTED_TIMEOUT)
    trusted_timeout = read_blob(revisions, trusted, TRUSTED_TIMEOUT)
    if timeout.read_bytes() != trusted_timeout:
        timeout.write_bytes(trusted_timeout)


def public_targets(graph, only, packages):
    targets = set()
    for label in graph.tests():
        if ((only is not None and label != only)
                or (packages is not None and label[2:].partition(":")[0] not in packages)):
            continue
        tags = set(graph.values(label, "tags"))
        if tags & {"ci-inner", "ci-service-inner"}:
            continue
        rule = graph.rules[label]
        args = graph.values(label, "args")
        if "bun-case-cap" not in tags and not (BUN in args and "--junit" in args):
            continue
        runner = label
        if rule.kind == "timed_service_test" and BUN in args:
            service = graph.values(label, "service")
            if len(service) != 1 or service[0] not in graph.rules or graph.rules[service[0]].kind != "service_test_binary":
                raise CaptureError(f"{label} has no declared Bun service launcher")
            runner = service[0]
        runner_attrs = graph.rules[runner].attrs
        env = {row["key"]: row["value"] for row in runner_attrs.get("env", {}).get("stringDictValue", ())}
        options = ()
        if BUN in args:
            start = args.index(BUN) + 3
            if "--" in args[start:]:
                options = args[start:args.index("--", start)]
        if env.get(PUBLIC_LABEL) != label or "--junit" not in options or RUNNER not in graph.deps((label,)):
            raise CaptureError(f"{label} does not have a complete public JUnit Bun action")
        if DISCOVERY_ENV in env or "LEGION_BUN_REGISTRATIONS" in env:
            raise CaptureError(f"{label} overrides the Bun registration capture mode")
        if not label.startswith("//") or not all(label[2:].partition(":")[1:]):
            raise CaptureError(f"invalid public JUnit Bun label {label!r}")
        if ("--checkout" in options or tags & {"no-sandbox", "local"}
                or env.get("LEGION_BUN_REGISTRATIONS_UNSANDBOXED") == "1"
                or rule.attrs.get("local", {}).get("booleanValue")):
            raise CaptureError(f"{label} cannot record registrations outside the test sandbox")
        targets.add(label)
    return targets


def resolve_selections(graphs, only, packages):
    base, head = (public_targets(graph, only, packages) for graph in graphs)
    for name, other, graph, side in ((base, head, graphs[0], "base"), (head, base, graphs[1], "head")):
        if only is not None and only not in name:
            raise CaptureError(f"{only} is not an eligible public JUnit Bun action on {side}")
        missing = (other - name) & graph.rules.keys()
        if missing:
            raise CaptureError(f"{side} graph lacks the public JUnit action for {', '.join(sorted(missing))}")
        if not name and packages is None:
            raise CaptureError(f"{side} graph has no eligible public JUnit Bun actions")
    return sorted(base), sorted(head)


def unique_fields(pairs):
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise CaptureError("duplicate JSON field")
    return fields


def invalid_constant(value):
    raise CaptureError(f"invalid JSON constant {value}")


def decode_json(data):
    return json.loads(data, object_pairs_hook=unique_fields, parse_constant=invalid_constant)


def events_for(path, invocation, tree, targets, output_name=OUTPUT, *, binding=None, retained=None):
    starts, finishes, metadata, completions, results, summaries = [], [], [], {}, {}, {}
    last = False
    with path.open(encoding="utf-8") as stream:
        for line in stream:
            if last or not line.endswith("\n"):
                raise CaptureError("truncated build-event stream or data after its final event")
            event = decode_json(line)
            last = event.get("lastMessage") is True
            identifier = event["id"]
            if "started" in identifier:
                starts.append(event["started"])
            if "buildFinished" in identifier:
                finishes.append(event["finished"])
            if "buildMetadata" in identifier:
                metadata.append(event["buildMetadata"].get("metadata", {}).get(DISCOVERY_METADATA))
            for kind, table in (("targetCompleted", completions), ("testResult", results), ("testSummary", summaries)):
                if kind not in identifier:
                    continue
                event_id = identifier[kind]
                label = event_id["label"]
                if label not in targets:
                    if kind == "targetCompleted":
                        continue
                    raise CaptureError(f"unexpected {kind} for {label}")
                if label in table:
                    raise CaptureError(f"duplicate {kind} for {label}")
                table[label] = (event_id, event)

    if (not last or len(starts) != 1 or starts[0].get("uuid") != invocation
            or starts[0].get("command") != "test"
            or (tree is not None and starts[0].get("workspaceDirectory") != str(tree))):
        raise CaptureError("build events do not identify the completed capture invocation")
    if len(finishes) != 1 or finishes[0].get("exitCode", {}).get("name") != "SUCCESS":
        raise CaptureError("Bazel did not finish the capture successfully")
    if binding is not None and metadata != [binding]:
        raise CaptureError("build events do not identify the discovery side, tree, registration or workflow")
    if retained is not None:
        retained.extend([
            {"id": {"started": {}}, "started": {key: starts[0][key] for key in ("command", "uuid")}},
            {"id": {"buildMetadata": {}}, "buildMetadata": {"metadata": {DISCOVERY_METADATA: metadata[0]}}},
        ])

    for label in sorted(targets):
        if label not in completions or label not in results or label not in summaries:
            raise CaptureError(f"{label} lacks a completed test result in this invocation")
        completed_id, completed = completions[label]
        result_id, result = results[label]
        summary_id, summary = summaries[label]
        configuration = completed_id.get("configuration")
        if (not configuration or not configuration.get("id")
                or result_id.get("configuration") != configuration or summary_id.get("configuration") != configuration
                or any(type(result_id.get(name)) is not int or result_id[name] != 1
                       for name in ("run", "shard", "attempt"))
                or {"testResult": result_id} not in completed.get("children", ())
                or {"testSummary": summary_id} not in completed.get("children", ())):
            raise CaptureError(f"{label} has an unexpected test configuration, run, shard or attempt")
        detail = result.get("testResult", {})
        if (completed.get("completed", {}).get("success") is not True or detail.get("status") != "PASSED"
                or summary.get("testSummary", {}).get("overallStatus") != "PASSED"):
            raise CaptureError(f"{label} did not record a successful test result")
        if detail.get("cachedLocally") or detail.get("executionInfo", {}).get("cachedRemotely"):
            raise CaptureError(f"{label} did not record a fresh test result")
        outputs = [item for item in detail.get("testActionOutput", ()) if item.get("name") == output_name]
        if len(outputs) != 1:
            raise CaptureError(f"{label} did not declare exactly one {output_name} in this invocation")
        if retained is not None:
            retained.extend([
                {"id": {"targetCompleted": completed_id},
                 "completed": {"success": completed["completed"]["success"]},
                 "children": [{"testResult": result_id}, {"testSummary": summary_id}]},
                {"id": {"testResult": result_id},
                 "testResult": {"status": detail["status"], "testActionOutput": [{"name": outputs[0]["name"]}]}},
                {"id": {"testSummary": summary_id}, "testSummary": summary["testSummary"]},
            ])
        yield label, outputs[0]
    if retained is not None:
        retained.append({"id": {"buildFinished": {}}, "finished": finishes[0], "lastMessage": last})


def local_receipt(output, output_base, label, output_name=OUTPUT):
    uri = urlsplit(output.get("uri", ""))
    package, _, name = label[2:].partition(":")
    rel_output = Path("testlogs", package, name, output_name)
    root = output_base / "execroot/_main/bazel-out"
    path = Path(unquote(uri.path, errors="strict"))
    if uri.scheme != "file" or uri.netloc or uri.query or uri.fragment or not path.is_relative_to(root):
        raise CaptureError(f"{label} did not declare a local receipt in this invocation's Bazel output tree")
    rel_path = path.relative_to(root)
    if (len(rel_path.parts) != len(rel_output.parts) + 1 or rel_path.parts[1:] != rel_output.parts
            or path.resolve(strict=True) != path or not stat.S_ISREG(path.stat().st_mode)):
        raise CaptureError(f"{label} declared a receipt outside its own test outputs")
    data = path.read_bytes()
    if (("length" in output and str(output["length"]) != str(len(data)))
            or ("digest" in output and output["digest"] != sha256(data).hexdigest())):
        raise CaptureError(f"{label} receipt bytes disagree with the Bazel output declaration")
    return data


def repo_path(value):
    return (isinstance(value, str) and value not in {"", "."}
            and all(char not in value for char in ("\0", "\n", "\r", "\\"))
            and not PurePosixPath(value).is_absolute() and ".." not in PurePosixPath(value).parts
            and str(PurePosixPath(value)) == value)


def evidence_envelope(data, label, kind, version, fields):
    result = decode_json(data)
    if (not isinstance(result, dict) or result.keys() != fields
            or type(result["format"]) is not int or result["format"] != version
            or result["target"] != label or result["bun"] != BUN_VERSION):
        raise CaptureError(f"{label} {kind} names the wrong format, target or Bun version")
    directory, arguments = result["directory"], result["arguments"]
    if ((directory != "" and not repo_path(directory)) or not isinstance(arguments, list)
            or any(not isinstance(arg, str) or "\0" in arg for arg in arguments)):
        raise CaptureError(f"{label} {kind} has an invalid Bun directory or argument vector")
    return result


def valid_entries(entries):
    return (isinstance(entries, list) and bool(entries) and all(map(repo_path, entries))
            and entries == sorted(set(entries)))


def check_discovery(data, label):
    discovery = evidence_envelope(data, label, "discovery", 1, EVIDENCE_FIELDS)
    if not valid_entries(discovery["entries"]):
        raise CaptureError(f"{label} discovery has no valid observed entries")
    return discovery


def check_receipt(data, label, discovery=None):
    receipt = evidence_envelope(data, label, "receipt", 2, EVIDENCE_FIELDS | {"scopes", "rows", "defaults"})
    if not isinstance(receipt["scopes"], list) or not isinstance(receipt["defaults"], list):
        raise CaptureError(f"{label} receipt has invalid scopes or defaults")
    if not valid_entries(receipt["entries"]) or not isinstance(receipt["rows"], list):
        raise CaptureError(f"{label} receipt has no valid observed entries or rows")
    if discovery is not None and any(receipt[key] != discovery[key] for key in ("directory", "arguments")):
        raise CaptureError(f"{label} receipt and discovery have different Bun commands")


@contextmanager
def disposable_tree(root, tree, commit):
    try:
        git(root, "worktree", "add", "--quiet", "--detach", tree, commit)
        yield
    finally:
        registered = git(root, "worktree", "list", "--porcelain", "-z").split(b"\0")
        if b"worktree " + os.fsencode(tree) in registered:
            git(root, "worktree", "remove", "--force", tree)


def checkout_snapshot(tree, commit):
    git(tree, "checkout", "--quiet", "--force", "--detach", commit)
    # Keep files generated by one query or capture out of the next snapshot's globs.
    git(tree, "clean", "-ffdxq")


@contextmanager
def lease_output_base(private, shared):
    if shared is None:
        yield private, ()
        return
    output_base = shared.resolve(strict=True)
    with (output_base / ".legion-bun-capture.lock").open("a") as lease:
        fcntl.flock(lease, fcntl.LOCK_EX)
        yield output_base, ("env", f"LEGION_BAZEL_LEASE_PID={os.getpid()}",
                            f"LEGION_BAZEL_LEASE_FD={lease.fileno()}")


def run_bazel(argv, *, cwd, stdout=None, text=False, timeout=None):
    with subprocess.Popen(argv, cwd=cwd, stdout=stdout, text=text, start_new_session=True) as process:
        try:
            output, _ = process.communicate(timeout=timeout)
        except (CaptureError, subprocess.TimeoutExpired):
            with suppress(ProcessLookupError):
                os.killpg(process.pid, signal.SIGTERM)
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                with suppress(ProcessLookupError):
                    os.killpg(process.pid, signal.SIGKILL)
                process.wait()
            raise
        if process.returncode:
            raise subprocess.CalledProcessError(process.returncode, argv, output=output)
        return output


@contextmanager
def bazel_server(tree, output_base, lease):
    startup = ()

    def command(executable):
        nonlocal startup
        requested = (*lease, executable, "--max_idle_secs=60", f"--output_base={output_base}")
        if requested != startup:
            check_output_base(requested, tree, output_base)
            startup = requested
        return startup

    try:
        yield command
    finally:
        if startup:
            run_bazel([*startup, "shutdown"], cwd=tree, timeout=10)


def bazel_path(value):
    return str(Path(value).resolve()) if "/" in value else value


def check_output_base(startup, tree, expected):
    actual = Path(run_bazel(
        [*startup, "info", "output_base"], cwd=tree, stdout=subprocess.PIPE, text=True,
    ).strip()).resolve(strict=True)
    if actual != expected.resolve():
        raise CaptureError(f"Bazel used {actual} instead of the capture output base {expected}")


def discovery_metadata(side, tree, registration, identity):
    return json.dumps([side, tree, registration, identity], sort_keys=True, separators=(",", ":"))


def capture_invocation(startup, tree, labels, event_file, invocation, *, binding=None, retained=None):
    discovery = binding is not None
    output_name = DISCOVERY_OUTPUT if discovery else OUTPUT
    metadata = [f"--build_metadata={DISCOVERY_METADATA}={binding}"] if discovery else []
    run_bazel([
        *startup, "test", "--config=ci",
        "--remote_cache=", "--remote_executor=", "--remote_download_outputs=all", "--nocache_test_results",
        "--strategy=TestRunner=linux-sandbox", "--test_env=LEGION_BUN_REGISTRATIONS=1",
        f"--test_env={DISCOVERY_ENV}={int(discovery)}",
        "--zip_undeclared_test_outputs=false", f"--invocation_id={invocation}",
        f"--build_event_json_file={event_file}", *metadata, *labels,
    ], cwd=tree)
    return events_for(event_file, invocation, tree, set(labels), output_name, binding=binding, retained=retained)


def capture_side(revisions, work, bundle, side, commit, trusted, recorder, labels, tree, output_base, startup, *,
                 legacy, identity=None):
    (bundle / side).mkdir()
    snapshot = git_id(revisions, commit, "tree")
    files = {}
    invocation = discovery_invocation = None
    if labels:
        install_recorder(revisions, tree, trusted, recorder, side, legacy=legacy)
        discovery_invocation, invocation = str(uuid4()), str(uuid4())
        binding = discovery_metadata(side, snapshot, invocation, identity)
        retained = []
        outputs = capture_invocation(
            startup, tree, labels, work / f"{side}.discovery.bep.json", discovery_invocation,
            binding=binding, retained=retained,
        )
        discoveries = {}
        for label, output in outputs:
            data = local_receipt(output, output_base, label, DISCOVERY_OUTPUT)
            discoveries[label] = check_discovery(data, label)
            relative = f"{side}/{sha256(label.encode()).hexdigest()}.discovery.json"
            (bundle / relative).write_bytes(data)
            files[label] = {"discovery": {
                "file": relative, "digest": sha256(data).hexdigest(), "side": side,
                "snapshot": snapshot, "invocation": discovery_invocation,
            }}
        # Bazel can declare a local output without a digest. Bind the bytes
        # read from that declaration before the next invocation can replace them.
        for event in retained:
            if "testResult" in event["id"]:
                label = event["id"]["testResult"]["label"]
                event["testResult"]["testActionOutput"][0]["digest"] = files[label]["discovery"]["digest"]
        (bundle / f"{side}.discovery.bep.json").write_text(
            "".join(json.dumps(event) + "\n" for event in retained), encoding="utf-8",
        )
        outputs = capture_invocation(startup, tree, labels, work / f"{side}.bep.json", invocation)
        for label, output in outputs:
            data = local_receipt(output, output_base, label)
            check_receipt(data, label, discoveries[label])
            relative = f"{side}/{sha256(label.encode()).hexdigest()}.json"
            (bundle / relative).write_bytes(data)
            files[label].update(file=relative, digest=sha256(data).hexdigest())
    return {
        "snapshot": snapshot,
        "side": side,
        "invocation": invocation,
        "discovery_invocation": discovery_invocation,
        "recorder_digest": sha256(b"\0".join(recorder)).hexdigest(),
        "targets": files,
    }


def read_saved_graph(path, reader, *, side, snapshot):
    data = path.read_bytes()
    if snapshot is not None:
        attestation = f"{snapshot} {sha256(data).hexdigest()} {GRAPH_QUERY}\n"
        try:
            recorded = path.with_suffix(".snapshot").read_text(encoding="utf-8")
        except FileNotFoundError:
            recorded = None
        if recorded != attestation:
            raise CaptureError(f"saved rule graph does not identify the {side} snapshot")
    return complete_graph(data, reader, side)


def complete_graph(data, reader, side):
    graph = reader(line for line in data.decode().splitlines() if line.strip())
    if not graph.tests():
        raise CaptureError(f"the {side} rule graph contains no runnable tests")
    return graph


def prepare_graph(reader, tree, startup, query_file, output, side, snapshot, contents_cache):
    argv = graph_query(reader, startup, query_file)
    if contents_cache is not None:
        argv.append(f"--repo_contents_cache={contents_cache.absolute()}")
    with output.open("xb") as stream:
        run_bazel(argv, cwd=tree, stdout=stream)
    data = output.read_bytes()
    graph = complete_graph(data, reader, side)
    digest = sha256(data).hexdigest()
    output.with_suffix(".snapshot").write_text(f"{snapshot} {digest} {GRAPH_QUERY}\n", encoding="utf-8")
    return graph


def recorder_source(revisions, base, head):
    present = {name for name in (DRIVER, *RECORDER) if listed_mode(revisions, base, name) is not None}
    if present and present != {DRIVER, *RECORDER}:
        raise CaptureError("the comparison base has a partial Bun registration protocol")
    return (base, False) if present else (head, True)


def committed_module(revisions, revision, name, workspace):
    path = workspace / Path(name).name
    path.write_bytes(read_blob(revisions, revision, name))
    return runpy.run_path(str(path))


def workflow_identity():
    repository = os.environ.get("GITHUB_REPOSITORY", "")
    run_id = os.environ.get("GITHUB_RUN_ID", "")
    attempt = os.environ.get("GITHUB_RUN_ATTEMPT", "")
    if (not re.fullmatch(r"[\w.-]+/[\w.-]+", repository, re.ASCII)
            or any(not re.fullmatch(r"[1-9][0-9]*", value) for value in (run_id, attempt))):
        raise CaptureError("missing or invalid GitHub workflow run identity")
    return {"repository": repository, "id": run_id, "attempt": attempt}


def artifact_file(root, name):
    path = root / name
    if path.resolve() != path or not path.is_file():
        raise CaptureError(f"workflow artifact is missing a regular {name}")
    return path


def file_hashes(bundle, manifest):
    paths = (*WORKFLOW_FILES, *(f"{side}.discovery.bep.json" for side in ("base", "head")
                               if manifest[side].get("discovery_invocation") is not None))
    return {name: sha256(artifact_file(bundle, name).read_bytes()).hexdigest() for name in paths}


def workflow_invocations(manifest):
    return {
        "invocations": {side: manifest[side].get("invocation") for side in ("base", "head")},
        "discovery_invocations": {side: manifest[side].get("discovery_invocation") for side in ("base", "head")},
    }


def verify_discovery_completion(bundle, side, record, tree, labels, identity):
    """Verify that a side's discovery bytes came from its completed test invocation."""
    binding = discovery_metadata(side, tree, record["invocation"], identity)
    try:
        events = artifact_file(bundle.resolve(), f"{side}.discovery.bep.json")
        for label, output in events_for(events, record["discovery_invocation"], None, set(labels),
                                        DISCOVERY_OUTPUT, binding=binding):
            if output.get("digest") != record["targets"][label]["discovery"]["digest"]:
                raise CaptureError(f"{label} bytes disagree with the completed discovery output")
    except (CaptureError, OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        raise ValueError(f"UNKNOWN: {side} Bun discovery: {error}") from error


def write_workflow_binding(bundle, identity, trusted, manifest):
    binding = {
        "format": 2, "run": identity, "recorder": trusted,
        **workflow_invocations(manifest),
        "hashes": file_hashes(bundle, manifest),
    }
    (bundle / "workflow.json").write_text(json.dumps(binding, sort_keys=True) + "\n", encoding="utf-8")


def workflow_recorder(revisions, base, head):
    trusted, legacy = recorder_source(revisions, base, head)
    if legacy and os.environ.get("GITHUB_ACTIONS") == "true":
        raise CaptureError("the comparison base has no trusted workflow capture protocol")
    return trusted, legacy


def verify_workflow_artifact(args, revisions):
    # The checks that read no revision come first, so an artifact they refuse starts no git process.
    bundle = args.verify_workflow_artifact.resolve()
    if not bundle.is_dir():
        raise CaptureError("the required workflow capture artifact is missing")
    binding = decode_json(artifact_file(bundle, "workflow.json").read_bytes())
    if (not isinstance(binding, dict)
            or binding.keys() != {"format", "run", "recorder", "invocations", "discovery_invocations", "hashes"}
            or type(binding["format"]) is not int or binding["format"] != 2):
        raise CaptureError("the workflow capture artifact has an invalid format")
    identity = workflow_identity()
    if binding.get("run") != identity:
        raise CaptureError("the capture artifact belongs to a different workflow run or attempt")
    base, head = (git_id(revisions, revision, "commit") for revision in (args.base, args.head))
    trusted, _ = workflow_recorder(revisions, base, head)
    if binding.get("recorder") != trusted:
        raise CaptureError("the workflow artifact does not identify the trusted recorder commit")
    manifest = decode_json(artifact_file(bundle, "manifest.json").read_bytes())
    if (not isinstance(manifest, dict) or any(not isinstance(manifest.get(side), dict) for side in ("base", "head"))
            or any(binding[key] != value for key, value in workflow_invocations(manifest).items())):
        raise CaptureError("the workflow artifact's invocations do not match its receipts")
    hashes = binding.get("hashes")
    actual_hashes = file_hashes(bundle, manifest)
    if not isinstance(hashes, dict) or hashes.keys() != actual_hashes.keys():
        raise CaptureError("the workflow artifact's file bindings are incomplete")
    for name, digest in actual_hashes.items():
        if digest != hashes[name]:
            raise CaptureError(f"the workflow artifact's {name} digest does not match")
    trees = tuple(git_id(revisions, commit, "tree") for commit in (base, head))
    with tempfile.TemporaryDirectory(prefix="bun-artifact-reader-") as temporary:
        work = Path(temporary)
        reader = committed_module(revisions, base, GRAPH_READER, work)["RuleGraph"]
        graphs = tuple(read_saved_graph(artifact_file(bundle, f"{side}.rules"), reader, side=side, snapshot=tree)
                       for side, tree in zip(("base", "head"), trees, strict=True))
        known = tuple(packages_at(revisions, commit) for commit in (base, head))
        packages = changed_packages(revisions, base, head, known, graphs)
        if sorted(packages) != decode_json(artifact_file(bundle, "packages.json").read_bytes()):
            raise CaptureError("the workflow artifact's affected packages do not match the compared snapshots")
        expected = resolve_selections(graphs, None, packages)
        recorder = tuple(read_blob(revisions, trusted, name) for name in RECORDER)
        read_bundle = committed_module(revisions, trusted, RECEIPT_READER, work)["read_bundle"]
        options = {"recorder_digest": sha256(b"\0".join(recorder)).hexdigest(), "allow_empty": True}
        if "workflow" in signature(read_bundle).parameters:
            read_bundle(bundle, "head", *trees, *expected, **options, workflow=identity,
                        _verify_discovery=verify_discovery_completion)
        else:
            read_bundle(bundle, "head", *trees, *expected, **options)
            for side, tree, labels in zip(("base", "head"), trees, expected, strict=True):
                if labels:
                    verify_discovery_completion(bundle, side, manifest[side], tree, labels, identity)
    print(f"Test inventory: verified the workflow capture artifact for {len(expected[0])} base and "
          f"{len(expected[1])} head actions", flush=True)


def capture(args, revisions):
    root = Path(subprocess.check_output(["git", "rev-parse", "--show-toplevel"], text=True).rstrip("\n"))
    base, head = (git_id(revisions, revision, "commit") for revision in (args.base, args.head))
    out = args.out.absolute()
    if out.is_symlink() or (out.exists() and (not out.is_dir() or any(out.iterdir()))):
        raise CaptureError("the output directory must be absent or empty")
    out.parent.mkdir(parents=True, exist_ok=True)
    identity = workflow_identity() if args.workflow_artifact else None
    if not args.graphs_only:
        trusted, legacy = (workflow_recorder(revisions, base, head) if identity
                           else recorder_source(revisions, base, head))
        recorder = tuple(read_blob(revisions, trusted, name) for name in RECORDER)
    bazel = bazel_path(os.environ.get("BAZEL", "bazel"))
    base_bazel = bazel_path(os.environ.get("LEGION_TARGET_BAZEL") or bazel)
    with tempfile.TemporaryDirectory(prefix="bun-registration-", dir=out.parent.resolve()) as scratch:
        work = Path(scratch)
        bundle = work / "bundle"
        bundle.mkdir(mode=0o700)
        reader = committed_module(revisions, base, GRAPH_READER, work)["RuleGraph"]
        graph_paths = (bundle / "base.rules", bundle / "head.rules") if identity else (args.base_rules, args.head_rules)
        sides = (("base", base, base_bazel), ("head", head, bazel))
        tree = work / "tree"
        packages = None
        graphs = []
        manifest = {"format": 2}
        if not (args.prepare_rules or identity) and args.base_rules is not None:
            # A saved graph needs no tree, so one of another snapshot is refused before the tree is made.
            for (side, commit, _), path in zip(sides, (args.base_rules, args.head_rules), strict=True):
                snapshot = git_id(revisions, commit, "tree")
                graphs.append(read_saved_graph(path, reader, side=side, snapshot=snapshot))
        with (disposable_tree(root, tree, base),
              lease_output_base(work / "bazel", args.output_base) as (output_base, lease),
              bazel_server(tree, output_base, lease) as command):
            if args.prepare_rules or identity:
                query_file = work / "inventory.query"
                query_file.write_text(GRAPH_QUERY + "\n", encoding="utf-8")
                for (side, commit, executable), path in zip(sides, graph_paths, strict=True):
                    checkout_snapshot(tree, commit)
                    print(f"Test inventory: querying the complete {side} rule graph", flush=True)
                    cache = args.base_repo_contents_cache if side == "base" else None
                    snapshot = git_id(revisions, commit, "tree")
                    graphs.append(prepare_graph(reader, tree, command(executable), query_file, path,
                                                side, snapshot, cache))
            elif args.base_rules is None:
                packages = {args.target[2:].partition(":")[0]}
                for side, commit, executable in sides:
                    checkout_snapshot(tree, commit)
                    graphs.append(query_packages(reader, tree, command(executable),
                                                 packages_at(revisions, commit) & packages, work / f"{side}.query"))
            if args.graphs_only:
                return
            if args.changed_packages_out is not None or identity:
                known = tuple(packages_at(revisions, commit) for _, commit, _ in sides)
                packages = changed_packages(revisions, base, head, known, graphs)
            if packages is not None:
                print(f"Bun registration capture scope: {json.dumps(sorted(packages))}", flush=True)
            labels_by_side = resolve_selections(graphs, args.target, packages)
            for (side, commit, executable), labels in zip(sides, labels_by_side, strict=True):
                checkout_snapshot(tree, commit)
                print(f"Bun registration capture on {side}: {len(labels)} public test actions", flush=True)
                startup = ()
                if labels:
                    startup = command(executable)
                manifest[side] = capture_side(revisions, work, bundle, side, commit, trusted, recorder, labels,
                                              tree, output_base, startup, legacy=legacy and side == "base",
                                              identity=identity)
        (bundle / "manifest.json").write_text(json.dumps(manifest, sort_keys=True) + "\n", encoding="utf-8")
        if identity:
            (bundle / "packages.json").write_text(json.dumps(sorted(packages)) + "\n", encoding="utf-8")
            write_workflow_binding(bundle, identity, trusted, manifest)
        bundle.replace(out)
        for item in out.rglob("*"):
            item.chmod(0o500 if item.is_dir() else 0o400)
        out.chmod(0o500)
        if args.changed_packages_out is not None:
            with args.changed_packages_out.open("x", encoding="utf-8") as scope:
                scope.write(json.dumps(sorted(packages)) + "\n")
            args.changed_packages_out.chmod(0o400)


def terminate_capture(signal_number, _frame):
    raise CaptureError(f"capture interrupted by {signal.Signals(signal_number).name}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", required=True)
    parser.add_argument("--head", required=True)
    parser.add_argument("--base-rules", type=Path)
    parser.add_argument("--head-rules", type=Path)
    parser.add_argument("--prepare-rules", action="store_true", help="query and save both complete snapshot graphs")
    parser.add_argument("--base-repo-contents-cache", type=Path)
    parser.add_argument("--out", type=Path)
    parser.add_argument("--graphs-only", action="store_true", help="prepare the graphs without running tests")
    parser.add_argument("--workflow-artifact", action="store_true", help="produce a workflow-bound artifact")
    parser.add_argument("--verify-workflow-artifact", type=Path, metavar="DIRECTORY")
    parser.add_argument("--output-base", type=Path, default=os.environ.get("LEGION_BUN_CAPTURE_OUTPUT_BASE"),
                        help="lease a pre-existing local Bazel output base for this capture")
    capture_scope = parser.add_mutually_exclusive_group()
    capture_scope.add_argument("--target", help="capture one exact eligible public Bazel label on both sides")
    capture_scope.add_argument("--changed-packages-out", type=Path, metavar="FILE",
                               help="capture the affected packages from the two complete saved graphs")
    args = parser.parse_args()
    if args.verify_workflow_artifact is None and args.out is None:
        parser.error("--out is required for capture")
    if args.workflow_artifact and (args.base_rules is not None or args.target is not None
                                   or args.changed_packages_out is not None or args.graphs_only or args.prepare_rules):
        parser.error("--workflow-artifact prepares and scopes its own complete graphs")
    if args.graphs_only and not args.prepare_rules:
        parser.error("--graphs-only requires --prepare-rules")
    if (args.base_rules is None) != (args.head_rules is None):
        parser.error("--base-rules and --head-rules must be supplied together")
    if args.prepare_rules and (args.base_rules is None or args.target is not None):
        parser.error("--prepare-rules requires two graph output paths and covers the full snapshots")
    if args.base_repo_contents_cache is not None and not (args.prepare_rules or args.workflow_artifact):
        parser.error("--base-repo-contents-cache requires preparing rule graphs")
    if args.base_rules is None and args.target is None and not (args.workflow_artifact or args.verify_workflow_artifact):
        parser.error("supply both graph paths, --target, or a workflow artifact mode")
    if args.changed_packages_out is not None and args.base_rules is None:
        parser.error("--changed-packages-out requires both full saved graphs")
    if args.target is not None and (not args.target.startswith("//") or ":" not in args.target):
        parser.error("--target must be an exact public label, such as //scripts:bun_test_same_code")
    try:
        # One git process reads every object of the run, in the repository of the working directory.
        with GitRevisions() as revisions:
            if args.verify_workflow_artifact is not None:
                verify_workflow_artifact(args, revisions)
            else:
                capture(args, revisions)
    except (CaptureError, OSError, ValueError, KeyError, TypeError, AttributeError, subprocess.SubprocessError) as error:
        print(f"Bun registration capture UNKNOWN: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, terminate_capture)
    signal.signal(signal.SIGINT, terminate_capture)
    sys.exit(main())

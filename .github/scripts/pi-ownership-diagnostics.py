#!/usr/bin/env python3
"""Retain declared partial native outputs and reduce runner logs; never judge a test.

Private locators/cursors live in --state, outside --out and its artifact upload.
No runner text, extracted strings, argv, environment or per-value hashes are saved.
"""
import argparse
from contextlib import contextmanager
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import sys
import time

sys.dont_write_bytecode = True
from bun_test_record import EXIT, MARKER, PATTERN, REPORT

LABEL = "//packages/pi-envoy:bun_test"
MAX_JSON = 8 * 1024 * 1024
MAX_ROWS = 65536
MAX_ACTIONS = 32
MAX_ENTRIES = 512
MAX_FILE = 8 * 1024 * 1024
MAX_TOTAL = 64 * 1024 * 1024
MAX_RUNNER_FILES = 16
MAX_RUNNER_BYTES = 2 * 1024 * 1024
MAX_EVENTS = 4096
MAX_LINE = 16384
COMPONENT = re.compile(r"[A-Za-z0-9_][A-Za-z0-9_.+-]{0,127}\Z")
LOG_NAME = re.compile(r"(Runner|Worker)_([0-9]{8}-[0-9]{6})-utc\.log\Z")
HEADER = re.compile(r"\[([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}Z) (?:INFO|ERR |WARN|VERB) ([A-Za-z0-9_.-]{1,80})\] (.*)\Z")
PHASES = ("before-restriction", "after-restoration", "post-test")
BOUNDS = ("restriction_start", "restriction_applied", "restoration_start", "restoration_end")


class Refused(ValueError):
    """A fixed reason, never an input's text."""


def utc():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def timestamp(value, runner=False):
    pattern = "%Y-%m-%d %H:%M:%SZ" if runner else "%Y-%m-%dT%H:%M:%SZ"
    try:
        parsed = datetime.strptime(value, pattern).replace(tzinfo=timezone.utc)
    except (TypeError, ValueError):
        raise Refused("invalid-timestamp") from None
    if parsed.strftime(pattern) != value or not 2000 <= parsed.year <= 2100:
        raise Refused("invalid-timestamp")
    return parsed.strftime("%Y-%m-%dT%H:%M:%SZ")


def identifier(value):
    if type(value) is int:
        number = value
    elif isinstance(value, str) and re.fullmatch(r"[1-9][0-9]{0,18}", value):
        number = int(value)
    else:
        raise Refused("invalid-id")
    if not 0 < number <= 2**63 - 1:
        raise Refused("invalid-id")
    return str(number)


def public_label(value):
    if not isinstance(value, str) or not value.startswith("//") or value.count(":") != 1:
        raise Refused("invalid-label")
    package, name = value[2:].split(":")
    parts = ([*package.split("/")] if package else []) + [name]
    if len(parts) > 32 or any(not COMPONENT.fullmatch(part) or part in (".", "..") for part in parts):
        raise Refused("invalid-label")
    return parts


def components(value):
    if not isinstance(value, str):
        raise Refused("invalid-path")
    parts = value.split("/")
    if len(parts) > 64 or any(not COMPONENT.fullmatch(part) or part in (".", "..") for part in parts):
        raise Refused("invalid-path")
    return parts


def open_component(parent, name, directory=False):
    """Check kind and identity around a non-following, nonblocking open."""
    before = os.lstat(name, dir_fd=parent)
    if stat.S_ISLNK(before.st_mode):
        raise OSError("unsafe-type")
    kind = stat.S_ISDIR if directory else stat.S_ISREG
    if not kind(before.st_mode) or (not directory and before.st_nlink != 1):
        raise Refused("unsafe-type")
    # Do not combine O_DIRECTORY with O_NOFOLLOW: check the directory kind
    # ourselves so platforms that mishandle that combination still refuse links.
    fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
    try:
        after = os.fstat(fd)
        if (not kind(after.st_mode) or (not directory and after.st_nlink != 1)
                or (before.st_dev, before.st_ino) != (after.st_dev, after.st_ino)):
            raise Refused("unsafe-type")
        return fd
    except BaseException:
        os.close(fd)
        raise


@contextmanager
def beneath(root, relative, directory=False):
    """Walk descriptor-relative: no symlink, FIFO open, or path replacement escape."""
    parts = components(relative)
    parent = os.dup(root)
    opened = None
    try:
        for part in parts[:-1]:
            child = open_component(parent, part, directory=True)
            os.close(parent)
            parent = child
        opened = open_component(parent, parts[-1], directory=directory)
        yield opened
    finally:
        if opened is not None:
            os.close(opened)
        os.close(parent)


def directory(path):
    # Absolute root components are checked too, not just the selected suffix.
    path = Path(path)
    if not path.is_absolute() or ".." in path.parts:
        raise Refused("invalid-root")
    fd = open_component(None, "/", directory=True)
    try:
        for part in path.parts[1:]:
            child = open_component(fd, part, directory=True)
            os.close(fd)
            fd = child
        return fd
    except BaseException:
        os.close(fd)
        raise


def read_bytes(fd, limit):
    chunks, remaining = [], limit
    while remaining:
        chunk = os.read(fd, min(65536, remaining))
        if not chunk:
            break
        chunks.append(chunk)
        remaining -= len(chunk)
    return b"".join(chunks)


def load_json(path):
    path = Path(os.path.abspath(path))
    parent = directory(path.parent)
    try:
        with beneath(parent, path.name) as fd:
            info = os.fstat(fd)
            if info.st_size > MAX_JSON:
                raise Refused("json-limit")
            raw = read_bytes(fd, MAX_JSON + 1)
            if len(raw) > MAX_JSON:
                raise Refused("json-limit")
            return json.loads(raw), hashlib.sha256(raw).hexdigest()
    finally:
        os.close(parent)


def save(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    parent = directory(path.parent)
    try:
        fd = os.open(path.name, os.O_WRONLY | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK,
                     0o600, dir_fd=parent)
        with os.fdopen(fd, "w") as output:
            if not stat.S_ISREG(os.fstat(output.fileno()).st_mode) or os.fstat(output.fileno()).st_nlink != 1:
                raise Refused("unsafe-destination")
            os.ftruncate(output.fileno(), 0)
            json.dump(value, output, indent=2, sort_keys=True)
            output.write("\n")
    finally:
        os.close(parent)


def locations(args):
    out, state = Path(os.path.abspath(args.out)), Path(os.path.abspath(args.state))
    if out == state or out in state.parents or state in out.parents:
        raise Refused("state-overlaps-artifact")
    state.mkdir(parents=True, exist_ok=True, mode=0o700)
    fd = directory(state)
    try:
        info = os.fstat(fd)
        if info.st_uid != os.getuid() or stat.S_IMODE(info.st_mode) & 0o077:
            raise Refused("unsafe-private-state")
    finally:
        os.close(fd)
    diagnostic = out / "ownership" / "diagnostic-only"
    diagnostic.mkdir(parents=True, exist_ok=True)
    fd = directory(diagnostic)
    os.close(fd)
    return diagnostic, state


def rows(document, key):
    values = document.get(key)
    if not isinstance(values, list) or len(values) > MAX_ROWS or any(not isinstance(row, dict) for row in values):
        raise Refused("invalid-aquery-table")
    return values


def indexed(document, key):
    found = {}
    for row in rows(document, key):
        key_id = identifier(row.get("id"))
        if key_id in found:
            raise Refused("duplicate-id")
        found[key_id] = row
    return found


def declared_actions(document, label):
    """Use only actual TestRunner output declarations for this exact public label."""
    wanted = public_label(label)
    if not isinstance(document, dict):
        raise Refused("invalid-aquery")
    targets = indexed(document, "targets")
    configurations = indexed(document, "configuration")
    artifacts = indexed(document, "artifacts")
    fragments = indexed(document, "pathFragments")

    def path(fragment_id):
        chain, seen = [], set()
        while fragment_id is not None:
            key = identifier(fragment_id)
            if key in seen or key not in fragments or len(chain) >= 64:
                raise Refused("invalid-fragment-chain")
            seen.add(key)
            fragment = fragments[key]
            name = fragment.get("label")
            if not isinstance(name, str) or not COMPONENT.fullmatch(name) or name in (".", ".."):
                raise Refused("invalid-fragment")
            chain.append(name)
            fragment_id = fragment.get("parentId")
            if (type(fragment_id) is int and fragment_id == 0) or fragment_id == "0":
                fragment_id = None
        return list(reversed(chain))

    selected = []
    for ordinal, action in enumerate(rows(document, "actions"), 1):
        if action.get("mnemonic") != "TestRunner":
            continue
        target_id = identifier(action.get("targetId"))
        if target_id not in targets:
            raise Refused("missing-target")
        if targets[target_id].get("label") != label:
            continue
        if len(selected) >= MAX_ACTIONS:
            raise Refused("action-limit")
        configuration_id = identifier(action.get("configurationId"))
        if configuration_id not in configurations:
            raise Refused("missing-configuration")
        output_ids = action.get("outputIds")
        if not isinstance(output_ids, list) or not 1 <= len(output_ids) <= 32:
            raise Refused("invalid-outputs")
        outputs, seen = {}, set()
        for value in output_ids:
            output_id = identifier(value)
            if output_id in seen or output_id not in artifacts:
                raise Refused("invalid-output-id")
            seen.add(output_id)
            artifact = artifacts[output_id]
            parts = path(artifact.get("pathFragmentId"))
            if (len(parts) < 4 + len(wanted) or parts[0] != "bazel-out" or parts[2] != "testlogs"
                    or parts[3:3 + len(wanted)] != wanted):
                raise Refused("output-outside-selected-label")
            name = parts[-1]
            if name not in ("test.log", "test.xml", "test.cache_status", "test.outputs") or name in outputs:
                raise Refused("unexpected-output")
            if (artifact.get("isTreeArtifact", False) is not (name == "test.outputs")):
                raise Refused("invalid-output-type")
            outputs[name] = {"artifact_id": output_id, "path": "/".join(parts)}
        if any(name not in outputs for name in ("test.log", "test.xml", "test.outputs")):
            raise Refused("incomplete-output-declarations")
        if len({str(Path(value["path"]).parent) for value in outputs.values()}) != 1:
            raise Refused("inconsistent-output-roots")
        selected.append({"action": ordinal, "configuration_id": configuration_id,
                         "target_id": target_id, "outputs": outputs})
    if not selected:
        raise Refused("no-selected-testrunner")
    return selected


def bind(args):
    diagnostic, state = locations(args)
    aquery = Path(os.path.abspath(args.aquery or Path(args.out) / "pre-test" / "aquery.json"))
    document, digest = load_json(aquery)
    actions = declared_actions(document, args.label)
    root = directory(args.execution_root)
    os.close(root)
    save(state / "native.json", {"execution_root": args.execution_root, "aquery_sha256": digest,
                                  "aquery": str(aquery), "label": args.label})
    save(diagnostic / "binding.json", {"schema": 1, "diagnostic_only": True, "verdict": "UNKNOWN",
                                       "label": args.label, "explicit_label": args.label != LABEL,
                                       "bound_at": utc(), "actions": actions})
    return 0


def native_names(label):
    package = label[2:].split(":")[0]
    report = "bun/" + (package + "/" if package else "") + "test" + REPORT
    return ["services-lifecycle.jsonl", "services-start.jsonl", report,
            report + MARKER, report + EXIT, report + PATTERN]


def nats_name(name):
    port = re.fullmatch(r"nats-([1-9][0-9]{0,4})\.log", name)
    return bool((port and int(port[1]) <= 65535) or re.fullmatch(
        r"legion-nats-test-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.(?:log|receipt\.json)", name))


def retain(root, source, destination, relative, budget):
    record = {"file": relative, "status": "UNKNOWN"}
    try:
        with beneath(root, source) as fd:
            before = os.fstat(fd)
            allowance = min(MAX_FILE, budget[0])
            if allowance <= 0:
                record["reason"] = "byte-limit"
                return record
            raw = read_bytes(fd, min(before.st_size, allowance))
            after = os.fstat(fd)
            changed = (before.st_size, before.st_mtime_ns) != (after.st_size, after.st_mtime_ns)
            target = destination / relative
            target.parent.mkdir(parents=True, exist_ok=True)
            parent = directory(target.parent)
            try:
                output = os.open(target.name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=parent)
                with os.fdopen(output, "wb") as copy:
                    copy.write(raw)
            finally:
                os.close(parent)
            budget[0] -= len(raw)
            complete = len(raw) == before.st_size and not changed
            record.update(status="RETAINED" if complete else "TRUNCATED", bytes=len(raw),
                          sha256=hashlib.sha256(raw).hexdigest(), byte_start=0, byte_end=len(raw),
                          source_size_before=before.st_size, source_size_after=after.st_size,
                          source_changed=changed)
            if not complete:
                record["reason"] = "source-changed" if changed else "byte-limit"
    except FileNotFoundError:
        record["reason"] = "unavailable"
    except Refused as error:
        record["reason"] = str(error)
    except OSError:
        record["reason"] = "unreadable-or-unsafe-type"
    return record


def collect(args):
    diagnostic, state = locations(args)
    manifest = {"schema": 1, "diagnostic_only": True, "verdict": "UNKNOWN", "bep_dependency": False,
                "collected_at": utc(), "collection": "UNKNOWN", "actions": [], "reasons": [],
                "original_status": args.status,
                "limits": {"actions": MAX_ACTIONS, "entries_per_tree": MAX_ENTRIES,
                           "bytes_per_file": MAX_FILE, "total_bytes": MAX_TOTAL}}
    if args.status is not None:
        save(state / "status.json", {"original_status": args.status})
    else:
        try:
            previous, _ = load_json(state / "status.json")
            status = previous["original_status"]
            if type(status) is int and 0 <= status <= 255:
                manifest["original_status"] = status
        except (OSError, ValueError, KeyError):
            pass
    root = None
    try:
        binding, _ = load_json(state / "native.json")
        public_label(binding["label"])
        document, digest = load_json(binding["aquery"])
        if digest != binding["aquery_sha256"]:
            raise Refused("aquery-changed")
        actions = declared_actions(document, binding["label"])
        manifest.update(label=binding["label"], explicit_label=binding["label"] != LABEL)
        root = directory(binding["execution_root"])
        budget = [MAX_TOTAL]
        # Each collection has its own immutable byte snapshot; host-finalize cannot
        # overwrite the earlier snapshot taken by the native shell's EXIT trap.
        snapshot = f"native-{time.time_ns()}"
        destination = diagnostic / snapshot
        for action in actions:
            prefix = f"action-{action['action']:04d}-configuration-{action['configuration_id']}"
            result = {**action, "files": [], "excluded_entries": 0, "tree_scan": "UNKNOWN"}
            manifest["actions"].append(result)
            for name in ("test.log", "test.xml"):
                result["files"].append(retain(root, action["outputs"][name]["path"], destination,
                                               prefix + "/" + name, budget))
            tree = action["outputs"]["test.outputs"]["path"]
            names = native_names(binding["label"])
            try:
                with beneath(root, tree, directory=True) as tree_fd:
                    with os.scandir(tree_fd) as entries:
                        for index, entry in enumerate(entries):
                            if index >= MAX_ENTRIES:
                                raise Refused("entry-limit")
                            if nats_name(entry.name):
                                names.append(entry.name)
                            elif entry.name not in ("bun", "services-lifecycle.jsonl", "services-start.jsonl"):
                                result["excluded_entries"] += 1
                    result["tree_scan"] = "OBSERVED"
            except FileNotFoundError:
                result["tree_reason"] = "unavailable"
            except Refused as error:
                result["tree_reason"] = str(error)
            except OSError:
                result["tree_reason"] = "unreadable-or-unsafe-type"
            for name in sorted(names):
                record = retain(root, tree + "/" + name, destination,
                                prefix + "/test.outputs/" + name, budget)
                if name.endswith(REPORT + PATTERN):
                    record["optional"] = True
                result["files"].append(record)
            # NATS instances are dynamic; no match does not prove none launched.
            result["nats_discovery"] = "OBSERVED" if any(nats_name(name) for name in names) else "UNKNOWN"
        manifest["snapshot"] = snapshot
        manifest["retained_bytes"] = MAX_TOTAL - budget[0]
        manifest["collection"] = "OBSERVED" if all(
            action["tree_scan"] == "OBSERVED" and action["nats_discovery"] == "OBSERVED"
            and all(row["status"] == "RETAINED" or (row.get("optional") and row.get("reason") == "unavailable")
                    for row in action["files"])
            for action in manifest["actions"]) else "PARTIAL"
    except Refused as error:
        manifest["reasons"].append(str(error))
    except (OSError, ValueError, KeyError, TypeError):
        manifest["reasons"].append("missing-or-invalid-binding")
    finally:
        if root is not None:
            os.close(root)
    save(diagnostic / ("partial-native-final.json" if args.status is None else "partial-native-exit.json"), manifest)
    if args.status:
        return args.status
    return 2 if manifest["collection"] == "UNKNOWN" else 0


def worker_context():
    """Only /proc stat parent links and the matched worker's executable link."""
    pid, seen = os.getpid(), set()
    for _ in range(64):
        if pid <= 1 or pid in seen:
            break
        seen.add(pid)
        text = Path(f"/proc/{pid}/stat").read_text()
        comm = text.split("(", 1)[1].rsplit(")", 1)[0]
        fields = text.rsplit(") ", 1)[1].split()
        if comm == "Runner.Worker":
            executable = Path(os.readlink(f"/proc/{pid}/exe"))
            if executable.name != "Runner.Worker" or executable.parent.name != "bin":
                raise Refused("unknown-worker-installation")
            boot = None
            for line in Path("/proc/stat").read_text().splitlines():
                if line.startswith("btime "):
                    boot = int(line.split()[1])
                    break
            if boot is None:
                raise Refused("unknown-worker-start")
            started = boot + int(fields[19]) / os.sysconf("SC_CLK_TCK")
            return executable.parent.parent / "_diag", started, f"{pid}:{fields[19]}"
        pid = int(fields[1])
    raise Refused("no-worker-ancestor")


def classify(source, message):
    """Return constructed enums/numbers only; never retain the source text.

    Templates: actions/runner d1eb12d4b115c301201de27d667284e1a80f2ab5,
    JobDispatcher, BrokerMessageListener/MessageListener, HostContext, Worker,
    StepsRunner and ProcessInvoker. A signal describes mechanics, not cause.
    """
    if source == "JobDispatcher":
        for prefix, event in (
            ("Successfully renew job ", "lease-renewal-success"),
            ("Catch exception during renew runner job", "lease-renewal-error"),
            ("Retrying lock renewal for ", "lease-renewal-retry"),
            ("Lock renewal has run out of retry, stop renew lock for ", "lease-renewal-exhausted"),
            ("TaskAgentJobNotFoundException received when renew job ", "lease-job-not-found"),
            ("TaskAgentJobTokenExpiredException received renew job request ", "lease-token-expired"),
            ("job renew has been cancelled, stop renew job ", "lease-renewal-local-cancellation"),
        ):
            if message.startswith(prefix):
                return {"event": event}
        cancellation = re.fullmatch(
            r"Job cancellation request [0-9a-fA-F-]{36} received, cancellation timeout ([0-9]{1,4}(?:\.[0-9]{1,6})?) minutes\.",
            message)
        if cancellation:
            minutes = float(cancellation[1])
            if 0 <= minutes <= 1440:
                return {"event": "job-cancellation-received", "cancellation_grace_seconds": round(minutes * 60, 6)}
    if source in ("BrokerMessageListener", "MessageListener"):
        if message == "Catch exception during get next message.":
            return {"event": "message-channel-error"}
        if message.startswith("Get messages has been cancelled using local token source"):
            return {"event": "message-channel-local-status-cancellation"}
    if source == "Worker" and message == "Cancellation/Shutdown message received.":
        return {"event": "worker-cancellation-or-shutdown"}
    if source == "HostContext" and message.startswith("Runner will be shutdown for "):
        reason = message.removeprefix("Runner will be shutdown for ")
        return {"event": "runner-shutdown", "shutdown": {
            "UserCancelled": "user-cancelled", "OperatingSystemShutdown": "operating-system-shutdown",
        }.get(reason, "other")}
    if source == "StepsRunner":
        if message.startswith("Caught timeout exception from step:"):
            return {"event": "step-timeout"}
        if message.startswith("Caught cancellation exception from step:"):
            return {"event": "step-cancellation"}
    if source == "ProcessInvokerWrapper":
        sent = re.fullmatch(r"(?:Sending|Successfully send) (SIGINT|SIGTERM) to process [0-9]{1,10}\.", message)
        if sent:
            return {"event": "process-signal-sent" if message.startswith("Successfully") else "process-signal-request",
                    "signal": 2 if sent[1] == "SIGINT" else 15}
        grace = re.fullmatch(
            r"Waiting for process exit or ([0-9]{1,4}(?:\.[0-9]{1,6})?) seconds after (SIGINT|SIGTERM) signal fired\.",
            message)
        if grace and float(grace[1]) <= 3600:
            return {"event": "process-signal-grace", "grace_seconds": float(grace[1]),
                    "signal": 2 if grace[2] == "SIGINT" else 15}
        if message == "Process Cancellation finished.":
            return {"event": "process-cancellation-finished"}
        if message == "Kill entire process tree since both cancel and terminate signal has been ignored by the target process.":
            return {"event": "process-tree-kill"}
        ended = re.fullmatch(
            r"Finished process [0-9]{1,10} with exit code (-?[0-9]{1,10}), and elapsed time [0-9:.]{1,40}\.", message)
        if ended and -(2**31) <= int(ended[1]) <= 2**31 - 1:
            return {"event": "process-exit", "exit_code": int(ended[1])}
    return None


def reduce_range(raw, offset, role, earliest, latest):
    events, unrecognized, oversized = [], 0, 0
    consumed = 0
    # Split only on LF: a bare CR is input, not an incomplete record boundary.
    # The final LF-less tail stays unconsumed and explicit. Reads remain bounded.
    for line in raw.split(b"\n")[:-1]:
        consumed += len(line) + 1
        if len(line) + 1 > MAX_LINE:
            oversized += 1
            continue
        try:
            decoded = line.removesuffix(b"\r").decode("utf-8", errors="strict")
            match = HEADER.fullmatch(decoded)
            if match is None:
                unrecognized += 1
                continue
            stamp = timestamp(match[1], runner=True)
            record = classify(match[2], match[3])
            if record is None:
                unrecognized += 1
                continue
            if not earliest <= stamp <= latest:
                continue
            if len(events) >= MAX_EVENTS:
                raise Refused("event-limit")
            events.append({"timestamp": stamp, "role": role, **record})
        except (UnicodeDecodeError, Refused) as error:
            if isinstance(error, Refused) and str(error) == "event-limit":
                raise
            unrecognized += 1
    return {"events": events, "unrecognized_lines": unrecognized, "oversized_lines": oversized,
            "parsed_end": offset + consumed, "incomplete_tail_bytes": len(raw) - consumed}


def runner(args):
    diagnostic, state = locations(args)
    observed = utc()
    result = {"schema": 1, "diagnostic_only": True, "verdict": "UNKNOWN", "connectivity": "UNKNOWN",
              "phase": args.phase, "observed_at": observed, "coverage": "UNKNOWN", "files": [], "reasons": [],
              "limits": {"files": MAX_RUNNER_FILES, "bytes_per_file": MAX_RUNNER_BYTES,
                         "events_per_file": MAX_EVENTS, "line_bytes": MAX_LINE}}
    private = {"files": {}, "bounds": {name: None for name in BOUNDS}}
    root = None
    try:
        try:
            previous, _ = load_json(state / "runner.json")
        except FileNotFoundError:
            previous = None
        if previous is not None:
            private = previous
        for name in BOUNDS:
            value = getattr(args, name)
            if value:
                private["bounds"][name] = timestamp(value)
        result["bounds"] = {name: timestamp(private["bounds"][name]) if private["bounds"].get(name) else None
                            for name in BOUNDS}
        diag, started, identity = worker_context()
        if previous is not None and "worker" in previous and previous["worker"] != identity:
            raise Refused("worker-changed")
        private["worker"] = identity
        earliest = datetime.fromtimestamp(started - 2, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        root = directory(diag)
        candidates = []
        unrecognized_names = 0
        with os.scandir(root) as entries:
            for index, entry in enumerate(entries):
                if index >= MAX_ENTRIES:
                    raise Refused("runner-directory-limit")
                match = LOG_NAME.fullmatch(entry.name)
                if not match:
                    if entry.name.startswith(("Runner_", "Worker_")):
                        unrecognized_names += 1
                    continue
                try:
                    named = datetime.strptime(match[2], "%Y%m%d-%H%M%S").replace(tzinfo=timezone.utc).timestamp()
                except ValueError:
                    unrecognized_names += 1
                    continue
                if named > time.time() + 2 or (match[1] == "Worker" and named < started - 2):
                    continue
                candidates.append((entry.name, "listener" if match[1] == "Runner" else "worker"))
        result["unrecognized_log_names"] = unrecognized_names
        if unrecognized_names:
            result["reasons"].append("runner-log-name-unrecognized")
        # Keep the baseline listener and every later rotation, not just whichever
        # file happens to be newest when the next snapshot starts.
        listeners = sorted(name for name, role in candidates if role == "listener")
        if "listener_start" not in private and listeners:
            private["listener_start"] = listeners[-1]
        selected = [(name, role) for name, role in sorted(candidates)
                    if role == "worker" or name >= private.get("listener_start", name) or name in private["files"]]
        if len(selected) > MAX_RUNNER_FILES:
            raise Refused("runner-file-limit")
        selected_names = {name for name, _ in selected}
        if any(name not in selected_names for name in private["files"]):
            result["reasons"].append("runner-log-missing-or-rotated")
        roles = set()
        for name, role in selected:
            roles.add(role)
            cursor = private["files"].get(name)
            slot = int(identifier(cursor["file"])) if cursor else len(private["files"]) + 1
            if slot > MAX_RUNNER_FILES:
                raise Refused("runner-lifetime-file-limit")
            file_result = {"file": slot, "role": role, "coverage": "UNKNOWN"}
            if cursor is None:
                private["files"][name] = {"file": slot, "incarnation": None, "offset": 0,
                                          "anchor_sha256": hashlib.sha256(b"").hexdigest()}
            result["files"].append(file_result)
            try:
                with beneath(root, name) as fd:
                    before = os.fstat(fd)
                    incarnation = [before.st_dev, before.st_ino]
                    start = 0
                    if cursor is not None:
                        anchor_size = min(256, cursor["offset"])
                        anchor = os.pread(fd, anchor_size, cursor["offset"] - anchor_size)
                        if (cursor["incarnation"] == incarnation and before.st_size >= cursor["offset"]
                                and hashlib.sha256(anchor).hexdigest() == cursor["anchor_sha256"]):
                            start = cursor["offset"]
                        else:
                            file_result["gap"] = "rotated-or-truncated"
                    verified_start = start
                    limited = before.st_size - start > MAX_RUNNER_BYTES
                    if limited:
                        start = before.st_size - MAX_RUNNER_BYTES
                    os.lseek(fd, start, os.SEEK_SET)
                    raw = read_bytes(fd, min(MAX_RUNNER_BYTES, before.st_size - start))
                    prefix = 0
                    if start and (limited or cursor is None or file_result.get("gap")):
                        newline = raw.find(b"\n")
                        prefix = len(raw) if newline < 0 else newline + 1
                    read_finished = utc()
                    reduced = reduce_range(raw[prefix:], start + prefix, role, earliest, read_finished)
                    after = os.fstat(fd)
                    changed = (after.st_size < before.st_size or after.st_ino != before.st_ino)
                    file_result.update(reduced, byte_start=start, byte_end=start + len(raw), bytes=len(raw),
                                       sha256=hashlib.sha256(raw).hexdigest(), source_size=before.st_size,
                                       omitted_prefix_bytes=start - verified_start,
                                       read_finished_at=read_finished,
                                       alignment_bytes=prefix, changed_during_read=changed,
                                       coverage="UNKNOWN" if (limited or changed or file_result.get("gap")
                                           or reduced["unrecognized_lines"] or reduced["oversized_lines"]
                                           or reduced["incomplete_tail_bytes"]) else "OBSERVED")
                    offset = reduced["parsed_end"]
                    anchor_size = min(256, offset)
                    anchor = os.pread(fd, anchor_size, offset - anchor_size)
                    private["files"][name] = {"incarnation": incarnation, "offset": offset, "file": slot,
                                              "anchor_sha256": hashlib.sha256(anchor).hexdigest()}
            except Refused as error:
                file_result["reason"] = str(error)
            except OSError:
                file_result["reason"] = "unreadable-or-unsafe-type"
        if roles != {"listener", "worker"}:
            result["reasons"].append("runner-role-log-unavailable")
        if result["files"] and not result["reasons"] and all(row["coverage"] == "OBSERVED" for row in result["files"]):
            result["coverage"] = "OBSERVED"
    except Refused as error:
        result["reasons"].append(str(error))
    except (OSError, ValueError, KeyError, TypeError, IndexError):
        result["reasons"].append("runner-context-unavailable")
    finally:
        if root is not None:
            os.close(root)
        save(state / "runner.json", private)
    save(diagnostic / f"runner-{args.phase}.json", result)
    return 0 if result["coverage"] == "OBSERVED" else 2


class Parser(argparse.ArgumentParser):
    def error(self, _message):
        # argparse's ordinary errors echo supplied values, including private paths.
        self.exit(2, "pi-ownership-diagnostics: invalid invocation\n")


def main(argv=None):
    parser = Parser(description=__doc__)
    sub = parser.add_subparsers(dest="operation", required=True, parser_class=Parser)
    for operation, function in (("bind", bind), ("collect", collect), ("runner", runner)):
        command = sub.add_parser(operation)
        command.add_argument("--out", required=True)
        command.add_argument("--state", required=True)
        command.set_defaults(function=function)
        if operation == "bind":
            command.add_argument("--execution-root", required=True)
            command.add_argument("--label", default=LABEL)
            command.add_argument("--aquery", help="Private aquery input; defaults to the recorded pre-test aquery")
        elif operation == "collect":
            command.add_argument("--status", type=int)
        else:
            command.add_argument("--phase", choices=PHASES, required=True)
            for name in BOUNDS:
                command.add_argument("--" + name.replace("_", "-"), default="")
    args = parser.parse_args(argv)
    try:
        if args.operation == "collect" and args.status is not None and not 0 <= args.status <= 255:
            raise Refused("invalid-status")
        return args.function(args)
    except (OSError, ValueError, KeyError, TypeError, IndexError, RecursionError):
        print("pi-ownership-diagnostics: UNKNOWN; collection unavailable", file=sys.stderr)
        return args.status if args.operation == "collect" and args.status is not None and 0 < args.status <= 255 else 2


if __name__ == "__main__":
    sys.exit(main())

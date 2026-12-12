#!/usr/bin/env python3
"""One exact-ref, capture-only observation. Never installs a network rule.

Only constructed JSON leaves private OUT. Commands have deadlines and bounded
stdout; stderr, argv, environment, DNS content, socket paths and raw diagnostics
are never retained. Proc sampling is deliberately PARTIAL, not proof of absence.
The namespace experiment uses a separate minimal, prebuilt Bazel test, NOT Pi.
The unchanged Pi invocation stays on the host and retains its native status.
"""
import argparse
import hashlib
import importlib.util
import ipaddress
import json
import math
import os
from pathlib import Path
import re
import select
import shlex
import signal
import subprocess
import sys
import tempfile
import time
import uuid
import xml.etree.ElementTree as ET

from types import SimpleNamespace
sys.dont_write_bytecode = True
from bun_test_record import cases
HERE = Path(__file__).resolve().parent
ROOT = HERE.parent.parent
BASE = "9a365d0894496201de6609b6281385b0f224fc38"
LIMIT = 256 * 1024
MAX_PROCESSES = 2048
MAX_SOCKETS = 8192
MAX_EVENTS = 32768
MAX_SAMPLES = 32768
MAX_CASES = 32768
MAX_DRAIN_BYTES = 256 * 1024
INTERVAL = 0.1


class CaptureCancelled(BaseException):
    def __init__(self, number):
        self.number = number


class ObservationLimit(ValueError):
    pass


def load(name, file):
    spec = importlib.util.spec_from_file_location(name, HERE / file)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


diag = load("pi_control_diagnostics", "pi-ownership-diagnostics.py")
pilot = load("pi_control_pilot", "pi-ownership-pilot.py")
REF = pilot.CONTROL_REF
LABEL = pilot.LABEL


def fact(coverage="unsupported", **fields):
    return {"schema": 1, "capture_only": True, "proves_no_check": True,
            "coverage": coverage, **fields}


def error_class(error):
    if isinstance(error, OSError):
        return {"class": "os-error", "errno": error.errno}
    return {"class": "invalid-or-unavailable"}


def read(path, limit=LIMIT):
    # Proc links are intentional only at the explicitly named proc interfaces.
    with Path(path).open("rb") as handle:
        value = handle.read(limit + 1)
    if len(value) > limit:
        raise ValueError("read-limit")
    return value


def stop_owned_group(args):
    """Root-only signal of an unreaped direct child's explicitly owned session."""
    if os.geteuid() != 0 or args.number not in (signal.SIGINT, signal.SIGTERM, signal.SIGKILL):
        raise ValueError("owned-group-authority")
    parent, parent_ticks = (int(value) for value in args.controller.split(":"))
    pid, ticks = (int(value) for value in args.child.split(":"))
    # This helper must descend from the controller that still owns the child.
    # Its unreaped child pins the PID/group number until the controller waits.
    if not any(row["pid"] == parent and row["start_ticks"] == parent_ticks for row in ancestry(os.getpid())):
        raise ValueError("owned-group-controller")
    descriptor = os.pidfd_open(pid)
    try:
        row = incarnation(pid)
        if (pid <= 1 or pid == parent or row["parent"] != parent or row["start_ticks"] != ticks
                or os.getpgid(pid) != pid or os.getsid(pid) != pid):
            raise ValueError("owned-group-identity")
        descriptors = []
        try:
            # sudo may put its command in another process group. Pin each
            # observed descendant before signalling; never signal a reused PID.
            for child in descendants(pid):
                try:
                    child_fd = os.pidfd_open(child["pid"])
                except ProcessLookupError:
                    continue
                if not same(child):
                    os.close(child_fd)
                    continue
                descriptors.append(child_fd)
            for child_fd in reversed(descriptors):
                try:
                    signal.pidfd_send_signal(child_fd, args.number)
                except ProcessLookupError:
                    pass
        finally:
            for child_fd in descriptors:
                os.close(child_fd)
    finally:
        os.close(descriptor)
    return 0


def privileged_owned_signal(owner, number):
    # sudo may place its root command in a separate session. Signal only
    # descriptor-pinned descendants of this controller's recorded direct child.
    try:
        controller = incarnation(os.getpid())
        attempt = subprocess.run(
            ["sudo", "-n", "timeout", "--signal=TERM", "--kill-after=1s", "1s",
             sys.executable, str(HERE / "pi-control-observation.py"), "stop-owned-group",
             "--controller", f"{controller['pid']}:{controller['start_ticks']}",
             "--child", f"{owner['pid']}:{owner['start_ticks']}", "--number", str(int(number))],
            stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
            timeout=3)
        return {"coverage": "complete" if attempt.returncode == 0 else "error",
                "method": "privileged-owned-session", "signal": int(number), "exit_status": attempt.returncode}
    except (OSError, ValueError, IndexError, subprocess.TimeoutExpired) as error:
        return {"coverage": "error", "method": "privileged-owned-session", **error_class(error)}


def signal_owned_group(process, owner, number):
    if owner is None or owner["parent"] != os.getpid() or not same(owner):
        return {"coverage": "error", "reason": "owned-group-unconfirmed"}
    if owner.get("privileged"):
        return privileged_owned_signal(owner, number)
    try:
        if os.getpgid(process.pid) != process.pid or os.getsid(process.pid) != process.pid:
            raise ValueError("owned-session-changed")
        os.killpg(process.pid, number)
        return {"coverage": "complete", "method": "owned-session", "signal": int(number)}
    except ProcessLookupError:
        return {"coverage": "complete", "method": "already-exited"}
    except PermissionError:
        return privileged_owned_signal(owner, number)
    except (OSError, ValueError) as error:
        return {"coverage": "error", **error_class(error)}


def stop_process(process, owner, number=signal.SIGTERM, grace=2):
    result = {"coverage": "complete", "signals": []}
    for sent, seconds in ((number, grace), (signal.SIGKILL, 2)):
        if process.poll() is not None:
            break
        result["signals"].append(signal_owned_group(process, owner, sent))
        try:
            process.wait(timeout=seconds)
        except subprocess.TimeoutExpired:
            continue
        except OSError as error:
            result["error"] = error_class(error)
    result["exit_status"] = process.poll()
    if result["exit_status"] is None or any(row["coverage"] != "complete" for row in result["signals"]):
        result["coverage"] = "error"
    return result


def command(words, seconds=5, data=None, cwd=None):
    """Bound and classify both pipes in memory; retain neither pipe's text."""
    if words[:2] == ["sudo", "-n"]:
        words = words[:2] + ["timeout", "--signal=TERM", "--kill-after=2s", str(seconds) + "s"] + words[2:]
    try:
        process = subprocess.Popen(words, cwd=cwd, stdin=subprocess.PIPE if data is not None else subprocess.DEVNULL,
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
    except OSError as error:
        return {"coverage": "unsupported", **error_class(error)}, b""
    output, diagnostic = bytearray(), bytearray()
    reason = None
    client, owner = None, None
    try:
        owner = incarnation(process.pid)
        client = {**owner, "netns_inode": namespace(process.pid)}
    except (OSError, ValueError, IndexError):
        pass
    if owner is not None:
        owner["privileged"] = words[:2] == ["sudo", "-n"]
    try:
        if data is not None:
            process.stdin.write(data)
            process.stdin.close()
        streams = {process.stdout: output, process.stderr: diagnostic}
        for stream in streams:
            os.set_blocking(stream.fileno(), False)
        end = time.monotonic() + seconds
        while streams:
            if time.monotonic() >= end:
                reason = "deadline"
                break
            ready, _, _ = select.select(list(streams), [], [], min(0.1, max(0, end - time.monotonic())))
            for stream in ready:
                destination = streams[stream]
                chunk = os.read(stream.fileno(), min(65536, LIMIT + 1 - len(destination)))
                if not chunk:
                    del streams[stream]
                    continue
                destination.extend(chunk)
                if len(destination) > LIMIT:
                    reason = "output-limit"
                    break
            if reason:
                break
        if reason is None:
            process.wait(timeout=max(0.01, end - time.monotonic()))
    except (OSError, subprocess.TimeoutExpired):
        reason = "command-error"
    finally:
        cleanup = stop_process(process, owner)
        if cleanup["coverage"] != "complete" and reason is None:
            reason = "cleanup-error"
        process.stdout.close()
        process.stderr.close()
    failure = None
    if process.returncode:
        lowered = bytes(diagnostic).lower()
        failure = next((name for text, name in (
            (b"operation not permitted", "permission"), (b"permission denied", "permission"),
            (b"not supported", "unsupported"), (b"no such file", "missing-input-or-capability"),
            (b"couldn't load match", "missing-match"), (b"not found", "missing-input-or-capability"),
        ) if text in lowered), "command-nonzero")
    coverage = "complete" if process.returncode == 0 and reason is None else (
        "unsupported" if reason is None and failure in ("permission", "unsupported", "missing-match", "missing-input-or-capability") else "error")
    return {"coverage": coverage, "exit_status": process.returncode, "reason": reason,
            "failure_class": failure, "process": client, "cleanup": cleanup}, bytes(output[:LIMIT])


def incarnation(pid):
    fields = read(f"/proc/{int(pid)}/stat", 8192).decode().rsplit(") ", 1)[1].split()
    return {"pid": int(pid), "parent": int(fields[1]), "start_ticks": int(fields[19])}


def same(record):
    try:
        current = incarnation(record["pid"])
        return current["start_ticks"] == record["start_ticks"]
    except (OSError, ValueError, IndexError):
        return False


def namespace(pid):
    return os.stat(f"/proc/{int(pid)}/ns/net").st_ino


def cgroups(pid):
    rows = []
    for line in read(f"/proc/{int(pid)}/cgroup", 16384).decode().splitlines():
        hierarchy, controllers, path = line.split(":", 2)
        if not hierarchy.isdecimal() or not re.fullmatch(r"[a-z_,0-9]*", controllers):
            raise ValueError("cgroup-format")
        if len(path) > 2048 or not re.fullmatch(r"/[A-Za-z0-9_./:@+-]*", path) or ".." in path.split("/"):
            raise ValueError("cgroup-path")
        rows.append({"hierarchy": int(hierarchy), "controllers": controllers.split(",") if controllers else [], "path": path})
    return rows


def process_fact(pid):
    before = incarnation(pid)
    row = {**before, "field_coverage": {}}
    for field, operation in (
        ("cgroups", lambda: cgroups(pid)),
        ("netns_inode", lambda: namespace(pid)),
        ("executable_kind", lambda: executable_kind(pid)),
    ):
        try:
            row[field] = operation()
            row["field_coverage"][field] = {"coverage": "complete"}
        except (OSError, ValueError, IndexError) as error:
            row[field] = None
            row["field_coverage"][field] = {"coverage": "unsupported", **error_class(error)}
    if not same(before):
        raise ValueError("process-changed")
    return row


def executable_kind(pid):
    name = Path(os.readlink(f"/proc/{pid}/exe")).name
    return name if name in ("Runner.Listener", "Runner.Worker", "dockerd", "systemd-resolved", "natsd", "bun", "java", "bash", "sh", "node", "python3", "bazel") else "other"


def ancestry(pid):
    rows, seen = [], set()
    for _ in range(64):
        if pid <= 1 or pid in seen:
            break
        seen.add(pid)
        row = incarnation(pid)
        rows.append(row)
        pid = row["parent"]
    return rows


def owned_stop(record):
    """Only a caller's recorded probe child/server, using an exact pidfd."""
    if not same(record):
        return "already-exited-or-replaced"
    descriptor = os.pidfd_open(record["pid"])
    try:
        if not same(record):
            return "already-exited-or-replaced"
        signal.pidfd_send_signal(descriptor, signal.SIGTERM)
        poller = select.poll()
        poller.register(descriptor, select.POLLIN)
        if not poller.poll(2000):
            signal.pidfd_send_signal(descriptor, signal.SIGKILL)
        return "exited" if poller.poll(2000) else "error"
    finally:
        os.close(descriptor)


def bind(args):
    module = pilot.capture()
    pilot.require_pilot(module)
    words = args.words[1:] if args.words[:1] == ["--"] else args.words
    at = words.index("test")
    startup, options = words[:at], words[at + 1:]
    out = Path(args.out)
    identity, _ = diag.load_json(out / "invocation.json")
    selection, _ = diag.load_json(out / "selection.json")
    if (options[:1] != ["--config=ci"] or options[1:5] != pilot.CONTROLS
            or read(out / "targets.txt") != (LABEL + "\n").encode()
            or selection["labels"] != [LABEL] or identity["entry"] != "pi-envoy-1"
            or identity["entry"] != selection["entry"] or identity["plan_sha256"] != selection["selection"]
            or identity["head"] != os.environ["GITHUB_SHA"]
            or identity["run_id"] != os.environ["GITHUB_RUN_ID"]
            or identity["run_attempt"] != os.environ["GITHUB_RUN_ATTEMPT"]):
        raise ValueError("native-binding")
    with Path(os.environ["PI_OWNERSHIP_REAL_BAZEL"]).open("rb") as binary:
        digest = hashlib.file_digest(binary, "sha256").hexdigest()
    if digest != os.environ["BAZELISK_VERIFY_SHA256"]:
        raise ValueError("client-binding")
    diag.save(safe_dir() / "source.json", fact("complete", source_head=BASE,
              instrumented_head=os.environ["GITHUB_SHA"], label=LABEL, architecture="x86-64", runner="ubuntu-24.04",
              run_id=int(os.environ["GITHUB_RUN_ID"]), run_attempt=int(os.environ["GITHUB_RUN_ATTEMPT"]),
              job="pi-envoy", unit="pi-envoy", leg=1, deadline_minutes=15, bazel_client_sha256=digest,
              native_population="all native cases; no filter", native_surface="host; unrestricted",
              instrumentation_sha256=source_hashes()))
    print(shlex.join(startup))
    return 0


def source_hashes():
    names = [".github/scripts/pi-control-observation.py", ".github/scripts/pi_control_observation_test.py",
             ".github/scripts/pi-ownership-bazel.sh", ".github/scripts/pi-ownership-pilot.sh",
             ".github/scripts/pi-ownership-pilot.py", ".github/scripts/pi-ownership-invocation.py",
             ".github/scripts/pi-ownership-diagnostics.py", ".github/actions/bazel-test/action.yml",
             ".github/workflows/ci.yaml", ".github/workflows/ci-job-pi-envoy.yaml",
             "tools/bazelci/cmd/bazel-shards/plan.go", ".github/ci/configurations.json",
             "packages/pi-envoy/BUILD.bazel", "packages/pi-envoy/package.json", "bazel/bun/defs.bzl",
             "bazel/bun/runner.sh", ".github/scripts/own-servers-capture.py",
             "tools/bazelci/testdata/own-servers/own-servers-targets.json",
             "tools/BUILD.bazel", ".github/scripts/BUILD.bazel", ".github/ci/jobs/BUILD.bazel",
             "tools/bazelci/cmd/bazel-shards/plan_test.go",
             "packages/pi-legion/scripts/skill-scenarios/rig.sh"]
    names.extend(str(path.relative_to(ROOT)) for path in sorted((ROOT / "packages/pi-envoy").rglob("*.test.ts")))
    return {name: pilot.digest(read(ROOT / name, 2 * 1024 * 1024)) for name in names}


def safe_dir():
    path = Path(os.environ["RUNNER_TEMP"]) / "pi-envoy-control-observation-safe"
    path.mkdir(mode=0o700, parents=True, exist_ok=True)
    return path


def socket_table(pid, include_unix=True):
    """Parse each namespace table once; no raw row or Unix name is retained."""
    rows = {}
    for protocol in ("tcp", "tcp6", "udp", "udp6") + (("unix",) if include_unix else ()):
        lines = read(f"/proc/{pid}/net/{protocol}", 2 * 1024 * 1024).decode().splitlines()[1:]
        for line in lines:
            if len(rows) >= MAX_SOCKETS:
                raise ObservationLimit("socket-table-limit")
            fields = line.split()
            if protocol == "unix":
                inode = int(fields[6])
                rows[inode] = {"inode": inode, "family": "unix", "state": int(fields[5], 16),
                               "name_kind": "unnamed" if len(fields) == 7 else ("abstract" if fields[7].startswith("@") else "pathname")}
                continue
            endpoints = {}
            for kind, position in (("local", 1), ("remote", 2)):
                address, port = fields[position].split(":")
                packed = bytes.fromhex(address)
                packed = b"".join(packed[i:i + 4][::-1] for i in range(0, len(packed), 4))
                ip = ipaddress.ip_address(packed)
                endpoints[kind + "_address"], endpoints[kind + "_port"] = str(ip), int(port, 16)
            ip = ipaddress.ip_address(endpoints["remote_address"])
            inode = int(fields[9])
            rows[inode] = {"inode": inode, "family": "ipv6" if protocol.endswith("6") else "ipv4",
                           "transport": "udp" if protocol.startswith("udp") else "tcp", **endpoints,
                           "loopback": ip.is_loopback, "unspecified": ip.is_unspecified,
                           "dns_port": endpoints["remote_port"] == 53, "state": int(fields[3], 16)}
    return rows


def sockets(pid, tables=None, include_unix=True):
    """Join socket inode to this exact process's FDs; never export Unix names."""
    identity = incarnation(pid)
    inodes = set()
    for index, fd in enumerate(Path(f"/proc/{pid}/fd").iterdir()):
        if index >= MAX_SOCKETS:
            raise ObservationLimit("fd-limit")
        try:
            match = re.fullmatch(r"socket:\[([0-9]+)\]", os.readlink(fd))
            if match:
                inodes.add(int(match[1]))
        except FileNotFoundError:
            continue
    if tables is None:
        tables = {}
    netns = namespace(pid)
    key = (netns, include_unix)
    if key not in tables:
        tables[key] = socket_table(pid, include_unix=include_unix)
    rows = [row for inode, row in tables[key].items() if inode in inodes]
    if not same(identity):
        raise ValueError("socket-owner-changed")
    return rows


def runner_facts(out, phase):
    result = fact("partial", cursor_phase=phase, processes=[], diagnostic_events=[], reasons=[], dns_dependency=None,
                  limits={"ancestry": 64, "diagnostic_files": 16, "bytes_per_file": diag.MAX_RUNNER_BYTES,
                          "events_per_file": diag.MAX_EVENTS, "line_bytes": diag.MAX_LINE},
                  dependency_inference="socket endpoints do not prove a required dependency",
                  control_socket_classification="inode ownership only; socket purpose and anonymous pipes are not observed",
                  diagnostic_templates="actions/runner d1eb12d4b115c301201de27d667284e1a80f2ab5")
    try:
        for row in ancestry(os.getpid()):
            pid = row["pid"]
            name = Path(os.readlink(f"/proc/{pid}/exe")).name
            if name in ("Runner.Listener", "Runner.Worker"):
                observed = process_fact(pid)
                observed["ancestry"] = ancestry(pid)
                observed["sockets"] = sockets(pid)
                result["processes"].append(observed)
                if name == "Runner.Listener":
                    version, raw = command([os.readlink(f"/proc/{pid}/exe"), "--version"])
                    text = raw.decode("ascii", errors="strict").strip()
                    result["installed_version"] = text if version["coverage"] == "complete" and re.fullmatch(r"[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}", text) else None
                    result["version_attempt"] = version
        # Reuse the source-bound reducer's file/rotation/incarnation protections.
        # Phase names describe cursor batches only; no restoration is asserted.
        arguments = SimpleNamespace(out=str(out), state=str(Path(os.environ["RUNNER_TEMP"]) / "pi-control-runner-state"),
                                    phase=phase, **{name: "" for name in diag.BOUNDS})
        diag.runner(arguments)
        reduced, _ = diag.load_json(Path(out) / "ownership/diagnostic-only" / f"runner-{phase}.json")
        result["diagnostic_coverage"] = "complete" if reduced["coverage"] == "OBSERVED" else "partial"
        result["diagnostic_events"] = [event for row in reduced["files"] for event in row.get("events", [])]
        result["reasons"] = reduced["reasons"]
        result["diagnostic_limits"] = [{key: row.get(key) for key in (
            "role", "coverage", "omitted_prefix_bytes", "unrecognized_lines", "oversized_lines",
            "incomplete_tail_bytes", "changed_during_read", "reason")} for row in reduced["files"]]
        status, raw = command(["systemctl", "show", "systemd-resolved.service", "--property=MainPID", "--value"])
        result["dns_helper_attempt"] = status
        if raw.strip().isdigit() and int(raw.strip()) > 1:
            pid = int(raw.strip())
            observed = process_fact(pid)
            if observed["executable_kind"] in ("systemd-resolved", None):
                result["system_dns_helper"] = observed
                try:
                    observed["sockets"] = sockets(pid)
                except (OSError, ValueError) as error:
                    observed["sockets_coverage"] = {"coverage": "unsupported", **error_class(error)}
    except (OSError, ValueError, KeyError, IndexError) as error:
        result["reasons"].append(error_class(error))
        if not result["processes"]:
            result["coverage"] = "unsupported"
    return result


def docker_facts():
    result = fact("partial", rule_installed=False, traffic_enforcement_proven=False, containers=[], matching=[])
    kernel = os.uname().release
    result["kernel_release"] = kernel if len(kernel) <= 96 and re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.]+)*", kernel) else None
    result["validation_scope"] = "noncommitting backend validation; kernel packet matching and traffic enforcement remain unknown"
    status, raw = command(["systemctl", "show", "docker.service", "--property=MainPID,LoadState,ActiveState,SubState,ControlGroup"])
    result["systemd_attempt"] = status
    properties = dict(line.split("=", 1) for line in raw.decode(errors="replace").splitlines() if "=" in line)
    result["systemd_unit_loaded"] = True if properties.get("LoadState") == "loaded" else (False if properties.get("LoadState") == "not-found" else None)
    result["daemon_is_systemd_mainpid"] = None
    for name in ("LoadState", "ActiveState", "SubState"):
        result[name] = properties.get(name) if properties.get(name) in ("loaded", "not-found", "active", "inactive", "failed", "running", "dead", "exited") else None
    pid = properties.get("MainPID", "")
    if pid.isdecimal() and int(pid) > 1:
        try:
            result["daemon"] = process_fact(int(pid))
            if result["daemon"]["executable_kind"] is not None:
                result["daemon_is_systemd_mainpid"] = result["daemon"]["executable_kind"] == "dockerd"
        except (OSError, ValueError) as error:
            result["daemon_error"] = error_class(error)
    status, raw = command(["docker", "info", "--format", '{{json .}}'])
    result["docker_attempt"] = status
    try:
        info = json.loads(raw)
        allowed = {"CgroupDriver": {"systemd", "cgroupfs", "none"}, "CgroupVersion": {"1", "2"},
                   "Driver": {"overlay", "overlay2", "overlayfs", "btrfs", "zfs", "vfs", "devicemapper", "fuse-overlayfs"}}
        for name, values in allowed.items():
            result[name] = info.get(name) if info.get(name) in values else None
        version = info.get("ServerVersion")
        result["ServerVersion"] = version if isinstance(version, str) and re.fullmatch(r"[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}(?:[-+][0-9A-Za-z.]{1,24})?", version) else None
    except (ValueError, TypeError):
        result["docker_decode"] = "error"
    daemon_path = next((r["path"].lstrip("/") for r in (result.get("daemon", {}).get("cgroups") or []) if r["hierarchy"] == 0), None)
    for binary in ("iptables", "ip6tables"):
        status, raw = command([binary, "--version"])
        match = re.fullmatch(rb"ip6?tables v([0-9.]+) \((nf_tables|legacy)\)\s*", raw)
        result[binary] = {"attempt": status, "version": match[1].decode() if match else None,
                          "backend": match[2].decode() if match else None}
        for kind, option, value in (("classid", "cgroup", "0"), ("path", "path", daemon_path or "system.slice/docker.service")):
            # --test never commits; --noflush additionally forbids a broad flush.
            # A successful validation is not a hooked rule or a packet test.
            text = f"*filter\n-A OUTPUT -m cgroup --{option} {value} -j RETURN\nCOMMIT\n"
            check, _ = command(["sudo", "-n", binary + "-restore", "--test", "--noflush", "--wait", "2"], data=text.encode())
            result["matching"].append({"family": "ipv6" if binary == "ip6tables" else "ipv4", "kind": kind,
                                       "validation": check, "noninstalled_only": True,
                                       "actual_daemon_path": kind == "path" and daemon_path is not None,
                                       "match_works_for_traffic": None})
    owned = []
    try:
        expected, raw = command(["bash", str(ROOT / "packages/pi-legion/scripts/skill-scenarios/rig.sh"), "judge-inputs"])
        image = json.loads(raw)["images"]["judge"]
        if expected["coverage"] != "complete" or json.loads(os.environ["DOCKER_IMAGES_JSON"])["judge"] != image or not re.fullmatch(r"[A-Za-z0-9._/:@+-]+@sha256:[0-9a-f]{64}", image):
            raise ValueError("image-binding")
        for mode in ("bridge", "host"):
            row = {"network_mode": mode}
            result["containers"].append(row)
            token = uuid.uuid4().hex
            name = "pi-control-observation-" + token
            owned.append((name, token, row))
            try:
                created, raw = command(["docker", "create", "--name=" + name, "--label=org.legion.control-observation=" + token,
                                        "--pull=never", "--network=" + mode, "--read-only", "--cap-drop=ALL",
                                        "--security-opt=no-new-privileges", "--pids-limit=16", "--memory=64m",
                                        "--cpus=0.25", "--entrypoint=/bin/sleep", image, "15"])
                row["create"] = created
                identifier = raw.decode(errors="ignore").strip()
                if created["coverage"] != "complete" or not re.fullmatch(r"[0-9a-f]{64}", identifier):
                    continue
                row["start"], _ = command(["docker", "start", identifier])
                inspected, raw = command(["docker", "inspect", "--format", '{{.State.Pid}}', identifier])
                row["inspect"] = inspected
                if raw.strip().isdigit() and int(raw.strip()) > 1:
                    row["process"] = process_fact(int(raw.strip()))
                    row["ancestry"] = ancestry(int(raw.strip()))
                    daemon_paths = result.get("daemon", {}).get("cgroups")
                    paths = row["process"]["cgroups"]
                    row["same_cgroup_as_daemon"] = paths == daemon_paths if paths is not None and daemon_paths is not None else None
            except (OSError, ValueError, KeyError, TypeError) as error:
                row["error"] = error_class(error)
    except (OSError, ValueError, KeyError, TypeError) as error:
        result["canary_error"] = error_class(error)
    finally:
        for name, token, row in owned:
            try:
                checked, raw = command(["docker", "inspect", "--format",
                                        '{{.Id}} {{index .Config.Labels "org.legion.control-observation"}}', name])
                match = re.fullmatch(rb"([0-9a-f]{64}) ([0-9a-f]{32})\s*", raw)
                if checked["coverage"] == "complete" and match and match[2].decode() == token:
                    row["cleanup"], _ = command(["docker", "rm", "--force", "--volumes", match[1].decode()])
                else:
                    row["cleanup"] = {"coverage": "error", "reason": "exact-created-container-unconfirmed"}
            except (OSError, ValueError) as error:
                row["cleanup"] = {"coverage": "error", **error_class(error)}
    if "daemon" not in result and result["docker_attempt"]["coverage"] != "complete":
        result["coverage"] = "unsupported"
    return result


def probe_command(bazel, root, operation, *options):
    return [bazel, "--ignore_all_rc_files", "--max_idle_secs=15",
            "--output_user_root=" + str(root / "user-root"),
            "--output_base=" + str(root / "output"), operation, *options]


def probe_server(root, pid, client, netns):
    """Bind a newly started server to this probe's private output base."""
    if client is None or client["netns_inode"] != netns or pid <= 1 or pid == client["pid"]:
        raise ValueError("unproven-probe-client")
    server = process_fact(pid)
    if server["netns_inode"] != netns or server["start_ticks"] < client["start_ticks"]:
        raise ValueError("unproven-probe-server")
    descriptor = diag.directory(root)
    try:
        identity = os.fstat(descriptor)
        with diag.beneath(descriptor, "output/server/server.pid.txt") as handle:
            if diag.read_bytes(handle, 64).strip() != str(pid).encode():
                raise ValueError("probe-server-pid-mismatch")
    finally:
        os.close(descriptor)
    if not same(server):
        raise ValueError("probe-server-changed")
    return {**server, "client": client, "probe": {"device": identity.st_dev, "inode": identity.st_ino}}


def namespace_inner(args):
    root = Path(args.probe)
    result = fact("partial", scope="minimal preloaded probe; not native Pi", host_netns_inode=args.host_netns,
                  private_namespace=None, same_server_barrier=None, probe_server_idle_limit_seconds=15)
    server = None
    bazel = args.bazel
    def interrupted(_number, _frame):
        raise InterruptedError()
    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)
    try:
        result["loopback_attempt"], _ = command(["ip", "link", "set", "lo", "up"])
        if result["loopback_attempt"]["coverage"] != "complete":
            raise ValueError("loopback-unavailable")
        os.setgroups([])
        os.setgid(args.gid)
        os.setuid(args.uid)
        result["controller"] = process_fact(os.getpid())
        if result["controller"]["netns_inode"] == args.host_netns:
            raise ValueError("controller-not-private")
        attempted, raw = command(probe_command(bazel, root, "info", "server_pid"), 10, cwd=root)
        result["server_attempt"] = attempted
        if attempted["coverage"] != "complete" or not raw.strip().isdigit():
            raise ValueError("server-unavailable")
        # Publication and cleanup authority begin only after every ownership check.
        server = probe_server(root, int(raw.strip()), attempted.get("process"), result["controller"]["netns_inode"])
        result["server"] = server
        diag.save(root / "owned-server.json", server)
        result["test_attempt"], _ = command(probe_command(bazel, root, "test", "--enable_bzlmod=false", "--nofetch", "--nocache_test_results", "--spawn_strategy=local", "//:probe_test"), 15, cwd=root)
        after, raw = command(probe_command(bazel, root, "info", "server_pid"), 5, cwd=root)
        result["barrier_attempt"] = after
        if after["coverage"] == "complete" and raw.strip().isdigit():
            observed_server = incarnation(int(raw.strip()))
            result["same_server_barrier"] = (observed_server["pid"], observed_server["start_ticks"]) == (server["pid"], server["start_ticks"])
        test, _ = diag.load_json(root / "test-identity.json")
        result["test"] = test
        result["private_namespace"] = (result["controller"]["netns_inode"] != args.host_netns
                                        and result["server"]["netns_inode"] == result["controller"]["netns_inode"]
                                        and test["netns_inode"] == result["controller"]["netns_inode"])
        result["coverage"] = "complete" if (result["private_namespace"] and result["same_server_barrier"]
                                                           and result["test_attempt"]["coverage"] == "complete"
                                                           and (result["test_attempt"].get("process") or {}).get("netns_inode") == result["controller"]["netns_inode"]) else "partial"
    except (OSError, ValueError, KeyError) as error:
        result["error"] = error_class(error)
    finally:
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        if server is not None:
            result["server_cleanup"] = owned_stop(server)
        diag.save(root / "namespace-result.json", result)
    return 0


def namespace_facts():
    result = fact("unsupported", scope="minimal preloaded probe; native Pi remains unrestricted on host",
                  private_namespace=None, same_server_barrier=None, probe_server_idle_limit_seconds=15)
    bazel = os.environ["PI_OWNERSHIP_REAL_BAZEL"]
    with tempfile.TemporaryDirectory(prefix="pi-control-netns-", dir=os.environ["RUNNER_TEMP"]) as temporary:
        root = Path(temporary)
        host_netns = namespace(os.getpid())
        # No external repository, ruleset, toolchain, image or network input.
        (root / "WORKSPACE").write_text("")
        (root / "MODULE.bazel").write_text("module(name = 'control_probe')\n")
        script = "#!/usr/bin/env python3\nimport json,os,pathlib\np=os.getpid()\nf=pathlib.Path('/proc/%s/stat'%p).read_text().rsplit(') ',1)[1].split()\nr={'pid':p,'parent':int(f[1]),'start_ticks':int(f[19]),'netns_inode':os.stat('/proc/self/ns/net').st_ino}\npathlib.Path(" + repr(str(root / "test-identity.json")) + ").write_text(json.dumps(r))\n"
        (root / "probe.bzl").write_text("def _impl(ctx):\n    ctx.actions.write(ctx.outputs.executable, " + repr(script) + ", is_executable = True)\n    return [DefaultInfo(executable = ctx.outputs.executable)]\nprobe_test = rule(implementation = _impl, test = True)\n")
        (root / "BUILD").write_text('load(":probe.bzl", "probe_test")\nprobe_test(name = "probe_test")\n')
        # Warm only this owned server/output base; stop it before unshare.
        host_server = None
        try:
            before, raw = command(probe_command(bazel, root, "info", "server_pid"), 10, cwd=root)
            result["preload_server_attempt"] = before
            if before["coverage"] != "complete" or not raw.strip().isdigit():
                raise ValueError("preload-server-unavailable")
            host_server = probe_server(root, int(raw.strip()), before.get("process"), host_netns)
            result["preload_server"] = host_server
            result["preload"], _ = command(probe_command(bazel, root, "build", "--enable_bzlmod=false", "//:probe_test"), 20, cwd=root)
        except (OSError, ValueError, KeyError) as error:
            result["preload_error"] = error_class(error)
        finally:
            if host_server is not None:
                result["preload_server_cleanup"] = owned_stop(host_server)
        try:
            attempt, _ = command(["sudo", "-n", "unshare", "--net", "--fork", "--kill-child", "--", sys.executable,
                                  str(HERE / "pi-control-observation.py"), "namespace-inner", "--probe", str(root),
                                  "--bazel", bazel, "--uid", str(os.getuid()), "--gid", str(os.getgid()),
                                  "--host-netns", str(host_netns)], 45)
            try:
                observed, _ = diag.load_json(root / "namespace-result.json")
                result.update(observed)
            except (OSError, ValueError):
                result["reason"] = "namespace-entry-or-probe-unavailable"
            result["unshare_attempt"] = attempt
        finally:
            # Also runs when cancellation interrupts namespace entry or testing.
            try:
                server, _ = diag.load_json(root / "owned-server.json")
                if server["netns_inode"] == host_netns:
                    raise ValueError("server-not-private")
                current = probe_server(root, server["pid"], server["client"], server["netns_inode"])
                if current["probe"] != server["probe"] or current["start_ticks"] != server["start_ticks"]:
                    raise ValueError("probe-server-ownership-changed")
                result["outer_server_cleanup"] = owned_stop(server)
            except FileNotFoundError:
                pass
            except (OSError, ValueError, KeyError, TypeError) as error:
                result["outer_server_cleanup_error"] = error_class(error)
    return result


def prepare(args):
    for name, operation in (("namespace", namespace_facts), ("docker", docker_facts),
                            ("runner-before", lambda: runner_facts(args.out, "before-native"))):
        try:
            result = operation()
        except (OSError, ValueError, KeyError, IndexError, TypeError) as error:
            result = fact("error", error=error_class(error))
        diag.save(safe_dir() / (name + ".json"), result)
    return 0


def descendants(root):
    queue, result, seen = [root], [], set()
    while queue:
        pid = queue.pop()
        if pid in seen:
            continue
        seen.add(pid)
        if len(seen) > MAX_PROCESSES:
            raise ObservationLimit("process-limit")
        try:
            identity = incarnation(pid)
            result.append(identity)
            for index, task in enumerate(Path(f"/proc/{pid}/task").iterdir()):
                if index >= MAX_PROCESSES:
                    raise ObservationLimit("thread-limit")
                children = read(task / "children", 16384).split()
                queue.extend(int(child) for child in children)
        except FileNotFoundError:
            continue
    return result


def event_program(roots):
    # Existing TIDs are bound to their process incarnation before attach.
    # Forked descendants inherit scope only from a matching parent. Runner
    # forks are not followed, and sched_process_exit removes each TID.
    initial = " ".join(f"@owned[{int(tid)}] = {int(scope)}; @birth[{int(tid)}] = {int(ticks)};"
                       for tid, (scope, ticks) in roots.items())
    birth = f"(curtask->group_leader->start_boottime / {1000000000 // os.sysconf('SC_CLK_TCK')})"
    matching = f"(!@birth[tid] || @birth[tid] == {birth})"
    program = 'struct addr { unsigned short family; unsigned short port; unsigned int ip; };\n'
    program += 'struct addr6 { unsigned short family; unsigned short port; unsigned int flow; unsigned char ip[16]; };\n'
    program += 'BEGIN { ' + initial + ' printf("READY\\n"); }\n'
    program += f'tracepoint:sched:sched_process_fork /@owned[args->parent_pid] == 1 && {matching}/ {{ @owned[args->child_pid] = 1; }}\n'
    program += 'tracepoint:sched:sched_process_exit /@owned[tid]/ { delete(@owned[tid]); delete(@birth[tid]); }\n'
    for event, pointer in (("connect", "uservaddr"), ("sendto", "addr")):
        prefix = f'printf("E {event} %d %llu %llu %d '
        values = 'pid, nsecs, curtask->group_leader->start_boottime, @owned[tid], '
        program += f'tracepoint:syscalls:sys_enter_{event} /@owned[tid] && {matching}/ {{ $a = (struct addr *)uptr(args->{pointer}); '
        program += 'if ($a->family == 2) { ' + prefix + '4 %s %d\\n", ' + values + 'ntop(2, $a->ip), bswap($a->port)); } '
        program += f'if ($a->family == 10) {{ $b = (struct addr6 *)uptr(args->{pointer}); ' + prefix + '6 %s %d\\n", ' + values + 'ntop(10, $b->ip), bswap($b->port)); } }\n'
    program += 'END { clear(@owned); clear(@birth); }\n'
    return program


def decode_event(line):
    match = re.fullmatch(rb"E (connect|sendto) ([1-9][0-9]{0,9}) ([0-9]{1,24}) ([0-9]{1,24}) (1|2) (4|6) ([0-9a-fA-F:.]{2,64}) ([0-9]{1,5})\n", line)
    if not match or int(match[8]) > 65535:
        raise ValueError("event-format")
    address = ipaddress.ip_address(match[7].decode())
    if address.version != int(match[6]):
        raise ValueError("address-family")
    return {"operation": match[1].decode(), "pid": int(match[2]), "monotonic_ns": int(match[3]),
            "start_boot_ns": int(match[4]), "scope": "bazel-descendant" if match[5] == b"1" else "runner",
            "family": "ipv4" if address.version == 4 else "ipv6", "remote_address": str(address),
            "remote_port": int(match[8]), "loopback": address.is_loopback, "dns_port": int(match[8]) == 53,
            "result": "attempt-only; syscall return not observed"}


def event_process(event):
    """Keep kernel attribution even when /proc no longer names that incarnation."""
    try:
        row = incarnation(event["pid"])
        if row["start_ticks"] == event["start_boot_ns"] * os.sysconf("SC_CLK_TCK") // 1000000000:
            return row, "matched"
        return None, "incarnation-changed"
    except (FileNotFoundError, ProcessLookupError):
        return None, "exited-before-decode"
    except (OSError, ValueError, IndexError):
        return None, "unavailable"


def drain_events(trace, buffer, result):
    consumed = 0
    while consumed < MAX_DRAIN_BYTES:
        try:
            chunk = os.read(trace.stdout.fileno(), min(65536, MAX_DRAIN_BYTES - consumed))
        except BlockingIOError:
            break
        if not chunk:
            result["event_attempt"]["eof"] = True
            break
        consumed += len(chunk)
        buffer += chunk
        while b"\n" in buffer:
            line, buffer = buffer.split(b"\n", 1)
            if len(line) > 512:
                result["event_attempt"]["unprocessed_batch_bytes"] = len(line) + 1 + len(buffer)
                raise ObservationLimit("event-line-limit")
            if line == b"READY":
                result["event_attempt"]["attached"] = True
                continue
            try:
                event = decode_event(line + b"\n")
            except ValueError:
                result["event_attempt"]["decoder_errors"] += 1
                continue
            if len(result["events"]) >= MAX_EVENTS:
                result["event_attempt"]["unprocessed_batch_bytes"] = len(line) + 1 + len(buffer)
                raise ObservationLimit("event-limit")
            event["process"], event["process_lookup"] = event_process(event)
            if event["process"] is None:
                result["missed_processes"] += 1
            result["events"].append(event)
            if len(result["events"]) >= MAX_EVENTS:
                result["event_attempt"]["unprocessed_batch_bytes"] = len(buffer)
                raise ObservationLimit("event-limit")
        if len(buffer) > 512:
            result["event_attempt"]["unprocessed_batch_bytes"] = len(buffer)
            raise ObservationLimit("event-line-limit")
    return buffer


def sample_sockets(pid, known, sampled, result, start):
    tables = {}
    for row in descendants(pid):
        try:
            key = (row["pid"], row["start_ticks"])
            if key not in known:
                if len(known) >= MAX_PROCESSES:
                    raise ObservationLimit("process-limit")
                current = process_fact(row["pid"])
                if current["start_ticks"] != row["start_ticks"]:
                    raise ValueError("descendant-incarnation-changed")
                known[key] = current
            connections = sockets(row["pid"], tables, include_unix=False)
            if not same(row):
                result["missed_processes"] += 1
                continue
            for connection in connections:
                if connection["unspecified"]:
                    continue
                encoded = json.dumps([key, connection], sort_keys=True)
                if encoded in sampled:
                    continue
                if len(sampled) >= MAX_SAMPLES:
                    raise ObservationLimit("socket-sample-limit")
                sampled.add(encoded)
                result["socket_samples"].append({"process": row, "elapsed_seconds": round(time.monotonic() - start, 6), **connection})
        except ObservationLimit:
            raise
        except (FileNotFoundError, ProcessLookupError):
            result["missed_processes"] += 1
        except (OSError, ValueError, IndexError):
            result["sample_errors"] += 1
    result["samples"] += 1


def observe(args):
    pid, ticks = (int(value) for value in args.server.split(":"))
    server = {"pid": pid, "start_ticks": ticks}
    if not same(server):
        raise ValueError("server-incarnation")
    running = True
    result = fact("partial", server=process_fact(pid), socket_samples=[], events=[], process_incarnations=[],
                  event_attempt={"coverage": "unsupported", "decoder_errors": 0},
                  missed_processes=0, sample_errors=0, samples=0, iterations=0, termination_reason=None,
                  dns_required=None, nonloopback_required=None,
                  limits={"seconds": 900, "sample_interval_seconds": INTERVAL, "processes": MAX_PROCESSES,
                          "socket_rows_per_process": MAX_SOCKETS, "events": MAX_EVENTS,
                          "socket_samples": MAX_SAMPLES, "event_line_bytes": 512, "drain_bytes_per_iteration": MAX_DRAIN_BYTES},
                  gaps=["sampling misses transient sockets and fork/exit races", "existing descendants before BPF attach may be missed",
                        "sendmsg/sendmmsg, inherited sockets, resolver IPC and packet success are not traced",
                        "BPF loss/decoder failure and process lookup races leave coverage partial",
                        "server descendants include Bazel helpers, not only the public target",
                        "DNS means destination port 53 only; encrypted DNS cannot be identified"])

    def stop(number, _frame):
        nonlocal running
        result["observer_signal"] = number
        running = False

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    trace, trace_owner = None, None
    buffer = b""
    known, sampled, roots = {}, set(), {}
    start = time.monotonic()
    ready_deadline = start + 3
    published = False
    try:
        for row in descendants(pid):
            try:
                for task in Path(f"/proc/{row['pid']}/task").iterdir():
                    if len(roots) >= MAX_PROCESSES:
                        raise ObservationLimit("thread-limit")
                    roots[int(task.name)] = (1, row["start_ticks"])
            except (FileNotFoundError, ProcessLookupError):
                result["missed_processes"] += 1
        for row in ancestry(os.getpid()):
            try:
                if executable_kind(row["pid"]) in ("Runner.Listener", "Runner.Worker"):
                    for task in Path(f"/proc/{row['pid']}/task").iterdir():
                        if len(roots) >= MAX_PROCESSES:
                            raise ObservationLimit("thread-limit")
                        roots[int(task.name)] = (2, row["start_ticks"])
            except ObservationLimit:
                raise
            except (OSError, ValueError):
                result["missed_processes"] += 1
        try:
            # The root-side deadline also bounds a group the runner UID cannot signal.
            trace = subprocess.Popen(["sudo", "-n", "timeout", "--signal=INT", "--kill-after=3s", "900s",
                                      "bpftrace", "-q", "-e", event_program(roots)],
                                     stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, start_new_session=True)
            trace_owner = incarnation(trace.pid)
            trace_owner["privileged"] = True
            os.set_blocking(trace.stdout.fileno(), False)
            result["event_attempt"].update(coverage="partial", attached=None)
        except (OSError, ValueError, IndexError) as error:
            result["event_attempt"].update(coverage="unsupported", **error_class(error))
        while running and time.monotonic() - start < 900:
            iteration_start = time.monotonic()
            result["iterations"] += 1
            if trace is not None:
                buffer = drain_events(trace, buffer, result)
                if trace.poll() is not None:
                    result["event_attempt"].update(exit_status=trace.returncode, coverage="unsupported" if not result["event_attempt"].get("attached") else "partial")
                elif not result["event_attempt"].get("attached") and time.monotonic() >= ready_deadline:
                    result["event_attempt"]["cleanup"] = stop_process(trace, trace_owner, signal.SIGINT, 3)
                    result["event_attempt"].update(attach_deadline_reached=True, exit_status=trace.returncode, coverage="unsupported")
                    trace.stdout.close()
                    trace = None
            if not published and (time.monotonic() >= ready_deadline or result["event_attempt"].get("attached")):
                (Path(args.out) / "ownership/control-observer.ready").touch(exist_ok=True)
                published = True
            if not same(server):
                result["termination_reason"] = "server-changed-or-exited"
                break
            try:
                sample_sockets(pid, known, sampled, result, start)
            except ObservationLimit:
                raise
            except (OSError, ValueError, IndexError):
                result["sample_errors"] += 1
            # A failed sample does not turn persistence into a 100 ms full rewrite.
            if result["iterations"] % 10 == 0:
                result["process_incarnations"] = list(known.values())
                diag.save(safe_dir() / "network.json", result)
            time.sleep(max(0, INTERVAL - (time.monotonic() - iteration_start)))
        if result["termination_reason"] is None:
            result["termination_reason"] = "observer-signal" if not running else "deadline"
    except ObservationLimit as error:
        result["termination_reason"] = str(error)
        result["limit_reached"] = True
    except (OSError, ValueError, IndexError) as error:
        result["termination_reason"] = "observer-error"
        result["error"] = error_class(error)
    finally:
        try:
            if trace is not None:
                result["event_attempt"]["cleanup"] = stop_process(trace, trace_owner, signal.SIGINT, 3)
                result["event_attempt"]["exit_status"] = trace.returncode
                if not result.get("limit_reached"):
                    try:
                        buffer = drain_events(trace, buffer, result)
                    except ObservationLimit as error:
                        result["termination_reason"] = str(error)
                        result["limit_reached"] = True
        except (OSError, ValueError, IndexError, subprocess.TimeoutExpired) as error:
            result["event_attempt"]["cleanup_error"] = error_class(error)
            result["event_attempt"]["cleanup"] = {"coverage": "error"}
        finally:
            if trace is not None:
                try:
                    trace.stdout.close()
                except OSError as error:
                    result["event_attempt"]["pipe_close_error"] = error_class(error)
            result["elapsed_seconds"] = round(time.monotonic() - start, 6)
            result["process_incarnations"] = list(known.values())
            result["event_attempt"]["incomplete_tail_bytes"] = None if result.get("limit_reached") else len(buffer)
            result["event_attempt"]["undrained_pipe_possible"] = bool(result.get("limit_reached"))
            diag.save(safe_dir() / "network.json", result)
    return 0


def native_cases(out):
    result = fact("partial", label=LABEL, cases=[], reasons=[], case_limit=MAX_CASES, file_limit=diag.MAX_FILE)
    state = Path(os.environ["RUNNER_TEMP"]) / "pi-ownership-diagnostic-pi-envoy-pi-envoy-1/native.json"
    root = None
    try:
        binding, _ = diag.load_json(state)
        document, digest = diag.load_json(binding["aquery"])
        if digest != binding["aquery_sha256"] or binding["label"] != LABEL:
            raise ValueError("binding-changed")
        actions = diag.declared_actions(document, LABEL)
        root = diag.directory(binding["execution_root"])
        for action in actions:
            relative = action["outputs"]["test.outputs"]["path"] + "/" + diag.native_names(LABEL)[2]
            with diag.beneath(root, relative) as descriptor:
                if os.fstat(descriptor).st_size > diag.MAX_FILE:
                    raise ValueError("report-limit")
                raw = diag.read_bytes(descriptor, diag.MAX_FILE + 1)
            result["cases"].extend(decode_cases(raw, action["action"]))
        result["coverage_basis"] = "decoded available report only; no full-population or ownership claim"
    except (OSError, ValueError, KeyError, IndexError, ET.ParseError) as error:
        result["reasons"].append(error_class(error))
    finally:
        if root is not None:
            os.close(root)
    return result


def decode_cases(raw, action):
    # Do not serialize XML attributes wholesale, exception text or system-out.
    if len(raw) > diag.MAX_FILE or b"<!DOCTYPE" in raw or b"<!ENTITY" in raw:
        raise ValueError("unsafe-report")
    document = ET.fromstring(raw)
    if document.tag != "testsuites":
        raise ValueError("report-format")
    rows = []
    for names, case in cases(document):
        if len(rows) >= MAX_CASES or any(len(name) > 2048 or any(ord(c) < 32 for c in name) for name in names):
            raise ValueError("case-limit")
        seconds = float(case.attrib["time"])
        if not math.isfinite(seconds) or seconds < 0:
            raise ValueError("case-time")
        rows.append({"action": action, "name": " > ".join(names), "seconds": seconds,
                     "status": "fail" if case.find("failure") is not None or case.find("error") is not None else ("skip" if case.find("skipped") is not None else "pass")})
    return rows


def server_observation(row, phase):
    result = {"phase": phase, "command_status": None, "established": None}
    status = row.get("command_status")
    if type(status) is int and 0 <= status <= 255:
        result["command_status"] = status
    for name in ("expected_incarnation", "observed_incarnation"):
        value = row.get(name)
        result[name] = value if isinstance(value, str) and re.fullmatch(r"[1-9][0-9]{0,9}:[0-9]{1,24}", value) else None
    for name in ("started_ns", "ended_ns"):
        value = row.get(name)
        result[name] = int(value) if isinstance(value, str) and re.fullmatch(r"[0-9]{1,24}", value) else None
    if status == 0 and result["expected_incarnation"] and result["observed_incarnation"]:
        result["established"] = result["expected_incarnation"] == result["observed_incarnation"]
    return result


def finalize(args):
    out = Path(args.out)
    summary = fact("partial", hook_exit_status=None, native_bazel_exit_status=None, cleanup_status=None,
                   network_restriction_installed=False, ownership_verdict=None, fact_kinds={})
    # A prebuild failure or interrupted wait may leave no native exit file.
    # The enclosing hook status is not an observed native Bazel exit.
    try:
        previous, _ = diag.load_json(safe_dir() / "summary.json")
        for name in ("hook_exit_status", "native_bazel_exit_status", "cleanup_status"):
            value = previous.get(name)
            if type(value) is int and 0 <= value <= 255:
                summary[name] = value
    except (OSError, ValueError):
        pass
    if args.status is not None:
        summary["hook_exit_status"] = args.status
        summary["cleanup_status"] = args.cleanup_status
    try:
        status = read(out / "ownership/native-bazel.exit", 16).decode().strip()
        if status.isdecimal() and 0 <= int(status) <= 255:
            summary["native_bazel_exit_status"] = int(status)
    except (OSError, ValueError):
        pass
    for phase in ("before", "terminal"):
        try:
            row, _ = diag.load_json(out / f"ownership/server-{phase}.json")
            # Private row contains argv and file locators: export these fields only.
            summary["server_" + phase] = server_observation(row, phase)
        except (OSError, ValueError):
            summary["server_" + phase] = None
    try:
        pid, ticks = read(out / "ownership/test-client.identity", 80).decode().split()
        if not re.fullmatch(r"[1-9][0-9]{0,9}", pid) or not re.fullmatch(r"[0-9]{1,24}", ticks):
            raise ValueError("native-client-identity")
        summary["native_client"] = {"pid": int(pid), "start_ticks": int(ticks)}
    except (OSError, ValueError):
        summary["native_client"] = None
    phase = "hook-finalization" if args.status is not None else "host-finalization"
    name = "runner-after-hook" if args.status is not None else "runner-after-host"
    diag.save(safe_dir() / (name + ".json"), runner_facts(out, phase))
    diag.save(safe_dir() / "native-cases.json", native_cases(out))
    for name in ("namespace", "docker", "network", "runner-before", "runner-after-hook", "runner-after-host", "native-cases"):
        try:
            row, _ = diag.load_json(safe_dir() / (name + ".json"))
            summary["fact_kinds"][name] = row["coverage"] if row.get("coverage") in ("complete", "partial", "unsupported", "error") else "error"
        except (OSError, ValueError, KeyError):
            summary["fact_kinds"][name] = "error"
            diag.save(safe_dir() / (name + ".json"), fact("error", reason="observation-not-reached", attempted=False))
    diag.save(safe_dir() / "summary.json", summary)
    return 0


def main():
    parser = diag.Parser(description=__doc__)
    sub = parser.add_subparsers(dest="operation", required=True, parser_class=diag.Parser)
    for operation, function in (("bind", bind), ("prepare", prepare), ("observe", observe), ("finalize", finalize),
                                ("namespace-inner", namespace_inner), ("stop-owned-group", stop_owned_group)):
        command_parser = sub.add_parser(operation)
        command_parser.set_defaults(function=function)
        if operation == "stop-owned-group":
            command_parser.add_argument("--controller", required=True)
            command_parser.add_argument("--child", required=True)
            command_parser.add_argument("--number", type=int, required=True)
        elif operation == "namespace-inner":
            command_parser.add_argument("--probe", required=True)
            command_parser.add_argument("--bazel", required=True)
            for name in ("uid", "gid", "host-netns"):
                command_parser.add_argument("--" + name, type=int, required=True)
        else:
            command_parser.add_argument("--out", required=True)
        if operation == "bind":
            command_parser.add_argument("words", nargs=argparse.REMAINDER)
        if operation == "observe":
            command_parser.add_argument("--server", required=True)
        if operation == "finalize":
            command_parser.add_argument("--status", type=int)
            command_parser.add_argument("--cleanup-status", type=int)
    args = parser.parse_args()
    if args.operation == "prepare":
        def cancel(number, _frame):
            raise CaptureCancelled(number)
        signal.signal(signal.SIGTERM, cancel)
        signal.signal(signal.SIGINT, cancel)
    try:
        if args.operation not in ("namespace-inner", "stop-owned-group") and (os.environ.get("GITHUB_REF") != REF or os.environ.get("GITHUB_EVENT_NAME") != "workflow_dispatch"):
            raise ValueError("exact-ref-required")
        return args.function(args)
    except CaptureCancelled as error:
        return 128 + error.number
    except (OSError, ValueError, KeyError, IndexError, TypeError, ET.ParseError):
        print("pi-control-observation: unavailable typed observation", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())

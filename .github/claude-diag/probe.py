#!/usr/bin/env python3
"""One hosted ARM64 whole-target observation; no retries or external retention service."""
import base64
import ctypes
import json
import os
from pathlib import Path
import re
import selectors
import shutil
import signal
import socket
import subprocess
import sys
import time

from patch_source import EXPECTED, EXPECTED_TREE

PACKAGE = Path(__file__).resolve().parent
RUNNER_TEMP = Path(os.environ.get("RUNNER_TEMP", "/tmp"))
ROOT = RUNNER_TEMP / "claude-diag-work"
SOCKET = Path(os.environ.get("LEGION_DIAG_SOCKET", str(ROOT / "marks.sock")))
OUT = RUNNER_TEMP / "claude-diag-out"
SOURCE = RUNNER_TEMP / "diag-src"
TARGET = "//packages/claude-envoy:bun_test"
OUTER_SECONDS = 720
WORK_STOP_SECONDS = 600
FINALIZE_STOP_SECONDS = 630
URL_USERINFO_RE = re.compile(rb"([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s@]+)@")
URL_QUERY_RE = re.compile(rb"([a-zA-Z][a-zA-Z0-9+.-]*://[^\s?]+)\?[^\s]*")


class Incomplete(RuntimeError):
    pass


def redact_word(word):
    lower = word.lower()
    if b"authorization:" in lower:
        return b"Authorization: [REDACTED]"
    if b"bearer " in lower:
        return b"[REDACTED-BEARER]"
    cleaned = URL_USERINFO_RE.sub(rb"\1[REDACTED]@", word)
    return URL_QUERY_RE.sub(rb"\1?[REDACTED-QUERY]", cleaned)


def redact_argv(words):
    cleaned, redact_next = [], False
    for word in words:
        if redact_next:
            cleaned.append(b"[REDACTED]")
            redact_next = word.lower().strip() == b"bearer"
        else:
            cleaned.append(redact_word(word))
            redact_next = word.lower().strip() in (b"authorization:", b"bearer")
    return cleaned


def proc(pid):
    """Read a PID incarnation, redacting argv before either text or base64 storage."""
    try:
        raw = Path(f"/proc/{pid}/stat").read_bytes()
        fields = raw[raw.rindex(b") ") + 2:].split()
        words = redact_argv(Path(f"/proc/{pid}/cmdline").read_bytes().split(b"\0"))
        argv = b"\0".join(words)
        try:
            executable = os.readlink(f"/proc/{pid}/exe") if fields[0] != b"Z" else None
        except OSError as error:
            executable = {"unavailable": str(error)}
        after = Path(f"/proc/{pid}/stat").read_bytes()
        after_fields = after[after.rindex(b") ") + 2:].split()
        if after_fields[19] != fields[19]:
            return None
        return {"pid": pid, "start": fields[19].decode(),
                "state": fields[0].decode(), "ppid": int(fields[1]),
                "pgid": int(fields[2]), "sid": int(fields[3]),
                "argv_base64": base64.b64encode(argv).decode(),
                "argv": [x.decode(errors="backslashreplace") for x in argv.rstrip(b"\0").split(b"\0")],
                "argv_note": "NUL-delimited argv; Authorization, Bearer, URL userinfo and URL queries redacted",
                "exe": executable}
    except (OSError, ValueError, IndexError):
        return None


def children(pid):
    found = set()
    try:
        paths = list(Path(f"/proc/{pid}/task").glob("*/children"))
    except OSError:
        return []
    for path in paths:
        try:
            ids = path.read_text().split()
        except OSError:
            continue
        for text in ids:
            try:
                child = int(text)
                status = Path(f"/proc/{child}/status").read_text().splitlines()
            except (OSError, ValueError):
                continue
            # A task's children list can contain thread IDs: keep group leaders only.
            if any(line.startswith("Tgid:") and line.partition(":")[2].strip() == str(child)
                   for line in status):
                found.add(child)
    return sorted(found)


def walk(pid, start, result):
    before = proc(pid)
    if before is None or before["start"] != start or (pid, start) in result:
        return
    result[(pid, start)] = before
    for child in children(pid):
        seen, parent, again = proc(child), proc(pid), proc(child)
        if (seen and parent and again and parent["start"] == start and
                seen["ppid"] == pid and again["start"] == seen["start"] and again["ppid"] == pid):
            walk(child, seen["start"], result)


def write_json(path, value):
    with open(path, "x") as handle:
        json.dump(value, handle, indent=2)
        handle.write("\n")
        handle.flush()
        os.fsync(handle.fileno())


def preflight_capabilities():
    """Exercise pidfd readiness, subreaper adoption and /proc child visibility."""
    if sys.version_info < (3, 11):
        raise Incomplete("setup incomplete: Python >= 3.11 is required")
    if not hasattr(os, "pidfd_open") or not hasattr(signal, "pidfd_send_signal"):
        raise Incomplete("setup incomplete: Python pidfd support is unavailable")
    libc = ctypes.CDLL(None, use_errno=True)
    if libc.prctl(36, 1, 0, 0, 0) != 0:  # PR_SET_CHILD_SUBREAPER
        raise Incomplete("setup incomplete: PR_SET_CHILD_SUBREAPER refused")
    sel = selectors.DefaultSelector()
    gpid = gfd = cfd = child = None
    try:
        snippet = (
            "import subprocess, sys; "
            "p = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(30)'], "
            "stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL); "
            "print(p.pid, flush=True)"
        )
        child = subprocess.Popen([sys.executable, "-c", snippet], stdin=subprocess.DEVNULL,
                                 stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        cfd = os.pidfd_open(child.pid)
        sel.register(cfd, selectors.EVENT_READ)
        out, err = child.communicate(timeout=5)
        if child.returncode != 0 or not out.strip().isdigit():
            raise Incomplete("setup incomplete: capability child failed: " + err.decode(errors="replace")[:200])
        gpid = int(out.strip())
        gfd = os.pidfd_open(gpid)
        if not sel.select(timeout=5):
            raise Incomplete("setup incomplete: pidfd readiness did not fire on child exit")
        sel.unregister(cfd)
        os.close(cfd)
        cfd = None
        deadline = time.monotonic() + 3
        adopted = False
        while time.monotonic() < deadline:
            info = proc(gpid)
            if info and info["ppid"] == os.getpid():
                adopted = True
                break
            time.sleep(0.02)
        if not adopted or gpid not in children(os.getpid()):
            raise Incomplete("setup incomplete: orphan adoption or /proc children visibility failed")
        sel.register(gfd, selectors.EVENT_READ)
        signal.pidfd_send_signal(gfd, signal.SIGKILL)
        if not sel.select(timeout=5):
            raise Incomplete("setup incomplete: pidfd readiness did not fire after SIGKILL")
        sel.unregister(gfd)
        os.close(gfd)
        gfd = None
        os.waitpid(gpid, 0)
        gpid = None
    finally:
        sel.close()
        for fd in (cfd, gfd):
            if fd is not None:
                try:
                    signal.pidfd_send_signal(fd, signal.SIGKILL)
                except OSError:
                    pass
                os.close(fd)
        if child is not None and child.poll() is None:
            try:
                child.wait(timeout=1)
            except subprocess.TimeoutExpired:
                pass
        if gpid is not None:
            try:
                os.waitpid(gpid, os.WNOHANG)
            except ChildProcessError:
                pass
    return {"python_version": sys.version.split()[0], "pidfd_selector": True,
            "child_subreaper_adopted": True, "proc_task_children_visible": True}


def marker_main():
    phase, name, status, text_pid = sys.argv[2:]
    value = {"phase": phase, "stage": name, "status": status,
             "process": proc(int(text_pid)), "wall_ns": time.time_ns(),
             "monotonic_ns": time.monotonic_ns()}
    if value["process"] is None:
        raise Incomplete("observer could not read the marking process")
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as client:
        client.settimeout(3)
        client.connect(str(SOCKET))
        client.sendall(json.dumps(value).encode() + b"\n")
        client.shutdown(socket.SHUT_WR)
        if client.recv(2) != b"OK":
            raise Incomplete("observer did not acknowledge marker and process snapshot")


def bazel_argv(executable):
    return [str(executable), "--nosystem_rc", "--nohome_rc", "--batch",
            "--output_user_root=" + str(ROOT / "bazel"), "test", "--config=ci",
            "--repository_cache=" + str(ROOT / "repository-cache"),
            "--disk_cache=" + str(ROOT / "disk-cache"),
            "--remote_cache=", "--remote_upload_local_results=false",
            "--runs_per_test=1", "--flaky_test_attempts=1", "--nocache_test_results",
            "--test_output=streamed", "--nozip_undeclared_test_outputs",
            "--build_event_json_file=" + str(OUT / "bep.json.partial"),
            "--nobuild_event_json_file_path_conversion",
            "--execution_log_compact_file=" + str(OUT / "execution-log.binpb.zst.partial"),
            "--test_env=LEGION_TEST_CODEX", "--test_env=LEGION_E2E=1",
            "--test_env=PYTHONDONTWRITEBYTECODE=1",
            "--test_env=LEGION_DIAG_PACKAGE=" + str(PACKAGE),
            "--test_env=LEGION_DIAG_OUT=" + str(OUT),
            "--test_env=LEGION_DIAG_SOCKET=" + str(SOCKET),
            "--test_arg=--preload", "--test_arg=" + str(PACKAGE / "bun-observer.cjs"),
            TARGET]


class Probe:
    def __init__(self):
        if "RUNNER_TEMP" not in os.environ or not RUNNER_TEMP.is_absolute():
            raise Incomplete("setup incomplete: an absolute hosted RUNNER_TEMP is required")
        OUT.mkdir(exist_ok=True)
        (OUT / "attempt.lock").open("x").close()
        ROOT.mkdir()  # Never reuse a source-independent socket or Bazel output root.
        if len(os.fsencode(SOCKET)) > 107:
            raise Incomplete("setup incomplete: runner temporary socket path is too long")
        started = int(os.environ["DIAG_JOB_START_EPOCH"])
        elapsed = time.time() - started
        if elapsed < 0 or elapsed > OUTER_SECONDS:
            raise Incomplete("setup incomplete: job budget epoch is invalid or expired")
        self.stop = time.monotonic() + WORK_STOP_SECONDS - elapsed
        self.final_stop = time.monotonic() + FINALIZE_STOP_SECONDS - elapsed
        self.selector = selectors.DefaultSelector()
        self.server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.server.bind(str(SOCKET))
        self.server.listen()
        self.server.setblocking(False)
        self.selector.register(self.server, selectors.EVENT_READ, ("server", None))
        self.owned = {}
        self.popen_pids = set()
        self.actual_bun = set()
        self.snap_sequence = 0
        self.next_snapshot = 0
        self.observer_faults = 0
        self.interrupted = None
        self.stage = "setup"
        self.raw_bazel_rc = None
        self.workload_termination = "not-started"
        self.bazel_started = False
        self.bazel_process = None
        self.events = open(OUT / "markers.jsonl", "xb", buffering=0)
        self.incarnations = open(OUT / "incarnations.jsonl", "xb", buffering=0)
        for sig in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
            signal.signal(sig, lambda number, frame: setattr(self, "interrupted", number))
        self.event({"phase": "begin", "stage": "probe", "status": "setup",
                    "process": proc(os.getpid()), "snapshot": self.snapshot("setup-entry")})

    def event(self, value):
        value = dict(value, observed_wall_ns=time.time_ns(), observed_monotonic_ns=time.monotonic_ns())
        self.events.write(json.dumps(value).encode() + b"\n")
        os.fsync(self.events.fileno())
        summary = {key: value[key] for key in
                   ("phase", "stage", "status", "raw_exit", "ownership", "snapshot", "pid", "start")
                   if key in value}
        print("DIAG_STAGE " + json.dumps(summary, separators=(",", ":")), flush=True)

    def remember(self, item):
        key = (item["pid"], item["start"])
        if key in self.owned or item["pid"] == os.getpid() or item["state"] == "Z":
            return
        try:
            fd = os.pidfd_open(item["pid"])
        except OSError:
            return
        after = proc(item["pid"])
        if after is None or after["start"] != item["start"]:
            os.close(fd)
            return
        self.owned[key] = {"fd": fd, "exit_seen": False, "exit_reported": False}
        self.selector.register(fd, selectors.EVENT_READ, ("pidfd", key))
        record = {"pid": key[0], "start": key[1], "first_observed_wall_ns": time.time_ns(), "process": after}
        self.incarnations.write(json.dumps(record).encode() + b"\n")
        os.fsync(self.incarnations.fileno())

    def collect(self):
        found = {}
        me = proc(os.getpid())
        if me:
            walk(os.getpid(), me["start"], found)
        # Remembered incarnations remain owned after reparenting. Never scan the machine.
        for key, owned in list(self.owned.items()):
            if not owned["exit_seen"]:
                walk(*key, found)
        for item in found.values():
            self.remember(item)
        return found

    def verify_ancestry(self, item):
        me = proc(os.getpid())
        if me is None:
            return False
        my_key = (os.getpid(), me["start"])
        current = proc(item["pid"])
        if current is None or current["start"] != item["start"]:
            return False
        seen = {(current["pid"], current["start"])}
        for _ in range(64):
            ppid = current["ppid"]
            if ppid <= 1:
                return False
            parent, again = proc(ppid), proc(current["pid"])
            if parent is None or again is None or again["start"] != current["start"] or again["ppid"] != ppid:
                return False
            pkey = (parent["pid"], parent["start"])
            if pkey == my_key:
                return True
            owned = self.owned.get(pkey)
            if owned is not None and not owned["exit_seen"]:
                return True
            if pkey in seen:
                return False
            seen.add(pkey)
            current = parent
        return False

    def verify_emitter(self, item):
        incarnation = (item["pid"], item["start"])
        for attempt in range(3):
            if incarnation in self.collect():
                return "verified-tree"
            if attempt < 2:
                time.sleep(0.01)
        if self.verify_ancestry(item):
            return "verified-ancestry"
        return "unverified"

    def snapshot(self, reason):
        live = self.collect()
        live_rows, exited_since_last = [], []
        exited_total = 0
        for key, owned in self.owned.items():
            if owned["exit_seen"]:
                exited_total += 1
                if not owned["exit_reported"]:
                    owned["exit_reported"] = True
                    exited_since_last.append({"pid": key[0], "start": key[1]})
            elif key in live:
                live_rows.append({"pid": key[0], "start": key[1], "current": live[key]})
        self.snap_sequence += 1
        path = OUT / f"processes-{self.snap_sequence:05d}.json"
        totals = {"owned_total": len(self.owned), "live_count": len(live_rows), "exited_count": exited_total}
        write_json(path, {"reason": reason, "wall_ns": time.time_ns(), "monotonic_ns": time.monotonic_ns(),
                          "live": live_rows, "exited_since_last": exited_since_last, "totals": totals,
                          "full_history_file": "incarnations.jsonl",
                          "enumeration": "non-atomic owned descendants; processes exiting during a walk may be absent"})
        print("DIAG_SNAPSHOT " + json.dumps({"file": path.name, "reason": reason, **totals},
                                            separators=(",", ":")), flush=True)
        return path.name

    def spawn(self, argv, label, env=None):
        stdout = open(OUT / (label + ".stdout.partial"), "xb", buffering=0)
        stderr = open(OUT / (label + ".stderr.partial"), "xb", buffering=0)
        process = subprocess.Popen(argv, cwd=SOURCE, env=env, stdin=subprocess.DEVNULL,
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, bufsize=0)
        self.popen_pids.add(process.pid)
        # A bound or failed Popen before this point must never claim Bazel started.
        if label == "bazel":
            self.bazel_started = True
            self.bazel_process = process
            self.workload_termination = "diagnostic-interrupted"
        item = proc(process.pid)
        if item:
            self.remember(item)
        state = {"process": process, "streams": 2, "label": label}
        for pipe, output in zip((process.stdout, process.stderr), (stdout, stderr)):
            os.set_blocking(pipe.fileno(), False)
            self.selector.register(pipe, selectors.EVENT_READ, ("output", (state, output)))
        self.event({"phase": "spawn", "stage": label, "argv": argv, "process": item})
        return state

    def run(self, argv, label, env=None, finalizing=False):
        if not finalizing:
            self.check_bound()
        elif time.monotonic() >= self.final_stop:
            raise Incomplete("finalization budget exhausted before source reversal")
        state = self.spawn(argv, label, env)
        self.stage = label
        deadline = min(self.final_stop, time.monotonic() + 15) if finalizing else self.stop
        while True:
            rc = state["process"].poll()
            if rc is not None and label == "bazel":
                self.raw_bazel_rc = rc
                self.workload_termination = "normal-return"
            if rc is not None and not state["streams"]:
                break
            self.tick()
            if time.monotonic() >= deadline:
                raise Incomplete("source reversal exceeded its budget" if finalizing else
                                 "diagnostic work bound reached; finalization reserve starts")
            if not finalizing:
                self.check_bound()
        self.popen_pids.discard(state["process"].pid)
        self.event({"phase": "end", "stage": label, "raw_exit": rc,
                    "snapshot": self.snapshot(label + "-end")})
        return rc

    def check_bound(self):
        if self.interrupted:
            raise Incomplete("probe interrupted by signal " + str(self.interrupted))
        if time.monotonic() >= self.stop:
            raise Incomplete("diagnostic work bound reached; finalization reserve starts")

    def signal_owned(self, sig):
        self.collect()
        for owned in list(self.owned.values()):
            if owned["exit_seen"] or owned["fd"] is None:
                continue
            try:
                signal.pidfd_send_signal(owned["fd"], sig)
            except OSError:
                pass

    def handle_marker_client(self, connection, buffer):
        try:
            chunk = connection.recv(65536)
        except OSError:
            chunk = b""
        buffer.extend(chunk)
        if b"\n" not in buffer and len(buffer) < 262144:
            if not chunk:
                self.selector.unregister(connection)
                connection.close()
            return
        try:
            value = json.loads(buffer)
            item = value["process"]
            incarnation = (item["pid"], item["start"])
            ownership = self.verify_emitter(item)
            value["ownership"] = ownership
            if ownership != "unverified":
                self.remember(item)
                if value["stage"] == "actual-bun":
                    self.actual_bun.add(incarnation)
            else:
                # A non-atomic miss grants no kill permission and never aborts the workload.
                self.observer_faults += 1
            value["snapshot"] = self.snapshot(value["phase"] + ":" + value["stage"])
            self.event(value)
            try:
                connection.sendall(b"OK")
            except OSError:
                pass
        except Exception as fault:
            self.observer_faults += 1
            self.event({"phase": "observer-fault", "stage": self.stage,
                        "detail": "marker processing fault (workload unaffected): " + str(fault)})
        finally:
            try:
                self.selector.unregister(connection)
            except (KeyError, ValueError):
                pass
            connection.close()

    def tick(self):
        for key, _ in self.selector.select(0.05):
            kind, payload = key.data
            if kind == "server":
                try:
                    connection, _ = self.server.accept()
                    connection.setblocking(False)
                    self.selector.register(connection, selectors.EVENT_READ, ("client", bytearray()))
                except OSError:
                    pass
            elif kind == "client":
                self.handle_marker_client(key.fileobj, payload)
            elif kind == "output":
                state, output = payload
                try:
                    chunk = os.read(key.fileobj.fileno(), 65536)
                except OSError:
                    chunk = b""
                if chunk:
                    output.write(chunk)  # Independent of terminal BEP or test.log discovery.
                else:
                    self.selector.unregister(key.fileobj)
                    key.fileobj.close()
                    output.close()
                    state["streams"] -= 1
            elif kind == "pidfd":
                owned = self.owned[payload]
                owned["exit_seen"] = True
                self.selector.unregister(key.fd)
                if owned["fd"] is not None:
                    os.close(owned["fd"])
                    owned["fd"] = None
                if payload[0] not in self.popen_pids:
                    try:
                        os.waitpid(payload[0], os.WNOHANG)
                    except ChildProcessError:
                        pass
                if payload in self.actual_bun:
                    self.event({"phase": "process-exit-observed", "stage": "actual-bun",
                                "pid": payload[0], "start": payload[1],
                                "status": "kernel exit observed; code not inferred from disappearance"})
        now = time.monotonic()
        if now >= self.next_snapshot:
            self.snapshot("periodic")
            self.next_snapshot = now + 5

    def stop_work(self):
        # Freeze only pidfd-held descendants, then recollect while parents cannot fork.
        # No process-group kill, pkill, killall, name matching, or machine-wide scan.
        for _ in range(3):
            self.signal_owned(signal.SIGSTOP)
        self.snapshot("before-owned-shutdown")
        self.signal_owned(signal.SIGTERM)
        self.signal_owned(signal.SIGCONT)
        until = min(time.monotonic() + 3, self.final_stop - 18)
        while time.monotonic() < until:
            self.tick()
        for _ in range(3):
            self.signal_owned(signal.SIGSTOP)
        self.signal_owned(signal.SIGKILL)
        until = min(time.monotonic() + 1, self.final_stop - 16)
        while time.monotonic() < until:
            self.tick()
        self.snapshot("after-owned-shutdown")
        survivors = [key for key, owned in self.owned.items() if not owned["exit_seen"]
                     and (item := proc(key[0])) and item["start"] == key[1] and item["state"] != "Z"]
        if survivors:
            raise Incomplete("owned processes still live after SIGKILL; refusing concurrent source reversal")

    def runtime_facts(self):
        capabilities = preflight_capabilities()
        runtime = {"preflight": capabilities, "source_expected": EXPECTED, "tree_expected": EXPECTED_TREE,
                   "job_start_epoch": int(os.environ["DIAG_JOB_START_EPOCH"]),
                   "outer_seconds": OUTER_SECONDS, "work_stop_seconds": WORK_STOP_SECONDS,
                   "finalize_stop_seconds": FINALIZE_STOP_SECONDS,
                   "facts_scope": "observed runner for this diagnostic, NOT measurements of the original job",
                   "original_job_resource_parity": "not established"}
        for label, argv in (("uname", ["uname", "-m"]), ("nproc", ["nproc"]), ("df", ["df", "-h"])):
            if self.run(argv, label):
                raise Incomplete("setup incomplete: runner fact command failed: " + label)
            runtime[label] = (OUT / (label + ".stdout.partial")).read_text().strip()
        for name, path in {"meminfo": "/proc/meminfo", "cgroup": "/proc/self/cgroup",
                           "cpu_max": "/sys/fs/cgroup/cpu.max", "memory_max": "/sys/fs/cgroup/memory.max",
                           "cpuset": "/sys/fs/cgroup/cpuset.cpus.effective", "os_release": "/etc/os-release"}.items():
            try:
                runtime[name] = Path(path).read_text()
            except OSError as error:
                runtime[name] = {"unavailable": str(error)}
        write_json(OUT / "runtime.json", runtime)
        if runtime["uname"] not in ("aarch64", "arm64"):
            raise Incomplete("setup incomplete: observed runner is not ARM64")

    def execute(self):
        error = None
        restoration = {"restoration": "not-applied"}
        environment = dict(os.environ, LEGION_DIAG_PACKAGE=str(PACKAGE), LEGION_DIAG_OUT=str(OUT),
                           PYTHONDONTWRITEBYTECODE="1")
        # The probe needs no service credential. Do not let Bazel record runner tokens in BEP.
        removed = []
        for key in list(environment):
            if re.search(r"TOKEN|PASSWORD|SECRET|CREDENTIAL|API_KEY|ACCESS_KEY", key.upper()) or key in (
                    "ACTIONS_ID_TOKEN_REQUEST_URL", "ANTHROPIC_AUTH_TOKEN", "AWS_SESSION_TOKEN"):
                removed.append(key)
                del environment[key]
        try:
            self.check_bound()
            if os.environ.get("DIAG_SETUP_OK") != "true":
                raise Incomplete("setup incomplete: a prerequisite step did not succeed; no Bazel attempt")
            self.runtime_facts()
            for name in ("LEGION_TEST_CLAUDE", "LEGION_TEST_CODEX"):
                value = environment.get(name)
                if not value or not Path(value).is_file() or not os.access(value, os.X_OK):
                    raise Incomplete("setup incomplete: pinned host tool is missing: " + name)
            executable = shutil.which("bazel")
            if not executable:
                raise Incomplete("setup incomplete: setup-bazel supplied no bazel on PATH")
            # Bare --version retains the reviewed version-check polish.
            if self.run([executable, "--version"], "bazel-version", env=environment):
                raise Incomplete("setup incomplete: Bazel version command failed")
            if (OUT / "bazel-version.stdout.partial").read_text().strip() != "bazel 8.9.0":
                raise Incomplete("setup incomplete: expected exactly bazel 8.9.0")
            if self.run([sys.executable, str(PACKAGE / "patch_source.py"), "apply", str(SOURCE), str(OUT)],
                        "source-apply", env=environment):
                raise Incomplete("setup incomplete: exact source, tool pins or instrumentation anchors differed")
            argv = bazel_argv(executable)
            write_json(OUT / "invocation.json", {
                "source": EXPECTED, "tree": EXPECTED_TREE, "argv": argv,
                "selection": "whole //packages/claude-envoy:bun_test; no row or file filter",
                "bazel": {"path": executable, "version": "bazel 8.9.0", "provider": "original setup-bazel action"},
                "environment_changes": {"LEGION_DIAG_PACKAGE": str(PACKAGE), "LEGION_DIAG_OUT": str(OUT),
                                        "LEGION_E2E": "1", "PYTHONDONTWRITEBYTECODE": "1"},
                "removed_environment_names": sorted(removed),
                "host_pins": {"claude": "2.1.311", "codex": "0.171.0"},
                "cache_policy": "fresh runner-local Bazel caches only; no remote uploads or Actions cache saves",
            })
            self.event({"phase": "before-attempt", "stage": "bazel", "snapshot": self.snapshot("before-single-bazel-attempt")})
            self.run(argv, "bazel", env=environment)
        except Exception as caught:
            error = str(caught)
        self.event({"phase": "bound-or-return", "stage": self.stage, "reason": error,
                    "workload_termination": self.workload_termination, "raw_bazel_exit": self.raw_bazel_rc,
                    "snapshot": self.snapshot("bound-or-return-before-shutdown")})
        stopped = False
        try:
            self.stop_work()
            stopped = True
        except Exception as caught:
            error = (error + "; " if error else "") + str(caught)
        post_shutdown_bazel_rc = None
        if self.bazel_started and self.workload_termination == "diagnostic-interrupted":
            try:
                post_shutdown_bazel_rc = self.bazel_process.wait(timeout=1)
            except subprocess.TimeoutExpired:
                post_shutdown_bazel_rc = self.bazel_process.poll()
        if stopped and (OUT / "source-guard.json").exists():
            try:
                rc = self.run([sys.executable, str(PACKAGE / "patch_source.py"), "reverse", str(SOURCE), str(OUT)],
                              "source-reverse", env=environment, finalizing=True)
                if rc:
                    raise Incomplete("source guard refused clean reversal; intervening bytes were not overwritten")
                restoration = json.loads((OUT / "source-reverse.stdout.partial").read_text())
            except Exception as caught:
                self.signal_owned(signal.SIGKILL)
                error = (error + "; " if error else "") + str(caught)
                restoration = {"restoration": "failed", "detail": str(caught)}
        faults_file = OUT / "observer-faults.log"
        observer_fault_lines = (len(faults_file.read_text(errors="replace").splitlines()) if faults_file.exists() else 0)
        result = {"outcome": ("whole-target-returned" if self.raw_bazel_rc is not None else
                              "diagnostic-interrupted" if self.bazel_started else "setup-incomplete"),
                  "error": error, "bazel_started": self.bazel_started,
                  "workload_termination": self.workload_termination, "raw_bazel_exit": self.raw_bazel_rc,
                  "post_shutdown_bazel_exit_not_workload_failure": post_shutdown_bazel_rc,
                  "observer_faults_supervisor": self.observer_faults,
                  "observer_faults_workload_file_lines": observer_fault_lines,
                  "restoration": restoration, "source_expected": EXPECTED, "tree_expected": EXPECTED_TREE,
                  "interpretation": "new stage/process evidence, not an original-run cause, timing-parity claim, or merge verdict"}
        write_json(OUT / "result.json", result)
        self.event({"phase": "end", "stage": "probe", "result": result})
        print("DIAG_RESULT " + json.dumps(result, separators=(",", ":")), flush=True)
        # Observer faults alone never turn a raw green workload red, or hide a raw failure.
        if self.raw_bazel_rc not in (None, 0):
            return self.raw_bazel_rc if self.raw_bazel_rc > 0 else 128 - self.raw_bazel_rc
        if error or self.raw_bazel_rc is None:
            return 70
        return 0


if __name__ == "__main__":
    probe = None
    try:
        if len(sys.argv) > 1 and sys.argv[1] == "mark":
            marker_main()
            sys.exit(0)
        if len(sys.argv) != 1:
            raise Incomplete("usage: probe.py [mark PHASE STAGE STATUS PID]")
        probe = Probe()
        sys.exit(probe.execute())
    except Exception as error:
        detail = str(error)
        # Preserve actual start/exit state even if final evidence writing failed.
        # A marker subprocess has no Probe and must never touch the supervisor result.
        if probe is not None:
            try:
                probe.stop_work()
                if (OUT / "source-guard.json").exists():
                    probe.run([sys.executable, str(PACKAGE / "patch_source.py"), "reverse", str(SOURCE), str(OUT)],
                              "source-reverse-emergency", finalizing=True)
            except Exception as cleanup_error:
                detail += "; emergency finalization: " + str(cleanup_error)
        print("diagnostic incomplete: " + detail, file=sys.stderr, flush=True)
        if len(sys.argv) == 1 and "RUNNER_TEMP" in os.environ:
            try:
                OUT.mkdir(exist_ok=True)
                write_json(OUT / "result.json", {
                    "outcome": "diagnostic-error" if probe is not None else "setup-incomplete",
                    "error": detail, "bazel_started": probe.bazel_started if probe is not None else False,
                    "workload_termination": probe.workload_termination if probe is not None else "not-started",
                    "raw_bazel_exit": probe.raw_bazel_rc if probe is not None else None,
                    "source_expected": EXPECTED, "tree_expected": EXPECTED_TREE,
                })
            except OSError:
                pass
        raw = probe.raw_bazel_rc if probe is not None else None
        sys.exit((raw if raw > 0 else 128 - raw) if raw not in (None, 0) else 70)

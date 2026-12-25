#!/usr/bin/env python3
import argparse
import ctypes
import json
import math
import os
from pathlib import Path
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time

from test_launcher import proc

HZ = os.sysconf("SC_CLK_TCK")
PAGE = os.sysconf("SC_PAGE_SIZE")


def identity(process):
    return (process["pid"], process["start_ticks"])


def namespace_info(pid):
    fields = {}
    with open(f"/proc/{pid}/status") as stream:
        for line in stream:
            name, _, value = line.partition(":")
            if name == "NSpid":
                fields["nspid"] = [int(item) for item in value.split()]
    fields["pid_namespace"] = os.readlink(f"/proc/{pid}/ns/pid")
    return fields


def text(path):
    try:
        return Path(path).read_text().strip()
    except OSError as error:
        return str(error)


def machine():
    count = subprocess.run(["nproc"], text=True, capture_output=True, check=False)
    return dict(hz=HZ, page_size=PAGE, supervisor_pid=os.getpid(),
                affinity=sorted(os.sched_getaffinity(0)), host_cpus=os.cpu_count(),
                nproc=count.stdout.strip(), nproc_exit=count.returncode,
                gomaxprocs=os.environ.get("GOMAXPROCS"), kernel=os.uname().release,
                cpu_max=text("/sys/fs/cgroup/cpu.max"),
                memory_max=text("/sys/fs/cgroup/memory.max"),
                cgroup=text("/proc/self/cgroup"))


def all_proc():
    records = {}
    unreadable = []
    for name in os.listdir("/proc"):
        if name.isdigit():
            process = proc(int(name))
            if process is None:
                unreadable.append(int(name))
            else:
                records[process["pid"]] = process
    return records, unreadable


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--out", required=True, type=Path)
    parser.add_argument("--interval", type=float, default=0.25)
    parser.add_argument("--drain-seconds", type=float, default=3)
    parser.add_argument("command", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    command = args.command[1:] if args.command[:1] == ["--"] else args.command
    if not command:
        parser.error("an outer command is required")
    if not math.isfinite(args.interval) or args.interval <= 0:
        parser.error("interval must be finite and greater than zero")
    if not math.isfinite(args.drain_seconds) or args.drain_seconds <= 0:
        parser.error("drain-seconds must be finite and greater than zero")
    if not sys.platform.startswith("linux"):
        parser.error("Linux /proc, wait4, waitid and prctl are required")
    args.out.parent.mkdir(parents=True, exist_ok=True)
    raw = open(str(args.out) + ".jsonl", "x", buffering=1)
    start = time.monotonic_ns()

    def emit(kind, **fields):
        event = dict(kind=kind, monotonic_ns=time.monotonic_ns(), realtime_ns=time.time_ns(), **fields)
        raw.write(json.dumps(event, separators=(",", ":")) + "\n")
        return event

    libc = ctypes.CDLL(None, use_errno=True)
    if libc.prctl(36, 1, 0, 0, 0) != 0:
        raise OSError(ctypes.get_errno(), "PR_SET_CHILD_SUBREAPER")
    socket_directory = Path(tempfile.mkdtemp(prefix="sock-", dir=args.out.parent))
    socket_path = socket_directory / "s"
    if len(os.fsencode(socket_path)) >= 108:
        raise ValueError("output parent is too long for a Linux Unix socket path")
    server = socket.socket(socket.AF_UNIX, socket.SOCK_SEQPACKET)
    server.setsockopt(socket.SOL_SOCKET, socket.SO_PASSCRED, 1)
    server.bind(str(socket_path))
    server.listen(4)
    server.setblocking(False)
    info = machine()
    emit("metadata", schema=1, start_monotonic_ns=start, command=command, machine=info, interval_s=args.interval,
         drain_seconds=args.drain_seconds,
         launcher_authentication="kernel SCM_CREDENTIALS sender PID, PID-namespace inode and NSpid/start_ticks mapping; gated root must be its unique child",
         scope="registered root and descendants; launcher, external supervisor and outer Bazel excluded",
         memory_method="sum live member RSS pages * page_size; shared pages counted per process; not PSS",
         limitations=["proc reads are not atomic; scans can miss short-lived descendants",
                      "wait4 includes a branch's already-waited descendants; branch totals are not added to own highwaters",
                      "wait4 cannot recover CPU the target discarded via explicit SIGCHLD ignore or SA_NOCLDWAIT; final coverage assumes ordinary wait semantics",
                      "waited-child CPU is located at wait observation, not its exact execution time",
                      "loss of launcher terminal records cannot be repaired from an unreadable /proc entry",
                      "known descendants survive reparenting; unknown adopted children are never assumed to be test members",
                      "sampler observes and reaps only; it never signals the test or changes its deadline"])
    environment = os.environ.copy()
    environment["RESOURCE_SUPERVISOR_SOCKET"] = str(socket_path)
    outer = subprocess.Popen(command, env=environment, start_new_session=True)
    emit("outer", process=proc(outer.pid))
    connection = None
    peer_pid = None
    launcher = None
    launcher_namespace = None
    launcher_local = None
    namespace_index = None
    namespace_members = {}
    root = None
    root_exit = None
    launcher_done = None
    channel_closed = False
    known = set()
    excluded = {(os.getpid(), proc(os.getpid())["start_ticks"])}
    last_parent = {}
    own_highwater = {}
    branch_waits = []
    branch_ids = set()
    failures = []
    previous_live = set()
    samples = 0
    peak_rss = 0
    outer_exit = None
    outer_exit_at = None
    requested_signal = None
    max_scan_s = 0.0

    def interrupted(signum, frame):
        nonlocal requested_signal
        requested_signal = signum

    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)

    def fail(reason):
        if reason not in failures:
            failures.append(reason)
            emit("accounting_gap", reason=reason)

    def reject_launcher(reason, event):
        emit("launcher_rejected", reason=reason, message=event)
        raise RuntimeError(reason)


    def add_wait(event):
        nonlocal root_exit
        process = event.get("process")
        if process is None:
            fail("terminal /proc identity missing for wait4 PID " + str(event.get("pid")))
        else:
            local = event.get("source") != "external_wait4"
            host_identity = event.get("host_identity")
            if host_identity is not None:
                ident = ("host", *host_identity)
            elif local:
                ident = ("namespace", launcher_namespace, *identity(process))
            else:
                ident = ("host", *identity(process))
            if ident in branch_ids:
                fail("duplicate terminal branch identity " + str(ident))
                return
            branch_ids.add(ident)
            if root is not None and (host_identity == list(identity(root))
                                     or (not local and identity(process) == identity(root))):
                root_exit = event["exitcode"]
        branch_waits.append(event)

    def receive():
        nonlocal connection, peer_pid, launcher, root, launcher_done, channel_closed
        nonlocal launcher_namespace, launcher_local, namespace_index
        if connection is None and not channel_closed:
            try:
                candidate, _ = server.accept()
            except BlockingIOError:
                return
            candidate.setsockopt(socket.SOL_SOCKET, socket.SO_PASSCRED, 1)
            connection = candidate
            connection.setblocking(False)
        if connection is None or channel_closed:
            return
        while True:
            try:
                packet, ancillary, flags, _ = connection.recvmsg(65536, socket.CMSG_SPACE(struct.calcsize("iII")))
            except BlockingIOError:
                return
            if not packet:
                channel_closed = True
                emit("launcher_channel_closed")
                return
            if flags & (socket.MSG_TRUNC | socket.MSG_CTRUNC):
                raise RuntimeError("launcher message or sender credentials were truncated")
            event = json.loads(packet)
            event["received_monotonic_ns"] = time.monotonic_ns()
            kind = event["kind"]
            credentials = [value for level, option, value in ancillary
                           if level == socket.SOL_SOCKET and option == socket.SCM_CREDENTIALS]
            if len(credentials) != 1 or len(credentials[0]) != struct.calcsize("iII"):
                reject_launcher("one complete kernel SCM_CREDENTIALS record is required", event)
            pid, uid, gid = struct.unpack("iII", credentials[0])
            event["sender_credentials"] = dict(pid=pid, uid=uid, gid=gid)
            if pid <= 0 or uid != os.getuid():
                reject_launcher("launcher message sender PID or UID is invalid", event)
            if peer_pid is None:
                peer_pid = pid
            if pid != peer_pid:
                reject_launcher("launcher message sender PID changed", event)
            if launcher is None and kind != "launcher":
                reject_launcher("launcher identity must precede other messages", event)
            if kind == "launcher":
                announced = event["process"]
                if launcher is not None or announced is None:
                    reject_launcher("one readable launcher identity is required", event)
                actual = proc(peer_pid)
                if actual is None or actual["start_ticks"] != announced["start_ticks"]:
                    reject_launcher("launcher start_ticks differs from kernel sender's live /proc identity", event)
                namespace = namespace_info(peer_pid)
                event["sender_process"] = actual
                event["namespace_mapping"] = namespace
                event["receiver_pid_namespace"] = os.readlink("/proc/self/ns/pid")
                if namespace["pid_namespace"] != event["pid_namespace"]:
                    reject_launcher("announced launcher PID namespace differs from kernel sender namespace", event)
                same_namespace = namespace["pid_namespace"] == os.readlink("/proc/self/ns/pid")
                if same_namespace:
                    if announced["pid"] != peer_pid:
                        reject_launcher("same-namespace launcher PID differs from kernel sender PID", event)
                elif not namespace.get("nspid"):
                    reject_launcher("cross-namespace authentication unsupported: kernel proc status has no NSpid mapping", event)
                elif namespace["nspid"][-1] != announced["pid"]:
                    reject_launcher("announced launcher inner PID differs from kernel sender NSpid mapping", event)
                launcher_namespace = namespace["pid_namespace"]
                launcher_local = announced
                namespace_index = None if same_namespace else len(namespace["nspid"]) - 1
                launcher = actual
                event["namespace_process"] = announced
                event["namespace_mapping"] = namespace
                event["process"] = actual
                excluded.add(identity(launcher))
            elif kind == "root":
                if root is not None or launcher is None:
                    raise RuntimeError("expected one registered test root")
                announced = event["process"]
                if announced is None or announced["ppid"] != launcher_local["pid"]:
                    reject_launcher("announced root is not the launcher's gated child", event)
                candidates = []
                if namespace_index is None:
                    actual = proc(announced["pid"])
                    if actual is not None:
                        candidates.append((actual, namespace_info(actual["pid"])))
                else:
                    records, _ = all_proc()
                    for actual in records.values():
                        if actual["ppid"] == peer_pid and actual["start_ticks"] == announced["start_ticks"]:
                            namespace = namespace_info(actual["pid"])
                            if namespace.get("nspid", [])[-1:] == [announced["pid"]]:
                                candidates.append((actual, namespace))
                candidates = [(actual, namespace) for actual, namespace in candidates
                              if actual["ppid"] == peer_pid and actual["start_ticks"] == announced["start_ticks"]
                              and namespace["pid_namespace"] == launcher_namespace]
                if len(candidates) != 1:
                    reject_launcher("root lacks a unique host PID/start_ticks, NSpid and authenticated-parent match", event)
                root, namespace = candidates[0]
                event["namespace_process"] = announced
                event["namespace_mapping"] = namespace
                event["process"] = root
                namespace_members[identity(announced)] = list(identity(root))
                known.add(identity(root))
                connection.setblocking(True)
                connection.sendall(b"go")
                connection.setblocking(False)
            elif kind == "branch_wait":
                event["pid_namespace"] = launcher_namespace
                process = event.get("process")
                if process is not None:
                    if namespace_index is None:
                        event["host_identity"] = list(identity(process))
                    else:
                        event["host_identity"] = namespace_members.get(identity(process))
                add_wait(event)
            elif kind == "launcher_done":
                launcher_done = event
            elif kind != "released":
                raise RuntimeError("unknown launcher message " + kind)
            raw.write(json.dumps(event, separators=(",", ":")) + "\n")

    def reap_external():
        nonlocal outer_exit, outer_exit_at
        while True:
            try:
                pending = os.waitid(os.P_ALL, 0, os.WEXITED | os.WNOHANG | os.WNOWAIT)
            except ChildProcessError:
                return
            if pending is None:
                return
            terminal = proc(pending.si_pid)
            pid, status, usage = os.wait4(pending.si_pid, 0)
            code = os.waitstatus_to_exitcode(status)
            member = terminal is not None and identity(terminal) in known
            event = dict(pid=pid, process=terminal, status=status, exitcode=code,
                         user_s=usage.ru_utime, system_s=usage.ru_stime,
                         maxrss_kib=usage.ru_maxrss, source="external_wait4", test_member=member)
            if pid == outer.pid:
                outer_exit = code
                outer.returncode = code
                outer_exit_at = time.monotonic()
            if member:
                add_wait(event)
                emit("branch_wait", **event)
            else:
                emit("external_wait", **event)

    active = []
    try:
        while True:
            if requested_signal is not None:
                fail("external supervisor received signal " + str(requested_signal))
                break
            receive()
            reap_external()
            scan_start = time.monotonic_ns()
            records, unreadable = all_proc()
            changed = True
            while changed:
                changed = False
                for process in records.values():
                    ident = identity(process)
                    if ident in known or ident in excluded:
                        continue
                    parent = records.get(process["ppid"])
                    parent_is_launcher = (parent is not None and launcher is not None
                                          and identity(parent) == identity(launcher))
                    adopted = parent_is_launcher and parent["start_ticks"] <= process["start_ticks"]
                    inherited = (parent is not None and identity(parent) in known
                                 and parent["start_ticks"] <= process["start_ticks"])
                    if adopted or inherited:
                        known.add(ident)
                        emit("discovered", process=process, adopted_by_launcher=adopted)
                        if namespace_index is not None:
                            try:
                                namespace = namespace_info(process["pid"])
                            except OSError as error:
                                emit("namespace_mapping_unreadable", identity=ident, error=str(error))
                            else:
                                ids = namespace.get("nspid", [])
                                if len(ids) > namespace_index:
                                    namespace_members[(ids[namespace_index], process["start_ticks"])] = list(ident)
                                    emit("namespace_member", identity=ident, namespace_pid=ids[namespace_index],
                                         launcher_pid_namespace=launcher_namespace, namespace_mapping=namespace)
                        changed = True
            members = [p for p in records.values() if identity(p) in known]
            for process in members:
                ident = identity(process)
                previous = last_parent.get(ident)
                if previous is not None and previous != process["ppid"]:
                    emit("reparented", identity=ident, old_ppid=previous, new_ppid=process["ppid"],
                         cmdline=process["cmdline"])
                last_parent[ident] = process["ppid"]
                own_highwater[ident] = max(own_highwater.get(ident, 0),
                                          process["utime_ticks"] + process["stime_ticks"])
            live_ids = {identity(p) for p in members}
            disappeared = previous_live - live_ids
            if disappeared:
                emit("disappeared", identities=sorted(disappeared))
            previous_live = live_ids
            active = [p for p in members if p["state"] != "Z"]
            rss = sum(max(0, p["rss_pages"]) for p in active) * PAGE
            peak_rss = max(peak_rss, rss)
            scan_end = time.monotonic_ns()
            max_scan_s = max(max_scan_s, (scan_end - scan_start) / 1e9)
            emit("sample", index=samples, scan_start_ns=scan_start, scan_end_ns=scan_end,
                 elapsed_ns=scan_end-start, members=members,
                 competitors=[p for p in records.values()
                              if identity(p) not in known and identity(p) not in excluded],
                 launcher=records.get(launcher["pid"]) if launcher else None,
                 supervisor=records.get(os.getpid()), unreadable_pids=unreadable,
                 observed_own_ticks=sum(own_highwater.values()),
                 live_own_and_waited_ticks=sum(p["utime_ticks"] + p["stime_ticks"] +
                                               p["cutime_ticks"] + p["cstime_ticks"] for p in members),
                 branch_cpu_s=sum(e["user_s"] + e["system_s"] for e in branch_waits),
                 rss_bytes=rss)
            samples += 1
            receive()
            reap_external()
            if outer_exit is not None:
                if launcher_done is not None and launcher_done["children_none"] and not active:
                    break
                if time.monotonic() - outer_exit_at >= args.drain_seconds:
                    break
            delay = args.interval - (time.monotonic_ns() - scan_start) / 1e9
            if delay > 0:
                time.sleep(delay)
    except Exception as error:
        fail(type(error).__name__ + ": " + str(error))
    finally:
        if root is None:
            fail("no authenticated gated test root was registered")
        if launcher_done is None:
            fail("launcher terminal reconciliation is missing; unreadable /proc cannot prove final CPU")
        else:
            sent = [e for e in branch_waits if e.get("source") != "external_wait4"]
            sent_cpu = sum(e["user_s"] + e["system_s"] for e in sent)
            if launcher_done["branch_count"] != len(sent) or abs(launcher_done["branch_cpu_s"] - sent_cpu) > 1e-8:
                fail("launcher branch ledger does not reconcile")
            if not launcher_done["children_none"]:
                fail("launcher exited with outstanding descendants; final branch coverage is unproven")
        if root_exit is None:
            fail("root terminal wait4 record is missing")
        if launcher_done is not None and root_exit is not None and launcher_done["root_exit"] != root_exit:
            fail("launcher root exit disagrees with terminal wait4")
        if active:
            fail("known test descendants remain live at the end of sampling")
        if outer_exit is None:
            fail("outer command has no terminal wait4 record")
        summary = dict(root_exit=root_exit, outer_exit=outer_exit, samples=samples,
                       accounting_complete=not failures, incomplete_reasons=failures,
                       terminal_branch_cpu_s=sum(e["user_s"] + e["system_s"] for e in branch_waits),
                       observed_own_cpu_s=sum(own_highwater.values()) / HZ,
                       peak_summed_rss_bytes=peak_rss, max_scan_duration_s=max_scan_s,
                       identities=len(known), remaining_live=active, machine=info,
                       resource_verdict="UNVERIFIED; accounting completeness is not a resource pass")
        emit("summary", **summary)
        raw.close()
        Path(str(args.out) + "-summary.json").write_text(json.dumps(summary, indent=2) + "\n")
        if connection is not None:
            connection.close()
        server.close()
        socket_path.unlink()
        socket_directory.rmdir()
    print("EXTERNAL_RESOURCE " + json.dumps(summary), flush=True)
    if outer_exit not in (None, 0):
        return outer_exit if outer_exit >= 0 else 128 - outer_exit
    return 0 if summary["accounting_complete"] else 2


if __name__ == "__main__":
    sys.exit(main())

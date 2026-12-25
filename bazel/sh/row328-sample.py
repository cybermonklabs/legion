#!/usr/bin/env python3
"""Runs a test command, samples its process tree every 20 ms, and prints where it waited.

usage: row328-sample.py <command> [argument...]
For each task of each process under the command it reads /proc state, wchan, the syscall in
progress, schedstat and the files open, so a sampled share stands in for strace -c, which the pod
lacks. It is the command's parent, as /proc/<pid>/syscall needs under Yama's ptrace_scope 1.
"""
import collections
import os
import signal
import subprocess
import sys
import time

SYSCALLS = {
    0: "read", 1: "write", 3: "close", 4: "stat", 5: "fstat", 6: "lstat", 7: "poll", 8: "lseek",
    9: "mmap", 11: "munmap", 13: "rt_sigaction", 14: "rt_sigprocmask", 16: "ioctl", 17: "pread64",
    23: "select", 24: "sched_yield", 35: "nanosleep", 39: "getpid", 56: "clone", 59: "execve",
    61: "wait4", 72: "fcntl", 78: "getdents", 79: "getcwd", 89: "readlink", 202: "futex",
    217: "getdents64", 228: "clock_gettime", 230: "clock_nanosleep", 232: "epoll_wait",
    247: "waitid", 257: "openat", 262: "newfstatat", 267: "readlinkat", 270: "pselect6",
    271: "ppoll", 281: "epoll_pwait", 332: "statx", 435: "clone3", 437: "openat2",
}
INTERVAL = 0.02


def read(path):
    try:
        with open(path) as handle:
            return handle.read()
    except OSError:
        return None


def pressure(path):
    text = read(path)
    if not text:
        return None
    totals = {}
    for line in text.splitlines():
        kind, *fields = line.split()
        totals[kind] = int(dict(field.split("=") for field in fields)["total"])
    return totals


def pressures():
    out = {}
    for name in ("cpu", "io", "memory"):
        out["cgroup " + name] = pressure(f"/sys/fs/cgroup/{name}.pressure")
        out["node " + name] = pressure(f"/proc/pressure/{name}")
    return out


def tree(root):
    found, stack = [], [root]
    while stack:
        pid = stack.pop()
        found.append(pid)
        try:
            tasks = os.listdir(f"/proc/{pid}/task")
        except OSError:
            continue
        for task in tasks:
            stack.extend(int(child) for child in (read(f"/proc/{pid}/task/{task}/children") or "").split())
    return found


def classify(state, wchan, syscall):
    if state == "R":
        return "R running or runnable"
    words = (syscall or "").split()
    if not words:
        name = "?"
    elif words[0] == "running":
        name = "running"
    elif words[0] == "-1":
        name = "no syscall"
    else:
        name = SYSCALLS.get(int(words[0]), "syscall " + words[0])
    wchan = (wchan or "?").strip() or "?"
    return f"{state} {name} [{wchan}]"


def main():
    command = sys.argv[1:]
    before = pressures()
    load_before = read("/proc/loadavg").split()[:3]
    start = time.monotonic()
    child = subprocess.Popen(command)
    classes = collections.defaultdict(collections.Counter)
    buckets = collections.defaultdict(collections.Counter)
    files = collections.defaultdict(collections.Counter)
    last = {}
    io = {}
    samples = 0
    while child.poll() is None:
        now = time.monotonic() - start
        samples += 1
        for pid in tree(child.pid):
            comm = (read(f"/proc/{pid}/comm") or "?").strip()
            text = read(f"/proc/{pid}/io")
            if text:
                io[(pid, comm)] = text
            try:
                fds = os.listdir(f"/proc/{pid}/fd")
                tasks = os.listdir(f"/proc/{pid}/task")
            except OSError:
                continue
            for fd in fds:
                try:
                    target = os.readlink(f"/proc/{pid}/fd/{fd}")
                except OSError:
                    continue
                if target.startswith("/"):
                    files[comm]["/".join(target.split("/")[:5])] += 1
            for task in tasks:
                base = f"/proc/{pid}/task/{task}"
                stat = read(base + "/stat")
                if not stat:
                    continue
                fields = stat[stat.rindex(")") + 2:].split()
                kind = classify(fields[0], read(base + "/wchan"), read(base + "/syscall"))
                classes[comm][kind] += 1
                buckets[comm][(int(now // 5), kind.split()[0] if kind[0] != "S" else kind.split(" [")[0])] += 1
                last[(pid, comm, task)] = (int(fields[11]) + int(fields[12]), read(base + "/schedstat"))
        time.sleep(INTERVAL)
    wall = time.monotonic() - start
    after = pressures()
    load_after = read("/proc/loadavg").split()[:3]
    for pgid in os.environ.get("ROW328_LOAD_PGIDS", "").split():
        try:
            os.killpg(int(pgid), signal.SIGTERM)
        except OSError:
            pass
    tick = os.sysconf("SC_CLK_TCK")
    print(f"row328: command exited {child.returncode} after {wall * 1000:.0f} ms; {samples} samples of {INTERVAL * 1000:.0f} ms;"
          f" load average {' '.join(load_before)} -> {' '.join(load_after)}")
    for key in sorted(before):
        if before[key] and after[key]:
            deltas = ", ".join(f"{kind} {(after[key][kind] - before[key][kind]) / 1e6:.2f} s" for kind in after[key])
            print(f"row328: {key} pressure stall during the run: {deltas}")
    per_comm = collections.defaultdict(lambda: [0, 0, 0, 0])
    for (pid, comm, task), (ticks, schedstat) in last.items():
        row = per_comm[comm]
        row[0] += ticks
        if schedstat:
            run_ns, wait_ns, slices = (int(value) for value in schedstat.split())
            row[1] += run_ns
            row[2] += wait_ns
        row[3] += 1
    for comm, (ticks, run_ns, wait_ns, tasks) in per_comm.items():
        print(f"row328: process {comm}: {tasks} tasks, CPU {ticks / tick:.2f} s (utime+stime),"
              f" on CPU {run_ns / 1e9:.2f} s, waiting on a run queue {wait_ns / 1e9:.2f} s (schedstat)")
    for (pid, comm), text in io.items():
        values = dict(line.split(": ") for line in text.strip().splitlines())
        print(f"row328: process {comm} ({pid}) io: " + ", ".join(f"{k} {v}" for k, v in values.items()))
    for comm, counter in classes.items():
        total = sum(counter.values())
        print(f"row328: process {comm}: {total} task samples by state, syscall and wchan:")
        for kind, count in counter.most_common(12):
            print(f"row328:   {count * 100 / total:5.1f}%  {count:6d}  {kind}")
    for comm, counter in buckets.items():
        print(f"row328: process {comm}: task samples per 5 s window:")
        for window in sorted({window for window, _ in counter}):
            row = {kind: count for (w, kind), count in counter.items() if w == window}
            print(f"row328:   {window * 5:3d}-{window * 5 + 5:3d} s  " +
                  ", ".join(f"{kind} {count}" for kind, count in sorted(row.items(), key=lambda item: -item[1])[:6]))
    for comm, counter in files.items():
        print(f"row328: process {comm}: open files seen in samples, by the first four parts of the path:")
        for prefix, count in counter.most_common(10):
            print(f"row328:   {count:6d}  {prefix}")
    sys.exit(child.returncode)


main()

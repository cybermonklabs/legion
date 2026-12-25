#!/usr/bin/env python3
"""Runs a test command, samples its process tree every 20 ms, and prints where it waited.

usage: row315-sample.py <command> [argument...]
For each task of each process under the command it reads /proc state, wchan, the syscall in
progress and schedstat, so a sampled share stands in for strace -c, which the pod lacks. It is
the command's parent, as /proc/<pid>/syscall needs under Yama's ptrace_scope 1, and the whole
tree's CPU and block input come from getrusage of the children it reaped.
"""
import collections
import resource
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
    last = {}
    io = {}
    samples = 0
    shm_peak = shm_size = 0
    while child.poll() is None:
        now = time.monotonic() - start
        samples += 1
        for pid in tree(child.pid):
            comm = (read(f"/proc/{pid}/comm") or "?").strip()
            text = read(f"/proc/{pid}/io")
            if text:
                io[(pid, comm)] = text
            try:
                tasks = os.listdir(f"/proc/{pid}/task")
            except OSError:
                continue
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
        try:
            shm = os.statvfs("/dev/shm")
            shm_size = shm.f_blocks * shm.f_frsize
            shm_peak = max(shm_peak, (shm.f_blocks - shm.f_bfree) * shm.f_frsize)
        except OSError:
            pass
        time.sleep(INTERVAL)
    wall = time.monotonic() - start
    after = pressures()
    load_after = read("/proc/loadavg").split()[:3]
    usage = resource.getrusage(resource.RUSAGE_CHILDREN)
    for pgid in os.environ.get("ROW328_LOAD_PGIDS", "").split():
        try:
            os.killpg(int(pgid), signal.SIGTERM)
        except OSError:
            pass
    tick = os.sysconf("SC_CLK_TCK")
    print(f"sample: command exited {child.returncode} after {wall * 1000:.0f} ms; {samples} samples of {INTERVAL * 1000:.0f} ms;"
          f" load average {' '.join(load_before)} -> {' '.join(load_after)}")
    print(f"sample: whole tree (getrusage of reaped children): CPU {usage.ru_utime + usage.ru_stime:.2f} s"
          f" (user {usage.ru_utime:.2f}, system {usage.ru_stime:.2f}), block input {usage.ru_inblock} x 512 B,"
          f" voluntary switches {usage.ru_nvcsw}, involuntary {usage.ru_nivcsw}")
    print(f"sample: /dev/shm peak use {shm_peak / 2**20:.0f} MiB of {shm_size / 2**20:.0f} MiB")
    for key in sorted(before):
        if before[key] and after[key]:
            deltas = ", ".join(f"{kind} {(after[key][kind] - before[key][kind]) / 1e6:.2f} s" for kind in after[key])
            print(f"sample: {key} pressure stall during the run: {deltas}")
    per_comm = collections.defaultdict(lambda: [0, 0, 0, set()])
    for (pid, comm, task), (ticks, schedstat) in last.items():
        row = per_comm[comm]
        row[0] += ticks
        if schedstat:
            run_ns, wait_ns, _ = (int(value) for value in schedstat.split())
            row[1] += run_ns
            row[2] += wait_ns
        row[3].add(pid)
    io_by_comm = collections.defaultdict(collections.Counter)
    for (pid, comm), text in io.items():
        for line in text.strip().splitlines():
            key, value = line.split(": ")
            io_by_comm[comm][key] += int(value)
    totals = collections.Counter()
    for comm in sorted(per_comm, key=lambda name: -sum(classes[name].values())):
        ticks, run_ns, wait_ns, pids = per_comm[comm]
        counter = classes[comm]
        running = sum(count for kind, count in counter.items() if kind.startswith("R"))
        blocked = sum(count for kind, count in counter.items() if kind.startswith("D"))
        totals["R"] += running
        totals["D"] += blocked
        totals["wait_ns"] += wait_ns
        totals["run_ns"] += run_ns
        sampled_io = io_by_comm[comm]
        print(f"sample: {comm}: {len(pids)} processes seen, sampled CPU {ticks / tick:.2f} s, on CPU {run_ns / 1e9:.2f} s,"
              f" run-queue wait {wait_ns / 1e9:.2f} s; thread samples {sum(counter.values())}: R {running}, D {blocked};"
              f" rchar {sampled_io['rchar']}, read_bytes {sampled_io['read_bytes']}, syscr {sampled_io['syscr']},"
              f" write_bytes {sampled_io['write_bytes']}")
        for kind, count in counter.most_common():
            if kind.startswith("D"):
                print(f"sample:   D {count:6d}  {kind[2:]}")
    print(f"sample: all processes: thread samples R {totals['R']}, D {totals['D']} (D x {INTERVAL * 1000:.0f} ms ="
          f" {totals['D'] * INTERVAL:.2f} thread-seconds); on CPU {totals['run_ns'] / 1e9:.2f} s,"
          f" run-queue wait {totals['wait_ns'] / 1e9:.2f} s (processes seen alive)")
    window_totals = collections.defaultdict(collections.Counter)
    for comm, counter in buckets.items():
        for (window, kind), count in counter.items():
            window_totals[window][kind.split()[0]] += count
    for window in sorted(window_totals):
        row = window_totals[window]
        print(f"sample:   {window * 5:3d}-{window * 5 + 5:3d} s  R {row['R']}, D {row['D']}, S {row['S']}")
    sys.exit(child.returncode)


main()

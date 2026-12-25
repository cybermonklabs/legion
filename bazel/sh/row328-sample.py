#!/usr/bin/env python3
"""Runs a test command, samples its process tree every 20 ms, and prints where it waited.

For each task under the command it reads /proc state, wchan and the syscall in progress, so a
sampled share stands in for strace -c. On SIGTERM, as at Bazel's timeout, it prints its report
before it exits, so a run that times out keeps its waits in test.log.
"""
import collections
import os
import signal
import subprocess
import sys
import time

SYSCALLS = {0: "read", 1: "write", 4: "stat", 6: "lstat", 59: "execve", 61: "wait4", 78: "getdents",
            89: "readlink", 202: "futex", 217: "getdents64", 257: "openat", 262: "newfstatat",
            267: "readlinkat", 332: "statx", 437: "openat2"}
INTERVAL = 0.02


def read(path):
    try:
        with open(path) as handle:
            return handle.read()
    except OSError:
        return None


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
        return "R"
    words = (syscall or "").split()
    name = "?" if not words else words[0] if words[0] in ("running", "-1") else SYSCALLS.get(int(words[0]), "syscall " + words[0])
    return f"{state} {name} [{(wchan or '?').strip() or '?'}]"


def main():
    stopped = []
    signal.signal(signal.SIGTERM, lambda *_: stopped.append(time.monotonic()))
    start = time.monotonic()
    child = subprocess.Popen(sys.argv[1:])
    classes = collections.defaultdict(collections.Counter)
    window = collections.Counter()
    samples = shm_peak = 0
    while child.poll() is None and not stopped:
        samples += 1
        for pid in tree(child.pid):
            comm = (read(f"/proc/{pid}/comm") or "?").strip()
            try:
                tasks = os.listdir(f"/proc/{pid}/task")
            except OSError:
                continue
            for task in tasks:
                base = f"/proc/{pid}/task/{task}"
                stat = read(base + "/stat")
                if stat:
                    kind = classify(stat[stat.rindex(")") + 2], read(base + "/wchan"), read(base + "/syscall"))
                    classes[comm][kind] += 1
                    window[kind[0]] += 1
        try:
            shm = os.statvfs("/dev/shm")
            shm_peak = max(shm_peak, (shm.f_blocks - shm.f_bfree) * shm.f_frsize)
        except OSError:
            pass
        if samples % 250 == 0:
            print(f"sample: at {time.monotonic() - start:.0f} s: last 5 s R {window['R']}, D {window['D']}, S {window['S']}", flush=True)
            window.clear()
        time.sleep(INTERVAL)
    wall = time.monotonic() - start
    ending = "SIGTERM before the command ended" if stopped else f"command exited {child.returncode}"
    print(f"sample: {ending} after {wall * 1000:.0f} ms; {samples} samples of {INTERVAL * 1000:.0f} ms")
    print(f"sample: /dev/shm peak use {shm_peak / 2**20:.0f} MiB")
    totals = collections.Counter()
    for comm in sorted(classes, key=lambda name: -sum(classes[name].values())):
        counter = classes[comm]
        blocked = sum(count for kind, count in counter.items() if kind.startswith("D"))
        totals["R"] += counter["R"]
        totals["D"] += blocked
        print(f"sample: {comm}: thread samples {sum(counter.values())}: R {counter['R']}, D {blocked}")
        for kind, count in counter.most_common():
            if kind.startswith("D"):
                print(f"sample:   D {count:6d}  {kind[2:]}")
    print(f"sample: all processes: thread samples R {totals['R']}, D {totals['D']}"
          f" (D x {INTERVAL * 1000:.0f} ms = {totals['D'] * INTERVAL:.2f} thread-seconds)", flush=True)
    if stopped:
        child.send_signal(signal.SIGTERM)
        sys.exit(143)
    sys.exit(child.returncode)


main()

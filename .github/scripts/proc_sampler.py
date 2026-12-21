#!/usr/bin/env python3
"""proc_sampler.py <out.jsonl> [interval seconds]: one line of the machine every interval (2 s by
default) until SIGTERM or SIGINT, for a test leg's ordinary run (ci-leg.sh ordinary).

Each line holds t (epoch seconds); cpu, the machine's cores over the interval from /proc/stat
(busy, user, system, iowait, idle, steal); psi, CPU pressure (some avg10 of /proc/pressure/cpu),
where the kernel has it; avail_mb and swap_free_mb from /proc/meminfo; and groups, for each Bazel
test running and each other process name, [cores over the interval, resident MB], with a test's
proportional set size in MB third. A process belongs to the test named by TEST_TARGET in its
environment, or by its nearest ancestor's (a test's own children, its services among them, which
need not keep the variable); any other process belongs to its name. A process's cores are its
utime and stime ticks since the last line, or since it started for one born in the interval; one
that exits within an interval loses that interval's ticks, so a test's cores read low, never high.
The test-times table keeps each test's 90th percentile of these cores (tools/bazelci/cmd/test-times),
and the targets job reserves at least that many for it when it packs legs.
"""
import json
import os
import signal
import sys
import time

TICK = os.sysconf("SC_CLK_TCK")
PAGE_MB = os.sysconf("SC_PAGE_SIZE") / 1048576


def cpu_ticks():
    with open("/proc/stat") as handle:
        values = [int(value) for value in handle.readline().split()[1:]]
    user, nice, system, idle, iowait, irq, softirq, steal = (values + [0] * 8)[:8]
    return {"user": user + nice, "system": system + irq + softirq, "idle": idle, "iowait": iowait, "steal": steal}


def pressure():
    try:
        with open("/proc/pressure/cpu") as handle:
            for line in handle:
                if line.startswith("some"):
                    return float(line.split()[1].split("=")[1])
    except OSError:
        return None
    return None


def memory_mb():
    values = {}
    with open("/proc/meminfo") as handle:
        for line in handle:
            name, _, rest = line.partition(":")
            if name in ("MemAvailable", "SwapFree"):
                values[name] = int(rest.split()[0]) // 1024
    return values.get("MemAvailable"), values.get("SwapFree")


def read_stat(pid):
    """A process's name, parent, CPU ticks, start time and resident pages, or None once it is gone.
    The name, in parentheses, may hold spaces and parentheses itself, so the fields after it are
    read from the last closing one (proc(5): fields 4, 14 and 15, 22 and 24)."""
    try:
        with open(f"/proc/{pid}/stat", errors="replace") as handle:
            text = handle.read()
    except OSError:
        return None
    close = text.rfind(")")
    rest = text[close + 2:].split()
    return {
        "comm": text[text.find("(") + 1:close],
        "ppid": int(rest[1]),
        "ticks": int(rest[11]) + int(rest[12]),
        "start": int(rest[19]),
        "rss": int(rest[21]),
    }


def pss_mb(pid):
    try:
        with open(f"/proc/{pid}/smaps_rollup") as handle:
            for line in handle:
                if line.startswith("Pss:"):
                    return int(line.split()[1]) / 1024
    except OSError:
        return 0.0
    return 0.0


def test_target(pid):
    """The process's TEST_TARGET, "" where it has none, or None where its environment is unreadable."""
    try:
        with open(f"/proc/{pid}/environ", "rb") as handle:
            for item in handle.read().split(b"\0"):
                if item.startswith(b"TEST_TARGET="):
                    return item[len(b"TEST_TARGET="):].decode(errors="replace")
    except OSError:
        return None
    return ""


def processes():
    stats = {}
    for entry in os.listdir("/proc"):
        if entry.isdigit():
            stat = read_stat(int(entry))
            if stat:
                stats[int(entry)] = stat
    return stats


def owners_of(stats, targets, known):
    """Each process of the table stats, by (pid, start time), under the test it counts to: its own
    TEST_TARGET (targets, by pid), else its nearest ancestor's, else its own name. known holds the
    owners of an earlier call, so a process keeps the owner it was first given, and a pid reused
    after its process ended takes a new one. Parents start before their children, so a parent's
    owner is settled before its children are read."""
    owners = {}
    for pid in sorted(stats, key=lambda pid: stats[pid]["start"]):
        stat = stats[pid]
        key = (pid, stat["start"])
        owner = known.get(key)
        if owner is None:
            owner = targets.get(pid)
            if not owner:
                parent = stats.get(stat["ppid"])
                inherited = owners.get((stat["ppid"], parent["start"])) if parent else None
                owner = inherited if inherited and inherited.startswith("//") else stat["comm"]
        owners[key] = owner
    return owners


def main(argv):
    out_path = argv[1]
    interval = float(argv[2]) if len(argv) > 2 else 2.0
    stopped = []
    signal.signal(signal.SIGTERM, lambda *_: stopped.append(True))
    signal.signal(signal.SIGINT, lambda *_: stopped.append(True))
    owners = {}
    last_ticks = {(pid, stat["start"]): stat["ticks"] for pid, stat in processes().items()}
    previous, previous_time = cpu_ticks(), time.time()
    with open(out_path, "a", buffering=1) as out:
        while not stopped:
            time.sleep(interval)
            now, ticks = time.time(), cpu_ticks()
            span = now - previous_time
            machine = {name: round((ticks[name] - previous[name]) / TICK / span, 3) for name in ticks}
            machine["busy"] = round(machine["user"] + machine["system"], 3)
            previous, previous_time = ticks, now
            stats = processes()
            owners = owners_of(stats, {pid: test_target(pid) for pid in stats}, owners)
            live, groups = {}, {}
            for pid, stat in stats.items():
                key = (pid, stat["start"])
                live[key] = stat["ticks"]
                used = stat["ticks"] - last_ticks[key] if key in last_ticks else stat["ticks"]
                group = groups.setdefault(owners[key], [0.0, 0.0, 0.0])
                group[0] += used / TICK / span
                group[1] += stat["rss"] * PAGE_MB
                if owners[key].startswith("//"):
                    group[2] += pss_mb(pid)
            last_ticks = live
            available, swap_free = memory_mb()
            out.write(json.dumps({
                "t": round(now, 2),
                "cpu": machine,
                "psi": pressure(),
                "avail_mb": available,
                "swap_free_mb": swap_free,
                "groups": {owner: [round(cores, 2), round(rss)] + ([round(pss)] if owner.startswith("//") else [])
                           for owner, (cores, rss, pss) in groups.items() if cores >= 0.05 or rss >= 100},
            }, separators=(",", ":")) + "\n")


if __name__ == "__main__":
    main(sys.argv)

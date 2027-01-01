#!/usr/bin/env python3
"""Probe only (do not merge): sample the runner every second until <out>/stop exists.

usage: probe-contention.py <out dir> <inventory step shell pid>

Writes <out>/samples.jsonl (one object a second: machine counters and per-group process counters)
and <out>/procs.json (every process seen: command, first and last sight, final counters).
Groups: gnl (bazel/go/go_name_lists.py and its children), inv (the rest of the inventory step's
process tree), invbz (Bazel servers whose output base is in an inventory scratch directory, and
their children), bz (other Bazel servers and their children), other.
"""
import json
import os
import sys
import time

OUT = sys.argv[1]
STEP = int(sys.argv[2]) if len(sys.argv) > 2 else 0
HZ = os.sysconf("SC_CLK_TCK")
PAGE = os.sysconf("SC_PAGE_SIZE")


def rd(path):
    try:
        with open(path, "rb") as f:
            return f.read().decode("utf-8", "replace")
    except OSError:
        return None


def kv(text):
    out = {}
    for line in (text or "").splitlines():
        parts = line.replace(":", " ").split()
        if len(parts) >= 2:
            try:
                out[parts[0]] = int(parts[1])
            except ValueError:
                pass
    return out


def psi(name):
    text = rd(f"/proc/pressure/{name}")
    if text is None:
        return None
    out = {}
    for line in text.splitlines():
        kind, *fields = line.split()
        for field in fields:
            key, value = field.split("=")
            if key == "total":
                out[kind] = int(value)
    return out


def machine():
    cpu = [int(x) for x in rd("/proc/stat").splitlines()[0].split()[1:9]]
    mem = kv(rd("/proc/meminfo"))
    vm = kv(rd("/proc/vmstat"))
    load = rd("/proc/loadavg").split()
    disks = {}
    for line in (rd("/proc/diskstats") or "").splitlines():
        p = line.split()
        if p[2].startswith(("loop", "ram")):
            continue
        disks[p[2]] = [int(x) for x in p[3:14]]
    return {
        "cpu": cpu,  # user nice system idle iowait irq softirq steal (ticks)
        "mem": {k: mem.get(k) for k in ("MemTotal", "MemAvailable", "Cached", "Dirty", "Writeback",
                                        "SwapTotal", "SwapFree", "Active(file)", "Inactive(file)")},
        "vm": {k: vm.get(k) for k in ("pgmajfault", "pswpin", "pswpout", "pgscan_direct", "pgsteal_direct",
                                      "pgscan_kswapd", "allocstall_normal", "allocstall_movable")},
        "psi": {name: psi(name) for name in ("cpu", "io", "memory")},
        "running": int(load[3].split("/")[0]),
        "tasks": int(load[3].split("/")[1]),
        "disks": disks,
    }


cmds = {}
comms = {}
servers = {}


def proc(pid):
    s = rd(f"/proc/{pid}/stat")
    if not s:
        return None
    rp = s.rfind(")")
    comm = s[s.find("(") + 1:rp]
    f = s[rp + 2:].split()
    if comms.get(pid) != comm or pid not in cmds:
        cmd = (rd(f"/proc/{pid}/cmdline") or "").replace("\0", " ").strip()
        cmds[pid] = cmd[:400]
        comms[pid] = comm
        servers[pid] = None
        if "A-server.jar" in cmd and "--output_base=" in cmd:
            servers[pid] = "invbz" if "/inventory-check." in cmd else "bz"
    io = kv(rd(f"/proc/{pid}/io"))
    return {
        "state": f[0], "ppid": int(f[1]), "majflt": int(f[9]), "cpu": int(f[11]) + int(f[12]),
        "ccpu": int(f[13]) + int(f[14]), "nice": int(f[16]), "threads": int(f[17]),
        "rss": int(f[21]) * PAGE, "blkio": int(f[39]) if len(f) > 39 else 0,
        "rb": io.get("read_bytes", 0), "wb": io.get("write_bytes", 0),
    }


def task_sched(pid):
    run = wait = 0
    try:
        tids = os.listdir(f"/proc/{pid}/task")
    except OSError:
        return 0, 0
    for tid in tids:
        text = rd(f"/proc/{pid}/task/{tid}/schedstat")
        if text:
            a = text.split()
            run += int(a[0])
            wait += int(a[1])
    return run, wait


def groups(table):
    children = {}
    for pid, p in table.items():
        children.setdefault(p["ppid"], []).append(pid)
    group = {}

    def mark(root, name):
        stack = [root]
        while stack:
            pid = stack.pop()
            if group.get(pid) in ("gnl",) and name != "gnl":
                continue
            group[pid] = name
            stack.extend(children.get(pid, ()))

    for pid in table:
        if servers.get(pid):
            mark(pid, servers[pid])
    if STEP in table:
        stack = [STEP]
        while stack:
            pid = stack.pop()
            group.setdefault(pid, "inv")
            stack.extend(children.get(pid, ()))
    for pid in table:
        if "go_name_lists.py" in cmds.get(pid, "") and comms.get(pid, "").startswith("python"):
            mark(pid, "gnl")
    return group


def main():
    os.makedirs(OUT, exist_ok=True)
    seen = {}
    prev = {}
    prev_sched = {}
    samples = open(os.path.join(OUT, "samples.jsonl"), "w")
    while not os.path.exists(os.path.join(OUT, "stop")):
        started = time.monotonic()
        now = time.time()
        table = {}
        for name in os.listdir("/proc"):
            if name.isdigit():
                p = proc(int(name))
                if p:
                    table[int(name)] = p
        group = groups(table)
        agg = {}
        top = []
        for pid, p in table.items():
            g = group.get(pid, "other")
            a = agg.setdefault(g, {"n": 0, "threads": 0, "R": 0, "D": 0, "rss": 0, "cpu": 0, "majflt": 0,
                                   "blkio": 0, "rb": 0, "wb": 0, "run_ns": 0, "wait_ns": 0})
            a["n"] += 1
            a["threads"] += p["threads"]
            a["rss"] += p["rss"]
            a["R"] += p["state"] == "R"
            a["D"] += p["state"] == "D"
            q = prev.get(pid)
            if q is not None:
                d = p["cpu"] - q["cpu"]
                a["cpu"] += d
                a["majflt"] += p["majflt"] - q["majflt"]
                a["blkio"] += p["blkio"] - q["blkio"]
                a["rb"] += p["rb"] - q["rb"]
                a["wb"] += p["wb"] - q["wb"]
                if d > 0:
                    top.append((d, pid, g))
            if g in ("gnl", "inv"):
                run, wait = task_sched(pid)
                r0, w0 = prev_sched.get(pid, (run, wait) if q is not None else (0, 0))
                a["run_ns"] += max(0, run - r0)
                a["wait_ns"] += max(0, wait - w0)
                prev_sched[pid] = (run, wait)
            rec = seen.get(pid)
            if rec is None or rec["comm"] != comms.get(pid):
                rec = seen[pid] = {"pid": pid, "first": now, "comm": comms.get(pid), "cmd": cmds.get(pid)}
            rec.update(last=now, group=g, ppid=p["ppid"], final=p, nice=p["nice"])
            if g in ("gnl", "inv"):
                rec["sched"] = prev_sched.get(pid)
        top.sort(reverse=True)
        sample = {"t": now, "m": machine(), "g": agg,
                  "top": [[d, pid, g, comms.get(pid), cmds.get(pid, "")[:120]] for d, pid, g in top[:10]],
                  "cost": round(time.monotonic() - started, 4)}
        samples.write(json.dumps(sample) + "\n")
        samples.flush()
        prev = table
        time.sleep(max(0.0, 1.0 - (time.monotonic() - started)))
    samples.close()
    with open(os.path.join(OUT, "procs.json"), "w") as f:
        json.dump(list(seen.values()), f)


if __name__ == "__main__":
    main()

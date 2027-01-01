#!/usr/bin/env python3
"""Probe only (do not merge): summarize probe-contention.py's samples.

usage: probe-contention-summary.py <out dir>
"""
import collections
import json
import os
import sys

OUT = sys.argv[1]
HZ = os.sysconf("SC_CLK_TCK")
samples = [json.loads(line) for line in open(os.path.join(OUT, "samples.jsonl")) if line.strip()]
procs = json.load(open(os.path.join(OUT, "procs.json"))) if os.path.exists(os.path.join(OUT, "procs.json")) else []
events = []
for name in ("events", "stages"):
    path = os.path.join(OUT, name)
    if os.path.exists(path):
        for line in open(path):
            t, _, what = line.strip().partition(" ")
            events.append((float(t), f"{name}: {what}"))
events.sort()
if not samples:
    print("probe summary: no samples (UNKNOWN)")
    sys.exit(0)
T0 = next((t for t, w in events if w == "events: beside step start"), samples[0]["t"])


def at(t):
    return f"{t - T0:+7.1f}"


print(f"probe summary: {len(samples)} samples, sampler cost mean {sum(s['cost'] for s in samples) / len(samples):.3f} s")
print("events (seconds after the beside step started):")
for t, what in events:
    print(f"  {at(t)} {what}")

gnl_roots = [p for p in procs if p["group"] == "gnl" and "go_name_lists.py" in (p["cmd"] or "")
             and (p["comm"] or "").startswith("python")]
windows = []
for p in gnl_roots:
    windows.append((f"go_name_lists.py pid {p['pid']}", p["first"], p["last"]))
starts = {w.split()[1]: t for t, w in events if w.startswith("events: ") and w.endswith(" start")}
for t, w in events:
    parts = w.split()
    if w.startswith("events: ") and len(parts) >= 3 and parts[2] == "end" and parts[1] in starts:
        windows.append((f"post run {parts[1]}", starts[parts[1]], t))


def delta(a, b, path):
    x, y = a, b
    for key in path:
        x, y = (x or {}).get(key) if isinstance(x, dict) else None, (y or {}).get(key) if isinstance(y, dict) else None
    return None if x is None or y is None else y - x


def window(name, t1, t2):
    inside = [s for s in samples if t1 - 0.5 <= s["t"] <= t2 + 0.5]
    wall = t2 - t1
    print(f"\n== {name}: {at(t1)} .. {at(t2)}, wall {wall:.1f} s, {len(inside)} samples")
    if len(inside) < 2:
        print("  too few samples (UNKNOWN)")
        return
    a, b = inside[0], inside[-1]
    span = b["t"] - a["t"]
    cpu = [y - x for x, y in zip(a["m"]["cpu"], b["m"]["cpu"])]
    tot = sum(cpu) or 1
    print("  cpu: user %.0f%% nice %.0f%% system %.0f%% iowait %.0f%% idle %.0f%% steal %.0f%%" % tuple(
        100 * cpu[i] / tot for i in (0, 1, 2, 4, 3, 7)))
    for res in ("cpu", "io", "memory"):
        parts = []
        for kind in ("some", "full"):
            d = delta(a["m"]["psi"], b["m"]["psi"], (res, kind))
            if d is not None:
                parts.append(f"{kind} {100 * d / 1e6 / span:.0f}%")
        print(f"  psi {res}: {', '.join(parts) or 'UNKNOWN'}")
    running = [s["m"]["running"] for s in inside]
    avail = [s["m"]["mem"]["MemAvailable"] for s in inside]
    swap = [s["m"]["mem"]["SwapTotal"] - s["m"]["mem"]["SwapFree"] for s in inside]
    dirty = [s["m"]["mem"]["Dirty"] + s["m"]["mem"]["Writeback"] for s in inside]
    print(f"  runnable tasks mean {sum(running) / len(running):.1f} max {max(running)}; MemAvailable min "
          f"{min(avail) / 1048576:.1f} GiB; swap used max {max(swap) / 1048576:.2f} GiB; dirty+writeback max "
          f"{max(dirty) / 1048576:.2f} GiB")
    vm = {k: delta(a["m"]["vm"], b["m"]["vm"], (k,)) for k in a["m"]["vm"]}
    print("  vmstat: " + ", ".join(f"{k} {v}" for k, v in vm.items() if v))
    for disk, x in a["m"]["disks"].items():
        y = b["m"]["disks"].get(disk)
        if not y:
            continue
        d = [q - p for p, q in zip(x, y)]
        if d[0] + d[4] == 0:
            continue
        print(f"  disk {disk}: read {d[2] / 2048:.0f} MiB ({d[0]} ops), write {d[6] / 2048:.0f} MiB ({d[4]} ops), "
              f"busy {100 * d[9] / 1000 / span:.0f}%, mean queue {d[10] / 1000 / span:.1f}")
    groups = collections.defaultdict(lambda: collections.Counter())
    for s in inside[1:]:
        for g, v in s["g"].items():
            for k in ("cpu", "majflt", "blkio", "rb", "wb", "run_ns", "wait_ns"):
                groups[g][k] += v.get(k, 0)
            groups[g]["nmax"] = max(groups[g]["nmax"], v["n"])
            groups[g]["Rsum"] += v["R"]
            groups[g]["Dsum"] += v["D"]
            groups[g]["rssmax"] = max(groups[g]["rssmax"], v["rss"])
    n = len(inside) - 1
    for g, c in sorted(groups.items(), key=lambda kv: -kv[1]["cpu"]):
        line = (f"  group {g:5}: cpu {c['cpu'] / HZ:6.1f} s ({c['cpu'] / HZ / span:.2f} CPUs), procs max {c['nmax']}, "
                f"R mean {c['Rsum'] / n:.1f}, D mean {c['Dsum'] / n:.1f}, rss max {c['rssmax'] / 2**30:.1f} GiB, "
                f"majflt {c['majflt']}, blkio {c['blkio'] / HZ:.1f} s, read {c['rb'] / 2**20:.0f} MiB, "
                f"write {c['wb'] / 2**20:.0f} MiB")
        if g in ("gnl", "inv"):
            line += f", on-cpu {c['run_ns'] / 1e9:.1f} s, runqueue wait {c['wait_ns'] / 1e9:.1f} s"
        print(line)
    top = collections.Counter()
    for s in inside[1:]:
        for d, _, g, comm, cmd in s["top"]:
            top[(g, comm)] += d
    print("  top by cpu: " + "; ".join(f"{g}/{comm} {d / HZ:.0f} s" for (g, comm), d in top.most_common(8)))
    kids = [p for p in procs if p["group"] == "gnl" and t1 - 1 <= p["first"] <= t2 + 1
            and not ((p["comm"] or "").startswith("python") and "go_name_lists.py" in (p["cmd"] or ""))]
    if kids:
        life = sorted(kids, key=lambda p: p["first"])
        print(f"  gnl children seen: {len(kids)}")
        for p in life[:40]:
            f = p["final"]
            sched = p.get("sched") or (0, 0)
            print(f"    {at(p['first'])} +{p['last'] - p['first']:5.1f} s cpu {f['cpu'] / HZ:5.1f} s "
                  f"wait {sched[1] / 1e9:5.1f} s blkio {f['blkio'] / HZ:4.1f} s majflt {f['majflt']} "
                  f"read {f['rb'] / 2**20:.0f} MiB {p['comm']}: {(p['cmd'] or '')[:150]}")


for name, t1, t2 in windows:
    window(name, t1, t2)

print("\ntimeline every 10 s: t cpu% iowait% running memavail(GiB) psi(cpu/io/mem some %) group cpus")
step = 10
for i in range(0, len(samples) - step, step):
    a, b = samples[i], samples[i + step]
    span = b["t"] - a["t"]
    cpu = [y - x for x, y in zip(a["m"]["cpu"], b["m"]["cpu"])]
    tot = sum(cpu) or 1
    ps = []
    for res in ("cpu", "io", "memory"):
        d = delta(a["m"]["psi"], b["m"]["psi"], (res, "some"))
        ps.append("?" if d is None else f"{100 * d / 1e6 / span:.0f}")
    g = collections.Counter()
    for s in samples[i + 1:i + step + 1]:
        for name, v in s["g"].items():
            g[name] += v["cpu"]
    print(f"  {at(a['t'])} {100 * (1 - (cpu[3] + cpu[4]) / tot):3.0f} {100 * cpu[4] / tot:3.0f} "
          f"{b['m']['running']:3d} {b['m']['mem']['MemAvailable'] / 1048576:5.1f} {'/'.join(ps)} "
          + " ".join(f"{k}={v / HZ / span:.2f}" for k, v in sorted(g.items())))

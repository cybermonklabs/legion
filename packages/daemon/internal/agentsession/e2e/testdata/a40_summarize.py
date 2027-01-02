"""Print results only when every expected A40 role and repeat was measured."""

import os
from pathlib import Path
import re
from statistics import median
import sys

MIB = 1 << 20
PHASES = {"idle", "first-stream", "tool-output", "second-stream", "soft-compaction", "settled"}
ROLES = {"run": {"run"}, "split": {"driver", "executor", "gateway"}}


def entries(path, prefix):
    text = path.read_text()
    if "PASS" not in text.splitlines():
        raise ValueError(f"{path}: test did not pass")
    for line in text.splitlines():
        if prefix in line:
            payload = line.split(prefix, 1)[1]
            if prefix.endswith("="):
                payload = prefix.split()[-1] + payload
            yield dict(x.split("=", 1) for x in payload.split())

def keyed(path, prefix, key):
    rows = {}
    for row in entries(path, prefix):
        k = tuple(row[f] for f in key)
        if k in rows:
            raise ValueError(f"{path}: repeated {prefix.strip()} {k}")
        rows[k] = row
    return rows


def spread(values):
    return f"{median(values):.2f} [{min(values):.2f}, {max(values):.2f}]"


def duration_ms(value):
    match = re.fullmatch(r"([0-9.]+)(ns|µs|us|ms|s)", value)
    if not match:
        raise ValueError(f"not a single step duration: {value}")
    return float(match[1]) * {"ns": 1e-6, "µs": 1e-3, "us": 1e-3, "ms": 1, "s": 1000}[match[2]]


def steps(out, policy, mode, count):
    measures = [[], [], [], []]
    for trial in range(1, count + 1):
        path = out / policy / f"steps-{mode}-{trial}.log"
        text = path.read_text()
        if "PASS" not in text.splitlines():
            raise ValueError(f"{path}: step test did not pass")
        pairs = re.findall(r"(?:harness time per step|step time with tool): p50 ([^, ]+), p99 ([^\s;]+)", text)
        if len(pairs) != 2:
            raise ValueError(f"{path}: expected both harness and tool step readings, got {pairs}")
        for values, value in zip(measures, pairs[0] + pairs[1], strict=True):
            values.append(duration_ms(value.strip(",")))
    print(f"A40 STEP SUMMARY {policy} {mode} n={count} harness-p50/p99-ms={spread(measures[0])}/{spread(measures[1])} "
          f"tool-p50/p99-ms={spread(measures[2])}/{spread(measures[3])}")


def summarize(out):
    count = int(os.environ["A40_REPEATS"])
    for policy in os.environ["A40_POLICIES"].split():
        for mode in os.environ["A40_MODES"].split():
            roles = ROLES[mode]
            for n in map(int, os.environ["A40_COUNTS"].split()):
                for tokens in map(int, os.environ["A40_WINDOWS"].split()):
                    cell = out / policy / f"{mode}-{n}-{tokens}"
                    natural = {}
                    for trial in range(1, count + 1):
                        path = cell / str(trial) / "test.log"
                        mem = keyed(path, "A40 mode=", ("role", "phase"))
                        alloc = keyed(path, "A40 allocated ", ("role",))
                        if set(mem) != {(r, p) for r in roles for p in PHASES} or set(alloc) != {(r,) for r in roles}:
                            raise ValueError(f"{path}: incomplete memory or allocation census")
                        for role in sorted(roles):
                            phases = [mem[role, p] for p in sorted(PHASES - {"idle", "settled"})]
                            active = max(phases, key=lambda row: float(row["anonPeakMiB"]))
                            rss = max(float(mem[role, phase]["rssHwmMiB"]) for phase in PHASES)
                            if [active.get(k) for k in ("role", "turns", "tokens")] != [role, str(n), str(tokens)]:
                                raise ValueError(f"{path}: incorrect work population")
                            values = natural.setdefault(role, [[], [], [], [], [], []])
                            workload = alloc[role,]
                            for readings, value in zip(
                                values, (float(active["idleAnonMiB"]), float(active["anonPeakMiB"]), rss,
                                         float(active["anonGrowthMiBPerTurn"]), int(workload["bytes"]) / n / MIB,
                                         int(workload["cpuMicros"]) / n / 1000), strict=True,
                            ):
                                readings.append(value)
                    live = {}
                    if os.environ["A40_COMPANION"] == "1":
                        path = cell / "forced" / "test.log"
                        live = keyed(path, "A40 forced_live ", ("role", "phase"))
                        if set(live) != {(role, p) for role in roles for p in PHASES - {"settled"}}:
                            raise ValueError(f"{path}: incomplete forced-collection census")
                    for role, (idle, anon, rss, growth, allocated, cpu) in sorted(natural.items()):
                        mark = "not-run"
                        if live:
                            base = int(live[role, "idle"]["bytes"])
                            candidates = [(int(live[role, phase]["bytes"]), phase) for phase in PHASES - {"idle", "settled"}]
                            peak, phase = max(candidates)
                            chosen = live[role, phase]
                            reclaimed = (int(chosen["objectsBefore"]) - int(chosen["objectsAfter"])) / MIB
                            mark = (f"{peak/MIB:.2f} at {phase}; idle={base/MIB:.2f}; delta/turn={(peak-base)/n/MIB:.3f}; "
                                    f"object-drop-MiB={reclaimed:.2f}")
                        print(f"A40 SUMMARY {policy} {mode}/{role} {n}x{tokens} n={count} idle-anon-MiB={spread(idle)} "
                              f"peak-anon-MiB={spread(anon)} peak-RSS-MiB={spread(rss)} anon-MiB/turn={spread(growth)} "
                              f"allocated-MiB/turn={spread(allocated)} cpu-ms/turn={spread(cpu)} forced-live-MiB={mark}")
            if os.getenv("A40_STEPS") == "1":
                steps(out, policy, mode, count)


if __name__ == "__main__":
    try:
        summarize(Path(sys.argv[1]))
    except (OSError, ValueError, KeyError) as err:
        sys.exit(f"UNKNOWN: {err}")

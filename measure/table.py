#!/usr/bin/env python3
"""The tables of database-cost.md, from measure/read.py's readings of the runs. Never merged.

Usage: measure/table.py <users-rule.txt> <causes.tsv> <tables.md> <rows.json> <run>...

  users-rule.txt  .github/scripts/database-users.sh --rule at the base: package, tab, rule
  causes.tsv      label, tab, why a target that did not pass failed (read from its test log); or a
                  package, tab, a note for its row
  run             <id>=<reading.json>=<bazel log>: a later run's reading of a target replaces an
                  earlier one's, so a run that repeats targets is listed after the run it repeats;
                  <id>+ adds its readings to an earlier run's of the same target instead, for a run
                  that ran other tests of it (the earlier run's outcome stays)

A package row sums the targets of the package; each target of packages/envoy/internal/dispatch/api
has a row of its own, and no row sums them. The first rows are the API targets, then
packages/envoy/internal/dispatch/legionfacts, then packages/envoy/internal/dispatch/store (R2's
order); the rest follow by package.
"""
import collections
import json
import re
import sys

API = "packages/envoy/internal/dispatch/api"
FIRST = [API, "packages/envoy/internal/dispatch/legionfacts", "packages/envoy/internal/dispatch/store"]
OUTCOME = re.compile(r"^(//\S+)\s+(PASSED|FAILED|FLAKY|TIMEOUT|NO STATUS)(?: in (?:\d+ out of \d+ in )?([\d.]+)s)?")


def outcomes(path):
    found = {}
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            m = OUTCOME.match(line)
            if m:
                found[m.group(1)] = (m.group(2), float(m.group(3)) if m.group(3) else None)
    return found


def bucket(t, name):
    b = t["buckets"].get(name)
    return (b["statements"], b["seconds"]) if b else (0, 0.0)


def failed(t, name):
    f = t["failed"].get(name)
    return (f["count"], f["seconds"], f["not_timed"]) if f else (0, 0.0, 0)


def database_checkpoints(t):
    """The requested checkpoints that a clone, create or drop of the target covered."""
    return sum(n for kinds, n in t["checkpoints"]["requested_by"].items() if set(kinds.split("+")) & {"clone", "create", "drop"})


class Sum:
    def __init__(self):
        self.n = collections.Counter()
        self.s = collections.Counter()
        self.untimed = collections.Counter()
        self.labels = []
        self.not_read = []
        self.outcome = collections.Counter()
        self.cross = []
        self.runs = set()

    def add(self, label, run, t, outcome, cause):
        self.labels.append(label)
        self.runs.update(run.split(", "))
        status = outcome[0] if outcome else "NO STATUS"
        self.outcome[status] += 1
        if status not in ("PASSED", "FLAKY"):
            self.not_read.append(f"{label.split(':')[1]} {status.lower()}: {cause or 'cause not read'}")
        if t is None:
            return
        tests = t["tests"]
        if isinstance(tests, dict):
            self.n["tests"] += sum(v for k, v in tests.items() if k.startswith("top_"))
            self.n["tests_fail"] += tests.get("top_fail", 0)
            self.n["tests_skip"] += tests.get("top_skip", 0)
        for name in ("clone", "create", "drop", "migration", "seed", "ambiguous", "admin", "test"):
            n, s = bucket(t, name)
            fn, fs, fu = failed(t, name)
            self.n[name] += n + fn
            self.s[name] += s + fs
            self.untimed[name] += fu
            self.n["failed"] += fn
            self.untimed["failed"] += fu
        self.n["cp_db"] += database_checkpoints(t)
        self.n["cp_others"] += t["checkpoints"]["other_binaries_same_server"]
        line = t["storetest_clones_line"]
        if line:
            m = re.search(r"n=(\d+) .*?create_s=([\d.]+)", line)
            made = t["storetest_made"]
            self.cross.append((label.split(":")[1], int(m.group(1)), float(m.group(2)), made["count"], made["seconds"]))


def secs(total, untimed):
    text = f"{total:.1f}"
    return text + (f" + {untimed} not timed" if untimed else "")


def cells(name, rule, s, extra=""):
    if not s.n["tests"] and all(st not in ("PASSED", "FLAKY") for st in s.outcome):
        reason = "; ".join(s.not_read)
        return [name, rule, ", ".join(sorted(s.runs)), str(len(s.labels))] + ["not read: no target passed (notes)"] * 10 + [reason]
    notes = []
    if s.not_read:
        notes.append("did not pass: " + "; ".join(s.not_read))
    for target, n, create_s, got_n, got_s in s.cross:
        verdict = "count matches" if n == got_n else f"count differs by {got_n - n:+d}"
        notes.append(f"{target}: storetest n={n} create_s={create_s:.3f}; log {got_n} dispatch_test_ databases in {got_s:.3f} s ({verdict})")
    if s.n["failed"]:
        notes.append(f"{s.n['failed']} failed statements counted in their buckets")
    if extra:
        notes.append(extra)
    tests = str(s.n["tests"]) + (f" ({s.n['tests_fail']} failed)" if s.n["tests_fail"] else "")
    return [name, rule, ", ".join(sorted(s.runs)), str(len(s.labels)), tests,
            str(s.n["clone"]), secs(s.s["clone"], s.untimed["clone"]),
            secs(s.s["drop"], s.untimed["drop"]),
            secs(s.s["migration"], s.untimed["migration"]),
            secs(s.s["seed"], s.untimed["seed"]),
            f"{s.n['ambiguous']} / {secs(s.s['ambiguous'], s.untimed['ambiguous'])}",
            str(s.n["cp_db"]), str(s.n["cp_others"]),
            secs(s.s["test"], s.untimed["test"]), "; ".join(notes)]


HEADER = ["Package or API target", "Rule", "Run", "Targets", "Tests", "Clones", "Clone s", "Drop s",
          "Migration s", "Seed s", "Ambiguous n / s", "Checkpoints requested by its clones and drops",
          "Checkpoints others requested in its span", "Own test work s", "Notes"]


def merged(a, b):
    """One target's reading from two runs, the second of which ran tests the first skipped: their
    statements, seconds and checkpoints add; the test count stays the first run's, which counts
    every test of the target once."""
    if a is None or b is None:
        return a or b
    out = json.loads(json.dumps(a))
    for name, v in b["buckets"].items():
        mine = out["buckets"].setdefault(name, {"entries": 0, "statements": 0, "seconds": 0.0})
        for k in mine:
            mine[k] += v[k]
    for name, v in b["failed"].items():
        mine = out["failed"].setdefault(name, {"count": 0, "seconds": 0.0, "not_timed": 0})
        for k in mine:
            mine[k] += v[k]
    cp, other = out["checkpoints"], b["checkpoints"]
    cp["requested"] += other["requested"]
    cp["other_binaries_same_server"] += other["other_binaries_same_server"]
    for k, v in other["requested_by"].items():
        cp["requested_by"][k] = cp["requested_by"].get(k, 0) + v
    out["servers"] = out["servers"] + b["servers"]
    return out


def main():
    users_path, causes_path, md_path, json_path = sys.argv[1:5]
    rule = dict(line.rstrip("\n").split("\t") for line in open(users_path) if line.strip())
    causes = dict(line.rstrip("\n").split("\t", 1) for line in open(causes_path) if line.strip())
    notes = {k: v for k, v in causes.items() if not k.startswith("//")}
    targets, ran = {}, {}
    for spec in sys.argv[5:]:
        run, reading, log = spec.split("=")
        adds = run.endswith("+")
        run = run.rstrip("+")
        outcome = outcomes(log)
        read = {t["label"]: t for t in json.load(open(reading))["targets"]}
        for label, o in outcome.items():
            pkg = label[2:].split(":")[0]
            if pkg not in rule:
                continue
            if adds and label in targets:
                first_run, first, first_o = targets[label]
                targets[label] = (first_run + ", " + run, merged(first, read.get(label)), first_o)
            else:
                targets[label] = (run, read.get(label), o)
        ran[run] = (reading, log)
    rows, data = [], []
    by_pkg = collections.defaultdict(list)
    for label in sorted(targets):
        by_pkg[label[2:].split(":")[0]].append(label)
    order = FIRST + sorted(p for p in rule if p not in FIRST)
    for pkg in order:
        labels = by_pkg.get(pkg, [])
        if not labels:
            rows.append([pkg, rule[pkg], "", "0"] + ["not read: no test target of the package ran"] * 9 + [""])
            data.append({"row": pkg, "targets": []})
            continue
        groups = [[label] for label in labels] if pkg == API else [labels]
        for group in groups:
            s = Sum()
            for label in group:
                run, t, o = targets[label]
                s.add(label, run, t, o, causes.get(label))
            name = group[0] if pkg == API else pkg
            rows.append(cells(name, rule[pkg], s, notes.get(pkg, "") if name == pkg else ""))
            data.append({"row": name, "package": pkg, "targets": group, "n": dict(s.n), "s": dict(s.s),
                         "untimed": dict(s.untimed), "not_read": s.not_read, "storetest": s.cross})
    with open(md_path, "w") as f:
        f.write("| " + " | ".join(HEADER) + " |\n|" + "---|" * len(HEADER) + "\n")
        for r in rows:
            f.write("| " + " | ".join(c.replace("|", "\\|") for c in r) + " |\n")
        f.write("\n### Each target\n\n| Target | Run | Outcome | Servers | Tests | Clones | Clone s | Drop s | Migration s | Seed s | Checkpoints requested by its clones and drops | Others in span |\n|" + "---|" * 12 + "\n")
        for label in sorted(targets):
            run, t, o = targets[label]
            if t is None:
                f.write(f"| {label} | {run} | {o[0]} | none | not read | | | | | | | |\n")
                continue
            tests = t["tests"]
            top = sum(v for k, v in tests.items() if k.startswith("top_")) if isinstance(tests, dict) else tests
            fc, fcs, fu = failed(t, "clone")
            _, fds, fdu = failed(t, "drop")
            f.write(f"| {label} | {run} | {o[0]} {o[1] if o[1] is not None else ''} | {' '.join(t['servers']) or 'none'} | {top} "
                    f"| {bucket(t, 'clone')[0] + fc} | {secs(bucket(t, 'clone')[1] + fcs, fu)} "
                    f"| {secs(bucket(t, 'drop')[1] + fds, fdu)} | {bucket(t, 'migration')[1]:.1f} | {bucket(t, 'seed')[1]:.1f} "
                    f"| {database_checkpoints(t)} | {t['checkpoints']['other_binaries_same_server']} |\n")
    json.dump({"runs": ran, "rows": data}, open(json_path, "w"), indent=1)
    print(len(rows), "rows;", len(targets), "targets")


if __name__ == "__main__":
    main()

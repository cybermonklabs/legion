#!/usr/bin/env python3
"""Reads where the build service ran each arm's actions, after the run, from the scheduler's records.

Run it where `gcloud logging read --project=theorem-agent-infra` works (an engineering pod), on the arms'
downloaded artifacts:

    python3 -I placement.py --receipts DIR [--out placement.json]

DIR holds one directory per arm with that arm's receipt.json (the uploaded, redacted copy is enough: the
invocation id and the test attempts are not private). For each arm it reads every `rocq_execution`
record whose tool_invocation_id is the arm's invocation id, and reports for each listed label the
worker node, pod and runner and the worker start and end of each test action, the test actions that
overlapped it in time, and the arm's peak number of test actions running at once.

A label whose test attempts in the event file outnumber its TestRunner records is reported UNKNOWN with
the count it could not place; an arm with no records at all is UNKNOWN, never "no overlap".
"""

import argparse
import collections
import datetime
import json
import subprocess
import sys
from pathlib import Path

PROJECT = "theorem-agent-infra"
INSTANCE = "rocq/legion-ci"


def when(text):
    return datetime.datetime.fromisoformat(text.replace("Z", "+00:00")) if text else None


def records(invocation, freshness):
    query = (f'jsonPayload.record_type="rocq_execution" AND jsonPayload.tool_invocation_id="{invocation}"')
    out = subprocess.run(["gcloud", "logging", "read", f"--project={PROJECT}", f"--freshness={freshness}",
                          "--limit=200000", "--format=json", query], capture_output=True, text=True)
    if out.returncode:
        raise SystemExit(f"gcloud logging read exited {out.returncode} for {invocation}: {out.stderr.strip()[:400]}")
    return [entry["jsonPayload"] for entry in json.loads(out.stdout or "[]")]


def place(receipt, rows):
    labels = receipt.get("labels") or []
    report = {"arm": receipt.get("_arm"), "commit": receipt.get("commit"), "invocation_id": receipt.get("invocation_id"),
              "records": len(rows), "problems": []}
    if not rows:
        report["problems"].append("UNKNOWN: no rocq_execution record names this invocation, so nothing here is placed")
        return report
    instances = collections.Counter(r.get("instance_name") for r in rows)
    report["instances"] = dict(instances)
    if set(instances) != {INSTANCE}:
        report["problems"].append(f"records on instances other than {INSTANCE}: {dict(instances)}")
    report["results"] = dict(collections.Counter(r.get("result") for r in rows))
    report["cached"] = sum(1 for r in rows if r.get("cached"))
    if report["cached"]:
        report["problems"].append(f"{report['cached']} record(s) report a cached result")
    report["pools"] = dict(collections.Counter(r.get("pool") for r in rows))
    report["mnemonics"] = dict(collections.Counter(r.get("action_mnemonic") for r in rows))
    tests = [r for r in rows if r.get("action_mnemonic") == "TestRunner" and r.get("worker_start") and r.get("worker_end")]
    spans = [(when(r["worker_start"]), when(r["worker_end"]), r) for r in tests]
    # The peak count of test actions running at once, from the workers' own start and end times.
    edges = sorted([(s, 1) for s, _, _ in spans] + [(e, -1) for _, e, _ in spans], key=lambda x: (x[0], x[1]))
    running = peak = 0
    for _, step in edges:
        running += step
        peak = max(peak, running)
    report["test_actions"] = len(tests)
    report["test_peak_concurrency"] = peak
    report["test_nodes"] = len({r.get("worker_node") for r in tests})
    attempts = collections.Counter(t["label"] for t in receipt.get("test_attempts") or [])
    by_label = collections.defaultdict(list)
    for start, end, r in spans:
        by_label[r.get("target_id")].append((start, end, r))
    placed = {}
    for label in labels:
        mine = by_label.get(label, [])
        want = attempts.get(label, 0)
        if want == 0:
            report["problems"].append(f"UNKNOWN: {label} has no test attempt in the receipt")
        if len(mine) < want:
            report["problems"].append(f"UNKNOWN: {label} has {want} test attempt(s) but {len(mine)} placed TestRunner record(s)")
        actions = []
        for start, end, r in sorted(mine, key=lambda x: x[0]):
            overlapping = [o for s, e, o in spans if o is not r and s < end and e > start]
            actions.append({
                "action_digest": r.get("action_digest"), "worker_node": r.get("worker_node"),
                "worker_pod": r.get("worker_pod"), "worker_runner": r.get("worker_runner"), "pool": r.get("pool"),
                "worker_start": r.get("worker_start"), "worker_end": r.get("worker_end"),
                "worker_seconds": round((end - start).total_seconds(), 3), "exit_code": r.get("exit_code"),
                "overlapping_tests": len(overlapping),
                "overlapping_tests_same_node": sum(1 for o in overlapping if o.get("worker_node") == r.get("worker_node")),
                "overlapping_labels": sorted({o.get("target_id") for o in overlapping}),
            })
        placed[label] = actions
    report["labels"] = placed
    return report


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--receipts", required=True, help="directory with one <arm>/receipt.json per arm")
    parser.add_argument("--freshness", default="14d")
    parser.add_argument("--out")
    args = parser.parse_args()
    paths = sorted(Path(args.receipts).glob("**/receipt.json"))
    if not paths:
        raise SystemExit(f"UNKNOWN: no receipt.json under {args.receipts}")
    arms = []
    for path in paths:
        receipt = json.loads(path.read_text())
        receipt["_arm"] = path.parent.name
        if not receipt.get("invocation_id"):
            arms.append({"arm": path.parent.name, "problems": ["UNKNOWN: the receipt has no invocation id"]})
            continue
        arms.append(place(receipt, records(receipt["invocation_id"], args.freshness)))
    text = json.dumps({"read_at": datetime.datetime.now(datetime.timezone.utc).isoformat(), "arms": arms}, indent=2)
    if args.out:
        Path(args.out).write_text(text + "\n")
    for arm in arms:
        print(f"{arm['arm']}: {arm.get('records', 0)} records, {arm.get('test_actions', 0)} test actions, "
              f"peak {arm.get('test_peak_concurrency', 0)} at once on {arm.get('test_nodes', 0)} nodes, "
              f"{len(arm['problems'])} problem(s)")
        for line in arm["problems"]:
            print(f"  problem: {line}")
    if any(arm["problems"] for arm in arms):
        sys.exit(1)


if __name__ == "__main__":
    main()

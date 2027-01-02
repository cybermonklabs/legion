"""read-run.py --open-docs <open-docs.json> --series <series.json> --kind <name> <pattern of pod names> <limit in bytes> <processes> [--kind ...]

What loadgen open-docs-judge does not say of a run: each process against production's limit and not its own, the
number of processes of each kind, and the pages that were refused. Run the judge too; this does not take its place.
The sampler gives web servers and workers one role, so one series holds both, and the pod's name tells them apart.
Exit 0: nothing found. Exit 1: a finding. Any other exit: the files could not be read."""
import argparse, json, re
from datetime import datetime

parser = argparse.ArgumentParser()
parser.add_argument("--open-docs", required=True)
parser.add_argument("--series", required=True)
parser.add_argument("--kind", nargs=4, action="append", required=True, metavar=("NAME", "PATTERN", "LIMIT", "PROCESSES"))
args = parser.parse_args()
found = []


def moment(text):
    return datetime.fromisoformat(text.replace("Z", "+00:00"))


series = json.load(open(args.series))
start, end = (moment(series["measured"][key]) for key in ("from", "to"))
hours = (end - start).total_seconds() / 3600
print(f"measured {series['measured']['from']} to {series['measured']['to']}, {hours:.2f} h, {len(series['processes'])} processes")
if hours < 1:
    found.append(f"the measured window is {hours:.2f} h, not one hour")
for process in series["processes"]:
    kinds = [name for name, pattern, _, _ in args.kind if re.search(pattern, process["name"])]
    if len(kinds) != 1:
        found.append(f"{process['name']} belongs to {len(kinds)} kinds: {kinds}")
for role, pattern, limit, wanted in args.kind:
    limit, wanted = int(limit), int(wanted)
    processes = [p for p in series["processes"] if re.search(pattern, p["name"])]
    print(f"{role}: {len(processes)} processes")
    if len(processes) != wanted:
        found.append(f"{role}: {len(processes)} processes, production's number is {wanted}")
    for process in processes:
        seen = [r for r in process["readings"] if r["working_set"] is not None]
        own = sorted({r["limit"] for r in process["readings"]}, key=str)
        if not seen:
            found.append(f"{role} {process['name']}: no reading")
            continue
        high = max(seen, key=lambda r: r["working_set"])
        over = [r for r in seen if r["working_set"] * 5 >= limit * 4]
        print(f"  {process['name']}: {process['ended']}, {len(seen)} of {len(process['readings'])} readings, highest {high['working_set']} at {high['at']} = {100 * high['working_set'] / limit:.2f}% of {limit}; its own limit {own}")
        if over:
            found.append(f"{role} {process['name']}: {len(over)} readings at or above 80% of production's limit, the first at {over[0]['at']}")
        if len(seen) != len(process["readings"]):
            found.append(f"{role} {process['name']}: {len(process['readings']) - len(seen)} readings are missing")
        if process["ended"] != "running":
            found.append(f"{role} {process['name']}: ended {process['ended']}")
        if own != [limit]:
            found.append(f"{role} {process['name']}: it ran with the limit {own}, not with production's {limit}")
report = json.load(open(args.open_docs))
print(f"drive: {len(report['documents'])} documents, {len(report['sockets'])} sockets, closes {report['closes']}, connect failures {report['connect_failures']}")
if report["closes"].get("4503"):
    found.append(f"{report['closes']['4503']} pages were refused (close code 4503)")
if report["connect_failures"]:
    found.append(f"connections that failed: {report['connect_failures']}")
print("\n".join(f"FINDING {line}" for line in found) or "nothing found")
raise SystemExit(bool(found))

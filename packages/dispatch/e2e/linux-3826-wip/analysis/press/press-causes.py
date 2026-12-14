"""Median attribution of profile-mode Inbox open presses, per kind and sequence, over every layout.

    python3 press-causes.py <dir holding a-*/out/press> ...

Reads each profile run's report.json `attribution`: the time from the input to the row's own read
(before_request), the handler's own time (server) and the rest of the request (network), the body
read, the parse, the draw after the parse, the native paint, and the bytes the own read answered.
"""
import collections
import glob
import json
import statistics
import sys

FIELDS = ["beforeRequestMs", "requestMs", "serverMs", "networkMs", "transferMs", "bodyReadMs", "parseMs", "drawMs", "nativeMs", "answeredBytes"]
rows = collections.defaultdict(lambda: collections.defaultdict(list))
reads = collections.defaultdict(collections.Counter)
for root in sys.argv[1:]:
    for run in glob.glob(f"{root}/a-*/out/press"):
        if json.load(open(f"{run}/run.json")).get("mode") != "profile":
            continue
        report = json.load(open(f"{run}/report.json"))
        presses = {(p["layout"], p["kind"], p["sequence"], p["index"]): p for p in report.get("presses", [])}
        for entry in report.get("attribution", []):
            sequence = entry.get("sequence") or next(
                (k[2] for k in presses if k[0] == entry["layout"] and k[1] == entry["kind"] and k[3] == entry["index"]), "?")
            key = (entry["kind"], sequence)
            for field in FIELDS:
                value = entry.get(field)
                if isinstance(value, (int, float)):
                    rows[key][field].append(value)
            reads[key][entry.get("ownRead") or "none"] += 1


def med(values):
    return "-" if not values else f"{statistics.median(values):.0f}"


print("| Kind | Sequence | n | Before read | Request | Handler | Request less handler | Transfer | Body read | Parse | Draw | Native | Own read (bytes decoded) |")
print("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
for (kind, sequence), values in sorted(rows.items()):
    n = max(len(v) for v in values.values())
    own = ", ".join(f"{read} ×{count}" for read, count in reads[(kind, sequence)].most_common(2))
    print(f"| {kind} | {sequence} | {n} | {med(values['beforeRequestMs'])} | {med(values['requestMs'])} | {med(values['serverMs'])} | "
          f"{med(values['networkMs'])} | {med(values['transferMs'])} | {med(values['bodyReadMs'])} | {med(values['parseMs'])} | "
          f"{med(values['drawMs'])} | {med(values['nativeMs'])} | {own} ({med(values['answeredBytes'])}) |")

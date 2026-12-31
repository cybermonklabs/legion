import json
import os
import re
import statistics
import sys
READ_PAGES = tuple(filter(None, __import__("os").environ.get("CARD_TIME_READ_PAGES", "inbox,issue").split(",")))

rows = []
traces = []
with open(sys.argv[1], encoding="utf-8", errors="replace") as log:
    for line in log:
        for tag, sink in (("CARDTIME ", rows), ("CARDTRACE ", traces)):
            at = line.find(tag)
            if at >= 0:
                try:
                    sink.append(json.loads(line[at + len(tag) :].strip()))
                except json.JSONDecodeError:
                    pass

ONLY = [name for name in os.environ.get("CARD_TIME_ONLY", "").split(",") if name]
if ONLY:
    rows = [r for r in rows if r["dist"] in ONLY]
    traces = [t for t in traces if t.get("dist") in ONLY]
DISTS = []
for r in rows:
    if r["dist"] not in DISTS:
        DISTS.append(r["dist"])
BASE = os.environ.get("CARD_TIME_BASE") or ("main" if "main" in DISTS else "before")
DISTS.sort(key=lambda d: (d != BASE, d))
print(f"rows {len(rows)}; with the inbox error words {sum(1 for r in rows if r['errors'])}; no card time {sum(1 for r in rows if r['card'] < 0)}")


def spread(values):
    values = sorted(values)
    if len(values) < 4:
        return statistics.median(values), values[0], values[-1]
    q = statistics.quantiles(values, n=4)
    return statistics.median(values), q[0], q[2]


for profile in ("normal", "slow"):
    for page in READ_PAGES:
        parts = []
        base = None
        for dist in DISTS:
            mine = [r for r in rows if r["dist"] == dist and r["page"] == page and r["profile"] == profile]
            if not mine:
                continue
            card = spread([r["card"] for r in mine])
            fcp = spread([r["fcp"] for r in mine])
            base = card[0] if dist == BASE else base
            delta = "" if dist == BASE or base is None else f" ({card[0] - base:+.0f})"
            parts.append(f"{dist} n={len(mine)} card {card[0]:.0f}{delta} [{card[1]:.0f}-{card[2]:.0f}] draw {fcp[0]:.0f} [{fcp[1]:.0f}-{fcp[2]:.0f}]")
        print(f"{profile:6} {page:5} | " + " | ".join(parts))

print(f"paired by run against {BASE}: median of (build - {BASE}) for the question, [quartiles], wins = runs where the build was sooner")
for profile in ("normal", "slow"):
    for page in READ_PAGES:
        base_by_run = {r["run"]: r["card"] for r in rows if r["dist"] == BASE and r["page"] == page and r["profile"] == profile}
        parts = []
        for dist in DISTS:
            if dist == BASE:
                continue
            diffs = [r["card"] - base_by_run[r["run"]] for r in rows if r["dist"] == dist and r["page"] == page and r["profile"] == profile and r["run"] in base_by_run]
            if not diffs:
                continue
            mid, low, high = spread(diffs)
            parts.append(f"{dist} {mid:+.0f} [{low:+.0f} to {high:+.0f}] sooner in {sum(1 for d in diffs if d < 0)}/{len(diffs)}")
        print(f"{profile:6} {page:5} | " + " | ".join(parts))

print(f"paired by run against {BASE}: median of (build - {BASE}) for the first draw, [quartiles], later = runs where the build drew later")
for profile in ("normal", "slow"):
    for page in sorted({r["page"] for r in rows}):
        base_by_run = {r["run"]: r["fcp"] for r in rows if r["dist"] == BASE and r["page"] == page and r["profile"] == profile}
        parts = []
        for dist in DISTS:
            if dist == BASE:
                continue
            diffs = [r["fcp"] - base_by_run[r["run"]] for r in rows if r["dist"] == dist and r["page"] == page and r["profile"] == profile and r["run"] in base_by_run]
            if not diffs:
                continue
            mid, low, high = spread(diffs)
            parts.append(f"{dist} {mid:+.0f} [{low:+.0f} to {high:+.0f}] later in {sum(1 for d in diffs if d > 0)}/{len(diffs)}")
        print(f"{profile:6} {page:6} | " + " | ".join(parts))

for mark, words in (("title", "the issue's title"), ("text", "the issue's text")):
    if not rows or mark not in rows[0]:
        continue
    print(f"paired by run against {BASE}: median of (build - {BASE}) for {words}, [quartiles], later = runs where the build drew it later; n/a = not drawn")
    for profile in ("normal", "slow"):
        for page in READ_PAGES:
            base_by_run = {r["run"]: r[mark] for r in rows if r["dist"] == BASE and r["page"] == page and r["profile"] == profile and r.get(mark, -1) > 0}
            parts = []
            for dist in DISTS:
                mine = [r for r in rows if r["dist"] == dist and r["page"] == page and r["profile"] == profile]
                if not mine:
                    continue
                shown = [r[mark] for r in mine if r.get(mark, -1) > 0]
                if dist == BASE:
                    parts.append(f"{dist} {statistics.median(shown):.0f}" if shown else f"{dist} n/a")
                    continue
                diffs = [r[mark] - base_by_run[r["run"]] for r in mine if r.get(mark, -1) > 0 and r["run"] in base_by_run]
                if not diffs:
                    parts.append(f"{dist} n/a")
                    continue
                mid, low, high = spread(diffs)
                parts.append(f"{dist} {mid:+.0f} [{low:+.0f} to {high:+.0f}] later in {sum(1 for d in diffs if d > 0)}/{len(diffs)}")
            print(f"{profile:6} {page:5} | " + " | ".join(parts))

if rows and "code" in rows[0]:
    print("medians: first draw, block, last script end, last read end, card, scripts, script bytes")
    for profile in ("normal", "slow"):
        for page in READ_PAGES:
            for dist in DISTS:
                mine = [r for r in rows if r["dist"] == dist and r["page"] == page and r["profile"] == profile]
                if not mine:
                    continue

                def med(key):
                    return statistics.median(r[key] for r in mine)

                print(
                    f"{profile:6} {page:5} {dist:6} fcp {med('fcp'):6.0f} block {med('block'):6.0f} code {med('code'):6.0f} data {med('data'):6.0f} card {med('card'):6.0f} scripts {med('scripts'):4.0f} bytes {med('scriptBytes'):8.0f}"
                )

if rows and "moved" in rows[0]:
    print("after the card showed, 2.5 s: largest move in px (median, max), runs where the card was drawn again, runs where the card lost the focus")
    for profile in ("normal", "slow"):
        for page in READ_PAGES:
            parts = []
            for dist in DISTS:
                mine = [r for r in rows if r["dist"] == dist and r["page"] == page and r["profile"] == profile]
                if not mine:
                    continue
                moved = [r["moved"] for r in mine]
                again = sum(1 for r in mine if r["replaced"] == "true")
                lost = sum(1 for r in mine if r["focusKept"] == "false")
                unknown = sum(1 for r in mine if r["focusKept"] not in ("true", "false"))
                reads = sorted({r.get("questionReads", -1) for r in mine})
                parts.append(f"{dist} moved {statistics.median(moved):.0f}/{max(moved):.0f} again {again} lost focus {lost} no focus {unknown} question reads {reads}")
            print(f"{profile:6} {page:5} | " + " | ".join(parts))


def short(path):
    path = re.sub(r"-[A-Za-z0-9_-]{8}\.js$", ".js", path)
    return path.replace("/assets/", "")


want = sys.argv[2:] or []
for trace in traces:
    key = f"{trace['profile']}/{trace['page']}/{trace['dist']}/{trace['run']}"
    if want and not any(w in key for w in want):
        continue
    print(f"\n== {key}: first draw {trace['fcp']:.0f} ms, card {trace['card']:.0f} ms")
    for row in sorted(trace["rows"], key=lambda r: r["start"]):
        if row["start"] > trace["card"]:
            continue
        print(f"  {row['start']:6} -> {row['end']:6}  {row['priority']:8} {row['type']:10} {row['bytes']:8}  {short(row['path'])}")

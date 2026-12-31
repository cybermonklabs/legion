import json
import os
import statistics
import sys
from collections import defaultdict

rows = []
for line in open(sys.argv[1], errors="replace"):
    at = line.find("CARDGAP ")
    if at == -1:
        continue
    try:
        rows.append(json.loads(line[at + len("CARDGAP ") :]))
    except json.JSONDecodeError:
        continue
top = int(os.environ.get("CARD_GAP_TOP", "8"))
dists = []
for row in rows:
    if row["dist"] not in dists:
        dists.append(row["dist"])
for page in sorted({row["page"] for row in rows}):
    for profile in sorted({row["profile"] for row in rows}):
        print(f"== {profile} {page}: from the end of the last script before the card to the card, ms (median of runs; each run's value in brackets)")
        parts = sorted({name for row in rows for name, _ in row["parts"]})
        table = {}
        for dist in dists:
            runs = [row for row in rows if row["dist"] == dist and row["page"] == page and row["profile"] == profile]
            if not runs:
                continue
            table[dist] = runs
            gaps = [row["gap"] for row in runs]
            print(f"{dist:8} gap {statistics.median(gaps):6.0f} {gaps}  last script end {[row['lo'] for row in runs]} card {[row['hi'] for row in runs]} samples {[row['samples'] for row in runs]}")
            if all("coverage" in row for row in runs):
                cover = {key: [row["coverage"][key] for row in runs] for key in ("busy", "idleRead", "idleNothing")}
                print(f"{'':8} by tasks: busy {statistics.median(cover['busy']):.0f} {cover['busy']}, idle with a read in flight {statistics.median(cover['idleRead']):.0f} {cover['idleRead']}, idle with nothing in flight {statistics.median(cover['idleNothing']):.0f} {cover['idleNothing']}")
        for name in parts:
            cells = []
            for dist, runs in table.items():
                values = [dict(row["parts"]).get(name, 0) for row in runs]
                cells.append(f"{dist} {statistics.median(values):5.0f} {values}")
            print(f"  {name:28} " + " | ".join(cells))
        for group in ("render", "commit", "effects", "other"):
            print(f"  -- frames by self time in {group} (sum over runs / runs)")
            for dist, runs in table.items():
                total = defaultdict(float)
                for row in runs:
                    for label, value in row["frames"][group]:
                        total[label] += value / len(runs)
                best = sorted(total.items(), key=lambda kv: -kv[1])[:top]
                print(f"     {dist:8} " + "; ".join(f"{label} {value:.0f}" for label, value in best))
        for group in ("render", "other"):
            print(f"  -- first app frame on the stack in {group} (sum over runs / runs)")
            for dist, runs in table.items():
                total = defaultdict(float)
                for row in runs:
                    for label, value in row["callers"][group]:
                        total[label] += value / len(runs)
                best = sorted(total.items(), key=lambda kv: -kv[1])[:top]
                print(f"     {dist:8} " + "; ".join(f"{label} {value:.0f}" for label, value in best))
        print("  -- tasks of 4 ms or more in the window [start, ms], timers, frames, reads near the window [path, start, end]")
        for dist, runs in table.items():
            for row in runs:
                tasks = [t for t in row["tasks"] if t[0] + t[1] > row["lo"] and t[0] < row["hi"]]
                print(f"     {dist:8} run {row['run']} tasks {tasks} timers {row['timers']} frames {row['animationFrames']}")
                print(f"     {'':8}       reads {[(path, round(start), round(end)) for path, start, end in row['reads']]}")
        if os.environ.get("CARD_GAP_DETAIL") == "1":
            print("  -- each task: start, ms, what started it, parts, innermost app frames, outermost app frames")
            for dist, runs in table.items():
                for row in runs:
                    print(f"     {dist:8} run {row['run']} (last script end {row['lo']}, card {row['hi']})")
                    for task in row.get("detail", []):
                        parts = ", ".join(f"{name} {ms}" for name, ms in task["parts"])
                        inner = "; ".join(f"{name} {ms}" for name, ms in task["inner"])
                        outer = "; ".join(f"{name} {ms}" for name, ms in task["outer"])
                        print(f"       {task['at']:6} {task['ms']:4} {'+'.join(task['kinds']) or '-':28} | {parts} | in: {inner} | from: {outer}")

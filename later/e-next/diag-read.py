"""diag-read.py <run>: one line per mod event of each session, times in ms from the first one, with a line for each request of the model."""
import glob, json, re, sys
run = sys.argv[1]
base = f"/legion/scratch/tmp/tester/cfinal/run-{run}/"
for path in sorted(glob.glob(base + "tester-*/**/*events.jsonl", recursive=True)):
    rows = [json.loads(line) for line in open(path)]
    mod = [row for row in rows if row.get("operation") == "mod-event"]
    if not mod:
        continue
    start = mod[0]["at"]
    print("==", path[len(base):], len(mod))
    for row in mod:
        kind = row["kind"]
        if kind in ("rows-read", "rows-let-go", "turn-start", "turn-complete", "step", "row-stored", "session-end"):
            words = " / ".join(row.get("words", []))
            words = re.sub(r"DIAGNOSTIC (\d+)", lambda m: "D+" + str(int(m[1]) - start), words)
            extra = " ".join(f"{k}={str(row[k])[:60]}" for k in ("turnId", "stopReason", "uuids", "uuid", "door", "done", "index") if k in row)
            print(f"  +{row['at'] - start:>7} {kind:14} {extra} {words[:210]}")

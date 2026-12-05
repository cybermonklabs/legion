"""Write step-limits-reading.md for INFRA-7846 from the reading's log and the limits TSV.

python3 make-reading-md.py <read log> <limits tsv> <head sha> > step-limits-reading.md
"""
import collections
import csv
import sys

read_log, tsv, head = sys.argv[1:4]

table = []
started = False
for line in open(read_log):
    if line.startswith("read exit"):
        continue
    if "\t" in line and (line.split("\t")[1] in ("top-level", "called")):
        table.append(line.rstrip("\n").split("\t"))
import re
last_progress = [line for line in open(read_log) if re.search(r"runs read [\d,]+ of", line)][-1].strip()
definitions = [line for line in open(read_log) if line.startswith("definitions:")][-1].strip()

notes = collections.defaultdict(list)
rows = []
with open(tsv) as f:
    header = None
    for line in f:
        line = line.rstrip("\n")
        if line.startswith("#"):
            kind = line[2:].split(":", 1)[0] if ":" in line else line[2:]
            notes[kind].append(line)
            continue
        if header is None:
            header = line.split("\t")
            continue
        rows.append(dict(zip(header, line.split("\t"))))

out = []
w = out.append
w("# The step limits reading of INFRA-7846")
w("")
w("T0 is 2026-12-04T17:00:00Z; the window is the 7 days before it. "
  "cybermonklabs/legion#7157 writes every limit below from it; `.github/ci-notes/step-limits.md` says the rule.")
w("")
w("## Commands")
w("")
w("```")
w('python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z"')
w('python3 .github/scripts/step-limits.py read --end 2026-12-04T17:00:00Z --days 30 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" --files ci-caches.yaml')
w('python3 .github/scripts/step-limits.py limits --end 2026-12-04T17:00:00Z --days 7 --cache "$TMPDIR/step-limits-2026-12-04T17:00:00Z" --cache-30 "$TMPDIR/step-limits-2026-12-04T17:00:00Z-30d" > "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"')
w('python3 .github/scripts/step-limits.py check --limits "$TMPDIR/step-limits-2026-12-04T17:00:00Z.tsv"')
w("```")
w("")
w("The 7-day read ran from the tree of 387918ad, then again at the head for the merge commits of the pull request runs.")
w("")
w(f"The limits were written at `{head}`. The read's last progress line: `{last_progress}`. Its files: `{definitions}`.")
w("")
w("## The runs read, by workflow")
w("")
w("| File | Role | Listed | Skipped | Kept | Read | Gone | Check runs | Steps | Status |")
w("| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |")
for r in table:
    w("| " + " | ".join(("none" if c == "-" else c).replace("|", "\\|") for c in r) + " |")
w("")
w("## Counts")
w("")
for kind in ("rows", "joined", "unmatched records", "unresolved jobs", "runs refused, their referenced workflows naming two commits"):
    for k, v in notes.items():
        if k.startswith(kind):
            for line in v:
                w(f"- `{line[2:]}`")
w(f"- `log dropped` notes: {len(notes.get('log dropped', []))} (a continue-on-error sample whose job log shows a failure is no successful run)")
w("")
for title, kind in (("Each frozen install's B", "frozen-bun B"),
                    ("Named steps", "named")):
    w(f"## {title}")
    w("")
    for k, v in sorted(notes.items()):
        if k == kind or (kind == "named" and k.startswith("named ")):
            for line in v:
                w(f"- {line[2:]}")
    w("")
w("## Unmatched and unresolved records, and steps with no head step")
w("")
for kind in ("unmatched", "unresolved", "no head step", "log unknown"):
    v = notes.get(kind, [])
    w(f"### {kind} ({len(v)})")
    w("")
    for line in v:
        w(f"- {line[2:]}")
    w("")
w("## Every step and its limit")
w("")
cols = ["limit_minutes", "workflow", "job", "step", "display_name", "rule", "fallback", "samples",
        "longest_seconds", "longest_run", "longest_job", "job_limit", "frozen_bun_b", "arithmetic"]
w("One row per step, tab-separated, from the TSV `limits` wrote (its `# log dropped` notes left out).")
w("")
w("```tsv")
w("\t".join(cols))
for r in rows:
    w("\t".join(str(r.get(c, "")).replace(".github/workflows/", "") for c in cols))
w("```")
print("\n".join(out))

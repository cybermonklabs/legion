#!/usr/bin/env python3
"""assemble.py <work dir> <out.json>: the browser-cover pod's last step, which pod.sh runs.

Joins js-map.ts's rows with each row's Go coverage buckets (<bucket dir>.files, one Go file per
line, from `go tool covdata textfmt`), the start-up and exit buckets of each instrumented server,
the static reads (go list, closure, the --list rows) and the suite's own records, into one JSON
document that indexes every path through one table."""
import json
import os
import sys
from collections import defaultdict

work, out_path = sys.argv[1], sys.argv[2]
files: dict[str, int] = {}


def idx(path: str) -> int:
    if path not in files:
        files[path] = len(files)
    return files[path]


def read_files(path: str) -> list[int]:
    if not os.path.exists(path):
        return []
    with open(path) as f:
        return sorted({idx(line.strip()) for line in f if line.strip()})


js = json.load(open(os.path.join(work, "js-map.json")))
js_table = js["files"]

# Go buckets: <cover>/c/<proc>-<pid>/<bucket>.files, the bucket a flush named.
cover = os.path.join(work, "gocover")
go_buckets: dict[str, dict[str, list[int]]] = defaultdict(dict)  # bucket name -> proc -> files
startup: dict[str, list[int]] = {}
procs = sorted(os.listdir(os.path.join(cover, "c"))) if os.path.isdir(os.path.join(cover, "c")) else []
for proc in procs:
    pdir = os.path.join(cover, "c", proc)
    for entry in os.listdir(pdir):
        if not entry.endswith(".files"):
            continue
        name = entry[: -len(".files")]
        listed = read_files(os.path.join(pdir, entry))
        if name == "_startup":
            startup[proc] = listed
        else:
            go_buckets[name][proc] = listed

# Exit buckets: what the runtime wrote at a process's exit (GOCOVERDIR), one directory per pid.
exits = []
exit_dir = os.path.join(work, "goexit-split")
if os.path.isdir(exit_dir):
    for entry in sorted(os.listdir(exit_dir)):
        if entry.endswith(".files"):
            pid = entry[: -len(".files")]
            ident = ""
            ident_path = os.path.join(cover, "id", pid)
            if os.path.exists(ident_path):
                ident = open(ident_path).read().strip()
            flushed = any(p.endswith(f"-{pid}") for p in procs)
            exits.append({"pid": pid, "id": ident, "flushed": flushed,
                          "files": read_files(os.path.join(exit_dir, entry))})

rows = []
for row in js["rows"]:
    key = row["key"]
    # The row's pre and row buckets, read together by one covdata call (pod.sh).
    both = go_buckets.get(f"both~{key}", {})
    rows.append({
        "key": key,
        "id": row.get("id"),
        "retry": row.get("retry"),
        "file": row.get("file"),
        "project": row.get("project"),
        "title": row.get("title"),
        "status": row.get("status"),
        "worker": row.get("worker"),
        "started": row.get("started"),
        "ended": row.get("ended"),
        "js": sorted({idx(js_table[i]) for i in row.get("jsFiles", [])}),
        "chunks": row.get("loadedChunks", []),
        "css": row.get("css", []),
        "goPre": [],
        "goRow": sorted({i for listed in both.values() for i in listed}),
        "goProcs": sorted(both),
        "goFlush": row.get("go"),
        "errors": row.get("errors", []),
        "jsMisses": row.get("jsMisses", [])[:5],
    })

static = {}
for name in ("closure.json", "list.json"):
    path = os.path.join(work, name)
    if os.path.exists(path):
        static[name[:-5]] = json.load(open(path))
golist = {}
gdir = os.path.join(work, "golist")
if os.path.isdir(gdir):
    for entry in sorted(os.listdir(gdir)):
        packages = []
        for line in open(os.path.join(gdir, entry)):
            parts = line.rstrip("\n").split("|")
            if len(parts) >= 2 and parts[0]:
                packages.append({"dir": parts[0], "files": [f for f in ",".join(parts[1:]).split(",") if f]})
        golist[entry] = packages

meta = json.load(open(os.path.join(work, "meta.json")))
document = {
    "meta": meta,
    "files": None,
    "rows": rows,
    "startup": startup,
    "exits": exits,
    "chunks": {name: sorted({idx(js_table[i]) for i in listed}) for name, listed in js["chunks"].items()},
    "jsUnmatched": js["unmatched"],
    "jsMismatched": js["mismatched"],
    "distFiles": js["distFiles"],
    "golist": golist,
    **static,
}
document["files"] = [path for path, _ in sorted(files.items(), key=lambda kv: kv[1])]
with open(out_path, "w") as f:
    json.dump(document, f, separators=(",", ":"))
print(f"assemble: {len(rows)} rows, {len(files)} paths, {len(procs)} instrumented processes, "
      f"{len(startup)} start-ups, {len(exits)} exit buckets, "
      f"{sum(1 for r in rows if r['goRow'])} rows with Go coverage")

#!/usr/bin/env python3
"""Fixture GitHub for shard-owed.test.sh, behind the real gh_read retry ladder.

Like gh-read-stand-in.py, it records calls and reads each response from case-owned files. It
implements gh's pagination and --jq, rather than answering the already-filtered result, and
serves actual zip bytes for the artifact-id route. No request can reach the network.

The routes, each read from the case's directory ($CASE):
  repos/<o>/<r>/actions/runs/<run>/attempts/<n>/jobs     jobs.jsonl
  repos/<o>/<r>/actions/runs/<run>/artifacts             artifacts.jsonl for this run (41), the
                                                         run the cases run in; artifacts-<run>.jsonl
                                                         for another run of a replacement's family
  repos/<o>/<r>/actions/runs/<run>                       run-<run>.json, another run's object
  repos/<o>/<r>/actions/workflows/ci.yaml/runs           runs.jsonl, keeping only the runs whose
                                                         event, head_branch and head_sha equal the
                                                         call's event, branch and head_sha fields
  repos/<o>/<r>/actions/artifacts/<id>/zip               a zip of uploads/<id>
A list's page size is its per_page, in the route's query or a -f field. A file that is absent is
GitHub's 404, and refuse-jobs or refuse-artifacts in the case's directory a 502 of that list.
A file lag in the case's directory holds one `<name> <read> <run>` a line: run <run>'s artifacts
list leaves the artifact <name> out until this run's artifacts list has been read <read> times,
counted over the case's reads of this run's list in gh.calls, the read being answered included,
as a list that lags a finished upload does. This run's reads are the clock for every run's list,
so a family's list read after this run's read <read> holds the artifact, and one read before not.
"""
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import zipfile

case = Path(os.environ["CASE"])
args = sys.argv[1:]
route = next((arg for arg in args if arg.startswith("repos/") or arg == "rate_limit"), "")
fields = dict(args[i + 1].partition("=")[::2] for i, arg in enumerate(args) if arg in ("-f", "-F"))
with (case / "gh.calls").open("a") as log:
    log.write(" ".join(args) + "\n")
if route == "rate_limit":
    print(0)
    sys.exit(0)


def not_found(what):
    print(f"gh: {what} (HTTP 404)", file=sys.stderr)
    sys.exit(1)


if "/actions/artifacts/" in route:
    artifact_id = route.split("/")[-2]
    source = case / "uploads" / artifact_id
    if not source.is_dir():
        not_found(f"cannot read artifact {artifact_id}")
    archive = io.BytesIO()
    with zipfile.ZipFile(archive, "w") as zipped:
        for path in sorted(source.rglob("*")):
            relative = str(path.relative_to(source))
            if path.is_dir():
                zipped.writestr(relative + "/", "")
            else:
                zipped.write(path, relative)
    sys.stdout.buffer.write(archive.getvalue())
    sys.exit(0)
path = route.partition("?")[0]
run = re.fullmatch(r"repos/[^/]+/[^/]+/actions/runs/(\d+)", path)
if run:
    source = case / f"run-{run.group(1)}.json"
    if not source.is_file():
        not_found(f"no run {run.group(1)}")
    print(source.read_text().strip())
    sys.exit(0)
filters = {}
hidden = set()
if "/jobs" in path:
    if "/attempts/" not in path:
        raise RuntimeError(f"not this attempt's jobs endpoint: {route}")
    field, source = "jobs", case / "jobs.jsonl"
elif path.endswith("/artifacts"):
    owner = path.split("/")[-2]
    field = "artifacts"
    source = case / ("artifacts.jsonl" if owner == "41" else f"artifacts-{owner}.jsonl")
    lag = case / "lag"
    if lag.is_file():
        reads = sum(any(word.partition("?")[0].endswith("/actions/runs/41/artifacts") for word in line.split())
                    for line in (case / "gh.calls").read_text().splitlines())
        for name, first, lagged_run in (line.split() for line in lag.read_text().splitlines()):
            if lagged_run == owner and reads < int(first):
                hidden.add(name)
elif path.endswith("/actions/workflows/ci.yaml/runs"):
    field, source = "workflow_runs", case / "runs.jsonl"
    filters = {key: fields[name] for name, key in (("event", "event"), ("branch", "head_branch"), ("head_sha", "head_sha")) if name in fields}
else:
    raise RuntimeError(f"unexpected gh call: {args}")
if fields and "GET" not in args:
    raise RuntimeError(f"a call with -f fields and no -X GET is sent as a POST: {args}")
if (case / f"refuse-{field}").exists():
    print("gh: Server Error (HTTP 502)", file=sys.stderr)
    sys.exit(1)
if not source.is_file():
    not_found(f"no {source.name}")
items = [json.loads(line) for line in source.read_text().splitlines()]
items = [item for item in items if all(item.get(key) == value for key, value in filters.items())
         and item.get("name") not in hidden]
per_page = int(fields["per_page"] if "per_page" in fields else route.split("per_page=")[1].split("&")[0])
pages = [items[start:start + per_page] for start in range(0, len(items), per_page)] or [[]]
if "--paginate" not in args:
    pages = pages[:1]
query = args[args.index("--jq") + 1] if "--jq" in args else "."
for page in pages:
    subprocess.run(
        ["jq", "-c", query],
        input=json.dumps({"total_count": len(items), field: page}).encode(),
        check=True,
    )

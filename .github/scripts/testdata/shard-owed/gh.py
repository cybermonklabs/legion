#!/usr/bin/env python3
"""Fixture GitHub for shard-owed.test.sh, behind the real gh_read retry ladder.

Like gh-read-stand-in.py, it records calls and reads each response from case-owned files. It
implements gh's pagination and --jq, rather than answering the already-filtered result, and
serves actual zip bytes for the artifact-id route. No request can reach the network.
"""
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import zipfile

case = Path(os.environ["CASE"])
args = sys.argv[1:]
route = next((arg for arg in args if arg.startswith("repos/") or arg == "rate_limit"), "")
with (case / "gh.calls").open("a") as log:
    log.write(" ".join(args) + "\n")
if route == "rate_limit":
    print(0)
    sys.exit(0)
if "/actions/artifacts/" in route:
    artifact_id = route.split("/")[-2]
    source = case / "uploads" / artifact_id
    if not source.is_dir():
        print(f"gh: cannot read artifact {artifact_id} (HTTP 404)", file=sys.stderr)
        sys.exit(1)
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
if "/jobs?" in route:
    if "/attempts/" not in route:
        raise RuntimeError(f"not this attempt's jobs endpoint: {route}")
    field = "jobs"
elif "/artifacts?" in route:
    field = "artifacts"
else:
    raise RuntimeError(f"unexpected gh call: {args}")
if (case / f"refuse-{field}").exists():
    print("gh: Server Error (HTTP 502)", file=sys.stderr)
    sys.exit(1)
items = [json.loads(line) for line in (case / f"{field}.jsonl").read_text().splitlines()]
per_page = int(route.split("per_page=")[1].split("&")[0])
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

#!/usr/bin/env python3
"""Find the latest cached CI group of the requested Git tree."""

import argparse
import json
import shutil
import subprocess
import sys
from datetime import datetime, timedelta, timezone
from pathlib import Path


def candidates(rows, tree):
    return sorted(
        (row for row in rows
         if row.get("conclusion") == "success"
         and (row.get("head_commit") or {}).get("tree_id") == tree
         and (row.get("event") == "merge_group"
              or row.get("event") == "workflow_dispatch"
              and (row.get("head_branch") or "").startswith("force-march/"))),
        key=lambda row: row["created_at"], reverse=True,
    )


def gh(*args):
    result = subprocess.run(["gh", *args], text=True, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, check=False, timeout=120)
    if result.returncode:
        raise RuntimeError(f"gh {args[0]} exited {result.returncode}: {result.stderr.strip()}")
    return result.stdout


def find(repository, tree, exclude, output):
    output.mkdir(parents=True, exist_ok=True)
    end = datetime.now(timezone.utc).replace(microsecond=0)
    oldest = end - timedelta(days=7)
    refused = []
    while end > oldest:
        start = max(oldest, end - timedelta(hours=6))
        span = f"{start.isoformat().replace('+00:00', 'Z')}..{end.isoformat().replace('+00:00', 'Z')}"
        rows = []
        truncated = False
        for event in ("merge_group", "workflow_dispatch"):
            raw = gh("api", "--paginate", "--slurp", "-X", "GET",
                     f"repos/{repository}/actions/workflows/ci.yaml/runs", "-f", f"event={event}",
                     "-f", "status=success", "-f", f"created={span}", "-f", "per_page=100")
            pages = json.loads(raw)
            if not isinstance(pages, list) or not pages:
                raise ValueError(f"{event}: the runs API returned no page")
            batch = [row for page in pages for row in page["workflow_runs"]]
            truncated = truncated or pages[0]["total_count"] > len(batch)
            rows.extend(batch)
        for row in candidates(rows, tree):
            run = str(row["id"])
            if run == exclude:
                continue
            directory = output / run
            directory.mkdir(parents=True, exist_ok=True)
            try:
                gh("run", "download", run, "--repo", repository, "--name", "ci-targets", "--dir", str(directory))
                selection = json.loads((directory / "selection.json").read_text())
                mode = (directory / "fresh-mode").read_text().strip()
                if (selection.get("complete") is not True or selection.get("route") != "group"
                        or selection.get("run_id") != run or selection.get("head_sha") != row.get("head_sha")
                        or mode != "false"):
                    raise ValueError("not a complete cached group selection")
            except (OSError, ValueError, KeyError, RuntimeError, json.JSONDecodeError) as error:
                refused.append(f"{run}: {error}")
                continue
            shutil.copyfile(directory / "selection.json", output / "selection.json")
            shutil.copyfile(directory / "fresh-mode", output / "fresh-mode")
            return run
        if truncated:
            raise ValueError(f"run listing for {span} was truncated; cannot identify the latest cached group")
        end = start
    detail = "; ".join(refused)
    raise ValueError(f"no complete cached group of tree {tree} in the last seven days" + (f": {detail}" if detail else ""))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--repository", required=True)
    parser.add_argument("--tree", required=True)
    parser.add_argument("--exclude", required=True)
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    try:
        print(find(args.repository, args.tree, args.exclude, args.output))
        return 0
    except (OSError, ValueError, KeyError, TypeError, RuntimeError, subprocess.TimeoutExpired) as error:
        print(f"::error::UNKNOWN: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())

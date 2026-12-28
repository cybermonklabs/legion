"""Ask GitHub whether each commit is durably on cybermonklabs/legion.

Usage: gh_commits.py IN (one sha per line, or TSV with sha in column 3) OUT_JSONL
For each commit:
  exists: GET repos/{repo}/commits/{sha} succeeds
  prs: GET repos/{repo}/commits/{sha}/pulls (number, state, merged_at, head sha)
  durable_via: first PR whose head (refs/pull/N/head) contains the commit, by
               GET compare/{sha}...{head}: status identical or ahead.
"""
import json
import subprocess
import sys
from concurrent.futures import ThreadPoolExecutor

REPO = "cybermonklabs/legion"


def gh(path):
    r = subprocess.run(["gh", "api", path], capture_output=True, text=True, timeout=120)
    if r.returncode != 0:
        return None, (r.stderr or r.stdout).strip()[:200]
    return json.loads(r.stdout), ""


def one(sha):
    rec = {"sha": sha}
    c, err = gh(f"repos/{REPO}/commits/{sha}")
    rec["exists"] = c is not None
    if c is None:
        rec["exists_error"] = err
        # Only GitHub's "No commit found" answer means absent; anything else is UNKNOWN.
        rec["verdict"] = "ABSENT" if "No commit found" in err else "UNKNOWN"
        return rec
    rec["message"] = c["commit"]["message"].splitlines()[0][:120]
    rec["date"] = c["commit"]["committer"]["date"]
    prs, err = gh(f"repos/{REPO}/commits/{sha}/pulls?per_page=20")
    rec["prs"] = [{"number": p["number"], "state": p["state"], "merged_at": p.get("merged_at"),
                   "head": p["head"]["sha"], "ref": p["head"]["ref"]} for p in (prs or [])]
    if prs is None:
        rec["prs_error"] = err
    for p in rec["prs"]:
        if p["head"] == sha:
            rec["durable_via"] = f"PR #{p['number']} head"
            break
        cmp, err = gh(f"repos/{REPO}/compare/{sha}...{p['head']}")
        if cmp and cmp.get("status") in ("identical", "ahead"):
            rec["durable_via"] = f"PR #{p['number']} head {p['head'][:12]} contains it"
            break
    if "durable_via" in rec:
        rec["verdict"] = "DURABLE"
    elif prs is None:
        rec["verdict"] = "UNKNOWN"
    else:
        rec["verdict"] = "EXISTS_NOT_IN_PR_HEAD"
    return rec


def main():
    shas = []
    for line in open(sys.argv[1]):
        parts = line.rstrip("\n").split("\t")
        s = parts[2] if len(parts) >= 3 else parts[0]
        if s and s not in shas:
            shas.append(s)
    with ThreadPoolExecutor(max_workers=4) as ex, open(sys.argv[2], "w") as f:
        for rec in ex.map(one, shas):
            f.write(json.dumps(rec) + "\n")
    print(f"checked {len(shas)}")


if __name__ == "__main__":
    main()

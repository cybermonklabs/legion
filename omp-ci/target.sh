#!/usr/bin/env bash
# Reads the target file, which names the cybermonklabs/bun commit a run builds and the mode it builds it in, and checks
# that a checkout is that commit.
#
#   target.sh read <file>             check <file>, then print its fields as KEY=VALUE lines
#   target.sh check <tree> <commit>   print the commit <tree> has checked out, and fail unless it is <commit>
#
# <file> is omp-ci/target.json: one JSON object, no key given twice and no key but these.
#
#   mode     stub, member or port
#   commit   the cybermonklabs/bun commit, 40 lowercase hex digits; in stub mode BUN-REL's
#            (a7733435cf40429e3b35c36072769df2052b80f1) and no other
#   job      member mode only, on the builds Job route, and never on BUN-REL's commit: the Job that built linux-x64
#            and the public asset it left
#            {"name": <Job name>, "uid": <Job uid>, "scripts_commit": <legion commit whose scripts the Job ran>,
#             "asset": {"name": "bun-linux-x64.zip",
#                       "url": "https://github.com/cybermonklabs/bun/releases/download/omp-bun-1.4.5-<commit's first 12
#                               hex>/bun-linux-x64.zip",
#                       "sha256": <64 lowercase hex digits>}}
#
# `read` prints OMP_MODE, OMP_TREE_SHA and OMP_BUN_REL (BUN-REL's commit, which publish.sh takes from here), and with a
# job OMP_JOB_NAME, OMP_JOB_UID, OMP_JOB_SCRIPTS_SHA, OMP_ASSET_NAME, OMP_ASSET_URL and OMP_ASSET_SHA256; it prints
# nothing unless the whole file is valid.
set -euo pipefail

die() {
  echo "target.sh: $*" >&2
  exit 1
}

read_target() {
  python3 - "$1" <<'EOF'
import json
import re
import sys

BUN_REL = "a7733435cf40429e3b35c36072769df2052b80f1"
path = sys.argv[1]


def fail(message):
    sys.exit(f"target.sh: {path}: {message}")


def unique(pairs):
    seen = {}
    for key, value in pairs:
        if key in seen:
            fail(f"gives {key} twice")
        seen[key] = value
    return seen


def keys(value, where, wanted, optional=()):
    if not isinstance(value, dict):
        fail(f"{where} is not an object")
    missing = [k for k in wanted if k not in value]
    if missing:
        fail(f"{where} has no {', '.join(missing)}")
    extra = sorted(set(value) - set(wanted) - set(optional))
    if extra:
        fail(f"{where} has keys no target file holds: {', '.join(extra)}")


def matches(value, where, pattern):
    if not isinstance(value, str) or not re.fullmatch(pattern, value):
        fail(f"{where} is not {pattern}: {json.dumps(value)}")
    return value


try:
    with open(path, encoding="utf-8") as f:
        target = json.load(f, object_pairs_hook=unique)
except FileNotFoundError:
    fail("no such file")
except (UnicodeDecodeError, json.JSONDecodeError) as error:
    fail(f"is not JSON: {error}")

keys(target, "the target", ["mode", "commit"], ["job"])
mode = target["mode"]
if mode not in ("stub", "member", "port"):
    fail(f"mode is stub, member or port, not {json.dumps(mode)}")
commit = matches(target["commit"], "commit", r"[0-9a-f]{40}")
if mode == "stub" and commit != BUN_REL:
    fail(f"a stub target names BUN-REL's commit {BUN_REL} and no other, not {commit}")
lines = [f"OMP_MODE={mode}", f"OMP_TREE_SHA={commit}", f"OMP_BUN_REL={BUN_REL}"]
if "job" in target:
    if mode != "member":
        fail(f"only a member target has a job, not a {mode} target")
    if commit == BUN_REL:
        fail(f"a builds Job builds a member's commit, not BUN-REL's own commit {BUN_REL}")
    job = target["job"]
    keys(job, "job", ["name", "uid", "scripts_commit", "asset"])
    keys(job["asset"], "job.asset", ["name", "url", "sha256"])
    asset = job["asset"]
    if asset["name"] != "bun-linux-x64.zip":
        fail(f"job.asset.name is bun-linux-x64.zip, not {json.dumps(asset['name'])}")
    url = f"https://github.com/cybermonklabs/bun/releases/download/omp-bun-1.4.5-{commit[:12]}/bun-linux-x64.zip"
    if asset["url"] != url:
        fail(f"job.asset.url is {url}, not {json.dumps(asset['url'])}")
    lines += [
        f"OMP_JOB_NAME={matches(job['name'], 'job.name', r'[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?')}",
        f"OMP_JOB_UID={matches(job['uid'], 'job.uid', r'[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}')}",
        f"OMP_JOB_SCRIPTS_SHA={matches(job['scripts_commit'], 'job.scripts_commit', r'[0-9a-f]{40}')}",
        f"OMP_ASSET_NAME={asset['name']}",
        f"OMP_ASSET_URL={url}",
        f"OMP_ASSET_SHA256={matches(asset['sha256'], 'job.asset.sha256', r'[0-9a-f]{64}')}",
    ]
print("\n".join(lines))
EOF
}

check_tree() {
  local tree=$1 commit=$2 head
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || die "not a commit: $commit"
  head=$(git -C "$tree" rev-parse HEAD) || die "$tree has no commit checked out"
  echo "$tree is at $head"
  [ "$head" = "$commit" ] || die "$tree is at $head, not the target's commit $commit"
}

case "${1:-}" in
  read)
    [ $# -eq 2 ] || die "usage: target.sh read <file>"
    read_target "$2"
    ;;
  check)
    [ $# -eq 3 ] || die "usage: target.sh check <tree> <commit>"
    check_tree "$2" "$3"
    ;;
  *) die "usage: target.sh read <file> | check <tree> <commit>" ;;
esac

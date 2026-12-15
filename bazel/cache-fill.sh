#!/usr/bin/env bash
# The fill of the shared Bazel repository cache that each job of .github/workflows/ci.yaml restores
# through .github/actions/setup-bazel: on a push to main, .github/workflows/ci-caches.yaml fills one
# repository cache per OS and architecture (bazel-repository). Merge groups and pull requests
# restore it and save nothing. Builds and test results are the remote cache's
# (.github/ci-notes/ci-caches.md#the-remote-cache): this fill executes no build action and no test.
#
#   platforms
#       Prints, as one JSON array, one {os, arch, runner, repo_contents} entry per distinct (OS,
#       architecture) on which any job restores the shared repository cache: each sub-job that sets
#       Bazel up with its cache restore enabled (configured populations read from
#       .github/ci/configurations.json with their unchanged executor setup/cache shapes), and
#       ci.yaml's `changes` job. Each entry carries the OS and the architecture that runner gives
#       the restore's key (runner.os, runner.arch): Linux, and ARM64 for a label ending in -arm, X64
#       otherwise; ci-caches.yaml checks its runner agrees before it fills. repo_contents is true
#       where one of those sub-jobs also sets setup-bazel's repo-contents to 'true', so the fill
#       saves a repo contents entry only for a platform some job restores it on. A label of another
#       shape stops it. Used as the matrix of ci-caches.yaml's bazel-repository job.
#
#   repository <os> <arch>
#       Fills the shared repository cache for that OS and architecture: runs `bazel build
#       --config=ci --keep_going --nobuild //...` (covering lint's graph queries and every
#       non-manual target under the default configuration), then, on the platform ci.yaml's changes
#       job runs on, `bazel mod graph --output=json`, the module graph that job's bazel-diff reads,
#       whose module archives no --nobuild analysis fetches, and `--nobuild` for every distinct
#       --config=<x> set used by jobs on that platform (over the union of their units' patterns,
#       covering manual targets and tag-gated dependencies), executing zero build actions. Any
#       failure exits 1, so the workflow saves nothing and keeps main's last good entry. It empties
#       the repo contents cache (REPO_CONTENTS_CACHE, which setup-bazel's home rc names when the
#       job asks for it) before the first fetch, so that entry saves the repositories this fill
#       fetched and no other, and afterwards keeps only the downloads (content_addressable/ of the
#       repository cache) read or written by this run (newer than the moment this verb started).
#       It prints both caches' sizes (to $GITHUB_STEP_SUMMARY too where it is set).
#       Env: REPOSITORY_CACHE and REPO_CONTENTS_CACHE, the directories setup-bazel gave the job's
#       Bazel.
#
# BAZEL names the Bazel command (default: bazel). Run from the root of the checkout.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
bazel=${BAZEL:-bazel}

case "${1:-}" in
  platforms)
    [ "$#" -eq 1 ] || { echo "usage: bazel/cache-fill.sh platforms" >&2; exit 2; }
    first=$(python3 -c 'import yaml; print(yaml.safe_load(open(".github/workflows/ci.yaml"))["jobs"]["changes"]["runs-on"])')
    python3 "$script_dir/bazel_patterns.py" inventory | jq -c --arg first "$first" '
      [to_entries[] | .key as $job | .value[] | .runs[] | select(.setup_bazel and .restore_cache)
        | {job: $job, runner: .runs_on, repo_contents: (.repo_contents // false)}]
      + [{job: "changes", runner: $first, repo_contents: false}]
      | map(if (.runner | test("^ubuntu-[0-9.]+(-arm)?$")) then
              {os: "Linux", arch: (if (.runner | endswith("-arm")) then "ARM64" else "X64" end), runner: .runner, repo_contents: .repo_contents}
            else error("\(.job) runs Bazel on \(.runner), a runner label whose OS and architecture bazel/cache-fill.sh does not know")
            end)
      | group_by([.os, .arch])
      | map((sort_by(.runner)[0] | {os, arch, runner}) + {repo_contents: any(.[]; .repo_contents)})'
    ;;
  repository)
    [ "$#" -eq 3 ] || { echo "usage: bazel/cache-fill.sh repository <os> <arch>" >&2; exit 2; }
    os=$2
    arch=$3
    : "${REPOSITORY_CACHE:?REPOSITORY_CACHE names the repository cache setup-bazel restored}"
    : "${REPO_CONTENTS_CACHE:?REPO_CONTENTS_CACHE names the repo contents cache setup-bazel restored}"
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    # A first fill restores nothing, and a build that writes nothing there makes no directory.
    mkdir -p "$REPOSITORY_CACHE"
    # No Bazel server of this job has linked a repository out of the restored contents yet: this
    # verb runs the job's first Bazel command.
    # why: .github/ci-notes/ci-caches.md#the-repo-contents-cache
    rm -rf -- "$REPO_CONTENTS_CACHE"
    # The moment the fill starts: every entry older than it after the fetches is one they never read.
    touch "$work/stamp"
    failed=0
    # fetch_batch <name> <bazel build argument...>: one --nobuild analysis, counted when it fails.
    fetch_batch() {
      local name=$1
      shift
      echo "::group::cache-fill: repository ($os/$arch): $name: bazel build --nobuild $*"
      if ! "$bazel" build --config=ci --keep_going --nobuild "$@"; then
        echo "::error::cache-fill: repository ($os/$arch): $name: bazel build --nobuild $* failed"
        failed=1
      fi
      echo "::endgroup::"
    }
    first=$(python3 -c 'import yaml; print(yaml.safe_load(open(".github/workflows/ci.yaml"))["jobs"]["changes"]["runs-on"])')
    python3 "$script_dir/bazel_patterns.py" inventory > "$work/units.json"
    python3 - "$work/units.json" "$first" "$os" "$arch" "$work/fetches.jsonl" "$work/has-changes" <<'PY'
import json
import re
import sys
from collections import defaultdict

units_path, first_runner, want_os, want_arch, out_path, changes_path = sys.argv[1:7]
runner_re = re.compile(r"^ubuntu-[0-9.]+(-arm)?$")

def platform_of(runner, label):
    if not runner_re.match(runner):
        sys.stderr.write(
            f"::error::cache-fill: {label} runs Bazel on {runner}, a runner label whose OS and architecture bazel/cache-fill.sh does not know\n"
        )
        sys.exit(1)
    return ("Linux", "ARM64" if runner.endswith("-arm") else "X64")

units_by_job = json.load(open(units_path))
has_changes = platform_of(first_runner, "changes") == (want_os, want_arch)
with open(changes_path, "w") as out:
    out.write("true\n" if has_changes else "false\n")
groups = defaultdict(list)
seen = set()
for job, jmap in sorted(units_by_job.items()):
    for unit, entry in sorted(jmap.items()):
        patterns = list(entry["patterns"])
        for run in entry["runs"]:
            if not run["setup_bazel"] or not run["restore_cache"]:
                continue
            if platform_of(run["runs_on"], job) != (want_os, want_arch):
                continue
            if not run["steps"]:
                key = ((), tuple(patterns))
                if key not in seen:
                    seen.add(key)
                    groups[()].append((f"{job}/{unit}", patterns))
            else:
                for step in run["steps"]:
                    configs = tuple(sorted(f for f in step["flags"] if f.startswith("--config=")))
                    key = (configs, tuple(patterns))
                    if key not in seen:
                        seen.add(key)
                        groups[configs].append((f"{job}/{unit}", patterns))

if not has_changes and not groups:
    sys.stderr.write(
        f"::error::cache-fill: no job restores Bazel caches on {want_os}/{want_arch}, so there is nothing to fill\n"
    )
    sys.exit(1)

batches = []
for configs, items in sorted(groups.items()):
    base_name = ",".join(c.removeprefix("--config=") for c in configs) or "default"
    neg = [(u, p) for u, p in items if any(x.startswith("-") for x in p)]
    pos = [(u, p) for u, p in items if not any(x.startswith("-") for x in p)]
    pos_pats = list(dict.fromkeys(x for _, p in pos for x in p))
    lead, rest = neg[:1], neg[1:]
    lead_pats = [x for _, p in lead for x in p] + pos_pats
    idx = 0
    if lead or pos:
        idx += 1
        batches.append({"name": base_name, "configs": list(configs), "patterns": lead_pats})
    for _, p in rest:
        idx += 1
        batches.append({"name": f"{base_name}#{idx}", "configs": list(configs), "patterns": p})

with open(out_path, "w") as out:
    for batch in batches:
        out.write(json.dumps(batch) + "\n")
PY
    fetch_batch graph //...
    # The module graph bazel-diff reads in the `changes` job (`bazel mod graph --output=json`), on
    # the platform that job runs on alone: it fetches module archives the analysis above never
    # needs, such as rules_jvm_external's, so without them in the cache every pull request's
    # selection downloads them from GitHub and fails while GitHub's release downloads do.
    if [ "$(< "$work/has-changes")" = true ]; then
      echo "::group::cache-fill: repository ($os/$arch): module graph: bazel mod graph --output=json"
      if ! "$bazel" mod graph --output=json > /dev/null; then
        echo "::error::cache-fill: repository ($os/$arch): module graph: bazel mod graph --output=json failed"
        failed=1
      fi
      echo "::endgroup::"
    fi
    mapfile -t lines < "$work/fetches.jsonl"
    n=0
    for line in "${lines[@]}"; do
      [ -n "$line" ] || continue
      n=$((n + 1))
      jq -r '.patterns[]' <<<"$line" > "$work/patterns-$n.txt"
      mapfile -t configs < <(jq -r '.configs[]' <<<"$line")
      fetch_batch "$(jq -r .name <<<"$line")" "${configs[@]}" --target_pattern_file="$work/patterns-$n.txt"
    done
    if [ "$failed" != 0 ]; then
      exit 1
    fi
    if [ -d "$REPOSITORY_CACHE/content_addressable" ]; then
      find "$REPOSITORY_CACHE/content_addressable" -mindepth 2 -maxdepth 2 -type d | while IFS= read -r entry; do
        [ "$entry/file" -nt "$work/stamp" ] || rm -rf -- "$entry"
      done
    fi
    contents=$(du -sh "$REPO_CONTENTS_CACHE" 2>/dev/null | cut -f1) || contents=0
    line="cache-fill: repository on $os/$arch: $(du -sh "$REPOSITORY_CACHE" | cut -f1) in $REPOSITORY_CACHE after keeping what this fill used, and ${contents:-0} in the repo contents cache $REPO_CONTENTS_CACHE"
    echo "$line"
    [ -z "${GITHUB_STEP_SUMMARY:-}" ] || echo "$line" >> "$GITHUB_STEP_SUMMARY"
    ;;
  *)
    echo "usage: bazel/cache-fill.sh platforms | repository <os> <arch>" >&2
    exit 2
    ;;
esac

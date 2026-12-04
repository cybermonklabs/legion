#!/usr/bin/env bash
# The fill of the Bazel caches that each job of .github/workflows/ci.yaml restores through
# .github/actions/setup-bazel (dispatch://INFRA-6699's plan, D12): on a push to main,
# .github/workflows/ci-caches.yaml builds, with no test, what each job runs with Bazel on each
# architecture it runs Bazel on, and saves that job's repository cache and disk cache for that
# architecture. Pull requests and merge groups restore them and save nothing. A saved cache holds
# builds and fetches and no test result: this runs no test, and .bazelrc's ci configuration runs
# each reached test again (--nocache_test_results).
#
#   matrix
#       Prints, as one JSON array, each job and runner label where a sub-job sets Bazel up: the
#       units the workflows write (bazel/bazel-select.sh units, the reader the first job's answer
#       uses) with each sub-job's runs-on, and ci.yaml's first job, `changes`, on its own runner.
#       Each entry carries the OS and the architecture that runner gives the restore's key
#       (runner.os, runner.arch): Linux, and ARM64 for a label ending in -arm, X64 otherwise; the
#       fill checks its runner agrees before it builds. A label of another shape stops it.
#
#   build <job> <runner>
#       Builds what the job's sub-jobs on that runner run with Bazel, with --config=ci as their
#       steps run it: each unit a .github/actions/bazel-test step runs (test or build), with each
#       --config=<x> of that step's flags, batched into one `bazel build` per distinct
#       (configs, nobuild) pair; and each unit of a sub-job that sets Bazel up (with cache restore
#       enabled) and runs no such step (a step gate's unit, which its job's queries read) analysed
#       with --nobuild, which fetches the repositories those queries load. The first job analyses
#       //... (bazel-diff's queries and the answer's), and lint builds //:gazelle (its Gazelle
#       diff) and analyses //... (a strict superset of its own --nobuild unit, for
#       check-image-trigger-paths.sh, ci-bazel-jobs.test.sh and bazel/test-inventory.sh).
#       Each build runs with --keep_going, so a failure reports every target that fails; any
#       failure exits 1, and the workflow then saves nothing, so the restore keeps main's last
#       good fill.
#       Then it keeps only what this run's Bazel used: Bazel touches a disk cache entry and a
#       repository cache entry on each read and writes each new one, so every disk cache file,
#       and every repository cache entry whose file, is older than the moment this verb started
#       (after setup-bazel restored the caches) is one no build of the job reads at this head,
#       and is removed. A cache saved so holds the job's working set, not every build since the
#       first fill. It prints each cache's size, to $GITHUB_STEP_SUMMARY too where it is set.
#       Env: REPOSITORY_CACHE and DISK_CACHE, the directories setup-bazel gave the job's Bazel.
#
# BAZEL names the Bazel command (default: bazel). Run from the root of the checkout.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
bazel=${BAZEL:-bazel}

case "${1:-}" in
  matrix)
    [ "$#" -eq 1 ] || { echo "usage: bazel/cache-fill.sh matrix" >&2; exit 2; }
    first=$(python3 -c 'import yaml; print(yaml.safe_load(open(".github/workflows/ci.yaml"))["jobs"]["changes"]["runs-on"])')
    "$script_dir/bazel-select.sh" units | jq -c --arg first "$first" '
      [to_entries[] | .key as $job | .value[] | .runs[] | select(.setup_bazel and .restore_cache != false) | {job: $job, runner: .runs_on}]
      + [{job: "changes", runner: $first}]
      | unique
      | map(if (.runner | test("^ubuntu-[0-9.]+(-arm)?$")) then
              . + {os: "Linux", arch: (if (.runner | endswith("-arm")) then "ARM64" else "X64" end)}
            else error("\(.job) runs Bazel on \(.runner), a runner label whose OS and architecture bazel/cache-fill.sh does not know")
            end)'
    ;;
  build)
    [ "$#" -eq 3 ] || { echo "usage: bazel/cache-fill.sh build <job> <runner>" >&2; exit 2; }
    job=$2
    runner=$3
    : "${REPOSITORY_CACHE:?REPOSITORY_CACHE names the repository cache setup-bazel restored}"
    : "${DISK_CACHE:?DISK_CACHE names the disk cache setup-bazel restored}"
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    # A first fill restores nothing, and a build that writes nothing there makes no directory.
    mkdir -p "$REPOSITORY_CACHE" "$DISK_CACHE"
    # The moment the fill starts: every entry older than it after the builds is one they never read.
    touch "$work/stamp"
    failed=0
    # build <name> <bazel build argument...>: one build, counted when it fails.
    build() {
      local name=$1
      shift
      echo "::group::cache-fill: $job: $name: bazel build $*"
      if ! "$bazel" build --config=ci --keep_going "$@"; then
        echo "::error::cache-fill: $job: $name: bazel build $* failed"
        failed=1
      fi
      echo "::endgroup::"
    }
    if [ "$job" = changes ]; then
      build graph --nobuild //...
    else
      "$script_dir/bazel-select.sh" units > "$work/units.json"
      # Batch units that share identical (configs, nobuild) into one `bazel build`, preserving each
      # unit's exact target set (no unit's `-pattern` subtracts another unit's targets). For lint,
      # skip redundant --nobuild passes with no extra config because `build graph --nobuild //...`
      # below is a strict superset.
      PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir${PYTHONPATH:+:$PYTHONPATH}" BAZEL="$bazel" \
        python3 - "$work/units.json" "$job" "$runner" "$work/builds.jsonl" <<'PY'
import json
import sys
from collections import defaultdict

import bazel_patterns

units_path, job, runner, out_path = sys.argv[1:5]
units_by_job = json.load(open(units_path))
raw_entries = []
seen = set()
for unit, entry in sorted((units_by_job.get(job) or {}).items()):
    patterns = list(entry["patterns"])
    for run in entry["runs"]:
        if run["runs_on"] != runner or not run["setup_bazel"] or not run.get("restore_cache", True):
            continue
        if not run["steps"]:
            key = (unit, (), True, tuple(patterns))
            if key not in seen:
                seen.add(key)
                raw_entries.append((unit, [], True, patterns))
        else:
            for step in run["steps"]:
                configs = sorted(f for f in step["flags"] if f.startswith("--config="))
                key = (unit, tuple(configs), False, tuple(patterns))
                if key not in seen:
                    seen.add(key)
                    raw_entries.append((unit, configs, False, patterns))

if not raw_entries:
    sys.stderr.write(
        f"::error::cache-fill: no sub-job of {job} sets Bazel up on {runner}, so there is nothing to fill\n"
    )
    sys.exit(1)

groups = defaultdict(list)
for unit, configs, nobuild, patterns in raw_entries:
    if job == "lint" and nobuild and not configs:
        continue
    groups[(tuple(configs), nobuild)].append((unit, patterns))

batches = []
for (configs, nobuild), items in sorted(groups.items(), key=lambda kv: (kv[0][1], kv[0][0])):
    neg = [(u, p) for u, p in items if any(x.startswith("-") for x in p)]
    pos = [(u, p) for u, p in items if not any(x.startswith("-") for x in p)]
    pos_pats = list(dict.fromkeys(x for _, p in pos for x in p))
    if len(neg) == 0:
        batches.append({
            "name": ",".join(u for u, _ in pos),
            "configs": list(configs),
            "nobuild": nobuild,
            "patterns": pos_pats,
        })
    elif len(neg) == 1:
        # Bazel evaluates target patterns left-to-right: placing the single unit with `-pattern`s
        # first and positive-only units after it yields the exact union without any subtraction
        # crossing unit boundaries.
        neg_u, neg_p = neg[0]
        batches.append({
            "name": ",".join([neg_u] + [u for u, _ in pos]),
            "configs": list(configs),
            "nobuild": nobuild,
            "patterns": neg_p + pos_pats,
        })
    else:
        # Multiple units with `-pattern`s: resolve each via `bazel query` so one unit's
        # subtraction cannot remove another unit's target; fall back to separate builds on failure.
        resolved = []
        fallback = []
        for u, p in neg:
            try:
                resolved.append((u, bazel_patterns.query(bazel_patterns.expression(p))))
            except bazel_patterns.QueryFailed:
                fallback.append((u, p))
        if not fallback:
            combined = list(dict.fromkeys([t for _, ts in resolved for t in ts] + pos_pats))
            batches.append({
                "name": ",".join([u for u, _ in resolved] + [u for u, _ in pos]),
                "configs": list(configs),
                "nobuild": nobuild,
                "patterns": combined,
            })
        else:
            first_u, first_p = fallback[0]
            lead = list(first_p) + list(dict.fromkeys([t for _, ts in resolved for t in ts] + pos_pats))
            batches.append({
                "name": ",".join([first_u] + [u for u, _ in resolved] + [u for u, _ in pos]),
                "configs": list(configs),
                "nobuild": nobuild,
                "patterns": lead,
            })
            for u, p in fallback[1:]:
                batches.append({
                    "name": u,
                    "configs": list(configs),
                    "nobuild": nobuild,
                    "patterns": p,
                })

with open(out_path, "w") as out:
    for batch in batches:
        out.write(json.dumps(batch) + "\n")
PY
      mapfile -t lines < "$work/builds.jsonl"
      n=0
      for line in "${lines[@]}"; do
        n=$((n + 1))
        jq -r '.patterns[]' <<<"$line" > "$work/patterns-$n.txt"
        mapfile -t configs < <(jq -r '.configs[]' <<<"$line")
        nobuild=()
        [ "$(jq -r .nobuild <<<"$line")" = false ] || nobuild=(--nobuild)
        build "$(jq -r .name <<<"$line")" "${configs[@]}" "${nobuild[@]}" --target_pattern_file="$work/patterns-$n.txt"
      done
      if [ "$job" = lint ]; then
        build gazelle //:gazelle
        build graph --nobuild //...
      fi
    fi
    if [ "$failed" != 0 ]; then
      exit 1
    fi
    find "$DISK_CACHE" -type f ! -newer "$work/stamp" -delete
    find "$REPOSITORY_CACHE" -mindepth 3 -maxdepth 3 -type d | while IFS= read -r entry; do
      [ "$entry/file" -nt "$work/stamp" ] || rm -rf -- "$entry"
    done
    for dir in "$REPOSITORY_CACHE" "$DISK_CACHE"; do
      line="cache-fill: $job on $runner: $(du -sh "$dir" | cut -f1) in $dir after keeping what this build used"
      echo "$line"
      [ -z "${GITHUB_STEP_SUMMARY:-}" ] || echo "$line" >> "$GITHUB_STEP_SUMMARY"
    done
    ;;
  *)
    echo "usage: bazel/cache-fill.sh matrix | build <job> <runner>" >&2
    exit 2
    ;;
esac

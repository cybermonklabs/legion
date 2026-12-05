#!/usr/bin/env bash
# The fill of the Bazel caches that each job of .github/workflows/ci.yaml restores through
# .github/actions/setup-bazel: on a push to main, .github/workflows/ci-caches.yaml fills one shared
# repository cache per OS and architecture (bazel-repository), and builds, with no test, what each
# job runs with Bazel on each architecture it runs Bazel on to save that job's disk cache (bazel).
# Pull requests and merge groups restore them and save nothing. A saved cache holds builds and
# fetches and no test result: this runs no test, and .bazelrc's ci configuration runs each reached
# test again (--nocache_test_results).
#
#   matrix
#       Prints, as one JSON array, each job and runner label where a sub-job sets Bazel up and
#       restores its disk cache (a setup-bazel step with restore-cache: "false" restores none, and
#       ci.yaml's `changes` job restores only the shared repository cache, so neither gets a disk
#       fill): the units the workflows write (bazel/bazel-select.sh units, the reader the first
#       job's answer uses) with each sub-job's runs-on.
#       Each entry carries the OS and the architecture that runner gives the restore's key
#       (runner.os, runner.arch): Linux, and ARM64 for a label ending in -arm, X64 otherwise; the
#       fill checks its runner agrees before it builds. A label of another shape stops it.
#
#   platforms
#       Prints, as one JSON array, one {os, arch, runner} entry per distinct (OS, architecture) on
#       which any job (the units above and ci.yaml's `changes` job) restores the shared repository
#       cache. Used as the matrix of ci-caches.yaml's bazel-repository job.
#
#   repository <os> <arch>
#       Fills the shared repository cache for that OS and architecture: runs `bazel build
#       --config=ci --keep_going --nobuild //...` (covering changes, lint's graph queries and every
#       non-manual target under the default configuration) and `--nobuild` for every distinct
#       --config=<x> set used by jobs on that platform (over the union of their units' patterns,
#       covering manual targets and tag-gated dependencies), executing zero build actions. Any
#       failure exits 1, so the workflow saves nothing and keeps main's last good entry. Then keeps
#       only repository cache entries read or written by this run (newer than the moment this verb
#       started), and, where REPO_CONTENTS_CACHE names one, only the repository contents cache's
#       entries this run read or wrote: Bazel 8.9.0 touches an entry's <uuid>.recorded_inputs file
#       on each fetch that reads it and writes it with the entry. It prints both caches' sizes (to
#       $GITHUB_STEP_SUMMARY too where it is set).
#       Env: REPOSITORY_CACHE, and REPO_CONTENTS_CACHE, the directories setup-bazel gave the job's
#       Bazel (--repository_cache, --repo_contents_cache).
#
#   build <job> <runner>
#       Builds what the job's sub-jobs on that runner run with Bazel, with --config=ci as their
#       steps run it: each unit a .github/actions/bazel-test step runs (test or build), with each
#       --config=<x> of that step's flags, batched into one `bazel build` per distinct
#       (configs, nobuild) pair, except that each unit with a `-pattern` after the first builds
#       alone; and each unit of a sub-job that sets Bazel up (with cache restore
#       enabled) and runs no such step analysed with --nobuild. lint builds //:gazelle (its Gazelle
#       diff) and skips its own --nobuild unit, which writes nothing to the disk cache.
#       Each build runs with --keep_going, so a failure reports every target that fails; any
#       failure exits 1, and the workflow then saves nothing, so the restore keeps main's last
#       good fill.
#       Then it keeps only what this run's Bazel used in the disk cache: Bazel touches a disk cache
#       entry on each read and writes each new one, so every disk cache file older than the moment
#       this verb started (after setup-bazel restored the caches) is one no build of the job reads
#       at this head, and is removed. A cache saved so holds the job's working set, not every build
#       since the first fill. It prints the disk cache's size, to $GITHUB_STEP_SUMMARY too where it
#       is set.
#       Env: DISK_CACHE, the directory setup-bazel gave the job's Bazel.
#
# BAZEL names the Bazel command (default: bazel). Run from the root of the checkout.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
bazel=${BAZEL:-bazel}

case "${1:-}" in
  matrix)
    [ "$#" -eq 1 ] || { echo "usage: bazel/cache-fill.sh matrix" >&2; exit 2; }
    "$script_dir/bazel-select.sh" units | jq -c '
      [to_entries[] | .key as $job | .value[] | .runs[] | select(.setup_bazel and .restore_cache) | {job: $job, runner: .runs_on}]
      | unique
      | map(if (.runner | test("^ubuntu-[0-9.]+(-arm)?$")) then
              . + {os: "Linux", arch: (if (.runner | endswith("-arm")) then "ARM64" else "X64" end)}
            else error("\(.job) runs Bazel on \(.runner), a runner label whose OS and architecture bazel/cache-fill.sh does not know")
            end)'
    ;;
  platforms)
    [ "$#" -eq 1 ] || { echo "usage: bazel/cache-fill.sh platforms" >&2; exit 2; }
    first=$(python3 -c 'import yaml; print(yaml.safe_load(open(".github/workflows/ci.yaml"))["jobs"]["changes"]["runs-on"])')
    "$script_dir/bazel-select.sh" units | jq -c --arg first "$first" '
      [to_entries[] | .key as $job | .value[] | .runs[] | select(.setup_bazel and .restore_cache) | {job: $job, runner: .runs_on}]
      + [{job: "changes", runner: $first}]
      | map(if (.runner | test("^ubuntu-[0-9.]+(-arm)?$")) then
              {os: "Linux", arch: (if (.runner | endswith("-arm")) then "ARM64" else "X64" end), runner: .runner}
            else error("\(.job) runs Bazel on \(.runner), a runner label whose OS and architecture bazel/cache-fill.sh does not know")
            end)
      | group_by([.os, .arch])
      | map(sort_by(.runner)[0])'
    ;;
  repository)
    [ "$#" -eq 3 ] || { echo "usage: bazel/cache-fill.sh repository <os> <arch>" >&2; exit 2; }
    os=$2
    arch=$3
    : "${REPOSITORY_CACHE:?REPOSITORY_CACHE names the repository cache setup-bazel restored}"
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    # A first fill restores nothing, and a build that writes nothing there makes no directory.
    mkdir -p "$REPOSITORY_CACHE"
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
    "$script_dir/bazel-select.sh" units > "$work/units.json"
    python3 - "$work/units.json" "$first" "$os" "$arch" "$work/fetches.jsonl" <<'PY'
import json
import re
import sys
from collections import defaultdict

units_path, first_runner, want_os, want_arch, out_path = sys.argv[1:6]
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
    find "$REPOSITORY_CACHE" -mindepth 3 -maxdepth 3 -type d | while IFS= read -r entry; do
      [ "$entry/file" -nt "$work/stamp" ] || rm -rf -- "$entry"
    done
    sizes="$(du -sh "$REPOSITORY_CACHE" | cut -f1) in $REPOSITORY_CACHE"
    if [ -n "${REPO_CONTENTS_CACHE:-}" ]; then
      # The cache Bazel makes on its first write; the save takes the directory either way.
      mkdir -p "$REPO_CONTENTS_CACHE"
      find "$REPO_CONTENTS_CACHE" -mindepth 2 -maxdepth 2 -name '*.recorded_inputs' ! -newer "$work/stamp" |
        while IFS= read -r recorded; do
          rm -rf -- "${recorded%.recorded_inputs}" "$recorded"
        done
      find "$REPO_CONTENTS_CACHE" -mindepth 1 -maxdepth 1 -type d -empty -delete
      sizes="$sizes and $(du -sh "$REPO_CONTENTS_CACHE" | cut -f1) in $REPO_CONTENTS_CACHE"
    fi
    line="cache-fill: repository on $os/$arch: $sizes after keeping what this fill used"
    echo "$line"
    [ -z "${GITHUB_STEP_SUMMARY:-}" ] || echo "$line" >> "$GITHUB_STEP_SUMMARY"
    ;;
  build)
    [ "$#" -eq 3 ] || { echo "usage: bazel/cache-fill.sh build <job> <runner>" >&2; exit 2; }
    job=$2
    runner=$3
    : "${DISK_CACHE:?DISK_CACHE names the disk cache setup-bazel restored}"
    if [ "$job" = changes ]; then
      echo "::error::cache-fill: changes restores no disk cache; fill the shared repository cache with 'repository <os> <arch>'" >&2
      exit 1
    fi
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    # A first fill restores nothing, and a build that writes nothing there makes no directory.
    mkdir -p "$DISK_CACHE"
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
    "$script_dir/bazel-select.sh" units > "$work/units.json"
    # Batch units that share identical (configs, nobuild) into one `bazel build`, except that each
    # `-pattern` unit after the first builds alone, so each unit keeps its exact target set (no
    # unit's `-pattern` subtracts another unit's targets). For lint,
    # skip --nobuild passes with no extra config because they execute no actions and write
    # nothing to the disk cache (bazel-repository fills the shared repository cache).
    python3 - "$work/units.json" "$job" "$runner" "$work/builds.jsonl" <<'PY'
import json
import sys
from collections import defaultdict

units_path, job, runner, out_path = sys.argv[1:5]
units_by_job = json.load(open(units_path))
raw_entries = []
seen = set()
for unit, entry in sorted((units_by_job.get(job) or {}).items()):
    patterns = list(entry["patterns"])
    for run in entry["runs"]:
        if run["runs_on"] != runner or not run["setup_bazel"] or not run["restore_cache"]:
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
    def add_batch(names, patterns):
        batches.append({
            "name": ",".join(names),
            "configs": list(configs),
            "nobuild": nobuild,
            "patterns": patterns,
        })

    neg = [(u, p) for u, p in items if any(x.startswith("-") for x in p)]
    pos = [(u, p) for u, p in items if not any(x.startswith("-") for x in p)]
    pos_pats = list(dict.fromkeys(x for _, p in pos for x in p))
    # Bazel evaluates target patterns left-to-right: placing at most one `-pattern` unit first and
    # positive-only units after it yields the exact union without any subtraction crossing unit
    # boundaries; any further `-pattern` unit builds in its own batch.
    lead, rest = neg[:1], neg[1:]
    lead_names = [u for u, _ in lead] + [u for u, _ in pos]
    lead_pats = [x for _, p in lead for x in p] + pos_pats
    if lead_names:
        add_batch(lead_names, lead_pats)
    for u, p in rest:
        add_batch([u], p)
with open(out_path, "w") as out:
    for batch in batches:
        out.write(json.dumps(batch) + "\n")
PY
    mapfile -t lines < "$work/builds.jsonl"
    n=0
    for line in "${lines[@]}"; do
      [ -n "$line" ] || continue
      n=$((n + 1))
      jq -r '.patterns[]' <<<"$line" > "$work/patterns-$n.txt"
      mapfile -t configs < <(jq -r '.configs[]' <<<"$line")
      nobuild=()
      [ "$(jq -r .nobuild <<<"$line")" = false ] || nobuild=(--nobuild)
      build "$(jq -r .name <<<"$line")" "${configs[@]}" "${nobuild[@]}" --target_pattern_file="$work/patterns-$n.txt"
    done
    if [ "$job" = lint ]; then
      build gazelle //:gazelle
    fi
    if [ "$failed" != 0 ]; then
      exit 1
    fi
    find "$DISK_CACHE" -type f ! -newer "$work/stamp" -delete
    line="cache-fill: $job on $runner: $(du -sh "$DISK_CACHE" | cut -f1) in $DISK_CACHE after keeping what this build used"
    echo "$line"
    [ -z "${GITHUB_STEP_SUMMARY:-}" ] || echo "$line" >> "$GITHUB_STEP_SUMMARY"
    ;;
  *)
    echo "usage: bazel/cache-fill.sh matrix | platforms | repository <os> <arch> | build <job> <runner>" >&2
    exit 2
    ;;
esac

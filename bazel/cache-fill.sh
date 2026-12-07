#!/usr/bin/env bash
# The fill of the shared Bazel repository cache that each job restores through
# .github/actions/setup-bazel: on a push to main, .github/workflows/ci-caches.yaml fills one shared
# repository cache and repository contents cache per OS and architecture (bazel-repository).
# Pull requests and merge groups restore it and save nothing. No fill saves a job's disk cache: a
# job reads the remote cache instead (.github/ci-notes/ci-caches.md#the-bazel-caches).
#
# The platforms and the configurations come from .github/ci/configurations.json, the file
# tools/bazelci/cmd/bazel-shards plans ci.yaml's shard, browser and lint jobs from: each
# configuration's architecture, its flags and its pattern sets.
#
#   platforms
#       Prints, as one JSON array, one {os, arch, runner} entry per architecture a configuration
#       names, and for ci.yaml's `changes` job, which restores the same cache: Linux, with ARM64
#       for arm64 (runner ubuntu-24.04-arm) and X64 for x86-64 (runner ubuntu-24.04), the runners
#       bazel-shards gives each architecture's jobs. Used as the matrix of ci-caches.yaml's
#       bazel-repository job. An architecture or a `changes` runner of another shape stops it.
#
#   repository <os> <arch>
#       Fills the shared repository cache for that OS and architecture: runs `bazel build
#       --config=ci --keep_going --nobuild //...` (covering changes, lint's graph queries and every
#       non-manual target under the default configuration) and `--nobuild` for every distinct
#       --config=<x> set of the configurations of that architecture (over the union of their
#       pattern sets, covering manual targets and tag-gated dependencies), executing zero build
#       actions. Any failure exits 1, so the workflow saves nothing and keeps main's last good
#       entry. Then keeps only repository cache entries read or written by this run (newer than the
#       moment this verb started), and, where REPO_CONTENTS_CACHE names one, only the repository
#       contents cache's entries this run read or wrote: Bazel 8.9.0 touches an entry's
#       <uuid>.recorded_inputs file on each fetch that reads it and writes it with the entry. It
#       prints both caches' sizes (to $GITHUB_STEP_SUMMARY too where it is set).
#       Env: REPOSITORY_CACHE, and REPO_CONTENTS_CACHE, the directories setup-bazel gave the job's
#       Bazel (--repository_cache, --repo_contents_cache).
#
# BAZEL names the Bazel command (default: bazel). Run from the root of the checkout.
set -euo pipefail

bazel=${BAZEL:-bazel}

# The configurations' reader, for both verbs: `platforms` prints the platforms, and
# `repository <os> <arch> <out>` writes one JSON line per --nobuild batch of that platform.
read_configurations() {
  python3 - "$@" <<'PY'
import json
import sys
from collections import defaultdict

import yaml

CONFIGURATIONS = ".github/ci/configurations.json"
CI = ".github/workflows/ci.yaml"
# Each architecture's runner.arch and the runner its jobs run on (tools/bazelci/cmd/bazel-shards'
# runners).
ARCHITECTURES = {"x86-64": ("X64", "ubuntu-24.04"), "arm64": ("ARM64", "ubuntu-24.04-arm")}
RUNNERS = {runner: arch for arch, runner in ARCHITECTURES.values()}


def fail(message):
    sys.stderr.write(f"::error::cache-fill: {message}\n")
    sys.exit(1)


def configurations():
    try:
        with open(CONFIGURATIONS) as handle:
            return json.load(handle)["configurations"]
    except (OSError, ValueError, KeyError, TypeError) as error:
        fail(f"{CONFIGURATIONS} cannot be read: {error}")


def platform_of(configuration):
    found = ARCHITECTURES.get(configuration.get("architecture"))
    if found is None:
        fail(f"the configuration {configuration.get('name')} names the architecture "
             f"{configuration.get('architecture')!r}, which bazel/cache-fill.sh does not know")
    return ("Linux", found[0], found[1])


def changes_platform():
    runner = str(((yaml.safe_load(open(CI)) or {}).get("jobs") or {}).get("changes", {}).get("runs-on", ""))
    if runner not in RUNNERS:
        fail(f"changes runs Bazel on {runner}, a runner label whose OS and architecture bazel/cache-fill.sh does not know")
    return ("Linux", RUNNERS[runner], runner)


verb = sys.argv[1]
found = configurations()
if verb == "platforms":
    platforms = {(os, arch): runner for os, arch, runner in [platform_of(c) for c in found] + [changes_platform()]}
    print(json.dumps([{"os": os, "arch": arch, "runner": runner} for (os, arch), runner in sorted(platforms.items())],
                     separators=(",", ":")))
    sys.exit(0)

want_os, want_arch, out_path = sys.argv[2:5]
has_changes = changes_platform()[:2] == (want_os, want_arch)
groups = defaultdict(list)
seen = set()
for configuration in found:
    if platform_of(configuration)[:2] != (want_os, want_arch):
        continue
    configs = tuple(sorted({f for f in configuration.get("flags") or [] if f.startswith("--config=") and f != "--config=ci"}))
    for pattern_set in configuration.get("pattern_sets") or []:
        patterns = list(pattern_set.get("patterns") or [])
        key = (configs, tuple(patterns))
        if patterns and key not in seen:
            seen.add(key)
            groups[configs].append((pattern_set.get("from", configuration.get("name")), patterns))

if not has_changes and not groups:
    fail(f"no job restores Bazel caches on {want_os}/{want_arch}, so there is nothing to fill")

# Batch the pattern sets that share a --config set into one analysis, except that each set with a
# `-pattern` after the first runs alone, so no set's subtraction removes another set's targets.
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
}

case "${1:-}" in
  platforms)
    [ "$#" -eq 1 ] || { echo "usage: bazel/cache-fill.sh platforms" >&2; exit 2; }
    read_configurations platforms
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
    read_configurations repository "$os" "$arch" "$work/fetches.jsonl"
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
  *)
    echo "usage: bazel/cache-fill.sh platforms | repository <os> <arch>" >&2
    exit 2
    ;;
esac

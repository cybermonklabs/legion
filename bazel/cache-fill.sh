#!/usr/bin/env bash
set -euo pipefail

bazel=${BAZEL:-bazel}

jobs_of() {
  python3 - "$@" <<'PY'
import json
import re
import sys

import yaml

ROOT = ".github/workflows/ci.yaml"
SETUP = "./.github/actions/setup-bazel"
RUNNER = re.compile(r"^ubuntu-[0-9.]+(-arm)?$")
CLASSES = {"test-arm64": "arm64", "test-x86_64": "x86_64", "test-browser": "browser"}


def fail(message):
    sys.stderr.write(f"::error::cache-fill: {message}\n")
    sys.exit(1)


def platform_of(runner, label):
    if not isinstance(runner, str) or not RUNNER.match(runner):
        fail(
            f"{label} runs Bazel on {runner}, a runner label whose OS and architecture "
            "bazel/cache-fill.sh does not know"
        )
    return ("Linux", "ARM64" if runner.endswith("-arm") else "X64")


def restores(step):
    if not isinstance(step, dict) or step.get("uses") != SETUP:
        return False
    return str((step.get("with") or {}).get("restore-cache", "true")).lower() != "false"


def jobs(path, prefix, seen):
    """(label, job id, runner) of every job of path, and of every workflow it calls, that restores
    the repository cache."""
    with open(path) as handle:
        document = yaml.safe_load(handle) or {}
    for name, job in (document.get("jobs") or {}).items():
        if not isinstance(job, dict):
            continue
        label = f"{prefix}{name}"
        uses = job.get("uses")
        if isinstance(uses, str) and uses.startswith("./.github/workflows/"):
            called = uses[2:].split("@")[0]
            if called not in seen:
                yield from jobs(called, f"{label}/", seen | {called})
            continue
        if any(restores(step) for step in job.get("steps") or []):
            yield label, name, job.get("runs-on")


found = [(label, name, runner, platform_of(runner, label)) for label, name, runner in jobs(ROOT, "", {ROOT})]
if sys.argv[1] == "platforms":
    first = {}
    for _, _, runner, platform in found:
        if platform not in first or runner < first[platform]:
            first[platform] = runner
    print(json.dumps([{"os": os, "arch": arch, "runner": first[(os, arch)]} for os, arch in sorted(first)], separators=(",", ":")))
elif sys.argv[1] == "selector":
    want = (sys.argv[2], sys.argv[3])
    print("true" if any(label == "targets" and platform == want for label, _, _, platform in found) else "false")
else:
    want = (sys.argv[2], sys.argv[3])
    here = [(label, name) for label, name, _, platform in found if platform == want]
    if not here:
        fail(f"no job restores Bazel caches on {want[0]}/{want[1]}, so there is nothing to fill")
    for name in sorted({CLASSES[name] for label, name in here if label == name and name in CLASSES}):
        print(name)
PY
}

held_tags() {
  python3 - <<'PY'
import ast
import sys

PATH = ".github/scripts/ci-targets/targets.py"
with open(PATH) as handle:
    module = ast.parse(handle.read(), PATH)
for node in module.body:
    if isinstance(node, ast.Assign) and [getattr(target, "id", None) for target in node.targets] == ["HELD_TAGS"]:
        print("\n".join(ast.literal_eval(node.value)))
        sys.exit(0)
sys.stderr.write(f"::error::cache-fill: {PATH} assigns no HELD_TAGS\n")
sys.exit(1)
PY
}

case "${1:-}" in
  platforms)
    [ "$#" -eq 1 ] || { echo "usage: bazel/cache-fill.sh platforms" >&2; exit 2; }
    jobs_of platforms
    ;;
  repository)
    [ "$#" -eq 3 ] || { echo "usage: bazel/cache-fill.sh repository <os> <arch>" >&2; exit 2; }
    os=$2
    arch=$3
    : "${REPOSITORY_CACHE:?REPOSITORY_CACHE names the repository cache setup-bazel restored}"
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    mkdir -p "$REPOSITORY_CACHE"
    touch "$work/stamp"
    found=$(jobs_of classes "$os" "$arch") || exit 1
    mapfile -t classes < <(sed '/^$/d' <<< "$found")
    failed=0
    fetch_batch() {
      local name=$1
      shift
      echo "::group::cache-fill: repository ($os/$arch): $name: bazel build --nobuild $*"
      if ! "$bazel" build --config=ci --keep_going --nobuild --skip_incompatible_explicit_targets "$@"; then
        echo "::error::cache-fill: repository ($os/$arch): $name: bazel build --nobuild $* failed"
        failed=1
      fi
      echo "::endgroup::"
    }
    fetch_batch graph //...
    if [ "$(jobs_of selector "$os" "$arch")" = true ]; then
      echo "::group::cache-fill: repository ($os/$arch): module graph: bazel mod graph --output=json"
      if ! "$bazel" mod graph --output=json > /dev/null; then
        echo "::error::cache-fill: repository ($os/$arch): module graph: bazel mod graph --output=json failed"
        failed=1
      fi
      echo "::endgroup::"
    fi
    if [ "${#classes[@]}" -gt 0 ]; then
      held=""
      tags=$(held_tags)
      for tag in $tags; do held="$held except attr(tags, \"\\b$tag\\b\", //...)"; done
      parts=()
      for class in "${classes[@]}"; do
        case $class in
          arm64) parts+=('($t except attr(tags, "\bx86_64\b", $t) except attr(tags, "\bbrowser\b", $t))') ;;
          x86_64) parts+=('(attr(tags, "\bx86_64\b", $t) except attr(tags, "\bbrowser\b", $t))') ;;
          browser) parts+=('attr(tags, "\bbrowser\b", $t)') ;;
        esac
      done
      union=${parts[0]}
      for part in "${parts[@]:1}"; do union="$union + $part"; done
      expression="let t = tests(//...)$held in $union"
      name="classes ${classes[*]}"
      echo "::group::cache-fill: repository ($os/$arch): $name: bazel query $expression"
      if "$bazel" query --output=label "$expression" > "$work/population.txt"; then
        echo "::endgroup::"
        if [ -s "$work/population.txt" ]; then
          fetch_batch "$name ($(wc -l < "$work/population.txt" | tr -d ' ') tests)" --target_pattern_file="$work/population.txt"
        else
          echo "cache-fill: repository ($os/$arch): $name: the population holds no test"
        fi
      else
        echo "::endgroup::"
        echo "::error::cache-fill: repository ($os/$arch): $name: bazel query $expression failed"
        failed=1
      fi
    fi
    if [ "$failed" != 0 ]; then
      exit 1
    fi
    if [ -d "$REPOSITORY_CACHE/content_addressable" ]; then
      find "$REPOSITORY_CACHE/content_addressable" -mindepth 2 -maxdepth 2 -type d | while IFS= read -r entry; do
        [ "$entry/file" -nt "$work/stamp" ] || rm -rf -- "$entry"
      done
    fi
    line="cache-fill: repository on $os/$arch: $(du -sh "$REPOSITORY_CACHE" | cut -f1) in $REPOSITORY_CACHE after keeping what this fill used"
    echo "$line"
    [ -z "${GITHUB_STEP_SUMMARY:-}" ] || echo "$line" >> "$GITHUB_STEP_SUMMARY"
    ;;
  *)
    echo "usage: bazel/cache-fill.sh platforms | repository <os> <arch>" >&2
    exit 2
    ;;
esac

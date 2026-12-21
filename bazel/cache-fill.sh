#!/usr/bin/env bash
# The fill of the shared Bazel repository cache that the jobs of .github/workflows/ci.yaml restore
# through .github/actions/setup-bazel: on a push to main, .github/workflows/ci-caches.yaml fills one
# repository cache per OS and architecture (its bazel-repository job). Merge groups and pull
# requests restore it and save nothing. Builds and test results are the remote cache's
# (.github/ci-notes/ci-caches.md#the-remote-cache): this fill runs no test and executes no build action.
#
# What it fills comes from the build graph and from ci.yaml alone: no catalog of configurations is
# read.
#
#   platforms
#       Prints, as one JSON array, one {os, arch, runner, repo_contents} entry per distinct (OS,
#       architecture) on which a job restores the shared repository cache: a job of ci.yaml, or of a
#       workflow ci.yaml calls (`uses: ./.github/workflows/...`, followed through every call), that
#       has a ./.github/actions/setup-bazel step whose `restore-cache` is not 'false'. Each runner
#       label gives the OS and the architecture the restore's key reads (runner.os, runner.arch):
#       Linux, and ARM64 for a label ending in -arm, X64 otherwise; a label of another shape, an
#       expression among them, stops it. Of the labels on one platform the first in sort order is
#       printed. repo_contents is true where one of those jobs also sets that step's `repo-contents`
#       to 'true', so the fill saves a repo contents entry only for a platform some job restores it
#       on. Used as the matrix of ci-caches.yaml's bazel-repository job.
#
#   repository <os> <arch>
#       Fills the shared repository cache for that OS and architecture: runs `bazel build
#       --config=ci --keep_going --nobuild --skip_incompatible_explicit_targets //...` (every
#       non-manual target, under the default configuration), then, on the platform ci.yaml's
#       targets job runs on, `bazel mod graph --output=json`, the module graph that job's bazel-diff
#       reads, whose module archives no --nobuild analysis fetches, then `--nobuild` over that
#       platform's class population, which covers the manual targets the legs run. The population is
#       `tests(//...)` except the tests a held tag marks (targets.py's HELD_TAGS, ci-inner and
#       ci-service-inner: a wrapper's or a service runner's inner test, which only the test that
#       holds it runs), cut by the class tags to the classes whose test job runs on that platform:
#       test-arm64 runs the arm64 class (no `x86_64` or `browser` tag), test-x86_64 the x86_64 class
#       (`x86_64` and not `browser`), and
#       test-browser the browser class (`browser`), each on its job's runner. A platform whose jobs
#       include no test job gets the //... analysis alone. No build action is executed. Any
#       failure exits 1, so the workflow saves nothing and keeps main's last good entry. It empties
#       the repo contents cache (REPO_CONTENTS_CACHE, which setup-bazel's home rc names) before the
#       first fetch, so that entry saves the repositories this fill fetched and no other, and
#       afterwards keeps only repository cache entries read or written by this run (newer than the
#       moment this verb started). It prints both caches' sizes (to $GITHUB_STEP_SUMMARY too where
#       it is set).
#       Explicit targets incompatible with the platform are skipped; other analysis errors fail the fill.
#       Env: REPOSITORY_CACHE and REPO_CONTENTS_CACHE, the directories setup-bazel gave the job's
#       Bazel.
#
# BAZEL names the Bazel command (default: bazel). Run from the root of the checkout.
set -euo pipefail

bazel=${BAZEL:-bazel}

# jobs_of <verb> [<os> <arch>]: reads ci.yaml's jobs. `platforms` prints the platforms' JSON;
# `classes` prints, one a line, the classes whose test job runs on <os>/<arch>, and fails when no
# job restores the repository cache there; `selector` prints true where ci.yaml's targets job,
# whose bazel-diff reads the module graph, restores it on <os>/<arch>, and false elsewhere.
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


def contents(step):
    """Whether step restores the repo contents cache too (setup-bazel's repo-contents)."""
    return restores(step) and str((step.get("with") or {}).get("repo-contents", "false")).lower() == "true"


def jobs(path, prefix, seen):
    """(label, job id, runner, repo contents) of every job of path, and of every workflow it calls,
    that restores the repository cache."""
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
        steps = job.get("steps") or []
        if any(restores(step) for step in steps):
            yield label, name, job.get("runs-on"), any(contents(step) for step in steps)


found = [(label, name, runner, platform_of(runner, label), wants)
         for label, name, runner, wants in jobs(ROOT, "", {ROOT})]
if sys.argv[1] == "platforms":
    first, wanted = {}, {}
    for _, _, runner, platform, wants in found:
        if platform not in first or runner < first[platform]:
            first[platform] = runner
        wanted[platform] = wanted.get(platform, False) or wants
    print(json.dumps([{"os": os, "arch": arch, "runner": first[(os, arch)], "repo_contents": wanted[(os, arch)]}
                      for os, arch in sorted(first)], separators=(",", ":")))
elif sys.argv[1] == "selector":
    want = (sys.argv[2], sys.argv[3])
    print("true" if any(label == "targets" and platform == want for label, _, _, platform, _ in found) else "false")
else:
    want = (sys.argv[2], sys.argv[3])
    here = [(label, name) for label, name, _, platform, _ in found if platform == want]
    if not here:
        fail(f"no job restores Bazel caches on {want[0]}/{want[1]}, so there is nothing to fill")
    for name in sorted({CLASSES[name] for label, name in here if label == name and name in CLASSES}):
        print(name)
PY
}

# held_tags: one a line, the tags of the tests only the test that holds them runs, which the
# targets job's queries leave out: targets.py's HELD_TAGS, read from that file so the fill's
# population and the legs' cannot drift apart.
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
    : "${REPO_CONTENTS_CACHE:?REPO_CONTENTS_CACHE names the repo contents cache setup-bazel restored}"
    work=$(mktemp -d)
    trap 'rm -rf "$work"' EXIT
    # A first fill restores nothing, and a build that writes nothing there makes no directory.
    mkdir -p "$REPOSITORY_CACHE"
    # No Bazel server of this job has linked a repository out of the restored contents yet: this
    # verb runs the job's first Bazel command. Emptied, the cache holds no repository, so the fill
    # fetches each one afresh and every download a repository needs is read again and kept.
    rm -rf -- "$REPO_CONTENTS_CACHE"
    # The moment the fill starts: every entry older than it after the fetches is one they never read.
    touch "$work/stamp"
    # The classes whose test job runs here; a platform no job restores on fails by name.
    found=$(jobs_of classes "$os" "$arch") || exit 1
    mapfile -t classes < <(sed '/^$/d' <<< "$found")
    failed=0
    # fetch_batch <name> <bazel build argument...>: one --nobuild analysis, counted when it fails.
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
    # The module graph bazel-diff reads in the `targets` job (`bazel mod graph --output=json`), on
    # the platform that job runs on alone: it fetches module archives the analysis above never
    # needs, such as rules_jvm_external's, so without them in the cache every pull request's
    # selection downloads them from GitHub and fails while GitHub's release downloads do.
    if [ "$(jobs_of selector "$os" "$arch")" = true ]; then
      echo "::group::cache-fill: repository ($os/$arch): module graph: bazel mod graph --output=json"
      if ! "$bazel" mod graph --output=json > /dev/null; then
        echo "::error::cache-fill: repository ($os/$arch): module graph: bazel mod graph --output=json failed"
        failed=1
      fi
      echo "::endgroup::"
    fi
    if [ "${#classes[@]}" -gt 0 ]; then
      # The class queries of the `targets` job: the tests a leg can run, less the held tests only
      # the tests that hold them run, cut to each class this platform's test jobs run.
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

#!/usr/bin/env bash
# dispatch-modules-mode prints the check that "Dispatch reaches Envoy through public packages"
# (dispatch-boundary.sh, which //.github/scripts:dispatch_boundary runs) has `dispatch-modules lint`
# run first: `check --exact` or `check`, which the script runs as `lint --exact` or `lint`.
#
# check holds the lint's package markers and the baseline to what the module notes decide, and the
# committed lint file's generated sections empty. check --exact also holds the markers and the
# baseline to the bytes `write` makes. The lint file is no output of write: `lint` fills its
# generated sections in the copy it lints with. The choice reads the change from the run's base,
# DISPATCH_MODULES_BASE, to HEAD, whatever the event:
#   * a move: that diff adds a file tools/moves/registry/<id>/manifest.json, and HEAD holds
#     tools/moves/registry/registry_test.go, whose TestRegistryMoves holds each registry directory
#     a head adds to its map applied to its merge base (tools/moves/README.md). check: a move's map
#     renames the markers' patterns and runs no write, so the markers' bytes may differ from write's
#     where what they cover does not.
#   * no move, and that diff changes a path that can change write's outputs: a marker of
#     packages/envoy/internal/dispatch/tables/lint-packages; the baseline
#     packages/envoy/cmd/dispatch-modules/baseline.txt; a module note, .dispatch/architecture/*.md,
#     whatever line of it changes, since a claim in either YAML list form or a parent decides what
#     write claims; a go.mod under packages/envoy, since packages/envoy/go.mod's ignore lines and
#     each nested module decide which packages go loads; a non-test Go file of the code that makes
#     write's outputs, packages/envoy/internal/dispatch/tables,
#     packages/envoy/internal/dispatch/architecture/notes and packages/envoy/cmd/dispatch-modules;
#     or a package that it adds or empties: a directory that holds a non-test Go file at one end of
#     the change and none at the other, which go's ... wildcard loads from packages/envoy (no element
#     of its path starts with . or _ or is testdata, or is vendor but for its last, and no directory
#     on its way holds a go.mod of its own): check --exact. A build constraint (a //go:build line or
#     a _GOOS or _GOARCH file name) that empties or fills a package while its directory keeps a
#     non-test Go file is none of these, and gets check.
#   * any other change: check.
#   * a run with no base (the no-base fact CI_COMPARISON_KIND=none): check. With no base there is
#     no change to read, so it never chooses check --exact.
# A manifest's name alone is no move: without registry_test.go at the head nothing holds the tree
# to the map, and a change that adds a manifest would skip check --exact.
#
# The base is the commit the targets job of .github/workflows/ci.yaml writes to base.txt
# (.github/scripts/edited-migrations-base.sh) and each test leg exports as LEGION_BASE_SHA: on a
# merge group main's commit under the group, so the change holds every entry from main to the
# group's head, not the last entry alone; on a train or a dispatch its migration-base or its merge
# base with main. The target runs dispatch-boundary.sh through .github/scripts/with-legion-base.sh,
# which sets DISPATCH_MODULES_BASE to that commit once the checkout holds it, or passes the no-base
# fact through and sets no base.
#
# The script fetches nothing: it reads the base, HEAD and their trees, and no file's contents, from
# the repository it runs in, with git's lazy fetch off, so a partial clone answers from what it
# holds. In CI that repository is the job's checkout after the step that runs
# .github/scripts/fetch-main-history.sh, the one fetch of HEAD's and main's history, without file
# contents, that every job of .github/workflows/ci.yaml that reads history makes after
# actions/checkout; a developer's whole clone holds it too. A base that names no commit the
# repository holds, the base of a checkout one commit deep as actions/checkout leaves it among them,
# makes the script print an ::error and exit 2, a choice that could not be made: it never falls
# back to check, which would let a change to an output pass on its decisions alone. So do a run with
# neither a base nor the no-base fact, and a run with both. Any other command that fails exits with
# that command's status, so the check fails closed.
#
# Its inputs: DISPATCH_MODULES_BASE, the base commit; and CI_COMPARISON_KIND, the no-base fact, of
# which any value but none exits 2. It reads no event. Stdout holds `check --exact` or `check` and
# nothing else. Every message goes to stderr: the line that names the choice and why, a refusal as
# an ::error line, and git's own output.
#
# Run inside the checkout: DISPATCH_MODULES_BASE=<commit> .github/scripts/dispatch-modules-mode.sh
# Its tests are in dispatch-modules-mode.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail
shopt -s inherit_errexit

base=${DISPATCH_MODULES_BASE:-}
if [ -n "${CI_COMPARISON_KIND+set}" ]; then
  if [ "$CI_COMPARISON_KIND" != none ] || [ -n "$base" ]; then
    echo "::error file=.github/scripts/dispatch-modules-mode.sh::CI_COMPARISON_KIND is '$CI_COMPARISON_KIND' and DISPATCH_MODULES_BASE is '$base': a run with no base carries CI_COMPARISON_KIND=none and no base, and a run with a base carries no CI_COMPARISON_KIND" >&2
    exit 2
  fi
  echo "dispatch-modules mode: check: this run has no base (CI_COMPARISON_KIND=none), so it reads no change against one" >&2
  echo check
  exit 0
fi
if [ -z "$base" ]; then
  echo "::error file=.github/scripts/dispatch-modules-mode.sh::DISPATCH_MODULES_BASE is not set, so this run has no base to read the change from: //.github/scripts:dispatch_boundary runs dispatch-boundary.sh through .github/scripts/with-legion-base.sh, which sets it to LEGION_BASE_SHA, and a run with no base carries CI_COMPARISON_KIND=none" >&2
  exit 2
fi

# The paths below are the repository's, whichever directory of the checkout the script runs from.
cd "$(git rev-parse --show-toplevel)"
envoy=packages/envoy
markers=$envoy/internal/dispatch/tables/lint-packages
baseline=$envoy/cmd/dispatch-modules/baseline.txt
notes=.dispatch/architecture
registry_test=tools/moves/registry/registry_test.go
inputPaths=("$markers" "$baseline" ":(glob)$notes/*.md" ":(glob)$envoy/**/go.mod"
  ":(glob)$envoy/internal/dispatch/tables/*.go" ":(glob)$envoy/internal/dispatch/architecture/notes/*.go"
  ":(glob)$envoy/cmd/dispatch-modules/*.go" ':(glob,exclude)**/*_test.go')
# Every git read below stays in the repository's own objects. The history step makes the checkout a
# partial clone of origin, where git would otherwise fetch any object it lacks the moment a read
# names it, so a base off HEAD's and main's history would be fetched and used rather than refused.
export GIT_NO_LAZY_FETCH=1

head=$(git rev-parse --verify 'HEAD^{commit}')
if ! from=$(git rev-parse --verify --quiet --end-of-options "$base^{commit}"); then
  echo "::error file=.github/scripts/dispatch-modules-mode.sh::DISPATCH_MODULES_BASE ($base) names no commit this checkout holds, so whether the change is a move, or changes an input of write's outputs, is unknown: a job of ci.yaml runs .github/scripts/fetch-main-history.sh after its checkout, which fetches HEAD's and main's whole history" >&2
  exit 2
fi

# names: the paths that a git command printed with -z, which quotes none, one on each line.
names() { tr '\0' '\n'; }
manifests=$(git diff -z --name-only --no-renames --diff-filter=A "$from" "$head" -- ':(glob)tools/moves/registry/*/manifest.json' | names)
# nonTestGo <commit> <dir>: the count of non-test Go files directly in dir at commit.
nonTestGo() { git --literal-pathspecs ls-tree -z --name-only "$1" -- "$2/" | names | awk '/\.go$/ && !/_test\.go$/ { n++ } END { print n + 0 }'; }
# loaded <commit> <dir>: whether go's ... wildcard loads dir, a directory at or under packages/envoy,
# as a package of that module at commit: no element of its path below packages/envoy starts with .
# or _ or is testdata, or is vendor but for its last, and no directory below packages/envoy on its
# way holds a go.mod of its own (internal/dispatch/tables: Packages and sourceTree.loads).
loaded() {
  local commit=$1 dir=$2 rel i
  local -a elems=()
  rel=${dir#"$envoy"}
  IFS=/ read -r -a elems <<< "${rel#/}"
  for i in "${!elems[@]}"; do
    case ${elems[i]} in
      .* | _* | testdata) return 1 ;;
      vendor) [ "$i" = $((${#elems[@]} - 1)) ] || return 1 ;;
    esac
  done
  while [ "$dir" != "$envoy" ]; do
    [ -z "$(git --literal-pathspecs ls-tree --name-only "$commit" -- "$dir/go.mod")" ] || return 1
    dir=${dir%/*}
  done
}
paths=$(git diff -z --name-only --no-renames "$from" "$head" -- "${inputPaths[@]}" | names)
dirs=$(git diff -z --name-only --no-renames --diff-filter=AD "$from" "$head" -- ":(glob)$envoy/**/*.go" | names |
  awk '!/_test\.go$/ { sub(/\/[^\/]*$/, ""); print }' | sort -u)
packages=$(while IFS= read -r dir; do
  [ -n "$dir" ] || continue
  before=$(nonTestGo "$from" "$dir")
  after=$(nonTestGo "$head" "$dir")
  if [ "$before" = 0 ] && [ "$after" != 0 ] && loaded "$head" "$dir"; then echo "$dir (a package it adds)"; fi
  if [ "$before" != 0 ] && [ "$after" = 0 ] && loaded "$from" "$dir"; then echo "$dir (a package it empties)"; fi
done <<< "$dirs")
inputs=$(printf '%s\n' "$paths" "$packages" | awk 'NF')
held=$(git --literal-pathspecs ls-tree --name-only "$head" -- "$registry_test")
change="the change from $from, the base, to $head"

if [ -n "$manifests" ] && [ -n "$held" ]; then
  echo "dispatch-modules mode: check: $change is a move: it adds ${manifests//$'\n'/, } and the head holds $registry_test" >&2
  echo check
elif [ -n "$inputs" ]; then
  if [ -n "$manifests" ]; then
    move="it adds ${manifests//$'\n'/, } but the head holds no $registry_test, so it is no move"
  else
    move="it adds no tools/moves/registry/<id>/manifest.json, so it is no move"
  fi
  echo "dispatch-modules mode: check --exact: $change changes ${inputs//$'\n'/ and }, and $move" >&2
  echo check --exact
else
  echo "dispatch-modules mode: check: $change changes no marker of $markers, not $baseline, no module note under $notes, no go.mod under $envoy, no non-test Go file of the code that makes write's outputs, and no package that it adds or empties" >&2
  echo check
fi

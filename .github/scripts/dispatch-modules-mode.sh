#!/usr/bin/env bash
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

cd "$(git rev-parse --show-toplevel)"
envoy=packages/envoy
markers=$envoy/internal/dispatch/tables/lint-packages
baseline=$envoy/cmd/dispatch-modules/baseline.txt
notes=.dispatch/architecture
registry_test=tools/moves/registry/registry_test.go
inputPaths=("$markers" "$baseline" ":(glob)$notes/*.md" ":(glob)$envoy/**/go.mod"
  ":(glob)$envoy/internal/dispatch/tables/*.go" ":(glob)$envoy/internal/dispatch/architecture/notes/*.go"
  ":(glob)$envoy/cmd/dispatch-modules/*.go" ':(glob,exclude)**/*_test.go')
export GIT_NO_LAZY_FETCH=1

head=$(git rev-parse --verify 'HEAD^{commit}')
if ! from=$(git rev-parse --verify --quiet --end-of-options "$base^{commit}"); then
  echo "::error file=.github/scripts/dispatch-modules-mode.sh::DISPATCH_MODULES_BASE ($base) names no commit this checkout holds, so whether the change is a move, or changes an input of write's outputs, is unknown: a job of ci.yaml runs .github/scripts/fetch-main-history.sh after its checkout, which fetches HEAD's and main's whole history" >&2
  exit 2
fi

names() { tr '\0' '\n'; }
manifests=$(git diff -z --name-only --no-renames --diff-filter=A "$from" "$head" -- ':(glob)tools/moves/registry/*/manifest.json' | names)
nonTestGo() { git --literal-pathspecs ls-tree -z --name-only "$1" -- "$2/" | names | awk '/\.go$/ && !/_test\.go$/ { n++ } END { print n + 0 }'; }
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

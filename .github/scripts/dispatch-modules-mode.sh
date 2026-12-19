#!/usr/bin/env bash
# dispatch-modules-mode prints the check that "Dispatch reaches Envoy through public packages"
# (dispatch-boundary.sh, which //.github/scripts:dispatch_boundary runs) has `dispatch-modules lint`
# run first: `check --exact` or `check`, which the script runs as `lint --exact` or `lint`.
#
# check holds the lint's package markers and the baseline to what the module notes decide, and the
# committed lint file's generated sections empty. check --exact also holds the markers and the
# baseline to the bytes `write` makes. The lint file is no output of write: `lint` fills its
# generated sections in the copy it lints with. The choice:
#   * pull_request, a move: the diff from the first parent of the commit the run checked out adds a
#     file tools/moves/registry/<id>/manifest.json, and that commit holds
#     tools/moves/registry/registry_test.go, whose TestRegistryMoves holds each registry directory
#     a head adds to its map applied to its merge base (tools/moves/README.md). check: a move's map
#     renames the markers' patterns and runs no write, so the markers' bytes may differ from write's
#     where what they cover does not.
#   * pull_request, no move, and that diff changes one of the inputs that decide write's outputs: a
#     marker of packages/envoy/internal/dispatch/tables/lint-packages, the baseline
#     packages/envoy/cmd/dispatch-modules/baseline.txt, a claim of a note under .dispatch/architecture
#     (a list item of its front matter: a note holds no body, and its depends_on is one line), or a
#     package under packages/envoy that it adds or empties (a directory that holds a non-test Go
#     file at one end of the change and none at the other): check --exact. So a pull request that
#     adds a claim or a package, or removes one, without running write fails in its own run.
#   * pull_request, any other change: check.
#   * merge_group and every other event: check.
#   * a run with no base (the no-base fact CI_COMPARISON_KIND=none): check, whatever the event.
#     With no base there is no change to read, so it never chooses check --exact.
# A manifest's name alone is no move: without registry_test.go at the head nothing holds the tree
# to the map, and a pull request that adds a manifest would skip check --exact.
#
# On a pull request the commit the run checked out is GitHub's merge commit, whose first parent is
# the base it merges onto. The script fetches nothing: it reads the first parent from the
# repository it runs in, which holds HEAD's whole history. In CI that repository is the job's
# checkout after the step that runs .github/scripts/fetch-main-history.sh, the one fetch of that
# history, without file contents, that every job of .github/workflows/ci.yaml that reads history
# makes after actions/checkout; a developer's whole clone holds it too. A repository with no first
# parent to read, a checkout one commit deep as actions/checkout leaves it among them, makes the
# script print an ::error and exit 2, a choice that could not be made: it never falls back to
# check, which would let a change to an output pass on its decisions alone. Any other command that
# fails exits with that command's status, so the check fails closed.
#
# Its inputs: CI_COMPARISON_KIND, the no-base fact, of which any value but none exits 2; and
# GITHUB_EVENT_NAME, the event, as Actions sets it. Stdout holds `check --exact` or `check` and
# nothing else. Every message goes to stderr: the line that names the choice and why, a refusal as
# an ::error line, and git's own output.
#
# Run inside the checkout: .github/scripts/dispatch-modules-mode.sh
# Its tests are in dispatch-modules-mode.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail
shopt -s inherit_errexit

if [ -n "${CI_COMPARISON_KIND+set}" ]; then
  if [ "$CI_COMPARISON_KIND" != none ]; then
    echo "::error file=.github/scripts/dispatch-modules-mode.sh::CI_COMPARISON_KIND is '$CI_COMPARISON_KIND': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND" >&2
    exit 2
  fi
  echo "dispatch-modules mode: check: this run has no base (CI_COMPARISON_KIND=none), so it reads no change against one and no event" >&2
  echo check
  exit 0
fi
event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}

if [ "$event" != pull_request ]; then
  echo "dispatch-modules mode: check: this $event run is no pull request, and only a pull request's change to an output is held to write's bytes" >&2
  echo check
  exit 0
fi

# The paths below are the repository's, whichever directory of the checkout the script runs from.
cd "$(git rev-parse --show-toplevel)"
markers=packages/envoy/internal/dispatch/tables/lint-packages
baseline=packages/envoy/cmd/dispatch-modules/baseline.txt
notes=.dispatch/architecture
registry_test=tools/moves/registry/registry_test.go

head=$(git rev-parse --verify 'HEAD^{commit}')
unknown="so whether the change is a move, or changes an input of write's outputs, is unknown"
if ! parent=$(git rev-parse --verify --quiet "$head^1^{commit}"); then
  echo "::error file=.github/scripts/dispatch-modules-mode.sh::$head, the commit this pull_request run checked out, has no first parent this checkout can read, $unknown: a job of ci.yaml runs .github/scripts/fetch-main-history.sh after its checkout, which fetches HEAD's whole history" >&2
  exit 2
fi

manifests=$(git diff --name-only --no-renames --diff-filter=A "$parent" "$head" -- ':(glob)tools/moves/registry/*/manifest.json')
# nonTestGo <commit> <dir>: the count of non-test Go files directly in dir at commit.
nonTestGo() { git ls-tree --name-only "$1" -- "$2/" | awk '/\.go$/ && !/_test\.go$/ { n++ } END { print n + 0 }'; }
outputs=$(git diff --name-only --no-renames "$parent" "$head" -- "$markers" "$baseline")
claims=$(git diff -U0 --no-renames "$parent" "$head" -- ":(glob)$notes/*.md" | awk '
  /^--- a\// { name = substr($0, 7) }
  /^\+\+\+ b\// { name = substr($0, 7) }
  /^[-+][[:space:]]+- / { print name " (a claim)" }' | sort -u)
packages=$(git diff --name-only --no-renames --diff-filter=AD "$parent" "$head" -- ':(glob)packages/envoy/**/*.go' |
  awk '!/_test\.go$/ { sub(/\/[^\/]*$/, ""); print }' | sort -u | while IFS= read -r dir; do
  before=$(nonTestGo "$parent" "$dir")
  after=$(nonTestGo "$head" "$dir")
  if [ "$before" = 0 ] && [ "$after" != 0 ]; then echo "$dir (a package it adds)"; fi
  if [ "$before" != 0 ] && [ "$after" = 0 ]; then echo "$dir (a package it empties)"; fi
done)
inputs=$(printf '%s\n' "$outputs" "$claims" "$packages" | awk 'NF')
held=$(git ls-tree --name-only "$head" -- "$registry_test")
change="this pull_request run's change from $parent, the first parent of $head,"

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
  echo "dispatch-modules mode: check: $change changes no input of write's outputs: no marker of $markers, not $baseline, no claim of a note under $notes, and no package that it adds or empties" >&2
  echo check
fi

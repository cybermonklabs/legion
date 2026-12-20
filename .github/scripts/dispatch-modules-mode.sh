#!/usr/bin/env bash
# dispatch-modules-mode prints the check that "Dispatch reaches Envoy through public packages"
# (dispatch-boundary.sh, which //.github/scripts:dispatch_boundary runs) runs first: `check --exact`
# or `check`, the arguments of `go run ./cmd/dispatch-modules` in packages/envoy.
#
# check holds the committed lint rules, the lint's package list and the baseline to what the module
# notes decide, and dispatch-boundary.sh adds --base to either. check --exact also holds them to the
# bytes `write` makes. The choice:
#   * pull_request, a move: the diff from the first parent of the commit the run checked out adds a
#     file tools/moves/registry/<id>/manifest.json, and that commit holds
#     tools/moves/registry/registry_test.go, whose TestRegistryMoves holds each registry directory
#     a head adds to its map applied to its merge base (tools/moves/README.md). check: a move's map
#     renames the generated entries and runs no write, so its bytes may differ from write's where
#     its decisions do not.
#   * pull_request, no move, and that diff changes packages/envoy/.golangci-boundaries.yml,
#     packages/envoy/.golangci-crossing.yml, packages/envoy/internal/dispatch/tables/lint-packages.txt,
#     or the crossing list or the kit list under packages/envoy/cmd/dispatch-modules: check --exact,
#     so that a line a change removes without running write fails on the exclusion it leaves.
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
config=packages/envoy/.golangci-boundaries.yml
crossing=packages/envoy/.golangci-crossing.yml
list=packages/envoy/internal/dispatch/tables/lint-packages.txt
crossing_list=packages/envoy/cmd/dispatch-modules/crossing.txt
kit_list=packages/envoy/cmd/dispatch-modules/shared-kits.txt
registry_test=tools/moves/registry/registry_test.go

head=$(git rev-parse --verify 'HEAD^{commit}')
unknown="so whether the change is a move, or changes $config, $crossing, $list, $crossing_list or $kit_list, is unknown"
if ! parent=$(git rev-parse --verify --quiet "$head^1^{commit}"); then
  echo "::error file=.github/scripts/dispatch-modules-mode.sh::$head, the commit this pull_request run checked out, has no first parent this checkout can read, $unknown: a job of ci.yaml runs .github/scripts/fetch-main-history.sh after its checkout, which fetches HEAD's whole history" >&2
  exit 2
fi

manifests=$(git diff --name-only --no-renames --diff-filter=A "$parent" "$head" -- ':(glob)tools/moves/registry/*/manifest.json')
outputs=$(git diff --name-only --no-renames "$parent" "$head" -- "$config" "$crossing" "$list" "$crossing_list" "$kit_list")
held=$(git ls-tree --name-only "$head" -- "$registry_test")
change="this pull_request run's change from $parent, the first parent of $head,"

if [ -n "$manifests" ] && [ -n "$held" ]; then
  echo "dispatch-modules mode: check: $change is a move: it adds ${manifests//$'\n'/, } and the head holds $registry_test" >&2
  echo check
elif [ -n "$outputs" ]; then
  if [ -n "$manifests" ]; then
    move="it adds ${manifests//$'\n'/, } but the head holds no $registry_test, so it is no move"
  else
    move="it adds no tools/moves/registry/<id>/manifest.json, so it is no move"
  fi
  echo "dispatch-modules mode: check --exact: $change changes ${outputs//$'\n'/ and }, and $move" >&2
  echo check --exact
else
  echo "dispatch-modules mode: check: $change changes none of $config, $crossing, $list, $crossing_list and $kit_list" >&2
  echo check
fi

#!/usr/bin/env bash
# The check "Dispatch reaches Envoy through public packages", as a script its Bazel target runs
# (//.github/scripts:dispatch_boundary, in a test leg of ci.yaml), in packages/envoy.
#
# Dispatch's server reaches Envoy only through the module's public packages, and each Dispatch
# package imports only what its module note allows: golangci-lint, at the release
# `tools/quality/internal/tools/golangci.go#GolangciVersion` pins, with
# packages/envoy/.golangci-boundaries.yml, over the packages of
# packages/envoy/internal/dispatch/tables/lint-packages.txt, refuses a new import of a package
# under packages/envoy/internal, a new use of the bus client's raw NATS handles and a new import
# that the module order refuses. Before that lint, dispatch-modules holds the committed rules, list
# and baseline to the module notes (`check`, or `check --exact` where DISPATCH_MODULES_MODE is
# exact) and proves each rule's refusals with the same golangci-lint (`prove`), which refuses one
# of another release than the pin. It records each of those commands' statuses and fails at its
# end when any failed; no dispatch-modules, no golangci-lint on PATH, or a DISPATCH_MODULES_MODE
# other than check or exact fails it at once.
#
# DISPATCH_MODULES_MODE is check or exact. ci-leg.sh's prepare sets it in the leg that runs the
# target, from .github/scripts/dispatch-modules-mode.sh, which reads the change's history in the
# leg's checkout (exact for its `check --exact`), and the target inherits it, so the choice is in
# the test's key and its tree needs no history. Unset, the check is `check`, the choice of every
# run but a pull request's change to an output. golangci-lint is the first on PATH (the target's
# golangci_lint tool), with its cache in this run's own scratch directory.
#
# Run from anywhere in the checkout, with golangci-lint on PATH:
#   .github/scripts/dispatch-boundary.sh <dispatch-modules>
# where <dispatch-modules> is the command packages/envoy/cmd/dispatch-modules builds.
set -euo pipefail

dispatch_modules=${1:?usage: dispatch-boundary.sh <the command packages/envoy/cmd/dispatch-modules builds>}
[ -x "$dispatch_modules" ] || { echo "::error::dispatch-boundary.sh: $dispatch_modules is no executable dispatch-modules"; exit 1; }
golangci=$(command -v golangci-lint) || { echo "::error::dispatch-boundary.sh: no golangci-lint on PATH (the target's golangci_lint tool)"; exit 1; }
case ${DISPATCH_MODULES_MODE:-check} in
  check) mode=(check) ;;
  exact) mode=(check --exact) ;;
  *) echo "::error::dispatch-boundary.sh: DISPATCH_MODULES_MODE is '$DISPATCH_MODULES_MODE', neither check nor exact"; exit 1 ;;
esac
echo "dispatch-boundary.sh: dispatch-modules ${mode[*]} (DISPATCH_MODULES_MODE ${DISPATCH_MODULES_MODE:-unset}), golangci-lint $golangci"

cd "$(dirname "$0")/../../packages/envoy"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
export GOLANGCI_LINT_CACHE="$scratch/golangci-lint-cache"
status=0
"$dispatch_modules" "${mode[@]}" || status=1
"$dispatch_modules" prove --golangci-lint "$golangci" || status=1
patterns=$("$dispatch_modules" patterns) || status=1
# shellcheck disable=SC2086 # the patterns are words, split on purpose
# The untagged run reads the production build and its !testhooks twins; the testhooks run reads
# the test hooks' own files, which the untagged run never loads.
if [ -n "$patterns" ]; then
  "$golangci" run -c .golangci-boundaries.yml $patterns || status=1
  "$golangci" run -c .golangci-boundaries.yml --build-tags testhooks $patterns || status=1
else
  echo "::error::dispatch-modules patterns printed no pattern, so the lint would load nothing"
  status=1
fi
exit "$status"

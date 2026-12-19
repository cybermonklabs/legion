#!/usr/bin/env bash
# The check "Dispatch reaches Envoy through public packages", as a script its Bazel target runs
# (//.github/scripts:dispatch_boundary, in a test leg of ci.yaml), in packages/envoy.
#
# Dispatch's server reaches Envoy only through the module's public packages, and each Dispatch
# package imports only what its module note allows: golangci-lint, at the version
# `tools/quality/internal/tools/golangci.go#GolangciVersion` pins, over the packages whose patterns
# the markers of packages/envoy/internal/dispatch/tables/lint-packages hold, refuses a new import of
# a package under packages/envoy/internal, a new use of the bus client's raw NATS handles and a new
# import that the module order refuses. `dispatch-modules lint` runs that lint, the command a
# local run takes too: it runs `check` (`check --exact` where .github/scripts/dispatch-modules-mode.sh
# chooses it), which holds the committed markers and baseline to the module notes and the committed
# file's generated sections empty, then fills a copy of packages/envoy/.golangci-boundaries.yml,
# whose committed form holds nothing between the markers of its module rules and its baseline
# exclusions, and runs golangci-lint with it. dispatch-modules also proves each rule's refusals
# with the same golangci-lint (`prove`). The script records each command's status and fails at its
# end when any failed; the version read, the build and the mode script fail it at once.
#
# The mode script reads GITHUB_EVENT_NAME, which the target inherits, and on a pull request reads
# the first parent of the commit the run checked out from the checkout, which the leg's step
# "Fetch HEAD's and main's history, without their files" filled; it fetches nothing.
# golangci-lint is built into this run's own scratch directory from tools/pinned/golangci-lint,
# whose go.mod and go.sum hold its version and its modules; the check refuses that module where
# its release is not GolangciVersion.
#
# Run from anywhere in the checkout, with GITHUB_EVENT_NAME set: .github/scripts/dispatch-boundary.sh
set -euo pipefail

cd "$(dirname "$0")/../../packages/envoy"

version=$(sed -n 's/^const GolangciVersion = "\(v[0-9][0-9.]*\)"$/\1/p' ../../tools/quality/internal/tools/golangci.go) || true
[ -n "$version" ] || { echo "::error file=tools/quality/internal/tools/golangci.go::this check reads golangci-lint's version from the line const GolangciVersion = \"v<version>\" of this file, and found none"; exit 1; }
quality_cache=$(mktemp -d)
trap 'rm -rf "$quality_cache"' EXIT
golangci_staging=$(mktemp -d "$quality_cache/golangci-lint-install-XXXXXX")
pinned_module=../../tools/pinned/golangci-lint
go_version=$(cd "$golangci_staging" && GOWORK=off GOFLAGS='' go env GOVERSION) || true
[ -n "$go_version" ] || { echo "::error::go env GOVERSION printed nothing"; exit 1; }
pinned=$(GOWORK=off GOFLAGS='' go -C "$pinned_module" list -m -f '{{.Version}}' github.com/golangci/golangci-lint/v2) || true
[ "$pinned" = "$version" ] || { echo "::error file=tools/pinned/golangci-lint/go.mod::this module builds golangci-lint ${pinned:-(none read)}, and tools/quality/internal/tools/golangci.go#GolangciVersion pins $version: move the two together"; exit 1; }
golangci_dir="$quality_cache/golangci-lint-$version-$go_version"
GOWORK=off GOFLAGS='' go -C "$pinned_module" build -o "$golangci_staging/golangci-lint" github.com/golangci/golangci-lint/v2/cmd/golangci-lint
mv "$golangci_staging" "$golangci_dir"
golangci="$golangci_dir/golangci-lint"
mode=$(../../.github/scripts/dispatch-modules-mode.sh)
case $mode in
  'check --exact') exact=--exact ;;
  check) exact= ;;
  *) echo "::error file=.github/scripts/dispatch-modules-mode.sh::it printed '$mode', and the check takes check or check --exact"; exit 1 ;;
esac
status=0
# shellcheck disable=SC2086 # exact is --exact or nothing, split on purpose
go run ./cmd/dispatch-modules lint $exact --golangci-lint "$golangci" || status=1
go run ./cmd/dispatch-modules prove --golangci-lint "$golangci" || status=1
exit "$status"

#!/usr/bin/env bash
# The check "Dispatch reaches Envoy through public packages", as a script its Bazel target runs
# (//.github/scripts:dispatch_boundary, in a test leg of ci.yaml, through with-legion-base.sh), in
# packages/envoy.
#
# Each Dispatch package imports only what its module note allows, Dispatch's server uses none of the
# bus client's raw NATS handles, and Dispatch's code and the code that stays in packages/envoy import
# each other only as the crossing rules allow, test files included. golangci-lint, at the version
# `tools/quality/internal/tools/golangci.go#GolangciVersion` pins, refuses a new break of the first
# two with packages/envoy/.golangci-boundaries.yml, over the packages of
# packages/envoy/internal/dispatch/tables/lint-packages.txt; and a new crossing import with
# packages/envoy/.golangci-crossing.yml, over every package of each Go module (packages/envoy, and
# packages/envoy/infra from its own directory), for linux/arm64 and for darwin/arm64, under each tag
# set that .github/scripts/go_build_tags.py prints for that module and platform. Before those lints,
# dispatch-modules holds the committed rules, lists and baseline to the module notes (`check`, or
# `check --exact` where .github/scripts/dispatch-modules-mode.sh chooses it, with `--base` where the
# run has a base, which holds the crossing list and the kit list to it) and proves each rule's
# refusals with the same golangci-lint (`prove`). It records each of those commands' statuses and
# fails at its end when any failed; the three version reads, the build and the mode script fail it
# at once.
#
# The base is DISPATCH_MODULES_BASE, which with-legion-base.sh sets from LEGION_BASE_SHA; a run with
# the no-base fact CI_COMPARISON_KIND=none has none, and check holds the lists to no base. The mode
# script reads GITHUB_EVENT_NAME and CI_COMPARISON_KIND, which the target inherits, and on a pull
# request reads the first parent of the commit the run checked out from the checkout, which the
# leg's step "Fetch HEAD's and main's history, without their files" filled; it fetches nothing.
# golangci-lint is built into this run's own scratch directory from tools/pinned/golangci-lint,
# whose go.mod and go.sum hold its version and its modules; the check refuses that module where
# its release is not GolangciVersion.
#
# Run from the checkout's root, with GITHUB_EVENT_NAME and LEGION_BASE_SHA set:
#   .github/scripts/with-legion-base.sh DISPATCH_MODULES_BASE .github/scripts/dispatch-boundary.sh
# The tests of its crossing lint loop are in dispatch-boundary.test.sh, which a test leg of ci.yaml
# runs.
set -euo pipefail

cd "$(dirname "$0")/../../packages/envoy"
scripts=$(cd ../../.github/scripts && pwd)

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
mode=$("$scripts/dispatch-modules-mode.sh")
base=()
if [ -n "${DISPATCH_MODULES_BASE:-}" ]; then base=(--base "$DISPATCH_MODULES_BASE"); fi
status=0
# shellcheck disable=SC2086 # the mode is `check` or `check --exact`, split on purpose
go run ./cmd/dispatch-modules $mode "${base[@]}" || status=1
go run ./cmd/dispatch-modules prove --golangci-lint "$golangci" || status=1
patterns=$(go run ./cmd/dispatch-modules patterns) || status=1
# shellcheck disable=SC2086 # the patterns are words, split on purpose
if [ -n "$patterns" ]; then "$golangci" run -c .golangci-boundaries.yml $patterns || status=1; else echo "::error::go run ./cmd/dispatch-modules patterns printed no pattern, so the lint would load nothing"; status=1; fi

# The crossing lint: each module from its own directory, each platform, each tag set. A set is the
# whole go flag -tags=<tags>, -tags= for the set with no tag; go_build_tags.py prints at least that
# one, so where it exits 0 and prints none the run fails rather than lint with no set read.
for module in . infra; do
  config=.golangci-crossing.yml
  [ "$module" = . ] || config=../.golangci-crossing.yml
  for goos in linux darwin; do
    if ! sets=$(cd "$module" && python3 "$scripts/go_build_tags.py" . "$goos" arm64) || [ -z "$sets" ]; then
      echo "::error::go_build_tags.py printed no tag set for packages/envoy/$module on $goos/arm64"
      status=1
      continue
    fi
    while IFS= read -r flag; do
      tags=()
      if [ "$flag" != -tags= ]; then tags=(--build-tags="${flag#-tags=}"); fi
      echo "The crossing lint of packages/envoy/$module for $goos/arm64 with $flag"
      (cd "$module" && GOOS=$goos GOARCH=arm64 "$golangci" run -c "$config" "${tags[@]}" ./...) || status=1
    done <<< "$sets"
  done
done
exit "$status"

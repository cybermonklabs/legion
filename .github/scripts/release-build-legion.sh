#!/usr/bin/env bash
# The release archives of the Go `legion`: one per target .github/go-release-targets.json lists,
# each holding that target's static binary and its THIRD_PARTY_NOTICES, packed into
# assets/legion-<os>-<arch>.tar.gz for the publish job to upload.
#
# This script is where the release says with which environment and command legion is built for a
# target. Its modes answer those questions from the same functions its build runs, so a reader
# asks it rather than keeping a copy. Which targets it builds is release-push.sh legion-targets,
# beside this script, which the build runs and a reader runs itself:
#
#   .github/scripts/release-build-legion.sh
#   .github/scripts/release-build-legion.sh list <os>/<arch> <go list flag>...
#   .github/scripts/release-build-legion.sh env <os>/<arch> <go env argument>...
#   .github/scripts/release-build-legion.sh modules <os>/<arch>
#   .github/scripts/release-build-legion.sh link <os>/<arch>
#
# No argument: the build. It reads six variables of the step's environment: $VERSION, the
# version this run releases, $PI_LEGION_VERSION and $PI_ENVOY_VERSION, the plugin pair this
# binary links, and $LEGION_CONTRACT_ORDER, the stamp of this commit's contract entries in main's
# merge order (scripts/daemon-contract-order.sh --stamp), which the step's `env:` carries from the
# version, plugin_versions and contract_order steps, and $GITHUB_SHA and $GITHUB_WORKSPACE, which
# the runner sets. It reads the targets and writes out/ and assets/ of the checkout, and stops,
# building nothing, when release-push.sh legion-targets refuses the list.
#
# The stamp is linked in as api.contractOrder, from which the daemon numbers each entry by its
# rank, so a released daemon gives each entry the number every older build of main gave it. The
# build refuses to start without one, before it reads the targets: an unstamped binary numbers its
# entries by id instead, and the stamp of a commit of no entry is `v1:`, never an empty value.
#
# list: `go list <go list flag>... ./cmd/legion` in packages/daemon, with the environment the build
# gives <os>/<arch>: what that target's binary is built from.
# env: `go env <go env argument>...` in packages/daemon with that environment, such as GOWORK, the
# go.work that target's build reads.
# modules: `go list -m` in packages/daemon with that environment, the go.mod of each main module:
# in workspace mode each module the go.work uses, whose require lines all feed the one version
# selection the binary is built with, whether or not a package of it is linked.
# link: the build's `go build` of ./cmd/legion for <os>/<arch>, with its environment, flags and -X
# list, into /dev/null, with placeholder values. It links as well as compiles, so an -X whose
# variable is not a string, which compiles but the linker refuses, fails it as it would fail the
# release. The build and link run the one go build line of go_build and take the -X list from
# release_ldflags, so a flag or an -X variable the release gains reaches link too.
# The modes read none of the build's six variables, $LEGION_CONTRACT_ORDER among them, and write
# nothing. A mode the script does not know, a mode without a target, and `modules` or `link` with
# more than its target exit 2 with the usage.
#
# Run from the repository root.
# CI runs the build in release.yaml's legion_build job, at the step "Build legion";
# .github/scripts/check-legion-release-paths.sh runs list, env and modules in ci.yaml's lint job,
# and .github/scripts/go-release-notices.sh runs link in lint's go_release_notices target and in
# ci-caches.yaml's notices job.
set -euo pipefail

usage='usage: release-build-legion.sh [list <os>/<arch> <go list flag>... | env <os>/<arch> <go env argument>... | modules <os>/<arch> | link <os>/<arch>]'

# for_target <os>/<arch> <command>...: run <command> with the environment the build gives that
# target: no cgo, so the binary is static, and the target's GOOS and GOARCH.
for_target() {
  local target=$1
  shift
  CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}" "$@"
}

release_ldflags() {
  printf '%s' "-X main.revision=$1 -X main.release=$2 -X main.piLegionVersion=$3 -X main.piEnvoyVersion=$4 -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$5"
}

# go prints a module proxy's reply on stderr when a fetch of a module fails, so the build runs
# inside a stop-commands block (ci-log-guard.sh, beside this script, which build and the link mode
# source before they build). The list and modules modes leave go's words bare, for
# check-legion-release-paths.sh, which reads them from a file.
go_build() {
  for_target "$1" ci_log_guard go -C packages/daemon build -buildvcs=false -ldflags "$2" -o "$3" ./cmd/legion
}

build() {
  local list target dir flags
  local -a each
  # shellcheck source=.github/scripts/ci-log-guard.sh
  . "$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/ci-log-guard.sh"
  # The stamp, here and not at the top: the modes, which lint runs, have none and need none.
  : "${LEGION_CONTRACT_ORDER:?is unset or empty: set it to the stamp scripts/daemon-contract-order.sh --stamp prints for this commit}"
  list=$("$(dirname -- "${BASH_SOURCE[0]}")/release-push.sh" legion-targets)
  flags=$(release_ldflags "$GITHUB_SHA" "v$VERSION" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION" "$LEGION_CONTRACT_ORDER")
  mkdir -p out assets
  mapfile -t each <<<"$list"
  for target in "${each[@]}"; do
    dir="legion-${target%/*}-${target#*/}"
    mkdir -p "out/$dir"
    go_build "$target" "$flags" "$GITHUB_WORKSPACE/out/$dir/legion"
    (cd packages/daemon && for_target "$target" \
      ci_log_guard ../../scripts/go-third-party-notices.sh "$GITHUB_WORKSPACE/out/$dir/THIRD_PARTY_NOTICES" ./cmd/legion)
    tar czf "assets/$dir.tar.gz" -C out "$dir"
  done
}

refuse() {
  echo "::error::release-build-legion.sh: $1; $usage" >&2
  exit 2
}

if [ $# -eq 0 ]; then
  build
  exit 0
fi
case $1 in
  list | env | modules | link)
    [ $# -ge 2 ] || refuse "$1 needs a target"
    mode=$1 target=$2
    shift 2
    if [ "$mode" = list ]; then
      for_target "$target" go -C packages/daemon list "$@" ./cmd/legion
    elif [ "$mode" = env ]; then
      for_target "$target" go -C packages/daemon env "$@"
    elif [ "$mode" = modules ]; then
      [ $# -eq 0 ] || refuse "modules takes a target alone"
      for_target "$target" go -C packages/daemon list -m -f '{{.GoMod}}'
    else
      [ $# -eq 0 ] || refuse "link takes a target alone"
      flags=$(release_ldflags 0000000000000000000000000000000000000000 v0.0.0 0.0.0 0.0.0 v1:)
      # shellcheck source=.github/scripts/ci-log-guard.sh
      . "$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/ci-log-guard.sh"
      go_build "$target" "$flags" /dev/null
    fi
    ;;
  *) refuse "unknown mode $1" ;;
esac

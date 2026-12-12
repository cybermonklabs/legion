#!/usr/bin/env bash
# The release archives of Go `legion` and `legiond`: one per target, each holding both static
# binaries and their THIRD_PARTY_NOTICES, packed into assets/legion-<os>-<arch>.tar.gz.
#
# This script says which environment and command build each binary for a target. Its modes answer
# those questions from the same functions its build runs, so a reader
# asks it rather than keeping a copy. Which targets it builds is release-push.sh legion-targets,
# beside this script, which the build runs and a reader runs itself:
#
#   .github/scripts/release-build-legion.sh
#   .github/scripts/release-build-legion.sh smoke
#   .github/scripts/release-build-legion.sh list <os>/<arch> <go list flag>...
#   .github/scripts/release-build-legion.sh listd <os>/<arch> <go list flag>...
#   .github/scripts/release-build-legion.sh env <os>/<arch> <go env argument>...
#   .github/scripts/release-build-legion.sh modules <os>/<arch>
#   .github/scripts/release-build-legion.sh linkd <os>/<arch>
#   .github/scripts/release-build-legion.sh link <os>/<arch>
#
# No argument: the build. It reads six variables of the step's environment: $VERSION, the
# version this run releases, $PI_LEGION_VERSION and $PI_ENVOY_VERSION, the plugin pair this
# binary links, and $LEGION_CONTRACT_ORDER, the stamp of this commit's contract entries in main's
# merge order (scripts/daemon-contract-order.sh --stamp), which the step's `env:` carries from the
# version, plugin_versions and contract_order steps, and $GITHUB_SHA and $GITHUB_WORKSPACE, which
# the runner sets. It reads the targets and writes out/ and assets/ of the checkout, and stops,
# building nothing, when the legion targets are invalid or the legiond list differs.
#
# The stamp is linked in as api.contractOrder, from which the daemon numbers each entry by its
# rank, so a released daemon gives each entry the number every older build of main gave it. The
# build refuses to start without one, before it reads the targets: an unstamped binary numbers its
# entries by id instead, and the stamp of a commit of no entry is `v1:`, never an empty value.
#
# list and listd: `go list` over ./cmd/legion and ./cmd/legiond respectively, with the environment
# the build gives <os>/<arch>.
# env: `go env <go env argument>...` in packages/daemon with that environment, such as GOWORK, the
# go.work that target's build reads.
# modules: `go list -m` in packages/daemon with that environment, the go.mod of each main module:
# in workspace mode each module the go.work uses, whose require lines all feed the one version
# selection the binary is built with, whether or not a package of it is linked.
# link and linkd: build and link ./cmd/legion and ./cmd/legiond respectively for the target with
# their release flags and placeholder -X values, into /dev/null. An -X the linker refuses fails
# here as it would in the release.
# The query modes read none of the build's six variables, $LEGION_CONTRACT_ORDER among them, and
# write nothing. smoke checks the built linux/amd64 binaries using those variables.
# A mode the script does not know, a mode without a target, and `modules`, `link` or
# `linkd` with more than its target exit 2 with the usage.
#
# Run from the repository root.
# CI runs the build in release.yaml's legion_build job, at the step "Build legion";
# .github/scripts/check-legion-release-paths.sh runs list, listd, env and modules in lint, and
# .github/scripts/go-release-notices.sh runs link and linkd there and in
# ci-caches.yaml's notices job.
set -euo pipefail

usage='usage: release-build-legion.sh [smoke | list <os>/<arch> <go list flag>... | listd <os>/<arch> <go list flag>... | env <os>/<arch> <go env argument>... | modules <os>/<arch> | linkd <os>/<arch> | link <os>/<arch>]'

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

daemon_ldflags() {
  local app=github.com/sjawhar/legion/daemon/internal/app
  printf '%s' "-X $app.revision=$1 -X $app.release=$2 -X $app.piLegionVersion=$3 -X $app.piEnvoyVersion=$4 -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$5"
}

go_build() {
  for_target "$1" go -C packages/daemon build -buildvcs=false -ldflags "$2" -o "$3" "./cmd/${4:-legion}"
}

build() {
  local list target dir flags daemon_flags
  local -a each
  # The stamp, here and not at the top: the modes, which lint runs, have none and need none.
  : "${LEGION_CONTRACT_ORDER:?is unset or empty: set it to the stamp scripts/daemon-contract-order.sh --stamp prints for this commit}"
  list=$("$(dirname -- "${BASH_SOURCE[0]}")/release-push.sh" legion-targets)
  if ! jq -e '.legiond == .legion and (.legiond | type == "array")' .github/go-release-targets.json >/dev/null; then
    echo "::error::release-build-legion.sh: legiond targets must match the legion targets" >&2
    exit 1
  fi
  flags=$(release_ldflags "$GITHUB_SHA" "v$VERSION" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION" "$LEGION_CONTRACT_ORDER")
  daemon_flags=$(daemon_ldflags "$GITHUB_SHA" "v$VERSION" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION" "$LEGION_CONTRACT_ORDER")
  mkdir -p out assets
  mapfile -t each <<<"$list"
  for target in "${each[@]}"; do
    dir="legion-${target%/*}-${target#*/}"
    mkdir -p "out/$dir"
    go_build "$target" "$flags" "$GITHUB_WORKSPACE/out/$dir/legion"
    go_build "$target" "$daemon_flags" "$GITHUB_WORKSPACE/out/$dir/legiond" legiond
    (cd packages/daemon && for_target "$target" \
      ../../scripts/go-third-party-notices.sh "$GITHUB_WORKSPACE/out/$dir/THIRD_PARTY_NOTICES" ./cmd/legion ./cmd/legiond)
    tar czf "assets/$dir.tar.gz" -C out "$dir"
  done
}

smoke() {
  local build_output daemon_output contracts daemon_contracts last want
  build_output=$(out/legion-linux-amd64/legion version)
  echo "$build_output"
  test "$(printf '%s\n' "$build_output" | wc -l)" -eq 2
  test "$(printf '%s\n' "$build_output" | sed -n '1p')" = "legion v$VERSION commit $GITHUB_SHA"
  test "$(printf '%s\n' "$build_output" | sed -n '2p')" = "plugins @sjawhar/pi-legion $PI_LEGION_VERSION @sjawhar/pi-envoy $PI_ENVOY_VERSION"
  daemon_output=$(out/legion-linux-amd64/legiond version)
  echo "$daemon_output"
  test "$daemon_output" = "legiond${build_output#legion}"
  contracts=$(out/legion-linux-amd64/legion version --contracts)
  echo "$contracts"
  last=$(jq -e max packages/contracts/fixtures/daemon-api/released-contracts.json)
  want=$(printf '%s\n' "$LEGION_CONTRACT_ORDER" | awk -F, -v l="$last" 'sub(/^v1:/, "") { print "contract", l + NF; print "order stamped"; for (k = 1; k <= NF; k++) print $k, l + k }')
  test "$(printf '%s\n' "$contracts" | awk 'NR > 2 && NF == 3 { print $1, $2; next } 1')" = "$want"
  daemon_contracts=$(out/legion-linux-amd64/legiond version --contracts)
  echo "$daemon_contracts"
  test "$(printf '%s\n' "$daemon_contracts" | awk 'NR > 2 && NF == 3 { print $1, $2; next } 1')" = "$want"
}

refuse() {
  echo "::error::release-build-legion.sh: $1; $usage" >&2
  exit 2
}

if [ $# -eq 0 ]; then
  build
  exit 0
fi
if [ "$#" -eq 1 ] && [ "$1" = smoke ]; then
  smoke
  exit 0
fi
case $1 in
  list | listd | env | modules | link | linkd)
    [ $# -ge 2 ] || refuse "$1 needs a target"
    mode=$1 target=$2
    shift 2
    if [ "$mode" = list ] || [ "$mode" = listd ]; then
      if [ "$mode" = list ]; then command=legion; else command=legiond; fi
      for_target "$target" go -C packages/daemon list "$@" "./cmd/$command"
    elif [ "$mode" = env ]; then
      for_target "$target" go -C packages/daemon env "$@"
    elif [ "$mode" = modules ]; then
      [ $# -eq 0 ] || refuse "modules takes a target alone"
      for_target "$target" go -C packages/daemon list -m -f '{{.GoMod}}'
    else
      [ $# -eq 0 ] || refuse "$mode takes a target alone"
      if [ "$mode" = link ]; then
        flags=$(release_ldflags 0000000000000000000000000000000000000000 v0.0.0 0.0.0 0.0.0 v1:)
        go_build "$target" "$flags" /dev/null
      else
        flags=$(daemon_ldflags 0000000000000000000000000000000000000000 v0.0.0 0.0.0 0.0.0 v1:)
        go_build "$target" "$flags" /dev/null legiond
      fi
    fi
    ;;
  *) refuse "unknown mode $1" ;;
esac

#!/usr/bin/env bash
# Builds one release archive, the static `legion`, `legiond`, `legion-harness`, `legion-toolwrap`
# and, for a Linux target, `legion-toolreap`, for a target that `release-push.sh legion-targets`
# prints, and exposes
# inspection modes so callers query the exact Go build environment rather than keeping a copy:
#
#   .github/scripts/release-build-legion.sh build <os>/<arch>
#   .github/scripts/release-build-legion.sh list <os>/<arch> <go list flag>...
#   .github/scripts/release-build-legion.sh listd <os>/<arch> <go list flag>...
#   .github/scripts/release-build-legion.sh env <os>/<arch> <go env argument>...
#   .github/scripts/release-build-legion.sh modules <os>/<arch>
#   .github/scripts/release-build-legion.sh link <os>/<arch>
#   .github/scripts/release-build-legion.sh linkd <os>/<arch>
#
# build: it reads six variables of the step's environment: $VERSION, the version this run
# releases, $PI_LEGION_VERSION and $PI_ENVOY_VERSION, the plugin pair this binary links (carried
# from plan_and_reserve's plan output), $LEGION_CONTRACT_ORDER, the stamp of this commit's
# contract entries in main's merge order (scripts/daemon-contract-order.sh --stamp, which the plan
# job runs, carried in the same plan output), and $GITHUB_SHA and $GITHUB_WORKSPACE, which the
# runner sets. It writes out/ and assets/ of the checkout, and refuses a target that is not listed.
#
# The stamp is linked in as api.contractOrder, from which the daemon numbers each entry by its
# rank, so a released daemon gives each entry the number every older build of main gave it. The
# build refuses to start without one, before it reads the targets: an unstamped binary numbers its
# entries by id instead, and the stamp of a commit of no entry is `v1:`, never an empty value.
#
# list / listd: `go list <flag>...` in packages/daemon for the target's CLI commands or
# `./cmd/legiond`.
# env: `go env <go env argument>...` in packages/daemon with that environment, such as GOWORK, the
# go.work that target's build reads.
# modules: `go list -m -f '{{.GoMod}}'` in packages/daemon with that environment, the go.mod of
# each main module: in workspace mode each module the go.work uses, whose require lines all feed
# the one version selection the binary is built with, whether or not a package of it is linked.
# link / linkd: test-link `./cmd/legion` or `./cmd/legiond` to `/dev/null` with placeholder flags.
# The inspection modes read none of the build's six variables, $LEGION_CONTRACT_ORDER among them.
#
# Run from the repository root.
# CI runs the build in release.yaml's legion_build job, at the step "Build legion".
set -euo pipefail

usage='usage: release-build-legion.sh [build <os>/<arch> | list <os>/<arch> <go list flag>... | listd <os>/<arch> <go list flag>... | env <os>/<arch> <go env argument>... | modules <os>/<arch> | linkd <os>/<arch> | link <os>/<arch>]'

# for_target <os>/<arch> <command>...: run <command> with the environment the build gives that
# target: no cgo, so the binary is static, and the target's GOOS and GOARCH.
for_target() {
  local target=$1
  shift
  CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}" "$@"
}

release_commands=(./cmd/legion ./cmd/legion-harness ./cmd/legion-toolwrap)
# Every file of these is for Linux alone, so go cannot build them for another target.
linux_commands=(./cmd/legion-toolreap)

# target_commands <os>/<arch>: set the array `commands` to the CLI commands that target builds.
target_commands() {
  commands=("${release_commands[@]}")
  if [ "${1%/*}" = linux ]; then
    commands+=("${linux_commands[@]}")
  fi
}

release_ldflags() {
  printf '%s' "-X main.revision=$1 -X main.release=$2 -X main.piLegionVersion=$3 -X main.piEnvoyVersion=$4 -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$5"
}

daemon_ldflags() {
  local app=github.com/sjawhar/legion/daemon/internal/app
  printf '%s' "-X $app.revision=$1 -X $app.release=$2 -X $app.piLegionVersion=$3 -X $app.piEnvoyVersion=$4 -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$5"
}

go_build() {
  for_target "$1" go -C packages/daemon build -buildvcs=false -ldflags "$2" -o "$3" "$4"
}

refuse() {
  echo "::error::release-build-legion.sh: $1; $usage" >&2
  exit 2
}

build() {
  local target=$1 list dir flags daemon_flags command
  local -a commands
  # The stamp, here and not at the top: the other modes have none and need none.
  : "${LEGION_CONTRACT_ORDER:?is unset or empty: set it to the stamp scripts/daemon-contract-order.sh --stamp prints for this commit}"
  list=$("$(dirname -- "${BASH_SOURCE[0]}")/release-push.sh" legion-targets)
  # grep takes each line of its pattern as a pattern of its own.
  if [[ $target == *$'\n'* ]] || ! grep -Fxq -- "$target" <<<"$list"; then
    refuse ".github/go-release-targets.json does not list the legion target ${target@Q}"
  fi
  flags=$(release_ldflags "$GITHUB_SHA" "v$VERSION" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION" "$LEGION_CONTRACT_ORDER")
  daemon_flags=$(daemon_ldflags "$GITHUB_SHA" "v$VERSION" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION" "$LEGION_CONTRACT_ORDER")
  dir="legion-${target%/*}-${target#*/}"
  target_commands "$target"
  mkdir -p "out/$dir" assets
  for command in "${commands[@]}"; do
    go_build "$target" "$flags" "$GITHUB_WORKSPACE/out/$dir/${command##*/}" "$command"
  done
  go_build "$target" "$daemon_flags" "$GITHUB_WORKSPACE/out/$dir/legiond" ./cmd/legiond
  (cd packages/daemon && for_target "$target" \
    ../../scripts/go-third-party-notices.sh "$GITHUB_WORKSPACE/out/$dir/THIRD_PARTY_NOTICES" \
      "${commands[0]}" ./cmd/legiond "${commands[@]:1}")
  tar czf "assets/$dir.tar.gz" -C out "$dir"
}

[ $# -gt 0 ] || refuse "it needs a mode"
case $1 in
  build | list | listd | env | modules | link | linkd)
    [ $# -ge 2 ] || refuse "$1 needs a target"
    mode=$1 target=$2
    shift 2
    if [ "$mode" = build ]; then
      [ $# -eq 0 ] || refuse "build takes a target alone"
      build "$target"
    elif [ "$mode" = list ]; then
      target_commands "$target"
      for_target "$target" go -C packages/daemon list "$@" "${commands[@]}"
    elif [ "$mode" = listd ]; then
      for_target "$target" go -C packages/daemon list "$@" ./cmd/legiond
    elif [ "$mode" = env ]; then
      for_target "$target" go -C packages/daemon env "$@"
    elif [ "$mode" = modules ]; then
      [ $# -eq 0 ] || refuse "modules takes a target alone"
      for_target "$target" go -C packages/daemon list -m -f '{{.GoMod}}'
    else
      [ $# -eq 0 ] || refuse "$mode takes a target alone"
      if [ "$mode" = link ]; then
        flags=$(release_ldflags 0000000000000000000000000000000000000000 v0.0.0 0.0.0 0.0.0 v1:)
        go_build "$target" "$flags" /dev/null ./cmd/legion
      else
        flags=$(daemon_ldflags 0000000000000000000000000000000000000000 v0.0.0 0.0.0 0.0.0 v1:)
        go_build "$target" "$flags" /dev/null ./cmd/legiond
      fi
    fi
    ;;
  *) refuse "unknown mode $1" ;;
esac

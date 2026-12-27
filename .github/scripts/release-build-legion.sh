#!/usr/bin/env bash
# The stamp is linked in as api.contractOrder, from which the daemon numbers each entry by its
# rank, so a released daemon gives each entry the number every older build of main gave it. The
# build refuses to start without one, before it reads the targets: an unstamped binary numbers its
# entries by id instead, and the stamp of a commit of no entry is `v1:`, never an empty value.
#
set -euo pipefail

usage='usage: release-build-legion.sh [list <os>/<arch> <go list flag>... | listd <os>/<arch> <go list flag>... | env <os>/<arch> <go env argument>... | modules <os>/<arch> | linkd <os>/<arch> | link <os>/<arch>]'

# for_target <os>/<arch> <command>...: run <command> with the environment the build gives that
# target: no cgo, so the binary is static, and the target's GOOS and GOARCH.
for_target() {
  local target=$1
  shift
  CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}" "$@"
}

release_commands=(./cmd/legion ./cmd/legion-harness ./cmd/legion-toolwrap)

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

build() {
  local list target dir flags daemon_flags command
  local -a each
  # The stamp, here and not at the top: the modes, which the Bazel checks the header names run,
  # have none and need none.
  : "${LEGION_CONTRACT_ORDER:?is unset or empty: set it to the stamp scripts/daemon-contract-order.sh --stamp prints for this commit}"
  list=$("$(dirname -- "${BASH_SOURCE[0]}")/release-push.sh" legion-targets)
  flags=$(release_ldflags "$GITHUB_SHA" "v$VERSION" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION" "$LEGION_CONTRACT_ORDER")
  daemon_flags=$(daemon_ldflags "$GITHUB_SHA" "v$VERSION" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION" "$LEGION_CONTRACT_ORDER")
  mkdir -p out assets
  mapfile -t each <<<"$list"
  for target in "${each[@]}"; do
    dir="legion-${target%/*}-${target#*/}"
    mkdir -p "out/$dir"
    for command in "${release_commands[@]}"; do
      go_build "$target" "$flags" "$GITHUB_WORKSPACE/out/$dir/${command##*/}" "$command"
    done
    go_build "$target" "$daemon_flags" "$GITHUB_WORKSPACE/out/$dir/legiond" ./cmd/legiond
    (cd packages/daemon && for_target "$target" \
      ../../scripts/go-third-party-notices.sh "$GITHUB_WORKSPACE/out/$dir/THIRD_PARTY_NOTICES" \
        "${release_commands[0]}" ./cmd/legiond "${release_commands[@]:1}")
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
  list | listd | env | modules | link | linkd)
    [ $# -ge 2 ] || refuse "$1 needs a target"
    mode=$1 target=$2
    shift 2
    if [ "$mode" = list ]; then
      for_target "$target" go -C packages/daemon list "$@" "${release_commands[@]}"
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

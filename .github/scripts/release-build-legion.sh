#!/usr/bin/env bash
set -euo pipefail

usage='usage: release-build-legion.sh [list <os>/<arch> <go list flag>... | env <os>/<arch> <go env argument>... | modules <os>/<arch> | link <os>/<arch>]'

for_target() {
  local target=$1
  shift
  CGO_ENABLED=0 GOOS="${target%/*}" GOARCH="${target#*/}" "$@"
}

release_ldflags() {
  printf '%s' "-X main.revision=$1 -X main.release=$2 -X main.piLegionVersion=$3 -X main.piEnvoyVersion=$4 -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$5"
}

go_build() {
  for_target "$1" go -C packages/daemon build -buildvcs=false -ldflags "$2" -o "$3" ./cmd/legion
}

build() {
  local list target dir flags
  local -a each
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
      ../../scripts/go-third-party-notices.sh "$GITHUB_WORKSPACE/out/$dir/THIRD_PARTY_NOTICES" ./cmd/legion)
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
      go_build "$target" "$flags" /dev/null
    fi
    ;;
  *) refuse "unknown mode $1" ;;
esac

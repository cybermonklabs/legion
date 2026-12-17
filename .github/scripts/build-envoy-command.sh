#!/usr/bin/env bash
# The runner fetches this whole repository for an action that another repository calls, so this
# script is there beside the action, and it finds packages/envoy from its own path.
set -euo pipefail

if [ "$#" -lt 4 ]; then
  echo 'usage: build-envoy-command.sh <binary directory> <module cache> <build cache> <package>...' >&2
  exit 2
fi
absolute() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s\n' "$PWD/$1" ;;
  esac
}
binary_directory=$(absolute "$1") module_cache=$(absolute "$2") build_cache=$(absolute "$3")
shift 3
module="$(dirname "${BASH_SOURCE[0]}")/../../packages/envoy"

mkdir -p "$module_cache" "$build_cache" "$binary_directory"
cd "$module"
# Each setting keeps the caller's job out of this build:
# - GOWORK=off: the build reads packages/envoy/go.mod and go.sum alone, whatever go.work lies
#   above packages/envoy (the repository's root one) and whatever GOWORK the caller's job set.
# - GOTOOLCHAIN=local: a Go older than go.mod's go line fails by name, and the go command fetches
#   no other toolchain in its place.
# - GOFLAGS empty and GOENV=off: the go command reads an empty GOFLAGS from the user's
#   `go env -w` file instead, so the variable alone does not clear a flag a runner image set.
# - GOOS and GOARCH unset: a job that cross-compiles its own code cannot make a binary this runner
#   cannot run.
env -u GOOS -u GOARCH \
  GOWORK=off GOTOOLCHAIN=local GOFLAGS= GOENV=off \
  GOMODCACHE="$module_cache" GOCACHE="$build_cache" \
  go build -buildvcs=false -o "$binary_directory/" "$@"

#!/usr/bin/env bash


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
env -u GOOS -u GOARCH \
  GOWORK=off GOTOOLCHAIN=local GOFLAGS= GOENV=off \
  GOMODCACHE="$module_cache" GOCACHE="$build_cache" \
  go build -buildvcs=false -o "$binary_directory/" "$@"

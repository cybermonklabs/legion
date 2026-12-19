#!/usr/bin/env bash
# Downloads the Go modules a tree names and keeps them as a GOPROXY=file:// tree, holding every
# module to the tree's own checked-in sums. The one downloader of this repository: go_module_proxy
# (bazel/go/module_proxy.bzl) runs it over the workspace's module files, and dispatch_release_source
# (packages/envoy/scripts/defs.bzl) over a release commit's whole tree.
#
#   bazel/go/module-proxy.sh <go> <go-module-pinned.sh> <tree> <out> <who> [<mode> [<reach> [<use>...]]]
#
# <tree> is a writable directory holding go.work, go.work.sum and each go.mod and go.sum at their
# paths from the repository's root; the download runs there, and the caller may delete it after.
# <out> is the directory the proxy tree is written into. <who> names the caller in each refusal.
#
# <reach> is each-module, the default, or workspace-only. Each-module downloads the workspace's
# modules and each module's own: a build of the tree runs in the workspace the tree carries, whose
# version choice can be higher than any one module's requirements, so a module-by-module download
# alone leaves a build short of the zip it resolves, and a build of one module alone, with
# GOWORK=off, reads that module's own choice. Workspace-only downloads the workspace's alone, for a
# tree only builds in that workspace read (go_module_proxy's workspace_only).
#
# Each <use> is a use directory of go.work, as go.work writes it (./packages/envoy/infra), that the
# download leaves out: `go work edit -dropuse` removes it from the tree's go.work, so the tree need
# not hold that module's files.
#
# <mode> is workspace, the default, for a tree whose module files the caller can fix
# (go_module_proxy, over this repository's own files): a download that changes a go.mod, go.work,
# go.sum or go.work.sum is a defect it refuses (`go mod download` in module mode still fixes an
# inconsistent go.mod, cmd/go/internal/modcmd/download.go), and so is a kept zip no sums file
# pins. It is released for the tree of a commit already released (dispatch_release_source), whose
# files nobody can change now: there a module file the download writes is reported, and a zip the
# commit's sums do not pin is dropped rather than kept, since the workspace download of an old
# tree reaches every module of that tree and its checked-in sums pin what its own builds read.
# Either way the tree this script writes holds only modules those sums pin.
#
# Either way it takes the sums as the tree holds them before the download: `go mod download` in
# workspace mode writes a sum to go.work.sum for every module it downloads that no sums file
# records (cmd/go/internal/modcmd/download.go, "If we're in workspace mode, update go.work.sum"),
# so sums read after the download would pin whatever was downloaded. The zip check is what holds
# the tree to the commit's own pins: go in module mode verifies a zip against sum.golang.org and
# writes no sum, so the module files' diff alone cannot see it.
set -euo pipefail

go=$1
pinned=$2
tree=$3
out=$4
who=$5
mode=${6:-workspace}
reach=${7:-each-module}
shift "$(($# < 7 ? $# : 7))"
case $mode in
workspace | released) ;;
*)
  echo "$who: mode is workspace or released, not $mode" >&2
  exit 2
  ;;
esac
case $reach in
each-module | workspace-only) ;;
*)
  echo "$who: reach is each-module or workspace-only, not $reach" >&2
  exit 2
  ;;
esac

work=$(mktemp -d "${TMPDIR:-/tmp}/go-module-proxy.XXXXXX")
# Go's module cache holds directories without their write bit, which rm needs.
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT

export GOROOT="${go%/bin/go}" GOMODCACHE="$work/cache" GOFLAGS=-modcacherw GOTOOLCHAIN=local \
  GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB= GONOPROXY= GOPRIVATE= \
  GOINSECURE= GOENV=off GOWORK= HOME="$work/home" GOPATH="$work/path"

# The module files as they stand, before any download: their paths and their bytes.
module_files_of() {
  (cd "$tree" && find . -name node_modules -prune -o \( -name go.mod -o -name go.work -o -name go.sum -o -name go.work.sum \) -print0 |
    LC_ALL=C sort -z | xargs -0 -r sha256sum)
}
# Before the files are read, so the check below takes the edited go.work as the caller's, not as
# one the download wrote.
for use in "$@"; do
  "$go" work edit -dropuse="$use" "$tree/go.work"
done
module_files_of > "$work/files-before"
(cd "$tree" && find . -name node_modules -prune -o \( -name go.sum -o -name go.work.sum \) -print0 |
  xargs -0 -r cat) > "$work/sums"

cd "$tree"
# A build of this tree runs in the workspace the tree carries, and the workspace's own version
# choice can be higher than any one module's requirements, so both downloads run in both modes:
# the workspace's, for what a build of the tree resolves, and, but for workspace-only, each
# module's own.
if [ -f go.work ]; then
  "$go" mod download
fi
if [ "$reach" = each-module ]; then
  while IFS= read -r mod; do
    (cd "${mod%/go.mod}" && GOWORK=off "$go" mod download)
  done < <(find . -name node_modules -prune -o -name go.mod -print | LC_ALL=C sort)
fi

module_files_of > "$work/files-after"
if ! diff "$work/files-before" "$work/files-after" >&2; then
  if [ "$mode" = workspace ]; then
    echo "$who: go mod download added or changed the module files above; the tree holds only modules the checked-in go.mod, go.work, go.sum and go.work.sum files name and pin, so run go mod tidy and commit them" >&2
    exit 1
  fi
  # A released commit: the files it carries are what they are, and the check below holds every
  # kept zip to its sums as they stood before this download.
  echo "$who: go mod download wrote the module files above; this tree is a released commit, so the sums it carries are the pins, and the zips are held to those" >&2
fi

download=$GOMODCACHE/cache/download
(cd "$download" && find . -path ./sumdb -prune -o -type f -name '*.zip' -print) > "$work/zips"
if bash "$pinned" "$work/sums" "$work/zips" > "$work/unpinned"; then
  :
elif [ "$mode" = workspace ] || [ ! -s "$work/unpinned" ]; then
  echo "$who: the tree holds only modules the checked-in sums pin, so run go mod tidy where those modules are required and commit the sums" >&2
  exit 1
else
  # A released commit: the workspace download reaches every module of that tree, and the sums the
  # commit carries pin what its own builds read. The rest are dropped here, so the tree still
  # holds only modules those sums pin; a build that needs one of them fails on the missing zip,
  # as it would against any proxy, rather than reading a module nothing in the commit pins.
  while IFS= read -r zip; do
    rm -f "$download/$zip"
  done < "$work/unpinned"
  echo "$who: dropped $(wc -l < "$work/unpinned") zips of modules this released commit's sums do not pin" >&2
fi

mkdir -p "$out"
cd "$download"
# The .mod and .zip files are the form a GOPROXY serves. Each .info is written as its version
# alone: the proxy's also carries a time and the module's VCS origin, which no checksum covers and
# no build reads.
find . -path ./sumdb -prune -o -type f \( -name '*.mod' -o -name '*.zip' \) -print0 |
  xargs -0 cp --parents -t "$out"
find . -path ./sumdb -prune -o -type f -name '*.info' -print | while IFS= read -r info; do
  version=$(sed -n 's/^{"Version":"\([^"]*\)".*/\1/p' "$info")
  [ -n "$version" ] || {
    echo "$who: $info names no Version" >&2
    exit 1
  }
  mkdir -p "$out/${info%/*}"
  printf '{"Version":"%s"}\n' "$version" > "$out/$info"
done

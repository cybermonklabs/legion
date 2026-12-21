#!/usr/bin/env bash
# Downloads the Go modules a tree names and keeps them as a GOPROXY=file:// tree, holding every
# module to the tree's own checked-in sums. The one downloader of this repository: go_module_proxy
# (bazel/go/module_proxy.bzl) runs it over the workspace's module files, and dispatch_release_source
# (packages/envoy/scripts/defs.bzl) over a release commit's whole tree.
#
#   bazel/go/module-proxy.sh <go> <go-module-pinned.sh> <tree> <out> <who> [<mode>]
#
# <tree> is a writable directory holding go.work, go.work.sum and each go.mod and go.sum at their
# paths from the repository's root; the download runs there, and the caller may delete it after.
# <out> is the directory the proxy tree is written into. <who> names the caller in each refusal.
#
# <mode> is checkout, the default, for a tree whose module files the caller can fix
# (go_module_proxy, over this repository's own files): a download that changes a go.mod, go.work,
# go.sum or go.work.sum is a defect it refuses (`go mod download` in module mode still fixes an
# inconsistent go.mod, cmd/go/internal/modcmd/download.go), and so is a kept zip no sums file
# pins. It is released for the tree of a commit already released (dispatch_release_source), whose
# files nobody can change now: there a module file the download writes is reported, and a zip the
# commit's sums do not pin is dropped rather than kept, since the workspace download of an old
# tree reaches every module of that tree and its checked-in sums pin what its own builds read.
# Either way the tree this script writes holds only modules those sums pin.
set -euo pipefail

go=$1
pinned=$2
tree=$3
out=$4
who=$5
mode=${6:-checkout}
case $mode in
checkout | released) ;;
*)
  echo "$who: mode is checkout or released, not $mode" >&2
  exit 2
  ;;
esac

work=$(mktemp -d "${TMPDIR:-/tmp}/go-module-proxy.XXXXXX")
# Go's module cache holds directories without their write bit, which rm needs.
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT

# The module files as they stand, before any download: their paths and their bytes.
module_files_of() {
  (cd "$tree" && find . -name node_modules -prune -o \( -name go.mod -o -name go.work -o -name go.sum -o -name go.work.sum \) -print0 |
    LC_ALL=C sort -z | xargs -0 -r sha256sum)
}
module_files_of > "$work/files-before"
# The sums are read before the download too: `go mod download` in Go's workspace mode writes a sum
# to go.work.sum for every module it downloads that no sums file records
# (cmd/go/internal/modcmd/download.go, "If we're in workspace mode, update go.work.sum"), so sums
# read after the download would pin whatever was downloaded.
(cd "$tree" && find . -name node_modules -prune -o \( -name go.sum -o -name go.work.sum \) -print0 |
  xargs -0 -r cat) > "$work/sums"

export GOROOT="${go%/bin/go}" GOMODCACHE="$work/cache" GOFLAGS=-modcacherw GOTOOLCHAIN=local \
  GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB= GONOPROXY= GOPRIVATE= \
  GOINSECURE= GOENV=off GOWORK= HOME="$work/home" GOPATH="$work/path"

cd "$tree"
# A build of this tree runs in the workspace the tree carries, and the workspace's own version
# choice can be higher than any one module's requirements, so both downloads run in both modes:
# the workspace's, for what a build of the tree resolves, and each module's own.
if [ -f go.work ]; then
  "$go" mod download
fi
while IFS= read -r mod; do
  (cd "${mod%/go.mod}" && GOWORK=off "$go" mod download)
done < <(find . -name node_modules -prune -o -name go.mod -print | LC_ALL=C sort)

module_files_of > "$work/files-after"
if ! diff "$work/files-before" "$work/files-after" >&2; then
  if [ "$mode" = checkout ]; then
    echo "$who: go mod download added or changed the module files above; the tree holds only modules the checked-in go.mod, go.work, go.sum and go.work.sum files name and pin, so commit what a download needs: for a module's go.mod or go.sum, run go mod tidy in that module; for go.work.sum, run go mod download all at the repository root with the checksum database on, as .github/scripts/check-go-work-sum.sh advises" >&2
    exit 1
  fi
  # A released commit: the files it carries are what they are, and the check below holds every
  # kept zip to its sums as they stood before this download.
  echo "$who: go mod download wrote the module files above; this tree is a released commit, so the sums it carries are the pins, and the zips are held to those" >&2
fi

# The tree of a checkout also serves the go commands .github/scripts/check-go-work-sum.sh runs,
# which read more than the downloads above. Nothing runs them over a released commit's tree.
if [ "$mode" = checkout ] && [ -f go.work ]; then
  cp -R "$tree" "$work/sync"
  (
    cd "$work/sync"
    "$go" list -m -f '{{if .Version}}{{.Path}} {{.Version}}{{end}}' all > "$work/selected"
    "$go" list -m -f '{{.Dir}}' > "$work/uses"

    # The check also downloads the worker image's workspace (go.work less the modules its
    # Dockerfile drops), which selects versions no download above reads. A workspace of any of
    # these modules selects, of each module, the highest version one of its modules alone selects,
    # so each zip go.work.sum pins of a version some module alone selects is downloaded, outside any
    # module, where go verifies it against sum.golang.org. The downloads above cached the go.mod of
    # each module's graph, so it is read with GOPROXY=off: go list -e lists a version whose .info
    # nothing downloaded, and hides a graph it cannot load, which go mod graph refuses first.
    while IFS= read -r dir; do
      (cd "$dir" && GOWORK=off GOPROXY=off "$go" mod graph > /dev/null &&
        GOWORK=off GOPROXY=off "$go" list -e -m -f '{{if .Version}}{{.Path}} {{.Version}}{{end}}' all)
    done < "$work/uses" | LC_ALL=C sort -u > "$work/selected-alone"
    if [ -f go.work.sum ]; then
      bash "$pinned" --pins go.work.sum | LC_ALL=C sort -u | LC_ALL=C comm -12 - "$work/selected-alone" |
        awk '{ print $1 "@" $2 }' > "$work/work-sum-zips"
      mkdir "$work/outside"
      (cd "$work/outside" && GOWORK=off xargs -r -a "$work/work-sum-zips" "$go" mod download)
    fi

    # The check's go work sync adds to each module's requirements, as go get would, every module
    # that provides a package to the module or to a test of any package it loads, at the version
    # the workspace selects, and so reads the go.mod of versions no build selects. The copy cannot
    # learn those modules without the sources, so it requires every module whose zip the module's
    # go.sum pins (go mod tidy keeps an h1: line for each of them) at the workspace's version, and
    # runs `go get go@<its go line>`, which loads that graph as the sync's edit does; what that go
    # get writes in the copy is dropped.
    while IFS= read -r dir; do
      [ -f "$dir/go.sum" ] || continue
      bash "$pinned" --pins "$dir/go.sum" |
        awk 'FILENAME == ARGV[1] { pinned[$1] = 1; next } $1 in pinned { print "-require=" $1 "@" $2 }' \
          - "$work/selected" > "$work/requires"
      cd "$dir"
      xargs -r -a "$work/requires" "$go" mod edit
      GOWORK=off "$go" get "go@$(sed -n 's/^go //p' go.mod)"
    done < "$work/uses"
  )
fi

download=$GOMODCACHE/cache/download
# The zip check is what holds the tree to the checked-in pins: go in module mode verifies a zip
# against sum.golang.org and writes no sum, so the module files' diff alone cannot see it.
(cd "$download" && find . -path ./sumdb -prune -o -type f -name '*.zip' -print) > "$work/zips"
if bash "$pinned" "$work/sums" "$work/zips" > "$work/unpinned"; then
  :
elif [ "$mode" = checkout ] || [ ! -s "$work/unpinned" ]; then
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

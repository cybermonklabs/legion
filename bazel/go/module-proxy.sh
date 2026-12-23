#!/usr/bin/env bash
# Downloads the Go modules a tree names and keeps them as a GOPROXY=file:// tree, holding every
# module to the tree's own checked-in sums. The one downloader of this repository: go_module_proxy
# (bazel/go/module_proxy.bzl) runs it over the workspace's module files, and over the go.sum files
# whose versions a move map's module_merge or the native clock test reads, and
# dispatch_release_source (packages/envoy/scripts/defs.bzl) over a release commit's whole tree.
#
#   bazel/go/module-proxy.sh <go> <go-module-pinned.sh> <tree> <out> <who> [<mode>]
#
# <tree> is a writable directory holding go.work, go.work.sum and each go.mod and go.sum at their
# paths from the repository's root; the workspace and released downloads run there, and the caller
# may delete it after. In sums mode it is any directory holding go.sum and go.work.sum files at any
# path, which the script only reads.
# <out> is the directory the proxy tree is written into. <who> names the caller in each refusal.
#
# The workspace and released modes download the workspace's modules at the root: a build of the
# tree runs in the workspace the tree carries, whose version choice can be higher than any one
# module's requirements, so a module-by-module download alone leaves a build short of the zip it
# resolves.
# Then each module's own, with GOWORK=off: in workspace mode each go.mod of the tree, which holds
# only the module files the caller names; in released mode each module go.work uses. A release's
# whole tree also holds modules no build of it reads, such as a test module whose go line can
# need a newer go than the SDK that go.work selects, which GOTOOLCHAIN=local refuses.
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
# <mode> is sums for go.sum and go.work.sum files that name more than any go.mod in the tree
# requires: the files that name the versions a module_merge map's go mod tidy can read
# (tools/moves/registry/inputs.bzl), such as a module that only a dependency's tests import. There
# the download fetches, in a module of its own that holds the sums so that go holds each file to
# them, the zip and go.mod of each version a line pins with h1:, and the go.mod alone of each
# version named by its go.mod line only.
#
# Every mode takes the sums as the tree holds them before the download: `go mod download` in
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
case $mode in
workspace | released | sums) ;;
*)
  echo "$who: mode is workspace, released or sums, not $mode" >&2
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
(cd "$tree" && find . -name node_modules -prune -o \( -name go.sum -o -name go.work.sum \) -print0 |
  xargs -0 -r cat) > "$work/sums"

export GOROOT="${go%/bin/go}" GOMODCACHE="$work/cache" GOFLAGS=-modcacherw GOTOOLCHAIN=local \
  GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB= GONOPROXY= GOPRIVATE= \
  GOINSECURE= GOENV=off GOWORK= HOME="$work/home" GOPATH="$work/path"

cd "$tree"
if [ "$mode" = sums ]; then
  # Each line's first two fields become a module@version argument of go: a line that is no go.sum
  # line, such as one whose first field starts with -, is refused here, and -- ends go's options.
  awk -v who="$who" 'NF && (NF != 3 || $1 ~ /^-/ || $2 !~ /^v/ || $3 !~ /^h1:/) {
    print who ": a sums file holds a line that is no go.sum line (<module> <version>[/go.mod] h1:<hash>): " $0 > "/dev/stderr"; bad = 1
  } END { exit bad }' "$work/sums" || exit 1
  mkdir -p "$work/sums-module"
  printf 'module sums\n' > "$work/sums-module/go.mod"
  cp "$work/sums" "$work/sums-module/go.sum"
  awk 'NF && $2 !~ /\/go\.mod$/ { print $1 "@" $2 }' "$work/sums" | LC_ALL=C sort -u > "$work/zip-versions"
  awk 'NF && $2 ~ /\/go\.mod$/ { sub("/go.mod$", "", $2); print $1 "@" $2 }' "$work/sums" | LC_ALL=C sort -u > "$work/mod-versions"
  (cd "$work/sums-module" && GOWORK=off xargs -r "$go" mod download -- < "$work/zip-versions")
  (cd "$work/sums-module" && GOWORK=off xargs -r "$go" list -m -json -- < "$work/mod-versions" > /dev/null)
else
  # A build of this tree runs in the workspace the tree carries, and the workspace's own version
  # choice can be higher than any one module's requirements, so both downloads run in these modes:
  # the workspace's, for what a build of the tree resolves, and each module's own (see above for
  # which modules each mode takes).
  if [ -f go.work ]; then
    "$go" mod download
  fi
  if [ "$mode" = released ]; then
    "$go" list -m -f '{{.Dir}}' > "$work/modules"
  else
    find . -name node_modules -prune -o -name go.mod -print | LC_ALL=C sort | sed 's|/go\.mod$||' > "$work/modules"
  fi
  while IFS= read -r mod; do
    (cd "$mod" && GOWORK=off "$go" mod download)
  done < "$work/modules"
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
elif [ "$mode" != released ] || [ ! -s "$work/unpinned" ]; then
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

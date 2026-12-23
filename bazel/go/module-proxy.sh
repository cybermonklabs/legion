#!/usr/bin/env bash
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
||||||| 31582146
# Downloads the Go modules a tree names and keeps them as a GOPROXY=file:// tree. The one
# downloader of this repository: go_module_proxy
# (bazel/go/module_proxy.bzl) runs it over the workspace's module files, and dispatch_release_source
# (packages/envoy/scripts/defs.bzl) over a release commit's whole tree.
#   bazel/go/module-proxy.sh <go> <go-module-pinned.sh> <tree> <out> <who> [<mode> [<skeleton> [<worker-drops>]]]
#
# <tree> is a writable directory holding go.work, go.work.sum and each go.mod and go.sum at their
# paths from the repository's root; the download runs there, and the caller may delete it after.
# <out> is the directory the proxy tree is written into. <who> names the caller in each refusal.
#
# All modes download the workspace's modules at the root: a build of the tree runs in the
# workspace the tree carries, whose version choice can be higher than any one module's
# requirements, so a module-by-module download alone leaves a build short of the zip it resolves.
# Then each module's own, with GOWORK=off: workspace and graph modes take every go.mod the
# caller supplied. Released mode takes only the modules go.work uses: the release tree can
# contain an unused module whose go line needs a newer SDK than go.work selected.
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
# In workspace and released modes it takes the sums as the tree holds them before the download:
# workspace mode writes a sum to go.work.sum for every module it downloads that no sums file
# records (cmd/go/internal/modcmd/download.go, "If we're in workspace mode, update go.work.sum"),
# so sums read after the download would pin whatever was downloaded. The zip check is what holds
# the tree to the commit's own pins: go in module mode verifies a zip against sum.golang.org and
# writes no sum, so the module files' diff alone cannot see it.
#
# In graph mode the consumer checks for missing sums, so the tree also keeps downloads that
# Go verified against the checksum database. The optional import skeleton lets tidy and sync
# fetch the modules their package resolution needs, using the original module files.
# The worker image has its own build list: worker-drops holds its go work edit flags.
=======
# Downloads the Go modules a tree names and keeps them as a GOPROXY=file:// tree. The one
# downloader of this repository: go_module_proxy
# (bazel/go/module_proxy.bzl) runs it over the workspace's module files, and dispatch_release_source
# (packages/envoy/scripts/defs.bzl) over a release commit's whole tree.
#   bazel/go/module-proxy.sh <go> <go-module-pinned.sh> <tree> <out> <who> [<mode> [<skeleton> [<worker-drops>]]]
#
# <tree> is a writable directory holding go.work, go.work.sum and each go.mod and go.sum at their
# paths from the repository's root, or in sums mode go.sum and go.work.sum files at any path; the
# downloads of the other modes run there, and the caller may delete it after.
# <out> is the directory the proxy tree is written into. <who> names the caller in each refusal.
#
# The workspace, released and graph modes download the workspace's modules at the root: a build
# of the tree runs in the workspace the tree carries, whose version choice can be higher than any
# one module's requirements, so a module-by-module download alone leaves a build short of the zip
# it resolves.
# Then each module's own, with GOWORK=off: workspace and graph modes take every go.mod the
# caller supplied. Released mode takes only the modules go.work uses: the release tree can
# contain an unused module whose go line needs a newer SDK than go.work selected.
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
# In workspace, released and sums modes it takes the sums as the tree holds them before the download:
# workspace mode writes a sum to go.work.sum for every module it downloads that no sums file
# records (cmd/go/internal/modcmd/download.go, "If we're in workspace mode, update go.work.sum"),
# so sums read after the download would pin whatever was downloaded. The zip check is what holds
# the tree to the commit's own pins: go in module mode verifies a zip against sum.golang.org and
# writes no sum, so the module files' diff alone cannot see it.
#
# In graph mode the consumer checks for missing sums, so the tree also keeps downloads that
# Go verified against the checksum database. The optional import skeleton lets tidy and sync
# fetch the modules their package resolution needs, using the original module files.
# The worker image has its own build list: worker-drops holds its go work edit flags.
>>>>>>> f18118e6
set -euo pipefail

go=$1
pinned=$2
tree=$3
out=$4
who=$5
mode=${6:-workspace}
skeleton=${7:-}
worker_drops=${8:-}
case $mode in
workspace | released | graph | sums) ;;
*)
  echo "$who: mode is workspace, released, graph or sums, not $mode" >&2
  exit 2
  ;;
esac

work=$(mktemp -d "${TMPDIR:-/tmp}/go-module-proxy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT

if [ "$mode" = graph ]; then
  download_args=(all)
  if [ -n "$skeleton" ]; then
    mkdir "$work/pristine"
    cp -RL "$skeleton/." "$work/pristine/"
    chmod -R u+w "$work/pristine"
    cp -R "$tree/." "$work/pristine/"
    chmod -R u+w "$work/pristine"
  fi
  if [ -n "$worker_drops" ]; then
    cp -R "$tree" "$work/worker"
  fi
else
  download_args=()
  module_files_of() {
    (cd "$tree" && find . -name node_modules -prune -o \( -name go.mod -o -name go.work -o -name go.sum -o -name go.work.sum \) -print0 |
      LC_ALL=C sort -z | xargs -0 -r sha256sum)
  }
  module_files_of > "$work/files-before"
  (cd "$tree" && find . -name node_modules -prune -o \( -name go.sum -o -name go.work.sum \) -print0 |
    xargs -0 -r cat) > "$work/sums"
fi

export GOROOT="${go%/bin/go}" GOMODCACHE="$work/cache" GOFLAGS=-modcacherw GOTOOLCHAIN=local \
  GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB= GONOPROXY= GOPRIVATE= \
  GOINSECURE= GOENV=off GOWORK= HOME="$work/home" GOPATH="$work/path"

cd "$tree"
<<<<<<< d00d0711341df8d9c0551ca3261a506646c8ac75
if [ -f go.work ]; then
  "$go" mod download "${download_args[@]}"
fi
if [ "$mode" = released ]; then
  "$go" list -m -f '{{.Dir}}' > "$work/modules"
||||||| 31582146
# Workspace version selection can choose a newer version than any one module's requirements.
if [ -f go.work ]; then
  "$go" mod download "${download_args[@]}"
fi
if [ "$mode" = released ]; then
  "$go" list -m -f '{{.Dir}}' > "$work/modules"
=======
if [ "$mode" = sums ]; then
  mkdir -p "$work/sums-module"
  printf 'module sums\n' > "$work/sums-module/go.mod"
  cp "$work/sums" "$work/sums-module/go.sum"
  awk 'NF >= 3 && $2 !~ /\/go\.mod$/ { print $1 "@" $2 }' "$work/sums" | LC_ALL=C sort -u > "$work/zip-versions"
  awk 'NF >= 3 && $2 ~ /\/go\.mod$/ { sub("/go.mod$", "", $2); print $1 "@" $2 }' "$work/sums" | LC_ALL=C sort -u > "$work/mod-versions"
  (cd "$work/sums-module" && GOWORK=off xargs -r "$go" mod download < "$work/zip-versions")
  (cd "$work/sums-module" && GOWORK=off xargs -r "$go" list -m -json < "$work/mod-versions" > /dev/null)
>>>>>>> f18118e6
else
  # Workspace version selection can choose a newer version than any one module's requirements.
  if [ -f go.work ]; then
    "$go" mod download "${download_args[@]}"
  fi
  if [ "$mode" = released ]; then
    "$go" list -m -f '{{.Dir}}' > "$work/modules"
  else
    find . -name node_modules -prune -o -name go.mod -print | LC_ALL=C sort | sed 's|/go\.mod$||' > "$work/modules"
  fi
  while IFS= read -r mod; do
    (cd "$mod" && GOWORK=off "$go" mod download "${download_args[@]}")
  done < "$work/modules"
  if [ -n "$worker_drops" ]; then
    (
      cd "$work/worker"
      mapfile -t drops < "$worker_drops"
      "$go" work edit "${drops[@]}"
      "$go" mod download all
    )
  fi

fi
download=$GOMODCACHE/cache/download
if [ "$mode" = graph ]; then
  if [ -n "$skeleton" ]; then
    cd "$work/pristine"
    while IFS= read -r dir; do
      [ -f "$dir/go.sum" ] || continue
      code=0
      (cd "$dir" && GOWORK=off GOCACHE="$work/gocache" "$go" mod tidy -diff) > "$work/tidy.diff" || code=$?
      if [ "$code" != 0 ] && [ ! -s "$work/tidy.diff" ]; then
        echo "$who: go mod tidy -diff in $dir failed with no diff" >&2
        exit 1
      fi
    done < "$work/modules"
    if [ -f go.work ]; then
      GOCACHE="$work/gocache" "$go" work sync
    fi
  fi
else
  module_files_of > "$work/files-after"
  if ! diff "$work/files-before" "$work/files-after" >&2; then
    if [ "$mode" = workspace ]; then
      echo "$who: go mod download added or changed the module files above; the tree holds only modules the checked-in go.mod, go.work, go.sum and go.work.sum files name and pin, so run go mod tidy and commit them" >&2
      exit 1
    fi
    echo "$who: go mod download wrote the module files above; this tree is a released commit, so the sums it carries are the pins, and the zips are held to those" >&2
  fi

  mkdir -p "$download"
  (cd "$download" && find . -path ./sumdb -prune -o -type f -name '*.zip' -print) > "$work/zips"
  if [ "$mode" = sums ] && [ ! -s "$work/zips" ]; then
    :
  elif bash "$pinned" "$work/sums" "$work/zips" > "$work/unpinned"; then
    :
  elif [ "$mode" != released ] || [ ! -s "$work/unpinned" ]; then
    echo "$who: the tree holds only modules the checked-in sums pin, so run go mod tidy where those modules are required and commit the sums" >&2
    exit 1
  else
    while IFS= read -r zip; do
      rm -f "$download/$zip"
    done < "$work/unpinned"
    echo "$who: dropped $(wc -l < "$work/unpinned") zips of modules this released commit's sums do not pin" >&2
  fi
fi

mkdir -p "$out"
cd "$download"
find . -path ./sumdb -prune -o -type f \( -name '*.mod' -o -name '*.zip' \) -print0 |
  xargs -0 -r cp --parents -t "$out"
find . -path ./sumdb -prune -o -type f -name '*.info' -print | while IFS= read -r info; do
  version=$(sed -n 's/^{"Version":"\([^"]*\)".*/\1/p' "$info")
  [ -n "$version" ] || {
    echo "$who: $info names no Version" >&2
    exit 1
  }
  mkdir -p "$out/${info%/*}"
  printf '{"Version":"%s"}\n' "$version" > "$out/$info"
done

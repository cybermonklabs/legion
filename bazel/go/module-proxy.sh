#!/usr/bin/env bash
set -euo pipefail

go=$1
pinned=$2
tree=$3
out=$4
who=$5
mode=${6:-workspace}
skeleton=${7:-}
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
  mkdir "$work/sources"
  cp -RL "$skeleton/." "$work/sources/"
  chmod -R u+w "$work/sources"
  cp -R "$tree/." "$work/sources/"
  chmod -R u+w "$work/sources"
else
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
if [ "$mode" = graph ]; then
  cd "$work/sources"
  code=0
  GOWORK=off GOCACHE="$work/gocache" "$go" mod tidy -diff > "$work/tidy.diff" || code=$?
  if [ "$code" != 0 ] && [ ! -s "$work/tidy.diff" ]; then
    echo "$who: go mod tidy -diff failed with no diff" >&2
    exit 1
  fi
elif [ "$mode" = sums ]; then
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

download=$GOMODCACHE/cache/download
if [ "$mode" != graph ]; then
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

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
trap 'chmod -R u+w "$work" 2>/dev/null || true; rm -rf "$work"' EXIT

if [ "$mode" != graph ]; then
  module_files_of() {
    (cd "$tree" && find . -name node_modules -prune -o \( -name go.mod -o -name go.work -o -name go.sum -o -name go.work.sum \) -print0 |
      LC_ALL=C sort -z | xargs -0 -r sha256sum)
  }
  module_files_of > "$work/files-before"
  (cd "$tree" && find . -name node_modules -prune -o \( -name go.sum -o -name go.work.sum \) -print0 |
    xargs -0 -r cat) > "$work/sums"
fi

export GOROOT="${go%/bin/go}" GOMODCACHE="$work/cache" GOFLAGS=-modcacherw GOTOOLCHAIN=local \
  GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org GONOSUMDB='' GONOPROXY='' GOPRIVATE='' \
  GOINSECURE='' GOENV=off GOWORK='' HOME="$work/home" GOPATH=''
export XDG_CONFIG_HOME="$HOME/.config"
mkdir -p "$XDG_CONFIG_HOME/go/telemetry"
echo off > "$XDG_CONFIG_HOME/go/telemetry/mode"

fetch_tries=3
fetch_wait=${GO_MODULE_PROXY_RETRY_WAIT:-5}
fetch_breaks='stream error|INTERNAL_ERROR|GOAWAY|connection reset|connection refused|network is unreachable|broken pipe|i/o timeout|TLS handshake timeout|unexpected EOF$|": EOF$|Client\.Timeout|client connection lost|server misbehaving|: (429|500|502|503|504) '
fetch() {
  local try=1 status what=$*
  [ "$1" != "$go" ] || what="go ${*:2}"
  while :; do
    status=0
    "$@" > "$work/fetch.out" 2> "$work/fetch.err" || status=$?
    if [ "$status" != 0 ] && [ "$try" -lt "$fetch_tries" ] &&
      ! grep -Eq 'checksum mismatch|SECURITY ERROR' "$work/fetch.err" && grep -Eq "$fetch_breaks" "$work/fetch.err"; then
      cat "$work/fetch.err" >&2
      echo "$who: $what broke off on the network on try $try of $fetch_tries; trying again" >&2
      try=$((try + 1))
      sleep "$fetch_wait"
      continue
    fi
    cat "$work/fetch.err" >&2
    cat "$work/fetch.out"
    if [ "$status" != 0 ]; then
      refused_pins >&2
      [ "$try" = 1 ] || echo "$who: $what failed on try $try of $fetch_tries" >&2
    fi
    return "$status"
  done
}

refused_pins() {
  local module version hash at
  awk '
    match($0, /verifying [^@ ]+@[^: ]+: checksum mismatch/) {
      if (m != "") print m, v, "-"
      s = substr($0, RSTART + 10, RLENGTH - 29)
      at = index(s, "@")
      m = substr(s, 1, at - 1)
      v = substr(s, at + 1)
      next
    }
    m != "" && $1 != "downloaded:" && /^\t.*:[ \t]+h1:[^ \t]*$/ { print m, v, $NF; m = "" }
    END { if (m != "") print m, v, "-" }
  ' "$work/fetch.err" | LC_ALL=C sort -u |
    while read -r module version hash; do
      if [ "$hash" = - ]; then
        printf '%s: go refused %s %s, and its output names no sums hash\n' "$who" "$module" "$version"
        continue
      fi
      # shellcheck disable=SC2016 # $1, $2 and the rest are awk's own
      at=$(cd "$tree" && find . -name node_modules -prune -o \( -name go.sum -o -name go.work.sum \) -print0 | LC_ALL=C sort -z |
        xargs -0 -r awk -v m="$module" -v v="$version" -v h="$hash" \
          '$1 == m && $2 == v && $3 == h { print substr(FILENAME, 3) ":" FNR ": go refused this pin of " m " " v ": its download does not match" }')
      if [ -n "$at" ]; then
        printf '%s\n' "$at"
      else
        printf '%s: go refused %s %s %s, and no sums file of the tree pins it\n' "$who" "$module" "$version" "$hash"
      fi
    done
}

if [ "$mode" = graph ]; then
  mkdir -p "$out" "$work/sources"
  cp -RL "${skeleton:?graph takes the import skeleton}/." "$work/sources/"
  chmod -R u+w "$work/sources"
  cp -R "$tree/." "$work/sources/"
  chmod -R u+w "$work/sources"
  cd "$work/sources"
  GOWORK=off GOCACHE="$work/gocache" fetch "$go" mod tidy -diff > "$out/tidy.diff" || [ -s "$out/tidy.diff" ] || {
    echo "$who: go mod tidy -diff failed with no diff" >&2
    exit 1
  }
  exit 0
fi

# Nothing here reads the module trees that go mod download unpacks. go takes a module directory that
# is there already, beside the zip and its .ziphash, as unpacked, so each version whose zip the sums
# pin gets an empty one first. This relies on the pinned Go's cache layout; look at it again when Go
# is updated.
LC_ALL=C awk 'NF == 3 && $3 ~ /^h1:/ && $1 ~ /^[A-Za-z0-9][A-Za-z0-9._~+\/-]*$/ && $1 !~ /\/\.\.?(\/|$)/ && $2 ~ /^v[A-Za-z0-9.+-]+$/ {
  s = $1 "@" $2; e = ""
  for (i = 1; i <= length(s); i++) { c = substr(s, i, 1); e = e (c ~ /[A-Z]/ ? "!" tolower(c) : c) }
  print e
}' "$work/sums" | (mkdir -p "$GOMODCACHE" && cd "$GOMODCACHE" && xargs -r -d '\n' mkdir -p --)
cd "$tree"
if [ "$mode" = sums ]; then
  awk -v who="$who" 'NF && (NF != 3 || $1 ~ /^-/ || $2 !~ /^v/ || $3 !~ /^h1:/) {
    print who ": a sums file holds a line that is no go.sum line (<module> <version>[/go.mod] h1:<hash>): " $0 > "/dev/stderr"; bad = 1
  } END { exit bad }' "$work/sums" || exit 1
  mkdir -p "$work/sums-module"
  printf 'module sums\n' > "$work/sums-module/go.mod"
  cp "$work/sums" "$work/sums-module/go.sum"
  awk 'NF && $2 !~ /\/go\.mod$/ { print $1 "@" $2 }' "$work/sums" | LC_ALL=C sort -u > "$work/zip-versions"
  awk 'NF && $2 ~ /\/go\.mod$/ { sub("/go.mod$", "", $2); print $1 "@" $2 }' "$work/sums" | LC_ALL=C sort -u > "$work/mod-versions"
  (cd "$work/sums-module" && GOWORK=off fetch xargs -r -a "$work/zip-versions" "$go" mod download --)
  (cd "$work/sums-module" && GOWORK=off fetch xargs -r -a "$work/mod-versions" "$go" list -m -json -- > /dev/null)
else
  if [ -f go.work ]; then
    fetch "$go" mod download
  fi
  if [ "$mode" = released ]; then
    fetch "$go" list -m -f '{{.Dir}}' > "$work/modules"
  else
    find . -name node_modules -prune -o -name go.mod -print | LC_ALL=C sort | sed 's|/go\.mod$||' > "$work/modules"
  fi
  while IFS= read -r mod; do
    (cd "$mod" && GOWORK=off fetch "$go" mod download)
  done < "$work/modules"
fi

download=$GOMODCACHE/cache/download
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
if [ "$mode" = workspace ] && [ -f go.mod ]; then
  # A test can build the root module in a go.work of its own. A workspace looks a package up in every
  # module of the graph whose path could hold it, also where go.mod and go.sum name no such module. Such
  # a module gives the build no package, and sum.golang.org vouches for its zip.
  mkdir "$work/graph"
  (cd "$work/graph" && GOWORK=off "$go" work init "$tree" && GOWORK="$work/graph/go.work" fetch "$go" mod download all)
fi

# Moved, not copied: the scratch lies beside the output, on the same disk, which would hold each
# zip twice.
mkdir -p "$out"
rm -rf -- "$download/sumdb"
find "$download" -mindepth 1 -maxdepth 1 -exec mv -t "$out" -- {} +
cd "$out"
find . -type f ! -name '*.mod' ! -name '*.zip' ! -name '*.info' -delete
find . -mindepth 1 -type d -empty -delete
find . -type f -name '*.info' -print | while IFS= read -r info; do
  version=$(sed -n 's/^{"Version":"\([^"]*\)".*/\1/p' "$info")
  [ -n "$version" ] || {
    echo "$who: $info names no Version" >&2
    exit 1
  }
  printf '{"Version":"%s"}\n' "$version" > "$info"
done

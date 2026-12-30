#!/usr/bin/env bash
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
  GOINSECURE='' GOENV=off GOWORK='' HOME="$work/home" GOPATH="$work/path"
export XDG_CONFIG_HOME="$HOME/.config"
mkdir -p "$XDG_CONFIG_HOME/go/telemetry"
echo off > "$XDG_CONFIG_HOME/go/telemetry/mode"

# The go commands below read proxy.golang.org and sum.golang.org, and go does not try a read again
# when the network breaks it off: in ci run 52580760472 (job 162701568257), proxy.golang.org ended a
# zip read with "stream error: ... INTERNAL_ERROR", and this action and the job failed with it.
# fetch runs one such command, and runs it again when its error output shows a network break and no
# failed verification: at most fetch_tries tries in all. Each try is a new go process over the same
# GOMODCACHE, so it reads what the try before did not finish, and go verifies each zip and go.mod
# against the same sums. A checksum mismatch is never tried again; fetch names the sums line whose
# hash go refused. Only the last try's output is kept. A break is matched at the end of go's line
# where its words also end a parse error: "unexpected EOF" ends a broken read, but a go.mod with an
# open quote reads "unexpected EOF in string".
fetch_tries=3
fetch_wait=${GO_MODULE_PROXY_RETRY_WAIT:-5}
fetch_breaks='stream error|INTERNAL_ERROR|GOAWAY|connection reset|connection refused|broken pipe|i/o timeout|TLS handshake timeout|unexpected EOF$|": EOF$|Client\.Timeout|client connection lost|temporary failure in name resolution|server misbehaving|: (429|500|502|503|504) '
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

# For each module version go refused with a checksum mismatch in fetch's last try, the sums line that
# pins it with the hash go refused, as <file>:<line> below the tree. go prints that hash on the line
# after "verifying <module>@<version>: checksum mismatch" and "downloaded:", as "<sums file>: h1:...";
# another sums line may pin the same version with the hash go downloaded, and is not named.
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
  : "${skeleton:?graph takes the import skeleton}" "${worker_drops:?graph takes the -dropuse flags}"
  export GOCACHE="$work/gocache"
  refuse() { echo "$who: $*" >&2; exit 1; }
  uses_of() {
    "$go" work edit -json go.work | sed -n 's/^[[:space:]]*"DiskPath": "\(.*\)",\{0,1\}$/\1/p'
  }

  cd "$tree"
  mkdir -p "$out/root" "$out/worker" "$work/pristine" "$work/worker"
  uses_of > "$out/root/uses"
  while IFS= read -r dir; do
    [[ $dir != /* && /$dir/ != */../* ]] || refuse "go.work: use path must stay inside the workspace: $dir"
  done < "$out/root/uses"
  cp -RL "$skeleton/." "$work/pristine/"
  chmod -R u+w "$work/pristine"
  cp -R . "$work/pristine/"
  chmod -R u+w "$work/pristine"

  cp go.work go.work.sum "$work/worker/"
  mapfile -t drops < "$worker_drops"
  (cd "$work/worker" && "$go" work edit "${drops[@]}" && uses_of) > "$out/worker/uses"
  while IFS= read -r dir; do
    mkdir -p "$work/worker/$dir"
    cp "$dir/go.mod" "$work/worker/$dir/"
    [ ! -f "$dir/go.sum" ] || cp "$dir/go.sum" "$work/worker/$dir/"
  done < "$out/worker/uses"

  download_all() {
    cd "$1"
    fetch "$go" mod download all || refuse "go mod download all could not finish in the $2 workspace"
    cp go.work.sum "$out/$2/"
  }
  (download_all "$tree" root)
  (download_all "$work/worker" worker)

  find . -name go.mod -print | LC_ALL=C sort | sed 's|/go\.mod$||' > "$work/modules"
  while IFS= read -r dir; do
    (cd "$dir" && GOWORK=off fetch "$go" mod download all) || refuse "GOWORK=off go mod download all could not finish in $dir"
  done < "$work/modules"
  cd "$work/pristine"
  while IFS= read -r dir; do
    mkdir -p "$out/modules/$dir"
    diff=$out/modules/$dir/tidy.diff
    : > "$diff"
    [ -f "$dir/go.sum" ] || continue
    (cd "$dir" && GOWORK=off fetch "$go" mod tidy -diff) > "$diff" || [ -s "$diff" ] ||
      refuse "go mod tidy -diff in $dir failed with no diff"
  done < "$work/modules"
  fetch "$go" work sync || refuse 'go work sync could not finish'
  while IFS= read -r dir; do
    cp "$dir/go.mod" "$out/modules/$dir/"
  done < "$out/root/uses"
  exit 0
fi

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

mkdir -p "$out"
(cd "$download" && find . -path ./sumdb -prune -o -type f \( -name '*.mod' -o -name '*.zip' \) -print0 |
  xargs -0 -r cp --parents -t "$out")
cd "$download"
find . -path ./sumdb -prune -o -type f -name '*.info' -print | while IFS= read -r info; do
  version=$(sed -n 's/^{"Version":"\([^"]*\)".*/\1/p' "$info")
  [ -n "$version" ] || {
    echo "$who: $info names no Version" >&2
    exit 1
  }
  mkdir -p "$out/${info%/*}"
  printf '{"Version":"%s"}\n' "$version" > "$out/$info"
done

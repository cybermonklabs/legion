#!/usr/bin/env bash
set -euo pipefail
abs() { case $1 in /*) printf '%s' "$1" ;; *) printf '%s/%s' "$PWD" "$1" ;; esac; }
go=$(abs "$1") workspace_proxy=$(abs "$2") go_licenses=$(abs "$3") collector=$4
manifest=$5 module=$6 arch=$7 license=$(abs "$8") out=$(abs "$9")
shift 9
work=$(mktemp -d)
trap 'chmod -R u+w "$work"; rm -rf "$work"' EXIT
while IFS=$'\t' read -r input path; do
  mkdir -p "$work/src/$(dirname "$path")"
  cp -- "$input" "$work/src/$path"
done < "$manifest"
sdk=${go%/bin/*}
goroot=$work/goroot
mkdir -p "$work/home" "$goroot"
for path in bin pkg src; do ln -s "$sdk/$path" "$goroot/$path"; done
ln -s "$license" "$goroot/LICENSE"
export GOROOT=$goroot PATH=$goroot/bin:/usr/bin:/bin HOME=$work/home \
  XDG_CACHE_HOME=$work/cache GOCACHE=$work/gocache GOMODCACHE=$work/modules GOPATH=$work/gopath \
  GOENV=off GOFLAGS='-mod=readonly -modcacherw' GOTOOLCHAIN=local GOSUMDB=off \
  GOPROXY=file://$workspace_proxy CGO_ENABLED=0 GOOS=linux GOARCH=$arch LC_ALL=C \
  GO_LICENSES=$go_licenses
cd "$work/src/$module"
sh "$work/src/$collector" "$out" "$@"

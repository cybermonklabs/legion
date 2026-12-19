#!/bin/sh
# The warm module cache serves a go whose GOMODCACHE is the image's own, as a `docker run` with no
# pod's GOMODCACHE has it, though the cache holds each module's .mod, .zip and .info alone and no
# .ziphash beside its zip. In a scratch module that requires one module the cache holds, one that
# requires no other, offline (GOPROXY=off; GOSUMDB=off, since a go with the image's GOMODCACHE
# asks sum.golang.org for a checksum its go.sum lacks), `go list -m all` lists it, and
# `go mod download` of it hashes its zip as a build does.
set -eu
scratch="$(mktemp -d)"
modcache=/home/legion/go/pkg/mod
download=$modcache/cache/download
export GOMODCACHE="$modcache" GOPROXY=off GOSUMDB=off GOFLAGS=-mod=mod GOTOOLCHAIN=local \
  GOCACHE="$scratch/gocache" XDG_CONFIG_HOME="$scratch/config"
module='' version=''
for zip in $(find "$download" -path '*/@v/*.zip' | LC_ALL=C sort); do
  if ! grep -q '^require' "${zip%.zip}.mod"; then
    escaped=${zip#"$download"/}
    module=$(printf '%s\n' "${escaped%/@v/*}" | sed 's/!\(.\)/\U\1/g')
    version=$(basename "$zip" .zip)
    break
  fi
done
[ -n "$module" ] || { echo "gomodcache: no module of $download requires no other" >&2; exit 1; }
echo "gomodcache: $module $version, from $download"
mkdir "$scratch/probe"
cd "$scratch/probe"
go mod init example.invalid/probe
go mod edit -require="$module@$version"
listed="$(go list -m all)"; echo "$listed"
printf '%s\n' "$listed" | grep -qx "$module $version"
go mod download "$module@$version"
grep -q "^$module $version h1:" go.sum
rm -rf "$scratch"

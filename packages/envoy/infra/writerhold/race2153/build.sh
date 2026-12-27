#!/usr/bin/env bash
# The action of race_2153_binaries (race.bzl).
#
# Usage (the rule writes it):
#   build.sh <go> <cc> <zig> <proxy> <tree> <module> <output> <package>...
#
# It takes no flags of packages/envoy/scripts/nats-server-stamp.sh: they stamp the commit of the
# nats-server that go.mod links, and this build links v2.15.3, whose servers announce no commit.
set -euo pipefail

nats_server=github.com/nats-io/nats-server/v2
version=v2.15.3

go=$(readlink -f "$1")
export CC=$PWD/$2 LEGION_ZIG=$PWD/$3
proxy=$PWD/$4
tree=$PWD/$5
module=$6
output=$PWD/$7
shift 7

work=$(mktemp -d "$PWD/race2153.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$output"
cp -RL -- "$tree" "$work/src"

export PATH="${go%/*}:$PATH" GOROOT="${go%/bin/go}"
export HOME=$work/home TMPDIR=$work/tmp TEST_TMPDIR=$work
export GOMODCACHE=$work/modcache GOCACHE=$work/cache GOPATH=$work/path
export GOPROXY=file://$proxy GOSUMDB=off GOENV=off GOTOOLCHAIN=local GOWORK=off CGO_ENABLED=1
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
# Two compiles of two threads each: the four CPUs the action claims (race.bzl), so the tests that
# run beside it keep theirs.
export GOMAXPROCS=2

cd "$work/src/$module"
cp go.mod go.sum "$work/"
chmod u+w "$work/go.mod" "$work/go.sum"
go mod edit -modfile="$work/go.mod" -replace="$nats_server=$nats_server@$version"
export GOFLAGS="-modcacherw -mod=mod -modfile=$work/go.mod"
linked=$(go list -m -f '{{with .Replace}}{{.Path}} {{.Version}}{{end}}' "$nats_server")
if [[ $linked != "$nats_server $version" ]]; then
  echo "build.sh: the build links $nats_server replaced by '$linked', not by $version" >&2
  exit 1
fi

go test -race -c -trimpath -buildvcs=false -o "$output/" "$@"
for package in "$@"; do
  binary=${package%/}
  binary=${binary##*/}.test
  if [ ! -x "$output/$binary" ]; then
    echo "build.sh: go test -c wrote no $binary for $package" >&2
    exit 1
  fi
done

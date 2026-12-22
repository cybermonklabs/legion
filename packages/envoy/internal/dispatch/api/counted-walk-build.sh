#!/usr/bin/env bash
# The action of counted_walk_binary (counted-walk.bzl): builds the test binary of the package it
# names, as countedWalkBinary builds it under go test (spec_form_terms_counted_test.go): `go test -c
# -vet=off -covermode=atomic -coverpkg=<coverpkg>`, so the counted tests run it and build none
# within their deadline.
#
# Usage (the rule writes it):
#   counted-walk-build.sh <go> <proxy> <files> <output> <package> <coverpkg>
# <go> is the rules_go SDK's go; <proxy> the declared module tree (@go_module_proxy); <files> a file
# listing every declared input, one path from the execution root a line, each copied under that
# path; <output> the declared binary; <package> the package's directory from the root; <coverpkg>
# the packages to count, comma-separated.
#
# Go runs with a HOME, a build cache and a module cache of the action's own, and reads every module
# from the declared tree (GOPROXY=file://, GOSUMDB off: go.sum pins each): no step reaches the
# network. The build takes -trimpath: the work directory is a fresh mktemp path, which Go would
# otherwise write into the binary, so two builds of one input would give two digests and the tests
# that read it would run again.
set -euo pipefail

go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
files=$3
output=$PWD/$4
package=$5
coverpkg=$6

work=$(mktemp -d "$PWD/counted-walk.XXXXXX")
# Go's module cache is read-only unless -modcacherw; rm needs the write bit throughout.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
ws=$work/ws
mkdir -p "$ws" "$work/home" "$work/tmp"
tar -c -h -T "$files" -f - | tar -x -C "$ws" -f -

export HOME=$work/home
export TMPDIR=$work/tmp
export GOROOT=${go%/bin/go}
# The package needs no C code, and the action declares no C compiler: with cgo off, no undeclared
# host compiler or libc takes part in a build the cache keys only on its declared inputs.
export CGO_ENABLED=0
export GOCACHE=$work/go-build
export GOMODCACHE=$work/go-mod
export GOPATH=$work/go
export GOFLAGS=-modcacherw
export GOTOOLCHAIN=local
export GOPROXY=file://$proxy
export GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''

"$go" -C "$ws/$package" test -c -trimpath -vet=off -covermode=atomic -coverpkg="$coverpkg" -o "$output" .

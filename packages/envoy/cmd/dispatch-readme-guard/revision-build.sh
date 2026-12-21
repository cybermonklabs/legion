#!/usr/bin/env bash
# The action of dispatch_revision_build (revisions.bzl): builds envoy-dispatch, ./cmd/dispatch, from
# one revision's packages/envoy, as dispatch-readme-guard reads its tables (settings, openapi,
# mounted-paths).
#
# Usage (the rule writes it):
#   revision-build.sh <go> <proxy> <tree> <output>
# <go> is the rules_go SDK's go; <proxy> the revision's module tree (a go_module_proxy of its go.mod
# and go.sum); <tree> the revision's packages/envoy as a tar (revisions.sh); <output> the binary.
#
# Go builds the module alone (GOWORK=off), with a HOME, a build cache and a module cache of the
# action's own, and reads every module from the declared tree (GOPROXY=file://, GOSUMDB off: go.sum
# pins each): no step reaches the network. The build takes -trimpath, so the scratch path is not in
# the binary, -buildvcs=false, as the tree holds no repository, and runs without cgo, so no
# undeclared host compiler or libc takes part. Each path is the action's own, under its working
# directory, with no link resolved, so every file go reads is one the action declares.
set -euo pipefail

go=$PWD/$1
proxy=$PWD/$2
tree=$PWD/$3
output=$PWD/$4

work=$(mktemp -d "$PWD/revision-build.XXXXXX")
# Go's module cache is read-only unless -modcacherw; rm needs the write bit throughout.
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/envoy" "$work/home" "$work/tmp"
tar -xf "$tree" -C "$work/envoy"

export HOME=$work/home
export TMPDIR=$work/tmp
export GOROOT=${go%/bin/go}
export CGO_ENABLED=0
export GOCACHE=$work/go-build
export GOMODCACHE=$work/go-mod
export GOPATH=$work/go
export GOFLAGS=-modcacherw
export GOTOOLCHAIN=local
export GOWORK=off
export GOPROXY=file://$proxy
export GOSUMDB=off
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE='' GOENV=off

"$go" -C "$work/envoy" build -trimpath -buildvcs=false -o "$output" ./cmd/dispatch

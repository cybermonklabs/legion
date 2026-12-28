#!/usr/bin/env bash
set -euo pipefail
scratch=${1:?scratch}
repo=${2:?repo}
pristine=${3:?prebuilt plain fixture}
mkdir -p "$scratch/two-builds" "$scratch/build-go"
ln -s -- "$pristine/plain" "$scratch/two-builds/plain"
env -u GOFLAGS GOTMPDIR="$scratch/build-go" GOMAXPROCS=7 go -C "$repo/packages/envoy" build -p 4 -tags=testhooks -ldflags '-X main.buildCommit=decisions-build-b' -o "$scratch/two-builds/decisions-b" ./cmd/dispatch
jq -nc '[
  {command:"envoy-dispatch",binaries:[{flags:["-tags","testhooks"],path:"plain"}]},
  {command:"envoy-dispatch-decisions-b",binaries:[{flags:["-tags","testhooks","-ldflags","-X main.buildCommit=decisions-build-b"],path:"decisions-b"}]}
]' | tee "$scratch/two-builds/binaries.json"

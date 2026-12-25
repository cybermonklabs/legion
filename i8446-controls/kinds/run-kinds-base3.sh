#!/usr/bin/env bash
# run-kinds-base2.sh <kit>=<Test or Test/subtest pattern>[,<tags>] ...: as run-kinds-base.sh; a pattern holding "/" goes to -run as given.
set -uo pipefail
T=/legion/scratch/tmp/i8446
W=$T/wt-kbase
L=$T/kinds-runs
mkdir -p "$L"
export CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1
for spec in "$@"; do
  kit=${spec%%=*}
  rest=${spec#*=}
  test=${rest%%,*}
  tags=""
  [ "$rest" != "$test" ] && tags="-tags ${rest#*,}"
  git -C "$W" checkout -q -- packages/envoy && git -C "$W" clean -fdq packages/envoy
  git -C "$W" apply "$T/kind-$kit.patch" || { echo "$kit: does not apply"; continue; }
  sha=$(sha256sum < "$T/kind-$kit.patch" | cut -c1-64)
  log=$L/$kit-base-r${RUN_N:-1}.log
  t0=$(date +%s)
  run="^$test$"
  case "$test" in */*) run=$test ;; esac
  echo "== $kit sha256 $sha base $(git -C "$W" rev-parse --short=12 HEAD) test $test $tags start $(date -u +%FT%TZ)"
  # shellcheck disable=SC2086
  (cd "$W/packages/envoy" && flock "$T/compile.lock" go test -race -count=1 -v -timeout 5m $tags -run "$run" ./cmd/listener) > "$log" 2>&1
  echo "$kit exit=$? $(( $(date +%s) - t0 ))s end $(date -u +%FT%TZ)"
  grep -E 'FORCED|_test.go:[0-9]+:|--- (PASS|FAIL)|^(ok|FAIL)[[:space:]]|WARNING: DATA RACE|panic:|could not reach NATS' "$log" | cut -c1-300
done
git -C "$W" checkout -q -- packages/envoy && git -C "$W" clean -fdq packages/envoy

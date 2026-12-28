#!/usr/bin/env bash
here=$(cd "$(dirname "$0")" && pwd); root=$(cd "$here/.." && pwd); cd "$root/packages/envoy" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
fail=0
step() { local name=$1; shift; echo "=== $name"; "$@" >"/tmp/step.log" 2>&1; local s=$?
  grep -E '^ *--- FAIL|_test.go:[0-9]+:|^(FAIL|ok|panic)|\.go:[0-9]+:[0-9]+:|cannot use|undefined' /tmp/step.log | cut -c1-600; [ $s = 0 ] || { fail=1; tail -5 /tmp/step.log | cut -c1-400; }; echo "=== $name: exit $s"; }
changed="./internal/cipher/sessionpath/ ./internal/cipher/api/ ./internal/cipher/natscallout/ ./internal/lint/itemwriters/ ./internal/lint/projectionwrites/ ./listenerwire/native/"
echo "gofmt: [$(gofmt -l internal/cipher/sessionpath internal/cipher/api internal/cipher/natscallout internal/lint/itemwriters internal/lint/projectionwrites listenerwire/native cmd/cipherd)]"
step vet go vet $changed ./cmd/cipherd
step vet-testhooks go vet -tags testhooks $changed ./cmd/cipherd
go run ./cmd/cipher-refgen --refusals ../.. > /tmp/refusals.json 2>/tmp/refgen.err; echo "refgen exit $?"; diff cmd/cipher-refgen/testdata/refusals.json /tmp/refusals.json && echo "refusals.json is the one that refgen writes"
step packages go test -tags testhooks -count=1 -timeout 15m $changed ./internal/lint/... ./cmd/cipher-refgen
step packages-production go test -count=1 -timeout 15m $changed ./cmd/cipher-refgen
live="^($(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(.*/\1/p' cmd/cipherd/session_paths*_live_test.go cmd/cipherd/login_database_live_test.go cmd/cipherd/stored_sessions_test.go | paste -sd'|'))\$"
echo "live: $live"
go test -count=1 -timeout 40m -v -run "$live" ./cmd/cipherd >/tmp/live.log 2>&1; s=$?; [ $s = 0 ] || fail=1
grep -E '^--- |^ *--- (FAIL|SKIP)|^(FAIL|ok|panic)|this run shows|_test.go:[0-9]+: .*(want|FAIL)' /tmp/live.log | cut -c1-500; echo "=== live: exit $s"
cp "$here/zz_use_test.go.txt" cmd/cipherd/zz_use_test.go
go test -count=1 -timeout 10m -v -run '^TestZZUseTheFence$' ./cmd/cipherd 2>&1 | grep -A2 -E 'USE |^(---|ok|FAIL)' | cut -c1-900
rm cmd/cipherd/zz_use_test.go
"$here/run.sh"
exit $fail

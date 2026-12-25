#!/usr/bin/env bash
# The write guards, the analyzers and code-rules on the big-1 rehearsal merge (wtB).
set -uo pipefail
S=/legion/scratch/tmp/i7304-final.mRjVoo
W=$S/wtB
D=$S/checks
mkdir -p "$D"
exec 9>/legion/scratch/tmp/i7304-go.lock
flock 9
export GOMAXPROCS=2 GOFLAGS=-p=2
export DISPATCH_TEST_DATABASE_URL='postgres://legion_test@127.0.0.1:5433/postgres?sslmode=disable'
cd "$W/packages/envoy" || exit 1
guards='^(TestEveryV2WriteRouteDeclaresWriteConflict|TestTheExternalCallCheckSeesWhatItGuards|TestTheConnectionCheckSeesWhatItGuards|TestNoServerCodeTakesAStoreTransactionsConnection|TestTheOneWayInCheckSeesWhatItGuards|TestTheReworkCheckSeesWhatItGuards|TestNoCallLeavesPostgresInsideAWriteTransaction|TestEveryPlaceANewAttemptDoesAgainHasItsReason|TestEveryWriteTransactionComesFromTheType)$'
go test -count=1 -timeout 40m -v -run "$guards" ./internal/dispatch/api > "$D/r-guards.log" 2>&1
printf 'guards exit=%s PASS=%s FAIL=%s\n' "$?" "$(grep -cE '^--- PASS' "$D/r-guards.log")" "$(grep -cE '^--- FAIL' "$D/r-guards.log")"
grep -E '^\s*--- FAIL|_test\.go:[0-9]+: ' "$D/r-guards.log" | grep -v storetest | cut -c1-400 | head -n 40
go test -count=1 -timeout 20m ./internal/lint/lockwaits ./internal/lint/keyedwrite ./internal/lint/dispatchboundary > "$D/r-lints.log" 2>&1
printf 'lints exit=%s\n' "$?"; grep -E '^(--- FAIL|ok|FAIL)|_test\.go:[0-9]+: ' "$D/r-lints.log" | cut -c1-300 | head -n 20
go run ./cmd/code-rules ./internal/dispatch/push ./internal/dispatch/api ./internal/dispatch/delivery ./internal/dispatch/routes ./internal/dispatch/store > "$D/r-code-rules.log" 2>&1
printf 'code-rules exit=%s\n' "$?"; cut -c1-300 "$D/r-code-rules.log" | head -n 20

#!/usr/bin/env bash
# Writer-hold named regression proof. Exit 0 pass, 1 fail, 2 UNKNOWN.
set -euo pipefail
[ -n "${BROKER_TEST_DATABASE_URL:-}" ] || { echo "UNKNOWN: BROKER_TEST_DATABASE_URL is unset, so 24 rows would skip" >&2; exit 2; }
d=$(mktemp -d); exp=$d/exp
printf '%s\n' \
  'buckets TestHoldBackupAndRestoreThroughJsm' 'buckets TestHoldBypassRenamedBinary' \
  'buckets TestHoldBypassUnheldRestore' 'buckets TestHoldBypassUnlistedMachine' \
  'buckets TestHoldBypassWriterAfterTheProof' 'buckets TestHoldPreflightAnInterruptedRestore' \
  'buckets TestHoldTheRestoresOneRerun' \
  'writerhold TestHoldAHeldConnectionExpires' 'writerhold TestHoldARestartPastItsLimit' \
  'writerhold TestHoldASecondHoldAndStaleIds' 'writerhold TestHoldAServerThatKeepsItsId' \
  'writerhold TestHoldASubstitutionIsNotLiteral' 'writerhold TestHoldAbort' \
  'writerhold TestHoldCutoverRecordsOnlyUnderTheHold' 'writerhold TestHoldDiscovery' \
  'writerhold TestHoldEveryExitAfterAnIntentWritesItsStop' 'writerhold TestHoldEveryRowIsSigned' \
  'writerhold TestHoldIncompleteLists' 'writerhold TestHoldMessageSchedules' \
  'writerhold TestHoldNothingTrustedIsInNATS' 'writerhold TestHoldOnlyTheOperatorMovesTheHold' \
  'writerhold TestHoldPreflightAnAbsentBucket' 'writerhold TestHoldPreflightNoEnvoyMove' \
  'writerhold TestHoldReadAFailureAfterHeldIsUnknown' \
  'writerhold TestHoldReadTheRedTeamsSchedule' 'writerhold TestHoldReadUnknownAdmitsOnlyTheOperator' \
  'writerhold TestHoldRefusesASessionIdWithADot' 'writerhold TestHoldRefusesEveryOtherWriter' \
  'writerhold TestHoldReleaseRefusedUntilComplete' 'writerhold TestHoldReleasesWrite' \
  'writerhold TestHoldReportABlindReadingIsUnknown' 'writerhold TestHoldReportAFiniteTransient' \
  'writerhold TestHoldReportAPausedOperatorConnect' 'writerhold TestHoldReportASecondOperator' \
  'writerhold TestHoldReportAnAuthReplicaNotHoldAware' 'writerhold TestHoldReportContinuousChurn' \
  'writerhold TestHoldReportOnlyTheCallerAndTheAuthService' 'writerhold TestHoldReportPagesPastOneServersLimit' \
  'writerhold TestHoldReportTheCallerAfterItsReconnect' 'writerhold TestHoldRestoreARowLostOutsideAHold' \
  'writerhold TestHoldSources' 'writerhold TestHoldStaticUsers' \
  'writerhold TestHoldTheConfigurationBinding' 'writerhold TestHoldThePostcheck' \
  'writerhold TestHoldThePreconditionReads' 'writerhold TestHoldTheProbe' \
  'writerhold TestHoldTheReadFlag' 'writerhold TestHoldTheRender' \
  'writerhold TestHoldTheReplySubject' 'writerhold TestHoldTheResidualByRawClients' \
  'writerhold TestHoldTheStreamsCommands' 'writerhold TestHoldWritersInsideTheServer' \
  | sort > "$exp"
names="^($(cut -d' ' -f2 "$exp" | paste -sd'|'))\$"
judge() { # $1: one run's go test -json log; $2: the go test exit status
  if [ "$2" -ne 0 ]; then
    jq -r 'select(.Action=="fail") | "FAIL \(.Package|split("/")|last) \(.Test // "(the package: its build, setup or TestMain)")"' "$1" >&2
    echo "go test exited $2 ($1)" >&2; exit 1
  fi
  jq -r 'select(.Action=="pass" and (.Test // "") != "" and ((.Test|contains("/"))|not))
         | "\(.Package|split("/")|last) \(.Test)"' "$1" | sort > "$1.got"
  [ -s "$1.got" ] || { echo "UNKNOWN: no test passed in $1" >&2; exit 2; }
  diff "$exp" "$1.got"
}
rc=0; go test -C packages/envoy/infra ./writerhold/ ./buckets/ -run "$names" -count=1 -timeout 40m -json > "$d/linked.log" || rc=$?
judge "$d/linked.log" "$rc"
m=$d/m2153; mkdir "$m"; cp packages/envoy/infra/go.mod packages/envoy/infra/go.sum "$m"/
GOWORK=off go get -C packages/envoy/infra -modfile="$m/go.mod" github.com/nats-io/nats-server/v2@v2.15.3
go mod edit -replace=github.com/antithesishq/antithesis-sdk-go=github.com/antithesishq/antithesis-sdk-go@v0.9.0-default-no-op "$m/go.mod"
GOWORK=off go list -C packages/envoy/infra -modfile="$m/go.mod" -mod=mod -deps -test ./writerhold/ ./buckets/ > /dev/null
[ "$(GOWORK=off go list -C packages/envoy/infra -modfile="$m/go.mod" -m github.com/nats-io/nats-server/v2)" = 'github.com/nats-io/nats-server/v2 v2.15.3' ] \
  || { echo "UNKNOWN: the 2.15.3 copy does not link nats-server v2.15.3" >&2; exit 2; }
rc=0; GOWORK=off GOFLAGS="-modfile=$m/go.mod" go test -C packages/envoy/infra ./writerhold/ ./buckets/ -run "$names" -count=1 -timeout 40m -json > "$d/2153.log" || rc=$?
judge "$d/2153.log" "$rc"
# forced-order.sh runs `go test -v` (its run_forced_order_tests), which prints `--- PASS: <name> (<time>)`
# at the start of a line for each top-level test that passed. GOFLAGS is set here, so a caller's
# GOFLAGS (a -json would turn those lines into JSON events) cannot change what the loop reads.
for v in 2.15.1 2.10.29 2.15.3; do
  out=$(GOFLAGS=-p=4 GO_TEST_TIMEOUT=40m bash packages/envoy/scripts/forced-order.sh -C packages/envoy/infra -server "$v" ./writerhold/)
  # A run that printed no top-level result at all measured nothing: UNKNOWN, not a verdict.
  [ "$(grep -cE '^--- (PASS|FAIL|SKIP): TestForcedOrder' <<<"$out")" -gt 0 ] \
    || { echo "UNKNOWN: forced-order.sh printed no TestForcedOrder result on $v" >&2; exit 2; }
  for t in TestForcedOrderHoldACreateAcrossTheRestart TestForcedOrderHoldAKVWriteAcrossTheRestart \
           TestForcedOrderHoldBucketBarrierAcrossTheRestart TestForcedOrderHoldBucketBarrierWithinOneTerm \
           TestForcedOrderHoldBucketBarrierLeaderChange; do
    [ "$(grep -c "^--- PASS: $t (" <<<"$out")" -eq 1 ] || { echo "$t did not pass exactly once on $v" >&2; exit 1; }
  done
done

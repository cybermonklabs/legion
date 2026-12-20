#!/usr/bin/env bash
# Round 4's pod checks at the working copy before the candidate commit: formatting, both vets, Gazelle,
# the bus tests whose text changed under -race, and the listener tests whose text changed, without
# -race (the pod cannot hold that binary), one at a time under the shared compile lock.
set -u
T=/legion/scratch/tmp/i8446
W=/legion/workspaces/cybermonklabs/legion/infra-8446
E=$W/packages/envoy
O=$T/r4/cand-pod
mkdir -p "$O"
S=$O/summary.txt
: >"$S"
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN GOGC=20 GOMAXPROCS=2
log() { echo "$(date -u +%FT%TZ) $*" | tee -a "$S"; }
lk() { flock "$T/compile.lock" "$@"; }
step() { # <name> <dir> <command...>
	local name=$1 dir=$2 s code
	shift 2
	s=$(date +%s)
	(cd "$dir" && lk "$@") >"$O/$name.log" 2>&1
	code=$?
	log "$name exit=$code $(($(date +%s) - s))s"
}
named() { # <label> <binary> <dir> <test>
	local s code
	s=$(date +%s)
	(cd "$3" && lk "$2" -test.run "^$4\$" -test.count=1 -test.v -test.parallel=2 -test.timeout=15m) >"$O/$1-$4.log" 2>&1
	code=$?
	log "$1 $4 exit=$code $(($(date +%s) - s))s races=$(grep -c 'WARNING: DATA RACE' "$O/$1-$4.log") $(grep -E -- "^--- (PASS|FAIL|SKIP): $4 " "$O/$1-$4.log" | head -1)"
	[ "$code" = 0 ] || grep -E '_test\.go:[0-9]+: ' "$O/$1-$4.log" | head -5 | tee -a "$S"
}
log "gofmt: $(gofmt -l "$E/cmd/listener" "$E/internal/bus" | paste -sd ' ')"
step vet "$E" go vet -p=1 ./cmd/listener/ ./internal/bus/
step vet-natslive "$E" go vet -p=1 -tags natslive ./cmd/listener/
step gazelle "$W" bazel --output_user_root="$T/bazel" --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle
(cd "$W" && bazel --output_user_root="$T/bazel" shutdown) >/dev/null 2>&1
log "after gazelle, BUILD files changed against 2d61dfcf: $(cd "$W" && git diff --name-only 2d61dfcfe6ee -- '*BUILD.bazel' | paste -sd ' ')"
step compile-bus-race "$E" env CGO_ENABLED=1 go test -race -p=1 -c -o "$T/r4-cand-bus.test" ./internal/bus/
for n in TestAWindowSendPastThePhysicalLimitIsRefusedBeforeItsPublishStalls TestARetainedPublishRefusalNamesTheHeaderItsOptionWrote \
	TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait TestAWindowSendWhoseDeadlinePassesDuringItsSizeCheckWritesNothing; do
	named bus "$T/r4-cand-bus.test" "$E/internal/bus" "$n"
done
rm -f "$T/r4-cand-bus.test"
step compile-listener "$E" go test -p=1 -c -o "$T/r4-cand-listener.test" ./cmd/listener/
for n in TestAMessageNATSCannotTakeWholeIs413BeforeTheBusIsAskedWhateverIsLeftOfTheDeadline TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted \
	TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace TestARelaySocketWhoseWriteFailsIsDroppedAtOnce TestARelaySocketsPingGoesBetweenTheFragmentsOfAFrame \
	TestARelaySocketsReplicaHoldsNoMoreThanItsBudget TestAPublishPastTheMaxPayloadToAnUnheldRoleIs413WhateverItsKeep TestListenerRecordsEverySendAndPublishRequest \
	TestSendAnswersServiceUnavailableWhenTheBusRefusesThePublish TestAProbeOfASocketIsNeitherForwardedNorAnswered; do
	named listener "$T/r4-cand-listener.test" "$E/cmd/listener" "$n"
done
rm -f "$T/r4-cand-listener.test"
log done

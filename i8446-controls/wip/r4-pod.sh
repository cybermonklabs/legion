#!/usr/bin/env bash
# Round 4 product pod checks on the working copy of the main workspace, one heavy command at a
# time under the shared compile lock.
set -u
T=/legion/scratch/tmp/i8446
W=/legion/workspaces/cybermonklabs/legion/infra-8446
E=$W/packages/envoy
EV=/legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU
out=$T/r4-pod-summary.txt; L=$T/r4-pod-logs; mkdir -p "$L"; : > "$out"; : > "$L/named.log"
export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
log() { echo "$(date -u +%FT%TZ) $*" | tee -a "$out"; }
lk() { flock "$T/compile.lock" env GOGC=20 GOMAXPROCS=2 "$@"; }
step() { # <name> <dir> <command...>
	local name=$1 dir=$2 s code; shift 2; s=$(date +%s)
	(cd "$dir" && lk "$@") > "$L/$name.log" 2>&1; code=$?
	log "$name exit=$code $(( $(date +%s) - s ))s"
}
named() { # <label> <binary> <dir> <name>: one exact test of a compiled binary
	local s code; s=$(date +%s)
	(cd "$3" && lk "$2" -test.run "^$4\$" -test.v -test.count=1 -test.parallel=2 -test.timeout=3m) > "$L/one.log" 2>&1; code=$?
	{ echo "== $1 $4"; cat "$L/one.log"; } >> "$L/named.log"
	log "$1 $4 exit=$code $(( $(date +%s) - s ))s skip=$(grep -c -- '--- SKIP' "$L/one.log") races=$(grep -c 'WARNING: DATA RACE' "$L/one.log") $(grep -E -- "^--- (PASS|FAIL): $4 " "$L/one.log" | cut -c1-8)"
	[ "$code" = 0 ] || grep -E -- '--- FAIL|\.go:[0-9]+: ' "$L/one.log" | head -12 | sed 's/^/    /' | tee -a "$out"
}
log "base $(jj -R "$W" log -r @- --no-graph -T commit_id) working copy $(jj -R "$W" log -r @ --no-graph -T commit_id)"
log "gofmt: [$(cd "$E" && gofmt -l internal/bus cmd/listener | tr '\n' ' ')]"

# W1: the head's table and every single-path test, under -race, then each plant.
TABLE=TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext
step compile-bus-race "$E" env CGO_ENABLED=1 go test -race -p=1 -c -o "$T/r4-bus-race.test" ./internal/bus/
named w1-head "$T/r4-bus-race.test" "$E/internal/bus" "$TABLE"
for n in TestAWindowSendPastThePhysicalLimitIsRefusedBeforeItsPublishStalls \
	TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait \
	TestAWindowSendWhoseDeadlinePassesDuringItsSizeCheckWritesNothing \
	TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow \
	TestARawStoredWritePastThePhysicalLimitIsRefusedWhateverItsContext \
	TestARetainedPublishRefusalNamesTheHeaderItsOptionWrote \
	TestEnvelopePayloadRefusalUsesThePhysicalLimitBeforeCancellation \
	TestAnOversizedStoredPublishIsRefusedWhileTheConnectedFlagLags \
	TestPublishNamesAFramePastTheMaxPayloadTooLarge; do
	named w1-single "$T/r4-bus-race.test" "$E/internal/bus" "$n"
done
for p in plant-sizefirst plant-aftersub plant-hdr; do
	step "compile-bus-$p" "$E" env CGO_ENABLED=1 go test -race -p=1 -c -overlay="$EV/$p/overlay.json" -o "$T/r4-bus-$p.test" ./internal/bus/
	named "w1-$p" "$T/r4-bus-$p.test" "$E/internal/bus" "$TABLE"
done

# W6 and W7: the changed test, the four tests of a dedicated join and each caller of the shared
# reader's join, then W6's non-live plant.
step compile-listener "$E" go test -p=1 -c -o "$T/r4-listener.test" ./cmd/listener/
for n in TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted \
	TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace \
	TestARelaySocketWhoseWriteFailsIsDroppedAtOnce \
	TestARelaySocketsPingGoesBetweenTheFragmentsOfAFrame \
	TestARelaySocketsReplicaHoldsNoMoreThanItsBudget \
	TestARelaySocketForwardsAFrameAndPublishesItsReceipt \
	TestARelaySocketPublishesOnlyAReceiptsWord \
	TestARelaySocketCarriesRefusalMeasurementsToTheOwningRelay \
	TestAProbeOfASocketIsNeitherForwardedNorAnswered \
	TestAnOpenSocketClosesByTheBrokersAnswer \
	TestARelaySocketUpgradeIsRefusedAsTheWireSays \
	TestARelaySocketRefusesASessionThatIsNotOneSubjectToken \
	TestARelaySocketWhoseSubscriptionFallsBehindClosesSlowConsumer \
	TestARelaySocketsCloseGoesBetweenTheFragmentsOfAFrame \
	TestARelaySocketStaysOpenWhenTheNATSClientDropsAFrameAheadOfItsQueue \
	TestARelaySocketPastTheListenersCapIsRefused503 \
	TestARelaySocketClosesOnABinaryFrame \
	TestARelaySocketClosesWhenItsSubscriptionIsLost \
	TestAnOpenSocketClosesAtItsTokensExpiry \
	TestARelaySocketDropsItsConnectionWhenTheClientAnswersTheClose \
	TestARelaySocketOfAPromptClientTakesABacklogPastItsPendingLimits \
	TestARelaySocketClosesOnAFrameOverItsReadLimit \
	TestARelaySocketClosesOnAFrameItCannotRead \
	TestARelaySocketRefusesASubscriptionPastItsLimit \
	TestARelaySocketHandlesASubWholeBeforeItReadsTheNextFrame \
	TestAPingAfterASubIsAnsweredAfterTheSubscribe \
	TestARelaySocketCarriesEveryValueOfAHeaderInOrder \
	TestANonEdgeListenerServesNoRelaySocket \
	TestAReplicaServesOnePersonNoMoreSocketsThanTheirCap \
	TestOnePersonsSocketsHoldNoMoreThanTheirShareOfTheBudget \
	TestAPersonsClosedSocketsGiveTheirPlacesBack \
	TestAFrameTheReplicaRefusesLeavesNothingOnItsPerson \
	TestARelaySocketGivesItsPlaceBackOnlyAfterItsPumpsLastFrame \
	TestARelaySocketForwardsNoFrameWhoseReceiptNamesAnotherSession \
	TestAReceiptARelaySocketPublishesWhileNATSReconnectsFailsByName; do
	named listener "$T/r4-listener.test" "$E/cmd/listener" "$n"
done
bash "$T/controls/mkov.sh" "$T/r4/plants/w6-nonlive-unflushed-sub.patch" "$W" "$T/r4/plants/w6-nonlive" w6-nonlive > "$L/w6-nonlive.mkov.log" 2>&1 && \
	step compile-listener-w6-plant "$E" go test -p=1 -c -overlay="$T/r4/plants/w6-nonlive/w6-nonlive.json" -o "$T/r4-listener-w6.test" ./cmd/listener/
log "w6 plant overlay: $(tail -1 "$L/w6-nonlive.mkov.log")"
named w6-plant "$T/r4-listener-w6.test" "$E/cmd/listener" TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted

step vet "$E" go vet -p=1 ./cmd/listener/ ./internal/bus/ ./internal/dispatch/outbox/
step vet-natslive "$E" go vet -p=1 -tags natslive ./cmd/listener/
log done

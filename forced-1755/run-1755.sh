#!/usr/bin/env bash
# run-1755.sh <base commit> <head commit> <out dir>
#
# The forced control of found-rows-md line 1755, and the head's named checks, in one builds Job.
# It runs from the root of a checkout that holds this script's directory (forced-1755/), which a
# control commit adds on top of the head and which no branch carries. Each side gets a worktree of
# its own commit, without forced-1755/, and its overlay from control-1755-restart-mark.patch
# (make-overlay.sh). Each forced run is one go test process (forced-run.sh, -timeout 3m), three per
# side. Every result line starts "run-1755: ", and each run's whole output is under <out dir>.
set -uo pipefail
[ "$#" -eq 3 ] || { echo "usage: run-1755.sh <base> <head> <out dir>"; exit 64; }
base=$1 head=$2 out=$3
ctl=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd) || exit 70
work=/work/f1755
mkdir -p "$work" "$out" || exit 70
say() { printf 'run-1755: %s\n' "$*" | tee -a "$out/summary.txt"; }

git fetch --quiet --depth 1 origin "$base" "$head" || { say "fetch failed"; exit 70; }
for side in base head; do
	commit=$base
	[ "$side" = head ] && commit=$head
	git worktree add --quiet --detach "$work/$side" "$commit" || { say "$side worktree failed"; exit 70; }
	say "$side tree $(git -C "$work/$side" rev-parse HEAD)"
done

recorded="gave up waiting for 2 callers to hold or wait for the consumer lock of ses_lost_lane_never_claimed"
for side in base head; do
	tree=$work/$side
	if ! CONTROLS_DIR=$ctl bash "$ctl/make-overlay.sh" "$tree" 1755-restart-mark >"$out/$side-overlay.txt" 2>&1; then
		say "$side overlay: failed"
		continue
	fi
	say "$side overlay sha256 $(sha256sum <"$tree/forced/1755-restart-mark/packages/envoy/cmd/listener/session_relay.go" | cut -c1-64) (session_relay.go)"
	for i in 1 2 3; do
		start=$(date -u +%FT%TZ)
		(cd "$tree" && FORCED_RUN_GOFLAGS=-p=1 bash "$ctl/forced-run.sh" --timeout 3m packages/envoy cmd/listener \
			TestAPublishOnALaneNoConsumerFiltersOnCountsNoRecipient "$recorded" forced/1755-restart-mark.json) >"$out/$side-forced-$i.log" 2>&1
		code=$?
		say "$side forced run $i: exit $code, started $start, $(grep '^forced-run: exit' "$out/$side-forced-$i.log" | tail -n 1)"
	done
done

# The head's own checks, with no overlay, in the head's module.
cd "$work/head/packages/envoy" || exit 70
named='^(TestAPublishOnALaneNoConsumerFiltersOnCountsNoRecipient|TestARelayRestartFiltersOnNoOtherSessionsInboxItsStoredRowNames|TestARelayBacksOffAQuickSecondInjectedLoss|TestSessionConsumerNewEpochHeardAfterTheRunRestartedRestartsNothing|TestSessionConsumerRestartWritesTheTopicsStoredWhenItHoldsTheLock)$'
gofmt -l cmd/listener >"$out/head-gofmt.txt" 2>&1
say "head gofmt -l cmd/listener: exit $?, $(wc -l <"$out/head-gofmt.txt") files listed"
go build ./cmd/listener >"$out/head-build.txt" 2>&1
say "head go build ./cmd/listener: exit $?"
go vet ./cmd/listener >"$out/head-vet.txt" 2>&1
say "head go vet ./cmd/listener: exit $?"
go test -p=1 -count=1 -v -timeout 10m -run "$named" ./cmd/listener >"$out/head-named.log" 2>&1
say "head named tests: exit $?, $(grep -c '^--- PASS' "$out/head-named.log") top-level PASS, $(grep -c '^--- FAIL' "$out/head-named.log") top-level FAIL"
go test -p=1 -count=1 -race -v -timeout 20m -run "$named" ./cmd/listener >"$out/head-named-race.log" 2>&1
say "head named tests -race: exit $?, $(grep -c '^--- PASS' "$out/head-named-race.log") top-level PASS, $(grep -c '^--- FAIL' "$out/head-named-race.log") top-level FAIL"
say "done"

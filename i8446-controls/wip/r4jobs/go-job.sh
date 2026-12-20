#!/usr/bin/env bash
# go-job.sh [--dry-run] [--keep-job]: round 4's Go Job at the final head, without the control series,
# through the runner: lib.sh and go-command.sh as one command, with the head, the rows' tests, the
# gVisor list and row 132's callers from the parameters in place.
set -u
. "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/common.sh"
options "$@"
F=$(commit_param final_head) || exit 64
callers=$(param callers_dir) || exit 64
first=''
read -r first <"$callers/callers.log" || refuse "cannot read $callers/callers.log"
[ "$first" = "head $F" ] || refuse "$callers/callers.log begins '$first', not 'head $F': make row 132's inventory at the final head"
g1=$(test_names "$callers/callers-group1.txt") || exit 64
ls=$(test_names "$callers/callers-listener.txt") || exit 64
dk=$(test_names "$callers/callers-docker.txt") || exit 64
[ -n "$g1$ls" ] || refuse "row 132's inventory in $callers names no caller to run"
rows_file=$(param row_tests "$jobs_here/row-tests.txt") || exit 64
rows=$(test_names "$rows_file") || exit 64
[ -n "$rows" ] || refuse "$rows_file names no test"
gv_file=$(param gvisor_skips /legion/scratch/tmp/i8446/r4ctl/i8446-controls/gvisor-skips.txt) || exit 64
gv=$(test_names "$gv_file") || exit 64

# shellcheck disable=SC2086 # each list is one test name a line, which word splitting takes apart
{
	defined "$F" packages/envoy/cmd/listener $rows $g1 $ls $dk TestServerChange
	defined "$F" packages/envoy/internal/bus TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext
	defined "$F" packages/envoy/internal/webhook TestABodyPastTheHubsMaxPayloadIsStoredAsOneMarker TestTheMarkerThresholdIsTheConnectedHubsMaxPayload
	defined "$F" packages/daemon/internal/daemon TestOutboxRoleMessageTheListenerRefusesForItsSizeEnds
	defined "$F" packages/daemon/internal/notify TestHTTPPublisherTellsARefusalOfTheMessageItselfApart
}
git -C "$REPO" show "$F:packages/envoy/cmd/listener/BUILD.bazel" | grep -q '^EVENT_STORE = \[' ||
	refuse "cmd/listener/BUILD.bazel at ${F:0:12} holds no EVENT_STORE list"

words() { paste -sd ' ' <<<"$1"; }
text=$(command_text "$jobs_here/go-command.sh" FINAL_HEAD="$F" ROW_TESTS="$(words "$rows")" GVISOR_SKIPS="$(words "$gv")" \
	CALLERS_GROUP1="$(words "$g1")" CALLERS_LISTENER="$(words "$ls")" CALLERS_DOCKER="$(words "$dk")") || exit 64
launch r4-go go-job "$F" "INFRA-8446 r4 Go Job at ${F:0:12}" "$text" \
	--one-shot --class build-long-ondemand --mem 12Gi --work-disk 48Gi --deadline 43200

#!/usr/bin/env bash
# packages/envoy/infra/scripts/quoted-path-control.sh
#
# The proof that the fixtures of gcp/data_disk_test.go and gcp/tailnet_service_test.go write each
# path under a test's temporary directory into shell text as one shell word. It runs the named
# tests of `pattern` below with go test, from the module, once under a TMPDIR whose name holds a
# space, once under one that holds a single quote and once under one that holds a question mark,
# each with GOTMPDIR unset: one sample of this tree (the head) under each forcing. Every sample
# compiles this tree's code and no other.
#
# quoted-path-control.tsv, beside this script, is the frozen table, a source record of the
# fixtures before they quoted their paths: what each named test does under each forcing at the base
# commit it names, a pass, or a failure with the caller and operand that fail and a pattern a line of
# the test's own output matches when that failure is the one reached. The script checks the table
# and runs no base sample: it neither fetches that commit nor compiles a file of it. Every named
# test passes at the head under every forcing. Before anything reads the table, the script copies
# it and the reader into the record; it checks the table and judges every sample with those
# frozen copies only. It hashes both originals, both copies and the two fixtures, and checks the
# hashes after the last sample. It never learns an expectation from a run.
# A sample matches only when the package built, every named test gave one result, none skipped,
# each passed, no other test ran, nothing panicked and go test's status agrees. Anything else, a
# compile or setup failure, a named test that failed, skipped, gave no result or two, or a
# failure outside the named tests, makes the run fail, naming the sample, the test and why.
#
# Usage: scripts/quoted-path-control.sh, from any directory, with no argument. It needs jq,
# sha256sum and go. ENVOY_TEST_SHELL reaches the tests as it reaches the unit step's.
#
# named_go_test runs with -timeout=90s, set from envoy-infra-build run 47579106172, where the 12
# named tests took 8.62 s combined and the longest, 2.29 s. The three samples run at once.
#
# Exits 0 when every sample matched, 1 when one did not or a frozen file changed during the run,
# and 2 when it could not run: an argument, a missing tool, a table that fails its check or a
# sample that could not be started.
#
# The record is $RUNNER_TEMP/go-test-events/quoted-path-control/ in CI, which the job's step
# "Upload the go test events" uploads with the job's other events (its *.jsonl files sit below
# the top level, so a reader of the job's own go test runs does not count them); elsewhere it is
# a new directory under TMPDIR, named at the end. It holds expected.tsv (the expanded outcomes),
# expected-source.tsv and reader.jq (the frozen inputs), frozen.sha256, statuses.tsv (each
# sample's go test status and verdict), seconds (the measured total wall time), verdict, and per
# sample under samples/: its raw events (<sample>.jsonl), stderr, exit, command and reading.
set -euo pipefail
SECONDS=0

pattern='^(TestTheDataDiskIsFormattedOnlyWhenItReadsAsZerosToItsEnd|TestARefusedDataDiskIsNeverFormattedOnALaterBoot|TestTailnetServiceAdvertiserExitsOnSIGTERM|TestTailnetServiceIsReadyOnlyOnceApproved|TestTailnetServiceRecoversAStuckAdvertisement|TestTailnetServiceStaysQuietWhileDraining|TestTailnetServiceFollowsANewNode|TestTailnetServiceWithACertificateAdvertisesOnlyTheFlaggedNode|TestTailnetServiceWithACertificateIsReadyOnlyApprovedAndHoldingIt|TestTailnetServiceWithACertificateBoundsItsOrders|TestTailnetServicePreStopDrainsThenLogsOut|TestTailnetServiceProbes)$'
package=github.com/sjawhar/envoy/infra/gcp
# The two fixtures under proof, which every sample compiles as this tree holds them.
fixtures=(gcp/data_disk_test.go gcp/tailnet_service_test.go)
forcings=(space quote question)

say() { printf 'quoted-path-control.sh: %s\n' "$*"; }
cannot() {
	say "$*" >&2
	exit 2
}

# The directory name each forcing gives TMPDIR.
component() {
	case "$1" in
	space) printf '%s' 'tmp with space' ;;
	quote) printf '%s' "tmp-sq'x" ;;
	question) printf '%s' 'tmp-q?x' ;;
	*) cannot "no forcing $1" ;;
	esac
}

[ "$#" -eq 0 ] || cannot "takes no argument; usage: scripts/quoted-path-control.sh"
for tool in jq sha256sum go; do
	command -v "$tool" >/dev/null || cannot "$tool is not on PATH"
done

here=$(cd -P "$(dirname "$0")" && pwd)
module=$(dirname "$here")
table="$here/quoted-path-control.tsv"
reader="$here/quoted-path-control.jq"
names=${pattern#'^('}
names=${names%')$'}
IFS='|' read -ra tests <<<"$names"
tests_json=$(jq -cn '$ARGS.positional' --args "${tests[@]}")
forcings_json=$(jq -cn '$ARGS.positional' --args "${forcings[@]}")

if [ -n "${RUNNER_TEMP:-}" ]; then
	record="$RUNNER_TEMP/go-test-events/quoted-path-control"
	mkdir -p "$record"
	[ -z "$(ls -A "$record")" ] || cannot "$record is not empty: one run per job"
	scratch=$(mktemp -d "$RUNNER_TEMP/quoted-path-control.XXXXXX")
else
	record=$(mktemp -d -t quoted-path-control-record.XXXXXX)
	scratch=$(mktemp -d -t quoted-path-control.XXXXXX)
fi
cleanup() {
	# Keep sample shells alive to wait for their foreground commands before removing TMPDIRs.
	wait || true
	rm -rf "$scratch"
}
trap cleanup EXIT
# Each forced TMPDIR is the forcing's directory under the scratch directory, whose own path must
# hold no character a shell reads, so the forcing's character is the only one in the path.
case "$scratch" in
*[!A-Za-z0-9/._-]*) cannot "the scratch directory $scratch holds a character other than [A-Za-z0-9/._-]; set TMPDIR to a directory that holds none" ;;
esac
mkdir -p "$record/samples"

# Freeze the expectations and the reader before anything reads them: the check below and every
# sample's reading use these copies. Never learn a verdict from a sample.
hashed=("$here/quoted-path-control.sh" "$table" "$reader")
cp "$table" "$record/expected-source.tsv"
cp "$reader" "$record/reader.jq"
table="$record/expected-source.tsv"
reader="$record/reader.jq"

problems=$(jq -rn --rawfile table "$table" --argjson tests "$tests_json" --argjson forcings "$forcings_json" \
	--arg mode check --arg forcing '' --arg tree '' --arg exit '' --arg package "$package" -f "$reader") ||
	cannot "jq could not read $table"
[ -z "$problems" ] || cannot "$table fails its check:"$'\n'"$problems"

# The two fixtures and the frozen copies join the hashes, which the run checks after the last
# sample.
for path in "${fixtures[@]}"; do
	hashed+=("$module/$path")
done
hashed+=("$table" "$reader")
{
	printf 'go\t%s\n' "$(cd "$module" && go version)"
	printf 'shell\t%s\n' "${ENVOY_TEST_SHELL:-/bin/sh ($(readlink -f /bin/sh))}"
	printf 'command\tgo test -timeout=90s -json -p=1 -race -count=1 -v -run %s ./gcp\n' "$pattern"
	printf '# forcing\ttree\ttest\texpected\tcaller and operand\tpattern\n'
	for forcing in "${forcings[@]}"; do
		for test in "${tests[@]}"; do
			printf '%s\thead\t%s\tpass\t-\t-\n' "$forcing" "$test"
		done
	done
} >"$record/expected.tsv"
sha256sum "${hashed[@]}" >"$record/frozen.sha256"
say "froze $record/expected.tsv"

# The one go test line every sample runs, alone on its line: the gate of envoy-infra-build
# (.github/ci-gates/envoy-infra-build.py) pins it.
named_go_test() {
	go test -timeout=90s -json -p=1 -race -count=1 -v -run "$pattern" ./gcp
}

# run_sample <forcing>: the forcing's one sample, its events, stderr, status and command kept.
run_sample() {
	local forcing=$1 id="$1-head"
	local tmp
	tmp="$scratch/$id/$(component "$forcing")"
	mkdir -p "$tmp"
	printf 'cd %q && env -u GOTMPDIR TMPDIR=%q go test -timeout=90s -json -p=1 -race -count=1 -v -run %q ./gcp\n' \
		"$module" "$tmp" "$pattern" >"$record/samples/$id.command"
	local status=0
	(cd "$module" && unset GOTMPDIR && export TMPDIR="$tmp" && named_go_test) \
		>"$record/samples/$id.jsonl" 2>"$record/samples/$id.stderr" || status=$?
	printf '%s\n' "$status" >"$record/samples/$id.exit"
	say "$id: go test exited $status"
}

# The three samples, one per forcing, run at once.
pids=()
for forcing in "${forcings[@]}"; do
	run_sample "$forcing" &
	pids+=("$!")
done
for pid in "${pids[@]}"; do
	wait "$pid" || cannot "a sample could not be started; its files under $record/samples say how far it got"
done

# The readings, with the frozen reader, which holds every named test at the head to a pass.
mismatched=0
printf '# sample\tforcing\ttree\tgo test status\tverdict\n' >"$record/statuses.tsv"
for forcing in "${forcings[@]}"; do
	id="$forcing-head"
	status=$(cat "$record/samples/$id.exit")
	jq -rRn --rawfile table "$table" --argjson tests "$tests_json" --argjson forcings "$forcings_json" \
		--arg mode sample --arg forcing "$forcing" --arg tree head --arg exit "$status" \
		--arg package "$package" -f "$reader" "$record/samples/$id.jsonl" >"$record/samples/$id.reading" ||
		printf 'run\tmismatch\tjq could not read the events\nsample\tmismatch\n' >>"$record/samples/$id.reading"
	verdict=$(awk -F'\t' '$1 == "sample" { print $2 }' "$record/samples/$id.reading")
	[ "$verdict" = match ] || {
		verdict=mismatch
		mismatched=$((mismatched + 1))
	}
	printf '%s\t%s\thead\t%s\t%s\n' "$id" "$forcing" "$status" "$verdict" >>"$record/statuses.tsv"
	say "$id (head under the $forcing forcing, go test exited $status): $verdict"
	sed 's/^/  /' "$record/samples/$id.reading"
	if [ "$verdict" != match ] && [ -s "$record/samples/$id.stderr" ]; then
		say "$id's stderr, its last 40 lines:"
		tail -n 40 "$record/samples/$id.stderr" | sed 's/^/  /'
	fi
done

frozen=held
sha256sum --check --quiet "$record/frozen.sha256" >&2 || frozen=changed
printf '%s\n' "$SECONDS" >"$record/seconds"
if [ "$mismatched" -eq 0 ] && [ "$frozen" = held ]; then
	printf 'PASS: all %d samples, one under each forcing, passed every named test at the head\n' \
		"${#forcings[@]}" | tee "$record/verdict"
	say "the record is in $record"
	exit 0
fi
{
	[ "$mismatched" -eq 0 ] || printf 'FAIL: %d samples did not match; statuses.tsv and each reading say which and why\n' "$mismatched"
	[ "$frozen" = held ] || printf 'FAIL: a file the samples read changed during the run (frozen.sha256)\n'
} | tee "$record/verdict"
say "the record is in $record"
exit 1

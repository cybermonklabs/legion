#!/usr/bin/env bash
# packages/envoy/infra/scripts/quoted-path-control.sh
#
# The proof that the fixtures of gcp/data_disk_test.go and gcp/tailnet_service_test.go write each
# path under a test's temporary directory into shell text as one shell word. It compiles ./gcp
# once under -race, then runs the named tests of `pattern` below in three parallel samples through
# go tool test2json from gcp/: once under a TMPDIR whose name holds a space, once under one that
# holds a single quote and once under one that holds a question mark, each with GOTMPDIR unset.
# Within a sample, each named test runs in its own process, one after another.
#
# Before any sample starts, the script copies the reader into the record and uses that frozen
# copy to judge each test's native event stream alone, with a one-element test list.
# It hashes the script, the original and copied reader, and the two fixtures, then checks the
# hashes after the last run.
# A sample matches only when the package built and all its test runs match: the named test gave
# one passing result, no test or subtest skipped, no other test ran, nothing panicked, the package
# passed once and test2json exited 0. A compile or setup failure, or any run that does not match,
# makes the proof fail, naming the sample, the test and why.
#
# Usage: scripts/quoted-path-control.sh, from any directory, with no argument. It needs jq,
# sha256sum and go. The samples read ENVOY_TEST_SHELL from the caller's environment.
#
# Each test process runs with its own -test.timeout=90s, set from envoy-infra-build run
# 47579106172, where the 12 named tests took 8.62 s combined and the longest, 2.29 s.
# The shell helpers reserve the last 30 s of that deadline to report failures, so each test has
# its own work cutoff about 60 s after its process starts. The three samples run at once.
#
# Exits 0 when every sample matched, 1 when one did not, the build failed or a frozen file changed
# during the run, and 2 when it could not run: an argument, a missing tool or a sample that could not be started.
#
# The record is $RUNNER_TEMP/go-test-events/quoted-path-control/ in CI, which the job's step
# "Upload the go test events" uploads with the job's other events; elsewhere it is a new
# directory under TMPDIR, named at the end. It holds expected.tsv (every named test must pass),
# reader.jq (the frozen reader), frozen.sha256, build.stdout and build.stderr (the one compile),
# statuses.tsv (each test run's test2json status and verdict), seconds (the measured total wall
# time), verdict, and one set per test under samples/<forcing>-head/: <test>.jsonl (native events),
# <test>.stderr, <test>.exit, <test>.command and <test>.reading.
set -euo pipefail
SECONDS=0

pattern='^(TestTheDataDiskIsFormattedOnlyWhenItReadsAsZerosToItsEnd|TestARefusedDataDiskIsNeverFormattedOnALaterBoot|TestTailnetServiceAdvertiserExitsOnSIGTERM|TestTailnetServiceIsReadyOnlyOnceApproved|TestTailnetServiceRecoversAStuckAdvertisement|TestTailnetServiceStaysQuietWhileDraining|TestTailnetServiceFollowsANewNode|TestTailnetServiceWithACertificateAdvertisesOnlyTheFlaggedNode|TestTailnetServiceWithACertificateIsReadyOnlyApprovedAndHoldingIt|TestTailnetServiceWithACertificateBoundsItsOrders|TestTailnetServicePreStopDrainsThenLogsOut|TestTailnetServiceProbes)$'
package=github.com/sjawhar/envoy/infra/gcp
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
reader="$here/quoted-path-control.jq"
names=${pattern#'^('}
names=${names%')$'}
IFS='|' read -ra tests <<<"$names"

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

# Temporary control, never merged: the forced test alone runs with a wrapper for each tool below
# first on its PATH, which sleeps a fixed delay and then execs the real tool. Each wrapper names
# the real sleep and the real tool by absolute path, resolved here before any PATH change: the
# test puts its own stand-in sleep first on PATH. The record's forcing file says what it wraps.
forced=TestTailnetServiceRecoversAStuckAdvertisement
delay_seconds=0.234
delay="$scratch/delay"
real_sleep=$(command -v sleep) || cannot "sleep is not on PATH"
case "$real_sleep" in
/*) ;;
*) cannot "sleep resolves to $real_sleep, not an absolute path" ;;
esac
mkdir "$delay"
{
	printf 'test\t%s\n' "$forced"
	printf '# tool\treal path\tseconds %s sleeps before each start\n' "$real_sleep"
	for tool in cat mv grep sed head awk; do
		real=$(command -v "$tool") || cannot "$tool is not on PATH"
		case "$real" in
		/*) ;;
		*) cannot "$tool resolves to $real, not an absolute path" ;;
		esac
		printf '#!/bin/sh\n%s %s\nexec %s "$@"\n' "$real_sleep" "$delay_seconds" "$real" >"$delay/$tool"
		chmod 755 "$delay/$tool"
		printf '%s\t%s\t%s\n' "$tool" "$real" "$delay_seconds"
	done
} >"$record/forcing"

test_bin="$scratch/gcp.test"
build_args=(-c -race -o "$test_bin" ./gcp)
test_args=(-test.timeout=90s -test.count=1 -test.v)

# Freeze the reader before any sample starts; every test run's reading uses this copy.
hashed=("$here/quoted-path-control.sh" "$reader")
cp "$reader" "$record/reader.jq"
reader="$record/reader.jq"

# The two fixtures and the frozen reader join the hashes checked after the last sample.
for path in "${fixtures[@]}"; do
	hashed+=("$module/$path")
done
hashed+=("$reader")
{
	printf 'go\t%s\n' "$(cd "$module" && go version)"
	printf 'shell\t%s\n' "${ENVOY_TEST_SHELL:-/bin/sh ($(readlink -f /bin/sh))}"
	printf 'build\tgo test'
	printf ' %q' "${build_args[@]}"
	printf '\n'
	for test in "${tests[@]}"; do
		printf 'command\tgo tool test2json -p %q -t %q' "$package" "$test_bin"
		printf ' %q' "${test_args[@]}" "-test.run=^$test$"
		printf '\n'
	done
	printf '# forcing\ttest\texpected\n'
	for forcing in "${forcings[@]}"; do
		for test in "${tests[@]}"; do
			printf '%s\t%s\tpass\n' "$forcing" "$test"
		done
	done
} >"$record/expected.tsv"
sha256sum "${hashed[@]}" >"$record/frozen.sha256"
say "froze $record/expected.tsv"

if ! (cd "$module" && go test "${build_args[@]}") >"$record/build.stdout" 2>"$record/build.stderr"; then
	say "could not build ./gcp test binary; build.stderr's last 40 lines:" >&2
	tail -n 40 "$record/build.stderr" >&2
	printf 'FAIL: could not build ./gcp test binary\n' | tee "$record/verdict"
	say "the record is in $record"
	exit 1
fi

# run_sample <forcing>: run each test alone, keeping its events, stderr, status and command.
run_sample() {
	local forcing=$1 id="$1-head"
	local tmp test prefix status path set_path
	tmp="$scratch/$id/$(component "$forcing")"
	mkdir -p "$tmp" "$record/samples/$id"
	for test in "${tests[@]}"; do
		prefix="$record/samples/$id/$test"
		path=$PATH
		set_path=
		if [ "$test" = "$forced" ]; then
			path="$delay:$PATH"
			set_path=$(printf 'PATH=%q ' "$path")
		fi
		{
			printf 'cd %q && unset GOTMPDIR && export TMPDIR=%q && %sgo tool test2json -p %q -t %q' \
				"$module/gcp" "$tmp" "$set_path" "$package" "$test_bin"
			printf ' %q' "${test_args[@]}" "-test.run=^$test$"
			printf '\n'
		} >"$prefix.command"
		status=0
		(cd "$module/gcp" && unset GOTMPDIR && export TMPDIR="$tmp" && PATH="$path" go tool test2json -p "$package" -t "$test_bin" "${test_args[@]}" "-test.run=^$test$") \
			>"$prefix.jsonl" 2>"$prefix.stderr" || status=$?
		printf '%s\n' "$status" >"$prefix.exit"
		say "$id/$test: go tool test2json exited $status"
	done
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

# Read each native stream alone with the frozen reader, requiring its one named test to pass.
mismatched=0
printf '# sample\tforcing\ttest\tgo test status\tverdict\n' >"$record/statuses.tsv"
for forcing in "${forcings[@]}"; do
	id="$forcing-head"
	sample_verdict=match
	for test in "${tests[@]}"; do
		prefix="$record/samples/$id/$test"
		status=$(cat "$prefix.exit")
		tests_json=$(jq -cn '$ARGS.positional' --args "$test")
		jq -rRn --argjson tests "$tests_json" --arg exit "$status" \
			--arg package "$package" -f "$reader" "$prefix.jsonl" >"$prefix.reading" ||
			printf 'run\tmismatch\tjq could not read the events\nsample\tmismatch\n' >>"$prefix.reading"
		verdict=$(awk -F'\t' '$1 == "sample" { print $2 }' "$prefix.reading")
		[ "$verdict" = match ] || {
			verdict=mismatch
			sample_verdict=mismatch
		}
		printf '%s\t%s\t%s\t%s\t%s\n' "$id" "$forcing" "$test" "$status" "$verdict" >>"$record/statuses.tsv"
		say "$id/$test (head under the $forcing forcing, go test exited $status): $verdict"
		sed 's/^/  /' "$prefix.reading"
		if [ "$verdict" != match ] && [ -s "$prefix.stderr" ]; then
			say "$id/$test's stderr, its last 40 lines:"
			tail -n 40 "$prefix.stderr" | sed 's/^/  /'
		fi
	done
	[ "$sample_verdict" = match ] || mismatched=$((mismatched + 1))
	say "$id (head under the $forcing forcing): $sample_verdict"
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

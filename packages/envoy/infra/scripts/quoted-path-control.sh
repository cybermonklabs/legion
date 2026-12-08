#!/usr/bin/env bash
# packages/envoy/infra/scripts/quoted-path-control.sh
#
# The paired proof that the fixtures of gcp/data_disk_test.go and gcp/tailnet_service_test.go
# write each path under a test's temporary directory into shell text as one shell word, and that
# the same fixtures before that change fail on such a path. It runs the named tests of `pattern`
# below with go test, from the module, under a TMPDIR whose name holds a space, under one that
# holds a single quote and under one that holds a question mark, each with GOTMPDIR unset: three
# samples of this tree (the head) and three of the base under each forcing. A base sample is the
# same command through a Go overlay that holds only those two test files, as they are at the base
# commit quoted-path-control.tsv names; every other file is this tree's. The base commit is
# pinned, the commit the change was made on, so the base stays the fixtures before the change
# once it merges: a base read off main would hold the change and stop failing.
#
# quoted-path-control.tsv, beside this script, is the frozen table: what each named test does at
# the base under each forcing, a pass, or a failure with the caller and operand that fail and a
# pattern a line of the test's own output matches when that failure is the one reached. Every
# named test passes at the head under every forcing. Before anything reads the table, the script
# copies it and the reader into the record; it checks the table, reads its base commit and files
# and judges every sample with those frozen copies only. It hashes both originals, both copies and
# the two head/base fixtures, and checks the hashes after the last sample. It never learns an
# expectation from a run.
# A sample matches only when the package built, every named test gave one result, none skipped,
# each did what the table says, every expected failure showed its caller/operand pattern, no
# unrelated assertion failed, no other test ran, nothing panicked and go test's status agrees.
# Anything else, a compile or setup failure, a failure the table does not expect, a pass where it
# expects a failure or a failing head, makes the run fail, naming the sample, the test and why.
#
# Usage: scripts/quoted-path-control.sh, from any directory, with no argument. It needs git, jq,
# sha256sum and go, and the base commit, which it fetches through
# .github/scripts/fetch-depth-if-shallow.sh from the remote origin when the repository lacks it.
# ENVOY_TEST_SHELL reaches the tests as it reaches the unit step's.
#
# named_go_test runs with -timeout=90s, set from envoy-infra-build run 47579106172, where the 12
# named tests took 8.62 s combined and the longest, 2.29 s. testwait gives up 30 s before that
# timeout, so in the six base samples under the space and the quote, which the table expects to
# reach that give-up in the SIGTERM row, TestTailnetServiceAdvertiserExitsOnSIGTERM gives up about
# 60 s after its test binary starts. The twelve other samples run first, three at a time. Then
# those six run together, the quote's three starting once the space's test binaries have started,
# so that no more than three race links run at once.
#
# Exits 0 when every sample matched, 1 when one did not or a frozen file changed during the run,
# and 2 when it could not run: an argument, a missing tool, a table that fails its check, a base
# commit that could not be fetched or whose files are not the table's blobs, or a sample that
# could not be started.
#
# The record is $RUNNER_TEMP/go-test-events/quoted-path-control/ in CI, which the job's step
# "Upload the go test events" uploads with the job's other events (its *.jsonl files sit below
# the top level, so a reader of the job's own go test runs does not count them); elsewhere it is
# a new directory under TMPDIR, named at the end. It holds expected.tsv (the expanded outcomes),
# expected-source.tsv and reader.jq (the frozen inputs), overlay.json, frozen.sha256,
# statuses.tsv (each sample's go test status and verdict), seconds (the measured total wall time),
# verdict, and per sample under samples/: its raw events (<sample>.jsonl), stderr, exit,
# command and reading.
set -euo pipefail
SECONDS=0

pattern='^(TestTheDataDiskIsFormattedOnlyWhenItReadsAsZerosToItsEnd|TestARefusedDataDiskIsNeverFormattedOnALaterBoot|TestTailnetServiceAdvertiserExitsOnSIGTERM|TestTailnetServiceIsReadyOnlyOnceApproved|TestTailnetServiceRecoversAStuckAdvertisement|TestTailnetServiceStaysQuietWhileDraining|TestTailnetServiceFollowsANewNode|TestTailnetServiceWithACertificateAdvertisesOnlyTheFlaggedNode|TestTailnetServiceWithACertificateIsReadyOnlyApprovedAndHoldingIt|TestTailnetServiceWithACertificateBoundsItsOrders|TestTailnetServicePreStopDrainsThenLogsOut|TestTailnetServiceProbes)$'
package=github.com/sjawhar/envoy/infra/gcp
forcings=(space quote question)
samples_each=3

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
for tool in git jq sha256sum go; do
	command -v "$tool" >/dev/null || cannot "$tool is not on PATH"
done

here=$(cd -P "$(dirname "$0")" && pwd)
module=$(dirname "$here")
repo=$(git -C "$module" rev-parse --show-toplevel)
prefix=$(git -C "$module" rev-parse --show-prefix)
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
	local pid
	for pid in $(jobs -pr); do
		kill "$pid" 2>/dev/null || true
	done
	wait || true
	rm -rf "$scratch"
}
trap cleanup EXIT
# Each forced TMPDIR is the forcing's directory under the scratch directory, whose own path must
# hold no character a shell reads, so the forcing's character is the only one in the path.
case "$scratch" in
*[!A-Za-z0-9/._-]*) cannot "the scratch directory $scratch holds a character other than [A-Za-z0-9/._-]; set TMPDIR to a directory that holds none" ;;
esac
mkdir -p "$record/samples" "$scratch/base"

# Freeze the expectations and the reader before anything reads them: the check, the reads of the
# base commit and its files below and every sample's reading use these copies. Never learn a
# verdict from a sample.
hashed=("$here/quoted-path-control.sh" "$table" "$reader")
cp "$table" "$record/expected-source.tsv"
cp "$reader" "$record/reader.jq"
table="$record/expected-source.tsv"
reader="$record/reader.jq"

problems=$(jq -rn --rawfile table "$table" --argjson tests "$tests_json" --argjson forcings "$forcings_json" \
	--arg mode check --arg forcing '' --arg tree '' --arg exit '' --arg package "$package" -f "$reader") ||
	cannot "jq could not read $table"
[ -z "$problems" ] || cannot "$table fails its check:"$'\n'"$problems"
base_commit=$(awk -F'\t' '$1 == "base" { print $2 }' "$table")
mapfile -t base_files < <(awk -F'\t' '$1 == "file" { print $2 "\t" $3 }' "$table")

# The base's two files, fetched with the commit when the repository lacks it, each checked
# against the blob the table names.
if ! git -C "$repo" cat-file -e "$base_commit^{commit}" 2>/dev/null; then
	say "fetching the base commit $base_commit"
	(cd "$repo" && .github/scripts/fetch-depth-if-shallow.sh --depth=1 origin "$base_commit") >&2 ||
		cannot "could not fetch the base commit $base_commit from origin"
fi
replace='{}'
for entry in "${base_files[@]}"; do
	path=${entry%%$'\t'*}
	blob=${entry#*$'\t'}
	found=$(git -C "$repo" rev-parse "$base_commit:$prefix$path") ||
		cannot "the base commit $base_commit has no $prefix$path"
	[ "$found" = "$blob" ] ||
		cannot "$prefix$path at $base_commit is blob $found, not the table's $blob"
	copy="$scratch/base/$(basename "$path")"
	git -C "$repo" cat-file blob "$blob" >"$copy"
	replace=$(jq -c --arg from "$module/$path" --arg to "$copy" '. + {($from): $to}' <<<"$replace")
	hashed+=("$module/$path" "$copy")
done
overlay_file="$record/overlay.json"
jq -n --argjson replace "$replace" '{Replace: $replace}' >"$overlay_file"

# The frozen copies and the overlay join the hashes, which the run checks after the last sample.
hashed+=("$table" "$reader" "$overlay_file")
{
	printf 'base\t%s\n' "$base_commit"
	printf 'file\t%s\n' "${base_files[@]}"
	printf 'go\t%s\n' "$(cd "$module" && go version)"
	printf 'shell\t%s\n' "${ENVOY_TEST_SHELL:-/bin/sh ($(readlink -f /bin/sh))}"
	printf 'command\tgo test [-overlay=<the base files>] -timeout=90s -json -p=1 -race -count=1 -v -run %s ./gcp\n' "$pattern"
	printf '# forcing\ttree\ttest\texpected\tcaller and operand\tpattern\n'
	for forcing in "${forcings[@]}"; do
		awk -F'\t' -v forcing="$forcing" 'BEGIN { OFS = "\t" } $1 == "expect" && $2 == forcing { print $2, "base", $3, $4, $5, $6 }' "$table"
		for test in "${tests[@]}"; do
			printf '%s\thead\t%s\tpass\t-\t-\n' "$forcing" "$test"
		done
	done
} >"$record/expected.tsv"
sha256sum "${hashed[@]}" >"$record/frozen.sha256"
say "froze $record/expected.tsv; base $base_commit"

# The one go test line every sample runs, alone on its line: the gate of envoy-infra-build
# (.github/ci-gates/envoy-infra-build.py) pins it.
named_go_test() {
	go test "${overlay[@]}" -timeout=90s -json -p=1 -race -count=1 -v -run "$pattern" ./gcp
}

# run_sample <forcing> <tree> <n>: one sample, its events, stderr, status and command kept.
run_sample() {
	local forcing=$1 tree=$2 id="$1-$2-$3"
	local tmp
	tmp="$scratch/$id/$(component "$forcing")"
	mkdir -p "$tmp"
	local overlay=()
	[ "$tree" = head ] || overlay=("-overlay=$overlay_file")
	printf 'cd %q && env -u GOTMPDIR TMPDIR=%q go test %s -timeout=90s -json -p=1 -race -count=1 -v -run %q ./gcp\n' \
		"$module" "$tmp" "${overlay[*]-}" "$pattern" >"$record/samples/$id.command"
	local status=0
	(cd "$module" && unset GOTMPDIR && export TMPDIR="$tmp" && named_go_test) \
		>"$record/samples/$id.jsonl" 2>"$record/samples/$id.stderr" || status=$?
	printf '%s\n' "$status" >"$record/samples/$id.exit"
	say "$id: go test exited $status"
}

# start <forcing> <tree>: its samples in the background, their process ids appended to pids.
pids=()
start() {
	local n
	for ((n = 1; n <= samples_each; n++)); do
		run_sample "$1" "$2" "$n" &
		pids+=("$!")
	done
}

wait_all() {
	local pid
	for pid in "${pids[@]}"; do
		wait "$pid" || cannot "a sample could not be started; its files under $record/samples say how far it got"
	done
	pids=()
}

# started <forcing> <tree>: each of its samples' test binaries has started, or its go test ended.
started() {
	local n id
	for ((n = 1; n <= samples_each; n++)); do
		id="$1-$2-$n"
		grep -q '"Action":"start"' "$record/samples/$id.jsonl" 2>/dev/null || [ -s "$record/samples/$id.exit" ] || return 1
	done
}

# alive: a sample started in the background is still running.
alive() {
	local pid
	for pid in "${pids[@]}"; do
		! kill -0 "$pid" 2>/dev/null || return 0
	done
	return 1
}

for group in "space head" "quote head" "question head" "question base"; do
	read -r forcing tree <<<"$group"
	start "$forcing" "$tree"
	wait_all
done
start space base
until started space base || ! alive; do sleep 1; done
start quote base
wait_all

# The readings, against the frozen table.
mismatched=0
printf '# sample\tforcing\ttree\tgo test status\tverdict\n' >"$record/statuses.tsv"
for forcing in "${forcings[@]}"; do
	for tree in base head; do
		for ((n = 1; n <= samples_each; n++)); do
			id="$forcing-$tree-$n"
			status=$(cat "$record/samples/$id.exit")
			jq -rRn --rawfile table "$table" --argjson tests "$tests_json" --argjson forcings "$forcings_json" \
				--arg mode sample --arg forcing "$forcing" --arg tree "$tree" --arg exit "$status" \
				--arg package "$package" -f "$reader" "$record/samples/$id.jsonl" >"$record/samples/$id.reading" ||
				printf 'run\tmismatch\tjq could not read the events\nsample\tmismatch\n' >>"$record/samples/$id.reading"
			verdict=$(awk -F'\t' '$1 == "sample" { print $2 }' "$record/samples/$id.reading")
			[ "$verdict" = match ] || {
				verdict=mismatch
				mismatched=$((mismatched + 1))
			}
			printf '%s\t%s\t%s\t%s\t%s\n' "$id" "$forcing" "$tree" "$status" "$verdict" >>"$record/statuses.tsv"
			say "$id ($tree under the $forcing forcing, go test exited $status): $verdict"
			sed 's/^/  /' "$record/samples/$id.reading"
			if [ "$verdict" != match ] && [ -s "$record/samples/$id.stderr" ]; then
				say "$id's stderr, its last 40 lines:"
				tail -n 40 "$record/samples/$id.stderr" | sed 's/^/  /'
			fi
		done
	done
done

frozen=held
sha256sum --check --quiet "$record/frozen.sha256" >&2 || frozen=changed
printf '%s\n' "$SECONDS" >"$record/seconds"
if [ "$mismatched" -eq 0 ] && [ "$frozen" = held ]; then
	printf 'PASS: all %d samples matched the frozen table: under the space and the quote each base sample failed every row the table expects to fail with its reached failure, and passed the rest; every question-mark sample and every head sample passed every named test\n' \
		"$((${#forcings[@]} * 2 * samples_each))" | tee "$record/verdict"
	say "the record is in $record"
	exit 0
fi
{
	[ "$mismatched" -eq 0 ] || printf 'FAIL: %d samples did not match the frozen table; statuses.tsv and each reading say which and why\n' "$mismatched"
	[ "$frozen" = held ] || printf 'FAIL: a file the samples read changed during the run (frozen.sha256)\n'
} | tee "$record/verdict"
say "the record is in $record"
exit 1

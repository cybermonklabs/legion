#!/usr/bin/env bash
# packages/envoy/infra/scripts/race-unit.sh
#
# The race build of envoy-infra's tests: the one command envoy-infra-build's unit step runs, the
# one envoy-infra-go's hold step runs, and what ci-caches.yaml's envoy-infra fill compiles into
# the build cache both steps restore.
#
#   race-unit.sh run       go test -json -count=1 -race over PACKAGES (envoy-infra-build's unit step)
#   race-unit.sh hold      go test -json -count=1 -timeout 40m -race over HOLD (envoy-infra-go's hold
#                          step), failing on any skipped test
#   race-unit.sh compile   go test -c -o /dev/null -race over PACKAGES and HOLD (the fill's arm64 leg)
#
# PACKAGES is every package of the module, from `go list ./...`, less those EXCLUDE matches: the
# text checks, whose tests the text-check job runs, and HOLD's packages. HOLD is the writer hold's
# packages, whose rows run on the broker's real hold routes over Postgres (holdrecordtest.Start, which
# skips a row when BROKER_TEST_DATABASE_URL is unset), each a 3-server cluster whose every server a
# hold restarts, 15 to 70 s a row: a slow suite, which the merge-queue job envoy-infra-go runs, with
# its Postgres, and the pull request's envoy-infra-build does not. go test counts a skipped test as
# a pass, so hold refuses to run without BROKER_TEST_DATABASE_URL and fails naming each test that
# skipped: a row that lost its database is a failure, never a green run. The 40 m -timeout is
# longer than go test's 10 m because the rows run one after another.
# Every mode shares -race, and only the flags of a run against those of a compile differ, so the
# objects the fill compiles are the objects the two steps link. A fill built from another list or
# other flags holds objects no step reads, and nothing fails: the steps compile them from nothing on
# every run. .github/scripts/ci_job_reads.py pins the unit step to `scripts/race-unit.sh run` and
# the hold step to `scripts/race-unit.sh hold`, and refuses an EXCLUDE other than its
# INFRA_PLAIN_PATTERN or a HOLD other than its INFRA_HOLD_PACKAGES, which its coverage model of the
# steps is built from; .github/scripts/ci_workflow_rules.py's check_race_fill_scripts holds the fill
# to `scripts/race-unit.sh compile` and to no race build of its own.
#
# It runs from the module whatever the caller's directory, takes exactly one argument, and exits
# 2 on any other; it exits 1 when go list fails or keeps no package, and hold exits 1 without
# BROKER_TEST_DATABASE_URL, or when a test skipped. Compile exits with go test's status. Run and hold
# exit with gotestsum's status otherwise: go test's own, 128+N if gotestsum forwarded signal N to go
# test, 127 if a signal gotestsum did not forward ended go test, or 3 for gotestsum's own fault. With
# no gotestsum on PATH, run and hold exit 127 before testing and print the script's own
# "race-unit.sh: gotestsum is not on PATH" message.
# gotestsum keeps test2json events in $RUNNER_TEMP/go-test-events/race-unit-*.jsonl for the job's
# artifact, or in a temporary file removed on exit.
set -euo pipefail

EXCLUDE='/internal/textcheck$|/writerhold(/.*)?$|/buckets$'
HOLD=(./writerhold/... ./buckets/)

if [ "$#" -ne 1 ]; then
	echo "usage: $0 run|hold|compile" >&2
	exit 2
fi
case "$1" in
run | hold)
	if ! command -v gotestsum >/dev/null; then
		echo 'race-unit.sh: gotestsum is not on PATH. Use .github/actions/install-gotestsum in CI or install the release in the gotestsum row of .github/ci-tools.yaml.' >&2
		exit 127
	fi
	flags=(-json -count=1)
	;;
compile)
	flags=(-c -o /dev/null)
	;;
*)
	echo "usage: $0 run|hold|compile" >&2
	exit 2
	;;
esac

cd "$(dirname "$0")/.."
if [ "$1" = hold ]; then
	if [ -z "${BROKER_TEST_DATABASE_URL:-}" ]; then
		echo "race-unit.sh: BROKER_TEST_DATABASE_URL is unset or empty, and the writer hold's rows skip without it; no test ran" >&2
		exit 1
	fi
	packages=("${HOLD[@]}")
	flags+=(-timeout 40m)
else
	listed=$(go list ./...)
	mapfile -t packages < <(grep -Ev "$EXCLUDE" <<<"$listed" || true)
	if [ "${#packages[@]}" -eq 0 ]; then
		echo "race-unit.sh: go list ./... kept no package once EXCLUDE ($EXCLUDE) was taken out" >&2
		exit 1
	fi
fi
if [ "$1" = compile ]; then
	exec go test "${flags[@]}" -race "${packages[@]}" "${HOLD[@]}"
fi
go_test=(go test "${flags[@]}" -race "${packages[@]}")

if [ -n "${RUNNER_TEMP:-}" ]; then
	mkdir -p "$RUNNER_TEMP/go-test-events"
	events=$(mktemp --suffix=.jsonl "$RUNNER_TEMP/go-test-events/race-unit-XXXXXX")
else
	events=$(mktemp --suffix=.jsonl -t race-unit-XXXXXX)
	trap 'rm -f "$events"' EXIT
fi
status=0
gotestsum --jsonfile "$events" --format standard-quiet --raw-command -- "${go_test[@]}" || status=$?
if [ "$1" = hold ]; then
	skipped=$(jq -r 'select(.Action == "skip" and .Test != null) | "SKIP \(.Package) \(.Test)"' "$events")
	if [ -n "$skipped" ]; then
		printf '%s\n' "$skipped" >&2
		echo "race-unit.sh: the tests above skipped, and a skipped hold row is a failure" >&2
		exit 1
	fi
fi
exit "$status"

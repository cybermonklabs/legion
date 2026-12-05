#!/usr/bin/env bash
# packages/envoy/infra/scripts/race-unit.sh
#
# The race build of envoy-infra's unit tests: the one command envoy-infra-build's unit step runs
# and ci-caches.yaml's envoy-infra fill compiles into the build cache that step restores.
#
#   race-unit.sh run       go test -count=1 -race over PACKAGES under .github/scripts/go-test.sh (envoy-infra-build's unit step)
#   race-unit.sh compile   go test -c -o /dev/null -race over PACKAGES (the fill's arm64 leg)
#
# PACKAGES is every package of the module, from `go list ./...`, less those EXCLUDE matches: the
# text checks, whose tests the text-check job runs. Both modes share PACKAGES and -race, and only
# the flags of a run against those of a compile differ, so the objects the fill compiles are the
# objects the step links. A fill built from another list or other flags holds objects no step
# reads, and nothing fails: the step compiles them from nothing on every run.
# .github/scripts/ci_job_reads.py pins the step to `scripts/race-unit.sh run` and refuses an
# EXCLUDE other than its INFRA_PLAIN_PATTERN, which its coverage model of the step is built from;
# .github/scripts/ci_workflow_rules.py's check_race_fill_scripts holds the fill to
# `scripts/race-unit.sh compile` and to no race build of its own.
#
# It runs from the module whatever the caller's directory, takes exactly one argument, and exits
# 2 on any other; it exits 1 when go list fails or keeps no package. Compile exits with go test's
# status. A run goes through go-test.sh so its tests run under gotestsum as every Go test step's
# do, and a compile does not, since it runs no test. Run exits with go-test.sh's status, which is
# gotestsum's where go-test.sh finds nothing else wrong: go test's own, 128+N if gotestsum
# forwarded signal N to go test, 127 if a signal gotestsum did not forward ended go test, or 3 for
# gotestsum's own fault (go-test.sh's header says what else it fails on). With no gotestsum on
# PATH, run exits 127 before testing and prints the script's own
# "race-unit.sh: gotestsum is not on PATH" message.
# gotestsum keeps test2json events in $RUNNER_TEMP/go-test-events/race-unit-*.jsonl for the job's
# artifact, with go-test.sh's rerun report beside it, or in a temporary file removed on exit.
set -euo pipefail

EXCLUDE='/internal/textcheck$'

if [ "$#" -ne 1 ]; then
	echo "usage: $0 run|compile" >&2
	exit 2
fi
case "$1" in
run)
	if ! command -v gotestsum >/dev/null; then
		echo 'race-unit.sh: gotestsum is not on PATH. Use .github/actions/install-gotestsum in CI or install the release in the gotestsum row of .github/ci-tools.yaml.' >&2
		exit 127
	fi
	flags=(-count=1)
	;;
compile)
	flags=(-c -o /dev/null)
	;;
*)
	echo "usage: $0 run|compile" >&2
	exit 2
	;;
esac

cd "$(dirname "$0")/.."
listed=$(go list ./...)
mapfile -t packages < <(grep -Ev "$EXCLUDE" <<<"$listed" || true)
if [ "${#packages[@]}" -eq 0 ]; then
	echo "race-unit.sh: go list ./... kept no package once EXCLUDE ($EXCLUDE) was taken out" >&2
	exit 1
fi
if [ "$1" = compile ]; then
	exec go test "${flags[@]}" -race "${packages[@]}"
fi

if [ -n "${RUNNER_TEMP:-}" ]; then
	mkdir -p "$RUNNER_TEMP/go-test-events"
	events=$(mktemp --suffix=.jsonl "$RUNNER_TEMP/go-test-events/race-unit-XXXXXX")
else
	events=$(mktemp --suffix=.jsonl -t race-unit-XXXXXX)
	trap 'rm -f "$events" "${events%.jsonl}.rerun-fails.txt"' EXIT
fi
GO_TEST_JSONFILE="$events" ../../../.github/scripts/go-test.sh go test "${flags[@]}" -race "${packages[@]}"

#!/usr/bin/env bash
# Host-Go race helpers for local runs and cache compilation. CI runs these packages through their
# Bazel go_test targets, and writerhold and buckets on 2.15.3 through
# //packages/envoy/infra/writerhold:writerhold_buckets_2153_race_test (run_2153_race.sh).
#
# The race build of envoy-infra's unit tests by the host go. No workflow runs it: the module's
# go_test targets set race = "on" (packages/envoy/infra/**/BUILD.bazel) and run in the test legs of
# .github/workflows/ci.yaml, and ci-caches.yaml's envoy-infra fill compiles no race build, since no
# reader's host go makes one.
#
#   race-unit.sh run       go test -json -count=1 -race over PACKAGES
#   race-unit.sh compile   go test -c -o /dev/null -race over PACKAGES
#
# PACKAGES is every package of the module, from `go list ./...`, less those EXCLUDE matches: the
# text checks, whose tests //packages/envoy/infra/internal/textcheck:textcheck_test runs, and the
# writer hold's packages (HOLD: writerhold and buckets), whose tests need Postgres. Both modes share
# PACKAGES and -race; a compile also builds HOLD, so it leaves the objects a run of any of the
# module's tests links.
#
# It runs from the module whatever the caller's directory, takes exactly one argument, and exits
# 2 on any other; it exits 1 when go list fails or keeps no package. Compile exits with go test's
# status. Run exits with gotestsum's status: go test's own, 128+N if gotestsum forwarded signal N
# to go test, 127 if a signal gotestsum did not forward ended go test, or 3 for gotestsum's own
# fault. With no gotestsum on PATH, run exits 127 before testing and prints the script's own
# "race-unit.sh: gotestsum is not on PATH" message.
# gotestsum keeps test2json events in $RUNNER_TEMP/go-test-events/race-unit-*.jsonl where
# RUNNER_TEMP is set, or in a temporary file removed on exit.
set -euo pipefail

EXCLUDE='/internal/textcheck$|/writerhold(/.*)?$|/buckets$'
HOLD=(./writerhold/... ./buckets/)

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
	flags=(-json -count=1)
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
exit "$status"

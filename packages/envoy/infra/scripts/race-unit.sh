#!/usr/bin/env bash
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
# packages/envoy/infra/scripts/race-unit.sh
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
# Host-Go race helpers for local runs and cache compilation. CI runs the database-free
# and writer-hold units through Bazel. The writer-hold unit also runs run_2153_race.sh.
=======
# Host-Go race helpers for local runs and cache compilation. CI runs the database-free
# and writer-hold units through Bazel. The writer-hold unit also runs run_2151_race.sh.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
# text checks, whose tests //packages/envoy/infra/internal/textcheck:textcheck_test runs. Both
# modes share PACKAGES and -race, and only the flags of a run against those of a compile differ, so
# a compile leaves the objects a run links.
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
go_test=(go test "${flags[@]}" -race "${packages[@]}")
if [ "$1" = compile ]; then
	exec "${go_test[@]}"
fi

if [ -n "${RUNNER_TEMP:-}" ]; then
	mkdir -p "$RUNNER_TEMP/go-test-events"
	events=$(mktemp --suffix=.jsonl "$RUNNER_TEMP/go-test-events/race-unit-XXXXXX")
else
	events=$(mktemp --suffix=.jsonl -t race-unit-XXXXXX)
	trap 'rm -f "$events"' EXIT
fi
gotestsum --jsonfile "$events" --format standard-quiet --raw-command -- "${go_test[@]}"

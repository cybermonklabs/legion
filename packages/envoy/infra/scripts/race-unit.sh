#!/usr/bin/env bash
# Host-Go race helpers for local runs and cache compilation. CI runs the database-free
# and writer-hold units through Bazel. The writer-hold unit also runs run_2153_race.sh.
#
#   race-unit.sh run       go test -json -count=1 -race over database-free packages
#   race-unit.sh compile   go test -c -o /dev/null -race over all non-textcheck packages
#
# Run records gotestsum events under RUNNER_TEMP when set, otherwise in a temporary file.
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

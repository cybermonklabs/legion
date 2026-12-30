#!/usr/bin/env bash
set -euo pipefail

EXCLUDE='/writerhold(/.*)?$|/buckets$'
HOLD=(./writerhold/... ./buckets/)

if [ "$#" -ne 1 ]; then
	echo "usage: $0 run|compile" >&2
	exit 2
fi
case "$1" in
run)
	if ! command -v gotestsum >/dev/null; then
		echo 'race-unit.sh: gotestsum is not on PATH. Install the release pinned by the gotestsum row of .github/ci-tools.yaml.' >&2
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
mapfile -t stamp < <(../scripts/nats-server-stamp.sh)
if [ "$1" = compile ]; then
	exec go test "${stamp[@]}" "${flags[@]}" -race "${packages[@]}" "${HOLD[@]}"
fi
go_test=(go test "${stamp[@]}" "${flags[@]}" -race "${packages[@]}")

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

#!/usr/bin/env bash
# PACKAGES is every package of the module, from `go list ./...`, less those EXCLUDE matches: the
# text checks, whose tests //packages/envoy/infra/internal/textcheck:textcheck_test runs. Both
# modes share PACKAGES and -race, and only the flags of a run against those of a compile differ, so
# a compile leaves the objects a run links.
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

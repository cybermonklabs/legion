#!/usr/bin/env bash
set -euo pipefail

me=authority-suite-on-cloud-storage
objects=${ROLEGENERATION_TEST_OBJECTS:-}
if [[ ! $objects =~ ^gs://[a-z0-9][a-z0-9._-]*/[^[:space:]#*?]*$ ]]; then
	echo "$me: ROLEGENERATION_TEST_OBJECTS is not gs://<bucket>/<prefix>, a prefix that Application Default Credentials can write" >&2
	exit 2
fi
if ! command -v go >/dev/null; then
	echo "$me: go is not on PATH" >&2
	exit 2
fi

cd "$(dirname "$0")/../.."
report=$(mktemp)
trap 'rm -f "$report"' EXIT
status=0
go test -count=1 -race -json -run '^TestTheSuiteOnCloudStorage$' ./rolegeneration/authoritytest/ >"$report" || status=$?
jq -r 'select(.Action == "output") | .Output' "$report"
passed=$(jq -s '[.[] | select(.Test == "TestTheSuiteOnCloudStorage" and .Action == "pass")] | length' "$report")
skipped=$(jq -s '[.[] | select(.Test != null and .Action == "skip")] | length' "$report")
if [[ $status -ne 0 || $passed -ne 1 || $skipped -ne 0 ]]; then
	echo "$me: FAIL: go test exited $status, TestTheSuiteOnCloudStorage passed $passed times, $skipped tests skipped" >&2
	exit 1
fi
echo "$me: PASS: every case of the suite passed on $objects"

#!/usr/bin/env bash
# Runs each negative control of run-list.tsv at this commit: the named tests pass unpatched, then
# each control's patch is applied, its tests run, and the verdict names whether they failed on the
# control's stated assertion (file:line) or not.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
out=${CONTROLS_OUT:-/work/tmp/out}
mkdir -p "$out"
cd "$root/packages/envoy"
list="$root/.controls/run-list.tsv"
export GOFLAGS=-p=4

positive() {
	local pkg=$1 regex
	regex=$(awk -F'\t' -v p="$pkg" '$2 == p {print $3}' "$list" | sed 's#/.*##; s#^\^##; s#\$$##; s#^(##; s#)$##' | tr '|' '\n' | sort -u | paste -sd'|')
	go test -count=1 -timeout 30m "$pkg" -run "^($regex)\$" > "$out/positive-$(basename "$pkg").log" 2>&1
	echo "POSITIVE $pkg exit $?"
}
positive ./internal/dispatch/refs/
positive ./internal/dispatch/api/

while IFS=$'\t' read -r name pkg regex expect _; do
	[ -n "$name" ] || continue
	patch="$root/.controls/$name.patch"
	at=$(printf '%s' "$expect" | grep -oE '^[A-Za-z0-9_]+\.go:[0-9]+')
	log="$out/control-$name-$(printf '%s' "$regex" | md5sum | cut -c1-6).log"
	if ! git -C "$root" apply "$patch"; then
		echo "CONTROL $name NOT-APPLIED"
		continue
	fi
	go test -count=1 -timeout 30m "$pkg" -run "$regex" > "$log" 2>&1
	code=$?
	git -C "$root" checkout -q -- packages/envoy
	if [ "$code" -eq 0 ]; then
		verdict=PASSES
	elif grep -q -- "$at" "$log"; then
		verdict=FAILS-ON-ASSERTION
	elif grep -qE '^(FAIL|--- FAIL)' "$log"; then
		verdict="FAILS-ELSEWHERE $(grep -oE '[A-Za-z0-9_]+_test\.go:[0-9]+' "$log" | sort -u | head -5 | paste -sd' ')"
	else
		verdict="NO-TEST-FAILURE $(grep -m1 -E 'cannot|undefined|panic|build failed' "$log" | cut -c1-160)"
	fi
	echo "CONTROL $name exit $code $verdict (expect $at)"
done < "$list"

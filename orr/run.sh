#!/usr/bin/env bash
# Plants each fault of orr/faults one at a time, runs the named tests, and takes the fault out again.
set -u
root=$(git rev-parse --show-toplevel)
out=${TMPDIR:-/tmp}/orr-out
mkdir -p "$out" || exit 70
cd "$root/packages/envoy" || exit 70
seen=" "
bad=0
run() { # name package regex want
	local log="$out/$1.$(basename "$2").log" code=0 start=$SECONDS
	go test -vet=off -tags testhooks -count=1 -timeout 20m -v -run "$3" "$2" >"$log" 2>&1 || code=$?
	echo "=== RUN $1 | $2 | $3 | exit $code | $((SECONDS - start)) s"
	grep -E '^(--- |    --- FAIL|ok  |FAIL|panic:)|build failed|no tests to run|cannot |undefined:|KINDS|SIGN|LEAK|at the cut|search-records as|words\?reader=.* as .*: 200' "$log" | grep -v 'level=' | cut -c1-420 | awk '!s[$0]++' | head -140
	if ((code != 0)); then
		echo "--- first messages of $1"
		grep -E '^ +[a-z_0-9]+_test\.go:[0-9]+: |^ +[a-z_0-9]+\.go:[0-9]+: |^[a-z/_0-9]+\.go:[0-9]+:[0-9]+:' "$log" | grep -vE 'KINDS|SIGN |cloned from|witnessed|rows, left out|level=' | cut -c1-420 | awk '!s[$0]++' | head -45
	fi
	local passed failed colour=none
	passed=$(grep -c '^--- PASS: ' "$log") failed=$(grep -c '^--- FAIL: ' "$log")
	((passed == 0)) || colour=green
	((failed == 0)) || colour=red
	echo "=== RESULT $1 | $(basename "$2") | $colour | $passed tests passed, $failed failed | exit $code | wanted $4"
	echo "=== FAILED NAMES $1 | $(basename "$2"): $(grep '^--- FAIL: ' "$log" | cut -d' ' -f3 | sort | tr '\n' ' ')"
	if [[ $colour != "$4" ]]; then
		echo "!!! $1 on $2: wanted $4, got $colour"
		[[ $1 != baseline-* ]] || { echo "!!! a baseline is not green, so no fault is planted"; exit 71; }
	fi
}
go version
while IFS=$'\t' read -r name kind want package regex; do
	[[ $name ]] || continue
	case $kind in
	none) ;;
	patch) git -C "$root" apply --whitespace=nowarn "$root/orr/faults/$name.patch" || { echo "!!! $name does not apply"; bad=1; continue; } ;;
	probe) cp "$root"/orr/probe/orr_access_probe_test.go internal/dispatch/api/tests/access/; cp "$root"/orr/probe/orr_search_probe_test.go internal/dispatch/api/tests/search/ ;;
	esac
	run "$name" "$package" "$regex" "$want"
	[[ $kind != patch ]] || git -C "$root" apply -R --whitespace=nowarn "$root/orr/faults/$name.patch"
done <"$root/orr/plan.tsv"
echo "=== left in the tree:"
git -C "$root" status --short | head
exit $bad

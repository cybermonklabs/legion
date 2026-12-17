#!/usr/bin/env bash
# Runs the unit mutants that mutants/rows.tsv lists (id, -run pattern, test timeout, expected
# file:line list): first every named test unpatched, which must pass, then each row with its patch
# applied alone, which must fail at its expected assertion. The patch is taken back after each row.
set -u
root=$(git rev-parse --show-toplevel)
cd "$root" || exit 2
out=${TMPDIR:-/work/tmp}/mutants
mkdir -p "$out"
rows=mutants/rows.tsv

joined=$(cut -f2 "$rows" | sort -u | sed -e 's/^\^//' -e 's/\$$//' | paste -sd'|')
echo "== baseline: every named test unpatched"
(cd packages/daemon && go test -count=1 -v -timeout 40m -run "^(${joined})\$" ./internal/daemon) >"$out/baseline.log" 2>&1
rc=$?
tail -3 "$out/baseline.log"
grep -oE '^--- (PASS|FAIL|SKIP): Test[A-Za-z0-9_]+' "$out/baseline.log" | sort | uniq
grep -E '^\s*--- FAIL' "$out/baseline.log" | head -20
echo "BASELINE rc=$rc"

while IFS=$'\t' read -r id pattern timeout expect; do
	echo "== $id"
	if ! git apply "mutants/$id.patch"; then
		echo "ROW $id APPLY-FAILED"
		continue
	fi
	(cd packages/daemon && go test -count=1 -timeout "${timeout:-20m}" -run "$pattern" ./internal/daemon) >"$out/$id.log" 2>&1
	rc=$?
	git apply -R "mutants/$id.patch" || { echo "ROW $id REVERT-FAILED"; exit 3; }
	git diff --quiet -- packages || { echo "ROW $id TREE-DIRTY"; exit 3; }
	seen=""
	missing=""
	IFS=';' read -ra locs <<<"$expect"
	for loc in "${locs[@]}"; do
		if grep -qF "$loc" "$out/$id.log"; then seen="$seen $loc"; else missing="$missing $loc"; fi
	done
	other=""
	grep -q 'older than 2.15.3' "$out/$id.log" && other="$other nats-gate"
	grep -qE '\[build failed\]|^# github.com' "$out/$id.log" && other="$other build-failed"
	echo "ROW $id rc=$rc seen=[${seen# }] missing=[${missing# }] other=[${other# }]"
	grep -E '^\s*--- FAIL|_test\.go:[0-9]+:' "$out/$id.log" | head -6 | cut -c1-300
done <"$rows"
echo "MUTANTS_DONE"

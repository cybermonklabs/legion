set +e
cd packages/daemon || exit 2
mig=internal/store/migrations/20261201223437_done_by_checks.up.sql
entry=internal/api/contract_20261130235917_verifying.go
store_pat='^(TestTheMigrationAddsVerifyingAndKeepsEveryRow|TestAReleaseLeavesEachClosedIssueClosed|TestTheWayBackOfDoneByChecks|TestTheWayBackRunsForEachProjectInAnyOrder)$'
api_pat='^TestAnOlderContractSeesMergingAndNoCloseWait$'
plant() { # plant <file> <python expression over t>
	python3 - "$1" "$2" <<'PY'
import sys
p, expr = sys.argv[1], sys.argv[2]
t = open(p).read()
n = eval(expr)
assert n != t, "planted fault changed nothing in " + p
open(p, 'w').write(n)
PY
}
ctl() { # ctl <label> <package> <pattern> <file> <expression>
	local label=$1 pkg=$2 pat=$3 file=$4 expr=$5
	echo "=== CTL $label"
	plant "$file" "$expr" || { echo "=== CTL-DEFECT $label: the fault was not planted"; git checkout -q -- "$file"; return; }
	git diff -U0 -- "$file" | grep -E '^[-+]' | grep -v -E '^(\+\+\+|---) (a/|b/|/dev/null)' | cut -c1-220
	go test -count=1 -v -timeout 20m "$pkg" -run "$pat" 2>&1 | grep -E -- '^(--- (PASS|FAIL)|FAIL|ok |panic:)|_test\.go:[0-9]+:' | cut -c1-400 | head -40
	echo "=== CTL-EXIT $label ${PIPESTATUS[0]}"
	git checkout -q -- "$file"
	echo "=== CTL-RESTORED $label $(git status --short | wc -l)"
}
ctl 1-done-to-verifying ./internal/store "$store_pat" "$mig" "t + \"\\nupdate issues set phase = 'verifying' where phase = 'done';\\n\""
ctl 2-merging-to-verifying ./internal/store "$store_pat" "$mig" "t + \"\\nupdate issues set phase = 'verifying' where phase = 'merging';\\n\""
ctl 3-block-b-no-refusal ./internal/store "$store_pat" "$mig" "'\\n'.join(l for l in t.split('\\n') if not (l.startswith('-- do \$\$ begin if exists (select 1 from issues where phase = ') and 'raise exception' in l))"
ctl 5-block-a-no-notice ./internal/store "$store_pat" "$mig" "'\\n'.join(('--     null;' if l.startswith(\"--     raise notice 'issues of <PROJECT> in verifying\") else l) for l in t.split('\\n'))"
ctl c1-no-value-strip ./internal/api "$api_pat" "$entry" "'\\n'.join(l for l in t.split('\\n') if 'keyPath: issueKeyPath + \"phase\", values: verifyingPhase' not in l)"
ctl c2-close-wait-served ./internal/api "$api_pat" "$entry" "t.replace('issue.CloseWait = nil', '_ = issue.CloseWait', 1)"
echo "=== CTLS-DONE"

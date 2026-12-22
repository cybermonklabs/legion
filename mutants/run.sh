#!/usr/bin/env bash
# Runs the unit mutants that mutants/rows.tsv lists: id, package under packages/daemon/internal,
# -run pattern, test timeout, and the file:line list (';'-separated) of the assertions the patched
# run must fail first. A listed file:line that starts with '~' is a line a failing test may print
# first without failing there (a t.Logf), and need not be seen.
#
# First each package's named tests run unpatched, and each must pass at top level. Then each row
# runs with its patch applied alone, and the patch is taken back. A row bites where the run fails,
# every listed file:line is seen, and each failing test's first file:line is a listed one. With the
# arguments <shard> <shards>, it runs the rows whose line number, less one, modulo <shards> is
# <shard>; with row ids as its arguments, it runs those rows. It prints one ROW line per row and a
# SUMMARY line, and exits 1 unless every row bites.
set -u
root=$(git rev-parse --show-toplevel)
cd "$root" || exit 2
out=${TMPDIR:-/work/tmp}/mutants
mkdir -p "$out"
rows=mutants/rows.tsv
if [[ ${1:-0} =~ ^[0-9]+$ ]]; then
	scope="shard ${1:-0} of ${2:-1}"
	selected=$(awk -F'\t' -v s="${1:-0}" -v n="${2:-1}" 'NF && (NR - 1) % n == s' "$rows")
else
	scope="rows $*"
	selected=$(awk -F'\t' -v ids=" $* " 'NF && index(ids, " " $1 " ")' "$rows")
fi

# names is each test name a -run pattern of the form ^Name$ or ^(Name|Name)$ names, one a line.
names() {
	sed -e 's/^\^(//' -e 's/^\^//' -e 's/)\$$//' -e 's/\$$//' <<<"$1" | tr '|' '\n'
}

passed=" "
for pkg in $(cut -f2 <<<"$selected" | sort -u); do
	tests=$(awk -F'\t' -v p="$pkg" '$2 == p {print $3}' <<<"$selected" | while read -r pattern; do names "$pattern"; done | sort -u)
	joined=$(paste -sd'|' <<<"$tests")
	echo "== baseline: every named test of $pkg, unpatched"
	(cd packages/daemon && go test -count=1 -v -timeout 40m -run "^(${joined})\$" "./internal/$pkg") >"$out/baseline-$pkg.log" 2>&1
	echo "BASELINE $pkg rc=$?"
	while read -r name; do
		if grep -q "^--- PASS: $name " "$out/baseline-$pkg.log"; then
			echo "BASELINE-PASS $pkg $name"
			passed="$passed$pkg/$name "
		else
			echo "BASELINE-NOT-PASSED $pkg $name"
		fi
	done <<<"$tests"
done

bit=0
missed=""
while IFS=$'\t' read -r id pkg pattern timeout expect; do
	[ -n "$id" ] || continue
	echo "== $id"
	unpassed=""
	for name in $(names "$pattern"); do
		[[ $passed == *" $pkg/$name "* ]] || unpassed="$unpassed $name"
	done
	if [ -n "$unpassed" ]; then
		echo "ROW $id NOT-RUN: unpatched, these did not pass:$unpassed"
		missed="$missed $id"
		continue
	fi
	if ! git apply "mutants/$id.patch"; then
		echo "ROW $id APPLY-FAILED"
		missed="$missed $id"
		continue
	fi
	(cd packages/daemon && go test -count=1 -timeout "${timeout:-20m}" -run "$pattern" "./internal/$pkg") >"$out/$id.log" 2>&1
	rc=$?
	git apply -R "mutants/$id.patch" || { echo "ROW $id REVERT-FAILED"; exit 3; }
	git diff --quiet -- packages || { echo "ROW $id TREE-DIRTY"; exit 3; }
	# The first file:line each failing test prints: the first one after its --- FAIL line.
	firsts=$(awk '/^[ \t]*--- (FAIL|PASS|SKIP):/ { open = /--- FAIL:/; next }
		open && match($0, /[A-Za-z0-9_]+_test\.go:[0-9]+:/) { print substr($0, RSTART, RLENGTH - 1); open = 0 }' "$out/$id.log" | sort -u)
	seen="" missing="" elsewhere=""
	IFS=';' read -ra locs <<<"$expect"
	for loc in "${locs[@]}"; do
		[[ $loc == "~"* ]] && continue
		if grep -qF "$loc:" "$out/$id.log"; then seen="$seen $loc"; else missing="$missing $loc"; fi
	done
	for first in $firsts; do
		listed=no
		for loc in "${locs[@]}"; do [ "${loc#\~}" = "$first" ] && listed=yes; done
		[ $listed = yes ] || elsewhere="$elsewhere $first"
	done
	other=""
	grep -qE '\[build failed\]|^# github.com' "$out/$id.log" && other=" build-failed"
	if [ $rc -ne 0 ] && [ -z "$missing" ] && [ -z "$elsewhere" ] && [ -z "$other" ]; then
		verdict=BITES
		bit=$((bit + 1))
	else
		verdict=MISSES
		missed="$missed $id"
	fi
	echo "ROW $id $verdict rc=$rc seen=[${seen# }] missing=[${missing# }] first-elsewhere=[${elsewhere# }] other=[${other# }]"
	grep -E '^[ \t]*--- FAIL|_test\.go:[0-9]+:' "$out/$id.log" | head -8 | cut -c1-300
done <<<"$selected"

total=$(grep -c . <<<"$selected")
echo "SUMMARY $scope: $bit of $total rows bite; not biting:${missed:- none}"
[ -z "$missed" ]

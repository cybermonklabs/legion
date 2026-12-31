#!/usr/bin/env bash
# Part two of #18515: vet and build of the daemon, the whole runtime/sandbox, supervise and store packages, the
# daemon tests of every changed test file and of the move and launch sets, the reviewers' rows, and one negative
# control per fix (each control puts one fix back to the base's code and must make its target test FAIL).
# Run at the repository root: bash .pwctlP2/run.sh
set -u
root=$(pwd)
here=$root/.pwctlP2
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctlP2.XXXXXX") || { printf 'P2 no scratch directory\n'; exit 2; }
say() { printf 'P2 %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

dmn=./internal/daemon
sb=./internal/runtime/sandbox
sup=./internal/supervise
st=./internal/store
api=./internal/api

# names PATTERN...: the top-level test functions of the files the patterns match under packages/daemon/internal,
# as one -run alternation.
names() {
	(
		cd packages/daemon/internal || exit 1
		shopt -s nullglob
		local files=()
		for p in "$@"; do
			files+=($p)
		done
		[ ${#files[@]} -gt 0 ] || exit 0
		grep -hoE '^func Test[A-Za-z0-9_]+\(' "${files[@]}" | sed -e 's/^func //' -e 's/($//' | sort -u | paste -sd'|' -
	)
}
count() { if [ -z "$1" ]; then echo 0; else printf '%s\n' "$1" | tr '|' '\n' | wc -l; fi; }

. "$here/sets.sh"

report() {
	local name=$1 log=$2 rc=$3
	local ran failed passed skipped
	ran=$(grep -cE '^=== RUN   Test[A-Za-z0-9_]+$' "$log")
	failed=$(grep -cE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$log")
	passed=$(grep -cE '^--- PASS: Test[A-Za-z0-9_]+ ' "$log")
	skipped=$(grep -cE '^--- SKIP: Test[A-Za-z0-9_]+ ' "$log")
	say "RESULT $name exit=$rc top-level-ran=$ran top-level-passed=$passed top-level-failed=$failed top-level-skipped=$skipped"
	if [ "$ran" = 0 ]; then
		say "UNKNOWN $name: no test ran"
		tail -40 "$log" | sed "s#^#P2 $name | #"
	fi
	grep -E -- '--- FAIL: ' "$log" | head -80 | sed "s#^#P2 $name | #"
	grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -60 | sed "s#^#P2 $name | #"
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#P2 $name | #"
}

# tests NAME PKG RE: run the top-level tests matching RE in PKG ("" RE: the whole package).
tests() {
	local name=$1 pkg=$2 re=$3 log=$out/$1.log
	if [ -n "$re" ]; then
		(cd packages/daemon && go test "$pkg" -count=1 -v -timeout 40m -run "^($re)\$" </dev/null >"$log" 2>&1)
	else
		(cd packages/daemon && go test "$pkg" -count=1 -v -timeout 40m </dev/null >"$log" 2>&1)
	fi
	report "$name" "$log" $?
}

vetbuild() {
	local name=$1 log=$out/vetbuild-$1.log rc
	(cd packages/daemon && go build ./... && go vet ./...) </dev/null >"$log" 2>&1
	rc=$?
	say "RESULT vetbuild/$name exit=$rc lines=$(wc -l <"$log")"
	grep -v '^go: downloading' "$log" | head -60 | sed "s#^#P2 vetbuild/$name | #"
}

restore() { git checkout -q -- packages/daemon && git diff --quiet -- packages/daemon || { say "RESTORE FAILED; stopping"; exit 3; }; }

# control NAME PKG RE MUSTFAIL [MUSTPASS]: put patch NAME, run RE in PKG; the go test names in MUSTFAIL (a
# regular expression over the "--- FAIL: " lines) must fail and those in MUSTPASS must pass.
control() {
	local name=$1 pkg=$2 re=$3 mustfail=$4 mustpass=${5:-} log=$out/ctl-$1.log
	if ! git apply "$here/patches/$name.patch"; then
		say "CONTROL $name: UNKNOWN, the patch did not apply"
		return
	fi
	say "applied $name: $(git diff --stat -- packages/daemon | tail -1)"
	tests "ctl-$name" "$pkg" "$re"
	if grep -qE -- "--- FAIL: ($mustfail)( |$)" "$log"; then
		say "CONTROL $name: BITES ($mustfail failed)"
	elif grep -qE '^(FAIL|ok) ' "$log" && ! grep -qE '\[build failed\]|\[setup failed\]' "$log"; then
		say "CONTROL $name: DOES NOT BITE ($mustfail did not fail)"
	else
		say "CONTROL $name: UNKNOWN (no test result; build or setup failed)"
	fi
	if [ -n "$mustpass" ]; then
		if grep -qE -- "--- PASS: ($mustpass)( |$)" "$log"; then
			say "CONTROL $name: kept ($mustpass passed)"
		else
			say "CONTROL $name: NOT KEPT ($mustpass did not pass)"
		fi
	fi
	restore
}

say "sets: $(for s in $SETS; do printf '%s=%s ' "$s" "$(count "${!s}")"; done)"
for s in $SETS; do
	[ -n "${!s}" ] || say "UNKNOWN set $s: no test function found"
done

vetbuild head
tests whole-sandbox $sb ""
tests whole-supervise $sup ""
tests whole-store $st ""
# One run of the union of the daemon sets, and one of the api sets.
union() { local s; for s in "$@"; do printf '%s\n' "${!s}"; done | tr '|' '\n' | grep . | sort -u | paste -sd'|' -; }
dmnall=$(union $(for s in $SETS; do [ "${s#dmn_}" != "$s" ] && echo "$s"; done))
apiall=$(union $(for s in $SETS; do [ "${s#api_}" != "$s" ] && echo "$s"; done))
say "union: daemon=$(count "$dmnall") api=$(count "$apiall") top-level tests"
tests head-daemon-sets $dmn "$dmnall"
tests head-api-sets $api "$apiall"

. "$here/controls.sh"
say "done"

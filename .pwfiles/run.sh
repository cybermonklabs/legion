#!/usr/bin/env bash
# filesF5: one row per test file that #18515 changes (and #18392's files and the join row when the head holds
# #18392): the file's top-level Test functions, by name, in its own package. The reader of files.tsv keeps empty
# columns (awk -F'\t', then a non-whitespace separator), refuses a malformed row, and prints UNKNOWN for a row
# that has tests but runs none. A self-test and a broken-tags control show the reader fails loudly; the
# no-repair control (F4's repair reverted) must FAIL its file's tests. Run at the repository root:
# bash .pwfiles/run.sh
set -u
root=$(pwd)
here=$root/.pwfiles
out=$(mktemp -d "${TMPDIR:-/tmp}/pwfiles.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"
US=$'\x1f'

# reader <tsv>: one line per row, its 5 columns joined by \x1f; a row that does not have 5 tab-separated columns,
# or has an empty column (tags "-" means none), becomes "MALFORMED<US><line number>".
reader() {
	awk -F'\t' -v us="$US" '{
		bad = (NF != 5)
		for (i = 1; i <= NF; i++) if ($i == "") bad = 1
		if (bad) { print "MALFORMED" us NR; next }
		print $1 us $2 us $3 us $4 us $5
	}' "$1"
}

# testsin <file>: the top-level Test functions of a file at this head (TestMain excluded), joined by "|".
testsin() {
	grep -oE '^func Test[A-Za-z0-9_]*\(t \*testing\.T\)' "packages/daemon/$1" 2>/dev/null | sed -E 's/^func (Test[A-Za-z0-9_]*)\(.*/\1/' | grep -vx TestMain | paste -sd'|' -
}

# Reader self-test: a row with an empty tags column is MALFORMED (bash's IFS=$'\t' read moved its names into
# the tags column), and a good row keeps its names whole.
selftest=$out/selftest.tsv
printf '18515\t./internal/x\tinternal/x/a_test.go\t\tTestA|TestB\n18515\t./internal/x\tinternal/x/a_test.go\t-\tTestA|TestB\n' >"$selftest"
st1=$(reader "$selftest" | sed -n 1p)
IFS="$US" read -r s p f t n <<<"$(reader "$selftest" | sed -n 2p)"
if [ "$st1" = "MALFORMED${US}1" ] && [ "$t" = "-" ] && [ "$n" = "TestA|TestB" ]; then
	say "RESULT reader-selftest ok: an empty tags column is MALFORMED; a good row reads tags=$t names=$n"
else
	say "RESULT reader-selftest FAILED: row1=[$st1] row2 tags=[$t] names=[$n]; stopping"
	exit 3
fi

report() {
	local name=$1 log=$2 rc=$3
	local ran failed passed skipped
	ran=$(grep -cE '^=== RUN   Test[A-Za-z0-9_]+$' "$log")
	failed=$(grep -cE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$log")
	passed=$(grep -cE '^--- PASS: Test[A-Za-z0-9_]+ ' "$log")
	skipped=$(grep -cE '^--- SKIP: Test[A-Za-z0-9_]+ ' "$log")
	say "RESULT $name exit=$rc top-level-ran=$ran top-level-passed=$passed top-level-failed=$failed top-level-skipped=$skipped"
	LAST_RAN=$ran LAST_RC=$rc LAST_FAILED=$failed
	if [ "$ran" = 0 ]; then
		say "UNKNOWN $name: no test ran"
		tail -20 "$log" | sed "s#^#PWB $name | #"
	fi
	grep -E -- '^--- (FAIL|SKIP): ' "$log" | sed "s#^#PWB $name | #"
	if [ "$rc" != 0 ] || [ "$failed" != 0 ]; then
		grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -40 | sed "s#^#PWB $name | #"
	fi
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#PWB $name | #"
}

rows=0 ranrows=0 passrows=0 failrows=0 unknown=0 helpers=0 absent=0
# runtsv <tsv> <label>
runtsv() {
	local tsv=$1 label=$2 src pkg file tags names have log
	while IFS="$US" read -r src pkg file tags names; do
		if [ "$src" = MALFORMED ]; then
			say "UNKNOWN $label: row $pkg is malformed (a column is empty or missing); not run"
			unknown=$((unknown + 1))
			continue
		fi
		rows=$((rows + 1))
		[ "$tags" = - ] && tags=
		local name="file$src:$file${tags:+ tags=$tags}"
		if [ ! -f "packages/daemon/$file" ]; then
			say "RESULT $name: absent at the head"
			absent=$((absent + 1))
			continue
		fi
		have=$(testsin "$file")
		if [ "$names" = NONE ]; then
			if [ -n "$have" ]; then
				say "UNKNOWN $name: files.tsv says no test, but the file has: $have"
				unknown=$((unknown + 1))
			else
				say "RESULT $name: no top-level Test function (a helper file, checked at the head); not run"
				helpers=$((helpers + 1))
			fi
			continue
		fi
		if [ "$names" != "$have" ]; then
			say "UNKNOWN $name: files.tsv names [$names] are not the head's [$have]; running the head's"
			unknown=$((unknown + 1))
			names=$have
			[ -z "$names" ] && continue
		fi
		log=$out/file-$(echo "$file" | tr '/' '_').log
		(cd packages/daemon && go test "$pkg" ${tags:+-tags "$tags"} -count=1 -v -timeout 20m -run "^($names)\$" </dev/null >"$log" 2>&1)
		report "$name" "$log" $?
		if [ "$LAST_RAN" = 0 ]; then
			unknown=$((unknown + 1))
		else
			ranrows=$((ranrows + 1))
			if [ "$LAST_RC" = 0 ] && [ "$LAST_FAILED" = 0 ]; then passrows=$((passrows + 1)); else failrows=$((failrows + 1)); fi
			grep -oE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$log" | awk -v p="$pkg" -v t="${tags:--}" '{ print p "\t" t "\t" $3 }' >>"$out/reds.tsv"
		fi
	done < <(reader "$tsv")
}

runtsv "$here/files.tsv" files
say "SUMMARY files: rows=$rows ran=$ranrows passed=$passrows failed=$failrows unknown-lines=$unknown helper-files=$helpers absent=$absent"
if [ "$rows" = 0 ]; then say "UNKNOWN files: no row read"; fi

# Join row (only when join.txt is present: line 1 the package, line 2 the test name, and optionally line 3 a test
# file under .pwfiles and line 4 where it goes under packages/daemon). The file is in place for this row alone.
if [ -s "$here/join.txt" ]; then
	jpkg=$(sed -n 1p "$here/join.txt") jre=$(sed -n 2p "$here/join.txt")
	jsrc=$(sed -n 3p "$here/join.txt") jdst=$(sed -n 4p "$here/join.txt")
	if [ -n "$jsrc" ]; then
		cp "$here/$jsrc" "packages/daemon/$jdst"
		say "join: placed packages/daemon/$jdst from .pwfiles/$jsrc for the join row only"
	fi
	log=$out/join.log
	(cd packages/daemon && go test "$jpkg" -count=1 -v -timeout 20m -run "^($jre)\$" </dev/null >"$log" 2>&1)
	report "join" "$log" $?
	if [ -n "$jsrc" ]; then
		rm -f "packages/daemon/$jdst"
		if [ -n "$(git status --porcelain -- packages/daemon)" ]; then
			say "RESTORE FAILED after the join row; stopping"
			exit 3
		fi
	fi
fi

# Control 1: the same reader on a copy of files.tsv whose first row with tests has an empty tags column. It must
# print UNKNOWN for that row, never "no top-level Test function".
broken=$out/broken.tsv
awk -F'\t' -v OFS='\t' '$5 != "NONE" { $4 = ""; print; exit }' "$here/files.tsv" >"$broken"
say "ctl-broken-tags row: $(tr '\t' '|' <"$broken")"
rows_before=$rows unknown_before=$unknown helpers_before=$helpers
runtsv "$broken" ctl-broken-tags
if [ $((unknown - unknown_before)) = 1 ] && [ $((helpers - helpers_before)) = 0 ] && [ $((rows - rows_before)) = 0 ]; then
	say "RESULT ctl-broken-tags FAILS as it must: the row with an empty tags column is UNKNOWN, not a helper file and not run"
else
	say "RESULT ctl-broken-tags DID NOT FAIL: rows+$((rows - rows_before)) unknown+$((unknown - unknown_before)) helpers+$((helpers - helpers_before))"
fi

# Control 2: F4's repair reverted; the moved-child Sandbox file's tests must FAIL (at least one). Every top-level
# test of the file runs, so a test that was dropped or renamed cannot hide the control; each name is reported.
mfile=internal/runtime/sandbox/moved_child_sandbox_test.go
mnames=$(testsin "$mfile")
say "ctl-no-repair names at this head: ${mnames:-NONE}"
if [ -z "$mnames" ]; then
	say "UNKNOWN ctl-no-repair: $mfile has no test at this head"
elif git apply "$here/patches/no-repair.patch"; then
	say "applied no-repair: $(git diff --stat -- packages/daemon | tail -1)"
	log=$out/ctl-no-repair.log
	(cd packages/daemon && go test ./internal/runtime/sandbox -count=1 -v -timeout 20m -run "^($mnames)\$" </dev/null >"$log" 2>&1)
	report ctl-no-repair "$log" $?
	if [ "$LAST_RC" != 0 ] && [ "$LAST_FAILED" -ge 1 ]; then
		say "RESULT ctl-no-repair FAILS as it must: $LAST_FAILED of $LAST_RAN tests fail with F4's repair reverted"
	else
		say "RESULT ctl-no-repair DID NOT FAIL: exit=$LAST_RC failed=$LAST_FAILED ran=$LAST_RAN"
	fi
	git checkout -q -- packages/daemon
	git diff --quiet -- packages/daemon || { say "RESTORE FAILED"; exit 3; }
else
	say "RESULT ctl-no-repair: the patch did not apply"
fi

# Attribution: each test that failed in a file row runs again, by name, twice, at each tree in .pwfiles/attr.txt
# (lines "label sha"), with that tree's own files. A name a tree lacks shows pass=0 fail=0 there.
if [ -s "$out/reds.tsv" ] && [ -s "$here/attr.txt" ]; then
	sort -u "$out/reds.tsv" -o "$out/reds.tsv"
	say "reds: $(awk -F'\t' '{ print $1 ":" $3 }' "$out/reds.tsv" | paste -sd' ' -)"
	while read -r label sha; do
		[ -z "$label" ] && continue
		tree=$out/attr-$label
		if ! { git worktree add -q --detach "$tree" "$sha" >>"$out/worktree.log" 2>&1 ||
			{ git fetch -q origin "$sha" >>"$out/worktree.log" 2>&1 && git worktree add -q --detach "$tree" "$sha" >>"$out/worktree.log" 2>&1; }; }; then
			say "UNKNOWN attr $label: no worktree at $sha"
			continue
		fi
		say "attr $label tree at $(git -C "$tree" rev-parse HEAD)"
		while IFS=$'\t' read -r pkg tags; do
			names=$(awk -F'\t' -v p="$pkg" -v t="$tags" '$1 == p && $2 == t { print $3 }' "$out/reds.tsv" | paste -sd'|' -)
			[ "$tags" = - ] && tags=
			log=$out/attr-$label-$(echo "$pkg$tags" | tr '/.' '__').log
			(cd "$tree/packages/daemon" && go test "$pkg" ${tags:+-tags "$tags"} -count=2 -v -timeout 20m -run "^($names)\$" </dev/null >"$log" 2>&1)
			say "RESULT attr $label $pkg exit=$?"
			for n in $(printf '%s\n' "$names" | tr '|' ' '); do
				say "NAME attr $label $pkg $n pass=$(grep -c -- "^--- PASS: $n " "$log") fail=$(grep -c -- "^--- FAIL: $n " "$log")"
			done
			grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -12 | sed "s#^#PWB attr $label | #"
		done < <(cut -f1,2 "$out/reds.tsv" | sort -u)
	done <"$here/attr.txt"
elif [ -s "$out/reds.tsv" ]; then
	say "UNKNOWN attribution: reds but no .pwfiles/attr.txt"
else
	say "attribution: no red in any file row"
fi
say "done"

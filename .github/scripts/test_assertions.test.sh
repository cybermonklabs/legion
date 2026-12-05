#!/usr/bin/env bash
# Tests for test_assertions.go, which holds each failure call of a changed Go test file at a base
# revision against the head, with its condition, its text and the cases that drive it (rows M5ab
# of the db-cost plan of INFRA-7830, S9.3):
# - over the legionfacts plans_test.go of merge base f3f6e061 (a frozen copy), read through git
#   with --base in a scratch repository: a head that removes only the surviving-rows check of
#   TestEachDeletionOfStaleFactsReadsItsListOnce, while its query-plan checks stay, exits 1 naming
#   that check; a head that removes only "delivery_pull_requests" from the relation list of the
#   sequential-scan check of TestTheLostMergesReadProbesTheMergedFactsIndex, whose t.Errorf call,
#   condition and text stay, exits 1 naming that case; and the head that only adds the seed spans
#   (a frozen copy of commit 1bc551a4's file) exits 0, with the path named, with no path (git
#   diff names the file) and run by go run as the plan runs it;
# - a file the head deletes loses each of its calls, and a file the base does not hold is new and
#   passes; a head without the call of a helper that another file of the package holds, read
#   through git at the base, loses that call;
# - over small files of its own, read with --pair: the call of a helper that takes t and reports
#   is a failure call, so is the call of a helper that reports through another, and a helper the
#   head makes report nothing loses its calls; an if condition changed, or a part of it removed,
#   loses the call under it; a row removed from a package table of a t.Run loop, or a case
#   removed from a function's map, loses that case; and a head that adds a call, a case and a test
#   passes;
# - a usage error and a file go/parser refuses exit 2.
#
# Each case runs the program built once from the real file; one case runs it by go run. It needs
# Go and git, and no case reaches the network.
#
# Run from anywhere: .github/scripts/test_assertions.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
program="$script_dir/test_assertions.go"
fixtures="$script_dir/testdata/database-cost/test-assertions"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# lacks <text> <regex>: true/false for check; true when no line of the text matches.
lacks() { grep -q -- "$2" <<<"$1" && echo false || echo true; }

GOWORK=off go build -o "$work/test_assertions" "$program"

# assertions <dir> <args...>: runs the program in dir; sets out and code.
assertions() {
  local dir=$1
  shift
  set +e
  out=$(cd "$dir" && "$work/test_assertions" "$@" 2>&1)
  code=$?
  set -e
}

# edited <from> <to> <command...>: writes to as the command's output over from, and fails the
# harness when it changed nothing, so a fixture that no longer holds the text shows here.
edited() {
  local from=$1 to=$2
  shift 2
  "$@" <"$from" >"$to"
  if cmp -s "$from" "$to"; then
    echo "the edit $* changed nothing in $from" >&2
    exit 1
  fi
}

echo "plans_test.go of the merge base against three heads, through git"
repo="$work/repo"
target=packages/envoy/internal/dispatch/legionfacts/plans_test.go
mkdir -p "$repo/$(dirname "$target")"
git -C "$repo" init -q
cp "$fixtures/plans_test.f3f6e061.go.txt" "$repo/$target"
git -C "$repo" add "$target"
git -C "$repo" -c user.name=harness -c user.email=harness@localhost -c commit.gpgsign=false commit -qm base
base=$(git -C "$repo" rev-parse HEAD)
seeded="$fixtures/plans_test.seed-spans.go.txt"

# a: the surviving-rows check alone removed, the four lines of its if.
edited "$seeded" "$work/plans-a.go.txt" awk '/if !slices.Equal\(stated, \[\]string\{"PL-1"\}\)/ { skip = 4 } skip > 0 { skip--; next } { print }'
check "the first scratch head lost the surviving-rows check" \
  "$(lacks "$(cat "$work/plans-a.go.txt")" 'the deletions took')"
check "the first scratch head keeps the query-plan checks" \
  "$(contains "$(cat "$work/plans-a.go.txt")" 'explaintest.RequireStatementReadsListOnce(t, ctx, tx, deletion.name')"
cp "$work/plans-a.go.txt" "$repo/$target"
assertions "$repo" --base "$base" "$target"
check "a head without the surviving-rows check exits 1 (got $code)" "$(is "$code" 1)"
check "it names that check of TestEachDeletionOfStaleFactsReadsItsListOnce" \
  "$(contains "$out" "^$target: TestEachDeletionOfStaleFactsReadsItsListOnce: the head lost the failure call t.Errorf(\"the deletions took %v of the stated keys")"
check "it names that check's condition" \
  "$(contains "$out" 'under if !slices.Equal(stated, \[\]string{"PL-1"}) || len(whole) != 0 || left != issues-1, at base line')"
check "it names nothing else" "$(contains "$out" 'the head lost 1 of the failure calls and cases at')"

# b: "delivery_pull_requests" alone removed from the relation list.
edited "$seeded" "$work/plans-b.go.txt" sed 's/range \[\]string{"issue_facts", "delivery_pull_requests"}/range []string{"issue_facts"}/'
check "the second scratch head keeps the sequential-scan check's call and condition" \
  "$(contains "$(cat "$work/plans-b.go.txt")" 'if explaintest.SeqScansRelation(t, plan, relation) {')"
cp "$work/plans-b.go.txt" "$repo/$target"
assertions "$repo" --base "$base" "$target"
check "a head without the delivery_pull_requests case exits 1 (got $code)" "$(is "$code" 1)"
check "it names that case of TestTheLostMergesReadProbesTheMergedFactsIndex and the call it drives" \
  "$(contains "$out" "^$target: TestTheLostMergesReadProbesTheMergedFactsIndex: the head lost the case \"delivery_pull_requests\" of the range at base line [0-9]* (for _, relation := range), which drives the failure call t.Errorf(\"%s, the lost merges read scans %s sequentially")"
check "it names nothing else" "$(contains "$out" 'the head lost 1 of the failure calls and cases at')"

# c: the head that only adds the seed spans.
cp "$seeded" "$repo/$target"
assertions "$repo" --base "$base" "$target"
check "the head that only adds the seed spans exits 0 (got $code: $out)" "$(is "$code" 0)"
check "it holds each failure call of the file" \
  "$(contains "$out" "^test_assertions: the head holds each of the [1-9][0-9]* failure calls of 1 files at $base")"
assertions "$repo" --base "$base"
check "with no path, git diff names the file and it exits 0 (got $code: $out)" "$(is "$code" 0)"
check "with no path, it read the one changed test file" "$(contains "$out" 'failure calls of 1 files at')"
set +e
out=$(cd "$repo" && GOWORK=off go run "$program" --base "$base" "$target" 2>&1)
code=$?
set -e
check "run by go run as the plan runs it, the same head exits 0 (got $code: $out)" "$(is "$code" 0)"

cp "$work/plans-a.go.txt" "$repo/$target"
assertions "$repo" --base "$base"
check "with no path, the first scratch head exits 1 (got $code)" "$(is "$code" 1)"

echo "a file the head deletes, and a file the base does not hold"
rm "$repo/$target"
assertions "$repo" --base "$base" "$target"
check "a deleted test file exits 1 (got $code)" "$(is "$code" 1)"
check "it names the calls it lost" "$(contains "$out" "^$target: TestReadClosedInReadsTheClosedFactsIndex: the head lost the failure call")"
mkdir -p "$repo/packages/demo"
cat >"$repo/packages/demo/new_test.go" <<'EOF'
package demo

import "testing"

func TestNew(t *testing.T) {
	t.Fatal("new")
}
EOF
assertions "$repo" --base "$base" packages/demo/new_test.go
check "a new test file exits 0 (got $code: $out)" "$(is "$code" 0)"

echo "a helper in another file of the package, through git"
mkdir -p "$repo/packages/sibling"
cat >"$repo/packages/sibling/helpers_test.go" <<'EOF'
package sibling

import "testing"

func mustBePositive(t *testing.T, n int) {
	t.Helper()
	if n <= 0 {
		t.Fatalf("%d is not positive", n)
	}
}
EOF
cat >"$repo/packages/sibling/positive_test.go" <<'EOF'
package sibling

import "testing"

func TestPositive(t *testing.T) {
	mustBePositive(t, 1)
}
EOF
git -C "$repo" add packages/sibling
git -C "$repo" -c user.name=harness -c user.email=harness@localhost -c commit.gpgsign=false commit -qm sibling
sibling=$(git -C "$repo" rev-parse HEAD)
printf 'package sibling\n\nimport "testing"\n\nfunc TestPositive(t *testing.T) {\n\tt.Log("positive")\n}\n' >"$repo/packages/sibling/positive_test.go"
assertions "$repo" --base "$sibling" packages/sibling/positive_test.go
check "a head without the call of a helper that another file of the package holds exits 1 (got $code)" "$(is "$code" 1)"
check "it names that call" "$(contains "$out" '^packages/sibling/positive_test.go: TestPositive: the head lost the failure call mustBePositive(t, 1), at base line 6$')"

echo "files of its own, with --pair"
own="$work/own"
mkdir -p "$own"
cat >"$own/base.go.txt" <<'EOF'
package demo

import (
	"fmt"
	"testing"
)

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}

func equal(t *testing.T, got, want int) {
	t.Helper()
	if got != want {
		t.Errorf("got %d, want %d", got, want)
	}
}

func positive(tb testing.TB, n int) {
	signOf(tb, n, 1)
}

func signOf(tb testing.TB, n, want int) {
	if sign(n) != want {
		tb.Fatalf("sign(%d) = %d, want %d", n, sign(n), want)
	}
}

func TestHelpers(t *testing.T) {
	equal(t, sign(-4), -1)
	positive(t, 3)
}

func TestCondition(t *testing.T) {
	got := sign(9)
	if got != 1 {
		t.Errorf("sign(9) = %d, want 1", got)
	}
	if got < -1 || got > 1 {
		t.Fatalf("sign(9) = %d, outside -1 to 1", got)
	}
}

var signs = []struct {
	in, want int
}{
	{-2, -1},
	{0, 0},
	{5, 1},
}

func TestSignTable(t *testing.T) {
	for _, tc := range signs {
		t.Run(fmt.Sprint(tc.in), func(t *testing.T) {
			if got := sign(tc.in); got != tc.want {
				t.Errorf("sign(%d) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestSignMap(t *testing.T) {
	cases := map[string]int{"negative": -3, "zero": 0}
	for name, n := range cases {
		if sign(n)*n < 0 {
			t.Errorf("%s: sign(%d) has the wrong sign", name, n)
		}
	}
}
EOF

pair() { assertions "$own" --pair base.go.txt "$1"; }

pair base.go.txt
check "the base against itself exits 0 (got $code: $out)" "$(is "$code" 0)"
check "it counts the helpers' calls and their own" "$(contains "$out" 'holds each of the 9 failure calls of 1 files at the base')"

edited "$own/base.go.txt" "$own/no-helper-call.go.txt" sed '/^\tequal(t, sign(-4), -1)$/d'
pair no-helper-call.go.txt
check "a head without the call of a helper that takes t and reports exits 1 (got $code)" "$(is "$code" 1)"
check "it names that call" "$(contains "$out" '^no-helper-call.go.txt: TestHelpers: the head lost the failure call equal(t, sign(-4), -1), at base line 36$')"

edited "$own/base.go.txt" "$own/no-indirect-call.go.txt" sed '/^\tpositive(t, 3)$/d'
pair no-indirect-call.go.txt
check "a head without the call of a helper that reports through another exits 1 (got $code)" "$(is "$code" 1)"
check "it names that call" "$(contains "$out" '^no-indirect-call.go.txt: TestHelpers: the head lost the failure call positive(t, 3), at base line 37$')"

edited "$own/base.go.txt" "$own/silent-helper.go.txt" sed 's/^\t\ttb.Fatalf(.*/\t\ttb.Logf("sign(%d) = %d", n, sign(n))/'
pair silent-helper.go.txt
check "a head whose helper reports nothing exits 1 (got $code)" "$(is "$code" 1)"
check "it names the helper's own call" "$(contains "$out" '^silent-helper.go.txt: signOf: the head lost the failure call tb.Fatalf("sign(%d) = %d, want %d", n, sign(n), want), under if sign(n) != want, at base line 31$')"
check "it names the call of that helper" "$(contains "$out" '^silent-helper.go.txt: positive: the head lost the failure call signOf(tb, n, 1), at base line 26$')"
check "and the test's call that reached it, through the helper between" "$(contains "$out" '^silent-helper.go.txt: TestHelpers: the head lost the failure call positive(t, 3), at base line 37$')"

edited "$own/base.go.txt" "$own/condition-changed.go.txt" sed 's/^\tif got != 1 {$/\tif got > 1 {/'
pair condition-changed.go.txt
check "a head that changes an if condition exits 1 (got $code)" "$(is "$code" 1)"
check "it names the call under the old condition" "$(contains "$out" '^condition-changed.go.txt: TestCondition: the head lost the failure call t.Errorf("sign(9) = %d, want 1", got), under if got != 1, at base line 43$')"

edited "$own/base.go.txt" "$own/condition-cut.go.txt" sed 's/^\tif got < -1 || got > 1 {$/\tif got > 1 {/'
pair condition-cut.go.txt
check "a head that removes a part of an if condition exits 1 (got $code)" "$(is "$code" 1)"
check "it names the call under the whole condition" "$(contains "$out" '^condition-cut.go.txt: TestCondition: the head lost the failure call t.Fatalf("sign(9) = %d, outside -1 to 1", got), under if got < -1 || got > 1, at base line 46$')"

edited "$own/base.go.txt" "$own/row-removed.go.txt" sed '/^\t{0, 0},$/d'
pair row-removed.go.txt
check "a head that removes a row of a package table exits 1 (got $code)" "$(is "$code" 1)"
check "it names the row and the call in the t.Run closure it drives" "$(contains "$out" '^row-removed.go.txt: TestSignTable: the head lost the case {0, 0} of the range at base line 59 (for _, tc := range), which drives the failure call t.Errorf("sign(%d) = %d, want %d", tc.in, got, tc.want), under if got != tc.want, at base line 62$')"
check "it names nothing else" "$(contains "$out" 'the head lost 1 of the failure calls and cases at the base')"

edited "$own/base.go.txt" "$own/case-removed.go.txt" sed 's/map\[string\]int{"negative": -3, "zero": 0}/map[string]int{"negative": -3}/'
pair case-removed.go.txt
check "a head that removes a case of a function's map exits 1 (got $code)" "$(is "$code" 1)"
check "it names that case" "$(contains "$out" '^case-removed.go.txt: TestSignMap: the head lost the case "zero": 0 of the range at base line 70 (for name, n := range)')"

edited "$own/base.go.txt" "$own/added-lines.go.txt" sed -e 's/^\t{5, 1},$/\t{5, 1},\n\t{7, 1},/' \
  -e 's/^\tpositive(t, 3)$/\tpositive(t, 3)\n\tif sign(0) != 0 {\n\t\tt.Error("sign(0) is not 0")\n\t}/'
cat "$own/added-lines.go.txt" - >"$own/added.go.txt" <<'EOF'

func TestAdded(t *testing.T) {
	equal(t, sign(1), 1)
}
EOF
pair added.go.txt
check "a head that adds a row, a call and a test exits 0 (got $code: $out)" "$(is "$code" 0)"

echo "errors"
assertions "$own" --pair base.go.txt
check "a usage error exits 2 (got $code)" "$(is "$code" 2)"
check "it prints the usage" "$(contains "$out" '^usage: test_assertions.go --base')"
printf 'package demo\n\nfunc TestBroken(t *testing.T) {\n' >"$own/broken.go.txt"
pair broken.go.txt
check "a head go/parser refuses exits 2 (got $code)" "$(is "$code" 2)"
check "it names the file" "$(contains "$out" '^test_assertions: broken.go.txt at the head: ')"

summary "test_assertions.go holds each failure call of the base, its condition, its text and its cases"

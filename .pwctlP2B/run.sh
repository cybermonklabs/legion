#!/usr/bin/env bash
# Part two of #18515 (fix/parent-waits-part-two): rows at the head, negative controls (each patch puts one repair back
# and its tests must FAIL), and red rows at the base and at main in git worktrees. Every row prints its tests' RUN and
# PASS/FAIL lines through report.go; a row in which no test ran reads UNKNOWN.
# Run at the repository root: bash .pwctlP2B/run.sh [ROW...]   (no ROW: every row in rows.sh)
set -u
root=$(pwd)
here=$root/.pwctlP2B
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctlP2B.XXXXXX") || { printf 'P2B no scratch directory\n'; exit 2; }
say() { printf 'P2B %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"
report="$out/report"
if ! (cd "$here" && GOWORK=off go build -o "$report" report.go) >"$out/report-build.log" 2>&1; then
	say "UNKNOWN: the reporter did not build"; sed 's/^/P2B report-build | /' "$out/report-build.log"; exit 2
fi
# The reporter's own control: a stream with one pass and one fail is read as such, and an empty one reads UNKNOWN.
printf '%s\n' '{"Action":"run","Test":"TestP"}' '{"Action":"pass","Test":"TestP"}' '{"Action":"run","Test":"TestF"}' \
	'{"Action":"output","Test":"TestF","Output":"    x_test.go:1: bad\n"}' '{"Action":"fail","Test":"TestF"}' |
	"$report" -name selftest -rc 1 -mustfail TestF -mustpass TestP | sed 's/^/  /'
"$report" -name selftest-empty -rc 1 -mustpass TestP </dev/null | sed 's/^/  /'

# gotest NAME DIR PKG RUN [report flags]: go test of the top-level tests RUN matches (anchored; "" = whole package) in
# PKG, from DIR/packages/daemon.
gotest() {
	local name=$1 dir=$2 pkg=$3 re=$4 rc
	shift 4
	local args=(-count="${COUNT:-1}" -json -timeout "${TIMEOUT:-30m}")
	[ -n "$re" ] && args+=(-run "^($re)\$")
	say "row $name: go test $pkg ${args[*]} (in $dir)"
	(cd "$dir/packages/daemon" && go test "$pkg" "${args[@]}" </dev/null >"$out/$name.json" 2>"$out/$name.err")
	rc=$?
	cat "$out/$name.err" "$out/$name.json" | "$report" -name "$name" -rc "$rc" "$@"
}

vetbuild() {
	local name=$1 dir=$2 rc
	shift 2
	(cd "$dir/packages/daemon" && go build ./... && go vet "$@") </dev/null >"$out/$name.log" 2>&1
	rc=$?
	say "RESULT $name exit=$rc lines=$(grep -vc '^go: downloading' "$out/$name.log")"
	grep -v '^go: downloading' "$out/$name.log" | head -60 | sed "s#^#P2B $name | #"
}

restore() { git -C "$1" checkout -q -- packages/daemon && git -C "$1" diff --quiet -- packages/daemon || { say "RESTORE FAILED in $1; stopping"; exit 3; }; }

# control NAME PKG RE [report flags]: put patch NAME on the head, run, restore.
control() {
	local name=$1 pkg=$2 re=$3
	shift 3
	if ! git apply "$here/patches/$name.patch"; then
		say "CONTROL $name: UNKNOWN, the patch did not apply"
		return
	fi
	say "applied $name: $(git diff --stat -- packages/daemon | tail -1)"
	gotest "ctl-$name" "$root" "$pkg" "$re" "$@"
	restore "$root"
}

# at NAME SHA PATCH PKG RE [report flags]: a sparse worktree at SHA with patch PATCH ("" = none), run, remove.
at() {
	local name=$1 sha=$2 patch=$3 pkg=$4 re=$5 wt=$out/wt-$1
	shift 5
	if ! git worktree add -q --no-checkout --detach "$wt" "$sha" 2>"$out/wt-$name.err"; then
		say "ROW $name: UNKNOWN, no worktree at $sha: $(head -3 "$out/wt-$name.err" | tr '\n' ' ')"
		return
	fi
	# Every module go.work uses at SHA, or go refuses the whole workspace (packages/atefake came after the first form).
	local mods
	mods=$(git -C "$wt" show "$sha:go.work" 2>/dev/null | sed -n 's#^[[:space:]]*\./\([^[:space:]]*\)[[:space:]]*$#/\1/#p')
	git -C "$wt" sparse-checkout set --no-cone '/*' '!/*/' /packages/daemon/ /packages/envoy/ /tools/ $mods >/dev/null 2>&1
	git -C "$wt" checkout -q "$sha"
	say "worktree $name at $(git -C "$wt" rev-parse HEAD); sparse modules: ${mods:-none}"
	if [ -n "$patch" ] && ! git -C "$wt" apply "$here/patches/$patch.patch"; then
		say "ROW $name: UNKNOWN, patch $patch did not apply at $sha"
	else
		gotest "$name" "$wt" "$pkg" "$re" "$@"
	fi
	git worktree remove --force "$wt" >/dev/null 2>&1
}

dmn=./internal/daemon
sb=./internal/runtime/sandbox
st=./internal/store
sup=./internal/supervise
. "$here/rows.sh"
if [ $# -eq 0 ]; then
	set -- $ROWS
fi
for row in "$@"; do
	"row_$row"
done
say "done"

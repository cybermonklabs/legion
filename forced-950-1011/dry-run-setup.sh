#!/usr/bin/env bash
# dry-run-setup.sh <repo> <out dir>: runs row950-1011.bound.sh, unchanged but for two lines, in a
# worktree of <repo> at M: each go test invocation becomes a line naming its test and tree, and
# /work/art becomes <case>/art. A local stand-in of rt-store copies each put into <case>/store. A
# local check of the script before the Job, not a run of the control. Three cases:
#   stored     every put succeeds: the script must exit 0 with all twelve invocations stored.
#   no-store   RT_STORE unset: the script must exit 70 before it makes any tree.
#   put-fails  the put of reverted-forced-2.log fails: the script must exit 70 right after it,
#              with that invocation's log and exit status kept in art.
set -uo pipefail
repo=$1 out=$2
here=$(cd "$(dirname "$0")" && pwd)
M=1e3411a725aa98b28411e009695bfb2ee2eee475
mkdir -p "$out" || exit 1
cat >"$out/rt-store" <<'STORE'
#!/usr/bin/env bash
[ "$1" = put ] && [ $# = 3 ] || exit 2
if [ "$3" = "${STAND_IN_FAIL_ON:-}" ]; then
	echo "stand-in store refused $3"
	exit 1
fi
mkdir -p "$STAND_IN_STORE" && cp "$2" "$STAND_IN_STORE/$3" && echo "stored $3 sha256 $(sha256sum <"$2" | cut -c1-64)"
STORE
chmod 0755 "$out/rt-store" || exit 1
git -C "$repo" worktree add -q --detach "$out/src" "$M" || exit 1

dry_case() {
	local name=$1 store=$2 fail_on=$3 dir="$out/$1"
	mkdir -p "$dir/tmp"
	sed -e "s|^ART=/work/art\$|ART=$dir/art|" \
		-e 's|go test -p=1 -race -count=1 -v -timeout 30m -run "^${test}\\$" ./cmd/listener/|echo "would run ${test} in $(pwd)"|' \
		"$here/row950-1011.bound.sh" >"$dir/dry.sh"
	[ "$(grep -c '^ART=' "$dir/dry.sh")" = 1 ] && grep -q 'would run' "$dir/dry.sh" || {
		echo "$name: the substitutions did not apply"
		return 1
	}
	(cd "$out/src" && env -u RT_STORE TMPDIR="$dir/tmp" STAND_IN_STORE="$dir/store" STAND_IN_FAIL_ON="$fail_on" \
		${store:+RT_STORE="$store"} bash "$dir/dry.sh")
	echo "$name: exit $?"
	# Each case's worktrees go before the next case makes its own.
	for tree in "$dir"/tmp/row950-1011.*/*; do
		[ -d "$tree" ] && git -C "$out/src" worktree remove --force "$tree"
	done
}
dry_case stored "$out/rt-store" ""
dry_case no-store "" ""
dry_case put-fails "$out/rt-store" reverted-forced-2.log
git -C "$repo" worktree remove --force "$out/src"

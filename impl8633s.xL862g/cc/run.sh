#!/bin/bash
# Compile check of every control: in a builds Job at --ref with change.diff applied, each lane
# applies its controls one at a time to its own worktree and vets, with the natslive tag, every
# envoy package the control changes a Go file of or names in a command.
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "cc: the change does not apply at $(git rev-parse HEAD)"; exit 3; }
git add -A >/dev/null && git -c user.email=cc@example.invalid -c user.name=cc commit -q -m base || { echo "cc: base commit failed"; exit 3; }
echo "cc: base $(git rev-parse HEAD) over $(git rev-parse HEAD~1)"
ctl=packages/envoy/internal/fanout/controls
ls $ctl/*.patch > /tmp/all.txt
echo "cc: $(wc -l </tmp/all.txt) controls"
lanes=2
lane() {
	local n=$1 dir=/tmp/lane$1 p name pkgs r
	git worktree add -q --detach "$dir" HEAD || { echo "LANE $n worktree failed"; return; }
	awk -v n="$n" -v l="$lanes" 'NR % l == n' /tmp/all.txt | while read -r p; do
		name=$(basename "$p" .patch)
		if ! git -C "$dir" apply --whitespace=nowarn "$PWD/$p" 2>/tmp/lane$n.err; then
			echo "RESULT $name APPLY-FAILED $(head -1 /tmp/lane$n.err)"
			continue
		fi
		pkgs=$( { grep -E '^\+\+\+ b/packages/envoy/.*\.go$' "$p" | sed -E 's#^\+\+\+ b/packages/envoy/(.*)/[^/]*$#./\1/#'; grep -E '^  go -C packages/envoy (test|vet) ' "$p" | grep -oE '\./[A-Za-z0-9_./-]+/?' ; } | sed -E '/\.\.\.$/!s#/?$#/#' | sort -u | tr '\n' ' ')
		if [ -z "$pkgs" ]; then
			echo "RESULT $name NO-GO-PACKAGE"
		else
			go -C "$dir/packages/envoy" vet -tags natslive $pkgs >/tmp/lane$n.out 2>&1
			r=$?
			if [ $r -eq 0 ]; then echo "RESULT $name OK $pkgs"; else echo "RESULT $name VET-FAILED $pkgs"; grep -E '\.go:[0-9]+' /tmp/lane$n.out | head -4 | sed "s#^#  $name: #"; fi
		fi
		git -C "$dir" checkout -q -- . && git -C "$dir" clean -qfd || { echo "LANE $n revert failed at $name"; return; }
	done
}
go -C packages/envoy vet -tags natslive ./internal/fanout/... ./listenerwire/... ./cmd/fanout/ ./cmd/fanoutproto/ >/tmp/basevet.txt 2>&1 && echo "cc: base vet ok" || { echo "cc: BASE VET FAILED"; head -20 /tmp/basevet.txt; }
for n in 0 1; do lane $n 2>&1 | tee /tmp/lane$n.log & done
wait
echo "cc: lanes done"
echo "cc: $(cat /tmp/lane*.log | grep -c '^RESULT .* OK ') ok, $(cat /tmp/lane*.log | grep -c -E '^RESULT .* (APPLY-FAILED|VET-FAILED)') failed, $(cat /tmp/lane*.log | grep -c 'NO-GO-PACKAGE') without a Go package"

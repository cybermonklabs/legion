#!/bin/bash
# Compile check of the named controls (controls.txt) in one tree, one at a time, at --ref with
# change.diff applied: each control is applied, every envoy package it changes a Go file of or names
# in a command is vetted with the natslive tag (unreachable code allowed, since a control's fault
# often returns early), and the control is reverted.
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "cc: the change does not apply at $(git rev-parse HEAD)"; exit 3; }
git add -A >/dev/null && git -c user.email=cc@example.invalid -c user.name=cc commit -q -m base || { echo "cc: base commit failed"; exit 3; }
echo "cc: base $(git rev-parse HEAD) over $(git rev-parse HEAD~1)"
ctl=packages/envoy/internal/fanout/controls
while read -r name; do
	p=$ctl/$name.patch
	if ! git apply --whitespace=nowarn "$p" 2>/tmp/err; then
		echo "RESULT $name APPLY-FAILED $(head -1 /tmp/err)"
		continue
	fi
	pkgs=$( { grep -E '^\+\+\+ b/packages/envoy/.*\.go$' "$p" | sed -E 's#^\+\+\+ b/packages/envoy/(.*)/[^/]*$#./\1/#'; grep -E '^  go -C packages/envoy (test|vet) ' "$p" | grep -oE '\./[A-Za-z0-9_./-]+/?' ; } | sed -E '/\.\.\.$/!s#/?$#/#' | sort -u | tr '\n' ' ')
	if [ -z "$pkgs" ]; then
		echo "RESULT $name NO-GO-PACKAGE"
	elif go -C packages/envoy vet -unreachable=false -tags natslive $pkgs >/tmp/out 2>&1; then
		echo "RESULT $name OK $pkgs"
	else
		echo "RESULT $name VET-FAILED $pkgs"
		grep -E '\.go:[0-9]+' /tmp/out | head -4 | sed "s#^#  $name: #"
	fi
	git checkout -q -- . && git clean -qfd || { echo "cc: revert failed at $name"; exit 4; }
done < "$RT_INPUTS/controls.txt"
echo "cc: done"

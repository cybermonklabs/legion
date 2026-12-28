#!/usr/bin/env bash
# zz.sh: builds evidence servers of the head (HEAD~1) and of the base ($RT_SECOND_ROOT) and runs the tester's attack tests
set -euo pipefail
root=$(git rev-parse --show-toplevel); w=${ZZ_WORK:?}; mkdir -p $w/bin
export GOWORK=off
head=25f88eb4b75177207d1e07eb5eec02fcb3b56887 base=21383ca6e44ed4c4e2d3d0e6d64e70bb1df8ebde
mkdir -p $w/ev-head $w/ev-base
git -C "$root" archive HEAD | tar -x -C $w/ev-head; rm -f $w/ev-head/packages/envoy/cmd/dispatch/zz_*
git -C "$RT_SECOND_ROOT" archive HEAD | tar -x -C $w/ev-base
[ "$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)" = $base ]
b=$root/packages/envoy/loadtest/job/v1-evidence-build.sh
bash $b $w/ev-head $head 2026-12-25T00:00:00Z $w/evd-head $w/bin/dispatch-head >$w/h.log 2>&1 || { tail -30 $w/h.log; exit 1; }
bash $b $w/ev-base $base 2026-12-25T00:00:00Z $w/evd-base $w/bin/dispatch-base >$w/b.log 2>&1 || { tail -30 $w/b.log; exit 1; }
sha256sum $w/bin/*
export DISPATCH_HEAD_SERVER=$w/bin/dispatch-head DISPATCH_BASE_SERVER=$w/bin/dispatch-base
cd "$root/packages/envoy"
unset GOWORK
go test -c -tags testhooks -o $w/bin/dispatch.test ./cmd/dispatch
cd cmd/dispatch
rc=0
"$@" || rc=$?
exit $rc

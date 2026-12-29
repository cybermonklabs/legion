#!/usr/bin/env bash
# zz.sh: builds evidence servers of the head (HEAD~1) and of the base ($RT_SECOND_ROOT) and runs the tester's attack tests
set -euo pipefail
root=$(git rev-parse --show-toplevel); w=${ZZ_WORK:?}; mkdir -p $w/bin
export GOWORK=off
head=139ab2b82cdb059f295b9cc7e77f58e911190267 base=12035c159ec771bf7ccccae76764a913148020aa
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

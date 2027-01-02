#!/usr/bin/env bash
# redo5.sh: once "all5.sh 4" has ended, rows 5 to 7 again where it stopped at row 5's stored faults, then end5.sh
cd /legion/scratch/tmp/impl/login-answer; have() { git -C ../w-lossj rev-parse -q --verify "refs/keep/login-start-r$1" >/dev/null; }
while p=$(pgrep -f 'all5.sh 4' | head -1); [ -n "$p" ]; do tail --pid="$p" -f /dev/null; done
have 5 || { touch applied-row5; bash all5.sh 5; }; bash end5.sh

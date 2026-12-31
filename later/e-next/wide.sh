#!/usr/bin/env bash
# wide.sh <product> <claude/codex hold> <oh-my-pi hold> <driver>: every wide list once, one push at a time
set -euo pipefail
cd /legion/scratch/tmp/tester/later
export TESTER_RUNNER_QUALIFIER="$PWD/remote-qualify.sh"
product=$1 held=$2 piheld=$3 driver=$4
push() { bash /legion/scratch/tmp/tester/sched.sh "$1" "$2" "$driver" "$PWD/e-next/$3" 2>&1 | tail -2; }
push w-claude "$product" wide-claude-plain.txt
push w-claude-held "$held" wide-claude-held.txt
push w-codex "$product" wide-codex-plain.txt
push w-codex-held "$held" wide-codex-held.txt
push w-pi "$product" wide-pi-plain.txt
push w-pi-held "$piheld" wide-pi-held.txt
push w-pi-fork "$product" wide-pi-fork.txt

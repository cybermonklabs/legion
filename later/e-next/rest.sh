#!/usr/bin/env bash
# rest.sh <product> <claude/codex hold> <oh-my-pi hold> <driver>: what is left of each wide list, one push at a time
set -euo pipefail
cd /legion/scratch/tmp/tester/later
export TESTER_RUNNER_QUALIFIER="$PWD/remote-qualify.sh"
product=$1 held=$2 piheld=$3 driver=$4
push() { bash /legion/scratch/tmp/tester/sched.sh "$1" "$2" "$driver" "$PWD/e-next/$3" 2>&1 | tail -2; }
push rest-claude "$product" rest-claude-plain.txt
push rest-claude-held "$held" rest-claude-held.txt
push rest-codex "$product" wide-codex-plain.txt
push rest-codex-held "$held" wide-codex-held.txt
push rest-pi "$product" wide-pi-plain.txt
push rest-pi-held "$piheld" wide-pi-held.txt
push rest-pi-fork "$product" wide-pi-fork.txt

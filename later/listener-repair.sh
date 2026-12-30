#!/usr/bin/env bash
# Usage: listener-repair.sh <commit of the repaired listener, on GitHub>
set -euo pipefail
commit=$1; T=/legion/scratch/tmp/tester; L=$T/later; d=$L/listener-change-3
[[ $commit =~ ^[0-9a-f]{40}$ ]]
sed "s/HOST_RECORDS_LISTENER_AFTER=[0-9a-f]\{40\}/HOST_RECORDS_LISTENER_AFTER=$commit/" "$d/matrix.txt" > "$d/matrix-repaired.txt"
TESTER_RUNNER_QUALIFIER="$L/remote-qualify.sh" bash "$T/sched.sh" "listener-repaired-${commit:0:8}" 3931362c75ec1a920e0753cf3cc908b18d96cd5e "$(cat "$d/driver.commit")" "$d/matrix-repaired.txt"

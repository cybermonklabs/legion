#!/usr/bin/env bash
# Usage: listener-repair.sh <commit of the repaired listener, on GitHub> [waits] [answers]
# Eight jobs, on one and on three NATS servers: the repaired listener takes over from 59.3.0, and from today's listener with its records; on two plugins.
# "waits": the repair holds the expiry walk while a session's relay starts, so its first pass comes a cycle later.
# "answers": the session answers more mail after the notice of the loss, and must not be told again (the row for #16404).
set -euo pipefail
commit=$1; T=/legion/scratch/tmp/tester; L=$T/later; d=$L/listener-change-3
[[ $commit =~ ^[0-9a-f]{40}$ ]]
all=; first=
for word in "${@:2}"; do
  case $word in
    waits) first+=' HOST_RECORDS_WALK_WAITS=1' ;;
    answers) all+=' HOST_RECORDS_MORE_ANSWERS=1' ;;
    *) echo "unknown setting: $word" >&2; exit 2 ;;
  esac
done
{
  sed "s/HOST_RECORDS_LISTENER_AFTER=[0-9a-f]\{40\}/HOST_RECORDS_LISTENER_AFTER=$commit$first$all/" "$d/matrix.txt" "$d/matrix-3copies.txt"
  sed "s/HOST_RECORDS_LISTENER_THEN=[0-9a-f]\{40\}/HOST_RECORDS_LISTENER_THEN=$commit$all/" "$d/matrix-handed-on.txt" "$d/matrix-handed-on-3copies.txt"
} > "$d/matrix-repaired.txt"
cat "$d/matrix-repaired.txt"
[[ ${DRY:-} != 1 ]] || exit 0
TESTER_RUNNER_QUALIFIER="$L/remote-qualify.sh" bash "$T/sched.sh" "listener-repaired-${commit:0:8}" 3931362c75ec1a920e0753cf3cc908b18d96cd5e "$(cat "$d/driver.commit")" "$d/matrix-repaired.txt"

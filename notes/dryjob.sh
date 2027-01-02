#!/usr/bin/env bash
set -uo pipefail
cd /legion/scratch/tmp/et/ws/excerpts; exec 9>/legion/scratch/tmp/wr/th/git.lock; flock 9
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
c() { printf '%s\n\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n' "$3" | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$1" -p "$2"; }
L=$(c "refs/keep/dry-landed^{tree}" "$(git rev-parse refs/keep/dry-landed^)" "scratch: the open change on main, not for merge (INFRA-7364)")
C=$(c "refs/keep/dry-mine^{tree}" "$L" "scratch: the waiting edits restored one after the other on it, not for merge (INFRA-7364)")
git update-ref refs/keep/dry-landed $L; git update-ref refs/keep/dry-mine $C; echo "COMMIT $C"
bash /legion/scratch/tmp/et/bin/push-scratch.sh "$C:scratch/infra-7364-waiting-edits-dry" || { echo "JOB EXIT push"; exit 1; }
flock -u 9; cd /legion/scratch/tmp; export RT_TURN_ARRIVED_NS=1798621000000000000
bash et/bin/queue-sh.sh wr-dry "$C" "$(cat wr/job8.txt)" --class build-nosandbox --request-limits --cpus 8 --mem 24Gi --postgres-mem 10Gi --postgres-cpus 4 --deadline 7200
echo "JOB EXIT $?"

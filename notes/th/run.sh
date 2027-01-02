#!/usr/bin/env bash
# run.sh <name> <parent ref>: the instrumented case on that commit, as one Bazel Job
set -uo pipefail
W=/legion/scratch/tmp/wr/th; name=$1; cd /legion/scratch/tmp/et/ws/excerpts || exit 1; P=$(git rev-parse "$2^{commit}")
exec 9>$W/git.lock; flock 9
idx=$(mktemp -u $W/idx.XXXXXX); export GIT_INDEX_FILE=$idx; git read-tree "$P" || exit 1
git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/typing-hold.e2e.ts),packages/dispatch/e2e/typing-hold.e2e.ts" || exit 1
git update-index --cacheinfo "100755,$(git hash-object -w --no-filters $W/suite.sh),packages/dispatch/e2e/tools/dispatch-browser-shard-suite.sh" || exit 1
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$(printf 'scratch: one browser case many times, not for merge (INFRA-7364)\n\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n' | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$(git write-tree)" -p "$P") || exit 1
rm -f "$idx"; unset GIT_INDEX_FILE; git update-ref "refs/keep/th-$name" "$C"; echo "COMMIT $name $C on $P"
bash /legion/scratch/tmp/et/bin/push-scratch.sh "$C:scratch/infra-7364-typing-hold-$name" || exit 1; echo PUSHED; flock -u 9
cd /legion/scratch/tmp; export RT_TURN_ARRIVED_NS=1798621000000000000
env LEGION_REMOTE_TEST=/legion/scratch/tmp/el/combined-runner/legion-remote-test.sh rt-turn/rt-turn.sh --ref "$C" --project infra --bazel //packages/dispatch:e2e_full_shard_1082 --class build-nosandbox --cpus 8 --mem 24Gi --deadline 7200
echo "JOB EXIT $?"

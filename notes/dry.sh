#!/usr/bin/env bash
# dry.sh <head of #17019> <main ref>: #17019 as one commit on that main, then my repair on it; pushes nothing
set -uo pipefail
W=/legion/scratch/tmp/wr; cd /legion/scratch/tmp/et/ws/excerpts; exec 9>$W/th/git.lock; flock 9
git fetch --no-tags --no-write-fetch-head --refmap= --negotiation-tip=refs/keep/main-1250 --negotiation-tip=refs/keep/pr-head origin "+$1:refs/keep/pr-head-new" || { echo DRY-END; exit 1; }
M=$(git rev-parse "$2"); H=$(git rev-parse refs/keep/pr-head-new); echo "MAIN $M HEAD $H"
c() { GIT_AUTHOR_NAME=x GIT_AUTHOR_EMAIL=x@example.com GIT_COMMITTER_NAME=x GIT_COMMITTER_EMAIL=x@example.com git commit-tree "$1" -p "$2" -m "$3"; }
T1=$(git merge-tree --write-tree $M $H) || { echo "CONFLICT of #17019 with main"; echo "$T1"; echo DRY-END; exit 2; }
L=$(c "$T1" $M landed); git update-ref refs/keep/dry-landed $L
T2=$(git merge-tree --write-tree --merge-base=refs/keep/repairs-5 $L refs/keep/wr7); s=$?; echo "MY MERGE EXIT $s"; echo "$T2"
[ $s = 0 ] || { echo DRY-END; exit 3; }
C=$(c "$T2" $L mine); git update-ref refs/keep/dry-mine $C; echo "COMMIT $C"; git diff --stat $L $C | cat
echo "== my change against the change that was read"; diff <(git diff refs/keep/repairs-5 refs/keep/wr7 | grep '^[-+]') <(git diff $L $C | grep '^[-+]') && echo "the same lines"
echo "== what changed in docs since the base of the repair"; git diff --stat refs/keep/repairs-5 $L -- packages/envoy/internal/dispatch/docs | tail -40
git grep -nE 'guarded\.update\b|guardedPart\{update:|addApart|waitingIn\(' $C -- packages/envoy/internal/dispatch || echo "no reader of the old form"
echo DRY-END

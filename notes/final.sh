#!/usr/bin/env bash
# final.sh: the repair as one commit on a main that holds #17019 and #22486; pushes nothing
set -euo pipefail
W=/legion/scratch/tmp/wr; cd /legion/scratch/tmp/et/ws/excerpts
git fetch --no-tags --no-write-fetch-head --refmap= --negotiation-tip=refs/keep/main-0412 --negotiation-tip=refs/keep/repairs-5 origin +refs/heads/main:refs/keep/main-final
M=$(git rev-parse refs/keep/main-final); echo "MAIN $M"
git merge-base --is-ancestor e1a28a8bcdd060233cf3a6d84b50856593ca23cb $M || { echo "BAD: main lacks #22486"; exit 2; }
git log --format='%h %s' -400 $M | grep '(#17019)' || { echo "BAD: main lacks #17019"; exit 2; }
T=$(git merge-tree --write-tree --merge-base=refs/keep/repairs-5 $M refs/keep/wr7) || { echo "BAD: conflicts"; echo "$T"; exit 3; }
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$({ cat $W/msgfinal.txt; printf '\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n'; } | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$T" -p $M)
git update-ref refs/keep/wr-final $C; echo "COMMIT $C"; git diff --stat $M $C
echo "== my change against the change that was read"; diff <(git diff refs/keep/repairs-5 refs/keep/wr7 | grep '^[-+]') <(git diff $M $C | grep '^[-+]') && echo "the same lines"
echo "== what main changed in the document service since"; git diff --stat refs/keep/repairs-5 $M -- packages/envoy/internal/dispatch/docs | tail -40
git grep -nE 'guarded\.update\b|guardedPart\{update:|addApart|waitingIn\(' $C -- packages/envoy/internal/dispatch || echo "no reader of the old form"

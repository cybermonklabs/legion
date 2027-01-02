#!/usr/bin/env bash
# final5.sh: unpacks recording run 5, puts it into the joined tree and pushes the one clean merge.
W=/legion/scratch/tmp/impl-9354/ap2.z0Oz; cd $W || exit 1; N=5
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
mkdir new$N || exit 1
grep -a 'CAPTURE:' record$N.log | grep -avF "CAPTURE:/'" | sed 's/^.*CAPTURE://' | tr -d '\r\n' | base64 -d | gunzip | tar -C new$N -xf - || { echo "unpack failed"; exit 1; }
(cd new$N && find . -type f -exec sha256sum {} +) | sort -k2 > new$N.sums
grep -aoE '[0-9a-f]{64}  \./.*' record$N.log | sort -k2 | diff - new$N.sums || { echo "the sums differ"; exit 1; }
echo "$(wc -l < new$N.sums) files, sums match"; python3 compare.py new4 new$N
D=/legion/scratch/tmp/clones/presence-write; export GIT_INDEX_FILE=$W/final.index; rm -f "$GIT_INDEX_FILE"; git -C $D read-tree 119b240b97563eddd70053e802276b7f7570a51a || exit 1
(cd new$N && find . -type f | sed 's#^\./##') | while IFS= read -r f; do git -C $D update-index --cacheinfo "100644,$(git -C $D hash-object -w "$W/new$N/$f"),packages/dispatch/e2e/__recordings__/$f" || exit 1; done || exit 1
T=$(git -C $D write-tree); unset GIT_INDEX_FILE
F=$(git -C $D commit-tree "$T" -p e59dc7ecd961736ce9e260468408eb27b8b51a02 -p 3a5ce03c33acaf72d58a2fabc82a4c906fea3631 -F $W/msg.final); echo "tree $T final $F"; echo $F > final5.sha
git -C $D diff --stat 119b240b9756 $F | cat; git -C $D diff --name-only 119b240b9756 $F | grep -v '^packages/dispatch/e2e/__recordings__/stub/'
git -C $D update-ref refs/keep/absence-pages-w10 $F; git -C $D push origin $F:refs/heads/legion/INFRA-9354.scratch-absence-pages-10; echo "push $?"; git -C $D ls-remote origin refs/heads/legion/INFRA-9354.scratch-absence-pages-10; date -u +%T

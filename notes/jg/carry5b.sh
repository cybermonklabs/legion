#!/usr/bin/env bash
# usage: carry5b.sh <ref under refs/train/check/>; #20221's joined commit carried onto that group, pushed to scratch/INFRA-10507-floor-drops-on-g0102-5b
# It waits up to an hour for the ref. It stops at a conflict, at a migration number used twice and at an object that both sides write.
set -uo pipefail
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; unset GIT_DIR GIT_INDEX_FILE; cd $D
OLD=fd4236351981e694da252e1e976a4db68b198e3f; H=d6c56eef3aaf2b85935287fc4b08e96505b4cd03; M=packages/envoy/internal/dispatch/store/migrations
for _ in $(seq 1 60); do N=$(timeout 30 git --git-dir=$G ls-remote origin "refs/train/check/$1" | cut -f1); [ -n "$N" ] && break; sleep 60; done
[ -n "$N" ] || { echo "no ref $1 within an hour"; exit 1; }
echo "group $N"
git --git-dir=$G -c gc.auto=0 -c pack.threads=1 fetch -q --no-tags origin "+refs/train/check/$1:refs/impl7/group5b" || exit 1
[ "$(git --git-dir=$G rev-parse refs/impl7/group5b)" = "$N" ] || echo "the ref moved: $(git --git-dir=$G rev-parse refs/impl7/group5b)"
N=$(git --git-dir=$G rev-parse refs/impl7/group5b)
git --git-dir=$G merge-tree --write-tree --name-only --merge-base=$OLD $(cat jg/c6) $N > jg/m5b.txt; rc=$?
[ $rc = 0 ] || { echo "conflict $rc"; cat jg/m5b.txt | cut -c1-200; exit 1; }
T=$(head -1 jg/m5b.txt); echo "tree $T"
cat > jg/msg5b <<E
Merge the train's group g0102-5b into the deletion of the unused Dispatch tables

A trial of the join, on a scratch branch: the group's commit is no part of main yet.
The five files of the store package keep both changes, as in the join with g0102-5.
The README's rules on dropping a table of the key fill, the changelog and the recorded statements
hold the points of the outside review.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer
E
bash bin/mk.sh $T - jg/msg5b $H $N > jg/b1; [ -s jg/b1 ] || { echo "no commit"; exit 1; }
B=$(cat jg/b1); echo "commit $B"
echo "== numbers used twice"; git --git-dir=$G ls-tree --name-only $B $M/ | sed 's/.*migrations.//' | grep 'up.sql$' | cut -c1-14 | sort | uniq -d
echo "== files of ours that differ from the join with the old group, without the group's own changes"
git --git-dir=$G diff --name-only $OLD $N | sort > jg/g.files; git --git-dir=$G diff --name-only $(cat jg/c6) $B | sort > jg/b.files; comm -13 jg/g.files jg/b.files
echo "== our change, old and new: the same lines?"
git --git-dir=$G diff $OLD $(cat jg/c6) | grep '^[-+]' | grep -v '^+++\|^---' | sort | sha256sum; git --git-dir=$G diff $N $B | grep '^[-+]' | grep -v '^+++\|^---' | sort | sha256sum
sed "s#refs/impl7/group'#refs/impl7/group5b'#" jg/objs.py > jg/objs5b.py; python3 -I jg/objs5b.py | cut -c1-1500
git --git-dir=$G -c pack.threads=1 push --force origin $B:refs/heads/scratch/INFRA-10507-floor-drops-on-g0102-5b 2>&1 | tail -1

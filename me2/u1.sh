# u1.sh: a head for the test only: settings + OneProject (its side in the conflicted server files) + sources + daemon setting; runs u1
L=/legion/scratch/tmp/git.lock; U=https://github.com/cybermonklabs/legion; W=/legion/scratch/tmp/me2; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH; cd /legion/scratch/tmp/clones/me || exit 1
B=$1; N=$(cat $W/s4.head); S=1dfb093b1f44e2c4b7e78b32b3fc88b676d2940c
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
git merge-tree --write-tree --name-only $B $N > $W/u1.join 2>&1; T=$(sed -n 1p $W/u1.join); sed -n 's/^CONFLICT (content): Merge conflict in //p' $W/u1.join > $W/u1.files
grep -v "^packages/envoy/internal/" $W/u1.files && { echo "a conflict outside the server: stop"; exit 1; }
grep "^CONFLICT" $W/u1.join | grep -v "(content)" && { echo "another kind of conflict: stop"; exit 1; }
export GIT_INDEX_FILE=$W/u1.index; git read-tree $T || exit 1
while read -r f; do git update-index --cacheinfo "$(git ls-tree $B "$f" | awk '{print $1","$3}'),$f" || exit 1; done < $W/u1.files
T=$(git write-tree --missing-ok) || exit 1; unset GIT_INDEX_FILE; rm -f $W/u1.index
J=$(git commit-tree $T -p $B -p $N -m "Trial join for a test run only: OneProject's side in $(wc -l < $W/u1.files) server files") || exit 1; echo "join $J"
git merge-tree --write-tree --name-only --merge-base=$S^ $J $S > $W/u1.src 2>&1 || { grep CONFLICT $W/u1.src; exit 1; }
K=$(git log -1 --format=%B $S | git commit-tree "$(sed -n 1p $W/u1.src)" -p $J -F -) || exit 1; echo "sources $K"
bash $W/join6.sh $K || exit 1; H=$(cat $W/ds.head); git grep -lE '^(<<<<<<<|>>>>>>>) ' $H -- packages/envoy/internal/dispatch packages/envoy-client/src packages/contracts/src; echo $H > $W/u1.head
flock /legion/scratch/tmp/git.push.lock timeout 900 git push -f $U $H:refs/heads/scratch/command-project-trial-me; echo "push $?"
flock $L timeout 900 git -C ../pr1-merge fetch -q --no-tags $U scratch/command-project-trial-me; echo "fetch $?"
cp $W/s4.labels $W/u1.labels; cd /legion/scratch/tmp; AS_NAMED=1 bash start.sh me2 u1 me2/u1.head; grep -qx me2/u1 own.runs || echo me2/u1 >> own.runs
echo "u1.sh ends"

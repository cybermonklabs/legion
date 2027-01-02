# join4.sh: joins the settings server head with #22375, puts the settings piece on the join, pushes the scratch head; starts no run
# usage: join4.sh <settings server head> [<head of #22375>]
L=/legion/scratch/tmp/git.lock; U=https://github.com/cybermonklabs/legion; W=/legion/scratch/tmp/me2; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH; cd /legion/scratch/tmp/clones/me || exit 1
while pgrep -f me2/second/since.sh > /dev/null; do sleep 3; done
H=$1; M=${2:-5ac3edac70451cf1221901f1f3fbb5cb651053ad}; S=$(cat $W/settings.head)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
flock $L timeout 900 git fetch -q --no-tags $U $H || { echo "fetch of $H failed"; exit 1; }
B=$(git rev-parse $S^); echo "piece $S on base $B"
echo "merge base of the two servers' heads: $(git merge-base $H $M)"
git merge-tree --write-tree --name-only $H $M > $W/join4.servers 2>&1 || { echo "conflict: $H with $M"; grep -E 'CONFLICT|fatal' $W/join4.servers; exit 1; }
J=$(git commit-tree "$(sed -n 1p $W/join4.servers)" -p $H -p $M -F - <<E
Join the settings routes at ${H:0:12} with #22375 at ${M:0:12}

Omp-Session: 01a2ca0f-7bde-76e7-9caa-5bbb6b734205
Legion-Role: implementer
E
) || exit 1; echo "join $J"
git merge-tree --write-tree --name-only --merge-base=$B $J $S > $W/join4.piece 2>&1 || { echo "conflict: the piece on $J"; grep -E 'CONFLICT|fatal' $W/join4.piece; exit 1; }
N=$(git log -1 --format=%B $S | git commit-tree "$(sed -n 1p $W/join4.piece)" -p $J -F -) || exit 1; echo "settings $N"
git diff $B $S > $W/join4.was; git diff $J $N > $W/join4.is
echo "files were $(grep -c '^diff --git' $W/join4.was), are $(grep -c '^diff --git' $W/join4.is)"
if diff <(grep -E '^[-+]' $W/join4.was) <(grep -E '^[-+]' $W/join4.is) > $W/join4.diff; then echo "the piece's changed lines are the same"; else echo "the piece's changed lines differ:"; sed -n 1,40p $W/join4.diff; fi
git diff --stat $J $N | cat
Q=$(cat $W/help.head); git merge-tree --write-tree --name-only --merge-base=$Q^ $N $Q > $W/join4.help 2>&1 || { echo "conflict: the help on $N"; grep -E 'CONFLICT|fatal' $W/join4.help; exit 1; }
N1=$N; N=$(git log -1 --format=%B $Q | git commit-tree "$(sed -n 1p $W/join4.help)" -p $N1 -F -) || exit 1; echo "help $N"; echo $N > $W/s4.head; git diff --stat $N1 $N | cat
flock /legion/scratch/tmp/git.push.lock timeout 900 git push --force-with-lease=refs/heads/scratch/command-settings-4-wip:$Q $U $N:refs/heads/scratch/command-settings-4-wip; r=$?; echo "push $r"; [ $r = 0 ] && { echo $N1 > $W/settings.head; echo $N > $W/help.head; }
echo "join4.sh ends"

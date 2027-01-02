# w5.sh <main with #20579>: joins it into #22375 (w4.sh), pushes that one commit to the pull request's branch, starts the run me2/w5
T=/legion/scratch/tmp; W=$T/me2; X=$1; M=5ac3edac70451cf1221901f1f3fbb5cb651053ad; C=$2; U=https://github.com/cybermonklabs/legion; cd $T || exit 1
bash $W/w4.sh $X > $W/w4.out 2>&1; grep -q "w4.sh ends" $W/w4.out || { echo "the join stopped:"; cat $W/w4.out; exit 1; }
N=$(cat $W/w4.head); [ "$(git -C clones/me rev-parse $N^1)" = $M ] && [ "$(git -C clones/me rev-parse $N^2)" = "$(git -C clones/me rev-parse $X)" ] || { echo "wrong parents"; exit 1; }
[ "$(GIT_NO_LAZY_FETCH=1 git -C clones/me log -1 --format=%ae $N)" = "343353655+legion-implementer[bot]@users.noreply.github.com" ] || { echo "wrong author"; exit 1; }
cd clones/me && flock -w 3000 $T/git.push.lock timeout 900 git push --force-with-lease=refs/heads/INFRA-10470/command-asks-me:$M $U $N:refs/heads/INFRA-10470/command-asks-me || { echo "push failed"; exit 1; }
cd $T; flock -w 3000 git.lock timeout 900 git -C clones/pr1-merge fetch -q --no-tags --no-write-fetch-head $U $N; echo "fetch $?"
echo $N > $W/w5.head; AS_NAMED=1 bash start.sh me2 w5 me2/w5.head; echo "start $?"; grep -qx "me2/w5" own.runs || echo me2/w5 >> own.runs
echo "w5.sh ends $N"

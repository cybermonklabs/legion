# land4.sh <sha> <main sha>: fetch main, check for a conflict, push
set -u
S=$1; M=$2
W=/legion/workspaces/cybermonklabs/legion/infra-10519.record-code
[ "$(jj --ignore-working-copy -R $W log --no-graph -r @- -T commit_id)" = "$S" ] || { echo "the workspace does not stand on $S"; exit 9; }
bash $TMPDIR/rec/fresh.sh $S $M > $TMPDIR/rec/fresh33.txt 2>&1; cut -c1-170 $TMPDIR/rec/fresh33.txt
grep -q "merge exit 0" $TMPDIR/rec/fresh33.txt || exit 2
bash $TMPDIR/rec/push.sh $S; echo "push exit $?"; date -u +%T

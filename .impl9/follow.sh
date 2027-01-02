# usage: follow.sh <pod> <RFC3339 since> ; appends the pod's log to loop2.log until the pod ends, from the last stamp seen
P=$1; S=$2; L=$TMPDIR/impl9/loop2.log; K="kubectl --context theorem-us-central1 -n builds"
cd /tmp
while :; do
  timeout 1800 $K logs -f --timestamps -c test --since-time=$S $P 2>>$TMPDIR/impl9/follow.err | while IFS= read -r l; do t=${l%% *}; [[ $t > $S ]] || continue; S=$t; echo $t > $TMPDIR/impl9/follow.at; printf '%s\n' "${l#* }" >> $L; done
  S=$(cat $TMPDIR/impl9/follow.at 2>/dev/null || echo $S)
  tail -5 $L | grep -q 'LOOP OVER' && break
  p=$($K get pod $P -o jsonpath='{.status.phase}' 2>/dev/null); [ "$p" = Succeeded ] || [ "$p" = Failed ] && break
  sleep 10
done
echo "follow over: $p"

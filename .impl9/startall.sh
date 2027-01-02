# usage: startall.sh <commit> <name>... ; starts one cluster job for each <name>.lab, one client at a time, and lets the client go once the job's pod runs
cd $TMPDIR/impl9; c=$1; shift
for n in "$@"; do
  extra=; [ $n = k7 ] && extra="--two-builds-previous 750766b914174612a2bb9614979a54d2dca9f76d"
  rm -f $n.log $n.client
  "$LEGION_REMOTE_TEST" --ref $c $(sed 's/^/--bazel /' $n.lab) --keep-job --deadline 7200 --out $PWD/$n.log $extra > $n.client 2>&1 &
  p=$!
  while kill -0 $p 2>/dev/null; do grep -q 'attempt 1: pod' $n.client && break; sleep 3; done
  if kill -0 $p 2>/dev/null; then kill $p; wait $p 2>/dev/null; fi
  echo "$n $(date -u +%T) $(grep -o 'attempt 1: pod [^ ]*' $n.client || tail -2 $n.client | cut -c1-300)"
done

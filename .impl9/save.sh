# usage: save.sh <name>... ; every 20 s the log of each job into <name>.pod while its pod lives, since a pod goes as soon as it ends; ends when one more job is over
cd $TMPDIR/impl9
while :; do
  for n in "$@"; do
    [ -f $n.end ] && continue; [ -f $n.client ] || continue
    p=$(grep -o 'attempt 1: pod [^ ]*' $n.client | tail -1 | cut -d' ' -f4); [ -n "$p" ] || continue
    c=$(grep -o 'placed the Job on the worker [^ ]*' $n.client | tail -1 | sed 's/.* //')
    if kubectl --context ${c:-theorem-us-central1} -n builds --request-timeout=60s logs -c test $p > $n.new 2>$n.poderr; then mv $n.new $n.pod
    elif grep -q 'NotFound\|not found' $n.poderr; then date -u +%T > $n.end; echo "ENDED $n $p $(cat $n.end)"; grep -a '^Executed\|^//.*\(FAILED\|TIMEOUT\)\|^RESULT\|^ALL RUNS\|w2 end' $n.pod | cut -c1-200 | tail -30; exit 0; fi
    if grep -a -q '^Executed [0-9]* out of\|^ALL RUNS\|^== w2 end' $n.pod; then date -u +%T > $n.end; echo "ENDED $n $p $(cat $n.end)"; grep -a '^Executed\|^//.*\(FAILED\|TIMEOUT\)\|^RESULT\|^ALL RUNS\|w2 end' $n.pod | cut -c1-200 | tail -30; exit 0; fi
  done
  sleep 20
done

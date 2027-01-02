#!/usr/bin/env bash
# usage: queue14.sh; the key fill of v102.6.0, v107.0.0 and v102.0.0 beside the seven deletions
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/jn_*.{out,log,sum}
there $(cat $D/jn1) scratch/INFRA-10507-fill-beside-drops

for v in 102.6.0 107.0.0; do n=jn_$v
 ( for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $(cat $D/jn1) --out $D/$n.log --two-builds-previous legion-envoy-v$v --bazel $E/cmd/dispatch:zz_fill_beside_drops_test > $D/$n.out 2>&1; grep -aqE 'refused the Job|cannot fetch commit' $D/$n.out || break; sleep 20; done
   bash $D/evs.sh $n > $D/$n.ev 2>&1
   { grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/$n.out | tail -1; cat $D/$n.log $D/art/$n/out.txt | tr -d '\026' | grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ *--- (FAIL|PASS): |zz_[a-z_]*_test.go:[0-9]+: |ERROR: ' | cut -c1-1200 | sort -u | head -70; } > $D/$n.tmp 2>&1; mv $D/$n.tmp $D/$n.sum ) & started $n; done
wait; for v in 102.6.0 107.0.0; do echo "== $v"; cut -c1-700 $D/jn_$v.sum; done

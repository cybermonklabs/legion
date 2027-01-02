#!/usr/bin/env bash
# usage: queue11.sh; the released servers and their key fill at #20221's next head
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
cd /legion/workspaces/cybermonklabs/legion/infra-10507; rm -f $D/z19.{sum,out,log}
Z=$(cat $D/pr19); there $Z scratch/INFRA-10507-proof-next
for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $Z --out $D/z19.log --two-builds-previous legion-envoy-v103.0.1 --bazel $E/cmd/dispatch:zz_floor_drops_test --bazel $E/cmd/dispatch:zz_key_fill_test > $D/z19.out 2>&1; echo "z19 exit $?" >> $D/z19.out; grep -aqE 'refused the Job|cannot fetch commit' $D/z19.out || break; sleep 30; done
{ grep -aoh '2027[^/ ]*-[0-9a-f]\{12\}-[0-9a-f]\{4\}' $D/z19.out | tail -1; tr -d '\026' < $D/z19.log | grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ *--- (FAIL|PASS): |zz_[a-z_]*_test.go:[0-9]+: |cap [0-9]+ s' | sed 's/  */ /g' | cut -c1-330 | sort | uniq -c | head -60; } > $D/z19.tmp 2>&1; mv $D/z19.tmp $D/z19.sum; cat $D/z19.sum

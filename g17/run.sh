#!/bin/bash
# run.sh <a|b|c> <sha> <n>
k=$1 r=$2 n=$3; cd /legion/workspaces/cybermonklabs/legion/infra-10519.record-code
O=$TMPDIR/rec/g17/$k$n
"$LEGION_REMOTE_TEST" --ref $r --out $O.log --cpus 30 --cpu-request 16 --mem 80Gi --sh "$(cat $TMPDIR/rec/g17/$k.sh)" > $O.out 2>&1; echo "$k$n exit $? $(date -u +%T)"
grep -aE "^D " $O.log | cut -c1-420 | head -260

#!/usr/bin/env bash
# go.sh <name> <base> <cpus> <mem> [<disk>] [<delay>]: one worker's full run; prints what a report needs
set -u
n=$1; cd $TMPDIR/remote; sleep ${6:-0}
RT_FLAGS="--cpus $3 --cpu-request $([ $3 -gt 8 ] && echo 6 || echo 4) --mem $4 --work-disk ${5:-64Gi}" bash sh.sh $2 $n $n.full.sh "INFRA-10465 $n" > $n.o 2>&1
tail -1 $n.o | cut -c1-300
sed -n '/^\(on\|tree\|base\|==\|gofmt\)/,$p' $n.log | sed '/^GENERATED-BEGIN/,/^GENERATED-END/d' | grep -avE '^[A-Za-z0-9+/=]{60,}$' | grep -av 'storetest: \|level=INFO\| INFO \|go: downloading\|^=== \|fill completed' | cut -c1-260 | tail -170

#!/bin/bash
# ran.sh <log name>: counts the tests in the test.log files of a cluster run
C=$TMPDIR/i7055/cluster; U=$(grep -ohE 'gs://[^ ",]*artifacts.tar.gz' $C/$1.out $C/$1.log | head -1); D=$(mktemp -d $TMPDIR/i7055/art.XXXX)
echo "$U"; (gcloud storage cp "$U" $D/a.tgz || gsutil cp "$U" $D/a.tgz) >/dev/null 2>$D/err || { tail -3 $D/err; exit 1; }
mkdir $D/x && tar -xzf $D/a.tgz -C $D/x
find $D/x -name test.log | while read -r f; do echo "$(echo ${f#$D/x/} | grep -oE '[a-z0-9_]+_test(_shard_[0-9]+)?/' | tail -1) pass $(grep -acP '^\x16?--- PASS' $f) fail $(grep -acP '^\x16?--- FAIL' $f) skip $(grep -acP '^\x16?--- SKIP' $f)"; [ -n "$2" ] && grep -ahE "^.?(    )?--- .*($2)" $f; done

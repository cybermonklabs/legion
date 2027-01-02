# usage: trial.sh <name>
cd $TMPDIR/rs; n=$1; H=$(cat $n)
"$LEGION_REMOTE_TEST" --ref $H --out $TMPDIR/rs/$n.log --sh 'cd packages/envoy && go test -vet=off -tags testhooks ./internal/dispatch/doctext/... ; go vet -tags testhooks ./internal/dispatch/pmdoc/ ./internal/dispatch/doctext/... ; go test -tags testhooks ./internal/dispatch/pmdoc -run "Source|Stored|Listing|Task|Splice"' > $n.out 2>&1; echo exit $?; grep -nE '^(ok|FAIL|---|#|panic)|vet:|undefined|\.go:[0-9]+' $n.log | cut -c1-600 | head -60; tail -2 $n.out | cut -c1-200

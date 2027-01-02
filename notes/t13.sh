cd /legion/scratch/tmp/tmp.fpYWUuXOW2/next-cut
export DISPATCH_TEST_DATABASE_URL="postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable" ZZ_TEXTS=$TMPDIR/texts
go -C packages/envoy test -overlay $TMPDIR/zz/overlay.json -tags testhooks -count=1 -v -timeout 25m ./internal/dispatch/store/cmd/baseline -run "$1" > $TMPDIR/t13.log 2>&1
grep -aE "^\s*--- FAIL|^(ok|FAIL|panic)|^#|\.go:[0-9]+:[0-9]+" $TMPDIR/t13.log | cut -c1-200 | sed -n 1,40p

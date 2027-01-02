set -u
export GOFLAGS=-p=3
exec 9>$TMPDIR/rec/build.lock; flock 9
cd $TMPDIR/join/claims/packages/envoy
go build -tags testhooks ./internal/dispatch/delivery ./internal/dispatch/store || exit 1
go vet ./internal/dispatch/delivery >/dev/null; echo "plain vet $?"
for w in legion claims; do
  cd $TMPDIR/join/$w/packages/envoy
  cp $TMPDIR/rec/claimsql/dump_test.go.txt internal/dispatch/delivery/zz_dump_test.go
  CLAIMS_OUT=$TMPDIR/rec/claimsql/$w.sql go test -tags testhooks ./internal/dispatch/delivery -run '^TestDumpItemClaimSQL$' -count=1 2>&1 | tail -30
  rm internal/dispatch/delivery/zz_dump_test.go
done
wc $TMPDIR/rec/claimsql/*.sql

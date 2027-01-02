set -u
S=$1; T=$TMPDIR/join/legion; export GOFLAGS=-p=3
exec 9>$TMPDIR/rec/build.lock; flock 9
git -C $T checkout -q --detach $S || exit 9
cd $T/packages/envoy; echo "tree $(git rev-parse HEAD) $(date -u +%T)"
go build ./... ; echo "build exit $? $(date -u +%T)"
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
go test -tags testhooks ./internal/dispatch/store/ -timeout 10m -run "^($(cat $TMPDIR/rec/rr.txt))\$" > $TMPDIR/rec/rules37.txt 2>&1; echo "rules exit $? $(date -u +%T)"

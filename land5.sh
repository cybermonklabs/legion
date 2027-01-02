# land5.sh <sha> <main sha> "<vet packages>" : build, vet, two tests, go work sync, conflict check, push
set -u
W=/legion/workspaces/cybermonklabs/legion/infra-10519.record-code
S=$1; M=$2
export GOFLAGS=-p=3 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
[ "$(jj --ignore-working-copy -R $W log --no-graph -r @- -T commit_id)" = "$S" ] || { echo "the workspace does not stand on $S"; exit 9; }
cd $W/packages/envoy
exec 9>$TMPDIR/rec/build.lock; flock 9
go build ./... 2>&1 | grep -v "go: down"; b=${PIPESTATUS[0]}; echo "build exit $b"; date -u +%T; [ $b = 0 ] || exit 1
go test -tags testhooks ./internal/dispatch/api/issues -count=1 -run '^TestEveryEventTypeIsOnceAWriteOrNone$' 2>&1 | tail -15; t=${PIPESTATUS[0]}; echo "event types exit $t"; [ $t = 0 ] || exit 3
go vet -tags testhooks $3; c=$?; echo "vet exit $c"; date -u +%T; [ $c = 0 ] || exit 1
go test -tags testhooks ./internal/dispatch/delivery -count=1 -run 'TestAPullRequestDoesNotWaitBehindTheReadinessOfChecks|TestOfTheListenersReadiness|TestIntakeKeyWantsOnly' > $TMPDIR/rec/l5.test 2>&1; t=$?; grep -E "^(ok|FAIL|---)|_test.go:" $TMPDIR/rec/l5.test | tail -15; echo "intake tests exit $t"; [ $t = 0 ] || exit 3
flock -u 9
[ -z "$(jj -R $W diff -r @ --summary)" ] || { echo "the working copy changed"; exit 8; }
bash $TMPDIR/rec/land4.sh $S $M

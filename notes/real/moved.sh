# moved.sh <commit>: the tester's 17 histories at a commit, off the pod
c=$1; b=$(gzip -9c $TMPDIR/zz_moved_test.go | base64 -w0)
"$LEGION_REMOTE_TEST" --ref $c --postgres-cpus 4 --cpus 8 --out $TMPDIR/real/moved.log --sh "echo $b | base64 -d | gunzip > packages/envoy/internal/dispatch/store/cmd/baseline/zz_moved_test.go && go -C packages/envoy test -tags testhooks -v -count=1 -timeout 40m -run '^TestZZMoved\$' ./internal/dispatch/store/cmd/baseline" > $TMPDIR/real/moved.out 2>&1; echo "exit $?"
grep -a "^ZZ \|^ok\|^FAIL\|^---" $TMPDIR/real/moved.log | cut -c1-330
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $TMPDIR/real/moved.out | head -1

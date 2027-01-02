cd $TMPDIR/engine-probe; a=$1; shift; o=$PWD/both-$a.out
for try in 1 2 3; do
  (cd /tmp && "$LEGION_REMOTE_TEST" --ref 312bc9cd6a6bc7742c33d0abd6811f4cb4ab48b7 "$@" --cpus 8 --mem 20Gi --out $TMPDIR/engine-probe/both-$a.log --tail 5 --sh "$(cat $TMPDIR/engine-probe/both.sh)") > $o 2>&1; x=$?
  grep -q "runs the test" $o && { echo "$a exit $x"; break; }
  echo "$a: no start, try $try, exit $x: $(tail -2 $o | cut -c1-200)"; sleep 20
done
grep "^ *[0-9]* LARGE\|^ *[0-9]* FAULT\|^no fault\|^SIZE\|^ALL\|^FLAG\|^panic\|_test.go:[0-9]*: \|^--- FAIL" both-$a.log | cut -c1-200

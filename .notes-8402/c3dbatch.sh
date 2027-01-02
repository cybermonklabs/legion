cd $TMPDIR/engine-probe; ref=$1; rm -f batch.log batch.out
for try in 1 2 3 4; do
  (cd /tmp && "$LEGION_REMOTE_TEST" --ref $ref --class build-nosandbox --cpus 9 --mem 32Gi --request-limits --out $TMPDIR/engine-probe/batch.log --tail 5 --sh "sed -i 's#bun install#/work/bin/rt-npm-cache bun install#' .github/engine-measure.sh; mkdir -p /work/tmp; RUNNER_TEMP=/work/tmp PART=sizes TEST=TestBatch bash .github/engine-measure.sh") > batch.out 2>&1; x=$?
  grep -q "runs the test" batch.out && { echo "exit $x"; break; }
  echo "no start, try $try, exit $x: $(tail -2 batch.out | cut -c1-200)"; sleep 15
done
grep "^Model\|^CPU(s)\|^== \|^TIME\|_test.go\|panic" batch.log | cut -c1-190

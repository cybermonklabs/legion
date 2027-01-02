cd $TMPDIR/engine-probe; ref=$1; rm -f c3d.log c3d.out
for try in 1 2 3; do
  (cd /tmp && "$LEGION_REMOTE_TEST" --ref $ref --class build-nosandbox --cpus 9 --mem 32Gi --request-limits --out $TMPDIR/engine-probe/c3d.log --tail 5 --sh "sed -i 's#^bun install#/work/bin/rt-npm-cache bun install#' .github/engine-measure.sh; mkdir -p /work/tmp; RUNNER_TEMP=/work/tmp PART=sizes bash .github/engine-measure.sh") > c3d.out 2>&1; x=$?
  grep -q "runs the test" c3d.out && { echo "exit $x"; break; }
  echo "no start, try $try, exit $x: $(tail -2 c3d.out | cut -c1-200)"; sleep 15
done
grep -o "c3d-[a-z0-9-]*\|n2d-[a-z0-9-]*\|c4d-[a-z0-9-]*\|c3-[a-z0-9-]*" c3d.out | sort | uniq -c | sed -n 1,4p; grep "^Model\|^CPU(s)\|_test.go\|panic" c3d.log | cut -c1-170; grep "^TIME" c3d.log | grep "1023 KB\|10[0-9][0-9] KB\|together 3" | sed 's/  */ /g' | cut -c1-170

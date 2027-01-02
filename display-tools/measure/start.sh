set -u
cd $TMPDIR/disp/measure
n=$1; shift
c=$(cat measure.commit)
"$LEGION_REMOTE_TEST" --ref $c --class build-timing-c4d --request-limits --cpus 9 --mem 24Gi --out $PWD/run$n.log --sh 'set -e; /work/bin/rt-npm-cache bun install --frozen-lockfile >/dev/null 2>&1; (cd packages/proof-editor && bun scripts/build-engine-bundle.ts --out ../envoy/internal/dispatch/mdengine/engine.js); export GOMEMLIMIT=18GiB; WORK=/work/tmp/speed OUT=/work/tmp/speedout bash packages/envoy/internal/dispatch/enginespeed/run.sh '"$1" > run$n.out 2>&1
echo "exit $?"
grep -E '^(DISPLAY|WRITES|COUNTS)|panic|rror' run$n.log | tail -70 | cut -c1-420
tail -5 run$n.out | cut -c1-300

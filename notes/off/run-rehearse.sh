head=$1; name=$2; deployed=$3
b=$(gzip -9c $TMPDIR/off/rehearse.sh | base64 -w0)
"$LEGION_REMOTE_TEST" --ref $head --postgres-cpus 4 --cpus 8 --artifacts /work/out --out $TMPDIR/off/$name.log --sh "echo $b | base64 -d | gunzip > /work/out/cut.sh && bash /work/out/cut.sh $head $deployed" > $TMPDIR/off/$name.out 2>&1; echo "exit $?"
grep -a "^@@\|^--- \|^[0-9a-f]\{64\}" $TMPDIR/off/$name.log | cut -c1-400
grep -ao "run 2027[0-9TZ]*-[0-9a-f]*-[0-9a-f]*" $TMPDIR/off/$name.out | head -1; tail -3 $TMPDIR/off/$name.out | cut -c1-300

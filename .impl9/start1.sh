# usage: start1.sh <name> <commit> <command file> [option]... ; one --sh Job, and the client goes once the job's pod runs
cd $TMPDIR/impl9; n=$1; c=$2; f=$3; shift 3; rm -f $n.log $n.client
"$LEGION_REMOTE_TEST" --ref $c --sh "$(cat $f)" --class build-nosandbox-spot --cpus 12 --mem 24Gi --work-disk 64Gi --keep-job --deadline 5400 --out $PWD/$n.log "$@" > $n.client 2>&1 &
p=$!; while kill -0 $p 2>/dev/null; do grep -q 'attempt 1: pod' $n.client && break; sleep 3; done
kill -0 $p 2>/dev/null && { kill $p; wait $p 2>/dev/null; }
echo "$n $(date -u +%T) $(grep -o 'attempt 1: pod [^ ]*' $n.client || tail -3 $n.client | cut -c1-300)"

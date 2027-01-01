# one-verdict.sh RUN JOB [CHARS]
r=$1; n=$2; d=/legion/scratch/tmp/tester/cfinal/run-$r/tester-$n; [ -d $d ] || { mkdir -p $d && gh run download $r -R cybermonklabs/legion -n tester-$n -D $d 2>&1 | head -1; }
echo "## $n"; for f in $(find $d -name verdicts.jsonl); do python3 -I -c "
import json,sys
for l in open(sys.argv[1]):
    v=json.loads(l); print('  ',v.get('name'),v.get('verdict'),str(v.get('reason') or '')[:int(sys.argv[2])].replace(chr(10),' '))" "$f" "${3:-500}"; done

# wide.sh NAME PATCH PLAYS-PER-SHARE FIRST: 30 shares on the build cluster
D=/legion/scratch/tmp/t9024/plan360/endings; n=$1; mkdir -p $D/wide; python3 $D/late/job.py $D/wide/$n.sh $2 $3 $4; cd /legion/workspaces/cybermonklabs/legion/infra-9024
for i in 1 2 3 4 5; do "$LEGION_REMOTE_TEST" --ref 4bb1f62bafd88ac72cd9eb8086ffb7bb22f5aca7 --class build-nosandbox-spot --title "tester-9024 late orders $n" --out $D/wide/$n.log --cpus 30 --mem 48Gi --deadline 5400 --tail 5 --sh "$(cat $D/wide/$n.sh)" > $D/wide/$n.runner.txt 2>&1; x=$?; [ $x = 70 ] || break; sleep 20; done
echo "$n EXIT=$x"; grep -aE '^(PATCH|BUILD|ORDERS|LATE) ' $D/wide/$n.log; python3 $D/late/show.py $D/wide/$n.log 0 0 | cut -c1-200
python3 - $D/wide/$n.log <<'P'
import re,collections,sys
c=collections.Counter()
for n,w in re.findall(r'^SEEN (\d+) (.*)$',open(sys.argv[1],errors='replace').read(),re.M): c[w]+=int(n)
print('situations:'); [print(n,w) for w,n in c.most_common()]
P

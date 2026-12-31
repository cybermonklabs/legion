# cluster-form.sh NAME SECONDS FIRST JOB: random orders for SECONDS in each of 28 processes on the form that form.sh has laid out as NAME, on the cluster.
D=/legion/scratch/tmp/t9024/plan360/endings/late; O=$D/../olds; n=$4; J=$O/job-$n.sh; X=$O/pack-$n; v=a794700e13af; T=$O/part-$v/packages/envoy; rm -rf $X; mkdir -p $X/nativeclient
python3 - $O/form-$1/overlay.json $T/nativeclient $X/nativeclient <<'P'
import glob,json,os,shutil,sys
r=json.load(open(sys.argv[1]))['Replace']; N,X=sys.argv[2:4]; r={os.path.normpath(k):v for k,v in r.items()}
for f in glob.glob(N+'/*.go'):
    if os.path.normpath(f) not in r: shutil.copy(f,X)
for k,v in r.items():
    if v: shutil.copy(v,X+'/'+os.path.basename(k))
P
( cd $T && tar c $(git --git-dir=/legion/scratch/tmp/infra9024-r12.Vz7asB/rolemail/.git diff --name-only --diff-filter=AM 4e9ff71d8f68 $v -- packages/envoy ":!packages/envoy/nativeclient" ":!packages/envoy/internal/rolemailruns" | grep "[.]go$" | grep -v _test.go | cut -d/ -f3-) -C $X nativeclient | xz -9e | base64 -w0 > $O/$n.b64 ); ls $X/nativeclient | wc -l; wc -c < $O/$n.b64
cat > $J <<X
set -e; cd packages/envoy; rm -f nativeclient/*.go; base64 -d <<'B' | xz -d | tar x
$(cat $O/$n.b64)
B
export GOWORK=off GOFLAGS=-buildvcs=false; go test -c -vet=off -o /work/tmp/lease.test ./nativeclient && echo BUILT || exit 9; cd nativeclient; set +e
for i in \$(seq 0 27); do FIRST=\$(( $3 + i * 100000000 )) PLAYS=100000000 SECONDS=$2 SHARES=1 GOMAXPROCS=1 /work/tmp/lease.test -test.timeout 80m -test.run TestNoOrderOfLate > /work/tmp/l\$i.txt 2>&1 & done; wait
for i in \$(seq 0 27); do echo "PART \$i"; grep -v '^SEEN' /work/tmp/l\$i.txt | cut -c1-220; done | gzip -9 | base64 -w200 | sed 's/^/Z /'; echo ALL_DONE
X
[ "$DRY" ] && exit 0
export LEGION_REMOTE_TEST_OWN_ACCOUNT=1 LEGION_REMOTE_TEST_SRC_BUNDLE=off
bash /legion/scratch/tmp/t9024/session/rt.sh $O/$n.runner.txt --ref 4e9ff71d8f68c46ce0ca086b60ece7f93f9fa351 --class build-nosandbox-spot --title "tester-9024 lease search $n" --out $O/$n.log --cpus 30 --mem 48Gi --deadline 5400 --tail 3 --sh "$(cat $J)"; echo "$n exit $? $(grep -oE 'run 2026[-0-9TZ]+-[0-9a-f]+-[0-9a-f]+' $O/$n.runner.txt | tail -1)"
grep -a '^Z ' $O/$n.log | cut -c3- | base64 -d | gzip -d > $O/rand-$n.txt; python3 $D/show.py $O/rand-$n.txt 0 0 | cut -c1-200 | head -60

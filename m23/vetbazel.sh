# vetbazel.sh <name> <commit file in m23> <branch>: CI's two vets of Envoy as Bazel labels, behind the launch lock
M=/legion/scratch/tmp/m23; G=/legion/repos/github.com/cybermonklabs/legion; export LEGION_REMOTE_TEST_SRC_BUNDLE=off REF=$(cat $M/$2)
[ "$(git -C $G ls-remote origin refs/heads/$3 | cut -f1)" = "$REF" ] || { echo "origin/$3 does not hold $REF"; exit 6; }
cd /legion/scratch/tmp/rq; bash $M/lock.sh /legion/scratch/tmp/rq/$1.out bash rt.sh $1 --tail 120 --bazel //packages/envoy:go_vet_linux --bazel //packages/envoy:go_vet_darwin | tail -4 | cut -c1-250
grep -aE 'Executed [0-9]+ out of|^//packages/envoy:go_vet' $1.log | cut -c1-170; grep -aE 'ERROR|\.go:[0-9]+:[0-9]+:' $1.log | sort -u | head -20 | cut -c1-250; date -u +%H:%M:%S

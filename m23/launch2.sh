# launch2.sh: pushes the fixed join and the pair, then vets both in one Job at the pair
M=/legion/scratch/tmp/m23; G=/legion/repos/github.com/cybermonklabs/legion; OWN=$(cat $M/headfix); export REF=$(cat $M/headpair) LEGION_REMOTE_TEST_SRC_BUNDLE=off
[ "$(git -C $G rev-parse $REF^1)" = "$OWN" ] || { echo "the pair does not stand on $OWN"; exit 6; }
on() { git -C $G ls-remote origin refs/heads/$1 | cut -f1; }
for x in "scratch/INFRA-10507-ref-queues-g5b $OWN" "scratch/INFRA-10507-ref-queues-with-small-rows-2 $REF"; do set -- $x; [ "$(on $1)" = "$2" ] || git -C $G push -q origin +$2:refs/heads/$1 2>&1 | grep -v '^remote' | tail -3; [ "$(on $1)" = "$2" ] || { echo "origin does not hold $2 at $1"; exit 6; }; echo "$1 = $2"; done
[ "${PUSHONLY:-}" = 1 ] && exit 0
date -u +%H:%M:%S; cd /legion/scratch/tmp/rq
bash $M/lock.sh /legion/scratch/tmp/rq/VETP.out bash rt.sh VETP --tail 200 --cpus 16 --cpu-request 12 --mem 48Gi --work-disk 96Gi --sh "$(sed "s/@@OWN@@/$OWN/g" $M/vet2.sh)" | tail -4 | cut -c1-250
grep -aE '^== ' VETP.log | cut -c1-160; grep -qa '^== all=0' VETP.log || { echo "vet failed"; grep -avE '^==' VETP.log | tail -40 | cut -c1-250; }
date -u +%H:%M:%S

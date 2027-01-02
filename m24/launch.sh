# launch.sh: pushes m24/head, then one vet Job at it
M=/legion/scratch/tmp/m24; N=/legion/scratch/tmp/m23; G=/legion/repos/github.com/cybermonklabs/legion; BR=scratch/INFRA-10507-pair-with-22458; export REF=$(cat $M/head) LEGION_REMOTE_TEST_SRC_BUNDLE=off
git -C $G push -q origin +$REF:refs/heads/$BR 2>&1 | grep -v '^remote' | tail -3; [ "$(git -C $G ls-remote origin refs/heads/$BR | cut -f1)" = "$REF" ] || { echo "origin does not hold $REF"; exit 6; }
echo "$(date -u +%H:%M:%S) $BR = $REF"; cd /legion/scratch/tmp/rq
${NOLOCK:-bash $N/lock.sh /legion/scratch/tmp/rq/VETQ.out} bash rt.sh VETQ --tail 200 --cpus 16 --cpu-request 12 --mem 48Gi --work-disk 96Gi --sh "$(cat $N/vetall.sh)" | tail -4 | cut -c1-250
grep -aE '^== .*exit|^== bad' VETQ.log | cut -c1-160; grep -qa '^== bad=0' VETQ.log || { echo "vet failed"; grep -avE '^==' VETQ.log | tail -40 | cut -c1-250; }
date -u +%H:%M:%S

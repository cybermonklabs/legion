# revert_run.sh <name>: checks the pushed revert (m23/headrevert) against the change that it takes back (m23/headfix), with both trees in one Job
M=/legion/scratch/tmp/m23; G=/legion/repos/github.com/cybermonklabs/legion; export LEGION_REMOTE_TEST_SRC_BUNDLE=off REF=$(cat $M/headrevert); C=$(cat $M/headfix)
[ "$(git -C $G ls-remote origin refs/heads/scratch/INFRA-10507-ref-queues-revert | cut -f1)" = "$REF" ] || { echo "origin does not hold $REF"; exit 6; }
cd /legion/scratch/tmp/rq; bash $M/lock.sh /legion/scratch/tmp/rq/$1.out bash rt.sh $1 --tail 200 --cpus 12 --cpu-request 8 --mem 32Gi --work-disk 64Gi --second-ref $C --sh "$(cat $M/revert_job.sh)" | tail -4 | cut -c1-250
grep -aE '^== ' $1.log | cut -c1-170; grep -aE '^(migrations of the change|migrate:|open:|read:)' $1.log | cut -c1-200; date -u +%H:%M:%S

# chain.sh: the join of #21499 with the train's group, at m23/head: the vet, then the tests of labels.join, one Job at a time
M=/legion/scratch/tmp/m23; export LEGION_REMOTE_TEST_SRC_BUNDLE=off REF=$(cat $M/head); cd /legion/scratch/tmp/rq
[ "$(git -C /legion/repos/github.com/cybermonklabs/legion ls-remote origin refs/heads/scratch/INFRA-10507-ref-queues-train | cut -f1)" = "$REF" ] || { echo "origin does not hold $REF"; exit 6; }
echo "== vet at $REF"; bash rt.sh VETJ --tail 200 --cpus 16 --cpu-request 12 --mem 48Gi --work-disk 96Gi --sh "$(cat vet.sh)" | tail -4 | cut -c1-250
grep -aE '^== .*exit|^== bad' VETJ.log | cut -c1-160
grep -qa '^== bad=0' VETJ.log || { echo "vet failed: stop"; grep -av '^==' VETJ.log | tail -40 | cut -c1-250; exit 1; }
a=(); while read -r l; do a+=(--bazel "$l"); done < $M/labels.join
bash rt.sh TJ --tail 400 --request-limits --cpus 32 --mem 64Gi --work-disk 96Gi "${a[@]}" | tail -3 | cut -c1-250
grep -aE 'Executed [0-9]+ out of' TJ.log | tail -1; grep -aoE '(FAIL|TIMEOUT): //\S+' TJ.log | sort -u | cut -c1-170

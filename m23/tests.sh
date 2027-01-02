# tests.sh <name> <commit file in m23> <branch> <labels file in m23>: one bazel call behind the launch lock at a commit that the branch on origin holds
M=/legion/scratch/tmp/m23; G=/legion/repos/github.com/cybermonklabs/legion; export LEGION_REMOTE_TEST_SRC_BUNDLE=off REF=$(cat $M/$2)
[ "$(git -C $G ls-remote origin refs/heads/$3 | cut -f1)" = "$REF" ] || { echo "origin/$3 does not hold $REF"; exit 6; }
a=(); while read -r l; do [ -n "$l" ] && a+=(--bazel "$l"); done < $M/$4
echo "$(date -u +%H:%M:%S) $1: ${#a[@]} words at $REF"; cd /legion/scratch/tmp/rq
bash $M/lock.sh /legion/scratch/tmp/rq/$1.out bash rt.sh $1 --tail 400 --request-limits --cpus 32 --mem 64Gi --work-disk 96Gi "${a[@]}" | tail -4 | cut -c1-250
grep -aE 'Executed [0-9]+ out of' $1.log | tail -1; grep -aoE '(FAIL|TIMEOUT|NO STATUS|FAILED TO BUILD): //\S+' $1.log | sort -u | cut -c1-170; date -u +%H:%M:%S

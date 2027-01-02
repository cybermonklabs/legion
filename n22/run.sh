# n22/run.sh: the control. Runs the labels in n22/labels at main 5e742942fc2b, which does not hold this change
cd /legion/scratch/tmp/sc; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
A=(); while read -r l; do A+=(--bazel "$l"); done < n22/labels; [ ${#A[@]} -gt 0 ] || { echo "no label"; exit 0; }
"$LEGION_REMOTE_TEST" --ref "$(cat main21)" "${A[@]}" --cpus 30 --cpu-request 28 --mem 96Gi --work-disk 192Gi --deadline 7200 --out n22/out.txt --tail 60 --title "INFRA-10507 control on main without the change" > n22/run.log 2>&1
echo "exit $?"; grep -aE '^(//|FAIL|--- FAIL|Executed|ERROR)|FAILED|TIMEOUT|no such target|^LEGION_REMOTE_TEST_EXIT' n22/out.txt | sort -u | cut -c1-220
grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' n22/out.txt n22/run.log | sort -u | head -3

# n23/run.sh: runs, at the commit in head23, the labels of n23/labels in one launch
cd /legion/scratch/tmp/sc; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; A=(); while read -r l; do A+=(--bazel "$l"); done < n23/labels
"$LEGION_REMOTE_TEST" --ref "$(cat head23)" "${A[@]}" --cpus 30 --cpu-request 28 --mem 96Gi --work-disk 192Gi --deadline 14400 --out n23/out.txt --tail 60 --title "INFRA-10507 merge of main and corrections" > n23/run.log 2>&1
echo "exit $?"; grep -aE '^(//|FAIL|--- FAIL|Executed|ERROR)|FAILED|TIMEOUT|no such target|^LEGION_REMOTE_TEST_EXIT' n23/out.txt | grep -avE ' PASSED in ' | sort -u | cut -c1-220
grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' n23/out.txt n23/run.log | sort -u | head -3

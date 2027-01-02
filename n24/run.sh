# n24/run.sh: runs the store tests at the commit in head24, whose only difference from head23 is a line of table_statements.txt
cd /legion/scratch/tmp/sc; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
"$LEGION_REMOTE_TEST" --ref "$(cat head24)" --bazel //packages/envoy/internal/dispatch/store:store_test $(grep down_files n23/labels | sed 's/^/--bazel /') --cpus 30 --cpu-request 28 --mem 96Gi --work-disk 192Gi --deadline 7200 --out n24/out.txt --tail 60 --title "INFRA-10507 store tests at the final commit" > n24/run.log 2>&1
echo "exit $?"; grep -aE '^(//|FAIL|--- FAIL|Executed|ERROR)|FAILED|TIMEOUT|no such target|^LEGION_REMOTE_TEST_EXIT' n24/out.txt | grep -avE ' PASSED in ' | sort -u | cut -c1-220
grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' n24/out.txt n24/run.log | sort -u | head -3

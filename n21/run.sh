# n21/run.sh: runs, at the scratch commit in head21, the targets that failed in the run of head20 and that ci does not run on the pull request (n21/ci-ran)
cd /legion/scratch/tmp/sc; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
tr -d '\026' < n20/out.txt | grep -aoE '^(FAIL|TIMEOUT): //[^ ]+' | sed 's/^[A-Z]*: //' | sort -u > n21/failed; grep -vxFf n21/ci-ran n21/failed > n21/labels; echo "failed $(wc -l < n21/failed), not run by ci $(wc -l < n21/labels)"; A=(); while read -r l; do A+=(--bazel "$l"); done < n21/labels
[ ${#A[@]} -gt 0 ] || { echo "nothing failed"; exit 0; }
"$LEGION_REMOTE_TEST" --ref "$(cat head21)" "${A[@]}" --cpus 30 --cpu-request 28 --mem 96Gi --work-disk 192Gi --deadline 7200 --out n21/out.txt --tail 60 --title "INFRA-10507 failed targets on repaired main" > n21/run.log 2>&1
echo "exit $?"; grep -aE '^(//|FAIL|--- FAIL|Executed|ERROR)|FAILED|TIMEOUT|no such target|^LEGION_REMOTE_TEST_EXIT' n21/out.txt | sort -u | cut -c1-220
grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' n21/out.txt n21/run.log | sort -u | head -3

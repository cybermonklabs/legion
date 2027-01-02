# lc-v-two-sets at a pushed head: the two Bazel targets; and beside them the same tests with go test -v (kept numbers) twice, -race once, and four planted faults
H=$1; B=/legion/scratch/tmp/t8535b; R=$B/runs; s=${H:0:8}; b64=$(cd $B/twosets && tar cz plant.py run.sh | base64 -w0)
( for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester lc-v-two-sets" --bazel //packages/envoy/rolescenarios:rolescenarios_two_sets_log_test --bazel //packages/envoy/rolescenarios:rolescenarios_two_sets_native_test --out $R/twosets-$s.log > $R/twosets-$s.submit 2>&1; x=$?; [ $x = 70 ] || break; done; echo "bazel exit $x" ) &
( for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester lc-v-two-sets controls" --cpus 8 --mem 16Gi --shm 2Gi --work-disk 48Gi --deadline 2700 --out $R/twosetsv-$s.log --tail 3 --sh "mkdir -p /work/tmp/twosets && echo $b64 | base64 -d | tar xz -C /work/tmp/twosets && bash /work/tmp/twosets/run.sh" > $R/twosetsv-$s.submit 2>&1; x=$?; [ $x = 70 ] || break; done; echo "verbose exit $x" ) &
wait
grep -aE 'PASSED|FAILED|TIMEOUT|NO STATUS|were kept' $R/twosets-$s.log | sort | uniq -c | cut -c1-240
grep -aE '^HEAD|^==|^build|^vet|PLANT|taken out|^ *--- |_test.go:[0-9]+:|DATA RACE|^ok|^FAIL|^#' $R/twosetsv-$s.log | cut -c1-330
grep -aohE 'run 2027[0-9A-Za-z-]+' $R/twosets-$s.submit $R/twosetsv-$s.submit | sort -u

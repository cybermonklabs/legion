# lc-v-private at one commit: its two labels, its controls, the R5 scene
H=$1; B=/legion/scratch/tmp/t8535b; R=$B/runs; s=${H:0:8}; cd $B
again() { for try in 1 2 3 4; do "$@"; x=$?; [ $x = 70 ] || break; done; return $x; }
(again "$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester lc-v-private" --bazel //packages/envoy/rolescenarios:rolescenarios_private_test --bazel //packages/envoy/internal/roleservice/server:server_lost_cases_test --out $R/priv-$s.log > $R/priv-$s.submit 2>&1; echo "priv exit $?") &
(b64=$(cd $B/reader2 && tar cz *.go *.py *.sh | base64 -w0); again "$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester expiry" --cpus 8 --mem 16Gi --shm 2Gi --work-disk 48Gi --deadline 4200 --out $R/expiry-$s.log --tail 3 --sh "mkdir -p /work/tmp/reader2 && echo $b64 | base64 -d | tar xz -C /work/tmp/reader2 && bash /work/tmp/reader2/expiry.sh" > $R/expiry-$s.submit 2>&1; echo "expiry exit $?") &
(bash go-unseen.sh $H | grep -E 'exit|FAIL|^run|cannot be cut') &
(bash go-r5.sh $H) & wait
grep -aE '^//packages.*(PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS)|^Executed' $R/priv-$s.log | cut -c1-150; grep -hoE 'stored gs://[^ ]+artifacts.tar.gz' $R/priv-$s.submit; grep -ahE '^RUN|lost_cases_test.go:348' $R/expiry-$s.log | cut -c1-200; grep -aohE 'run 2027[0-9A-Za-z-]+' $R/{priv,expiry}-$s.submit | sort -u

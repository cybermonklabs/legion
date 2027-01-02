# lc-v-private and lc-v-faults at a head whose events and cuts main changed: targets, planted faults, the scene with the new receipts
H=$1; B=/legion/scratch/tmp/t8535b; R=$B/runs; s=${H:0:8}; cd $B
( for try in 1 2 3; do "$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester private and faults" --bazel //packages/envoy/rolescenarios:rolescenarios_private_test --bazel //packages/envoy/internal/roleservice/server:server_lost_cases_test --bazel //packages/envoy/internal/roleservice:roleservice_test --out $R/pf-$s.log > $R/pf-$s.submit 2>&1; x=$?; [ $x = 70 ] || break; done; echo "pf exit $x" ) &
bash go-unseen.sh $H & bash go-r5.sh $H & bash go-expiry2.sh $H & wait
grep -aE 'PASSED|FAILED|TIMEOUT|NO STATUS' $R/pf-$s.log | sort | uniq -c | cut -c1-200; grep -aoE 'run 2027[0-9A-Za-z-]+' $R/pf-$s.submit | sort -u; grep -ahoE 'gs://[^ ]+artifacts.tar.gz' $R/pf-$s.log $R/pf-$s.submit | sort -u
grep -aE 'ALLEVENTS|comment\.(accepted|withdrawn)' $R/unseen-$s.log | cut -c1-240

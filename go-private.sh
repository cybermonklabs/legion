# lc-v-private at a new head of #19752: its two targets, and the planted fault in the life of a login
H=$1; B=/legion/scratch/tmp/t8535b; R=$B/runs; s=${H:0:8}
"$LEGION_REMOTE_TEST" --ref $H --title "INFRA-8535 tester lc-v-private" --bazel //packages/envoy/rolescenarios:rolescenarios_private_test --bazel //packages/envoy/internal/roleservice/server:server_lost_cases_test --out $R/private-$s.log > $R/private-$s.submit 2>&1 && echo "private exit 0" || echo "private exit $?" &
bash $B/go-expiry2.sh $H & wait
grep -aE 'PASSED|FAILED|TIMEOUT|NO STATUS' $R/private-$s.log | sort | uniq -c | cut -c1-200; grep -aoE 'run 2027[0-9A-Za-z-]+' $R/private-$s.submit | sort -u; grep -ahoE 'gs://[^ ]+artifacts.tar.gz' $R/private-$s.log $R/private-$s.submit | sort -u

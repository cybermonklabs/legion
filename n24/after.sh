# n24/after.sh: after the store run, the two-build test at head24 beside v106.0.1 and the floor, then model_test at the control commit
cd /legion/scratch/tmp/sc; C=//packages/envoy/cmd/dispatch
for i in $(seq 700); do grep -q '^exit ' n24/sum 2>/dev/null && break; sleep 5; done
rm -f a23.*; bash bz5one.sh a23 "$(cat head24)" $C:dispatch_twobuild_previous_test $C:dispatch_twobuild_same_test $C:dispatch_previous_schema_test //packages/envoy/internal/githubtest:githubtest_test --two-builds-previous legion-envoy-v106.0.1 > a23.sum 2>&1
echo "two-build: $(date -u +%H:%M)"; cat a23.sum; grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' a23.txt a23.log | sort -u | head -2
rm -f x24.*; bash bz5one.sh x24 "$(cat ctl23)" //packages/envoy/internal/dispatch/model:model_test > x24.sum 2>&1
echo "control: $(date -u +%H:%M)"; cat x24.sum; grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' x24.txt x24.log | sort -u | head -2; tr -d '\026\017\016' < x24.txt | grep -aE '_test\.go:[0-9]+: |--- FAIL' | cut -c1-260 | head -12

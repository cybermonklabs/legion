d=/legion/scratch/tmp/impl/component
export LEGION_REMOTE_TEST_SRC_BUNDLE=off
B=packages/envoy/infra
bash $d/run.sh red23 $1 "three more refusals of the setup, red" --bazel //$B/core:core_test_shard_1 --bazel //$B/gcp:gcp_test_shard_1 --test-arg '-test.run=^(TestALoginSetup.*|TestEachLoginSetup.*|TestTheLogin.*|TestConstructTakesTheLogins.*)$'

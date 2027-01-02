d=/legion/scratch/tmp/impl/component
export LEGION_REMOTE_TEST_SRC_BUNDLE=off
B=packages/envoy/infra
bash $d/run.sh 23 $1 "three more refusals of the setup" --bazel //$B/core:core_test --bazel //$B/gcp:gcp_test --bazel //:gazelle_test --bazel //scripts:bun_test_semantic_line_breaks_guides --bazel //:changelog_fragments_test --bazel //packages/envoy/scripts:airlock_mutants_apply_test

N=packages/envoy/internal/cipher/natscallout
bash /legion/scratch/tmp/impl/part15a/run.sh 2 $1 "steps 1 and 2, second run" --bazel //$N:natscallout_login_keys_test --bazel //$N:natscallout_test --bazel //packages/envoy/cmd/cipherd:cipherd_test --bazel //packages/envoy/scripts:airlock_mutants_apply_test --bazel //:gazelle_test

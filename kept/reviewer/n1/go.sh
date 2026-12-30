cd /legion/workspaces/cybermonklabs/legion/infra-8612
for i in 1 2 3; do timeout 600 git push origin 69e22d66c01932c8ff26607b26a881aad3ab5958:refs/heads/scratch/INFRA-8612-review-n1 > /legion/scratch/tmp/revN1/repair/push.log 2>&1 && break; done
echo "push $?" >> /legion/scratch/tmp/revN1/repair/push.log
"$LEGION_REMOTE_TEST" --ref 69e22d66c01932c8ff26607b26a881aad3ab5958 --bazel //packages/envoy-client:bun_test --bazel //packages/envoy-client:bun_test_package_exports --bazel //packages/envoy-client:typecheck --bazel //packages/envoy-client:build --bazel //packages/pi-shared:bun_test --bazel //packages/pi-shared:typecheck > /legion/scratch/tmp/revN1/repair/joined.log 2>&1
echo "$?" > /legion/scratch/tmp/revN1/repair/joined.exit

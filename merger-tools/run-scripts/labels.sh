set -uo pipefail
# The labels of Verification v16's package checks at the candidate, in one bazel test invocation.
# The natslive label needs Docker and runs through a single-job CI dispatch instead.
labels=(
  //packages/envoy/internal/ciphertoken:ciphertoken_test
  //packages/envoy/internal/cipher/api:api_test
  //packages/envoy/internal/cipher/oauth:oauth_test
  //packages/envoy/internal/cipher/oauthwire:oauthwire_test
  //packages/envoy/internal/ratelimit:ratelimit_test
  //packages/envoy/internal/cipher/oauthstore:oauthstore_test
  //packages/envoy/cmd/cipherd:cipherd_test
  //packages/envoy/internal/cipher/natscallout:natscallout_plain_test
  //packages/envoy/internal/cipher/natscallout:natscallout_test
  //packages/envoy/internal/ciphertoken:formal_model_revocation
  //packages/envoy/internal/ciphertoken:ciphertoken_revocation_test
  //packages/envoy/internal/cipher/jws:jws_test
  //packages/envoy/internal/cipher/proof:proof_test
  //packages/envoy/internal/cipher/record:record_test
  //packages/envoy/internal/cipher/machine:machine_test
  //packages/envoy/internal/cipherclient:cipherclient_test
  //packages/envoy/internal/cipher/store:store_test
  //packages/envoy/internal/cipher/identity/boot:boot_test
  //packages/envoy/internal/cipher/identity/github:github_test
  //packages/envoy/internal/cipher/identity/google:google_test
  //packages/envoy/internal/cipher/identity/kubernetes:kubernetes_test
  //packages/envoy/internal/cipher/requests:requests_test
  //packages/envoy/internal/cipher/secrets:secrets_test
  //packages/envoy/internal/cipher/proxy:proxy_test
  //packages/envoy/internal/cipher/proxyrules:proxyrules_test
  //:gazelle_test
)
out=/work/results
tools=/work/bazel-tools
mkdir -p "$out" "$tools"
head=$(git rev-parse HEAD)
echo "candidate $head" | tee "$out/identity.txt"
# bazelisk and Bazel, held to the rows of .github/ci-tools.yaml, as setup-bazel installs them.
curl -fsSL --retry 3 --max-time 120 https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 -o "$tools/bazel"
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $tools/bazel" | sha256sum -c
chmod 0755 "$tools/bazel"
export PATH="$tools:$PATH" BAZELISK_HOME=/work/cache/bazelisk BAZELISK_VERIFY_SHA256=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bazel query --output=label_kind "set(${labels[*]})" | tee "$out/label-kinds.txt"
code=0
bazel test --config=ci --nocache_test_results "--build_metadata=COMMIT_SHA=$head" \
  "--build_event_json_file=$out/bep.json" --nobuild_event_json_file_path_conversion "${labels[@]}" || code=$?
echo "bazel test exit $code" | tee "$out/exit.txt"
testlogs=$(bazel info bazel-testlogs)
for label in "${labels[@]}"; do
  rel=${label#//}
  rel=${rel/://}
  mkdir -p "$out/testlogs/$rel"
  cp -R "$testlogs/$rel/." "$out/testlogs/$rel/" 2>/dev/null || echo "no testlogs for $label" | tee -a "$out/missing.txt"
done
bazel shutdown
exit "$code"

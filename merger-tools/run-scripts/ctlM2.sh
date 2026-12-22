set -uo pipefail
# Negative controls of INFRA-7125's Verification v16 package checks, each a patch applied alone to
# the candidate's checkout, its labels tested with bazel test --config=ci filtered to the case the
# control must fail, and the patch taken back out. A control is caught where bazel test exits 3
# (tests failed), not 1 (build failure), and the failing case is the named one.
out=/work/results
tools=/work/bazel-tools
mkdir -p "$out" "$tools" /work/ctl
head=$(git rev-parse HEAD)
echo "candidate $head" | tee "$out/identity.txt"
echo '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' | base64 -d | tar -xz -C /work/ctl
cat >/work/ctl/manifest.tsv <<'MANIFEST'
mint-on-release	c-one-mint	//packages/envoy/internal/cipher/requests:requests_test	^TestAnAirlockGrantMintsOnceForEachPodAndGeneration$	controls/mint-on-release-c.patch
userdata-metadata-mints	c-one-mint	//packages/envoy/internal/cipher/secrets:secrets_test	^TestUserDataMetadataRefusesAsMintDoesAndAsksGoogleNothing$	controls/userdata-metadata-mints.patch
userdata-metadata-no-person	c-one-mint	//packages/envoy/internal/cipher/secrets:secrets_test	^TestUserDataMetadataRefusesAsMintDoesAndAsksGoogleNothing$	controls/userdata-metadata-no-person.patch
userdata-airlock-no-person	c-one-mint	//packages/envoy/internal/cipher/requests:requests_test	^TestEveryAirlockValueKindHasAMetadataRow$/^DATA_KEY$	controls/userdata-airlock-no-person.patch
MANIFEST
curl -fsSL --retry 3 --max-time 120 https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 -o "$tools/bazel"
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $tools/bazel" | sha256sum -c
chmod 0755 "$tools/bazel"
export PATH="$tools:$PATH" BAZELISK_HOME=/work/cache/bazelisk BAZELISK_VERIFY_SHA256=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
testlogs=$(bazel info bazel-testlogs)
status=0
while IFS=$'\t' read -r id check labels filter patch; do
  [[ -n $id ]] || continue
  dir="$out/$id"
  mkdir -p "$dir"
  case "$patch" in controls/*) path="/work/ctl/$patch" ;; *) path="$patch" ;; esac
  sha256sum "$path" | tee "$dir/patch.sha256"
  cp "$path" "$dir/control.patch"
  if ! git apply "$path"; then
    echo "$id $check apply-failed" | tee -a "$out/exits.txt"
    status=1
    continue
  fi
  git status --porcelain | tee "$dir/tree.txt"
  # shellcheck disable=SC2086 # labels is a space-separated list of exact labels
  code=0
  bazel test --config=ci --nocache_test_results "--build_metadata=COMMIT_SHA=$head" "--test_filter=$filter" \
    "--build_event_json_file=$dir/bep.json" --nobuild_event_json_file_path_conversion $labels >"$dir/bazel.log" 2>&1 || code=$?
  echo "$id $check $code" | tee -a "$out/exits.txt"
  [[ $code == 3 ]] || status=1
  for label in $labels; do
    rel=${label#//}
    rel=${rel/://}
    mkdir -p "$dir/testlogs/$rel"
    cp -R "$testlogs/$rel/." "$dir/testlogs/$rel/" 2>/dev/null || echo "no testlogs for $label" | tee -a "$dir/missing.txt"
  done
  git checkout -- . && git clean -fdq -- packages
  [[ -z $(git status --porcelain --untracked-files=no) ]] || { echo "tree not clean after $id" | tee -a "$out/exits.txt"; status=1; git status --porcelain; }
done </work/ctl/manifest.tsv
bazel shutdown
exit "$status"

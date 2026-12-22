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

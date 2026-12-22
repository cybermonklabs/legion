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

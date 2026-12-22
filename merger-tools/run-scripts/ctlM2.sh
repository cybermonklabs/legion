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
echo 'H4sIAGV4KGsC/+1XbW/bNhD2V+dXXPOhs2NLlmI7jgMESLYByz60GdZ2+1AUBS1RMhGJ1Cj6DUH+++5I2fGyBEOzLsA2PkBM63i8O97LIycchIOLn9j6irOU69Y/gsjhqTWKhsP77ySPo+M4bsG69QJY1IZpdN/6f+J4AqURJT+PJ9PJaTwaxqPw9GQaD4cHLY//PhIljVZFPSiFNIGSgeYFZzUPkrBiJpl/rfk/GY1ojSfjaH8ljMajqBWPh/FxNBlFY+SC+IREEL3k/Bc8F0o+rfdX+/9SpCLLIAhyYYANKpbcsJzXAy6XajPAjuBasmKQiGrO9UDz3xa8NtgrLJkLyT9rfGmEuYLZc08eCJnyNUyTSTJL0xM+DcM4i7Pk+DiKZxDbtjkIguD5sR30er2/Ed/FBQQnk1F/Cj1a4jGgJFvIBDolHL1x2l1YsgLPf8DL6E5i1kBTxdcm/M6tfai5gaNKFSLZhO84CnLNpPnx+z5wqQ+g3S7DXCz5txgmGegDBdClDc3NQkv42Y3l7R2e0HTi7iBoDwZw6XyDmXNoRhdolHkKmdLAIJnz5Aa3mYESe91uQq54DUahWNRQqfQb/NRqvQFWkyVn2oaIOxJv0HjJueSaGRyEPjCZwoyRbQXC1LCoaoNRl7DCjHKQqjFp2A06EyZEq2U4x2PXWdbZ3d/Gx9PtjXvk+c2H95dv358Bx/w+fT8liw05RyEmiBTqQmEgKsNrS1ZymHEsT2q3mNCFSm6cfbw0ZVs+Gj8WS8jEeXQ3IH+11VErGaKJJdMw50VK5YKPn5q40rfoE3cp75/722hTODsHvGzO7Q3hFjXaIttthy7ISxdfp+sU2jvz58Cqisu0s5XcW6ZsYR/07N/DBtqqUxOhO8m0Vishc3h1DlIU6MZ2XaHyH4S5Wswuq+pS1ivXwH04bJwcYqFrW5+mUKGtHE8/Rp9CSnIfyrDSmDFRseI662zVsK+794fwqQ9HuyDQvjVzuBuErm3pZ7FRE+mXEdH9oYaDktkkyibjLB6H4WwYpWx4OhyPnsdBe8a/jH72DhLzDEfTfozUQ+v0ceahnmq44XHmafIL2Nw28U1FnJx6oN2mM0IuuH26o08iF+oajj8ONtuOef0aXq3wUNjM0jXN3y1ptrcdiW2H813QF2Qp6vxyq/2OZtP11p9nPyeG1Et7jlyGv7JN11rGIBqTjSua3yvsbUtvNKPU9oEd5Ezo2pxtOQ+Zy1HHaq6QNOqqwK7KmCBTSADMNjtPd0ZXwswdT5LSQnNHcZYqrXmrwJccM+IMzzjGwBtqs1nA+d7NKz3tz6pVoZxiYnYzaIVbjkeRY3crvXPLrjjBVmY/HAf2IdOq3Es2Of2Fgns80zSHqihK7qQP097EZXllj4YttfK6RtrHpO6zMKaxyQWSbkOQtjCWuZ/mYLK+Y24655i7gy+NkhuWMsPc+8DVIBV1wnRKHIysn/zxbSAopETpFK9Hpr92Zh62vH0rP6wjPFJFO0f+PwwPDw8PDw8PDw8PDw8PDw8PDw8PDw8Pj5fG7/egG98AKAAA' | base64 -d | tar -xz -C /work/ctl
cat >/work/ctl/manifest.tsv <<'MANIFEST'
mint-on-release	c-one-mint	//packages/envoy/internal/cipher/requests:requests_test	^TestAnAirlockGrantMintsOnceForEachPodAndGeneration$	controls/mint-on-release-c.patch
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

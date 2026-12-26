#!/usr/bin/env bash
set -euo pipefail

: "${PROOF_HOME:?}" "${PROOF_OUT:?}"
source .github/scripts/ci-build-and-test.sh
ci_bazel_prepare 1190

proof() { python3 "$PROOF_HOME/proof.py" "$@"; }
run_bazel() {
  local id=$1 status=0
  shift
  proof command-begin "$id" "$@"
  rm -f -- "$state/${1}.exit"
  ci_bazel_run "$@" < /dev/null > "$PROOF_OUT/runs/$id/stdout.log" 2> "$PROOF_OUT/runs/$id/stderr.log" || status=$?
  proof command-end "$id" "$status"
  cat "$PROOF_OUT/runs/$id/stderr.log"
  return "$status"
}

export TESTED_SHA
TESTED_SHA=$(proof source-sha)
proof source
run_bazel graph query --lockfile_mode=error --output=streamed_jsonproto --noproto:locations \
  --proto:rule_inputs_and_outputs --proto:flatten_selects \
  --proto:output_rule_attrs=srcs,tags,env,env_inherit,args,data,size,timeout,gotags,embed,embedsrcs,shard_count \
  '//packages/envoy/internal/catchup:*'
proof graph
run_bazel testlogs info --config=ci bazel-testlogs
proof testlogs
flags=(--config=ci --remote_download_minimal --jobs=64 --nocache_test_results
  "--build_metadata=COMMIT_SHA=$TESTED_SHA"
  "--build_metadata=ORCHESTRATION_SHA=$GITHUB_SHA"
  --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion
  --build_tests_only --test_tag_filters=-manual --test_size_filters=small
  "--test_timeout=60,300,900,4200" --nozip_undeclared_test_outputs)

run_tests() {
  local id=$1 status=0
  shift
  run_bazel "$id" test "${flags[@]}" \
    "--build_event_json_file=$PROOF_OUT/runs/$id/bep.json" \
    "--execution_log_compact_file=$PROOF_OUT/runs/$id/exec.binpb.zst" "$@" || status=$?
  proof collect "$id"
  BEP_DIR="$PROOF_OUT/runs/$id" bash .github/scripts/ci-build-and-test.sh record \
    github-actions "$GITHUB_REPOSITORY/$GITHUB_RUN_ID/$GITHUB_RUN_ATTEMPT/$GITHUB_JOB/$id"
  return "$status"
}

inventory=$(proof inventory-label)
run_tests inventory "$inventory"
proof inventory
proof source
mapfile -t baseline < "$PROOF_OUT/baseline-targets.txt"
run_tests baseline "${baseline[@]}" || true
proof inspect baseline baseline || true

for index in 0 1 2 3 4 5; do
  proof restore
  while IFS=$'\t' read -r ordinal name label; do
    id="control-$index-baseline-$ordinal"
    run_tests "$id" "$label" "--test_arg=-test.run=^$name\$" --test_arg=-test.count=1 || true
    proof inspect "$id" named "$index" "$name" || true
  done < "$PROOF_OUT/control-$index-selections.tsv"
done

for index in 0 1 2 3 4 5; do
  proof restore
  if proof apply "$index"; then
    while IFS=$'\t' read -r ordinal name label; do
      id="control-$index-mutant-$ordinal"
      run_tests "$id" "$label" "--test_arg=-test.run=^$name\$" --test_arg=-test.count=1 || true
      proof inspect "$id" mutant "$index" "$name" || true
    done < "$PROOF_OUT/control-$index-selections.tsv"
  fi
  proof restore
done
proof source
proof result

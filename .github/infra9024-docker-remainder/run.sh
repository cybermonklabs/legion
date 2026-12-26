#!/usr/bin/env bash
set -euo pipefail
: "${PROOF_HOME:?}" "${PROOF_OUT:?}" "${REMAINDER_UNIT:?}"
source .github/scripts/ci-build-and-test.sh
ci_bazel_prepare 1190
proof() { python3 "$PROOF_HOME/remainder.py" "$@"; }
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
record() {
  local id=$1
  proof collect "$id"
  BEP_DIR="$PROOF_OUT/runs/$id" bash .github/scripts/ci-build-and-test.sh record \
    github-actions "$GITHUB_REPOSITORY/$GITHUB_RUN_ID/$GITHUB_RUN_ATTEMPT/$GITHUB_JOB/$id"
}
export TESTED_SHA
TESTED_SHA=$(proof source-sha)
proof source
package=catchup
if [[ $REMAINDER_UNIT == testnats ]]; then package=testnats; fi
run_bazel graph query --lockfile_mode=error --output=streamed_jsonproto --noproto:locations \
  --proto:rule_inputs_and_outputs --proto:flatten_selects \
  --proto:output_rule_attrs=srcs,tags,env,env_inherit,args,data,size,timeout,gotags,embed,embedsrcs,shard_count \
  "//packages/envoy/internal/$package:*"
proof graph
run_bazel testlogs info --config=ci bazel-testlogs
proof testlogs
common=(--config=ci --remote_download_minimal --jobs=64)
metadata=("--build_metadata=COMMIT_SHA=$TESTED_SHA"
  "--build_metadata=ORCHESTRATION_SHA=$GITHUB_SHA"
  --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion)
flags=("${common[@]}" --nocache_test_results "${metadata[@]}" --build_tests_only
  --test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200
  --nozip_undeclared_test_outputs)
if [[ $REMAINDER_UNIT == testnats ]]; then
  status=0
  run_bazel inventory test "${flags[@]}" \
    "--build_event_json_file=$PROOF_OUT/runs/inventory/bep.json" \
    "--execution_log_compact_file=$PROOF_OUT/runs/inventory/exec.binpb.zst" \
    //packages/envoy/internal/testnats:testnats_natslive_sharded_test_shards_test || status=$?
  record inventory
  ((status == 0)) || exit "$status"
  proof inventory
fi
proof targets
status=0
run_bazel build build "${common[@]}" "${metadata[@]}" \
  "--build_event_json_file=$PROOF_OUT/runs/build/build.json" \
  "--execution_log_compact_file=$PROOF_OUT/runs/build/exec.binpb.zst" \
  "--target_pattern_file=$PROOF_OUT/targets.txt" || status=$?
record build
((status == 0)) || exit "$status"
proof source
proof budget "$((ci_bazel_deadline - SECONDS))"
status=0
run_bazel remainder test "${flags[@]}" \
  "--build_event_json_file=$PROOF_OUT/runs/remainder/bep.json" \
  "--execution_log_compact_file=$PROOF_OUT/runs/remainder/exec.binpb.zst" \
  "--target_pattern_file=$PROOF_OUT/targets.txt" || status=$?
record remainder
((status == 0)) || exit "$status"
proof source

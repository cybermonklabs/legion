#!/usr/bin/env bash
set -euo pipefail
: "${PROOF_HOME:?}" "${PROOF_OUT:?}"
source .github/scripts/ci-build-and-test.sh
ci_bazel_prepare 1190
proof() { python3 "$PROOF_HOME/focused.py" "$@"; }
run_bazel() {
  local id=$1 status=0
  shift
  proof command-begin "$id" "$@" || return "$?"
  rm -f -- "$state/${1}.exit"
  ci_bazel_run "$@" < /dev/null > "$PROOF_OUT/runs/$id/stdout.log" 2> "$PROOF_OUT/runs/$id/stderr.log" || status=$?
  proof command-end "$id" "$status" || return "$?"
  cat "$PROOF_OUT/runs/$id/stderr.log"
  return "$status"
}
record() {
  local id=$1 collected=0 recorded=0
  proof collect "$id" || collected=$?
  BEP_DIR="$PROOF_OUT/runs/$id" bash .github/scripts/ci-build-and-test.sh record \
    github-actions "$GITHUB_REPOSITORY/$GITHUB_RUN_ID/$GITHUB_RUN_ATTEMPT/$GITHUB_JOB/$id" || recorded=$?
  ((collected == 0 && recorded == 0))
}
export TESTED_SHA
TESTED_SHA=$(proof source-sha)
proof roots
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
  --test_timeout=60,300,900,4200 --nozip_undeclared_test_outputs)
run_test() {
  local id=$1 status=0
  shift
  run_bazel "$id" test "${flags[@]}" \
    "--build_event_json_file=$PROOF_OUT/runs/$id/bep.json" \
    "--execution_log_compact_file=$PROOF_OUT/runs/$id/exec.binpb.zst" "$@" || status=$?
  record "$id" || return "$?"
  return "$status"
}
run_test inventory //packages/envoy/internal/catchup:catchup_natslive_sharded_test_shards_test
proof inventory
failed=0
while IFS=$'\t' read -r id name label mode; do
  proof source
  filter=() status=0
  if [[ $mode == filtered ]]; then filter=("--test_arg=-test.run=^$name\$" --test_arg=-test.count=1); fi
  run_test "$id" "$label" "${filter[@]}" || status=$?
  if ((status != 0)); then failed=1; fi
  if ((status != 0 && status != 3)) || ! proof settled "$id"; then
    failed=1
    break
  fi
done < "$PROOF_OUT/selections.tsv"
proof source
exit "$failed"

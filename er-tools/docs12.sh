#!/usr/bin/env bash
# usage: docs12.sh <commit> <out name> : the 12 docs targets that failed once, at one commit
l=()
for t in edit_rebuild_copied_mark_test edit_rebuild_folded_cap_test edit_rebuild_test history_paragraphs_test history_words_test norace_conditional_placement_test norace_element_heap_test norace_joined_text_test norace_settlement_item_limit_test test_shard_10 test_shard_14 test_shard_2; do l+=(--bazel "//packages/envoy/internal/dispatch/docs:docs_$t"); done
o=/legion/scratch/tmp/er-tools/out-$2; mkdir -p "$o"
timeout 7000 "$LEGION_REMOTE_TEST" --ref "$1" "${l[@]}" --out "$o/log" > "$o/client" 2>&1
echo "$2 exit $?"; grep -a '^//.*\(PASSED\|FAILED\|TIMEOUT\)\|^Executed' "$o/log" | cut -c1-160 | sort -u

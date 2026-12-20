#!/usr/bin/env bash
# apply-planted-faults.sh <directory>: every planted fault under <directory> (each `*.patch` beneath
# it) applies to this tree and leaves a tree the dashboard's app program type-checks, which is what
# e2e/tools/planted-fault.ts needs of it before it runs the row the fault is to fail. Run from the
# repository's root, with the directory's path from that root;
# //packages/dispatch:e2e_planted_faults_apply runs it in its own copy of the tree.
#
# Each patch applies with `patch --batch --forward --fuzz=0 -p1`, as the live proofs' controls do
# (scripts/e2e/docs/control-patches.md): no fuzz, and no reversal of a patch the tree already
# holds. The patch is reversed before the next one applies, so the faults are read one at a time,
# as a run applies them.
#
# With the target's shard_count, Bazel runs the script once a shard: fault i of the sorted list is
# checked on shard i mod TEST_TOTAL_SHARDS, as bazel/sh/harness.sh deals a harness's parts.
#
# It names the patch that does not apply, does not compile or does not reverse, and exits 1. A
# directory that holds no patch exits 2: a check that applied nothing has shown nothing.
set -euo pipefail

[ "$#" -eq 1 ] || { echo "usage: apply-planted-faults.sh <directory of planted faults>" >&2; exit 2; }
directory=$1
mapfile -t faults < <(find "$directory" -name '*.patch' -type f 2>/dev/null | LC_ALL=C sort)
if [ "${#faults[@]}" -eq 0 ]; then
  echo "apply-planted-faults.sh: $directory holds no planted fault (*.patch), so this check applied nothing: UNKNOWN, not a pass" >&2
  exit 2
fi

shards=${TEST_TOTAL_SHARDS:-1}
shard=${TEST_SHARD_INDEX:-0}
# The file tells Bazel this test reads its shard, so a target with shard_count checks each fault once.
[ -z "${TEST_SHARD_STATUS_FILE:-}" ] || touch "$TEST_SHARD_STATUS_FILE"

# Each fault's tsc reads the whole program again (`-p … --noEmit`, the form
# //packages/dispatch:typecheck_app runs). The program is composite, so tsc also reads the record
# (.tsbuildinfo) that the last tsc wrote, and checks again only the files whose text changed since
# and the files their change reaches; never `tsc -b`, whose record of the tree before the fault
# could read the next fault's tree as up to date and check nothing.
typecheck() {
  (cd packages/dispatch && bun x --bun tsc -p web/tsconfig.app.json --noEmit)
}

checked=0
for index in "${!faults[@]}"; do
  ((index % shards == shard)) || continue
  patch_file=${faults[$index]}
  patch --batch --forward --fuzz=0 -p1 < "$patch_file" ||
    { echo "planted fault $patch_file does not apply to this tree: rewrite the patch against the code it mutates" >&2; exit 1; }
  if ! typecheck; then
    patch --batch --reverse --fuzz=0 -p1 < "$patch_file" > /dev/null || true
    echo "planted fault $patch_file leaves a tree the app program does not type-check: a fault the compiler refuses fails its row for the wrong reason" >&2
    exit 1
  fi
  patch --batch --reverse --fuzz=0 -p1 < "$patch_file" ||
    { echo "planted fault $patch_file applied and does not reverse, so the faults cannot be read one at a time" >&2; exit 1; }
  checked=$((checked + 1))
done

echo "apply-planted-faults.sh: shard $((shard + 1)) of $shards: $checked of the ${#faults[@]} planted fault(s) under $directory apply, type-check and reverse"

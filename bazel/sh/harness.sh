#!/usr/bin/env bash
# The src of each harness_test that runs in its runfiles (bazel/sh/defs.bzl). It copies the test's
# runfiles tree into a tree of real files under $TEST_TMPDIR, links dereferenced, and runs the
# harness there by its own path, from the copy's root. The harness still reads only the files its
# target declares, as in the runfiles tree, but:
# - each is a file of its own, not a link into the checkout: a harness that copies a directory
#   (cp -R keeps links) and edits its copy, or that applies a patch (git apply refuses a link),
#   edits its own file, and a run outside the sandbox writes nothing into the checkout;
# - the harness runs as its own file, not as the target's executable link beside the package's
#   BUILD.bazel, so one in a subdirectory (vm/vm.test.sh) finds the files beside it, and one that
#   runs itself again ("$0", BASH_SOURCE[0]) runs itself.
# HOME is $TEST_TMPDIR/home, a directory of the test's own, as bazel/bun/runner.sh sets it; the
# harnesses and the tools they run read it.
#
# A harness that runs one part a call (harness_test's parts) is asked for its parts with the flag
# that lists them, one a line, and each part this shard holds runs in a process of its own: with
# the target's shard_count, part i runs on shard i mod TEST_TOTAL_SHARDS. A part the harness adds
# later is in its own list, so it runs with no edit here. The run fails when any part fails, naming
# each.
#
# A command a step or a person runs from a directory of the checkout (tool_command_test of
# bazel/tools/defs.bzl) runs the same way: from that directory of the copy, with --in, and found by
# its path from there or on PATH, after --, as checkout.sh runs a step's command in the checkout.
#
# Usage (the target's args):
#   harness.sh [--in <directory>] <harness from the root> [<argument>...]
#   harness.sh [--in <directory>] -- <command> [<argument>...]
#   harness.sh --parts <list flag> [--deadline <NAME>] <harness from the root>
#     --in <directory>   runs from that directory of the copy, not its root; a harness is still
#                        named from the root.
#     --deadline <NAME>  exports NAME as this run's start plus its TEST_TIMEOUT less 30 s, in epoch
#                        milliseconds, so a wait of the harness names what it waited for before
#                        Bazel stops the run.
set -euo pipefail

usage='usage: harness.sh [--in <directory>] (<harness from the root> | -- <command>) [<argument>...] | harness.sh --parts <list flag> [--deadline <NAME>] <harness from the root>'
list_flag= deadline_name= directory=. command=
while [ "$#" -gt 0 ]; do
  case $1 in
    --parts) list_flag=${2:?$usage}; shift 2 ;;
    --deadline) deadline_name=${2:?$usage}; shift 2 ;;
    --in) directory=${2:?$usage}; shift 2 ;;
    --) command=yes; shift; break ;;
    *) break ;;
  esac
done
harness=${1:?$usage}
shift
[ -z "$deadline_name" ] || [ -n "$list_flag" ] || { echo "harness.sh: --deadline is a part's, so it takes --parts" >&2; exit 2; }
[ -z "$list_flag" ] || { [ "$directory" = . ] && [ -z "$command" ]; } || { echo "harness.sh: a harness run in parts runs from the root, by its path" >&2; exit 2; }

if [ -n "$deadline_name" ]; then
  start_ms=$(($(date +%s%N) / 1000000))
  export "$deadline_name=$((start_ms + (${TEST_TIMEOUT:?Bazel sets TEST_TIMEOUT} - 30) * 1000))"
fi

root=$TEST_TMPDIR/root
mkdir -p "$root" "$TEST_TMPDIR/home"
cp -RL "$TEST_SRCDIR/_main/." "$root/"
export HOME=$TEST_TMPDIR/home
[ -d "$root/$directory" ] || { echo "harness.sh: --in $directory names no directory of the copy: no declared file is under it" >&2; exit 2; }
cd "$root/$directory"

if [ -n "$command" ]; then
  exec "$harness" "$@"
fi
if [ -z "$list_flag" ] && [ "$directory" = . ]; then
  exec "./$harness" "$@"
fi
if [ -z "$list_flag" ]; then
  exec "$root/$harness" "$@"
fi

[ "$#" -eq 0 ] || { echo "harness.sh: a harness run in parts takes no argument but its part" >&2; exit 2; }
listing=$("./$harness" "$list_flag") || {
  echo "harness.sh: $harness $list_flag failed, so its parts are unknown" >&2
  exit 1
}
mapfile -t parts <<<"$listing"
if [ -z "${parts[0]:-}" ]; then
  echo "harness.sh: $harness $list_flag listed no part" >&2
  exit 1
fi

shards=${TEST_TOTAL_SHARDS:-1}
shard=${TEST_SHARD_INDEX:-0}
# The file tells Bazel this test reads its shard, so a target with shard_count runs each part once.
[ -z "${TEST_SHARD_STATUS_FILE:-}" ] || touch "$TEST_SHARD_STATUS_FILE"

ran=() failed=()
for index in "${!parts[@]}"; do
  ((index % shards == shard)) || continue
  part=${parts[$index]}
  ran+=("$part")
  echo "harness.sh: part $part"
  if ! "./$harness" "$part"; then
    failed+=("$part")
    echo "harness.sh: part $part failed"
  fi
done

echo "harness.sh: shard $((shard + 1)) of $shards ran ${#ran[@]} of ${#parts[@]} parts: ${ran[*]:-none}"
if [ "${#failed[@]}" -gt 0 ]; then
  echo "harness.sh: ${#failed[@]} failed: ${failed[*]}" >&2
  exit 1
fi

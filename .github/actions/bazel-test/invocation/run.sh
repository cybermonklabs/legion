#!/usr/bin/env bash
# Run one Bazel command of a CI job as an invocation that .github/actions/bazel-test/invocation
# collects: its build events and its compact execution log go to <dir>/bep.json and
# <dir>/execution-log.binpb.zst, which the collect step after it reads before a later command can
# replace them, and this script exits with the command's status.
#
# usage: run.sh <dir> <command> [<option or target>...]
#   BAZEL_STARTUP_FLAGS  Bazel startup options, placed before each command, as words split on
#                        whitespace (bazel-test's startup-flags).
#
# The command runs without the runner's two OIDC request variables: Bazel writes its client's
# whole environment into the build events, which the job uploads. In the daily run
# (LEGION_BAZEL_AUDIT, which .github/actions/setup-bazel sets) it first cleans the output base,
# synchronously, so that no action an earlier command of the job ran stays up to date. The build
# events name each file by its local path (--nobuild_event_json_file_path_conversion), the copy
# the collector makes.
set -euo pipefail
if [ "$#" -lt 2 ]; then
  echo "::error::usage: run.sh <dir> <command> [<option or target>...]" >&2
  exit 2
fi
dir=$1 command=$2
shift 2
read -r -a startup <<<"${BAZEL_STARTUP_FLAGS:-}"
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
mkdir -p "$dir"
rm -f "$dir/bep.json" "$dir/execution-log.binpb.zst"
if [ "${LEGION_BAZEL_AUDIT:-}" = true ]; then
  bazel "${startup[@]}" clean
fi
exec bazel "${startup[@]}" "$command" \
  --build_event_json_file="$dir/bep.json" \
  --execution_log_compact_file="$dir/execution-log.binpb.zst" \
  --nobuild_event_json_file_path_conversion \
  "$@"

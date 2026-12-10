#!/usr/bin/env bash
# The daily run's comparison of one runner job: bazel-cache daily (tools/bazelci/cmd/bazel-cache/daily.go)
# over the results directory of each artifact pair the job collected
# ($RUNNER_TEMP/bazel-invocations/<NNNN>/results), each with its own record of the bucket
# requests it sent ($RUNNER_TEMP/bazel-daily-requests/<NNNN>/bazel-cache-daily.jsonl), which
# .github/actions/bazel-test/daily uploads after this script, pass or fail. It fails where any
# comparison fails, after it ran every one, so a difference or a missing comparison of each pair
# is printed.
#
# Env: LEGION_CACHE_BUCKET and LEGION_CACHE_REGION, and the reader session's AWS_ACCESS_KEY_ID,
# AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN, which sign the comparison's reads.
set -euo pipefail
for name in LEGION_CACHE_BUCKET LEGION_CACHE_REGION AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN; do
  if [ -z "${!name:-}" ]; then
    echo "::error::bazel-test: the daily comparison needs $name, which is empty: the job did not sign in to the cache reader role, so its daily results are compared with nothing" >&2
    exit 1
  fi
done
root="$RUNNER_TEMP/bazel-invocations"
shopt -s nullglob
pairs=("$root"/[0-9][0-9][0-9][0-9])
shopt -u nullglob
if [ "${#pairs[@]}" -eq 0 ]; then
  echo "bazel-test: this job collected no invocation, so the daily run has none of it to compare"
  exit 0
fi
collector="$RUNNER_TEMP/bazel-ci-bin/bazel-cache"
status=0
for pair in "${pairs[@]}"; do
  n=${pair##*/}
  echo "::group::bazel-test: the daily comparison of the job's invocation pair $n"
  "$collector" daily --events "$pair/results" \
    --bucket "$LEGION_CACHE_BUCKET" --region "$LEGION_CACHE_REGION" \
    --request-record "$RUNNER_TEMP/bazel-daily-requests/$n" || status=1
  echo "::endgroup::"
done
exit "$status"

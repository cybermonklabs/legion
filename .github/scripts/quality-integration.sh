#!/usr/bin/env bash
# quality-integration.sh runs the quality tools' own integration tests, the TestIntegration* cases
# of tools/quality/internal/tools against the real tools, where a pull request's change can move
# what they check.
#
#   quality-integration.sh touched <base>
#     Prints true when HEAD changes, against <base>, any path whose change can move what the tests
#     check: the quality tools' code, the report's policies, the install that holds Biome and
#     TypeScript, golangci-lint's pin; false when it changes none. A git diff that fails prints
#     true, so a failure runs the tests rather than skipping them.
#   quality-integration.sh start <base>
#     Where touched prints true, queues the tests in the quality job's harness pool
#     (HARNESS_POOL_DIR) beside the report, whose wait judges them: the TypeScript compiler's cases
#     in one entry and the rest in another, each under an 18-minute bound and go test -timeout 17m,
#     with QUALITY_REQUIRE_TOOLS=1, so a test whose tool is missing fails rather than skips.
#
# why: .github/ci-notes/ci-job-lint.md#the-quality-tools-own-tests
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
paths=(tools/quality .biome-quality.json .golangci.yml bun.lock tools/pinned/golangci-lint)

touched() {
  local status=0
  git diff --quiet "$1" HEAD -- "${paths[@]}" || status=$?
  if [[ $status == 0 ]]; then echo false; else echo true; fi
}

case ${1:-} in
  touched)
    touched "${2:?usage: quality-integration.sh touched <base>}"
    ;;
  start)
    base=${2:?usage: quality-integration.sh start <base>}
    if [[ $(touched "$base") != true ]]; then
      echo "quality-integration: the change reaches none of ${paths[*]}, so the integration tests do not run"
      exit 0
    fi
    export QUALITY_REQUIRE_TOOLS=1
    "$here/harness-pool.sh" start --minutes 18 quality-integration-tsc \
      go -C tools/quality test ./internal/tools/ -run '^TestIntegrationTsc' -count=1 -timeout 17m -v
    "$here/harness-pool.sh" start --minutes 18 quality-integration \
      go -C tools/quality test ./internal/tools/ -run '^TestIntegration' -skip '^TestIntegrationTsc' -count=1 -timeout 17m -v
    ;;
  *)
    echo "usage: quality-integration.sh touched|start <base>" >&2
    exit 2
    ;;
esac

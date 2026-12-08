#!/usr/bin/env bash
# ci.yaml's lint job, the quality report's first step: put the Bun that Bazel fetched, @bun//:bun
# (MODULE.bazel's bun_toolchain, held to the digest of its .github/ci-tools.yaml row), on the job's
# PATH, since the report runs a bare `bun` outside Bazel. Its only Bazel commands are these three,
# with no --config=ci: they build, test and run no target, write no build events or compact log,
# and write no disk-cache entry (R8's second exception, dispatch://INFRA-7803/spec).
# The file is read under the output base, where the fetch puts it: cquery names it
# external/<repository>/bun, and the execution root's external/ holds only the repositories of the
# last command that ran actions, so after any other Bazel command it has no @bun.
# why: .github/ci-notes/ci.md#the-quality-report-in-the-lint-job
set -euo pipefail

# No OIDC request variable in these Bazel commands' client environment (setup-bazel's Go SDK step).
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
# shellcheck source=.github/scripts/ci-log-guard.sh
. .github/scripts/ci-log-guard.sh
ci_log_guard bazel fetch --noshow_progress --ui_event_filters=-info --repo=@bun
output_base=$(bazel info --noshow_progress --ui_event_filters=-info output_base)
bun="$output_base/$(ci_log_guard_stderr bazel cquery --noshow_progress --ui_event_filters=-info --output=files @bun//:bun)"
if [ ! -x "$bun" ]; then
  echo "::error::quality-bun-path.sh: bazel cquery --output=files @bun//:bun names '$bun', which is no executable" >&2
  exit 1
fi
echo "${bun%/*}" >> "$GITHUB_PATH"
echo "quality-bun-path.sh: Bun $("$bun" --version) from Bazel's @bun at $bun"

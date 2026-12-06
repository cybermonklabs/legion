#!/usr/bin/env bash
# The negative control's own reading: all nine installs with nowhere to go must have failed, and
# each must have failed in its own time rather than being ended by the runner at its
# `timeout-minutes`, which leaves the same outcome behind.
#
# Who runs it: the step "Check all nine installs with nowhere to go failed, and failed in their
# own time" of .github/workflows/ci-job-tool-fallback.yaml's tool-fallback job;
# .github/ci-notes/ci-job-tool-fallback.md#why-the-control-step-reads-the-clock-as-well says
# why the clock is read here at all. It takes no argument and reads the twenty-seven variables the
# step's `env:` map sets: CRANE, CHANGIE, GOTESTSUM, JJ, BUN, ELAN, UV, PULUMI_DOCKER and
# PULUMI_CLI, the `outcome` of each install with nowhere to go; the same names with `_AT`
# appended, the whole number of seconds each mark step wrote; and the same names with
# `_LIMIT_MINUTES` appended, the `timeout-minutes` of each install's own step, which
# `python3 .github/scripts/step-limits.py pairs` holds equal to that step's. The job checks out
# this repository in its first step, so this script and the rig it reads each bound from are
# both in the checkout when the step runs.
#
# Run from the repository root: .github/scripts/tool-fallback-nowhere-controls.sh
# CI runs it in ci-job-tool-fallback.yaml's tool-fallback job, at the step "Check all nine
# installs with nowhere to go failed, and failed in their own time".
set -euo pipefail

echo "a merge base from before this change reads none of the CI_TOOLS_* seams, so each of these installs has the one source it always had: the release asset this fault holds for crane, changie, jj, bun, elan and uv, and get.pulumi.com, which this job does not fault, behind the dead proxy the pulumi step carries for that reason"
echo "a base that reads the seams is sent by the dead ports above to something nothing listens on; gotestsum and the docker provider plugin have no action at the original merge base, so each uses the head's action with a dead port for its second source and fails for the same reason"
wrong=""
for pair in "crane:$CRANE" "changie:$CHANGIE" "gotestsum:$GOTESTSUM" "jj:$JJ" "bun:$BUN" "elan:$ELAN" "uv:$UV" "pulumi-docker:$PULUMI_DOCKER" "pulumi-cli:$PULUMI_CLI"; do
  echo "  the install with nowhere to go for ${pair%%:*} ended in ${pair#*:}"
  [ "${pair#*:}" = failure ] || wrong="$wrong ${pair%%:*}"
done
if [ -n "$wrong" ]; then
  echo "::error::the install with nowhere to go for$wrong served bytes with its primary behind the fault or behind a dead proxy and its second source pointed at a dead port, so it read something this job did not serve — a cache, a tool the runner image carries, or a request that went around the proxy — and the passes below would then say nothing about the second source" >&2
  exit 1
fi
# Each install's own window: from its own mark to the mark of the install after it,
# and for the last of them to this step's own time. No install here may reach the
# bound its own step's limit leaves it, which this step reads from
# .github/scripts/ci-tools-proof.sh rather than working out again: the rig holds the
# twenty corrupted cases below to the same arithmetic of their own limits, and an
# arithmetic written in two places drifts, with the job then refusing two different
# things. install_bound in that script is where it lives, and the comment on its margin
# says why it is what it is. A window also names the install that hung.
# A mark this step cannot read as a number is refused before any arithmetic, the way
# `report` refuses a case whose mark holds no `started=`: a window read with no clock
# is exactly the window the clock exists to catch, so it may not pass quietly. Left to
# the arithmetic below, an empty mark reads as a large negative number, which is under
# the bound, and then stops the loop on the empty operand with the step exiting 0 and
# some windows never read.
# A bound this step cannot read is refused too, for a different reason, since the step
# would fail either way: an empty bound leaves `[ "$seconds" -lt "" ]` failing on the
# window, so the install lands in `slow` and the step says it `took  seconds or more`.
# That reading sends a reader to an install that did nothing wrong, instead of to the
# limit or the rig that answered nothing. The guard buys the right name, not the failure.
bounds=""
for pair in "crane:${CRANE_LIMIT_MINUTES:-}" "changie:${CHANGIE_LIMIT_MINUTES:-}" "gotestsum:${GOTESTSUM_LIMIT_MINUTES:-}" "jj:${JJ_LIMIT_MINUTES:-}" "bun:${BUN_LIMIT_MINUTES:-}" "elan:${ELAN_LIMIT_MINUTES:-}" "uv:${UV_LIMIT_MINUTES:-}" "pulumi-docker:${PULUMI_DOCKER_LIMIT_MINUTES:-}" "pulumi-cli:${PULUMI_CLI_LIMIT_MINUTES:-}"; do
  if ! bound=$(.github/scripts/ci-tools-proof.sh install-bound "${pair#*:}"); then
    echo "::error::the install with nowhere to go for ${pair%%:*} has the limit '${pair#*:}' in this step's env, from which .github/scripts/ci-tools-proof.sh install-bound gives no bound, so this step cannot read that install's window; the limit is the install step's own timeout-minutes, and this step holds no number of its own to fall back on" >&2
    exit 1
  fi
  echo "no install with nowhere to go for ${pair%%:*} may reach the ${bound}s its step's limit of ${pair#*:} minutes leaves it"
  bounds="$bounds ${pair%%:*}:$bound"
done
previous=""
slow=""
unreadable=""
for pair in "crane:$CRANE_AT" "changie:$CHANGIE_AT" "gotestsum:$GOTESTSUM_AT" "jj:$JJ_AT" "bun:$BUN_AT" "elan:$ELAN_AT" "uv:$UV_AT" "pulumi-docker:$PULUMI_DOCKER_AT" "pulumi-cli:$PULUMI_CLI_AT"; do
  case "${pair#*:}" in
    '' | *[!0-9]*) unreadable="$unreadable ${pair%%:*}" ;;
  esac
done
if [ -n "$unreadable" ]; then
  echo "::error::the mark of the install with nowhere to go for$unreadable holds no whole number of seconds, so this step cannot tell how long that install took, and that reading is the one thing that tells an install the runner ended at its own timeout-minutes from an install that failed for the reason this control names; the mark is one echo into \$GITHUB_OUTPUT by the step before that install, so read this job's step record for it" >&2
  exit 1
fi
for pair in "crane:$CRANE_AT" "changie:$CHANGIE_AT" "gotestsum:$GOTESTSUM_AT" "jj:$JJ_AT" "bun:$BUN_AT" "elan:$ELAN_AT" "uv:$UV_AT" "pulumi-docker:$PULUMI_DOCKER_AT" "pulumi-cli:$PULUMI_CLI_AT" "this check:$(date +%s)"; do
  if [ -n "$previous" ]; then
    seconds=$(( ${pair#*:} - ${previous#*:} ))
    bound=${bounds#* "${previous%%:*}":}
    bound=${bound%% *}
    echo "  the install with nowhere to go for ${previous%%:*} took ${seconds}s, against its ${bound}s"
    [ "$seconds" -lt "$bound" ] || slow="$slow ${previous%%:*}"
  fi
  previous=$pair
done
if [ -n "$slow" ]; then
  echo "::error::the install with nowhere to go for$slow reached the bound its own step's limit leaves it, which no timed install does, so the runner ended that step at its own timeout-minutes rather than the step failing for the reason this control names: a step the runner ends leaves outcome=failure behind it, which the test above accepts, so the wall time is the only reading that tells the two apart; read the step record of this job (gh api repos/<owner>/<repo>/actions/jobs/<id> --jq .steps[]) for the step that ran to its bound, and its log for 'The action has timed out.'" >&2
  exit 1
fi

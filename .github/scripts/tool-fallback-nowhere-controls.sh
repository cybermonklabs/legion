#!/usr/bin/env bash
# The negative control's own reading: all eight installs with nowhere to go must have failed, and
# each must have failed in its own time rather than being ended by its step's bound, which leaves
# the same outcome behind.
#
# Who runs it: the x86_64 tool fallback proof, .github/ci/jobs/tool-fallback.test.sh, after its
# eight installs with nowhere to go;
# .github/ci-notes/ci-job-tool-fallback.md#why-the-control-step-reads-the-clock-as-well says
# why the clock is read here at all. It takes no argument and reads the sixteen variables the
# harness's step sets: CRANE, CHANGIE, JJ, BUN, ELAN, UV, PULUMI_DOCKER and PULUMI_CLI, the
# outcome of each install with nowhere to go, and the same names with `_AT` appended, the whole
# number of seconds the harness read before each of those installs began. It runs from the root
# of the copy of that target's files, which holds this script and the rig it reads the bound from.
#
# Run from the repository root: .github/scripts/tool-fallback-nowhere-controls.sh
# CI runs it in //.github/ci/jobs:tool_fallback_test.
set -euo pipefail

echo "each of these installs runs this tree's action with its primary behind the fault, or, for the Pulumi CLI, whose primary get.pulumi.com this proof does not fault, behind the dead proxy the pulumi step carries for that reason"
echo "and its second source on a dead port that nothing listens on, so it has nowhere to go and must fail"
wrong=""
for pair in "crane:$CRANE" "changie:$CHANGIE" "jj:$JJ" "bun:$BUN" "elan:$ELAN" "uv:$UV" "pulumi-docker:$PULUMI_DOCKER" "pulumi-cli:$PULUMI_CLI"; do
  echo "  the install with nowhere to go for ${pair%%:*} ended in ${pair#*:}"
  [ "${pair#*:}" = failure ] || wrong="$wrong ${pair%%:*}"
done
if [ -n "$wrong" ]; then
  echo "::error::the install with nowhere to go for$wrong served bytes with its primary behind the fault or behind a dead proxy and its second source pointed at a dead port, so it read something this job did not serve — a cache, a tool the runner image carries, or a request that went around the proxy — and the passes below would then say nothing about the second source" >&2
  exit 1
fi
# Each install's own window: from its own mark to the mark of the install after it,
# and for the last of them to this step's own time. No install here may reach the
# seconds .github/scripts/ci-tools-proof.sh holds every timed install to, which
# this step reads from that script rather than writing the number again: the rig holds
# the eighteen corrupted cases below to that same bound, and a bound written in two
# places is a bound that drifts, with the job then refusing two different things.
# INSTALL_BOUND in that script is where the number lives, and the comment on it says
# why it is the number it is. A window also names the install that hung.
# A mark this step cannot read as a number is refused before any arithmetic, the way
# `report` refuses a case whose mark holds no `started=`: a window read with no clock
# is exactly the window the clock exists to catch, so it may not pass quietly. Left to
# the arithmetic below, an empty mark reads as a large negative number, which is under
# the bound, and then stops the loop on the empty operand with the step exiting 0 and
# some windows never read.
# A bound this step cannot read is refused too, for a different reason, since the step
# would fail either way: driven with the guard taken out, an empty bound leaves
# `[ "$seconds" -lt "" ]` failing on every window, so all eight land in `slow` and the
# step exits 1 saying they `took  seconds or more`. That reading sends a reader to the
# eight installs, which did nothing wrong, instead of to the rig that answered
# nothing. The guard buys the right name, not the failure.
bound=$(.github/scripts/ci-tools-proof.sh install-bound)
case "$bound" in
  '' | *[!0-9]*)
    echo "::error::.github/scripts/ci-tools-proof.sh install-bound answered '${bound:-nothing}', which is no whole number of seconds, so this step has no bound to hold these eight installs to; the bound is INSTALL_BOUND in that script, written there once and read here, and this step holds no number of its own to fall back on" >&2
    exit 1
    ;;
esac
echo "no install with nowhere to go may reach the ${bound}s .github/scripts/ci-tools-proof.sh holds every timed install to"
previous=""
slow=""
unreadable=""
for pair in "crane:$CRANE_AT" "changie:$CHANGIE_AT" "jj:$JJ_AT" "bun:$BUN_AT" "elan:$ELAN_AT" "uv:$UV_AT" "pulumi-docker:$PULUMI_DOCKER_AT" "pulumi-cli:$PULUMI_CLI_AT"; do
  case "${pair#*:}" in
    '' | *[!0-9]*) unreadable="$unreadable ${pair%%:*}" ;;
  esac
done
if [ -n "$unreadable" ]; then
  echo "::error::the mark of the install with nowhere to go for$unreadable holds no whole number of seconds, so this step cannot tell how long that install took, and that reading is the one thing that tells an install its step's bound ended from an install that failed for the reason this control names; the mark is the harness's own reading of the clock before that install, so read .github/ci/jobs/tool-fallback.test.sh for it" >&2
  exit 1
fi
for pair in "crane:$CRANE_AT" "changie:$CHANGIE_AT" "jj:$JJ_AT" "bun:$BUN_AT" "elan:$ELAN_AT" "uv:$UV_AT" "pulumi-docker:$PULUMI_DOCKER_AT" "pulumi-cli:$PULUMI_CLI_AT" "this check:$(date +%s)"; do
  if [ -n "$previous" ]; then
    seconds=$(( ${pair#*:} - ${previous#*:} ))
    echo "  the install with nowhere to go for ${previous%%:*} took ${seconds}s"
    [ "$seconds" -lt "$bound" ] || slow="$slow ${previous%%:*}"
  fi
  previous=$pair
done
if [ -n "$slow" ]; then
  echo "::error::the install with nowhere to go for$slow took ${bound} seconds or more, which no timed install does, so its step's bound ended it rather than the step failing for the reason this control names: a step its bound ends leaves outcome=failure behind it, which the test above accepts, so the wall time is the only reading that tells the two apart; read the harness's log for the step that exited 124 (timeout(1), .github/ci/jobs/steps.sh)" >&2
  exit 1
fi

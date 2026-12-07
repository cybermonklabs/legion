#!/usr/bin/env bash
# The negative control's own reading: every install with nowhere to go its arguments name must
# have failed, and each must have failed in its own time rather than being ended by the runner at
# its `timeout-minutes`, which leaves the same outcome behind.
#
# Who runs it: two steps of .github/workflows/ci-job-tool-fallback.yaml's tool-fallback job. The
# step "Check all nine installs with nowhere to go failed, and failed in their own time" reads the
# nine that run before the head's own installs, and the step "Check all four mise-row installs with
# nowhere to go failed, and failed in their own time" reads the four that run after them, which
# need the mise those installs left;
# .github/ci-notes/ci-job-tool-fallback.md#why-the-control-step-reads-the-clock-as-well says
# why the clock is read here at all. Its arguments are those installs, in the order the job ran
# them, and for each one it reads the two variables the step's `env:` map sets: <NAME>, the
# `outcome` of that install, and <NAME>_AT, the whole number of seconds its mark step wrote, where
# <NAME> is the argument in upper case with each `-` written `_` (pulumi-docker is PULUMI_DOCKER
# and PULUMI_DOCKER_AT). The job checks out this repository in its first step, so this script and
# the rig it reads the bound from are both in the checkout when the step runs.
#
# Run from the repository root: .github/scripts/tool-fallback-nowhere-controls.sh <install>…
# CI runs it in ci-job-tool-fallback.yaml's tool-fallback job, at the two steps above.
set -euo pipefail

if [ "$#" -eq 0 ]; then
  echo "::error::tool-fallback-nowhere-controls.sh takes the installs with nowhere to go it reads, and this call named none" >&2
  exit 1
fi

# where_it_went <install>: the sources that install had, which is why it must fail.
where_it_went() {
  case $1 in
    crane | changie | jj | bun)
      echo "the merge base's action: its primary is the release asset this fault holds, and a base that reads the seams sends its second source to a dead port"
      ;;
    elan | uv)
      echo "the merge base's action: its one source at the original merge base is the release asset this fault holds, and a base that reads the seams sends its second source to a dead port"
      ;;
    pulumi-cli)
      echo "the merge base's action: its one source at the original merge base is get.pulumi.com, which this job does not fault, behind the dead proxy the step carries for that reason"
      ;;
    gotestsum | pulumi-docker)
      echo "the head's action, since the original merge base has none: its primary is behind this fault, and its second source on a dead port"
      ;;
    golangci-lint | shellcheck | actionlint | conftest)
      echo "the head's install-mise, with mise in place and this tool's install alone taken away: mise's own install meets this fault, and the row's copy is on a dead port"
      ;;
    *)
      echo "::error::tool-fallback-nowhere-controls.sh reads no install with nowhere to go named '$1'" >&2
      exit 1
      ;;
  esac
}

# The two variables of each install, read by name. A name the step's `env:` map does not set
# reads as empty, which the checks below refuse.
outcomes=()
marks=()
for install in "$@"; do
  name=${install^^}
  name=${name//-/_}
  at="${name}_AT"
  why=$(where_it_went "$install")
  echo "  the install with nowhere to go for $install: $why"
  outcomes+=("$install:${!name-}")
  marks+=("$install:${!at-}")
done

wrong=""
for pair in "${outcomes[@]}"; do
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
# the twenty-eight corrupted cases below to that same bound, and a bound written in two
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
# `[ "$seconds" -lt "" ]` failing on every window, so every install lands in `slow` and
# the step exits 1 saying they `took  seconds or more`. That reading sends a reader to
# the installs, which did nothing wrong, instead of to the rig that answered nothing.
# The guard buys the right name, not the failure.
bound=$(.github/scripts/ci-tools-proof.sh install-bound)
case "$bound" in
  '' | *[!0-9]*)
    echo "::error::.github/scripts/ci-tools-proof.sh install-bound answered '${bound:-nothing}', which is no whole number of seconds, so this step has no bound to hold these installs to; the bound is INSTALL_BOUND in that script, written there once and read here, and this step holds no number of its own to fall back on" >&2
    exit 1
    ;;
esac
echo "no install with nowhere to go may reach the ${bound}s .github/scripts/ci-tools-proof.sh holds every timed install to"
previous=""
slow=""
unreadable=""
for pair in "${marks[@]}"; do
  case "${pair#*:}" in
    '' | *[!0-9]*) unreadable="$unreadable ${pair%%:*}" ;;
  esac
done
if [ -n "$unreadable" ]; then
  echo "::error::the mark of the install with nowhere to go for$unreadable holds no whole number of seconds, so this step cannot tell how long that install took, and that reading is the one thing that tells an install the runner ended at its own timeout-minutes from an install that failed for the reason this control names; the mark is one echo into \$GITHUB_OUTPUT by the step before that install, so read this job's step record for it" >&2
  exit 1
fi
for pair in "${marks[@]}" "this check:$(date +%s)"; do
  if [ -n "$previous" ]; then
    seconds=$(( ${pair#*:} - ${previous#*:} ))
    echo "  the install with nowhere to go for ${previous%%:*} took ${seconds}s"
    [ "$seconds" -lt "$bound" ] || slow="$slow ${previous%%:*}"
  fi
  previous=$pair
done
if [ -n "$slow" ]; then
  echo "::error::the install with nowhere to go for$slow took ${bound} seconds or more, which no timed install does, so the runner ended that step at its own timeout-minutes rather than the step failing for the reason this control names: a step the runner ends leaves outcome=failure behind it, which the test above accepts, so the wall time is the only reading that tells the two apart; read the step record of this job (gh api repos/<owner>/<repo>/actions/jobs/<id> --jq .steps[]) for the step that ran to its bound, and its log for 'The action has timed out.'" >&2
  exit 1
fi

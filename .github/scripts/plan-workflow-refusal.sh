#!/usr/bin/env bash
# The setups part's holds and twelve refusal checks, on the run's one compile of deep.qnt.
# Run from the repository root with PROBE=hold or one focus listed below and RUNNER_TEMP set.
# The leg's download step writes the compiled module as compiled/deep.tla and its SHA-256 sidecar there.
# With PROBE=hold, FOCUS_NAMES is a space-separated list of setup or plan names (empty selects all).
# HOLD_NAME names its data/log/trace files, defaulting to deep-hold-approved. Both inputs are hold-only.
# Each run binds both constants with gen/families.ts and checks every family_data.qnt property,
# in declaration order. Logs and violation traces stay under RUNNER_TEMP/traces for the leg's artifact.
# Keyed probes pass only on their prescribed Completion invariant; steps-and-owner requires lastStepPass.
#
# A keyed probe also runs the same violation command with substitution enabled. That control must
# fail with checker status 1 after TLC exits 0, completes without error and exhausts a nonempty search.
# A tool error, an empty or incomplete search, or an invariant break cannot satisfy the control.
# The probe's own failure still fails the check when the control succeeds.
# See .github/ci-notes/ci.md#what-formal-models-deep-runs and tests/models/plan-workflow/README.md#refusals.
set -euo pipefail

refuse() { printf 'plan-workflow-refusal.sh: %s\n' "$*" >&2; exit 2; }
[[ $# == 0 && -n ${PROBE-} ]] || refuse 'set PROBE to hold or a measured refusal focus; no arguments are accepted'
[[ $PROBE == hold || -z ${FOCUS_NAMES+x}${HOLD_NAME+x} ]] ||
  refuse 'FOCUS_NAMES and HOLD_NAME are accepted only with PROBE=hold'
keyed= required= expected=violation
focus=("$PROBE")
case $PROBE in
  hold)
    drop= expected=hold
    focus_names=${FOCUS_NAMES-} focus_pattern='^[A-Za-z0-9 -]*$'
    [[ $focus_names =~ $focus_pattern ]] ||
      refuse 'FOCUS_NAMES must be space-separated names of letters, digits and -'
    IFS=' ' read -r -a focus <<< "$focus_names"
    hold_name=${HOLD_NAME:-deep-hold-approved}
    [[ $hold_name =~ ^[A-Za-z0-9][A-Za-z0-9_-]*$ ]] ||
      refuse 'HOLD_NAME must start with a letter or digit and contain only letters, digits, _ and -'
    ;;
  both-author) drop=probe-keyed-as-written keyed=yes required=completionOnFixtures ;;
  ineligible | review-by-implementer) drop=probe-keyed-as-written keyed=yes required=completion ;;
  needs-added-part) drop=refuse-needs-part ;;
  owner-and-implementation) drop=refuse-steps-and-owner ;;
  steps-and-owner) drop=refuse-steps-and-owner required=lastStepPass ;;
  no-attester) drop=refuse-unattested ;;
  merge-cycle | early-merge-cycle) drop=refuse-wait-cycle ;;
  plain-cycle | refused-merge | needs-part) drop=probe-$PROBE ;;
  *) refuse "unknown probe '$PROBE'" ;;
esac
[[ -n ${RUNNER_TEMP-} ]] || refuse 'RUNNER_TEMP must name the directory of the setups compile'
checker=$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/quint-check.sh
cd tests/models/plan-workflow
mapfile -t properties < <(sed -n 's/^  val \([A-Za-z]*\) = wf::.*/\1/p' family_data.qnt)
[[ ${#properties[@]} -gt 0 ]] || refuse 'family_data.qnt declares no properties'
compiled=$RUNNER_TEMP/compiled/deep.tla sha256=
if [[ -f $compiled.sha256 ]]; then read -r sha256 _ < "$compiled.sha256"; fi
# Let the shared checker refuse a missing module or a missing/different digest, as for family data.

# run <drop> <hold|violation> <name> [<focus name>...]: sets status.
run() {
  local drop=$1 expected=$2 name=$3
  shift 3
  local data=$RUNNER_TEMP/probes/$name prefix=$RUNNER_TEMP/traces/$name
  bun gen/families.ts probe "$drop" "$@" --out "$data"
  mkdir -p -- "$(dirname -- "$prefix")"
  local -a statuses
  set +e
  "$checker" tlc-data "$expected" "$compiled" "$sha256" "$data/probe_data.tla" \
    DROP=ProbeDrop FOCUS=ProbeFocus "$prefix.json" "${properties[@]}" 2>&1 | tee -- "$prefix.log"
  statuses=("${PIPESTATUS[@]}")
  set -e
  [[ ${statuses[1]} == 0 ]] || exit 1
  status=${statuses[0]}
}

# completed_hold <log>: only the real checker's TLC exit-0 line and complete, nonempty hold count.
completed_hold() {
  local line completed= counted= ended= error=
  local counts='^([0-9,]+) states generated, ([0-9,]+) distinct states found, ([0-9,]+) states left on queue\.$'
  local exit_line='^quint-check\.sh: TLC ended in [0-9]+ s with exit status 0: no violation; [0-9,]+ distinct states$'
  while IFS= read -r line; do
    if [[ $line == 'Model checking completed. No error has been found.' ]]; then completed=yes; fi
    if [[ $line =~ $counts ]]; then
      counted=
      if [[ ${BASH_REMATCH[2]} == *[1-9]* && ${BASH_REMATCH[3]} != *[1-9]* ]]; then counted=yes; fi
    fi
    if [[ $line =~ $exit_line ]]; then ended=yes; fi
    if [[ $line == Error:* ]]; then error=yes; fi
  done < "$1"
  [[ -n $completed && -n $counted && -n $ended && -z $error ]]
}

# named_break <log>: the checker's normalized broken line names the invariant this probe must establish.
# quint-check.sh writes that line from TLC's message, whether TLC names a later state or the initial state.
named_break() {
  local line found=
  local broken='^quint-check\.sh: broken: ([A-Za-z_][A-Za-z0-9_]*)$'
  while IFS= read -r line; do
    if [[ $line =~ $broken ]]; then
      [[ ${BASH_REMATCH[1]} == "$required" ]] || return 1
      found=yes
    fi
  done < "$1"
  [[ -n $found ]]
}

probe_name=refusal-$PROBE
if [[ $PROBE == hold ]]; then probe_name=$hold_name; fi
run "$drop" "$expected" "$probe_name" "${focus[@]}"
probe_status=$status
if [[ -n $required && $probe_status == 0 ]] && ! named_break "$RUNNER_TEMP/traces/$probe_name.log"; then
  printf 'plan-workflow-refusal.sh: TLC must name %s as the broken invariant: fail\n' "$required" >&2
  probe_status=1
fi
if [[ -n $keyed ]]; then
  run refuse-attester-keyed violation "$probe_name-substitution" "${focus[@]}"
  if [[ $status != 1 ]] || ! completed_hold "$RUNNER_TEMP/traces/$probe_name-substitution.log"; then
    printf 'plan-workflow-refusal.sh: substitution control must fail after a completed nonempty hold (checker exit %s): fail\n' "$status" >&2
    exit 1
  fi
  printf 'plan-workflow-refusal.sh: substitution control completed a nonempty hold: pass\n'
fi
exit "$probe_status"

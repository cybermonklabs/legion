#!/usr/bin/env bash
# The setups part's hold and twelve refusal checks, on its one compile of deep.qnt.
# Run from the repository root with PROBE=hold or one focus listed below and RUNNER_TEMP set.
# The non-check compile step writes compiled/deep.tla and its SHA-256 sidecar there.
# Each run binds both constants with gen/families.ts and checks every family_data.qnt property,
# in declaration order. Logs and violation traces stay under RUNNER_TEMP/traces for the leg's artifact.
#
# A keyed probe also runs the same violation command with substitution enabled. That control must
# fail with checker status 1 after TLC exits 0, completes without error and exhausts a nonempty search.
# A tool error, an empty or incomplete search, or an invariant break cannot satisfy the control.
# The probe's own failure still fails the check when the control succeeds.
# See .github/ci-notes/ci.md#what-formal-models-deep-runs and tests/models/plan-workflow/README.md#refusals.
set -euo pipefail

refuse() { printf 'plan-workflow-refusal.sh: %s\n' "$*" >&2; exit 2; }
[[ $# == 0 && -n ${PROBE-} ]] || refuse 'set PROBE to hold or a measured refusal focus; no arguments are accepted'
keyed= expected=violation focus=$PROBE
case $PROBE in
  hold) drop= focus= expected=hold ;;
  both-author | ineligible | review-by-implementer) drop=probe-keyed-as-written keyed=yes ;;
  needs-added-part) drop=refuse-needs-part ;;
  owner-and-implementation | steps-and-owner) drop=refuse-steps-and-owner ;;
  no-attester) drop=refuse-unattested ;;
  merge-cycle | early-merge-cycle) drop=refuse-wait-cycle ;;
  plain-cycle | refused-merge | needs-part) drop=probe-$PROBE ;;
  *) refuse "unknown probe '$PROBE'" ;;
esac
if [[ $PROBE == steps-and-owner ]]; then expected=hold; fi
[[ -n ${RUNNER_TEMP-} ]] || refuse 'RUNNER_TEMP must name the directory of the setups compile'
checker=$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/quint-check.sh
cd tests/models/plan-workflow
mapfile -t properties < <(sed -n 's/^  val \([A-Za-z]*\) = wf::.*/\1/p' family_data.qnt)
[[ ${#properties[@]} -gt 0 ]] || refuse 'family_data.qnt declares no properties'
compiled=$RUNNER_TEMP/compiled/deep.tla sha256=
if [[ -f $compiled.sha256 ]]; then read -r sha256 _ < "$compiled.sha256"; fi
# Let the shared checker refuse a missing module or a missing/different digest, as for family data.

# run <drop> <focus> <hold|violation> <name>: writes that run's data, log and trace; sets status.
run() {
  local data=$RUNNER_TEMP/probes/$4 prefix=$RUNNER_TEMP/traces/$4
  bun gen/families.ts probe "$1" "$2" --out "$data"
  mkdir -p -- "$(dirname -- "$prefix")"
  local -a statuses
  set +e
  "$checker" tlc-data "$3" "$compiled" "$sha256" "$data/probe_data.tla" \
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

prefix=refusal-$PROBE
if [[ $PROBE == hold ]]; then prefix=deep-hold-approved; fi
run "$drop" "$focus" "$expected" "$prefix"
probe_status=$status
if [[ -n $keyed ]]; then
  run refuse-attester-keyed "$focus" violation "$prefix-substitution"
  if [[ $status != 1 ]] || ! completed_hold "$RUNNER_TEMP/traces/$prefix-substitution.log"; then
    printf 'plan-workflow-refusal.sh: substitution control must fail after a completed nonempty hold (checker exit %s): fail\n' "$status" >&2
    exit 1
  fi
  printf 'plan-workflow-refusal.sh: substitution control completed a nonempty hold: pass\n'
fi
exit "$probe_status"

#!/usr/bin/env bash
# The stop step of an INFRA-7577 round: when the scanner found the crash or its precursor, cancel
# this run, so the round ends at its first recurrence with its evidence kept.
#
# Usage: stop-round.sh [--condition-only] [--wait SECONDS] <scanner output file>
#
#   scanner output file  the lines pg-log-scan.py printed (diag-log.sh writes <log>.scan.txt)
#   --condition-only     only test the condition: exit 0 when it holds, 1 when it does not, and cancel nothing
#   --wait SECONDS       how long to wait for the cancel to end this job (default 300)
#
# The condition: the scanner's job line (`server=job`) has `signature=g1` or `signature=enlarge`.
# A hit with any other signature, or no hit, leaves the round running: the script prints that and
# exits 0.
#
# When the condition holds it runs `gh run cancel "$GITHUB_RUN_ID"`. GH_TOKEN must hold a token with
# `actions: write`, and only this step's environment should hold it. The cancel ends this job, and
# the runner then stops the script, so the script waits: when the wait ends with the job still
# running it exits 1 (the cancel did not stop the job). A failed `gh run cancel` exits 1 at once.
#
# Exit status:
#   0  the condition does not hold and the round goes on, or, under --condition-only, it holds
#   1  under --condition-only, it does not hold; or the cancel failed; or the job still ran when the wait ended
#   2  the scanner output file is unusable, or a usage error
set -euo pipefail

condition_only=false
wait_seconds=300
while [ $# -gt 0 ]; do
  case "$1" in
    --condition-only) condition_only=true ;;
    --wait)
      shift
      wait_seconds=${1:?--wait wants a number of seconds}
      ;;
    -*)
      echo "stop-round: unknown option $1" >&2
      exit 2
      ;;
    *) break ;;
  esac
  shift
done
scan=${1:?the scanner output file}

if [ ! -s "$scan" ]; then
  echo "stop-round: ${scan} is missing or empty, so there is no scanner line to read" >&2
  exit 2
fi
job_line=$(grep -E '^pg-log-scan: .* server=job( |$)' "$scan" | head -n 1 || true)
if [ -z "$job_line" ]; then
  echo "stop-round: ${scan} has no job line (server=job)" >&2
  exit 2
fi
signature=$(grep -oE '(^| )signature=[a-z0-9]+' <<<"$job_line" | head -n 1 | sed 's/^ *signature=//')
if [ -z "$signature" ]; then
  echo "stop-round: the job line has no signature: ${job_line}" >&2
  exit 2
fi

case "$signature" in
  g1 | enlarge) matched=true ;;
  *) matched=false ;;
esac
echo "stop-round: signature=${signature}, the condition (g1 or enlarge) $($matched && echo holds || echo does not hold)"

if $condition_only; then
  if $matched; then
    exit 0
  fi
  exit 1
fi
if ! $matched; then
  echo "stop-round: the round goes on"
  exit 0
fi

: "${GITHUB_RUN_ID:?the run id}"
echo "stop-round: cancelling run ${GITHUB_RUN_ID}"
gh run cancel "$GITHUB_RUN_ID" --repo "${GITHUB_REPOSITORY:?the repository}" || {
  echo "stop-round: gh run cancel failed" >&2
  exit 1
}
deadline=$((SECONDS + wait_seconds))
while [ "$SECONDS" -lt "$deadline" ]; do
  sleep $((deadline - SECONDS < 5 ? deadline - SECONDS : 5))
done
echo "stop-round: the job still runs ${wait_seconds} s after the cancel" >&2
exit 1

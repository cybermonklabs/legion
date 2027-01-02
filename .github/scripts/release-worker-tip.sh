#!/usr/bin/env bash
set -euo pipefail

# The read-only planner proved eligibility for one exact snapshot of main.
# A different snapshot disqualifies this worker, not the independent packages.
if [[ $CHECKED_TIP == superseded || $CHECKED_TIP == unavailable ]]; then
  echo false
  exit 0
fi
[[ $CHECKED_TIP =~ ^[0-9a-f]{40}$ ]]
ref=$(git ls-remote --exit-code origin refs/heads/main)
tip=${ref%%$'\t'*}
[[ $tip =~ ^[0-9a-f]{40}$ && $ref == "$tip"$'\t'"refs/heads/main" ]]
if [[ $tip == "$CHECKED_TIP" ]]; then
  echo true
else
  echo false
fi

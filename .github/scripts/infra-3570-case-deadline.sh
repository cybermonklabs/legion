#!/usr/bin/env bash
set -euo pipefail

usage='usage: infra-3570-case-deadline.sh <seconds> <deadline.sh> <target seconds> <argument>...'
(($# >= 3)) || {
  echo "$usage" >&2
  exit 2
}
seconds=$1 test_program=$2 given=$3
shift 3
[[ $seconds =~ ^[1-9][0-9]*$ && $given =~ ^[1-9][0-9]*$ ]] || {
  echo "infra-3570-case-deadline.sh: '$seconds' and '$given' must both be whole seconds; $usage" >&2
  exit 2
}
echo "infra-3570-case-deadline.sh: $test_program runs the case with a deadline of $seconds s in place of the target's $given s" >&2
exec "$test_program" "$seconds" "$@"

#!/usr/bin/env bash
set -euo pipefail
# Resolve a family's version by reading release-version-args.json and
# running release-plan.sh.  Writes KEY=VALUE lines to stdout.
# With --resolved, prints only the resolved version.
root=$(dirname "${BASH_SOURCE[0]}")

resolved_only=false
if [ "${1:-}" = "--resolved" ]; then resolved_only=true; shift; fi

family=${1:?family}; prefix=${2:?prefix}; package=${3:?package dir}
notes=${4:-/dev/null}

raw=$(jq -er --arg family "$family" \
  -f "$root/release-version-args.jq" "$root/../release-version-args.json")
mapfile -t args <<< "$raw"
plan=$("$root/release-plan.sh" "$prefix" "$package" "$notes" "${args[@]}")

if $resolved_only; then
  awk -F= '$1=="version"{v=$2} $1=="previous"{p=$2} END{print v!=""?v:p}' <<< "$plan"
else
  printf '%s\n' "$plan"
fi

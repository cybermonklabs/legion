#!/usr/bin/env bash
set -euo pipefail

[ "$#" = 2 ] || { echo "usage: report-status.sh <log> <status file>" >&2; exit 2; }
cat -- "$1"
read -r status <"$2"
[[ $status =~ ^[0-9]+$ ]] || { echo "report-status.sh: $2 holds no exit status" >&2; exit 2; }
exit "$status"

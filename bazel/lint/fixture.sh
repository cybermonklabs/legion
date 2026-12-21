#!/usr/bin/env bash
set -euo pipefail
[[ $# = 1 ]]
cat "$1"
exit 1

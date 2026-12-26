#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

status=0
python3 "$script_dir/ci-log-command.test.py" "$@" || status=$?
check 'workflow commands escape data, keep masks, and fail closed before step text' "$(is "$status" 0)"
summary 'ci-log-command and run-step templates'

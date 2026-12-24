#!/usr/bin/env bash
# Row 113's harness for scripts/e2e/epoch-gate-two-daemons.sh run directly, as a person runs it.
# --base-commit HEAD keeps the script from fetching origin's main, which the arm's checkout, made
# with persist-credentials false, cannot do. No step of the workflow installs psql, which the
# script requires before its Postgres step, so it comes from apt where the runner image lacks it.
# Nothing here may print the name of the variable the head's refusal names: summarize.sh finds that
# refusal by the name in the run log.
# Usage: epochgate-direct.sh <checkout>
set -euo pipefail

[ $# = 1 ] || { echo "usage: epochgate-direct.sh <checkout>" >&2; exit 2; }
root=$(cd "$1" && pwd)
script=$root/scripts/e2e/epoch-gate-two-daemons.sh
[ -r "$script" ] || { echo "epochgate-direct.sh: $root holds no scripts/e2e/epoch-gate-two-daemons.sh" >&2; exit 2; }

if ! command -v psql > /dev/null; then
  sudo -n apt-get update -q
  sudo -n apt-get install -y -q --no-install-recommends postgresql-client
fi
printf 'epochgate-direct: tmux %s: %s\n' "$(command -v tmux || echo none)" "$(tmux -V 2>&1 || true)"
printf 'epochgate-direct: psql %s: %s\n' "$(command -v psql || echo none)" "$(psql --version 2>&1 || true)"
exec bash "$script" --base-commit HEAD

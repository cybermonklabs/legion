#!/usr/bin/env bash
# In-trace native child: this PID, not the tracer/supervisor, becomes postgres or the docs command.
# Identity uses the existing process-tree helper and pipe. Native stdout/stderr stay native;
# pg_server's existing log redirection is applied only after the identity has been sent.
set -euo pipefail
identity=$1
tree=$2
log=$3
shift 3
[ "${1:-}" = -- ] || exit 2
shift
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$tree"
pid=$BASHPID
ticks=$(proc_start "$pid")
[ -n "$ticks" ] || exit 1
printf 'identity %s %s\n' "$pid" "$ticks" >&"$identity"
exec {identity}>&-
if [ "$log" != - ]; then
  exec >>"$log" 2>&1
fi
exec "$@"

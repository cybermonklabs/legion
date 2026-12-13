#!/usr/bin/env bash
# Runs one command against an e2e stack of its own, which `e2e/harness-up.ts` starts here and
# which stops when the command ends: the fakes, a Dispatch server and its database. It is how
# writer-refusals.sh is run, and how its close section runs close-rule on a second stack.
#
# Usage, from `packages/dispatch`:
#
#   DATABASE_URL=<a PostgreSQL this run may truncate> \
#     bash e2e/writer-refusals-harness.sh \
#     bash e2e/writer-refusals.sh <section>
#
# `e2e/harness-up.ts` prints the stack's variables on stdout as shell exports, the last of them
# `DISPATCH_E2E_REUSE_SERVERS=1`, and then holds the stack up until it is signalled. This reads
# those lines through a fifo and applies each export to its own environment, runs the command with
# them exported, and then stops the harness and waits for it, since the stack's Postgres and Go
# servers are that process's children and are gone only once it is. The exit status is the
# command's own. The harness's stderr, which carries the stack's own output, goes to a file this
# makes and is printed only when the harness stops before the stack is up. No export line is
# printed: DATABASE_URL among them carries any password it holds.
set -uo pipefail
set +x

if [[ $# -eq 0 ]]; then
  printf 'usage: writer-refusals-harness.sh <command> [argument…]\n' >&2
  exit 2
fi

# CDPATH is emptied for the `cd` so a value in the caller's environment cannot land this
# somewhere else and print that directory's path.
package="$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../../packages/dispatch" && pwd)" || exit 2

# The scratch directory holds the fifo and the harness's stderr, both readable by this user
# alone: the export lines carry DATABASE_URL.
scratch="$(umask 077 && mktemp -d)" || exit 2
exports_fifo="$scratch/exports"
errors="$scratch/errors"
harness=""

cleanup() {
  if [[ -n "$harness" ]]; then
    kill "$harness" 2>/dev/null || true
    wait "$harness" 2>/dev/null || true
  fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT
# A signal exits, and the exit runs the trap above. A cleanup bound to INT or TERM directly
# would stop the stack and let the script carry on into the command it was interrupted during.
trap 'exit 130' INT
trap 'exit 143' TERM

mkfifo -m 600 "$exports_fifo" || exit 2
# The harness runs from `packages/dispatch`, as its own documentation runs it; the subshell's
# `exec` makes `$!` the harness process itself, the one the cleanup stops and waits for.
(cd -- "$package" && exec bun e2e/harness-up.ts) >"$exports_fifo" 2>"$errors" &
harness=$!
# Opened for the rest of the script, not for the loop alone: the harness writes nothing on stdout
# after the last line below, and a reader that closed the pipe would kill it with SIGPIPE if it
# ever did. The open blocks until the harness opens its end, as its own open blocks until this one
# does. The read below waits on the harness's own bounds (`e2e/harness-start.ts`): it ends on the
# last export line, or on the harness's exit.
exec 3<"$exports_fifo"
ready="export DISPATCH_E2E_REUSE_SERVERS=1"
started=""
while IFS= read -r line <&3; do
  # Every line the harness prints is an export of a shell-quoted value; anything else is something
  # it said, and is passed to stderr rather than run.
  if [[ "$line" =~ ^export\ [A-Za-z_][A-Za-z0-9_]*= ]]; then
    eval "$line"
  else
    printf '%s\n' "$line" >&2
  fi
  if [[ "$line" == "$ready" ]]; then
    started=1
    break
  fi
done
if [[ -z "$started" ]]; then
  printf 'the harness stopped before it was up:\n' >&2
  cat -- "$errors" >&2
  exit 1
fi

# The command does not inherit the read end of the fifo: this script holds it until the harness
# is stopped.
status=0
"$@" 3<&- || status=$?
exit "$status"

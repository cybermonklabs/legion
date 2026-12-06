#!/usr/bin/env bash
# The runner-loss probe: a merge group can lose a runner on purpose, for the live check of the
# replacement of a job that lost its runner
# (.github/ci-notes/ci-job-test.md#end-this-runner-when-the-group-adds-the-probe-line). The step
# "End this runner when the group adds the probe line", the second step of the test job of
# .github/workflows/ci-job-test.yaml, runs it right after the checkout that holds it, on a merge
# group alone (the step's `if:`). When the group's diff against its base adds the line
# `# ci-probe: end-runner` to .github/ci-probe, it ends its own runner as a shutdown of the machine
# does: it sends SIGTERM to the runner's listener process and then waits for the runner to cancel
# this step, so every later step of the job is left undone. A probe pull request that adds only
# that line gives the live check a merge group whose test job loses its runner; once it merges, the
# line is on main, so no later group adds it again.
#
# What it reads.
# It reads .github/ci-probe from git at PROBE_HEAD in the checkout, never from the working tree.
# When that head holds the line, it fetches PROBE_BASE by sha and reads the file at that commit.
# The fetch goes through .github/scripts/fetch-depth-if-shallow.sh so a whole clone stays whole.
# In actions/checkout's shallow repository it runs `git fetch --depth=1 --no-tags origin <sha>`.
# A commit that holds no .github/ci-probe has no lines.
# Only a regular file holds lines: an ls-tree entry of type blob and mode 100644 or 100755.
# Any other entry, a tree, a symlink (120000) or a gitlink (160000), has no lines.
# The log names that entry's mode and type.
# It counts lines on the blob's exact bytes, written to a file rather than through a command substitution.
# So a line that holds a NUL byte, or any other extra byte, is not the line.
# A grep that cannot count those bytes, any exit but 0 or 1, is a failed read.
# A failed fetch or read warns with the commit, its place in the group and the last words of git or grep.
# It ends no runner and exits 0, since a read fault cannot show that the group adds the line.
# The fetch has a 60-second bound, then at most 1 second before timeout kills a child that ignores TERM.
# PROBE_FETCH_SECONDS may lower the 60-second bound in the harness.
# A successful fetch prints its wall time in seconds.
# The group adds the line when its head holds more exact `# ci-probe: end-runner` lines than its base.
# So a line already at the base, a line removed and a line in any other file end nothing.
# A head that holds none cannot hold more, so only a head that holds the line causes a base fetch.
#
# What it ends. The one process whose comm is Runner.Listener, found by reading <root>/<pid>/comm for
# each <pid> under PROBE_PROC (/proc when unset), and no other process. With no such process, or with
# more than one, it sends nothing, fails and names them. Once it has sent the signal it never returns:
# the listener passes the shutdown on to the worker a moment later, and a step that ends before it
# arrives lets the worker start the next step. On a hosted runner, a probe that exited 0 right after
# its signal let the next step start 7 ms after the line that names the signal and print its own line
# before the worker logged the shutdown, 25 ms after that line (F-q's capture, whose log is
# f-q-job-145794028067.log in tests/ci/ci-ok-replace). So its own process becomes
# `sleep infinity`, which only a signal ends: the runner's cancel of this step, once the shutdown
# reaches the worker.
#
# It reads no event: the event guard is the step's `if:` alone and the diff guard this script alone, so
# each can be taken out by itself to show what it decides: ci-router-outputs.test.sh takes the `if:`
# out of a copy of the workflow, and its skip rows go red.
#
# Its inputs, from the step's env:
#   PROBE_BASE   the merge group's base commit (`github.event.merge_group.base_sha`).
#   PROBE_HEAD   the merge group's head commit (`github.event.merge_group.head_sha`).
#   PROBE_PROC   optional: the process tree it searches, /proc when unset. The step sets none; the
#                tests set a scratch tree of their stand-in processes, so the real listener of the
#                runner that runs them is never in its sight.
# With PROBE_BASE or PROBE_HEAD empty it reads nothing, sends nothing, names each one and fails.
#
# Exit status: none once it has sent the signal, since it waits until a signal ends it; 0 when the
# group does not add the line, and when git cannot fetch or read a commit; 1 when an input is
# empty, when it found no listener or more than one, and when the signal could not be sent.
#
# Run in the checkout: PROBE_BASE=<sha> PROBE_HEAD=<sha> .github/scripts/ci-probe-end-runner.sh
# Its tests are in ci-probe-end-runner.test.sh, which the test job runs.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

line='# ci-probe: end-runner'

empty=()
for input in PROBE_BASE PROBE_HEAD; do
  [ -n "${!input:-}" ] || empty+=("$input")
done
if [ "${#empty[@]}" -gt 0 ]; then
  echo "::error::ci-probe-end-runner.sh found ${empty[*]} empty in its environment, so it reads nothing and ends no runner"
  exit 1
fi

# lines_at <sha> <which commit of the group>: the exact probe-line count at that commit.
# ls-tree distinguishes a missing path (no lines) from an unreadable commit or file, and gives the
# entry's mode and type: only a regular file holds lines.
lines_at() {
  local words entry mode type bytes count grep_exit last
  words=$(mktemp)
  if entry=$(git ls-tree "$1" -- .github/ci-probe 2> "$words"); then
    if [ -z "$entry" ]; then
      rm -f "$words"
      echo 0
      return 0
    fi
    read -r mode type _ <<<"$entry"
    if [ "$type" != blob ] || { [ "$mode" != 100644 ] && [ "$mode" != 100755 ]; }; then
      rm -f "$words"
      echo ".github/ci-probe at $2 $1 is an entry of mode $mode and type $type, not a regular file (a blob of mode 100644 or 100755), so it holds no line '$line'." >&2
      echo 0
      return 0
    fi
    bytes=$(mktemp)
    # For a blob, git show writes its exact bytes; a command substitution would drop its NUL bytes.
    if git show "$1:.github/ci-probe" > "$bytes" 2> "$words"; then
      # -a keeps a NUL byte inside its line, where grep would otherwise end a line of a binary file.
      # grep -c exits 1 on a count of 0; any other failure leaves no count, a read fault.
      grep_exit=0
      count=$(LC_ALL=C grep -a -c -x -F -- "$line" "$bytes" 2> "$words") || grep_exit=$?
      if [ "$grep_exit" -le 1 ]; then
        rm -f "$words" "$bytes"
        echo "$count"
        return 0
      fi
    fi
    rm -f "$bytes"
  fi
  last=$(tail -n 1 "$words")
  rm -f "$words"
  echo "::warning::git could not read .github/ci-probe at $2 $1 ($last), so this step cannot tell whether the group adds the probe line, and it ends no runner" >&2
  return 1
}

# The diff guard: the head's count of the line against the base's.
head_lines=$(lines_at "$PROBE_HEAD" "the group's head") || exit 0
if [ "$head_lines" -eq 0 ]; then
  echo "The group's head $PROBE_HEAD holds no line '$line' in .github/ci-probe, so the group does not add it: this runner goes on."
  exit 0
fi
words=$(mktemp)
started=$SECONDS
if timeout --verbose --kill-after=1 "${PROBE_FETCH_SECONDS:-60}" \
  "$script_dir/fetch-depth-if-shallow.sh" --depth=1 --no-tags origin "$PROBE_BASE" > "$words" 2>&1; then
  cat "$words"
  rm -f "$words"
  echo "Fetched the group's base $PROBE_BASE in $((SECONDS - started)) s."
else
  last=$(tail -n 1 "$words")
  rm -f "$words"
  echo "::warning::git could not fetch the group's base $PROBE_BASE ($last), so this step cannot tell whether the group adds the probe line, and it ends no runner"
  exit 0
fi
base_lines=$(lines_at "$PROBE_BASE" "the group's base") || exit 0
if [ "$head_lines" -le "$base_lines" ]; then
  echo "The group's head $PROBE_HEAD holds $head_lines line(s) '$line' in .github/ci-probe and its base $PROBE_BASE holds $base_lines, so the group does not add it: this runner goes on."
  exit 0
fi
echo "The group adds the line '$line' to .github/ci-probe: its head $PROBE_HEAD holds $head_lines and its base $PROBE_BASE holds $base_lines."

root=${PROBE_PROC:-/proc}
listeners=()
for dir in "$root"/*/; do
  pid=${dir%/}
  pid=${pid##*/}
  [[ $pid =~ ^[0-9]+$ ]] || continue
  # A process that ended after the listing leaves no comm to read.
  comm=$(cat "$dir/comm" 2> /dev/null) || continue
  [ "$comm" != Runner.Listener ] || listeners+=("$pid")
done
if [ "${#listeners[@]}" -eq 0 ]; then
  echo "::error::ci-probe-end-runner.sh found no process whose comm is Runner.Listener under $root, so it cannot end this runner, and it sends nothing"
  exit 1
fi
if [ "${#listeners[@]}" -gt 1 ]; then
  echo "::error::ci-probe-end-runner.sh found ${#listeners[@]} processes whose comm is Runner.Listener under $root, pids ${listeners[*]}, so it cannot tell which one runs this job, and it sends nothing"
  exit 1
fi
# The line goes to the log before the signal: the runner may end before anything after it is written.
echo "Ending this runner as a shutdown of the machine does: SIGTERM to Runner.Listener, pid ${listeners[0]}. Every later step of this job is left undone."
if ! kill -s TERM "${listeners[0]}"; then
  echo "::error::ci-probe-end-runner.sh could not send SIGTERM to Runner.Listener, pid ${listeners[0]}"
  exit 1
fi
# The step must not end before the shutdown reaches the worker (see "What it ends" above).
exec sleep infinity

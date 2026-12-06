#!/usr/bin/env bash
# The runner-loss probe: a merge group can lose a runner on purpose, for the live check of the
# replacement of a job that lost its runner (.github/ci-notes/ci.md#the-workflows-parts). The step
# "End this runner when the group adds the probe line", the second step of the test job of
# .github/workflows/ci-job-test.yaml, runs it right after the checkout that holds it, on a merge
# group alone (the step's `if:`). When the group's diff against its base adds the line
# `# ci-probe: end-runner` to .github/ci-probe, it ends its own runner as a shutdown of the machine
# does: it sends SIGTERM to the runner's listener process and then waits for the runner to cancel
# this step, so every later step of the job is left undone. A probe pull request that adds only
# that line gives the live check a merge group whose test job loses its runner; once it merges, the
# line is on main, so no later group adds it again.
#
# What it reads. The file .github/ci-probe itself, through the contents API with the raw media type
# (`gh api -H 'Accept: application/vnd.github.raw' 'repos/<repo>/contents/.github/ci-probe?ref=<sha>'`),
# at the group's head and, when the head holds the line, at its base. It never reads the compare's
# list of files, which holds at most 300 files (the entry of
# `packages/pi-legion/CHANGELOG.md#READY_UNREVIEWED_CHANGE` says so), so a large
# group could hide the file from it. A 404 is a file with no lines only where gh's last words are
# `gh: Not Found (HTTP 404)`, GitHub's answer for a path that the commit does not hold:
# .github/ci-probe does not exist before the pull request that adds it. GitHub answers 404 for a
# commit it does not hold as well, and gh's last words then name no missing file
# (`gh: No commit found for the ref <sha> (HTTP 404)`, read on 2026-12-06), so such a 404 says
# nothing of the file. Once the line is on main, every later group's head holds it and the base's
# read decides: a base counted there as holding no line would end a runner in a group that does
# not add the line. So any other 404 is a read the step cannot make, as below. The group adds the
# line when its head holds more lines that are exactly `# ci-probe: end-runner` than its base does,
# so a line already at the base, a line the group removes and the line in any other file end
# nothing; a head that holds none cannot hold more, so the base is read only when the head holds
# the line. Each read goes through gh-read.sh's gh_read, whose ladder makes three attempts: a read
# GitHub refuses at every attempt, a 404 with any other last words among them, ends nothing and
# leaves a warning that names the read, so a read fault never fails a merge group.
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
#   GH_TOKEN     the job's github.token, with `contents: read`: the two reads.
#   PROBE_BASE   the merge group's base commit (`github.event.merge_group.base_sha`).
#   PROBE_HEAD   the merge group's head commit (`github.event.merge_group.head_sha`).
#   PROBE_PROC   optional: the process tree it searches, /proc when unset. The step sets none; the
#                tests set a scratch tree of their stand-in processes, so the real listener of the
#                runner that runs them is never in its sight.
#   GITHUB_REPOSITORY, as Actions sets it.
# With GH_TOKEN, PROBE_BASE, PROBE_HEAD or GITHUB_REPOSITORY empty it reads nothing, sends nothing,
# names each one that is empty and fails.
#
# Exit status: none once it has sent the signal, since it waits until a signal ends it; 0 when the
# group does not add the line, and when GitHub refused a read at every attempt; 1 when an input is
# empty, when it found no listener or more than one, and when the signal could not be sent.
#
# Run from anywhere: GH_TOKEN=... PROBE_BASE=<sha> PROBE_HEAD=<sha> GITHUB_REPOSITORY=<owner>/<repo> \
#   .github/scripts/ci-probe-end-runner.sh
# Its tests are in ci-probe-end-runner.test.sh, which the test job runs.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

line='# ci-probe: end-runner'

empty=()
for input in GH_TOKEN PROBE_BASE PROBE_HEAD GITHUB_REPOSITORY; do
  [ -n "${!input:-}" ] || empty+=("$input")
done
if [ "${#empty[@]}" -gt 0 ]; then
  echo "::error::ci-probe-end-runner.sh found ${empty[*]} empty in its environment, so it reads nothing and ends no runner"
  exit 1
fi

# lines_at <sha> <which commit of the group>: prints how many lines of .github/ci-probe at that
# commit are exactly the probe line: 0 where gh's last words are `gh: Not Found (HTTP 404)`, a file
# with no lines (the header says why no other 404 is). Where GitHub refused the read at every
# attempt gh-read.sh made, a 404 with any other last words among them, it warns, naming the read
# and gh's last words, and fails. gh's words of every attempt reach the log.
lines_at() {
  local words answer status=0 last
  words=$(mktemp)
  answer=$(gh_read gh api -H 'Accept: application/vnd.github.raw' \
    "repos/$GITHUB_REPOSITORY/contents/.github/ci-probe?ref=$1" 2> "$words") || status=$?
  cat "$words" >&2
  last=$(tail -n 1 "$words")
  rm -f "$words"
  if [ "$status" -eq 0 ]; then
    grep -c -x -F -- "$line" <<<"$answer" || true
  elif [ "$last" = 'gh: Not Found (HTTP 404)' ]; then
    echo 0
  else
    echo "::warning::GitHub refused the read of .github/ci-probe at $2 $1 at every attempt gh-read.sh made (${last#::error::}), so this step cannot tell whether the group adds the probe line, and it ends no runner" >&2
    return 1
  fi
}

# The diff guard: the head's count of the line against the base's.
head_lines=$(lines_at "$PROBE_HEAD" "the group's head") || exit 0
if [ "$head_lines" -eq 0 ]; then
  echo "The group's head $PROBE_HEAD holds no line '$line' in .github/ci-probe, so the group does not add it: this runner goes on."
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

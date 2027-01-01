#!/usr/bin/env bash
# usage: inventory-priority.sh STEP_SHELL_PID SECONDS
#
# The step "Check test inventory beside Build and test" (ci.yaml and main-cache.yaml) runs this before
# its inventory, so that Build and test gets the runner's processors and disk first while it analyzes.
# In a pair of pull requests run at the same time (19648 and 19649), Build and test took 300 s beside the
# inventory at the same priority and 200 s beside it at the lowest priority; the inventory took 346 s and
# 240 s. This lowers the CPU and disk priority of the step's shell, which its inventory and the
# inventory's Bazel servers inherit. After SECONDS, while the step's shell still runs, it gives normal
# priority back to the threads it lowered: every thread of this user at nice 19 that was not at nice 19
# before it started, since the Bazel servers leave the step's process tree. It works on threads, not
# processes, because Linux keeps CPU and disk priority for each thread. So a long, busy Build and test
# holds the inventory back by SECONDS at most, the inventory's time limit keeps its meaning, and no
# process of Build and test changes. Only root can raise a priority again, so without sudo it changes
# nothing. It never fails the step.
set -uo pipefail
step=$1 seconds=$2
# Threads of this user at nice 19 before this helper lowers anything; it leaves them alone.
niced() { ps -L -u "$UID" -o lwp=,ni= | awk -v skip=" $* " '$2 == 19 && !index(skip, " " $1 " ") { print $1 }'; }
mapfile -t before < <(niced)
# The start time of a process, so that a later process with the step shell's PID does not pass for it.
started() {
  local stat fields
  { stat=$(< "/proc/$1/stat"); } 2> /dev/null || return 1
  read -r -a fields <<< "${stat##*) }"
  printf '%s\n' "${fields[19]}"
}
born=$(started "$step") || exit 0
alive() { [[ "$(started "$step")" == "$born" ]]; }
if ! sudo -n true 2> /dev/null || ! renice --priority 19 -p "$step" > /dev/null; then
  echo 'The test inventory keeps normal priority: it needs sudo to get normal priority back later.'
  exit 0
fi
ionice -c 2 -n 7 -p "$step" || echo '::warning::The test inventory could not lower its disk priority.'
(
  for ((waited = 0; waited < seconds; waited++)); do
    alive || exit 0
    sleep 1
  done
  # A thread can start from a lowered one while a pass runs, so each pass reads them again.
  for _ in 1 2 3; do
    mapfile -t lowered < <(niced "${before[@]}")
    (( ${#lowered[@]} > 0 )) || exit 0
    # Checked after the list is read, so that a step shell that ended meanwhile is seen. If it ends
    # after this check, the restore still touches only threads that this helper lowered.
    alive || exit 0
    # One sudo for the pass, and each thread on its own, so that a thread that has ended, or a failed
    # CPU change, does not stop the others.
    sudo -n bash -c 'for tid; do renice --priority 0 -p "$tid"; ionice -c 0 -p "$tid"; done' restore "${lowered[@]}"
  done
# The watcher holds none of the step's pipes, so the step's output ends when its shell does.
) < /dev/null > /dev/null 2>&1 &

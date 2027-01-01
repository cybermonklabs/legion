#!/usr/bin/env bash
# usage: inventory-priority.sh STEP_SHELL_PID SECONDS
#
# The step "Check test inventory beside Build and test" (ci.yaml and main-cache.yaml) runs this before
# its inventory, so that Build and test gets the runner's processors and disk first while it analyzes.
# In a pair of pull requests run at the same time (19648 and 19649), Build and test took 300 s beside the
# inventory at the same priority and 200 s beside it at the lowest priority; the inventory took 346 s and
# 240 s. This lowers the CPU and disk priority of the step's shell, which its inventory and the
# inventory's Bazel servers inherit. After SECONDS, while the step's shell still runs, it gives the
# threads it lowered the priority the shell had before. So a long, busy Build and test holds the
# inventory back by SECONDS at most, the inventory's time limit keeps its meaning, and no process of
# Build and test changes. Only root can raise a priority again, so without sudo it changes nothing.
# It never fails the step.
#
# The runner names each step in GITHUB_ACTION, and each process that the step starts keeps that
# environment, also the Bazel servers, which leave the step's process tree. The threads it lowered are
# the threads at nice 19 of the processes with the step's GITHUB_ACTION. A process started with a new
# environment has no GITHUB_ACTION and keeps the low priority until it ends. It works on threads, not
# processes, because Linux keeps CPU and disk priority for each thread.
set -uo pipefail
step=$1 seconds=$2
if [[ -z ${GITHUB_ACTION:-} ]]; then
  echo 'The test inventory keeps normal priority: GITHUB_ACTION does not name its step.'
  exit 0
fi
mark=GITHUB_ACTION=$GITHUB_ACTION
# The start time of a process, so that a later process with the step shell's PID does not pass for it.
started() {
  local stat fields
  { stat=$(< "/proc/$1/stat"); } 2> /dev/null || return 1
  read -r -a fields <<< "${stat##*) }"
  printf '%s\n' "${fields[19]}"
}
born=$(started "$step") || exit 0
alive() { [[ "$(started "$step")" == "$born" ]]; }
# The priority to give back: the step shell's before this helper lowers it.
nice=$(ps -o ni= -p "$step") || exit 0
nice=${nice//[[:space:]]/}
prior=$(ionice -p "$step") || prior=
disk=()
case $prior in
  none:*) disk=(-c 0) ;;
  best-effort:\ prio\ [0-7]) disk=(-c 2 -n "${prior##* }") ;;
  realtime:\ prio\ [0-7]) disk=(-c 1 -n "${prior##* }") ;;
esac
if [[ $nice == 19 ]]; then
  echo 'The test inventory keeps its priority: its step already runs at nice 19.'
  exit 0
fi
if ! sudo -n true 2> /dev/null || ! renice --priority 19 -p "$step" > /dev/null; then
  echo 'The test inventory keeps normal priority: it needs sudo to get normal priority back later.'
  exit 0
fi
# Idle or unknown disk priority stays as it is.
if (( ${#disk[@]} > 0 )); then
  ionice -c 2 -n 7 -p "$step" || echo '::warning::The test inventory could not lower its disk priority.'
fi
lowered_threads() {
  local pid pids=()
  # Each entry of /proc/<pid>/environ ends in a NUL, so -z matches whole entries only, also when a
  # value holds newlines.
  for pid in $(ps -u "$UID" -o pid=); do
    grep -zqxF -- "$mark" "/proc/$pid/environ" 2> /dev/null && pids+=("$pid")
  done
  (( ${#pids[@]} > 0 )) || return 0
  ps -L -o lwp=,ni= -p "$(IFS=,; echo "${pids[*]}")" | awk '$2 == 19 { print $1 }'
}
(
  for ((waited = 0; waited < seconds; waited++)); do
    alive || exit 0
    sleep 1
  done
  # A thread can start from a lowered one while a pass runs, so each pass reads them again.
  for _ in 1 2 3; do
    mapfile -t lowered < <(lowered_threads)
    (( ${#lowered[@]} > 0 )) || exit 0
    # Checked after the list is read, so that a step shell that ended meanwhile is seen. If it ends
    # after this check, the restore still touches only threads of the step that this helper lowered.
    alive || exit 0
    # One sudo for the pass, and each thread on its own, so that a thread that has ended, or a failed
    # CPU change, does not stop the others.
    sudo -n bash -c 'nice=$1 disk=$2; shift 2; for tid; do renice --priority "$nice" -p "$tid"; [[ -z $disk ]] || ionice $disk -p "$tid"; done' \
      restore "$nice" "${disk[*]}" "${lowered[@]}"
  done
# The watcher holds none of the step's pipes, so the step's output ends when its shell does.
) < /dev/null > /dev/null 2>&1 &

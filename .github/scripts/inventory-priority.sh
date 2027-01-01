#!/usr/bin/env bash
# usage: inventory-priority.sh STEP_SHELL_PID SECONDS
#
# The step "Check test inventory beside Build and test" (ci.yaml and main-cache.yaml) runs this before
# its inventory, so that Build and test gets the runner's processors and disk first while it analyzes.
# In a pair of pull requests run at the same time (19648 and 19649), Build and test took 300 s beside the
# inventory at the same priority and 200 s beside it at the lowest priority; the inventory took 346 s and
# 240 s. This lowers the CPU and disk priority of the step's shell, which its inventory and the
# inventory's Bazel servers inherit. After SECONDS it gives normal priority back to every process of this
# user, so a long, busy Build and test holds the inventory back by SECONDS at most and the inventory's time
# limit keeps its meaning; it ends without that when the step's shell ends first. Only root can raise a
# priority again, so without sudo it changes nothing. It never fails the step.
set -uo pipefail
step=$1 seconds=$2
if ! sudo -n true 2> /dev/null || ! renice --priority 19 -p "$step" > /dev/null; then
  echo 'The test inventory keeps normal priority: it needs sudo to get normal priority back later.'
  exit 0
fi
ionice -c 2 -n 7 -p "$step" || echo '::warning::The test inventory could not lower its disk priority.'
(
  for ((waited = 0; waited < seconds; waited++)); do
    kill -0 "$step" 2> /dev/null || exit 0
    sleep 1
  done
  sudo -n renice --priority 0 -u "$UID" > /dev/null && sudo -n ionice -c 0 -u "$UID" ||
    echo '::warning::The test inventory could not get normal priority back, so a busy Build and test can hold it past its time limit.'
) < /dev/null &

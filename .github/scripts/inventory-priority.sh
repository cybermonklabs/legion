#!/usr/bin/env bash
# usage: inventory-priority.sh STEP_SHELL_PID SECONDS
#
# The step "Check test inventory beside Build and test" (ci.yaml and main-cache.yaml) runs this before
# its inventory. It changes no priority: the inventory runs at the priority of its step, as before pull
# request 19757. With 19757, which lowered the step's CPU and disk priority for SECONDS, the inventory
# of pull request 19903 (about 840 selected tests) reached its 600 s limit in two runs in a row; before
# 19757 the same change took 226 s. The arguments stay, so the workflow's call does not change.
echo 'The test inventory keeps the priority of its step.'

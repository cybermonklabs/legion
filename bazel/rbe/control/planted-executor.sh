#!/usr/bin/env bash
# Prints where it runs and fails unless it runs on a BuildBuddy executor (no GitHub runner's
# /home/runner/work directory), so a pass proves the run was remote.
echo "host $(hostname), uid $(id -u), $(uname -m), image tools: $(command -v go jj bun node psql 2>&1 | tr '\n' ' ')"
if [ -d /home/runner/work ]; then
  echo "this ran on a GitHub runner"
  exit 1
fi
echo "this ran away from a GitHub runner"

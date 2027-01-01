#!/bin/bash
# launch.sh new|old <env sets> [runner options]: makes the scratch commit, pushes it and runs the program at it.
set -euo pipefail
cd /legion/scratch/tmp/pa-10507; which=$1 sets=$2; shift 2
if [ $which = new ]; then n=$(./scratch-commit.sh fdae3c2b2113f35a054d709fd5d4e136408b097a 'scratch: every order, new code' yes $(cat changed.txt)); else n=$(./scratch-commit.sh b19a5b59320e059c6d8b1e5fa7d34b991d301ff2 'scratch: every order, b19a5b59' yes); fi
echo $n > commit-$which
flock push.lock git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git push -f origin $n:refs/heads/legion/INFRA-10507.scratch-orders-$which 2>&1 | tail -2
exec ./orders-run.sh $n states-$which "$sets" "$@" > states-$which.out 2>&1

#!/bin/bash
# commit.sh <message> <paths>...
set -e
m=$1; shift
jj -R $LEGION_WORKSPACE commit -m "$m" "$@" 2>&1 | tail -2
h=$(jj -R $LEGION_WORKSPACE log -r @- --no-graph -T commit_id)
git -C $LEGION_WORKSPACE push -q -f origin $h:refs/heads/scratch-infra-10598-round1 2>&1 | tail -3
echo "saved $h"

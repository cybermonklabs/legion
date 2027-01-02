#!/usr/bin/env bash
set -euo pipefail
cd /legion/workspaces/cybermonklabs/legion/infra-10574.writes
jj squash -u 2>&1 | grep -iE "conflict|error" || true
jj bookmark set legion/INFRA-10574-writes-scratch-2 -r @- --allow-backwards >/dev/null 2>&1
jj git push --bookmark legion/INFRA-10574-writes-scratch-2 2>&1 | grep -iE "error|refus|reject|Move" || true
jj log -r @- --no-graph -T 'commit_id ++ " " ++ empty ++ "\n"'

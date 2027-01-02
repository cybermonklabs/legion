#!/usr/bin/env bash
# usage: served.sh <writes commit>: prints a commit on top of it in which the old decoder reads the four new addresses, for the base of the side-by-side run
set -euo pipefail; cd "$(dirname "$0")/../wsrc"; d=$(mktemp -d "$TMPDIR/served.XXXX"); git worktree add -q --detach "$d" "$1"
python3 -I - "$d/packages/envoy/internal/dispatch/app/modules.go" <<'PY'
import sys
p=sys.argv[1]; s=open(p).read()
def sub(a,b):
    global s
    assert s.count(a)==1,a
    s=s.replace(a,b)
sub('Build: projectCalls}','Build: projectCalls, Served: []string{"PUT /api/internal/projects/{key}/controller", "PUT /api/internal/projects/{key}/fence", "POST /api/internal/projects/{key}/outages"}}')
sub('Build: repositories}','Build: repositories, Served: []string{"GET /api/internal/repositories/{owner}/{repo}"}}')
open(p,'w').write(s)
PY
git -C "$d" commit -qam "scratch: the old decoder reads the new addresses, for a comparison"; git -C "$d" rev-parse HEAD; git worktree remove --force "$d"

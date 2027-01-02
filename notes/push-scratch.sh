#!/usr/bin/env bash
# push-scratch.sh <commit>:<scratch branch>...: pushes each and exits 0 only when origin names each commit
set -uo pipefail
export TMPDIR=/legion/scratch/tmp
cd /legion/scratch/tmp/et/ws/excerpts || exit 1
for pair in "$@"; do
  sha=${pair%%:*} branch=${pair#*:}
  for _ in 1 2 3 4; do
    git -c pack.threads=1 -c pack.windowMemory=32m push origin "$sha:refs/heads/$branch" 2>&1 | tail -2
    [ "$(git ls-remote origin "refs/heads/$branch" | cut -f1)" = "$sha" ] && continue 2
  done
  echo "$branch was not pushed"; exit 8
done

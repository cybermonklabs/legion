#!/usr/bin/env bash
# usage: snap.sh: pushes the working tree of pc/dsrc as one commit on top of its HEAD, without touching its index
set -euo pipefail; cd "$TMPDIR/pc/dsrc"; export GIT_INDEX_FILE=$TMPDIR/pc/dsrc-snap.index
cp "$(git rev-parse --absolute-git-dir)/index" "$GIT_INDEX_FILE"; git add -A; t=$(git write-tree)
c=$(git commit-tree "$t" -p HEAD -m "wip: the daemon and rank-readers call the three reads of a project (a snapshot of work in progress)

Legion-Role: implementer
Omp-Session: 01a2d4a7-34a8-77b9-b419-b535a6faf97e"); unset GIT_INDEX_FILE
git diff --shortstat HEAD "$c"; git push -q --force origin "$c:refs/heads/INFRA-10582/project-callers-build" 2>&1 | grep -v '^remote' || true
git ls-remote origin refs/heads/INFRA-10582/project-callers-build; date -u +%T

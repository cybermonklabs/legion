#!/usr/bin/env bash
# usage: notes.sh: pushes the scripts of build/ and the drafts of pr/ to INFRA-10582/project-builder-notes
set -euo pipefail; cd "$(dirname "$0")/.."; parent=$(git -C src ls-remote origin refs/heads/INFRA-10582/project-builder-notes | cut -f1)
d=$(mktemp -d "$TMPDIR/notes.XXXX"); mkdir "$d/cluster" "$d/pr"; cp build/*.sh build/*.cmd build/*.py build/*.md "$d/cluster/"; cp -r pr/* "$d/pr/"; rm "$d/pr/access.md" "$d/pr/state-comment.md" "$d/pr/state.md"
export GIT_DIR=$(git -C src rev-parse --absolute-git-dir) GIT_INDEX_FILE=$PWD/notes.index GIT_WORK_TREE=$d; rm -f "$GIT_INDEX_FILE"
(cd "$d"; git add --sparse -A -f .); t=$(git write-tree); git cat-file -e "$parent" 2>/dev/null || git fetch -q origin "$parent"
c=$(git commit-tree "$t" -p "$parent" -m "wip: notes of INFRA-10582's builder of the project calls: scripts for the build cluster and drafts of the pull requests

Legion-Role: implementer
Omp-Session: 01a2d4a7-34a8-77b9-b419-b535a6faf97e"); unset GIT_WORK_TREE GIT_INDEX_FILE
git push -q origin "$c:refs/heads/INFRA-10582/project-builder-notes" 2>&1 | grep -v '^remote' || true
rm -r "$d"; git ls-remote origin refs/heads/INFRA-10582/project-builder-notes

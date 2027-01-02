#!/usr/bin/env bash
# the scripts and drafts of this task, on a scratch branch of their own
set -euo pipefail
T="$TMPDIR/af60"; cd "$LEGION_WORKSPACE"; export GIT_INDEX_FILE="$T/index.notes"; trap 'rm -f "$GIT_INDEX_FILE"' EXIT
rm -f "$GIT_INDEX_FILE"; git read-tree --empty
for f in join7-commit bin/run-second.sh bin/join-with7.py bin/with-lock.sh bin/run-first.sh steps/repeat-key-leaving.txt bin/run-vets.sh bin/run-join-short.sh bin/node-edges.py bin/carry-g5b.py join/note.md bin/solve-g5.py bin/join-commit.sh bin/run-join.sh join-commit bin/run-surface.sh bin/run-more.sh bin/fail.py bin/notes.sh base last-commit control-commit carry-paths.txt deleted.txt body.md wip.txt steps/apply.py steps/evidence.md bin/save2.sh bin/carry.sh bin/control.sh bin/run-all.sh bin/names.sh bin/pr-names5.sh bin/getlog.py bin/replaced.sh bin/waitlog.py bin/stop-job.sh bin/run-control.sh bin/registry-surface.sh pr-commit.txt; do
  git update-index --add --cacheinfo "100644,$(git hash-object -w "$T/$f"),ask-forms/$f"; done
c=$(printf 'wip: notes and scripts of the task ask-forms (INFRA-10507)\n\nOmp-Session: 01a2d449-073a-732f-86fd-939d2c936588\nLegion-Role: implementer\n' | git commit-tree "$(git write-tree)")
git -c pack.threads=1 -c pack.windowMemory=16m push -q --force origin "$c:refs/heads/scratch/INFRA-10507-implementer-2-notes"; echo "notes $c"

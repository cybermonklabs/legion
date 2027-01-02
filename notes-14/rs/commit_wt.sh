#!/bin/bash
# usage: commit.sh <parent> <message file> <ref> [path...]  (paths default to the list)
set -euo pipefail
cd "$WT"
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_WORK_TREE=$PWD GIT_INDEX_FILE=$TMPDIR/rs/index.$$
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
parent=$1 msg=$2 ref=$3; shift 3
git read-tree "$parent"
if [ $# -gt 0 ]; then printf '%s\n' "$@"; else cat "$TMPDIR/rs/paths"; fi | git update-index --add --remove --stdin
c=$(git commit-tree "$(git write-tree)" -p "$parent" -F "$msg")
rm -f "$GIT_INDEX_FILE"
git diff-tree -r --stat "$parent" "$c"
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
bash $TMPDIR/rs/mini.sh "$c" "$parent" "$ref" "$(git ls-remote https://github.com/cybermonklabs/legion refs/heads/$ref | cut -f1)" > $TMPDIR/rs/push.out 2>&1; tail -2 $TMPDIR/rs/push.out
echo "$c"

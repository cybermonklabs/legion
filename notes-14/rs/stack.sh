#!/bin/bash
# usage: stack.sh <parent>   builds the commits A B C D from $TMPDIR/rs/stage, prints each
set -euo pipefail
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=$TMPDIR/rs/index.stack
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
parent=$1
git read-tree "$parent"
for x in A B C D; do
  root=$TMPDIR/rs/stage/$x
  (cd "$root" && find packages -type f) | while read -r p; do printf '100644 %s\t%s\n' "$(git hash-object -w "$root/$p")" "$p"; done | git update-index --add --index-info
  parent=$(git commit-tree "$(git write-tree)" -p "$parent" -F "$TMPDIR/rs/msg$x")
  echo "$parent"
done
rm -f "$GIT_INDEX_FILE"

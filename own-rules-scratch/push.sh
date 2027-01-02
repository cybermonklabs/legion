#!/usr/bin/env bash
# push.sh <branch> <parent> <message> <src>=<repo path>...   a src that is a directory is added whole
set -euo pipefail
G=/legion/repos/github.com/cybermonklabs/legion/.git
branch=$1 parent=$2 msg=$3; shift 3
export GIT_INDEX_FILE=$(mktemp -u "$TMPDIR/own-rules/idx.XXXXXX")
git --git-dir="$G" read-tree "$parent"
for pair in "$@"; do
  src=${pair%%=*} dst=${pair#*=}
  if [ -d "$src" ]; then
    (cd "$src" && find . -type f | sed 's#^\./##') | while read -r f; do
      mode=100644; [ -x "$src/$f" ] && mode=100755
      printf '%s %s\t%s\n' "$mode" "$(git --git-dir="$G" hash-object -w "$src/$f")" "$dst/$f"
    done | git --git-dir="$G" update-index --add --index-info
  elif [ "$src" = "-" ]; then
    git --git-dir="$G" update-index --force-remove "$dst"
  else
    mode=100644; [ -x "$src" ] && mode=100755
    printf '%s %s\t%s\n' "$mode" "$(git --git-dir="$G" hash-object -w "$src")" "$dst" | git --git-dir="$G" update-index --add --index-info
  fi
done
tree=$(git --git-dir="$G" write-tree)
rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
also=(); [ -n "${ALSO:-}" ] && also=(-p "$ALSO")
c=$(git --git-dir="$G" commit-tree "$tree" -p "$parent" "${also[@]}" -m "$msg")
git --git-dir="$G" push -q origin "$c:refs/heads/$branch" >&2
echo "$c"

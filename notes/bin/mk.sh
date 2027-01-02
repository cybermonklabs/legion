#!/usr/bin/env bash
# usage: mk.sh <base tree or commit> <edits.tsv or -> <message file> <parent>...   -> prints the commit
set -euo pipefail
unset GIT_DIR GIT_INDEX_FILE
G=/legion/repos/github.com/cybermonklabs/legion/.git; base=$1; edits=$2; msg=$3; shift 3
I=$(mktemp -d /legion/scratch/tmp/fd/idx.XXXX); export GIT_INDEX_FILE=$I/index
git --git-dir=$G read-tree "$base"
if [ "$edits" != - ]; then while IFS=$'\t' read -r p f; do
  if [ "$f" = - ]; then git --git-dir=$G update-index --force-remove "$p"; else m=$(git --git-dir=$G ls-files -s -- "$p" | cut -d' ' -f1); git --git-dir=$G update-index --add --cacheinfo "${m:-100644},$(git --git-dir=$G hash-object -w "$f"),$p"; fi
done < "$edits"; fi
T=$(git --git-dir=$G write-tree); rm -f "$I/index"; rmdir "$I"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
a=(); for p in "$@"; do a+=(-p "$p"); done
git --git-dir=$G commit-tree "$T" "${a[@]}" -F "$msg"

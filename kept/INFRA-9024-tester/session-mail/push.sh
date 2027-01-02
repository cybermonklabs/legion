#!/bin/bash
# usage: push.sh <parent commit> <message> <file>...   puts the files on the kept branch, leaves the working tree alone
set -eu
parent=$1 msg=$2; shift 2
files=(); for f in "$@"; do files+=("$(realpath "$f")"); done
cd "$TMPDIR/t9024rows/repo"
export GIT_INDEX_FILE=$(mktemp -u "$TMPDIR/t9024rows/idx.XXXX")
git read-tree "$parent"
for f in "${files[@]}"; do git update-index --add --cacheinfo "100644,$(git hash-object -w "$f"),kept/INFRA-9024-tester/session-mail/$(basename "$f")"; done
c=$(git commit-tree "$(git write-tree)" -p "$parent" -m "$msg"); rm -f "$GIT_INDEX_FILE"
git push -q origin "$c:refs/heads/legion/INFRA-9024-kept-20270102-tester"; echo "$c"

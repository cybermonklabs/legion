#!/usr/bin/env bash
# commit.sh <message file> <parent> <ref to keep>: the parent's tree with new/'s files over it, as one commit
set -euo pipefail
W=/legion/scratch/tmp/wr; msg=$1 parent=$2 keep=$3
cd /legion/scratch/tmp/et/ws/excerpts
idx=$(mktemp "$W/idx.XXXXXX"); rm -f "$idx"; trap 'rm -f "$idx"' EXIT; export GIT_INDEX_FILE=$idx
git read-tree "$parent"
put() { git update-index --add --cacheinfo "100644,$(git hash-object -w --no-filters "$W/new/$1"),$1"; }
while read -r f; do put "$f"; done < "$W/files.txt"
tree=$(git write-tree); name=$(jj --ignore-working-copy config get user.name) mail=$(jj --ignore-working-copy config get user.email)
c=$({ cat "$msg"; printf '\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n'; } | GIT_AUTHOR_NAME=$name GIT_AUTHOR_EMAIL=$mail GIT_COMMITTER_NAME=$name GIT_COMMITTER_EMAIL=$mail git commit-tree "$tree" -p "$parent")
git update-ref "refs/keep/$keep" "$c"; echo "$c"; git diff --stat "$parent" "$c"

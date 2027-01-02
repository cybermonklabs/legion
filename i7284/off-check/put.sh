#!/usr/bin/env bash
# put.sh <parent> <branch without scratch/> <directory with the files> <message>: a commit on the parent with the directory's files, pushed; no worktree is touched
set -eu
D=/legion/scratch/tmp/i7284-b-QjxmkX/tk P=$1 BR=$2 R=$3 M=$4; S=$(mktemp -d); export GIT_INDEX_FILE=$S/index
cd "$R"; git -C $D read-tree "$P"; find . -type f | sed 's,^\./,,' > "$S/paths"
sed "s,^,$R/," "$S/paths" | git -C $D hash-object -w --no-filters --stdin-paths > "$S/ids"
paste "$S/ids" "$S/paths" | sed 's/^/100644 /' | git -C $D update-index --add --index-info
A=$(git -C $D log -1 --format=%ae 00a9c23e66bcc845d21d42db0deee0ab4ed387b3)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL=$A GIT_COMMITTER_EMAIL=$A
c=$(printf '%s\n\nOmp-Session: 01a2c911-d30d-7e19-a2b4-43c91aae65ef\nLegion-Role: implementer\n' "$M" | git -C $D commit-tree "$(git -C $D write-tree)" -p "$P"); unset GIT_INDEX_FILE
git -C $D push -q origin "$c:refs/heads/scratch/$BR" 2>&1 | grep -v '^remote' || :
echo "put $c"; git -C $D ls-remote origin "refs/heads/scratch/$BR"; git -C $D diff --stat "$P" "$c" | tail -25

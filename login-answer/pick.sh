#!/usr/bin/env bash
# pick.sh NEWREF ONTO COMMIT: COMMIT's own change (against its first parent) as a commit on ONTO, refs/keep/NEWREF; prints conflicts and stops on them
set -uo pipefail; G="git -C /legion/scratch/tmp/impl/w-lossj"; A=$($G rev-parse "$2^{commit}") B=$($G rev-parse "$3^{commit}")
o=$($G merge-tree --write-tree --name-only --merge-base="$B^1" $A $B); r=$?; T=$(head -1 <<<"$o")
[ $r = 0 ] || { echo "CONFLICT tree $T"; sed 1d <<<"$o" | grep -v '^Auto-merging' | head -30; exit 1; }
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
C=$($G log -1 --format=%B $B | $G commit-tree $T -p $A); $G update-ref refs/keep/$1 $C; echo "$1 $C"; $G diff --shortstat $A $C

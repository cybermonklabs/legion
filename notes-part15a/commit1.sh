# commit1.sh NEWREF BASEREF WORKTREE MSGFILE FILE...: one commit on BASEREF with the named files as they stand in WORKTREE (a deleted file leaves)
set -euo pipefail; cd /legion/scratch/tmp/impl
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
n=$1 b=$2 w=$3 m=$4; shift 4; x=$(mktemp -u "$TMPDIR/ix.XXXX"); export GIT_INDEX_FILE=$x; git -C w-lossj read-tree "$b"
for f; do if [ -e "$w/$f" ]; then o=$(git -C w-lossj ls-tree "$b" -- "$f" | cut -d' ' -f1); printf '%s %s\t%s\n' "${o:-100644}" "$(git -C w-lossj hash-object -w --path="$f" "$PWD/$w/$f")" "$f"; else printf '0 %040d\t%s\n' 0 "$f"; fi; done | git -C w-lossj update-index --add --index-info
t=$(git -C w-lossj write-tree --missing-ok); rm -f "$x"; unset GIT_INDEX_FILE
c=$( (cat "$m"; printf '\n\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n') | git -C w-lossj commit-tree "$t" -p "$b"); git -C w-lossj update-ref "refs/keep/$n" "$c"; echo "$n $c"; git -C w-lossj diff --stat "$b" "$c" | cat

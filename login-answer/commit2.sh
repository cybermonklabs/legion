#!/usr/bin/env bash
# commit2.sh NEWREF BASEREF MSGFILE FILELIST: commit1.sh for w-login with one git process for all files instead of two for each
set -euo pipefail; cd /legion/scratch/tmp/impl
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
n=$1 b=$2 m=$3 l=$4; d=$(mktemp -d "$TMPDIR/c2.XXXX")
xargs -d '\n' git -C w-lossj ls-tree "$b" -- <"$l" >"$d/modes"
while read -r f; do if [ -e "w-login/$f" ]; then echo "$f"; fi; done <"$l" >"$d/there"
git -C w-login hash-object -w --stdin-paths <"$d/there" >"$d/blobs"
python3 -I - "$d" "$l" >"$d/index-info" <<'PY'
import sys
d,l=sys.argv[1:]
modes={r.split('\t',1)[1]:r.split(' ',1)[0] for r in open(d+'/modes').read().splitlines()}
blobs=dict(zip(open(d+'/there').read().splitlines(),open(d+'/blobs').read().split()))
for f in open(l).read().splitlines():
    print(f"{modes.get(f,'100644')} {blobs[f]}\t{f}" if f in blobs else f"0 {'0'*40}\t{f}")
PY
export GIT_INDEX_FILE="$d/ix"; git -C w-lossj read-tree "$b"; git -C w-lossj update-index --add --index-info <"$d/index-info"
t=$(git -C w-lossj write-tree --missing-ok); unset GIT_INDEX_FILE
c=$( (cat "$m"; printf '\n\nLegion-Role: implementer\nOmp-Session: 01a2b865-3517-7e94-9c3c-86325a5224dd\n') | git -C w-lossj commit-tree "$t" -p "$b"); git -C w-lossj update-ref "refs/keep/$n" "$c"; echo "$n $c"; git -C w-lossj diff --stat "$b" "$c" | cat
rm -f "$d/modes" "$d/there" "$d/blobs" "$d/index-info" "$d/ix"; rmdir "$d"

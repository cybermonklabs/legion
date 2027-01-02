#!/usr/bin/env bash
set -eu
cd /legion/scratch/tmp/i8524/repo2
git fetch -q --depth=1 origin +scratch/INFRA-8524-implementer:refs/scratch/impl
old=$(git rev-parse refs/scratch/impl)
export GIT_INDEX_FILE=$(mktemp -u /legion/scratch/tmp/i8524/idx.XXXX)
git read-tree "$old"
for f in i8524/STATE.md i8524/body.md i8524/body-b.md i8524/body-final.md i8524/ten.sh i8524/fails.py i8524/run.sh i8524/repeat.sh i8524/pick.sh i8524/real-merge.sh i8524/save.sh i8524/with-rights.txt fix7344/comment-10201.md; do
  [ -f "/legion/scratch/tmp/$f" ] && git update-index --add --cacheinfo "100644,$(git hash-object -w "/legion/scratch/tmp/$f"),$f"
done
t=$(git write-tree); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
[ "$t" = "$(git rev-parse "$old^{tree}")" ] && { echo "nothing new, $old"; exit 0; }
n=$(git commit-tree "$t" -p "$old" -m "scratch: the drafts and helpers of the daemon's part (INFRA-8524)

Legion-Role: implementer
Omp-Session: 01a2cfa5-5c04-77fb-ae87-dc136f374629")
git push -q origin "$n:refs/heads/scratch/INFRA-8524-implementer" 2>&1 | grep -v remote: || true
echo "pushed $n"; git ls-remote origin refs/heads/scratch/INFRA-8524-implementer

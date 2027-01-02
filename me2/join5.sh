# join5.sh: puts the repaired sources piece on a join of settings and OneProject's head; pushes nothing
# usage: join5.sh <join commit>
W=/legion/scratch/tmp/me2; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH; cd /legion/scratch/tmp/clones/me || exit 1
J=$1; S=$(cat $W/src.piece); F=packages/contracts/src/dispatch-settings.test.ts
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
git merge-tree --write-tree --name-only --merge-base=$S^ $J $S > $W/join5.tree 2>&1 || { echo "conflicts:"; grep -E 'CONFLICT|fatal' $W/join5.tree; exit 1; }
T=$(sed -n 1p $W/join5.tree); git show "$T:$F" > $W/join5.ts || exit 1
python3 -I - <<'P' || exit 1
import re
p='/legion/scratch/tmp/me2/join5.ts'; t=open(p).read()
t,n=re.subn(r'  "(?:PUT|DELETE) /api/v2/projects/\{key\}/sources/\{owner\}/\{repo\}":\s*"[^"\n]*",\n','',t); print('interim lines taken out:',n)
print('people lines:',t.count('/people/{email}":')); open(p,'w').write(t)
P
b=$(git hash-object -w $W/join5.ts); export GIT_INDEX_FILE=$W/join5.index; git read-tree $T && git update-index --cacheinfo 100644,$b,$F && T2=$(git write-tree --missing-ok) || exit 1; unset GIT_INDEX_FILE; rm -f $W/join5.index
N=$(git log -1 --format=%B $S | git commit-tree $T2 -p $J -F -) || exit 1; echo "sources $N on $J"; echo $N > $W/src.head; git diff --stat $J $N | tail -1

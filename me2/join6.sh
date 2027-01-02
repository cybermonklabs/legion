# join6.sh: puts the daemon-setting piece on a commit that is given (the sources piece); resolves the one known conflict; pushes nothing
# usage: join6.sh <commit>
L=/legion/scratch/tmp/git.lock; W=/legion/scratch/tmp/me2; unset GIT_INDEX_FILE GIT_NO_LAZY_FETCH; cd /legion/scratch/tmp/clones/me || exit 1
J=$1; S=e9875543b0501bf9eb3ce895b6415b197f282c79; F=packages/envoy-client/src/__tests__/dispatch-config-cli.test.ts
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
git merge-tree --write-tree --name-only --merge-base=$S^ $J $S > $W/join6.tree 2>&1
[ "$(grep -c '^CONFLICT' $W/join6.tree)" = 1 ] && grep -q "^CONFLICT.*dispatch-config-cli.test.ts" $W/join6.tree || { echo "other conflicts than the known one:"; grep -E 'CONFLICT|fatal' $W/join6.tree; exit 1; }
T=$(sed -n 1p $W/join6.tree); git show "$T:$F" > $W/cfg6.ts || exit 1
python3 -I - <<'P' || exit 1
import re
p='/legion/scratch/tmp/me2/cfg6.ts'; t=open(p).read(); R=r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n'
m=re.findall(R,t,re.S); assert len(m)==1
ours,theirs=m[0]; a='      if (request.method !== "GET" && refusal) {\n'; b='      if (refusal) {\n'
assert ours.startswith(a) and theirs.startswith(b) and 'const text =' in ours
t=re.sub(R,lambda _:b+ours[len(a):],t,count=1,flags=re.S); assert '<<<<' not in t and '>>>>' not in t; open(p,'w').write(t)
P
b=$(git hash-object -w $W/cfg6.ts); export GIT_INDEX_FILE=$W/join6.index; git read-tree $T && git update-index --cacheinfo 100644,$b,$F && T2=$(git write-tree --missing-ok) || exit 1; unset GIT_INDEX_FILE; rm -f $W/join6.index
N=$(git log -1 --format=%B $S | git commit-tree $T2 -p $J -F -) || exit 1; echo "daemon setting $N on $J"; echo $N > $W/ds.head; git diff --stat $J $N | tail -1

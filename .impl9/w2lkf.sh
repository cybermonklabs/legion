# w2lkf.sh: lays second-wave's entries for the key fill (refs/scratch/lkf) over w2g5.head; prints the commit
set -eu
cd /legion/scratch/tmp/impl9/clone; S=packages/envoy/internal/dispatch/store; C=$(cat ../w2g5.head); L=refs/scratch/lkf; O=../w2lkf; rm -rf $O; mkdir -p $O
git show $C:$S/row_security_classes.go > $O/classes.go
python3 -I - <<'PY'
import re
p='/legion/scratch/tmp/impl9/w2lkf/classes.go'; t=open(p).read()
for n in ('doc_conditional_edit_queue','embedding_window_states'):
    t,k=re.subn(r'(?m)^(\t"'+n+r'": .*)\},$', r'\1, Leaving: unusedTablesLeave},', t); assert k==1,n
open(p,'w').write(t)
PY
gofmt -l $O/classes.go
export GIT_INDEX_FILE=/legion/scratch/tmp/impl9/w2.index; rm -f $GIT_INDEX_FILE; git read-tree $C
git update-index --add --cacheinfo 100644,$(git hash-object -w $O/classes.go),$S/row_security_classes.go
D=docs/site/src/content/docs/dispatch/server/backfills.md
git show $C:$D | sed 's/The migration of `check_ins` records its own, and the worker records/The migration that makes `check_ins` and the ones with which tables leave the key fill record theirs, and the worker records/' > $O/backfills.md
git update-index --add --cacheinfo 100644,$(git hash-object -w $O/backfills.md),$D
for p in packages/envoy/.changes/unreleased/INFRA-10507-leave-key-fill-Changed-20270103-090000.yaml; do git update-index --add --cacheinfo 100644,$(git rev-parse $L:$p),$p; done
N=$(git write-tree); unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
c=$(git commit-tree $N -p $C -m "The change of second-wave that takes four tables out of the key fill, without its migration" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer"); echo $c > ../w2g5l.head; echo $c; git diff $C $c | grep '^[-+]' | cut -c1-260

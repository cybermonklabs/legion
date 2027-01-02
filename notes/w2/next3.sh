set -eu; unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; cd /legion/scratch/tmp/fd; P=packages/envoy/internal/dispatch/store; N=$(cat fin12); W=$(cat w2c2); K=w2/k; mkdir -p $K
sh() { git --git-dir=$G show "$1:$2"; }
sh $N packages/dispatch/e2e/reset.ts > $K/reset.ts; sh $N packages/envoy/internal/dispatch/mergebot/inactive_writes_test.go > $K/inactive_writes_test.go
for f in row_security_edges.go row_security_relationships.go row_security_classes.go table_statements.txt testdata/lock_form_migrations.txt; do sh $N $P/$f > $K/$(basename $f); done
for f in row_security_content.go row_security_migrations.go; do sh $W $P/$f > $K/$f; done
sh $W $P/migrations/20270103090004_key_fill_forgets_role_holder_marks.up.sql | sed 's/20270103090004/20270103090002/' > $K/marks.sql
sh $W packages/envoy/.changes/unreleased/INFRA-10507-second-wave-queues-Changed-20270102-032000.yaml > $K/fragment.yaml
python3 -I - <<'PY'
import re
d='/legion/scratch/tmp/fd/w2/k/'
def ed(f,fn):
    s=open(d+f).read(); t=fn(s); assert s!=t,f; open(d+f,'w').write(t)
def cut(pat):
    def g(s):
        t,k=re.subn(pat,'',s); assert k==1,(pat,k); return t
    return g
def one(a,b):
    def g(s):
        assert s.count(a)==1,(s.count(a),a[:60]); return s.replace(a,b)
    return g
ed('row_security_classes.go',cut(r'(?m)^\t"doc_conditional_edit_queue": .*\n'))
ed('table_statements.txt',cut(r'(?m)^doc_conditional_edit_queue .*\n'))
ed('row_security_content.go',one('\t"github_reader_proofs", "github_repository_generations"','\t"github_read_claims", "github_reader_proofs", "github_repository_generations"'))
ed('row_security_migrations.go',cut(r'(?m)^\t"github_read_claims": .*\n'))
ed('lock_form_migrations.txt',lambda s:s+'20270103090001_drop_doc_conditional_edit_queue.up.sql\n')
ed('fragment.yaml',one("Three more tables that no supported build uses are gone: `doc_conditional_edit_queue`, `merge_bot_tree_checks` and `github_read_claims`. The first points to `artifacts`.","One more table that no supported build uses is gone: `doc_conditional_edit_queue`. It points to `artifacts`."))
PY
gofmt -l $K/*.go; M=$P/migrations
{ printf 'packages/dispatch/e2e/reset.ts\t%s\npackages/envoy/internal/dispatch/mergebot/inactive_writes_test.go\t%s\n' $K/reset.ts $K/inactive_writes_test.go
  for f in row_security_edges.go row_security_relationships.go row_security_classes.go table_statements.txt row_security_content.go row_security_migrations.go; do printf '%s\t%s\n' $P/$f $K/$f; done
  printf '%s\t%s\n' $P/testdata/lock_form_migrations.txt $K/lock_form_migrations.txt $M/20270103090002_key_fill_forgets_role_holder_marks.up.sql $K/marks.sql packages/envoy/.changes/unreleased/INFRA-10507-second-wave-queues-Changed-20270102-032000.yaml $K/fragment.yaml
  printf '%s\t-\n' $M/20270103090002_drop_merge_bot_tree_checks.up.sql $M/20270103090003_drop_github_read_claims.up.sql $M/20270103090004_key_fill_forgets_role_holder_marks.up.sql; } > $K/edits.tsv
cat > $K/msg <<'M'
refactor(dispatch): drop the queue of conditional edits, and forget the key fill of the role holder marks (INFRA-10507)

No release since v71.1.0 uses doc_conditional_edit_queue. Its drop comes in two files: the first writes the function that
passes a document's keys on again without the queue and ends its key fill, and the second drops the table. The row of
project_role_holder_marks leaves key_fills, since no server of the release before walks that table.

merge_bot_tree_checks and github_read_claims are not part of this commit: another pull request of this issue drops them.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer
M
bash bin/mk.sh $W $K/edits.tsv $K/msg $N > w2c3; cat w2c3
git --git-dir=$G diff --stat $N $(cat w2c3) | cut -c1-120
git --git-dir=$G diff $N $(cat w2c3) -- packages docs | grep -nE '^[-+].*(merge_bot_tree_checks|github_read_claims|treeCheckMembersOf)' | head

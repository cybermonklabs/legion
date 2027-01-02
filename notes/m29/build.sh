set -eu; unset GIT_DIR GIT_INDEX_FILE
G=/legion/repos/github.com/cybermonklabs/legion/.git; D=/legion/scratch/tmp/fd; P=packages/envoy/internal/dispatch/store; cd $D
M=$(cat main29); F=$(cat fin11); T=$(head -1 m29/mt.out)
for f in migration_lock_forms_test.go migration_lock_forms_generator_test.go busy_tables.txt; do
  git --git-dir=$G diff --quiet $F $(cat lkc2) -- $P/$f && echo "equal before: $f" || echo "DIFFERS before: $f"
  git --git-dir=$G diff --quiet $(cat main27) $M -- $P/$f && echo "main left it: $f" || echo "main changed: $f"; done
git --git-dir=$G show $T:$P/README.md > m29/README.md; git --git-dir=$G show $T:$P/testdata/lock_form_migrations.txt > m29/lock_form_migrations.txt
git --git-dir=$G show $F:$P/row_security_classes.go > m29/theirs_classes.go
python3 -I - <<'PY'
import re
d='/legion/scratch/tmp/fd/m29/'
rd=lambda f:open(d+f).read()
def wr(f,s): open(d+f,'w').write(s)
def one(s,a,b):
    assert s.count(a)==1,(s.count(a),a[:80]); return s.replace(a,b)
s=rd('row_security_classes.go')
n=s.count('Parents: from{repositoryOf}'); s=s.replace('Parents: from{repositoryOf}','OfRepository: true')
gone=['project_role_holder_marks','repo_projects','merge_bot_runner_events','merge_bot_runner_events_parked','ci_loss_interior_scan','merge_bot_runner_event_failures','merge_bot_runner_event_positions']
for g in gone:
    s,k=re.subn(r'(?m)^\t"%s": .*\n'%g,'',s); assert k==1,(g,k)
wr('row_security_classes.go',s)
ent=lambda t:{m.group(1):m.group(0) for m in re.finditer(r'(?m)^\t"([a-z0-9_]+)": +\{Class: .*$',t)}
norm=lambda e:re.sub(r'": +','": ',e)
a=ent(s); b=ent(rd('theirs_classes.go'))
print('renamed',n,'entries',len(a),'ours before',len(b),'differ',sorted(k for k in a.keys()|b.keys() if norm(a.get(k,''))!=norm(b.get(k,''))))
e=rd('row_security_edges.go'); wr('row_security_edges.go',one(e,'var repositoryOf = rowOf("repo_projects", "p.repo = lower(t.repo)")\n\n',''))
t=rd('row_security_table.go'); th=rd('theirs_classes.go')
c=th[th.index('//\n// OfRepository says'):th.index('type RowSecurityTable struct {')]
t=one(t,'type RowSecurityTable struct {',c+'type RowSecurityTable struct {')
t,k=re.subn(r'(?m)^(\tParents +\[\]RowSecurityParent\n)(?=\tOwner )',r'\1\tOfRepository bool\n',t); assert k==1,k
wr('row_security_table.go',t)
r=rd('README.md')
r=one(r,"One that locks several never waits: behind `set local lock_timeout` it opens","One that locks several waits for none of them, except in the form for a busy table below: behind `set local lock_timeout` it opens")
r=one(r,"locks no other table that stays, since those tables are seldom free together.\n","locks no other table that stays, since those tables are seldom free together.\nA table that the migration drops does not count as busy.\n")
r=one(r,"It may drop tables that point to the busy one, because such a drop locks both.\n","Such a migration may also drop tables that point to the busy one, because that drop locks both.\n")
wr('README.md',r)
l=rd('lock_form_migrations.txt'); wr('lock_form_migrations.txt',one(l,'one of the two lock forms','one of the lock forms'))
PY
gofmt -w m29/row_security_table.go; gofmt -l m29/row_security_*.go m29/migration_locks_test.go lk/*.go
{ for f in README.md migration_locks_test.go row_security_classes.go row_security_edges.go row_security_table.go; do printf '%s\t%s\n' $P/$f m29/$f; done
  printf '%s\t%s\n' $P/testdata/lock_form_migrations.txt m29/lock_form_migrations.txt
  for f in migration_lock_forms_test.go migration_lock_forms_generator_test.go busy_tables.txt; do printf '%s\t%s\n' $P/$f lk/$f; done; } > m29/edits.tsv
cat > m29/msg <<'M'
Merge main into legion/INFRA-10507.floor-drops (INFRA-10507)

main split row_security_classes.go in three. The mark OfRepository goes to row_security_table.go, and repositoryOf leaves
row_security_edges.go. Both sides added migrations to migration_locks_test.go, and both stay.

The merge holds the repairs of the lock test from #22176 too: one read of the foreign keys, dropped tables by OID, and a
refusal of a lock that a migration gives back.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer
M
bash bin/mk.sh $T m29/edits.tsv m29/msg $F $M > fin12; cat fin12

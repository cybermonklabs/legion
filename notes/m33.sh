set -u; unset GIT_DIR GIT_INDEX_FILE; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m
G=/legion/repos/github.com/cybermonklabs/legion/.git; P=packages/envoy/internal/dispatch/store; cd /legion/scratch/tmp/fd; mkdir -p m33; F=$(cat fin17); A=$(cat lkc5); L=$(cat lfc3)
out=$(git --git-dir=$G merge-tree --write-tree --name-only --merge-base=$L $F $A) && echo "points and directory taken out" || { echo "$out" | tail -n +2; exit 1; }
T=$(echo "$out" | head -1); git --git-dir=$G show $T:$P/testdata/lock_form_migrations.txt > m33/list
python3 -I - <<'PY'
f='/legion/scratch/tmp/fd/m33/list'; L=open(f).read().rstrip('\n').split('\n'); new=['20270101142003_drop_project_role_holder_marks.up.sql','20270101142004_drop_repo_projects.up.sql','20270101142006_drop_unused_event_tables.up.sql']
assert not set(new)&set(L); i=max(k for k,l in enumerate(L) if l[:1]!='#' and l<new[0])+1; L[i:i]=new; open(f,'w').write('\n'.join(L)+'\n'); print('inserted after',L[i-1],'before',L[i+3])
PY
{ printf '%s\t%s\n' $P/testdata/lock_form_migrations.txt m33/list; for n in 20270101142003_drop_project_role_holder_marks 20270101142004_drop_repo_projects 20270101142006_drop_unused_event_tables; do printf '%s\t-\n' $P/testdata/lock_form_migrations.d/$n.up.sql; done; } > m33/edits.tsv
sed 's/^The lock test, its guide and its list of migrations are those of the two pull requests that come before this one. The three$/The lock test and its guide are those of the pull request that comes before this one. The three drops that lock a standing/; s/^drops that lock a standing table have an empty file each in lock_form_migrations.d\/.$/table have their lines in its list./' m32/msg > m33/msg; head -5 m33/msg
bash bin/mk.sh $T m33/edits.tsv m33/msg $(cat main32) 33b362e84df4e478638c95e94222bcbfc7fac130 > fin18.new; mv fin18.new fin18; N=$(cat fin18); echo "fin18 $N"
echo "== against 22176"; for f in migration_lock_forms_test.go migration_lock_forms_generator_test.go busy_tables.txt; do git --git-dir=$G diff --quiet $A $N -- $P/$f && echo "same $f"; done; git --git-dir=$G diff --quiet $(cat main32) $N -- $P/key_columns_reader_test.go .github/scripts && echo "reader and selector are main's"
git --git-dir=$G diff --stat $F $N | cat; git --git-dir=$G ls-tree -r --name-only $N $P/testdata | grep lock_form
land() { t=$(git --git-dir=$G merge-tree --write-tree $1 $2 | head -1); echo x | git --git-dir=$G -c user.name=x -c user.email=x@x commit-tree "$t" -p $1; }
M=$(cat main32); a=$(land $M $A); echo "20221 after 22176: $(git --git-dir=$G merge-tree --write-tree --name-only $a $N | grep -c CONFLICT) conflicts"; git --git-dir=$G diff --stat $a $(land $a $N) | tail -1

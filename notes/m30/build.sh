set -eu; unset GIT_DIR GIT_INDEX_FILE; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m
G=/legion/repos/github.com/cybermonklabs/legion/.git; D=/legion/scratch/tmp/fd; P=packages/envoy/internal/dispatch/store; cd $D
sed -i 's/retired_indexes_test.go.,lambda a,b:.*$/retired_indexes_test.go'"'"',lambda a,b:a.replace('"'"'"public.issues_rank_order", '"'"','"'"'"public.issues_rank_order", "public.events_repo_project", '"'"'))/' m30/solve.py
python3 -I m30/solve.py; grep -n 'var narrowIndexes' m30/out/retired_indexes_test.go
M=$(cat main30); F=$(cat fin12); T=$(cat m30/tree); L=$(cat lfc3)
for f in README.md key_fill_background.go retired_indexes_hooks_test.go retired_indexes_test.go row_security_classes.go; do printf '%s\t%s\n' $P/$f m30/out/$f; done > m30/edits.tsv
echo x > m30/msg0; M1=$(bash bin/mk.sh $T m30/edits.tsv m30/msg0 $M $F); echo "merge alone $M1"
T2=$(git --git-dir=$G merge-tree --write-tree --merge-base=dfa8592210b5a6c6290ce8181eedbfe28846d991 $M1 $L) || { echo "$T2"; exit 1; }
T2=$(echo "$T2" | head -1); git --git-dir=$G show $T2:$P/testdata/lock_form_migrations.txt | grep -vE '^(20270101142003_drop_project_role_holder_marks|20270101142004_drop_repo_projects|20270101142006_drop_unused_event_tables)\.up\.sql$' > m30/out/lock_form_migrations.txt
git --git-dir=$G show $T2:$P/testdata/lock_form_migrations.txt | diff - m30/out/lock_form_migrations.txt || true
: > m30/out/empty; { printf '%s\t%s\n' $P/testdata/lock_form_migrations.txt m30/out/lock_form_migrations.txt; for n in 20270101142003_drop_project_role_holder_marks 20270101142004_drop_repo_projects 20270101142006_drop_unused_event_tables; do printf '%s\t%s\n' $P/testdata/lock_form_migrations.d/$n.up.sql m30/out/empty; done; } > m30/edits2.tsv
cat > m30/msg <<'X'
Merge main into legion/INFRA-10507.floor-drops

The lock test, its guide and its list of migrations are those of the two pull requests that come before this one. The three
drops that lock a standing table have an empty file each in lock_form_migrations.d/.

The index events_repo_project stands in the list of retired indexes beside the two that main added.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer
X
bash bin/mk.sh $T2 m30/edits2.tsv m30/msg $M $F > fin14.new; mv fin14.new fin14; N=$(cat fin14); echo "fin14 $N"
git --git-dir=$G grep -nE '^(<<<<<<<|>>>>>>>) ' $N -- $P | head -3 || true
echo "== lock files against lfc3"; for f in migration_lock_forms_test.go migration_lock_forms_generator_test.go lock_form_list_test.go key_columns_reader_test.go README.md migration_locks_test.go; do git --git-dir=$G diff --stat $L $N -- $P/$f | tail -1; echo "  ^ $f"; done
echo "== our migrations"; git --git-dir=$G diff --stat $F $N -- $(git --git-dir=$G diff --name-only --diff-filter=A $M $F -- $P/migrations) | cat; git --git-dir=$G diff --stat $M $N | tail -60

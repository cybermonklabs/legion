#!/usr/bin/env bash
# usage: queue30.sh; part (7) on #21499's new head: the recorded statements, the lock list, push, fast checks (run p7a), then the store and the packages that use the queues (run p7b)
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"; cd $D/p7
P=packages/envoy/internal/dispatch/store; R=$(git --git-dir=$G rev-parse refs/impl7/rq_new); C8=$(cat c8)
bash corpus.sh $C8 || exit 1
git --git-dir=$G show $C8:$P/testdata/lock_form_migrations.txt > n/forms.txt; grep -q 20270103100002 n/forms.txt || echo 20270103100002_refs_forms_owed_key_holds_rule.up.sql >> n/forms.txt
printf '%s/testdata/classof_sent.tsv.zst\t%s\n%s/testdata/lock_form_migrations.txt\t%s\n' $P $D/p7/n/x.sent.zst $P $D/p7/n/forms.txt > n/edits9.tsv
bash $D/bin/mk.sh $C8 n/edits9.tsv msg $R > c9; C=$(cat c9); echo "commit $C"; git --git-dir=$G diff --stat=120 $R $C | sed -n '$p'
rm -f $D/p7a.{sum,out,log} $D/p7b.{sum,out,log}
there $C scratch/INFRA-10507-w2-old-queues
many p7a $C $E:go_vet_linux $E:go_vet_darwin //:gazelle_test //:changelog_fragments_test $E:squawk_migrations $E:edited_migrations $S:store_table_classes_test $S:store_one_source_test $S:store_generated_sql_test $E/scripts:card_questions_test $E/scripts:card_questions_launcher_test
echo "== p7a"; cut -c1-240 $D/p7a.sum
grep -aq 'go_vet_linux PASSED' $D/p7a.sum || exit 1
many p7b $C $S:store_test $E/internal/dispatch/refs:refs_test $E/internal/dispatch/docs:docs_test $E/internal/dispatch/asks:asks_test $E/cmd/dispatch-seed:dispatch-seed_test
echo "== p7b"; cut -c1-240 $D/p7b.sum

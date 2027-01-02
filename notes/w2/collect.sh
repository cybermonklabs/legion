unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; cd /legion/scratch/tmp/fd/w2/n
B=$(cat ../../fin11); L=$(sed -n 1p ../merged.txt); P=packages/envoy/internal/dispatch/store
for f in classof.go classof_test.go internal/sqlclass/class.go pool_fence_test.go testdata/classof_sent.tsv.zst sqlfunctions_generated.go table_statements.txt row_security_classes.go row_security_content.go; do mkdir -p $(dirname $f); [ -s $f ] || git --git-dir=$G show $L:$P/$f > $f; done
for f in content_surface_test.go row_security_content_test.go row_security_agreements.go row_security_migrations.go row_security_one_plan.go row_security_materialize_test.go row_security_generated_functions_test.go row_security_triggers_test.go row_security_relationships.go README.md testdata/lock_form_migrations.txt migration_locks_test.go; do [ -s $f ] || git --git-dir=$G show $B:$P/$f > $f; done
echo "== diff"; git --git-dir=$G diff -U0 $B $L -- $P/classof.go $P/sqlfunctions_generated.go $P/table_statements.txt $P/row_security_classes.go $P/row_security_content.go | grep -E '^[-+]' | cut -c1-260
echo "== here"; grep -rnE 'merge_bot_tree_checks|treeCheckMembersOf|github_read_claims|doc_conditional_edit_queue' . --include='*.go' --include='*.txt' --include='*.md' | cut -c1-260
echo "== elsewhere"; git --git-dir=$G grep -nE 'merge_bot_tree_checks|github_read_claims' $B -- packages/envoy/internal/dispatch packages/envoy/cmd/dispatch packages/dispatch/e2e docs/site .dispatch ':!*/migrations/*' | cut -d: -f2- | cut -c1-170 | grep -vE "store/row_sec|store/table_st"
echo "== end"

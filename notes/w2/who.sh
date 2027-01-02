unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; B=$(cat /legion/scratch/tmp/fd/fin11); P=packages/envoy/internal/dispatch/store
for t in merge_bot_tree_checks github_read_claims doc_conditional_edit_queue; do echo "== $t"; git --git-dir=$G grep -cE "$t" $B -- $P/migrations $P/testdata | cut -d: -f2- | sed "s#$P/##"; done
echo "== maintenance test"; git --git-dir=$G show $B:$P/check_maintenance_request_test.go | sed -n '285,345p'
echo "== relationshipRelations users"; git --git-dir=$G grep -nE 'relationshipRelations|relationshipTables' $B -- $P | cut -d: -f2- | cut -c1-170

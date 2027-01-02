unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; B=$(cat /legion/scratch/tmp/fd/fin11); P=packages/envoy/internal/dispatch/store; cd /legion/scratch/tmp/fd/w2/n
git --git-dir=$G show $B:$P/BUILD.bazel > BUILD.bazel; cp ../gen/row_security_stamp_comparison_test.go ../gen/drop_project_role_holder_marks_test.go .
git --git-dir=$G show $B:packages/envoy/internal/dispatch/mergebot/inactive_writes_test.go > inactive_writes_test.go
git --git-dir=$G show $B:packages/dispatch/e2e/reset.ts > reset.ts
grep -n 'drop_project_role\|row_security_direct_posts_migrations.go\|row_security_edit\|row_security_err\|row_security_f' BUILD.bazel
grep -n 'migrationBefore' ../gen/*.go | head -4
sed -n '215,224p' content_surface_test.go; sed -n '655,663p' row_security_content_test.go | cut -c1-200
echo "== queue in tests of the package that gen does not hold"; git --git-dir=$G grep -nE 'doc_conditional_edit_queue|project_role_holder_marks' $B -- packages/envoy packages/dispatch packages/contracts docs skills ':!*/migrations/*' ':!*CHANGELOG*' | cut -d: -f2- | cut -c1-200

cd $TMPDIR/rs; H=$(cat head6); args=()
E=//packages/envoy
for l in $E/internal/dispatch/doctext:doctext_test $E/internal/dispatch/doctext/doctexttest:doctexttest_test $E/internal/dispatch/pmdoc:pmdoc_test $E/internal/dispatch/docs:docs_test $E/internal/dispatch/api/core:core_test $E/cmd/dispatch:dispatch_settings_readers_test $E/cmd/dispatch:dispatch_production_build_test $E/cmd/dispatch:dispatch_issue_rls_previous_test $E/cmd/dispatch:dispatch_twobuild_previous_test $E/cmd/dispatch:dispatch_test; do args+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$H" "${args[@]}" --out $TMPDIR/rs/run3.log > run3.out 2>&1; echo "exit $?" >> run3.out; tail -5 run3.out

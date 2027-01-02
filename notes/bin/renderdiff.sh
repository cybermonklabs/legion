W=$1; O=/legion/scratch/tmp/fd/render; S=$W/packages/envoy/internal/dispatch/store; mkdir -p $O
(cd $W/packages/envoy && go test -c -tags testhooks -o $O/store.test ./internal/dispatch/store) || exit 1
C=$(mktemp -d $O/copy.XXXX); cp -r $S/. $C/
(cd $C && $O/store.test -test.run '^TestContentRowSecurityMigrationMatchesRegistry$' -update-content-row-security > $O/update.log 2>&1); tail -3 $O/update.log | cut -c1-300
diff -r $S/migrations $C/migrations > $O/diff.txt; grep -E '^(diff|Only)' $O/diff.txt | sed "s#$S/##; s#$C/##"; grep -cE '^[<>]' $O/diff.txt; echo "copy $C"

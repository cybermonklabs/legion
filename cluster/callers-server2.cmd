s=0
echo "== control: the read stands in no snapshot"
( cd packages/envoy; grep -rn "^var snapshotOptions\|snapshotOptions *=" internal/dispatch/store/*.go | head -2
sed -i 's/^func (p \*Pool) InSnapshot(ctx context.Context, read func(pgx.Tx) error) error {$/&\n\treturn p.InReadCommitted(ctx, read)\n}\n\nfunc (p *Pool) inSnapshotBefore(ctx context.Context, read func(pgx.Tx) error) error {/' internal/dispatch/store/snapshot.go
cat >> internal/dispatch/store/snapshot.go <<'GO'

// InReadCommitted is the control: each statement sees what is committed when it starts.
func (p *Pool) InReadCommitted(ctx context.Context, read func(pgx.Tx) error) error {
	tx, err := p.conn.BeginTx(ctx, BeginOptions{TxOptions: pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly}})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := read(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
GO
go test -tags testhooks ./internal/dispatch/api/tests/legion -count=1 -run '^TestTheAdmissionBlockIsReadFromOneSnapshot$' -v 2>&1 | grep -aE '^(ok|FAIL)|^ *--- |_test.go:[0-9]+: |vet|cannot|snapshot.go' | grep -v storetest | cut -c1-330 | head -12
git checkout -q internal/dispatch/store/snapshot.go )
echo "== the fourteen targets that an overloaded machine cut off"
T=//packages/envoy/internal/dispatch/api/tests
$BZ test --noshow_progress --keep_going --test_output=summary --local_test_jobs=4 $T/sight:sight_test $T/sight:access_cases_test $T/issues:issues_test $T/routes:answers_at_a_cut_1_test $T/routes:answers_at_a_cut_2_test $T/routes:caller_reads_1_test $T/routes:caller_reads_5_test $T/routes:caller_reads_6_test $T/routes:caller_reads_9_test $T/routes:caller_reads_10_test $T/routes:second_addresses_3_test >/work/out/tests.log 2>&1 || s=1
grep -E '^//|^Executed|^ERROR' /work/out/tests.log
find -L bazel-testlogs/packages/envoy/internal/dispatch/api/tests -name test.log 2>/dev/null | while read -r f; do grep -aqE '^--- FAIL' "$f" && { echo "== $f"; grep -aE '^ *--- FAIL|_test.go:[0-9]+: ' "$f" | grep -v storetest | grep -aA3 -- '--- FAIL' | cut -c1-400 | head -25; }; done
exit $s

s=0; go -C packages/daemon vet -tags e2e ./internal/daemon || s=1
DELIVERY_RANK_STEPS=c-rollback DELIVERY_RANK_EVIDENCE_DIR=/work/out/rank timeout 2400 bash scripts/e2e/delivery-rank.sh --rollback >/work/out/back.log 2>&1 || s=1
grep -aE '^   |^ok|^ *--- |^FAIL|_test.go:[0-9]+:' /work/out/back.log | cut -c1-420 | tail -90
exit $s

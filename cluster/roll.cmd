s=0
echo "== delivery-rank.sh --rollback"; DELIVERY_RANK_EVIDENCE_DIR=/work/out/rank timeout 3000 bash scripts/e2e/delivery-rank.sh --rollback >/work/out/rollback.log 2>&1; c=$?; [ $c = 0 ] || s=1; echo "exit $c"
tail -5 /work/out/rollback.log | cut -c1-300; grep -aE -A3 'legion rank-readers \(exit|^ *--- (PASS|FAIL)|^FAIL' /work/out/rollback.log | cut -c1-400 | head -80
exit $s

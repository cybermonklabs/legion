RE='^(TestABlockSeveralReadableDocumentsHeldNamesOneDocumentInEveryRead|TestAPlacementOnThePageIsLookedUpWithTheBlocksOfItsWholeList|TestAPlacementOnABlockTwoReadableDocumentsHeldNamesOneDocumentInEveryRead|TestAPlacementOnABlockSeveralDocumentsLeftNamesTheOldestRow)$'
for m in "$@"; do
  [ "$m" = none ] || git apply ctl-v103/$m.patch || { echo "CTL $m apply failed"; continue; }
  go -C packages/envoy test ./internal/dispatch/refs -run "$RE" -count=1 -timeout 25m -v > /tmp/$m.log 2>&1; x=$?
  echo "CTL $m exit=$x pass=$(grep -cE '^--- PASS' /tmp/$m.log) fail=$(grep -hE '^--- FAIL' /tmp/$m.log | sed -E 's/ \([0-9.]+s\)//;s/--- FAIL: //' | tr '\n' ' ')"
  grep -hE '^ +--- FAIL' /tmp/$m.log | sed -E 's/ \([0-9.]+s\)//;s/^ +--- FAIL: /CTLSUB '$m' /' | head -40
  grep -hE '_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' /tmp/$m.log | grep -vE 'storetest|names .* the order' | cut -c1-260 | sort | uniq -c | sort -rn | head -4
  [ "$m" = none ] || git apply -R ctl-v103/$m.patch
done
exit 0

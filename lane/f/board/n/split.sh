set +e; cd /legion/scratch/tmp/i10462
H=$(tail -1 f/board/n/live.head)
python3 tools/targets.py jr.git $H delivery conversations legion sight checks routes requests access > /tmp/tl.out
P=//packages/envoy/internal/dispatch/api/tests
S=f/board/n/live.small.txt
grep -E "go_vet|gazelle|changelog|casecap|dead-code|envoy_gofmt|check_go|cmd/dispatch:|dispatchwire:|apicode:|core:core|legionbench" $S | sort -u > f/board/n/la.txt
{ grep -E "^$P/(delivery|legion):" /tmp/tl.out; grep -E "^$P/sight:live_visibility_test$|^$P/checks:checks_test_shard" /tmp/tl.out; } | sort -u > f/board/n/lb.txt
{ grep -E "^//docs/|^//packages/(contracts|dispatch):" $S | grep -v check_go; grep -E "^$P/conversations:" /tmp/tl.out; } | sort -u > f/board/n/lc.txt
wc -l f/board/n/l[abc].txt; sort f/board/n/l[abc].txt > /tmp/u.txt; grep -vxFf /tmp/u.txt $S

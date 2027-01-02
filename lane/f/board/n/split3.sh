set +e; cd /legion/scratch/tmp/i10462
H=$(tail -1 f/board/n/p3.head); D=//packages/envoy/internal/dispatch; P=$D/api/tests
python3 tools/targets.py jr.git $H delivery conversations legion sight checks routes requests access issues projects writes rest > /tmp/tp.out
for f in "legion" "issues" ; do :; done
{ grep -v legionbench f/board/n/la.txt; echo $D/apirefusal:apirefusal_test; echo $D/routes:routes_test; echo $D/telemetry:telemetry_test; echo $D/sidebyside/comparison:comparison_test; } | sort -u > f/board/n/pa.txt
{ grep -E "^$P/(delivery|legion|requests):" /tmp/tp.out; grep -E "^$P/sight:live_visibility_test$|^$P/issues:no_database_test$" /tmp/tp.out; } | sort -u > f/board/n/pb.txt
{ cat f/board/n/lc.txt; echo $D/legion:legion_test; echo $D/legion:legion_untagged_test; } | sort -u > f/board/n/pc.txt
{ grep -E "^$P/(routes|issues|projects|writes|access|checks|rest):" /tmp/tp.out; } | sort -u > f/board/n/pd.txt
{ grep -E "^$P/sight:" /tmp/tp.out; grep -E "cmd/dispatch:dispatch_test|cmd/dispatch-seed:dispatch-seed_test" f/board/n/p3.small.txt; } | sort -u > f/board/n/pe.txt
wc -l f/board/n/p[a-e].txt

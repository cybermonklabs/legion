cd packages/envoy; T=TestTheNextVersionRestoresALostEdgeOfABlockItKeeps
go test -tags testhooks ./internal/dispatch/refs -run "^$T\$" -count=1 -v 2>&1 | grep -E '^(---|ok|FAIL|PASS|\s+refs_forms)' ; echo "== as it is: exit ${PIPESTATUS[0]}"
python3 - <<'P'
p='internal/dispatch/refs/block_nodes.go'; t=open(p).read(); a='if already && slices.Equal(link.toTypes, pair.toTypes) {'; assert t.count(a)==1
open(p,'w').write(t.replace(a,'if already && slices.Equal(link.toTypes, pair.toTypes) || !already && !b.firstIndexing {'))
P
go test -tags testhooks ./internal/dispatch/refs -run "^$T\$" -count=1 -v 2>&1 | grep -E '^(---|ok|FAIL|PASS|\s+refs_forms)|\.go:[0-9]+' ; echo "== control, no new edge for an indexed block: exit ${PIPESTATUS[0]}"
go vet -tags testhooks ./internal/dispatch/refs; echo "== vet: exit $?"

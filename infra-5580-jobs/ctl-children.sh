set +e
cd packages/daemon || exit 2
f=internal/dispatch/client.go
python3 - "$f" <<'PY'
import sys
p = sys.argv[1]
t = open(p).read()
old_reads = 'path, err := c.readIssue(ctx, key, childrenReads[:], issueChildrenFallback, &response)'
old_nil = 'if response.Children == nil {'
assert old_reads in t and old_nil in t, "planted fault: anchor not found"
t = t.replace(old_reads, 'path, err := c.readIssue(ctx, key, issueReads[:], issueChildrenFallback, &response)')
t = t.replace(old_nil, 'if response.Children == nil {\n\t\treturn nil, nil\n\t}\n\tif false {', 1)
open(p, 'w').write(t)
PY
echo "=== CTL children-row: $(git diff --stat | tail -1)"
git diff | grep -E '^[-+][^-+]'
go test -count=1 -v -timeout 40m ./internal/daemon -run '^TestAChildFiledAfterTheBootHoldsItsRootsClose$' 2>&1 |
	grep -E -- '^(=== RUN|--- (PASS|FAIL|SKIP)|PASS$|FAIL|ok |panic:)|_test\.go:[0-9]+:' | tail -40
echo "=== CTL-EXIT children-row ${PIPESTATUS[0]}"
git checkout -q -- "$f"
echo "=== CTL-RESTORED $(git status --short | wc -l)"

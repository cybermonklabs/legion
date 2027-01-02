set -u
cd packages/envoy; env | grep -c 'DATABASE_URL\|PG_DSN'
go test -count=1 -tags testhooks ./internal/dispatch/docs -run 'Suggest|Accept|Reject|ShortRow|Marks' 2>&1 | grep -v '^=== \|^--- PASS\|^    --- PASS' | cut -c1-900 | tail -150

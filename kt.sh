export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$BROKER_TEST_DATABASE_URL}"
t() { echo "KT $*"; go -C packages/envoy test -tags testhooks -count=1 -timeout 20m "$@" 2>&1 | grep -E '^\s*--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+: ' | grep -vE 'level=|storetest:' | grep -E 'FAIL|ok|panic|want' | cut -c1-300 | head -30; }
echo "KT at $(git rev-parse HEAD)"
go -C packages/envoy vet -tags testhooks ./internal/dispatch/itemblocks ./internal/dispatch/refs ./internal/dispatch/api/conversations && echo "KT vet ok"
t ./internal/dispatch/itemblocks
t ./internal/dispatch/api/tests/documents -run Block
t ./internal/dispatch/docs -run 'ACopied|TheCopy|MovedBlock|MovedPost'
t ./internal/dispatch/api/tests/conversations -run 'Block|Window|Quote'
t ./internal/dispatch/refs
true

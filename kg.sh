export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$BROKER_TEST_DATABASE_URL}"
t() { go -C packages/envoy test -tags testhooks "./internal/dispatch/$1" -run "^($2)\$" -count=$3 2>&1 | grep -E '^\s*--- |^(ok|FAIL|panic)|passed over|passes over|gave up' | grep -v level= | cut -c1-260; }
L=TestTheLinksSetOnPurposeAreReadWithoutPassingOverAMention
echo "KG head"; t refs $L 6
t api/tests/documents 'TestAKeptDocumentNeverHoldsAFailedEdit|TestACommentKeepsTheBlocksItWasStoredWith' 2
t itemblocks TestPlaceFindsTheBlocksABodyWasStoredWith 1; t refs TestATextThatNoIndexReadIsOwedItsBlocks 1
git fetch -q --depth 1 https://github.com/cybermonklabs/legion 18b283ff099cdb06a54104cfc7af10721701e17c && git checkout -qf FETCH_HEAD && echo "KG main $(git rev-parse HEAD)" && t refs $L 6
true

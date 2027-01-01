set -o pipefail; cd packages/envoy; code=0
T="./internal/dispatch/github ./internal/dispatch/api/tests/github ./internal/dispatch/githubapp"
echo "MUTATION none"; go vet -tags testhooks $T ./internal/dispatch/api/... ./internal/dispatch/duty && go test -tags testhooks -count=1 -timeout 20m $T ./internal/dispatch/duty 2>&1 | grep -v '^{\|level=\|storetest: ' | tail -80; [ ${PIPESTATUS[0]} = 0 ] || code=1
cd ../..; for m in no-deletion no-id-at-the-last-check unreadable-overwrites-the-id another-id-does-not-end-the-evidence another-id-stands the-name-keeps-the-old-id claim-before-generation id-less-recheck id-less-file; do
echo "MUTATION $m"; git checkout -q -- packages/envoy/internal; echo "$MUTATE" | base64 -d > /tmp/mutate.py; python3 -I /tmp/mutate.py $m || { code=1; continue; }
(cd packages/envoy; go test -tags testhooks -count=1 -timeout 10m -run 'NameBefore|ANameThatPasses|TookOver|AskGitHubAgain|LearnsItsRepository|WithoutTheRepositorysID|Snippet' $T 2>&1 | grep -e '^ *--- FAIL' -e '^ok' -e '^FAIL' | sort -u | head -14)
done; exit $code

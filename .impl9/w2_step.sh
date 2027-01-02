# the deletions, in a worktree of their own: build, vet, generated files, the tests of the registry
set -u
git fetch --quiet --depth 1 --no-tags https://github.com/cybermonklabs/legion.git scratch/INFRA-10507-w2-writes || exit 1
W=/work/tmp/w2; [ -d $W ] && { git -C $W checkout --quiet --force FETCH_HEAD 2>/dev/null || git -C $W checkout --quiet --force $(git rev-parse FETCH_HEAD); git -C $W clean -fdq; } || git worktree add --quiet --detach $W $(git rev-parse FETCH_HEAD)
cd $W/packages/envoy; echo "W2 $(git rev-parse HEAD)"
go generate ./internal/dispatch/store 2>&1 | tail -3
echo "== w2 build"; go build ./... 2>&1 | head -60
echo "== w2 vet"; go vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch/... 2>&1 | grep -v '^# ' | head -60
echo "== w2 registry"; go test -tags testhooks ./internal/dispatch/store -run '^TestContentRowSecurityMigrationMatchesRegistry$|^TestEveryTableStatesWhatItHolds$' -update-content-row-security 2>&1 | tail -30
git add -A; git status --short | head -40
git diff --cached | gzip -9 | base64 -w 200 | sed 's/^/W2P@TCH /'

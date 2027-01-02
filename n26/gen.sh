set -u; BASE=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882
R=$PWD; O=$(mktemp -d) && [ -w "$O" ] || { echo "no directory for the output"; exit 9; }; echo "output in $O"
run() { n=$1; shift; echo "##### $n"; ( "$@" ) >$O/$n.log 2>&1; rc=$?; echo "$n exit $rc"; [ $rc = 0 ] || tail -60 $O/$n.log; }
in_dir() { cd "$R/$1" || exit 97; shift; "$@"; }
run install /work/bin/rt-npm-cache bun install --frozen-lockfile
run gen-go in_dir packages/contracts bun run gen:go
run openapi in_dir packages/envoy go run ./cmd/dispatch openapi
run openapi-hooks in_dir packages/envoy go run -tags testhooks ./cmd/dispatch openapi
run gen-api in_dir packages/contracts bun run gen:api
run sqlfunctions in_dir packages/envoy go generate ./internal/dispatch/store
run surface in_dir packages/envoy-client env UPDATE_COMMAND_SURFACE=1 bun test --timeout 45000 src/__tests__/dispatch-command-surface.test.ts
git add -A . && git diff --cached --binary > $O/gen.patch; echo "generated files that differ:"; git diff --cached --stat | tail -20; head -c 20000 $O/gen.patch
run contracts-build in_dir packages/dispatch bun run build:contracts
T=src/__tests__
run bun-client in_dir packages/envoy-client bun test --timeout 60000 src
run bun-contracts in_dir packages/contracts bun test --timeout 60000 src
run bun-codex in_dir packages/claude-envoy bun test tests/codex-dispatch-tool.test.ts
run bun-web in_dir packages/dispatch bun run test:web web/src/features/settings web/src/features/issue/IssueComponentsLine.test.tsx web/src/features/issue-page/shared-controls.options.test.tsx web/src/features/issue-page/shared-controls.tooltips.test.tsx web/src/__tests__/client.test.ts web/src/__tests__/event-feed.test.ts web/src/features/issue-page/IssueMargin.test.tsx web/src/features/issue-page/shared-writes.test.ts web/src/features/project/ProjectPage.test.tsx
for p in contracts envoy-client claude-envoy pi-envoy dispatch; do run types-$p in_dir packages/$p bun run typecheck; done
run biome bunx biome check --diagnostic-level=warn --max-diagnostics=none $(git diff --no-renames --name-only --diff-filter=d "$BASE" HEAD -- '*.ts' '*.tsx' '*.json' ':!*schemas*')
run vet-plain in_dir packages/envoy go vet ./internal/dispatch/... ./internal/githubtest/... ./cmd/dispatch/
run vet-hooks in_dir packages/envoy go vet -tags testhooks ./internal/dispatch/... ./cmd/dispatch/
run vet-twobuild in_dir packages/envoy go vet -tags twobuild ./cmd/dispatch/
run vet-multi in_dir packages/envoy go vet -tags multiprocess,testhooks ./cmd/dispatch/
echo "##### done"

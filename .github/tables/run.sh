set -euo pipefail
pin() { grep -o '"micromark-extension-gfm-table@[0-9.]*"' bun.lock | sort | uniq -c; }
both() {
  pin; (cd packages/proof-editor && bun test tests/parser-patches-cost.test.ts -t 'gfm-table' 2>&1 | grep -v '^ *[0-9]* |' | tail -14) || true
  bun .github/tables/headless.ts 4000
}
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
echo "== form and types"
bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/proof-editor/tests/parser-patches-cost.test.ts packages/dispatch/package.json 2>&1 | tail -30 || true
(cd packages/proof-editor && bun run typecheck 2>&1 | tail -12) || true
echo "== with the change"; both
git show HEAD~2:bun.lock > bun.lock; git show HEAD~2:packages/dispatch/package.json > packages/dispatch/package.json
bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1
echo "== main"; both
S=$(mktemp -d); cp .github/tables/compare.ts "$S/"
for v in old new; do [ $v = old ] && n=2.1.1 || n=2.1.2; mkdir "$S/$v"; printf '{"name":"t-%s","private":true,"dependencies":{"remark-parse":"11.0.0","remark-gfm":"4.0.1","unified":"11.0.5","micromark-extension-gfm-table":"%s"},"overrides":{"micromark-extension-gfm-table":"%s"}}' $v $n $n > "$S/$v/package.json"; (cd "$S/$v" && bun install --ignore-scripts 2>&1 | tail -1); done
echo "== events and trees of both packages"
for seed in 1 2 3 4; do (cd "$S" && bun compare.ts $seed 5000) & done; wait
echo "== done"

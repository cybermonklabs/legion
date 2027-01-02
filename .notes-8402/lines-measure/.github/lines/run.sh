set -euo pipefail
new=$PWD; old=$RUNNER_TEMP/main; git worktree add -q "$old" HEAD~2; cp -r .github/lines "$RUNNER_TEMP/lines"; X=$RUNNER_TEMP/lines
for d in "$new" "$old"; do (cd "$d" && bun install --frozen-lockfile 2>&1 | tail -1; ls -d node_modules/.bun/micromark@*; grep -c "splice" node_modules/.bun/micromark@*/node_modules/micromark/lib/initialize/text.js || true); done
cp packages/proof-editor/tests/{parser-patches-cost,heavy-bodies}.test.ts "$old/packages/proof-editor/tests/"
echo "== form and types"; bunx biome check --diagnostic-level=warn --max-diagnostics=none packages/proof-editor/tests/parser-patches-cost.test.ts package.json 2>&1 | tail -20 || true
(cd packages/proof-editor && bun run typecheck 2>&1 | tail -8) || true
for d in "$new" "$old"; do echo "== $d"; (cd "$d/packages/proof-editor" && bun test tests/parser-patches-cost.test.ts tests/patched-dependencies.test.ts 2>&1 | grep "\[moves\]\|(pass)\|(fail)\|ratio\|unit" | cut -c1-200) || true; done
(cd "$old/packages/proof-editor" && bun test tests/heavy-bodies.test.ts -t "signs that close nothing" 2>&1 | grep "(fail)\|(pass)\|cost\|bound\|times" | cut -c1-240) || true
(cd packages/proof-editor && bun test tests/heavy-bodies.test.ts 2>&1 | grep "(fail)\|^ *[0-9]* pass\|^ *[0-9]* fail" | cut -c1-200) || true
echo "== output and time"; node --version
for d in "$new" "$old"; do echo "-- $d"; node "$X/micromark.mjs" "$d" hash; (cd "$d" && bun "$X/headless.ts" "$d"); node "$X/micromark.mjs" "$d" time; done
echo "== control: the result not put back"
files=$(find "$new/node_modules" "$new/packages/proof-editor/node_modules" \( -path "*micromark-core-commonmark/*lib/attention.js" -o -path "*micromark-extension-gfm-strikethrough/*lib/syntax.js" \) 2>/dev/null)
sed -i 's/^\( *\)for (const event of resolved) events.push(event);\{0,1\}$/\1return resolved/; s/^ *events\.length = 0;\{0,1\}$//' $files; echo "faulty files: $(grep -l "return resolved" $files | wc -l) of $(echo "$files" | wc -l)"
(cd "$new/packages/proof-editor" && bun test tests/parser-patches-cost.test.ts -t "keeps every mark" 2>&1 | grep "(pass)\|(fail)\|^[-+] " | cut -c1-200) || true
echo "== done"

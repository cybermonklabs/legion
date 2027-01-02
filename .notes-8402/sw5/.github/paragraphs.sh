set -euo pipefail
root=$PWD; S=$root/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json
sed -i 's/minify: true/minify: false/' packages/proof-editor/scripts/build-engine-bundle.ts
build() { bun install --frozen-lockfile --ignore-scripts 2>&1 | tail -1; (cd packages/proof-editor && bun scripts/build-engine-bundle.ts --out "$RUNNER_TEMP/$1.js"); }
build after
git checkout -q "$BEFORE" -- package.json bun.lock patches packages/dispatch/package.json; build before
node --version; lscpu | grep "Model name"
for version in before after; do echo "== $version"; node --no-turbofan --max-old-space-size=4096 .github/paragraphs.mjs "$RUNNER_TEMP/$version.js" "$S" times; done
for version in before after; do echo "== $version, profile"; node --no-turbofan --max-old-space-size=4096 .github/paragraphs.mjs "$RUNNER_TEMP/$version.js" "$S" profile; done

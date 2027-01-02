cd $LEGION_WORKSPACE; G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"
$G diff --name-only --diff-filter=d $(cat $TMPDIR/ow/main24) $(cat $TMPDIR/ow/head25) | grep -E "\.(ts|tsx|js|jsx|mjs|cjs|json|jsonc|css|html)$" > $TMPDIR/ow/biome26.files
split -l 120 $TMPDIR/ow/biome26.files $TMPDIR/ow/biome26.part.
for p in $TMPDIR/ow/biome26.part.*; do xargs node_modules/.bin/biome check --no-errors-on-unmatched --diagnostic-level=warn --max-diagnostics=40 < $p 2>&1 | tail -25; echo "exit ${PIPESTATUS[0]}"; done; rm $TMPDIR/ow/biome26.part.*

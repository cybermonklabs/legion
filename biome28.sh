cd $LEGION_WORKSPACE; G="git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"
$G diff --name-only --diff-filter=d $(cat $TMPDIR/ow/main28) $(cat $TMPDIR/ow/head28) | grep -E "\.(ts|tsx|js|jsx|mjs|cjs|json|jsonc|css|html)$" > $TMPDIR/ow/biome28.files; wc -l < $TMPDIR/ow/biome28.files
xargs node_modules/.bin/biome check --no-errors-on-unmatched --skip=plugin --max-diagnostics=40 < $TMPDIR/ow/biome28.files 2>&1 | tail -30; echo "exit ${PIPESTATUS[0]}"

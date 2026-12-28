const assert = require('node:assert/strict');
const fs = require('node:fs');
const { execFileSync } = require('node:child_process');
const ts = require(process.env.BUN_TIMEOUT_TYPESCRIPT);

const base = process.argv[2];
function functionTokens(text, path, name) {
  const file = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true);
  assert.equal(file.parseDiagnostics.length, 0, path);
  const declarations = file.statements.filter(node => ts.isFunctionDeclaration(node) && node.name?.text === name);
  assert.equal(declarations.length, 1, `${path}: ${name}`);
  const tokens = [];
  function visit(node) {
    const children = node.getChildren(file);
    if (children.length) children.forEach(visit);
    else if (node.getWidth(file)) tokens.push([node.kind, node.getText(file)]);
  }
  visit(declarations[0]);
  return tokens;
}
for (const [name, before, after] of [
  ['hostToolsBin', 'packages/test-fixtures/src/host-tools.ts', 'packages/test-fixtures/src/host-tools-bin.ts'],
  ['untilTrue', 'scripts/e2e/lib/row-waits.ts', 'scripts/e2e/lib/until-true.ts'],
]) {
  const original = execFileSync('git', ['show', `${base}:${before}`], { encoding: 'utf8' });
  const moved = fs.readFileSync(after, 'utf8');
  const want = functionTokens(original, before, name);
  const got = functionTokens(moved, after, name);
  assert.deepEqual(got, want);
  const mutated = got.map(([kind, text], i) => i === 2 ? [kind, text + '-changed'] : [kind, text]);
  assert.notDeepEqual(mutated, want, `${name} changed-token control`);
  console.log(`${name}: all ${got.length} tokens identical`);
}

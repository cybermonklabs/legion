const assert = require('node:assert/strict');
const fs = require('node:fs');
const { execFileSync } = require('node:child_process');
const { Script } = require('node:vm');
const ts = require(process.env.BUN_TIMEOUT_TYPESCRIPT);
const [base, path] = process.argv.slice(2);
const before = execFileSync('git', ['show', `${base}:${path}`], { encoding: 'utf8' });
const after = fs.readFileSync(path, 'utf8');

function normalized(text) {
  new Script(text, { filename: path });
  const file = ts.createSourceFile(path, text, ts.ScriptTarget.Latest, true, ts.ScriptKind.JS);
  assert.equal(file.parseDiagnostics.length, 0, 'TypeScript syntax errors');
  function shape(node) {
    if (ts.isParenthesizedExpression(node)) return shape(node.expression);
    const children = [];
    ts.forEachChild(node, child => { children.push(shape(child)); });
    return [node.kind, children.length ? children : node.getText(file)];
  }
  const tokens = [];
  function collectTokens(node) {
    const children = node.getChildren(file);
    if (children.length) children.forEach(collectTokens);
    else if (node.getWidth(file)) tokens.push([node.kind, node.getText(file)]);
  }
  collectTokens(file);
  return { shape: shape(file), tokens };
}
const original = normalized(before);
const format = normalized(after);
const altered = before.replace('let steps = 256;', 'let steps = 257;');
assert.notEqual(altered, before, 'negative control must alter the scanner');
const control = normalized(altered);
assert.notDeepEqual(control.shape, original.shape, 'AST must detect changed literal');
assert.notDeepEqual(control.tokens, original.tokens, 'token stream must detect changed literal');
assert.deepEqual(format.shape, original.shape, 'normalized AST changed');
const withoutParentheses = ({ tokens }) =>
  tokens.filter(([kind]) =>
    kind !== ts.SyntaxKind.OpenParenToken && kind !== ts.SyntaxKind.CloseParenToken);
assert.deepEqual(withoutParentheses(format), withoutParentheses(original), 'a token other than parentheses changed');
assert.equal(format.tokens.length - original.tokens.length, 4, 'expected exactly two added parenthesis pairs');
console.log('V8 parses both versions; ASTs match after dropping redundant grouping nodes. Only two parenthesis pairs were added. The changed-literal control differs in both AST and tokens.');

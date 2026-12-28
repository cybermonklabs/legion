const fs = require('node:fs');
const path = require('node:path');
const { execFileSync } = require('node:child_process');
const assert = require('node:assert/strict');
const base = 'bazel/casecap/bun-timeout-ast.cjs';
const input = 'packages/test-fixtures/src/host-tools.ts';
const dir = fs.mkdtempSync(path.join(__dirname, 'trace-proof-'));
const scanner = path.join(dir, 'ast.cjs');
const original = fs.readFileSync(base, 'utf8');
const traced = original.replace('return !ts.forEachChild(node, (child) => !safe(child));',
  'return !ts.forEachChild(node, (child) => { if (safe(child)) return false; console.error(fn.name?.text, lineOf(child), ts.SyntaxKind[child.kind], child.getText(source).slice(0,120)); return true; });');
assert.notEqual(original, traced);
try {
  fs.writeFileSync(scanner, traced);
  const text = execFileSync('git', ['show', `HEAD:${input}`], { encoding: 'utf8' });
  const out = execFileSync(process.execPath, [scanner, process.env.BUN_TIMEOUT_TYPESCRIPT], {
    input: JSON.stringify({ control: [input, text] }), encoding: 'utf8', stdio: ['pipe', 'pipe', 'inherit'],
  });
  console.log(JSON.parse(out).control.independentExports);
} finally {
  fs.rmSync(dir, { recursive: true });
}

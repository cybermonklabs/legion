// Test helper: answer many syntax-tree batches from one process, so a test run loads the TypeScript
// compiler once instead of once per batch.
//
// node bun-ast-server.cjs <compiler> <ast script>
//
// The ast script (bun-timeout-ast.cjs or bun-action-timeout-ast.cjs) reads the compiler from argv[2],
// as it does when it runs alone. Each input line is one JSON request, [ownership, batch]; the source
// script has no ownership mode and ignores it. Each output line is the answer, {"answer": ...} or
// {"error": "..."}.
const path = require("node:path");
const readline = require("node:readline");
const { answers } = require(path.resolve(process.argv[3]));

readline.createInterface({ input: process.stdin, crlfDelay: Infinity }).on("line", (line) => {
  let reply;
  try {
    const [ownership, batch] = JSON.parse(line);
    reply = { answer: answers(batch, ownership) };
  } catch (error) {
    reply = { error: String(error?.stack ?? error) };
  }
  process.stdout.write(`${JSON.stringify(reply)}\n`);
});

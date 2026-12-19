/**
 * The source of a stand-in `codex` whose `app-server` speaks the app server's stdio protocol, one
 * JSON-RPC message a line, as the plugin's queue uses it (`queueMessage`, `../src/codex/codex-cli`):
 * it answers each request once it is done, and a `thread/queue/add` once it has stored the line,
 * which writes no rollout row. `atAdd` runs at each `thread/queue/add`, before its answer, with the
 * line's thread as `threadId`, its text as `text` and the client id it was given as `clientId`,
 * and with `appendFileSync`, `mkdtempSync`, `readdirSync`, `readFileSync`, `renameSync` and
 * `writeFileSync` of `node:fs` and `join` of `node:path` in scope.
 */
export function appServerStandIn(atAdd: string): string {
  return `#!${process.execPath}
import { appendFileSync, mkdtempSync, readdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { join } from "node:path";
let buffer = "";
process.stdin.setEncoding("utf8");
process.stdin.on("data", (chunk) => {
  buffer += chunk;
  for (let at = buffer.indexOf("\\n"); at >= 0; at = buffer.indexOf("\\n")) {
    const message = JSON.parse(buffer.slice(0, at));
    buffer = buffer.slice(at + 1);
    if (message.id === undefined) continue;
    if (message.method === "thread/queue/add") {
      const threadId = message.params.threadId;
      const text = message.params.input[0].text;
      const clientId = message.params.clientUserMessageId;
      ${atAdd}
    }
    process.stdout.write(JSON.stringify({ id: message.id, jsonrpc: "2.0", result: {} }) + "\\n");
  }
});
`
}

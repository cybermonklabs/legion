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

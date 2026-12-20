// Replies match requests in order. A reply's gate file holds its response until the test creates it.
// ignoreTerm keeps the peer waiting on stdin after TERM to exercise the driver's shutdown bound.
import { appendFileSync, existsSync, readFileSync, watch, writeFileSync } from "node:fs";

interface Reply {
  readonly method: string;
  readonly jsonrpc?: string;
  readonly name?: string;
  readonly result?: unknown;
  readonly error?: unknown;
  readonly gate?: string;
  readonly ignoreTerm?: boolean;
}

const replies = JSON.parse(readFileSync("replies.json", "utf8")) as Reply[];
writeFileSync("peer.pid", String(process.pid));
let initialized = false;
let index = 0;
for await (const line of console) {
  const request = JSON.parse(line) as {
    readonly id?: number;
    readonly method: string;
    readonly params?: { readonly name?: string };
  };
  if (request.method === "notifications/initialized") {
    initialized = true;
    continue;
  }
  appendFileSync("requests.jsonl", `${line}\n`);
  const reply = replies[index++];
  if (
    reply === undefined ||
    reply.method !== request.method ||
    reply.name !== request.params?.name ||
    (request.method === "tools/call" && !initialized)
  ) {
    throw new Error(`unexpected MCP request: ${line}`);
  }
  if (reply.ignoreTerm === true) {
    process.on("SIGTERM", () => writeFileSync("peer.term", "received\n"));
  }
  if (reply.gate !== undefined) {
    const gate = reply.gate;
    const opened = Promise.withResolvers<void>();
    const events = watch(".", () => {
      if (existsSync(gate)) opened.resolve();
    });
    try {
      if (!existsSync(gate)) await opened.promise;
    } finally {
      events.close();
    }
  }
  process.stdout.write(
    `${JSON.stringify({
      jsonrpc: reply.jsonrpc ?? "2.0",
      id: request.id,
      ...(reply.error === undefined ? { result: reply.result } : { error: reply.error }),
    })}\n`
  );
}

// Runs the init script text of leaveReadMarksUnanswered, as written in the spec file, against a
// stub page fetch, and the Node-side isReadMarkWrite, then prints each call's outcome.
import { readFileSync } from "node:fs";

const source = readFileSync(
  "/legion/workspaces/cybermonklabs/legion/linux-3826/packages/dispatch/e2e/inbox-thread-reply-pairs.ts",
  "utf8"
);
const patternsText = /const READ_MARK_WRITES = (\[[\s\S]*?\]);/.exec(source)?.[1];
const scriptText = /await page\.addInitScript\(([\s\S]*?), READ_MARK_WRITES\);/.exec(source)?.[1];
const checkText = /function isReadMarkWrite[\s\S]*?\n}\n/.exec(source)?.[0];
if (patternsText === undefined || scriptText === undefined || checkText === undefined)
  throw new Error("the hold's source was not found");
const transpiler = new Bun.Transpiler({ loader: "ts" });
const patterns = JSON.parse(patternsText.replace(/,\s*\]$/, "]")) as string[];
eval(transpiler.transformSync(`globalThis.__script = ${scriptText};`));
Reflect.set(globalThis, "READ_MARK_WRITES", patterns);
eval(transpiler.transformSync(`globalThis.__check = ${checkText.replace("function isReadMarkWrite", "function")};`));
const script = Reflect.get(globalThis, "__script") as (patterns: string[]) => void;
const isReadMarkWrite = Reflect.get(globalThis, "__check") as (method: string, url: string) => boolean;

const passed: string[] = [];
Object.assign(globalThis, {
  window: globalThis,
  location: { href: "http://127.0.0.1:4000/?assignee=everyone" },
  fetch: (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : null;
    passed.push(`${(init?.method ?? request?.method ?? "GET").toUpperCase()} ${request?.url ?? String(input)}`);
    return Promise.resolve(new Response("{}", { status: 200 }));
  },
});
script(patterns);

const settle = async (label: string, promise: Promise<unknown>) => {
  const outcome = await Promise.race([
    promise.then(
      (value) => `answered ${(value as Response).status}`,
      (error: unknown) => `rejected ${(error as Error).name}: ${(error as Error).message}`
    ),
    new Promise((resolve) => setTimeout(() => resolve("pending"), 50)),
  ]);
  console.log(`${label.padEnd(58)} ${outcome}`);
};
const later = new AbortController();
const before = new AbortController();
before.abort();
await settle("GET /api/v1/me/threads/t/read", fetch("/api/v1/me/threads/t/read"));
await settle("PUT /api/v1/me/threads/t/read", fetch("/api/v1/me/threads/t/read", { method: "PUT", body: "{}" }));
const aborted = fetch("/api/v1/me/documents/d/read", { method: "put", signal: later.signal });
setTimeout(() => later.abort(), 10);
await settle("put /api/v1/me/documents/d/read, aborted at 10 ms", aborted);
await settle(
  "POST /api/v1/me/inbox/read, signal aborted before",
  fetch("/api/v1/me/inbox/read", { method: "POST", signal: before.signal })
);
await settle("PUT Request(/api/v1/me/agents/s/state)", fetch(new Request("http://127.0.0.1:4000/api/v1/me/agents/s/state", { method: "PUT", body: "{}" })));
await settle("GET /api/v1/me/agents/s/state", fetch("/api/v1/me/agents/s/state"));
await settle("POST /api/v1/me/inbox/read-by-type", fetch("/api/v1/me/inbox/read-by-type", { method: "POST" }));
await settle("PUT /api/v1/me/threads/t/read/extra", fetch("/api/v1/me/threads/t/read/extra", { method: "PUT" }));
await settle("POST /api/v1/comments", fetch("/api/v1/comments", { method: "POST", body: "{}" }));
await settle("PUT URL(/api/v1/me/threads/u/read?x=1)", fetch(new URL("http://127.0.0.1:4000/api/v1/me/threads/u/read?x=1"), { method: "PUT" }));
console.log("held:", JSON.stringify(Reflect.get(globalThis, "__heldReadMarks")));
console.log("reached the network stub:", JSON.stringify(passed));
for (const [method, url] of [
  ["PUT", "http://127.0.0.1:4000/api/v1/me/threads/t/read"],
  ["GET", "http://127.0.0.1:4000/api/v1/me/threads/t/read"],
  ["POST", "http://127.0.0.1:4000/api/v1/me/inbox/read"],
  ["POST", "http://127.0.0.1:4000/api/v1/me/inbox/read-by-type"],
  ["PUT", "http://127.0.0.1:4000/api/v1/me/agents/s/state"],
  ["PATCH", "http://127.0.0.1:4000/api/v1/messages/m"],
] as const)
  console.log(`isReadMarkWrite ${method} ${new URL(url).pathname}: ${isReadMarkWrite(method, url)}`);

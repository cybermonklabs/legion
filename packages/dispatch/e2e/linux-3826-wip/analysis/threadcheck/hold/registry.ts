// Runs installRegistryHold's init script, as written in the snapshot file, against a stub page
// fetch that answers registry reads with the server's current title, and prints each outcome.
import { readFileSync } from "node:fs";

const source = readFileSync(
  "/legion/workspaces/cybermonklabs/legion/linux-3826/packages/dispatch/e2e/inbox-thread-parity-snapshot.ts",
  "utf8"
);
const scriptText =
  /export async function installRegistryHold[\s\S]*?await page\.addInitScript\(([\s\S]*?), session\);\n}/.exec(
    source
  )?.[1];
if (scriptText === undefined) throw new Error("the registry hold's source was not found");
const transpiler = new Bun.Transpiler({ loader: "ts" });
eval(transpiler.transformSync(`globalThis.__script = ${scriptText};`));
const script = Reflect.get(globalThis, "__script") as (session: string) => void;

let serverTitle = "Release bot";
const network: string[] = [];
Object.assign(globalThis, {
  window: globalThis,
  location: { href: "http://127.0.0.1:4000/?assignee=everyone" },
  __dispatchAgentRegistryPollMs: 1000,
  fetch: async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : null;
    const url = new URL(request?.url ?? String(input), "http://127.0.0.1:4000/");
    network.push(`${(init?.method ?? request?.method ?? "GET").toUpperCase()} ${url.pathname}${url.search}`);
    if (init?.signal?.aborted) throw init.signal.reason;
    const rows = [{ session_id: "sess", title: serverTitle }, { session_id: "other", title: serverTitle }];
    return new Response(JSON.stringify(url.pathname === "/api/v1/agents" ? { items: rows } : rows), {
      status: 200,
    });
  },
});
script("sess");
type Hold = {
  arm: (title: string) => number | null;
  ready: () => boolean;
  release: () => number;
  stop: () => { reads: unknown[]; pollIntervalAfterMs: number | null };
};
const hold = Reflect.get(globalThis, "__registryHold") as Hold;

const outcome = (promise: Promise<Response>) =>
  Promise.race([
    promise.then(
      async (response) => `answered ${response.status} ${JSON.stringify(await response.clone().json()).slice(0, 60)}`,
      (error: unknown) => `rejected ${(error as Error).name}`
    ),
    new Promise<string>((resolve) => setTimeout(() => resolve("pending"), 50)),
  ]);
const show = async (label: string, promise: Promise<Response>) =>
  console.log(`${label.padEnd(62)} ${await outcome(promise)}`);

await show("unarmed GET /api/v1/agents", fetch("/api/v1/agents"));
console.log("arm ->", hold.arm("Release bot renamed"));
await show("armed GET states?id=sess, old title", fetch("/api/v1/agents/states?id=sess"));
serverTitle = "Release bot renamed";
const heldList = fetch("/api/v1/agents");
await show("armed GET /api/v1/agents, new title", heldList);
const heldStates = fetch("/api/v1/agents/states?id=x&id=sess");
await show("armed GET states?id=x&id=sess, new title", heldStates);
await show("armed GET states?id=other, new title", fetch("/api/v1/agents/states?id=other"));
await show("armed GET /api/v1/agents/sess/messages", fetch("/api/v1/agents/sess/messages"));
await show("armed POST /api/v1/agents", fetch("/api/v1/agents", { method: "POST", body: "{}" }));
console.log("ready ->", hold.ready());
console.log("release ->", hold.release());
await show("the held list read after release", heldList);
await show("the held states read after release", heldStates);
await show("armed GET /api/v1/agents after release", fetch("/api/v1/agents"));
console.log("release with nothing held ->", hold.release());
const stopped = hold.stop();
console.log("stop ->", JSON.stringify(stopped.reads), "poll", stopped.pollIntervalAfterMs);
await show("stopped GET /api/v1/agents", fetch("/api/v1/agents"));
console.log("reads after stop ->", JSON.stringify(hold.stop().reads));
hold.arm("Release bot renamed");
const abort = new AbortController();
const aborted = fetch("/api/v1/agents", { signal: abort.signal });
await show("re-armed held read, before abort", aborted);
abort.abort();
await show("re-armed held read, after abort", aborted);
console.log("re-armed release ->", hold.release(), "ready", hold.ready());
hold.arm("");
await show("armed with an empty title", fetch("/api/v1/agents"));
console.log("network:", JSON.stringify(network));

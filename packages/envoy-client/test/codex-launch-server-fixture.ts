import {
  appendFileSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  readlinkSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { codexLaunchForPid } from "../src/codex-dispatch";

export const ORIGINAL_THREAD = "11111111-1111-7111-8111-111111111111";
const NEW_THREAD = "22222222-2222-7222-8222-222222222222";
export const QUEUED_MESSAGE_ID = "33333333-3333-7333-8333-333333333333";
const cli = fileURLToPath(new URL("../bin/dispatch.ts", import.meta.url));

interface Packet {
  id?: number;
  method?: string;
  params?: Record<string, unknown>;
  error?: unknown;
  result?: Record<string, unknown>;
}

function evidence(value: unknown): void {
  const file = process.env.CODEX_TEST_CALLS;
  if (!file) throw new Error("the launch test's evidence path is unset");
  appendFileSync(file, `${JSON.stringify(value)}\n`);
}

async function dispatchProbe(thread: string, marker?: string) {
  const child = Bun.spawn([process.execPath, cli, "--help"], {
    env: {
      ...process.env,
      CODEX_THREAD_ID: thread,
      ...(marker === undefined ? {} : { DISPATCH_CODEX_PROCESS: marker }),
    },
    stdout: "pipe",
  });
  const [code, text] = await Promise.all([child.exited, new Response(child.stdout).text()]);
  return { code, text: text.split("\n")[0] };
}

function backend(args: readonly string[]) {
  const address = args[args.indexOf("--listen") + 1];
  const catalogFlag = args.find((value) => value.startsWith("model_catalog_json="));
  const sqliteFlag = args.find((value) => value.startsWith("sqlite_home="));
  if (address === undefined || catalogFlag === undefined || sqliteFlag === undefined) {
    throw new Error(
      "no private socket, catalogue or SQLite directory was passed to the app server"
    );
  }
  const catalog = JSON.parse(catalogFlag.slice("model_catalog_json=".length)) as string;
  const sqliteHome = JSON.parse(sqliteFlag.slice("sqlite_home=".length)) as string;
  const active = {
    tools: { experimental_request_user_input: { enabled: false } },
    features: { send_message_to_user_async: false },
    model_catalog_json: catalog,
    sqlite_home: sqliteHome,
  };
  evidence({ appArgs: args, catalog: JSON.parse(readFileSync(catalog, "utf8")) });
  const advertised = address.slice("unix://".length);
  const physical =
    process.env.CODEX_TEST_SOCKET_SYMLINK === "1"
      ? join(process.cwd(), "physical.sock")
      : advertised;
  let policy = process.env.CODEX_TEST_INITIAL_POLICY ?? "none";
  let nextStart: string | undefined;
  let submitted: Record<string, unknown> | undefined;
  Bun.serve({
    unix: physical,
    fetch(request, server) {
      return server.upgrade(request) ? undefined : new Response(null, { status: 400 });
    },
    websocket: {
      open() {
        evidence("backend connection");
        if (physical !== advertised)
          evidence({ advertised, symlinkTarget: readlinkSync(advertised) });
      },
      async message(ws, raw) {
        const request = JSON.parse(String(raw)) as Packet;
        evidence(request);
        if (request.method === "initialize") {
          const launch = codexLaunchForPid(process.pid, process.env);
          evidence({ standbyRegistration: launch?.standbyRegistration });
        }
        if (request.id === undefined) return;
        const params = request.params ?? {};
        const thread = params.threadId ?? ORIGINAL_THREAD;
        let result: Record<string, unknown> = {};
        switch (request.method) {
          case "fixture/policy":
            if (typeof params.policy === "string") {
              if (params.policy.startsWith("after:")) nextStart = params.policy.slice(6);
              else policy = params.policy;
            }
            break;
          case "fixture/probe":
            result = await dispatchProbe(
              String(thread),
              typeof params.marker === "string" ? params.marker : undefined
            );
            break;
          case "fixture/subagent":
            ws.send(
              JSON.stringify({
                method: "item/started",
                params: {
                  threadId: thread,
                  item: {
                    type: "subAgentActivity",
                    kind: params.kind,
                    agentThreadId: params.agentThreadId,
                  },
                },
              })
            );
            break;
          case "fixture/completed":
            ws.send(
              JSON.stringify({
                method: "item/completed",
                params: {
                  threadId: thread,
                  item: { type: "userMessage", id: params.itemId, clientId: params.clientId },
                },
              })
            );
            break;
          case "fixture/idle":
            ws.send(
              JSON.stringify({
                method: "thread/status/changed",
                params: { threadId: thread, status: { type: "idle" } },
              })
            );
            break;
          case "config/read": {
            const name = { type: "sessionFlags" };
            const layers: unknown[] = [{ name, config: active }];
            if (policy === "system")
              layers.push({ name: { type: "system" }, config: { tools: active.tools } });
            if (policy === "catalog")
              layers.push({
                name: { type: "enterpriseManaged" },
                config: { model_catalog_json: "/managed.json" },
              });
            result = {
              config: { ...active, tools: {} },
              layers,
              origins: Object.fromEntries(
                [
                  "tools.experimental_request_user_input.enabled",
                  "features.send_message_to_user_async",
                  "model_catalog_json",
                  "sqlite_home",
                ].map((key) => [key, { name }])
              ),
            };
            break;
          }
          case "configRequirements/read":
            result = {
              requirements:
                policy === "feature"
                  ? { featureRequirements: { send_message_to_user_async: true } }
                  : policy === "sqlite"
                    ? { sqliteHome: "file:///shared" }
                    : null,
            };
            break;
          case "thread/start":
            if (nextStart !== undefined) {
              policy = nextStart;
              nextStart = undefined;
            }
            result = { thread: { id: NEW_THREAD, cwd: process.cwd(), status: { type: "idle" } } };
            break;
          case "thread/read":
          case "thread/resume":
            result = {
              thread: {
                id: thread,
                cwd: process.cwd(),
                path: join(process.cwd(), `${thread}.jsonl`),
                ephemeral: false,
                status: { type: "idle" },
              },
            };
            break;
          case "thread/queue/add":
            submitted = { id: "submission", clientUserMessageId: params.clientUserMessageId };
            result = { queuedSubmission: submitted };
            break;
          case "thread/queue/list":
            result = { data: submitted === undefined ? [] : [submitted], nextCursor: null };
            break;
          case "thread/queue/delete":
            result = { deleted: submitted?.id === params.queuedSubmissionId };
            submitted = undefined;
            break;
        }
        ws.send(JSON.stringify({ id: request.id, result }));
      },
    },
  });
  if (physical !== advertised) symlinkSync(physical, advertised);
}

async function terminal(args: readonly string[]) {
  const address = args[1]?.slice("unix://".length);
  if (address === undefined) throw new Error("no relay socket was passed to the terminal");
  evidence({
    terminal: args.slice(2),
    hasMarker: Object.hasOwn(process.env, "DISPATCH_CODEX_PROCESS"),
  });
  const socket = new WebSocket(`ws+unix://${address}:/`);
  const opened = Promise.withResolvers<void>();
  socket.onopen = () => opened.resolve();
  socket.onerror = () => opened.reject(new Error("could not connect to the relay"));
  await opened.promise;
  let id = 0;
  const call = async (method: string, params?: Packet["params"]) => {
    const reply = Promise.withResolvers<Packet>();
    const key = ++id;
    socket.onmessage = ({ data }) => {
      const packet = JSON.parse(String(data)) as Packet;
      if (packet.id === key) reply.resolve(packet);
    };
    socket.send(JSON.stringify({ id: key, method, params }));
    return await reply.promise;
  };
  const post = (path: string, body: Record<string, unknown>) =>
    fetch(`http://localhost/${path}`, {
      unix: address,
      method: "POST",
      body: JSON.stringify(body),
      signal: AbortSignal.timeout(5_000),
    });
  try {
    await call("initialize", { clientInfo: { name: "terminal", version: "0" } });
    await call("thread/resume", {
      threadId: ORIGINAL_THREAD,
      cwd: process.cwd(),
      config: {
        tools: { experimental_request_user_input: { enabled: true }, other: 1 },
        "tools.experimental_request_user_input.enabled": true,
        features: { send_message_to_user_async: true, other: true },
        "features.send_message_to_user_async": true,
        model_catalog_json: "/other",
        sqlite_home: "/shared",
        "unrelated.option": "kept",
      },
    });
    const resumedRecord = join(address, "..", "resumed-thread.json");
    evidence({
      resumedRecord: existsSync(resumedRecord)
        ? JSON.parse(readFileSync(resumedRecord, "utf8"))
        : null,
      cwd: process.cwd(),
    });
    for (const method of ["account/login/start", "accountSession/switch"]) {
      const reply = await call(method);
      if (reply.error === undefined) throw new Error(`the relay forwarded ${method}`);
    }
    const scenario = process.env.CODEX_TEST_SCENARIO;
    if (scenario === undefined) return;
    if (scenario === "subagent") {
      const probe = async (threadId: string, kind: "started" | "completed" = "started") => {
        const agentThreadId = Bun.randomUUIDv7();
        await call("fixture/subagent", { threadId, kind, agentThreadId });
        return (await call("fixture/probe", { threadId: agentThreadId })).result;
      };
      const admittedParent = await probe(ORIGINAL_THREAD);
      const completed = await probe(ORIGINAL_THREAD, "completed");
      const unknownParent = await probe(NEW_THREAD);
      await call("fixture/policy", { policy: "feature" });
      await call("thread/start", { cwd: process.cwd() });
      const refusedParent = await probe(NEW_THREAD);
      evidence({ subagent: { admittedParent, completed, unknownParent, refusedParent } });
      return;
    }
    if (scenario !== "queue" && scenario !== "consumed") {
      const run = async (threadId: string, marker?: string) =>
        (await call("fixture/probe", { threadId, marker })).result;
      const initial = await run(ORIGINAL_THREAD);
      const copiedMarker = await run(ORIGINAL_THREAD, "different-marker");
      await call("fixture/policy", { policy: scenario });
      await call("thread/start", { cwd: process.cwd() });
      const refused = await run(NEW_THREAD);
      const original = await run(ORIGINAL_THREAD);
      await call("fixture/policy", { policy: "none" });
      await call("thread/unsubscribe", { threadId: NEW_THREAD });
      await call("thread/resume", { threadId: NEW_THREAD });
      evidence({ initial, copiedMarker, refused, original, afterClearing: await run(NEW_THREAD) });
      return;
    }
    const directory = join(
      process.cwd(), ".codex", "plugins", "data", "codex-envoy-legion-plugins", "codex-inbox", ORIGINAL_THREAD
    );
    const file = "000000000000001-1234abcd.json";
    mkdirSync(join(directory, "waiting"), { recursive: true });
    writeFileSync(join(directory, "waiting", file), "{}", { mode: 0o600 });
    const inbox = await post("inbox", { thread: ORIGINAL_THREAD, directory });
    await call("turn/start", { threadId: ORIGINAL_THREAD });
    const queued = post("queue", {
      thread: ORIGINAL_THREAD,
      text: "- item\n- two",
      messageId: QUEUED_MESSAGE_ID,
    });
    await call("fixture/idle", { threadId: ORIGINAL_THREAD });
    const stored = await queued;
    const unrelatedId = Bun.randomUUIDv7();
    await call("fixture/completed", {
      threadId: ORIGINAL_THREAD,
      itemId: scenario === "consumed" ? unrelatedId : QUEUED_MESSAGE_ID,
      clientId: scenario === "consumed" ? QUEUED_MESSAGE_ID : unrelatedId,
    });
    await call("thread/unsubscribe", { threadId: ORIGINAL_THREAD });
    await call("fixture/policy", { policy: "feature" });
    await call("thread/resume", { threadId: ORIGINAL_THREAD });
    const refused = await post("queue", {
      thread: ORIGINAL_THREAD,
      text: "refused send",
      messageId: Bun.randomUUIDv7(),
    });
    evidence({
      inbox: inbox.status,
      stored: stored.status,
      refused: refused.status,
      stagedWaiting: existsSync(join(directory, "waiting", file)),
      stagedHeld: existsSync(join(directory, "held", file)),
    });
  } finally {
    socket.close();
  }
}

export async function runCodexFixture() {
  const args = process.argv.slice(2);
  if (args[0] === "login") return;
  if (args[0] === "debug") {
    console.log(
      JSON.stringify({
        models: [
          {
            slug: "model",
            experimental_supported_tools: ["exec", "send_message_to_user_async"],
            description: "fixture",
          },
        ],
      })
    );
  } else if (args.includes("app-server")) {
    const external = process.env.CODEX_TEST_EXTERNAL_SOCKET;
    if (external !== undefined) {
      const address = args[args.indexOf("--listen") + 1];
      if (!address?.startsWith("unix://")) throw new Error("no Unix listen path was passed");
      const response = await fetch("http://fixture/listen", {
        unix: external,
        method: "POST",
        body: address,
      });
      if (!response.ok) throw new Error("the fixture could not bind the given listen path");
      const physical = await response.text();
      if (physical !== "") symlinkSync(physical, address.slice("unix://".length));
      setInterval(() => {}, 60_000);
      return;
    }
    const wrapped = process.env.CODEX_TEST_WRAPPED;
    if (wrapped === "1" || wrapped === "non-codex") {
      const script = process.argv[1];
      if (script === undefined) throw new Error("the Codex shim has no script");
      const native = join(process.cwd(), "native");
      mkdirSync(native);
      const executable = join(native, wrapped === "1" ? "codex" : "socket-holder");
      copyFileSync(script, executable);
      const child = Bun.spawn([executable, ...args], {
        env: { ...process.env, CODEX_TEST_WRAPPED: "0" },
        stdout: "inherit",
        stderr: "inherit",
      });
      process.once("SIGTERM", () => child.kill());
      process.exitCode = await child.exited;
    } else backend(args);
  } else if (process.env.CODEX_TEST_EXTERNAL_SOCKET === undefined) await terminal(args);
}

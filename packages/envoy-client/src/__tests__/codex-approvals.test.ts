import { expect, test } from "bun:test";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, watch, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { AgentStreamApprovalDecision, AgentStreamToolApproval } from "@legion/contracts";
import { codexApprovals } from "../dispatch-commands/codex-approvals";
import { codexRelay } from "../dispatch-commands/codex-relay";

const thread = "01a28a83-b04b-7210-9c04-b4432377099b";
const other = "01a28a83-2088-7aa3-9073-f515d79aab41";
const turn = "turn-a";
const actor = { kind: "person", name: "person@live-requests.local" } as const;
const command = "item/commandExecution/requestApproval";
const file = "item/fileChange/requestApproval";
const mcp = "mcpServer/elicitation/request";
const cmd = {
  kind: "command",
  itemId: "call-a",
  command: "printf first",
  cwd: "/work",
  approvalId: null,
  startedAtMs: 1,
  environmentId: null,
  proposedExecpolicyAmendment: ["printf"],
};
const input = {
  ...cmd,
  kind: "writeStdin",
  command: "write_stdin --session-id 1000 'second\n'",
  approvalId: "write-b",
  availableDecisions: ["accept", "cancel"],
};
const changes = [{ path: "/work/a", kind: { type: "add" }, diff: "first\n" }];
const elicitation = {
  mode: "form",
  serverName: "fixture",
  environmentId: null,
  message: "Approve?",
  requestedSchema: { type: "object", properties: {} },
  _meta: {
    codex_approval_kind: "mcp_tool_call",
    tool_name: "run",
    tool_params: { text: "hello" },
    persist: ["session", "always"],
  },
};

function harness() {
  const responses: unknown[] = [];
  const updates: AgentStreamToolApproval[] = [];
  const stdinDenials: unknown[] = [];
  const host = codexApprovals(
    (raw) => responses.push(JSON.parse(raw)),
    (id, approval, stdinDenial) => {
      expect(id).toBe(thread);
      updates.push(approval);
      if (stdinDenial) stdinDenials.push(stdinDenial);
    }
  );
  const event = (method: string, params: object, id?: number) =>
    host.observe({ method, params: { threadId: thread, turnId: turn, ...params }, id });
  const item = (type: string, status: string, extra: object = {}) =>
    event(status === "inProgress" ? "item/started" : "item/completed", {
      item: { id: "call-a", type, status, ...extra },
    });
  const resolve = (requestId: number, threadId = thread) =>
    host.observe({ method: "serverRequest/resolved", params: { requestId, threadId } });
  const browser = (decision: "approve" | "deny", extra: Partial<AgentStreamApprovalDecision> = {}) =>
    host.browser(thread, { actor, requestId: updates.at(-1)!.id, turnId: turn, decision, ...extra });
  const terminal = (id: number, result: object) => host.terminal({ id, result });
  host.observe({ method: "turn/started", params: { threadId: thread, turn: { id: turn } } });
  return { browser, event, host, item, resolve, responses, stdinDenials, terminal, updates };
}

test("the terminal wins at the relay; neither its write nor resolved alone confirms execution", () => {
  const h = harness();
  h.event(command, cmd, 0);
  const pending = h.updates[0];
  expect(pending).toMatchObject({
    toolName: "exec_command",
    state: "pending",
    turnId: turn,
    toolCallId: "call-a",
    input: { ...cmd, turnId: turn, threadId: thread },
  });
  h.terminal(0, { decision: "accept" });
  expect(h.browser("approve")).toBe("refused");
  h.resolve(0, other);
  h.resolve(0);
  expect(h.updates.some((row) => row.state === "approved")).toBe(false);
  h.item("commandExecution", "completed", { exitCode: 0 });
  expect(h.updates.at(-1)).toEqual({ ...pending, state: "approved", decider: { kind: "terminal" } });
  h.terminal(0, { decision: "decline" });
  expect(h.browser("deny")).toBe("refused");
  expect(h.responses).toEqual([{ id: 0, result: { decision: "accept" } }]);
});

test("each callback is one shot, including stdin on the running command and a repeat", () => {
  const h = harness();
  h.event(command, cmd, 7);
  const first = h.updates[0];
  expect(h.host.browser(other, { actor, turnId: turn, requestId: first.id, decision: "approve" })).toBe("refused");
  expect(h.browser("approve", { turnId: "turn-b" })).toBe("refused");
  expect(h.browser("deny", { reason: "not a bridge" })).toBe("refused");
  expect(h.browser("approve")).toBe("submitted");
  h.terminal(7, { decision: "decline" });
  h.resolve(7);
  h.event(command, input, 8);
  expect(h.updates).toContainEqual({ ...first, state: "approved", decider: actor });
  const stdin = h.updates.at(-1)!;
  expect(stdin).toMatchObject({
    toolCallId: first.toolCallId,
    toolName: "write_stdin",
    input: { ...input, turnId: turn, threadId: thread },
    state: "pending",
  });
  expect(stdin.id).not.toBe(first.id);
  expect(h.browser("approve", { requestId: first.id })).toBe("refused");
  expect(h.responses).toEqual([{ id: 7, result: { decision: "accept" } }]);
  expect(h.browser("deny")).toBe("submitted");
  h.resolve(8);
  expect(h.stdinDenials).toEqual([{ callId: "write-b", decider: actor }]);
  h.item("commandExecution", "completed", { exitCode: 0 });
  expect(h.updates.some((row) => row.id === stdin.id && row.state === "approved")).toBe(false);
  h.event(command, { ...cmd, itemId: "call-c" }, 9);
  expect(h.updates.at(-1)?.id).not.toBe(first.id);
  expect(h.updates.at(-1)?.state).toBe("pending");
  expect(h.responses).toEqual([
    { id: 7, result: { decision: "accept" } },
    { id: 8, result: { decision: "decline" } },
  ]);
});

test("an accepted stdin needs its own native terminal interaction", () => {
  const h = harness();
  h.event(command, input, 5);
  expect(h.browser("approve")).toBe("submitted");
  h.resolve(5);
  h.event("item/commandExecution/terminalInteraction", { itemId: "call-a", processId: "1000", stdin: "" });
  h.event("item/commandExecution/terminalInteraction", {
    itemId: "call-a", processId: "1001", stdin: "second\n",
  });
  expect(h.updates.at(-1)?.state).not.toBe("approved");
  h.event("item/commandExecution/terminalInteraction", {
    itemId: "call-a", processId: "1000", stdin: "second\n",
  });
  expect(h.updates.at(-1)).toMatchObject({ state: "approved", decider: actor });
});

test("a patch is bound to the exact pending native changes and a decision cannot follow replacement", () => {
  const h = harness();
  h.item("fileChange", "inProgress", { changes });
  h.event(file, { itemId: "unrelated" }, 10);
  expect(h.updates).toEqual([]);
  h.event(file, { itemId: "call-a", startedAtMs: 1 }, 11);
  const pending = h.updates[0];
  expect(pending).toMatchObject({ toolName: "apply_patch", input: { changes }, state: "pending" });
  const revised = [{ ...changes[0], diff: "second\n" }];
  h.event("item/fileChange/patchUpdated", { itemId: "call-a", changes: revised });
  expect(h.browser("approve", { requestId: pending.id })).toBe("refused");
  h.event(file, { itemId: "call-a", startedAtMs: 2 }, 12);
  expect(h.updates.at(-1)).toMatchObject({ input: { changes: revised }, state: "pending" });
  expect(h.browser("deny")).toBe("submitted");
  h.resolve(12);
  h.item("fileChange", "declined", { changes: revised });
  expect(h.updates.at(-1)).toMatchObject({ state: "denied", decider: actor });
  expect(h.responses).toEqual([{ id: 12, result: { decision: "decline" } }]);
});

test.each(["accept", "decline"] as const)("only an identified MCP tool receives one %s, never persist", (action) => {
  const h = harness();
  h.item("mcpToolCall", "inProgress", {
    server: "fixture", tool: "run", environmentId: null, arguments: { text: "hello" },
  });
  h.event(mcp, { ...elicitation, _meta: { ...elicitation._meta, tool_name: "other" } }, 2);
  h.event(mcp, { ...elicitation, _meta: { ...elicitation._meta, codex_approval_kind: "browser_auth" } }, 3);
  h.event(mcp, { ...elicitation, mode: "url" }, 4);
  expect(h.updates).toEqual([]);
  h.event(mcp, elicitation, 5);
  expect(h.updates[0]).toMatchObject({ toolName: "mcp__fixture__run", toolCallId: "call-a", input: { text: "hello" } });
  expect(h.browser(action === "accept" ? "approve" : "deny")).toBe("submitted");
  expect(h.responses).toEqual([{ id: 5, result: { action, content: action === "accept" ? {} : null, _meta: null } }]);
  h.resolve(5);
  if (action === "accept") h.item("mcpToolCall", "completed", { result: { content: [] } });
  else h.item("mcpToolCall", "failed", { error: { message: "user rejected MCP tool call" } });
  expect(h.updates.at(-1)).toMatchObject({ state: action === "accept" ? "approved" : "denied", decider: actor });
});

test("non-tool prompts, malformed stdin and ambiguous MCP calls cannot be answered by Dispatch", () => {
  const h = harness();
  h.item("commandExecution", "inProgress");
  h.item("commandExecution", "completed", { exitCode: 0 });
  h.event(command, { ...cmd, kind: "humanCommand" }, 1);
  h.event(command, { ...input, approvalId: null }, 2);
  h.event(command, { ...cmd, availableDecisions: ["acceptForSession", "cancel"] }, 6);
  h.event(command, { ...cmd, networkApprovalContext: { host: "example.invalid" } }, 7);
  h.item("fileChange", "inProgress", { changes: [{ path: "/work/a" }] });
  h.event(file, { itemId: "call-a" }, 8);
  h.event("item/permissions/requestApproval", cmd, 3);
  h.event("item/tool/requestUserInput", cmd, 4);
  for (const id of ["a", "b"]) {
    h.item("mcpToolCall", "inProgress", {
      id, server: "fixture", tool: "run", environmentId: null, arguments: { text: "hello" },
    });
  }
  h.event(mcp, elicitation, 5);
  expect(h.updates).toEqual([]);
  h.terminal(3, { permissions: {} });
  expect(h.responses).toEqual([{ id: 3, result: { permissions: {} } }]);
});

test("a later input on the same command cannot settle a declined callback", () => {
  const h = harness();
  h.event(command, input, 1);
  const denied = h.updates[0].id;
  expect(h.browser("deny")).toBe("submitted");
  h.resolve(1);
  h.event(command, { ...input, approvalId: "write-c" }, 2);
  const approved = h.updates.at(-1)!.id;
  expect(h.browser("approve")).toBe("submitted");
  h.resolve(2);
  h.event("item/commandExecution/terminalInteraction", {
    itemId: "call-a", processId: "1000", stdin: "second\n",
  });
  expect(h.updates.filter((row) => row.state === "approved").map((row) => row.id)).toEqual([approved]);
  expect(h.browser("approve", { requestId: denied })).toBe("refused");
});

test("a resolved callback is unavailable to either side even when no response was recorded", () => {
  const h = harness();
  h.event(command, cmd, 1);
  h.resolve(1);
  expect(h.browser("approve")).toBe("refused");
  h.terminal(1, { decision: "accept" });
  h.item("commandExecution", "completed", { exitCode: 0 });
  expect(h.responses).toEqual([]);
  expect(h.updates.at(-1)).toEqual({ ...h.updates[0], state: "approved" });
});

test("the native outcome, not the authenticated attempt, determines attribution", () => {
  const h = harness();
  h.event(command, cmd, 1);
  expect(h.browser("approve")).toBe("submitted");
  h.resolve(1);
  h.item("commandExecution", "declined");
  expect(h.updates.at(-1)).toEqual({ ...h.updates[0], state: "denied" });
});

test("Stop before resolution, stale turns and disconnect do not grant or blame a person", () => {
  const h = harness();
  h.event(command, cmd, 1);
  h.event("turn/completed", { turn: { id: turn, status: "interrupted" } });
  expect(h.browser("approve")).toBe("refused");
  h.terminal(1, { decision: "accept" });
  h.resolve(1);
  h.event(command, cmd, 1);
  const first = h.updates[0];
  if (first?.state !== "pending") throw new Error("No first pending request");
  expect(h.updates.at(-1)).toEqual({ ...first, state: "cancelled" });
  h.event("turn/started", { turn: { id: "turn-b" } });
  h.event(command, { ...cmd, turnId: "turn-b" }, 2);
  h.host.disconnect();
  const next = h.updates.at(-2);
  if (next?.state !== "pending") throw new Error("No pending request at disconnect");
  expect(h.updates.at(-1)).toEqual({ ...next, state: "unknown" });
  expect(h.responses).toEqual([]);
});

for (const variant of [
  "distinct",
  "reuse",
  "missing",
  "truncated",
  "stale",
  "wrong-session",
  "no-yield-result",
  "different-end",
  "retired-turn",
  "malformed",
  "unreadable-at-stop",
  "rewritten",
  "short-prelude",
  "unflushed-result",
  "incomplete-turn",
  "mismatched-process",
  "synthetic-clock",
  "early-abort",
  "reused-handle",
  "prior-large-item",
  "parallel",
  "terminal-changed",
  "late-append",
  "fresh-after-unknown",
  "write-stdin",
  "foreign-stdin",
  "late-yield",
  "unknown-result",
]) test(`the managed socket keeps Stop bound to its own foreground command (${variant})`, async () => {
  const directory = mkdtempSync(join(tmpdir(), "codex-decisions-"));
  const backend = join(directory, "backend.sock");
  const catalog = join(directory, "models.json");
  const marker = crypto.randomUUID();
  const name = { type: "sessionFlags" };
  const config = {
    "tools.experimental_request_user_input.enabled": false,
    "features.send_message_to_user_async": false,
    model_catalog_json: catalog,
    sqlite_home: join(directory, "sqlite"),
  };
  const responses: unknown[] = [];
  const threadConfigs: unknown[] = [];
  let connections = 0;
  let interruptCount = 0;
  const starts: unknown[] = [];
  const queued = { id: crypto.randomUUID(), clientUserMessageId: Bun.randomUUIDv7() };
  const foreground = { itemId: "running", processId: "80456" };
  const background = { itemId: variant === "reuse" ? foreground.itemId : "yielded", processId: "84222" };
  const rollout = join(directory, "rollout.jsonl");
  const turnId = variant === "stale" ? "previous-turn" : turn;
  const session = variant === "wrong-session" ? other : thread;
  const event = (type: string, payload: object) => JSON.stringify({ type, payload }) + "\n";
  const task = (type: string, fields = {}) => event("event_msg", { type, turn_id: turnId, ...fields });
  const commandEvent = (id: string, type: string, output?: string) => event("response_item", {
    output,
    type,
    name: "exec_command",
    call_id: id,
    internal_chat_message_metadata_passthrough: {
      turn_id: turnId,
      create_time: (performance.timeOrigin + performance.now()) / 1000 +
        (variant === "synthetic-clock" && id === "yielded" ? 60 : 0),
    },
  });
  const running = (variant === "incomplete-turn" ? "" : task("task_started")) +
    (variant === "malformed" ? "{not json}\n" : "") +
    task("item_completed", { thread_id: session }) +
    (variant === "prior-large-item" ? event("response_item", { type: "message", content: "x".repeat(1100000) }) : "") +
    commandEvent(background.itemId, "function_call") +
    (variant === "no-yield-result" ? "" : commandEvent(background.itemId, "function_call_output",
      "Chunk ID: 00221a\nWall time: 0.3001 seconds\nProcess running with session ID 84222\nOriginal token count: 0\nOutput:\n")) +
    commandEvent(foreground.itemId, "function_call");
  const abort = () => commandEvent(foreground.itemId, "function_call_output", "Wall time: 0.4 seconds\naborted by user");
  const wait = variant === "write-stdin" || variant === "foreign-stdin";
  const yielded = () => commandEvent(foreground.itemId, "function_call_output",
    "Chunk ID: 99218f\nWall time: 0.3016 seconds\nProcess running with session ID 80456\nOriginal token count: 0\nOutput:\n");
  const prefix = running + (variant === "early-abort" ? abort() : wait ? yielded() + event("response_item", {
    type: "function_call", name: "write_stdin", call_id: "wait",
    arguments: JSON.stringify({ session_id: variant === "foreign-stdin" ? 88111 : 80456, chars: "" }),
    internal_chat_message_metadata_passthrough: { turn_id: turnId },
  }) : "");
  let checks = 0;
  let append: (() => void) | undefined;
  const terminated: unknown[] = [];
  const terminalGone = Promise.withResolvers<void>();
  const verifying = Promise.withResolvers<void>();
  const interrupted = Promise.withResolvers<void>();
  const complete = Promise.withResolvers<void>();
  let holdConfiguration = false;
  const configuration = Promise.withResolvers<() => void>();
  const resume = Promise.withResolvers<() => void>();
  const app = Bun.serve({
    unix: backend,
    fetch(req, server) {
      return server.upgrade(req) ? undefined : new Response(null, { status: 400 });
    },
    websocket: {
      open() {
        connections++;
      },
      message(socket, data) {
        const packet = JSON.parse(String(data));
        const { id, method, params } = packet;
        if (id === undefined) return;
        const send = (message: object) => socket.send(JSON.stringify(message));
        if (method === undefined) {
          responses.push(packet);
          send({ method: "serverRequest/resolved", params: { threadId: thread, requestId: id } });
          send({
            method: "item/completed",
            params: {
              threadId: thread,
              turnId: turn,
              item: { type: "commandExecution", id: cmd.itemId, status: "declined" },
            },
          });
          return;
        }
        let result: object = {};
        if (method === "config/read") {
          result = {
            config,
            layers: [{ name, config }],
            origins: Object.fromEntries(Object.keys(config).map((key) => [key, { name }])),
          };
          if (holdConfiguration) {
            holdConfiguration = false;
            configuration.resolve(() => send({ id, result }));
            return;
          }
        } else if (method === "configRequirements/read") {
          result = { requirements: null };
        } else if (method === "thread/start") {
          threadConfigs.push(params.config);
          result = { thread: { id: thread, cwd: directory, status: { type: "idle" } } };
        } else if (method === "thread/resume") {
          resume.resolve(() => send({ id, result: { thread: { id: thread, cwd: directory, path: rollout } } }));
          return;
        } else if (method === "thread/queue/add") {
          expect(params.clientUserMessageId).toBe(queued.clientUserMessageId);
          result = { queuedSubmission: queued };
        } else if (method === "thread/queue/list") {
          result = { data: [queued], nextCursor: null };
        } else if (method === "thread/queue/start") {
          starts.push(params);
          result = { turn: { id: "next" } };
        } else if (method === "thread/backgroundTerminals/list") {
          expect(params.threadId).toBe(thread);
          if (params.cursor === undefined) {
            checks++;
            if (variant === "late-append" && checks === 2) append?.();
            result = { data: [background], nextCursor: "second" };
          } else if (terminated.length === 0) {
            const changed = variant === "terminal-changed" && checks >= 2;
            const item = changed || variant === "mismatched-process" ? { ...foreground, itemId: "other" } : foreground;
            result = { data: [item], nextCursor: null };
          } else {
            verifying.resolve();
            void terminalGone.promise.then(() => send({ id, result: { data: [], nextCursor: null } }));
            return;
          }
        } else if (method === "thread/backgroundTerminals/terminate") {
          terminated.push(params);
          result = { terminated: true };
        } else if (method === "turn/interrupt") {
          interruptCount += 1;
          expect(params).toEqual({ threadId: thread, turnId: turn });
          send({ id, result: {} });
          interrupted.resolve();
          void complete.promise.then(() => {
            // The foreground tool returns during cancellation. Its command can still be alive.
            const output = wait ? commandEvent("wait", "function_call_output", "aborted by user after 0.7s") :
              variant === "early-abort" ? "" : variant === "late-yield" ? yielded() :
              variant === "unknown-result" ? commandEvent(foreground.itemId, "function_call_output", "?") : abort();
            const finished = prefix + output +
              task("turn_aborted", { reason: "interrupted", duration_ms: variant === "different-end" ? 7 : 6 });
            if (variant === "late-append") append = () => writeFileSync(rollout, finished);
            else if (variant !== "missing" && variant !== "fresh-after-unknown") {
              writeFileSync(rollout, variant === "truncated" ? finished.slice(0, -4) :
                variant === "retired-turn" ? finished + task("task_started", { turn_id: "later" }) : finished);
            }
            send({ method: "thread/status/changed", params: { threadId: thread, status: { type: "idle" } } });
            send({ method: "turn/completed", params: { threadId: thread, turn: { id: turn, status: "interrupted", durationMs: 6 } } });
          });
          return;
        } else if (method === "turn/start") {
          send({ method: "turn/started", params: { threadId: thread, turn: { id: turn } } });
          if (variant !== "missing" && variant !== "fresh-after-unknown" && variant !== "unreadable-at-stop") {
            const beforeStop = variant === "rewritten" ? running.replace("yielded", "changed") :
              variant === "short-prelude" ? running.slice(0, -3) :
              variant === "unflushed-result" ? running.split("\n").slice(0, 3).join("\n") + "\n" : prefix;
            writeFileSync(rollout, beforeStop);
          }
          const order = variant === "parallel" ? [foreground, background] : [background, foreground];
          if (variant === "reused-handle") order.unshift({ ...foreground, itemId: "previous" });
          for (const { itemId, processId } of order) {
            const item = { type: "commandExecution", source: "unifiedExecStartup", id: itemId, processId };
            const base = { threadId: thread, turnId: turn };
            send({ method: "item/started", params: { ...base, item: { ...item, status: "inProgress" } } });
          }
          send({ id: 0, method: command, params: { threadId: thread, turnId: turn, ...cmd } });
        }
        send({ id, result });
      },
    },
  });
  const relay = await codexRelay({
    backend, catalog, directory, cwd: directory, marker, appServer: () => process.pid,
    pluginData: directory,
  });
  const unix = join(directory, "relay.sock");
  const socket = new WebSocket(`ws+unix://${unix}:/`);
  try {
    const opened = Promise.withResolvers<void>();
    socket.onopen = () => opened.resolve();
    socket.onerror = () => opened.reject(new Error("terminal disconnected"));
    await opened.promise;
    const packets: unknown[] = [];
    const call = async (id: number, method: string, params: object) => {
      const reply = Promise.withResolvers<void>();
      socket.onmessage = ({ data }) => {
        const packet = JSON.parse(String(data));
        if (packet.id === id && !packet.method) reply.resolve();
        else packets.push(packet);
      };
      socket.send(JSON.stringify({ id, method, params }));
      await reply.promise;
    };
    await call(10, "initialize", { clientInfo: { name: "terminal", version: "0" } });
    await call(11, "thread/start", {
      config: { tools: { experimental_request_user_input: { enabled: true } }, safe: 1 },
    });
    const question = async () =>
      (await fetch("http://localhost/side-question", {
        unix, method: "POST", body: JSON.stringify({ thread }),
      })).status;
    expect(await question()).toBe(204);
    holdConfiguration = true;
    const earlier = question();
    const release = await configuration.promise;
    await call(15, "thread/unsubscribe", { threadId: thread });
    const resumed = call(16, "thread/resume", { threadId: thread });
    const finish = await resume.promise;
    expect(await question()).toBe(409);
    release();
    const crossed = await earlier;
    finish();
    await resumed;
    expect(await question()).toBe(204);
    expect(crossed).toBe(409);
    await call(12, "turn/start", { threadId: thread });
    expect(threadConfigs).toEqual([{ safe: 1 }]);
    expect(packets).toContainEqual({ id: 0, method: command, params: { threadId: thread, turnId: turn, ...cmd } });
    const journal = join(directory, `${thread}.approvals.jsonl`);
    const pending = JSON.parse(readFileSync(journal, "utf8")).approval;
    const decision = {
      v: 1, type: "tool-approval", sessionId: thread, requestId: pending.id,
      turnId: turn, decision: "deny", actor,
    };
    const post = async (overrides: object) => {
      const response = await fetch("http://localhost/approval", {
        unix,
        method: "POST",
        body: JSON.stringify({ thread, marker, decision, ...overrides }),
      });
      return response.status;
    };
    expect(await post({ marker: "wrong" })).toBe(409);
    expect(await post({ decision: { ...decision, sessionId: other } })).toBe(409);
    expect(await post({ decision: { ...decision, type: "chat" } })).toBe(409);
    expect(await post({})).toBe(409);
    const nonce = "a".repeat(24);
    const fake = Bun.serve({
      unix: join(directory, `r-${nonce}`),
      fetch: () => Response.json(decision),
    });
    try {
      const unrelated = await fetch("http://localhost/inbox", {
        method: "POST",
        unix,
        body: JSON.stringify({
          thread, directory: join(directory, "codex-inbox", thread), standbyPid: process.pid, marker,
        }),
      });
      expect(unrelated.status).toBe(409);
      expect(await post({ nonce, pid: process.pid })).toBe(409);
      expect(responses).toEqual([]);
    } finally {
      await fake.stop(true);
    }
    const dist = join(directory, "runtime", "fixture", "dist");
    mkdirSync(dist, { recursive: true });
    const registry = join(directory, "codex-servers", String(process.pid));
    mkdirSync(registry, { recursive: true });
    const inbox = await fetch("http://localhost/inbox", {
      method: "POST", unix,
      body: JSON.stringify({ thread, directory: join(directory, "codex-inbox", thread) }),
    });
    expect(inbox.status).toBe(204);
    const entry = join(dist, "envoy-channel.js");
    writeFileSync(entry, `
      const { input, mode, depth = 0 } = await Bun.stdin.json();
      const nonce = crypto.randomUUID().replaceAll("-", "").slice(0, 24);
      const fs = require("node:fs");
      const registry = mode === "foreign"
        ? ${JSON.stringify(join(directory, "foreign", "codex-servers", String(process.pid)))}
        : ${JSON.stringify(registry)};
      fs.mkdirSync(registry, { recursive: true });
      const publish = seq => {
        const stat = fs.readFileSync("/proc/self/stat", "utf8");
        const started = stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19];
        fs.writeFileSync(registry + "/" + seq + ".json",
          JSON.stringify({ pid: process.pid, started, standby: depth > 0 }));
      };
      if (["successor", "unbound", "unelected", "early", "legacy"].includes(mode)) {
        const app = ${process.pid};
        const stat = fs.readFileSync("/proc/" + app + "/stat", "utf8");
        const started = stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19];
        if (depth && mode !== "legacy" && !(depth === 1 && mode === "unbound")) {
          const thread = input.sessionId;
          const registration = await fetch("http://localhost/inbox", {
            method: "POST", unix: ${JSON.stringify(unix)},
            body: JSON.stringify(mode === "early" ? { standbyPid: process.pid } : {
              thread, directory: ${JSON.stringify(directory)} + "/codex-inbox/" + thread,
              standbyPid: process.pid
            }),
          });
          if (!registration.ok || mode === "early") {
            console.log(registration.status);
            process.exit(0);
          }
        }
        if (depth < (mode === "legacy" ? 1 : 2)) {
          if (depth && mode === "unelected") {
            const parent = fs.readFileSync("/proc/" + process.ppid + "/stat", "utf8");
            fs.writeFileSync(registry + "/1.json", JSON.stringify({
              pid: process.ppid, started: parent.slice(parent.lastIndexOf(")") + 2).split(" ")[19],
            }));
            publish(2);
          } else if (depth) publish(1);
          const next = Bun.spawn([process.execPath, process.argv[1], "--codex-standby", String(app), started], {
            cwd: ${JSON.stringify(join(directory, "runtime", "fixture"))},
            stdin: new TextEncoder().encode(JSON.stringify({ input, mode, depth: depth + 1 })),
            stdout: "inherit", stderr: "inherit",
          });
          process.exit(await next.exited);
        }
      }
      publish(mode === "sibling" ? 2 : 1);
      let reads = 0;
      const server = Bun.serve({
        unix: ${JSON.stringify(directory)} + "/r-" + nonce,
        fetch: () => {
          if (++reads === 2) fs.writeFileSync(registry + "/both-read", "ready");
          if (mode === "legacy") fs.writeFileSync(registry + "/legacy-read", "read");
          if (mode === "replaced") {
            fs.unlinkSync(registry + "/1.json");
            fs.writeFileSync(registry + "/challenged", "old owner returned an instruction");
            publish(3);
          }
          return Response.json(input);
        }
      });
      const ask = () => fetch("http://localhost/approval", {
        method: "POST",
        unix: ${JSON.stringify(unix)},
        body: JSON.stringify({thread: input.sessionId, nonce, pid: process.pid}),
      });
      const [answer, other] = await Promise.all([ask(), mode === "successor" ? ask() : undefined]);
      if (other) fs.writeFileSync(registry + "/second-answer", String(other.status));
      await server.stop(true);
      console.log(answer.status);
    `);
    const respond = async (input: object, mode = "elected") => {
      const program = mode === "foreign" ? join(directory, "foreign", "runtime", "fixture", "dist", "envoy-channel.js") : entry;
      if (mode === "foreign") {
        mkdirSync(join(directory, "foreign", "runtime", "fixture", "dist"), { recursive: true });
        writeFileSync(program, readFileSync(entry));
      }
      const child = Bun.spawn([process.execPath, program, "--host", "codex"], {
        stdin: new TextEncoder().encode(JSON.stringify({ input, mode })), stdout: "pipe", stderr: "inherit",
      });
      const text = await new Response(child.stdout).text();
      expect(await child.exited).toBe(0);
      return Number(text);
    };
    // An identical child can present a real socket and win a private election
    // of its own. Neither that election nor its chosen inbox is authoritative.
    const foreign = await fetch("http://localhost/inbox", {
      method: "POST", unix,
      body: JSON.stringify({ thread, directory: join(directory, "foreign", "codex-inbox", thread) }),
    });
    expect(await respond(decision, "foreign")).toBe(409);
    expect(foreign.status).toBe(409);
    expect(responses).toEqual([]);
    // The sibling runs exactly the same binary, bundle, arguments and socket
    // service as the owner. Its only difference is the election sequence.
    const holder = Bun.spawn([process.execPath, entry, "--host", "codex"], {
      stdin: "pipe", stdout: "pipe", stderr: "inherit",
    });
    const stat = readFileSync(`/proc/${holder.pid}/stat`, "utf8");
    const started = stat.slice(stat.lastIndexOf(")") + 2).split(" ")[19];
    writeFileSync(join(registry, "1.json"), JSON.stringify({ pid: holder.pid, started }));
    try {
      expect(await respond(decision, "sibling")).toBe(409);
      expect(responses).toEqual([]);
    } finally {
      holder.stdin.write(JSON.stringify({ input: { ...decision, sessionId: other }, mode: "elected" }));
      await holder.stdin.end();
      expect(Number(await new Response(holder.stdout).text())).toBe(409);
      expect(await holder.exited).toBe(0);
    }
    expect(await respond(decision, "replaced")).toBe(409);
    expect(readFileSync(join(registry, "challenged"), "utf8")).toBe("old owner returned an instruction");
    expect(responses).toEqual([]);
    // The first standby can retire while a prompt arrives. Its replacement
    // must prove the parent's binding even if it wins the election itself.
    expect(await respond(decision, "unbound")).toBe(409);
    expect(await respond(decision, "unelected")).toBe(409);
    expect(responses).toEqual([]);
    expect(await respond({ ...decision, sessionId: other }, "early")).toBe(204);
    expect(await respond({ ...decision, sessionId: other })).toBe(409);
    expect(responses).toEqual([]);
    expect(await respond(decision)).toBe(204);
    socket.send(JSON.stringify({ id: 0, result: { decision: "accept" } }));
    await call(13, "thread/read", { threadId: thread });
    expect(await post({})).toBe(409);
    expect(responses).toEqual([{ id: 0, result: { decision: "decline" } }]);
    expect(connections).toBe(1);
    const last = readFileSync(journal, "utf8").trimEnd().split("\n").at(-1)!;
    expect(JSON.parse(last).approval).toEqual({ ...pending, state: "denied", decider: actor });
    const stop = { v: 1, sessionId: thread, type: "interrupt", turnId: turn };
    // Earlier plugins interpret 409 as proof that the turn has ended.
    expect(await respond(stop, "legacy")).toBe(403);
    expect(existsSync(join(registry, "legacy-read"))).toBe(false);
    expect(responses).toHaveLength(1);
    expect(await respond({ ...stop, turnId: "stale" })).toBe(409);
    const bothRead = Promise.withResolvers<void>();
    const watcher = watch(registry, (_, name) => {
      if (name === "both-read") bothRead.resolve();
    });
    const answer = respond(stop, "successor");
    try {
      expect(await Promise.race([answer, interrupted.promise])).toBeUndefined();
      expect(await Promise.race([answer, bothRead.promise])).toBeUndefined();
    } finally {
      watcher.close();
    }
    expect(await Promise.race([answer, call(14, "thread/read", {})])).toBeUndefined();
    complete.resolve();
    if (["distinct", "reuse", "prior-large-item", "parallel", "late-append", "write-stdin"].includes(variant)) {
      expect(await Promise.race([answer, verifying.promise])).toBeUndefined();
      expect(terminated).toEqual([{ threadId: thread, processId: foreground.processId }]);
      terminalGone.resolve();
      expect(await answer).toBe(204);
      expect(readFileSync(join(registry, "second-answer"), "utf8")).toBe("204");
    } else {
      terminalGone.resolve();
      const status = await answer;
      expect(terminated).toEqual([]);
      expect(status).toBe(503);
      expect(readFileSync(join(registry, "second-answer"), "utf8")).toBe("503");
      expect(interruptCount).toBe(1);
      expect(starts).toHaveLength(0);
      if (variant !== "fresh-after-unknown") return;
    }
    expect(interruptCount).toBe(1);
    expect(await respond(stop)).toBe(409);
    expect(starts).toHaveLength(0);
    const fresh = await fetch("http://localhost/queue", {
      unix, method: "POST",
      body: JSON.stringify({ thread, text: "next prompt", messageId: queued.clientUserMessageId }),
    });
    expect(fresh.status).toBe(204);
    await call(17, "thread/read", { threadId: thread });
    expect(starts).toEqual([{ threadId: thread, queuedSubmissionId: queued.id }]);
  } finally {
    socket.close();
    relay.close();
    app.stop(true);
    rmSync(directory, { recursive: true, force: true });
  }
});

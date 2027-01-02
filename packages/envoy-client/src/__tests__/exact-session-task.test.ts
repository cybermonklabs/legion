import { expect, test } from "bun:test";
import { createEnvoyClient } from "../transport";

const sender = "ses_enrolled";
const recipient = "ses_target";
const body = "Do the scoped work.";
const call = "toolu_exact_1";

test("a task calls only the dedicated listener route with the unchanged session and call id", async () => {
  const seen: { path: string; body: unknown }[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://envoy.test",
    async fetch(input, init) {
      const url = new URL(input instanceof Request ? input.url : input);
      seen.push({ path: url.pathname, body: JSON.parse(String(init?.body)) });
      return Response.json({ error: "not found" }, { status: 404 });
    },
  });
  await expect(client.sendTask({ sourceSessionID: sender, targetSessionID: recipient, message: body, callID: call })).rejects.toThrow();
  expect(seen).toEqual([
    {
      path: "/v1/messages/task",
      body: { source_session: sender, target_session: recipient, message: body, call_id: call, delivery: "task" },
    },
  ]);
});

test("an absent task receipt cannot turn an older answer into a successful task", async () => {
  const client = createEnvoyClient({
    baseUrl: "http://envoy.test",
    async fetch() {
      return Response.json({ recipient, event_id: "ordinary-send", state: "connected" });
    },
  });
  await expect(client.sendTask({ sourceSessionID: sender, targetSessionID: recipient, message: body, callID: call })).rejects.toThrow();
});

test("a task the listener stored as an ordinary message resolves with that delivery", async () => {
  const taskID = `agent-task-${"c".repeat(64)}`;
  const client = createEnvoyClient({
    baseUrl: "http://envoy.test",
    async fetch() {
      return Response.json({ task_id: taskID, recipient, delivery: "message" });
    },
  });
  await expect(client.sendTask({ sourceSessionID: sender, targetSessionID: recipient, message: body, callID: call }))
    .resolves.toEqual({ task_id: taskID, recipient, delivery: "message" });
});

test("a recipient's receipt for a stored message never confirms a native task", async () => {
  const taskID = `agent-task-${"d".repeat(64)}`;
  const access = { session_id: recipient, client_instance_id: "receiver-instance", task_id: taskID, receive_key: "b".repeat(64) };
  const client = createEnvoyClient({
    baseUrl: "http://envoy.test",
    async fetch() {
      return Response.json({ task_id: taskID, recipient, delivery: "message" });
    },
  });
  await expect(client.receiptTask({ ...access, offer_id: "offer", outcome: "agent-task-accepted" }, () => false))
    .rejects.toThrow("the native task receipt does not match the claim");
});

test("an old plain send has no delivery discriminator and still calls the original listener route", async () => {
  const seen: unknown[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://envoy.test",
    async fetch(input, init) {
      const url = new URL(input instanceof Request ? input.url : input);
      seen.push(url.pathname, JSON.parse(String(init?.body)));
      return Response.json({ error: "stopped" }, { status: 404 });
    },
  });
  await expect(client.send({ sourceSessionID: sender, targetSessionID: recipient, message: body, idempotencyKey: call })).rejects.toThrow();
  expect(seen).toEqual([
    "/v1/messages/send",
    { source: "agent", source_session: sender, target_session: recipient, message: body, idempotency_key: call },
  ]);
});

test("checking a missing task never retries as a first send", async () => {
  const seen: string[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://envoy.test",
    async fetch(input) {
      const url = new URL(input instanceof Request ? input.url : input);
      seen.push(url.pathname + url.search);
      return Response.json({ error: "no matching previous native task" }, { status: 404 });
    },
  });
  await expect(client.sendTask({
    sourceSessionID: sender, targetSessionID: recipient, message: body, callID: call, checkOnly: true,
  })).rejects.toThrow("no matching previous native task");
  expect(seen).toEqual(["/v1/messages/task?check=1"]);
});

test("claim and receipt stay on the authenticated exact session and its offer", async () => {
  const taskID = `agent-task-${"a".repeat(64)}`;
  const instance = "receiver-instance";
  const access = { session_id: recipient, client_instance_id: instance, task_id: taskID, receive_key: "b".repeat(64) };
  const settlement = { ...access, offer_id: "offer", outcome: "agent-task-accepted" as const };
  const seen: { path: string; body: unknown }[] = [];
  const client = createEnvoyClient({
    baseUrl: "http://envoy.test",
    async fetch(input, init) {
      const { pathname } = new URL(input instanceof Request ? input.url : input);
      seen.push({ path: pathname, body: JSON.parse(String(init?.body)) });
      return pathname.endsWith("/claim")
        ? Response.json({
            target_session: recipient, source_session: sender, message: body, call_id: call,
            delivery: "task", task_id: taskID, instance, read_only: true, offer_id: "offer",
          })
        : Response.json({ task_id: taskID, recipient, delivery: "task" });
    },
  });
  await expect(client.claimTask(access, () => true)).rejects.toThrow();
  expect(seen).toEqual([]);
  await expect(client.claimTask(access, () => false)).resolves.toMatchObject({ task_id: taskID, read_only: true });
  await expect(client.receiptTask(settlement, () => false)).resolves.toMatchObject({ task_id: taskID });
  expect(seen).toEqual([
    { path: "/v1/messages/task/claim", body: access },
    { path: "/v1/messages/task/receipt", body: settlement },
  ]);
});

import { expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { settled } from "@legion/test-fixtures/wait";
import { consumerDelivery } from "../../test/subscribe-answer";
import { createEnvoyClient, EnvoyApiError, type SubscribeInput } from "../transport";

const TOPIC = "notifications.team.ordered";
const subscription = (sessionID: string): SubscribeInput => ({
  sessionID,
  directory: "/work",
  topics: [TOPIC],
  port: 0,
  title: "",
  driving: false,
  delivery: { consumer: true, epoch: "epoch-1", resume: { stream_id: "stream-1", seq: 41 } },
  plugin: { name: "@sjawhar/pi-envoy", version: "11.0.0" },
});
const accepted = (sessionID: string) => Response.json({
  session_id: sessionID,
  machine_id: "host-a",
  dir: "/work",
  topics: [TOPIC],
  delivery: consumerDelivery(sessionID),
});

test("interest-order integration: client instances share the session queue and draw increasing orders only when their calls leave it", async () => {
  const reached = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const sent: { path: string; order: number }[] = [];
  const sessionID = "ses_order_integration_queue";
  const fetch = async (input: string | URL | Request, init?: RequestInit) => {
    const path = new URL(String(input)).pathname;
    sent.push({ path, order: JSON.parse(String(init?.body)).interest_order });
    if (sent.length === 1) {
      reached.resolve();
      await release.promise;
    }
    return path.endsWith("/subscribe") ? accepted(sessionID) : new Response("ok");
  };
  const first = createEnvoyClient({ baseUrl: "http://listener", fetch });
  const second = createEnvoyClient({ baseUrl: "http://listener", fetch });
  const subscribing = first.subscribe(subscription(sessionID));
  await settled("the first client's subscribe", reached.promise);
  let removalFinished = false;
  const removing = second.unsubscribe({ sessionID, topics: [TOPIC] }).then(() => {
    removalFinished = true;
  });
  await turn();
  const whileHeld = { calls: sent.length, removalFinished };
  release.resolve();
  await Promise.all([subscribing, removing]);
  expect(whileHeld).toEqual({ calls: 1, removalFinished: false });
  expect(sent.map(({ path }) => path)).toEqual(["/v1/interests/subscribe", "/v1/interests/unsubscribe"]);
  expect(sent.every(({ order }) => Number.isSafeInteger(order))).toBe(true);
  expect(sent[1]?.order).toBeGreaterThan(sent[0]?.order ?? Infinity);
});

test("interest-order integration: an unsubscribe through another client invalidates the process-wide unchanged subscribe number", async () => {
  const sessionID = "ses_order_integration_cache";
  const orders: number[] = [];
  const fetch = async (input: string | URL | Request, init?: RequestInit) => {
    orders.push(JSON.parse(String(init?.body)).interest_order);
    return new URL(String(input)).pathname.endsWith("/subscribe") ? accepted(sessionID) : new Response("ok");
  };
  const first = createEnvoyClient({ baseUrl: "http://listener", fetch });
  const second = createEnvoyClient({ baseUrl: "http://listener", fetch });
  const input = subscription(sessionID);
  await first.subscribe(input);
  await first.subscribe({ ...input, registrationProof: "P".repeat(43) });
  await second.unsubscribe({ sessionID, topics: [TOPIC] });
  await first.subscribe(input);
  expect(orders.every(Number.isSafeInteger)).toBe(true);
  expect(orders[1]).toBe(orders[0]);
  expect(orders[2]).toBeGreaterThan(orders[1] ?? Infinity);
  expect(orders[3]).toBeGreaterThan(orders[2] ?? Infinity);
});

test("interest-order integration: a superseded removal is refused once and only the next call draws above the stored order", async () => {
  const sessionID = "ses_order_integration_refused";
  const orders: number[] = [];
  const stored = Date.now() * 1000 + 3_600_000_000;
  const client = createEnvoyClient({
    baseUrl: "http://listener",
    fetch: async (_input, init) => {
      orders.push(JSON.parse(String(init?.body)).interest_order);
      return orders.length === 1
        ? Response.json({ error: "newer call stands", reason: "interest_order_superseded", stored_order: stored }, { status: 409 })
        : new Response("ok");
    },
  });
  const refused = await client.unsubscribe({ sessionID, topics: [TOPIC] }).catch((error: unknown) => error);
  expect(refused).toBeInstanceOf(EnvoyApiError);
  expect(orders).toHaveLength(1);
  await client.unsubscribe({ sessionID, topics: [TOPIC] });
  expect(orders).toHaveLength(2);
  expect(orders[1]).toBeGreaterThan(stored);
});

import { afterEach, expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { reconnectAfterFlush } from "../nats-reconnect";
import { type CountingNatsServer, startCountingNats } from "./counting-nats-server";

const ended: (() => unknown)[] = [];
afterEach(async () => {
  for (const end of ended.splice(0).reverse()) await end();
});

async function connected(
  reconnectTimeWait = 10
): Promise<{ nc: NatsConnection; server: CountingNatsServer }> {
  const server = await startCountingNats();
  ended.push(server.stop);
  const nc = await connect({ servers: server.url, reconnectTimeWait, reconnectJitter: 0 });
  ended.push(() => nc.close());
  return { nc, server };
}

async function msOf(run: () => Promise<unknown>): Promise<number> {
  const started = performance.now();
  await run();
  return performance.now() - started;
}

test("a path that answers nothing holds the reconnect back for the bound, and no longer", async () => {
  const { nc, server } = await connected();
  server.pause();
  nc.publish("a.b", "x");
  const waited = await msOf(() => reconnectAfterFlush(nc, () => true, 200));
  expect(waited).toBeGreaterThanOrEqual(190);
  await until("the reconnect", () => server.connections() === 2);
});

test("a stream that never pauses does not hold the reconnect back until the bound", async () => {
  const { nc, server } = await connected();
  const pump = setInterval(() => nc.publish("a.b", "row"), 1);
  ended.push(() => clearInterval(pump));
  const flush = nc.flush.bind(nc);
  nc.flush = async () => {
    await flush();
    nc.publish("a.b", "row");
  };
  await reconnectAfterFlush(nc, () => true, 60_000);
  await until("the reconnect", () => server.connections() === 2);
});

test("a connection that is down is not waited for", async () => {
  const { nc, server } = await connected(60_000);
  const down = (async () => {
    for await (const status of nc.status()) if (status.type === "disconnect") return;
  })();
  server.dropAll();
  await down;
  expect(await msOf(() => reconnectAfterFlush(nc, () => true, 10_000))).toBeLessThan(1_000);
});

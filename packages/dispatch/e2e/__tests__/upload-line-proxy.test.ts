import { afterEach, expect, test } from "bun:test";
import { connect, createServer, type Server, type Socket } from "node:net";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { until } from "@legion/test-fixtures/wait";

import { stepBytes } from "../tools/upload-line/kit";
import { type LineProxy, startProxy } from "../tools/upload-line/proxy";

// The proxy of the upload line (e2e/tools/upload-line/proxy.ts), which INFRA-5478's check `k-e2e`
// puts each upload to a real Dispatch through. What the check reads off it is its line: it
// forwards a connection's bytes at its rate and no faster, carries what comes back as it comes,
// and forwards no more of a connection than its stop. Each row starts a target and a proxy of its
// own, on a loopback address of its own, and closes them after.

const KiB = 1 << 10;
const MiB = 1 << 20;

const opened: { close(): unknown }[] = [];

afterEach(async () => {
  for (const held of opened.splice(0).reverse()) await held.close();
});

/** A TCP server that counts the bytes it takes, answers `took <n>` once it holds `answerAt` of
 *  them, and says whether its connection has closed. */
async function target(host: string, answerAt?: number) {
  let received = 0;
  let closed = false;
  const sockets = new Set<Socket>();
  const server: Server = createServer((socket) => {
    sockets.add(socket);
    socket.on("error", () => {});
    socket.on("close", () => {
      closed = true;
    });
    socket.on("data", (chunk: Buffer) => {
      received += chunk.length;
      if (received === answerAt) socket.write(`took ${received}\n`);
    });
  });
  const { promise, resolve } = Promise.withResolvers<void>();
  server.listen(0, host, () => resolve());
  await promise;
  const address = server.address();
  if (address === null || typeof address === "string") throw new Error("the target has no port");
  const made = {
    port: address.port,
    received: () => received,
    closed: () => closed,
    close() {
      for (const socket of sockets) socket.destroy();
      server.close();
    },
  };
  opened.push(made);
  return made;
}

async function proxyTo(host: string, port: number, rate: number, stopAfter?: number) {
  const proxy: LineProxy = await startProxy({ to: { host, port }, rate, stopAfter, host });
  opened.push(proxy);
  return proxy;
}

/** A client of the proxy, which keeps what comes back to it. */
function clientOf(proxy: LineProxy) {
  const socket = connect(proxy.port, proxy.host);
  socket.on("error", () => {});
  let back = "";
  socket.on("data", (chunk: Buffer) => {
    back += chunk.toString();
  });
  opened.push({ close: () => socket.destroy() });
  return { socket, back: () => back };
}

test("the proxy forwards a connection's bytes at its rate and no faster, and what comes back as it comes", async () => {
  const host = loopbackHost();
  const rate = 2 * MiB;
  const size = MiB + 256 * KiB;
  const answered = await target(host, size);
  const proxy = await proxyTo(host, answered.port, rate);
  const client = clientOf(proxy);

  const sentAt = Date.now();
  client.socket.write(Buffer.alloc(size, 97));
  await until("the target's answer through the proxy", () => client.back() === `took ${size}\n`);

  expect(answered.received()).toBe(size);
  const [connection] = proxy.connections;
  expect(connection).toMatchObject({
    connection: 1,
    forwarded: size,
    returned: `took ${size}\n`.length,
    stoppedAt: null,
  });
  // No faster than its rate: the last byte went no sooner than the line takes to carry all of
  // them but the one step it carries at a time, and the megabyteth no sooner than the line takes
  // to carry the megabyte but that step.
  expect((connection.lastForwardAt ?? Number.NaN) - sentAt).toBeGreaterThanOrEqual(
    ((size - stepBytes(rate)) * 1000) / rate
  );
  expect((connection.megabyteAt ?? Number.NaN) - sentAt).toBeGreaterThanOrEqual(
    ((MiB - stepBytes(rate)) * 1000) / rate
  );
  expect(connection.megabyteAt ?? Number.NaN).toBeLessThanOrEqual(
    connection.lastForwardAt ?? Number.NaN
  );
});

test("the proxy forwards no more of a connection than its stop, and the target gets that much and no more", async () => {
  const host = loopbackHost();
  const stopAfter = 100 * KiB;
  const held = await target(host);
  const proxy = await proxyTo(host, held.port, 4 * MiB, stopAfter);
  const client = clientOf(proxy);

  client.socket.write(Buffer.alloc(MiB, 97));
  await until("the proxy's stop", () => (proxy.connections[0]?.stoppedAt ?? null) !== null);
  expect(proxy.connections[0]).toMatchObject({ forwarded: stopAfter, closedAt: null });
  await until("the stop's bytes at the target", () => held.received() === stopAfter);

  // Closing the proxy closes the connection it held, and the target's count is then final.
  await proxy.close();
  await until("the held connection closed at the target", () => held.closed());
  expect(held.received()).toBe(stopAfter);
});

test("a stop set while the proxy runs holds each connection it takes from then on, and none it held already", async () => {
  const host = loopbackHost();
  const stopAfter = 100 * KiB;
  const held = await target(host);
  const proxy = await proxyTo(host, held.port, 4 * MiB);
  const before = clientOf(proxy);
  before.socket.write(Buffer.alloc(200 * KiB, 97));
  await until("the first connection's bytes forwarded", () => {
    return proxy.connections[0]?.forwarded === 200 * KiB;
  });

  proxy.stopEach(stopAfter);
  const after = clientOf(proxy);
  after.socket.write(Buffer.alloc(MiB, 97));
  await until(
    "the later connection's stop",
    () => (proxy.connections[1]?.stoppedAt ?? null) !== null
  );
  expect(proxy.connections[1]).toMatchObject({ forwarded: stopAfter });

  before.socket.write(Buffer.alloc(200 * KiB, 97));
  await until("the earlier connection forwarding on past the stop", () => {
    return proxy.connections[0]?.forwarded === 400 * KiB;
  });
  expect(proxy.connections[0]?.stoppedAt).toBeNull();
});

import type { NatsConnection } from "@nats-io/nats-core";
import {
  Kind,
  NatsConnectionImpl,
  type ParserEvent,
  ProtocolHandler,
} from "@nats-io/nats-core/internal";
import { connect } from "@nats-io/transport-node";
import { connectNats, NATS_DIAL_PLAN, natsConnectionOptions } from "../src/nats-connection";

const { NATS_TEST_URL: url, NATS_TEST_URL2: secondUrl, NATS_TEST_SEED: testSeed } = process.env;
if (url === undefined || testSeed === undefined) {
  throw new Error("NATS_TEST_URL and NATS_TEST_SEED are required");
}
const seed: string = testSeed;

/**
 * The `connect_urls` of every INFO each connection's server sent, read as the parser hands the
 * INFO over: nats.js drops them from the INFO it keeps for a connection that ignores cluster
 * updates (protocol.js `parseInfo`), so `nc.info` never shows what such a session was told.
 */
const advertisements = new WeakMap<ProtocolHandler, Set<string>>();
const dispatch = ProtocolHandler.prototype.push;
ProtocolHandler.prototype.push = function (this: ProtocolHandler, event: ParserEvent): void {
  if (event.kind === Kind.INFO && event.data !== undefined) {
    const info: unknown = JSON.parse(new TextDecoder().decode(event.data));
    if (typeof info === "object" && info !== null && "connect_urls" in info) {
      const told = advertisements.get(this) ?? new Set<string>();
      if (Array.isArray(info.connect_urls)) {
        for (const listen of info.connect_urls) told.add(listen);
      }
      advertisements.set(this, told);
    }
  }
  dispatch.call(this, event);
};

async function open(server: string): Promise<NatsConnection> {
  return connectNats(
    connect,
    {
      ...natsConnectionOptions({
        servers: [server],
        name: "transport-test",
        credential: { kind: "seed", seed: { value: seed, source: "test" } },
      }),
      // The discovery-following control alone departs from the production options.
      ...(process.env.NATS_TEST_DISCOVERY === "1"
        ? {
            ignoreClusterUpdates: false,
            reconnectTimeWait: 100,
            reconnectJitter: 0,
            noRandomize: true,
          }
        : {}),
      // A loaded runner can take seconds for TLS and the WebSocket upgrade through the test route.
      timeout: 5_000,
    },
    { ...NATS_DIAL_PLAN, budgetMs: 5_000 }
  );
}

async function within<T>(promise: Promise<T>, milliseconds: number, message: string): Promise<T> {
  const { promise: expired, reject } = Promise.withResolvers<never>();
  const timer = setTimeout(() => reject(new Error(message)), milliseconds);
  try {
    return await Promise.race([promise, expired]);
  } finally {
    clearTimeout(timer);
  }
}

async function deliver(nc: NatsConnection): Promise<void> {
  const subject = `transport.test.${crypto.randomUUID().replaceAll("-", "")}`;
  const sub = nc.subscribe(subject);
  await nc.flush();
  const advertised = process.env.NATS_TEST_ADVERTISEMENT;
  if (advertised !== undefined) {
    if (!(nc instanceof NatsConnectionImpl)) {
      throw new Error("the NATS connection has no server list");
    }
    const deadline = performance.now() + 10_000;
    while (
      advertisements.get(nc.protocol)?.has(advertised) !== true &&
      performance.now() < deadline
    ) {
      await Bun.sleep(25);
    }
    if (advertisements.get(nc.protocol)?.has(advertised) !== true) {
      throw new Error("the server did not advertise its alternate address");
    }
    const listed = nc.protocol.servers.getServers().some((server) => server.listen === advertised);
    if (listed !== (process.env.NATS_TEST_DISCOVERY === "1")) {
      throw new Error("the NATS client did not apply the requested discovery setting");
    }
  }
  const restarting = process.env.NATS_TEST_SERVER_RESTART === "1";
  if (restarting || process.env.NATS_TEST_RECONNECT === "1") {
    const configuredServer = nc.getServer();
    const reconnected = (async () => {
      for await (const status of nc.status()) {
        if (status.type === "reconnect") return;
      }
      throw new Error("NATS connection closed before reconnecting");
    })();
    if (restarting) console.log("connected");
    else await nc.reconnect();
    const closed = nc.closed().then(() => {
      throw new Error("NATS connection closed before reconnecting");
    });
    await within(Promise.race([reconnected, closed]), 20_000, "NATS did not reconnect");
    if (restarting && nc.getServer() !== configuredServer) {
      throw new Error("NATS reconnected to a different server");
    }
  }
  nc.publish(subject, "delivered");
  const received = await within(
    sub[Symbol.asyncIterator]().next(),
    2_000,
    "NATS message was not delivered"
  );
  if (received.done || received.value.string() !== "delivered") {
    throw new Error("NATS returned the wrong message");
  }
  sub.unsubscribe();
}

const results = await Promise.allSettled(
  [url, ...(secondUrl === undefined ? [] : [secondUrl])].map(open)
);
const connections = results.flatMap((result) =>
  result.status === "fulfilled" ? [result.value] : []
);
try {
  const failure = results.find((result) => result.status === "rejected");
  if (failure?.status === "rejected") throw failure.reason;
  await Promise.all(connections.map(deliver));
  console.log("delivered");
} finally {
  await Promise.all(connections.map((nc) => nc.close()));
}

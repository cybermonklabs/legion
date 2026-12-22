import { connect, type NatsConnection, StringCodec } from "nats";
import { NatsConnectionImpl } from "nats/lib/nats-base-client/nats";
import { connectNats, NATS_DIAL_PLAN, natsConnectionOptions } from "../src/nats-connection";

const { NATS_TEST_URL: url, NATS_TEST_URL2: secondUrl, NATS_TEST_SEED: testSeed } = process.env;
if (url === undefined || testSeed === undefined) {
  throw new Error("NATS_TEST_URL and NATS_TEST_SEED are required");
}
const seed: string = testSeed;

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
    const deadline = performance.now() + 10_000;
    while (nc.info?.connect_urls?.includes(advertised) !== true && performance.now() < deadline) {
      await Bun.sleep(25);
    }
    if (nc.info?.connect_urls?.includes(advertised) !== true) {
      throw new Error("the server did not advertise its alternate address");
    }
    if (!(nc instanceof NatsConnectionImpl)) {
      throw new Error("the NATS connection has no server list");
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
  nc.publish(subject, StringCodec().encode("delivered"));
  const received = await within(
    sub[Symbol.asyncIterator]().next(),
    2_000,
    "NATS message was not delivered"
  );
  if (received.done || StringCodec().decode(received.value.data) !== "delivered") {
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

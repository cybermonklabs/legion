import { afterEach, describe, expect, test } from "bun:test";
import { settled, until } from "@legion/test-fixtures/wait";
import { type NatsConnection, nkeys } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { natsConnectionOptions, natsDialedAddress } from "../nats-connection";
import { type FakeNatsBehaviour, type FakeNatsServer, startFakeNats } from "./fake-nats-server";

const user = nkeys.createUser();
const seed = { value: new TextDecoder().decode(user.getSeed()), source: "test" };

describe("natsConnectionOptions without a credential the auth service decides (R12)", () => {
  // If this test fails because it is brittle, delete it.
  test("a seeded connection gives up on a repeated refusal, as at the merge base", () => {
    const options = natsConnectionOptions({
      servers: ["nats://127.0.0.1:4222"],
      name: "test",
      credential: { kind: "seed", seed },
    });
    expect(options.ignoreAuthErrorAbort).not.toBe(true);
    expect(options.reconnectDelayHandler).toBeUndefined();
    expect(options.reconnectTimeWait).toBe(2_000);
  });

  // If this test fails because it is brittle, delete it.
  test("a connection with no credential gives up on a repeated refusal, as at the merge base", () => {
    const options = natsConnectionOptions({
      servers: ["nats://127.0.0.1:4222"],
      name: "test",
      credential: { kind: "none" },
    });
    expect(options.ignoreAuthErrorAbort).not.toBe(true);
    expect(options.reconnectDelayHandler).toBeUndefined();
    expect(options.reconnectTimeWait).toBe(2_000);
  });
});

// The same rule on real nats.js, against a server that refuses chosen reconnects: two
// authorization refusals in a row close the connection, while nats-server's authentication
// timeout, which says a CONNECT came late rather than that the credential was refused, neither
// closes it nor counts toward the two (patches/@nats-io%2Fnats-core@3.5.0.patch, `handleAuthError`).
// The reconnect wait is cut to 200 ms; `ignoreAuthErrorAbort` is natsConnectionOptions' own.
describe("a connection with no credential that the server refuses on reconnect, on real nats.js", () => {
  const servers: FakeNatsServer[] = [];
  const connections: NatsConnection[] = [];
  afterEach(async () => {
    for (const nc of connections.splice(0)) await nc.close().catch(() => undefined);
    for (const server of servers.splice(0)) server.stop();
  });

  /** A connection one {@link droppedOnce} dropped, its server, and how it ended. */
  interface Dropped {
    readonly server: FakeNatsServer;
    readonly nc: NatsConnection;
    readonly ended: "reconnected" | "closed";
  }

  /** Connects with no credential to a server whose n-th connection meets `behaviour(n)`, then
   *  drops the connection, and returns once the connection reconnected or closed for good. */
  async function droppedOnce(behaviour: (n: number) => FakeNatsBehaviour): Promise<Dropped> {
    const server = startFakeNats(behaviour);
    servers.push(server);
    const nc = await connect({
      ...natsConnectionOptions({
        servers: [server.url],
        name: "r12-reconnects",
        credential: { kind: "none" },
      }),
      reconnectTimeWait: 200,
      reconnectJitter: 0,
    });
    connections.push(nc);
    let reconnected = false;
    void (async () => {
      for await (const status of nc.status()) if (status.type === "reconnect") reconnected = true;
    })();
    let closed = false;
    void nc.closed().then(() => {
      closed = true;
    });
    server.dropAll();
    const ended = await until(
      "the reconnect, or the close for good",
      (): Dropped["ended"] | undefined =>
        reconnected ? "reconnected" : closed ? "closed" : undefined
    );
    return { server, nc, ended };
  }

  test("keeps reconnecting after an authentication timeout and then one authorization refusal", async () => {
    const { server, nc, ended } = await droppedOnce(
      (n) => (["serve", "refuse", "refuse-authorization"] as const)[n] ?? "serve"
    );
    expect(ended).toBe("reconnected");
    expect(server.connections()).toBe(4);
    expect(nc.isClosed()).toBe(false);
  });

  test("still closes for good at two authorization refusals in a row", async () => {
    const { server, nc, ended } = await droppedOnce(
      (n) => (["serve", "refuse-authorization", "refuse-authorization"] as const)[n] ?? "serve"
    );
    expect(ended).toBe("closed");
    expect(server.connections()).toBe(3);
    const closedWith = await settled("the connection's close", nc.closed());
    expect(
      closedWith instanceof Error ? [closedWith.name, closedWith.message] : closedWith
    ).toEqual(["AuthorizationError", "Authorization Violation"]);
  });
});

test("a WSS session cannot fall back to a TCP or cleartext WebSocket server", () => {
  for (const servers of [
    ["wss://hub.example:443", "nats://hub.example:4222"],
    ["nats://hub.example:4222", "wss://hub.example:443"],
    ["wss://hub.example:443", "ws://hub.example:80"],
  ]) {
    expect(() =>
      natsConnectionOptions({ servers, name: "test", credential: { kind: "seed", seed } })
    ).toThrow();
  }
});

test("the address a WSS dial reaches uses port 443 by default", () => {
  expect(natsDialedAddress("wss://hub.example/")).toEqual({ host: "hub.example", port: 443 });
  expect(natsDialedAddress("wss://hub.example:8443/")).toEqual({ host: "hub.example", port: 8443 });
});

// If this test fails because it is brittle, delete it.
test("WSS reconnects only through configured servers while TCP discovery is unchanged", () => {
  const wss = natsConnectionOptions({
    servers: ["wss://hub.example"],
    name: "test",
    credential: { kind: "seed", seed },
  });
  const tcp = natsConnectionOptions({
    servers: ["nats://hub.example:4222"],
    name: "test",
    credential: { kind: "seed", seed },
  });
  expect(wss.ignoreClusterUpdates).toBe(true);
  expect(tcp.ignoreClusterUpdates).toBeUndefined();
});

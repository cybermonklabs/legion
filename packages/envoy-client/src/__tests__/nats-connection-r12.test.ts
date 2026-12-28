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

describe("a connection with no credential that the server refuses on reconnect, on real nats.js", () => {
  const servers: FakeNatsServer[] = [];
  const connections: NatsConnection[] = [];
  afterEach(async () => {
    for (const nc of connections.splice(0)) await nc.close().catch(() => undefined);
    for (const server of servers.splice(0)) server.stop();
  });

  interface Dropped {
    readonly server: FakeNatsServer;
    readonly nc: NatsConnection;
    readonly ended: "reconnected" | "closed";
  }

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

test("a WSS address that nats.js would dial at another address is refused", () => {
  for (const server of [
    "wss://hub.example/relay?origin=https://other.example/",
    "wss://hub.example/relay?origin=https://hub.example/other",
    "wss://hub.example/a://other.example/x",
  ]) {
    const dialed = () =>
      natsConnectionOptions({
        servers: [server],
        name: "test",
        credential: { kind: "seed", seed },
      });
    expect(dialed).toThrow("must hold no second address");
    expect(natsDialedAddress(server)).toBeUndefined();
  }
});

test("a server address is dialed without the space around it", () => {
  for (const address of ["wss://hub.example/relay?a=b", "nats://hub.example:4222"]) {
    const { servers } = natsConnectionOptions({
      servers: [`\n ${address} \n`],
      name: "test",
      credential: { kind: "seed", seed },
    });
    expect(servers).toEqual([address]);
    expect(natsDialedAddress(`\n ${address} \n`)?.host).toBe("hub.example");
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

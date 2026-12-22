<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
import { afterEach, describe, expect, test } from "bun:test";
import { settled, until } from "@legion/test-fixtures/wait";
import { type NatsConnection, nkeys } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { natsConnectionOptions } from "../nats-connection";
import { type FakeNatsBehaviour, type FakeNatsServer, startFakeNats } from "./fake-nats-server";
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
import { describe, expect, test } from "bun:test";
import { nkeys } from "nats";
import { natsConnectionOptions } from "../nats-connection";
=======
import { describe, expect, test } from "bun:test";
import { nkeys } from "nats";
import { natsConnectionOptions, natsDialedAddress } from "../nats-connection";
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f

// R12 of the auth service's spec (unchanged without the callout): a hub configured with no auth
// service, and clients configured with none, run exactly as they run today. Today (the merge base,
// 1610472cb1) a session that connects with a stored nkey seed, or with no credential, and that the
// hub refuses twice in a row closes for good: nats.js's default, `ignoreAuthErrorAbort: false`
// (options.js `defaultOptions`, acted on in protocol.js `handleAuthError`). No client of slice E1
// presents a credential the auth service decides - the TypeScript broker credential is slice E2's -
// so this option changes only these clients, and only on a hub with no auth service.
//
// Measured at 40c57f5ee5 on nats:2.15.1 (testnats.HubImage at that commit) with static nkey users
// only, the hub restarted without the client's user for 12 s: natsConnectionOptions at the merge
// base closed with 'Authorization Violation' after 2 refusals; at the head it took 6 refusals and
// never closed.
const user = nkeys.createUser();
const seed = { value: new TextDecoder().decode(user.getSeed()), source: "test" };

describe("natsConnectionOptions without a credential the auth service decides (R12)", () => {
  // Each keeps nats.js's own redials too: its default handler, 2 s apart, not the broker token's
  // backoff (`brokerRedialDelays`).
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
<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092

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
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
=======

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
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f

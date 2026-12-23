import { describe, expect, test } from "bun:test";
import { nkeys } from "nats";
import { natsConnectionOptions, natsDialedAddress } from "../nats-connection";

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

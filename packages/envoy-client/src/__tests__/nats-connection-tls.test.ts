import { afterEach, expect, test } from "bun:test";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { settled } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { NATS_NO_TLS_TEXT } from "../errors";
import { connectNats, NATS_DIAL_PLAN, natsConnectionOptions } from "../nats-connection";
import { type Outcome, outcomeOf } from "./driven-dial-clock";
import { type AuthHub, startAuthHub } from "./fake-nats-server";

const hubs: AuthHub[] = [];
const connections: NatsConnection[] = [];
afterEach(async () => {
  for (const nc of connections.splice(0)) await nc.close();
  for (const hub of hubs.splice(0)) hub.stop();
});

function hubWithoutTls(info: Readonly<Record<string, unknown>> = {}): {
  readonly address: string;
  readonly connects: () => number;
} {
  const hub = startAuthHub(true, info);
  hubs.push(hub);
  return { address: new URL(hub.url).host, connects: hub.connects };
}

async function dial(servers: readonly string[]): Promise<Outcome<NatsConnection>> {
  const dialed = await settled(
    `the dial of ${servers.join(", ")}`,
    outcomeOf(
      connect({
        ...natsConnectionOptions({ servers, name: "tls-test", credential: { kind: "none" } }),
        noRandomize: true,
      })
    )
  );
  if (dialed.value !== undefined) connections.push(dialed.value);
  return dialed;
}

test.each(["tls", "TLS"])(
  "a %s:// server that offers no TLS is refused, and is sent no CONNECT",
  async (scheme) => {
    const hub = hubWithoutTls();
    const dialed = await dial([`${scheme}://${hub.address}`]);
    expect(hub.connects()).toBe(0);
    expect(dialed.error?.message).toBe(NATS_NO_TLS_TEXT);
  }
);

test.each([1, "true", {}])(
  "a tls:// server that says tls_available is %p, and starts no TLS, is sent no CONNECT",
  async (tlsAvailable) => {
    const hub = hubWithoutTls({ tls_available: tlsAvailable });
    const dialed = await dial([`tls://${hub.address}`]);
    expect(hub.connects()).toBe(0);
    expect(dialed.value).toBeUndefined();
  }
);

test("one tls:// server in a list keeps the CONNECT from a plain server of the list that offers no TLS", async () => {
  const plain = hubWithoutTls();
  const secure = hubWithoutTls();
  const dialed = await dial([`nats://${plain.address}`, ` tls://${secure.address} `]);
  expect(plain.connects()).toBe(0);
  expect(secure.connects()).toBe(0);
  expect(dialed.error?.message).toBe(NATS_NO_TLS_TEXT);
});

test("two addresses in one entry of the list ask for TLS where one of them does", async () => {
  const plain = hubWithoutTls();
  const secure = hubWithoutTls();
  const dialed = await dial([`tls://${secure.address},nats://${plain.address}`]);
  expect(plain.connects()).toBe(0);
  expect(secure.connects()).toBe(0);
  expect(dialed.error?.message).toBe(NATS_NO_TLS_TEXT);
});

test.each(["nats://", ""])(
  "a list of plain servers, written with %p before the host, connects to one that offers no TLS",
  async (scheme) => {
    const hub = hubWithoutTls();
    const dialed = await dial([`${scheme}${hub.address}`]);
    expect(dialed.error).toBeUndefined();
    expect(hub.connects()).toBe(1);
  }
);

test("a list asks for TLS by the scheme of an address, not by a word in its query", () => {
  const options = natsConnectionOptions({
    servers: ["wss://hub.example.invalid/x?a=1,tls:off"],
    name: "tls-test",
    credential: { kind: "none" },
  });
  expect(options.tls).toBeUndefined();
});

test.each([
  ["is dialled again where the other one is down for a moment", true, 3],
  ["is given up where no server of the list offers any", false, 1],
] as const)("a list with a tls:// server %s", async (_what, down, rounds) => {
  const plain = hubWithoutTls();
  const first = down ? new URL(refusingOrigin()).host : hubWithoutTls().address;
  const servers = [`tls://${first}`, `nats://${plain.address}`];
  let began = 0;
  const failed = await connectNats(
    (options) => {
      began += 1;
      return connect(options);
    },
    {
      ...natsConnectionOptions({ servers, name: "tls-test", credential: { kind: "none" } }),
      noRandomize: true,
    },
    { ...NATS_DIAL_PLAN, budgetMs: Number.POSITIVE_INFINITY },
    { delay: async () => {}, stopped: () => began >= 3 }
  ).then(
    () => undefined,
    (error: Error) => error.message
  );
  expect(failed).toBe(NATS_NO_TLS_TEXT);
  expect(began).toBe(rounds);
  expect(plain.connects()).toBe(0);
});

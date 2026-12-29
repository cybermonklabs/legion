import { afterEach, describe, expect, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  type BrokerNatsCredential,
  followNatsCredential,
  keepNatsCredential,
} from "../nats-credential";
import { type CountingNatsServer, startCountingNats } from "./counting-nats-server";

const ended: (() => unknown)[] = [];
afterEach(async () => {
  for (const end of ended.splice(0).reverse()) await end();
});

async function connected(): Promise<{ nc: NatsConnection; server: CountingNatsServer }> {
  const server = await startCountingNats();
  ended.push(server.stop);
  const nc = await connect({ servers: server.url, reconnectTimeWait: 10, reconnectJitter: 0 });
  ended.push(() => nc.close());
  return { nc, server };
}

function renewing(renewed: () => void): BrokerNatsCredential {
  let generation = 1;
  return {
    ready: async () => {},
    authenticator: () => ({ auth_token: "token" }),
    expiresAt: () => new Date(Date.now() + 3_600_000 + generation),
    renewsAt: () => new Date(generation === 1 ? Date.now() : Date.now() + 3_600_000),
    renew: async () => {
      generation += 1;
      renewed();
    },
    needsReconnect: () => generation > 1 && !reconnected,
    asksAgain: () => false,
    awaitsAdmission: () => generation > 1 && !reconnected,
    tokenGeneration: () => generation,
    tokenSession: () => "ses_a",
    refused: () => undefined,
    admitted: () => {
      reconnected = true;
    },
    admissions: () => ({ count: 0, dialedAt: undefined }),
  };
}
let reconnected = false;

const BURSTS = [
  { name: "one small message", count: 1, bytes: 20 },
  { name: "a burst the socket cannot take at once", count: 400, bytes: 60_000 },
];

describe("what a session published in the tick its token was renewed reaches the server", () => {
  for (const { name, count, bytes } of BURSTS) {
    for (const [how, reconnects] of [
      [
        "a renewal",
        (nc: NatsConnection, credential: BrokerNatsCredential) => {
          ended.push(keepNatsCredential(nc, credential, () => {}));
          return Promise.resolve();
        },
      ],
      [
        "a session switch",
        async (nc: NatsConnection, credential: BrokerNatsCredential) => {
          void (async () => {
            for await (const status of nc.status()) {
              if (status.type === "reconnect") reconnected = true;
            }
          })();
          await followNatsCredential(nc, credential);
        },
      ],
    ] as const) {
      test(`${name}, before the reconnect of ${how}`, async () => {
        reconnected = false;
        const { nc, server } = await connected();
        const body = new Uint8Array(bytes);
        const credential = renewing(() => {
          server.pause();
          setTimeout(server.read, 50);
          for (let sent = 0; sent < count; sent++) nc.publish("a.b", body);
        });
        await reconnects(nc, credential);
        await until("the reconnect", () => server.connections() === 2);
        await nc.flush();
        expect(server.published()).toBe(count);
      });
    }
  }
});

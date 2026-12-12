// nats.js prints a peer's bytes, and a peer that is no nats-server can make those bytes the CONNECT
// the session sent it, its broker token included. nats.js's reader loop ends with
// `console.log("reader closed", err)` (protocol.js), and a parse error's message holds the bytes it
// could not parse ("parse error [0]: <bytes>"), which would put the session's broker token on
// pi-envoy's stdout.
import { afterEach, describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { settled, until } from "@legion/test-fixtures/wait";
import { connect } from "nats";
import { natsConnectionOptions } from "../nats-connection";
import type { BrokerNatsCredential } from "../nats-credential";
import { holdNatsTimers } from "./held-nats-timers";

const printed: string[] = [];
const originals = {
  log: console.log,
  error: console.error,
  warn: console.warn,
  info: console.info,
  debug: console.debug,
};
function capture(): void {
  for (const name of Object.keys(originals) as (keyof typeof originals)[]) {
    console[name] = (...args: unknown[]) => {
      printed.push(
        args
          .map((arg) => (arg instanceof Error ? `${arg.message}\n${arg.stack ?? ""}` : String(arg)))
          .join(" ")
      );
    };
  }
}
afterEach(() => {
  Object.assign(console, originals);
  printed.length = 0;
});

describe("a peer that is no nats-server", () => {
  test("puts nothing the session sent it on the console when it answers the CONNECT with garbage", async () => {
    const token = `TOKENCANARY${randomBytes(12).toString("hex")}`;
    const received: string[] = [];
    const peer = Bun.listen({
      hostname: "127.0.0.1",
      port: 0,
      socket: {
        open(socket) {
          socket.write(
            'INFO {"server_id":"peer","version":"2.10.0","proto":1,"max_payload":1048576,"nonce":"bm9uY2U"}\r\n'
          );
        },
        data(socket, data) {
          const connect = /CONNECT (\{.*?\})\r\n/.exec(String(data))?.[1];
          if (connect === undefined) return;
          received.push(connect);
          // The CONNECT back as a line that is no protocol op.
          socket.write(`${connect}\r\n`);
        },
      },
    });
    const broker: BrokerNatsCredential = {
      ready: async () => {},
      renew: async () => {},
      expiresAt: () => new Date(Date.now() + 3_600_000),
      needsReconnect: () => false,
      tokenGeneration: () => 0,
      tokenSession: () => undefined,
      refused: () => undefined,
      admitted: () => {},
      admissions: () => ({ count: 0, dialedAt: undefined }),
      authenticator: () => ({ auth_token: token, sig: "the-proof" }),
    };
    // The garbage reply leaves the dial waiting on its handshake timer, which nats.js's timers,
    // held, leave to the row: it runs that timer once nats.js's reader loop has printed at the
    // reply it could not parse, so what it printed there is in.
    const nats = holdNatsTimers();
    capture();
    try {
      const dial = connect({
        ...natsConnectionOptions({
          servers: [`nats://127.0.0.1:${peer.port}`],
          name: "peer-echo",
          credential: { kind: "broker", broker },
        }),
        reconnect: false,
      })
        .then((connection) => connection.close())
        .catch(() => undefined);
      await until("nats.js's reader loop to print at the reply it could not parse", () =>
        printed.some((line) => line.startsWith("reader closed"))
      );
      nats.runOldest();
      await settled("the dial once its handshake timer ran", dial);
    } finally {
      nats.release();
      Object.assign(console, originals);
      peer.stop(true);
    }
    // The row can fail for the leak: the peer was sent the token.
    expect(received.join("\n")).toContain(token);
    expect(printed.join("\n")).not.toContain(token);
  });
});

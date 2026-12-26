import { afterEach, describe, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { settled, until } from "@legion/test-fixtures/wait";
import { connect } from "@nats-io/transport-node";
import { natsConnectionOptions } from "../nats-connection";
import type { BrokerNatsCredential } from "../nats-credential";
import { holdNatsTimers } from "./held-nats-timers";

/** Each console method, with the stream it writes to: stdout is the MCP stream in Claude Code's
 *  channel server, so what reaches it is read on its own. */
const streams = {
  log: "stdout",
  info: "stdout",
  debug: "stdout",
  error: "stderr",
  warn: "stderr",
} as const;
const printed: { readonly stream: "stdout" | "stderr"; readonly text: string }[] = [];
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
      printed.push({
        stream: streams[name],
        text: args
          .map((arg) => (arg instanceof Error ? `${arg.message}\n${arg.stack ?? ""}` : String(arg)))
          .join(" "),
      });
    };
  }
}
/** What the console methods of `stream` printed, a line for each call. */
function printedOn(stream: "stdout" | "stderr"): string[] {
  return printed.filter((one) => one.stream === stream).map((one) => one.text);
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
        printedOn("stderr").some((line) => line.startsWith("reader closed"))
      );
      nats.runOldest();
      await settled("the dial once its handshake timer ran", dial);
    } finally {
      nats.release();
      Object.assign(console, originals);
      peer.stop(true);
    }
    expect(received.join("\n")).toContain(token);
    expect(printed.map((one) => one.text).join("\n")).not.toContain(token);
    // Nothing at all reaches stdout, the MCP stream in Claude Code's channel server, and the
    // reader loop's line is on stderr, naming the error's name alone: nats.js throws a parse
    // error as a plain `Error`.
    expect(printedOn("stdout")).toEqual([]);
    expect(printedOn("stderr").filter((line) => line.startsWith("reader closed"))).toEqual([
      "reader closed Error",
    ]);
  });
});

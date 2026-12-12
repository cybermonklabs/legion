import { expect, test } from "bun:test";
import {
  ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES,
  ENVOY_NATIVE_SESSION_ID_MAX_BYTES,
  sessionReplyPrefix,
} from "@legion/contracts";
import type { NatsConnection } from "@nats-io/nats-core";
import { drivenClock } from "../../test/native/driven-clock";
import { CTX } from "../../test/native/frame-builders";
import { ContextInbox } from "../native/inbox";

function transport() {
  const subscriptions: string[] = [];
  const sent: { readonly subject: string; readonly reply: string | undefined }[] = [];
  const connection = {
    subscribe(subject: string) {
      subscriptions.push(subject);
      return { unsubscribe() {} };
    },
    publish(subject: string, _payload: string | Uint8Array, options?: { readonly reply?: string }) {
      sent.push({ subject, reply: options?.reply });
    },
  } as unknown as NatsConnection;
  return { connection, subscriptions, sent };
}

test("ContextInbox sends its longest reply subject at the native session id bound within the shared suffix bound", async () => {
  const sid = "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES);
  const wire = transport();
  const inbox = new ContextInbox({
    connection: wire.connection,
    session: sid,
    context: CTX,
    clock: drivenClock(),
    random: (into) => into.fill(0xff),
  });
  try {
    const answer = inbox.request("native-inbox-request", new Uint8Array(), 1_000, () => ({
      value: "answer",
    }));
    const reply = wire.sent[0]?.reply;
    if (reply === undefined) throw new Error("the request has no reply subject");
    const prefix = sessionReplyPrefix(sid, CTX);
    expect(wire.sent).toHaveLength(1);
    expect(reply.startsWith(prefix)).toBe(true);
    const suffix = reply.slice(prefix.length);
    const bytes = new TextEncoder().encode(suffix).byteLength;
    expect(bytes).toBeLessThanOrEqual(ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES);
    expect(bytes).toBe(ENVOY_NATIVE_REPLY_SUFFIX_MAX_BYTES);
    expect(suffix).toMatch(/^\.[0-9a-f]{32}\.[0-9a-f]{32}$/);
    inbox.close();
    expect(await answer).toEqual({ type: "closed" });
  } finally {
    inbox.close();
  }
});

test("ContextInbox refuses a session id one byte above the native bound before subscribing or sending a request", () => {
  const wire = transport();
  expect(() => {
    const inbox = new ContextInbox({
      connection: wire.connection,
      session: "s".repeat(ENVOY_NATIVE_SESSION_ID_MAX_BYTES + 1),
      context: CTX,
      clock: drivenClock(),
      random: (into) => into.fill(0xff),
    });
    try {
      void inbox.request("native-inbox-request", new Uint8Array(), 1_000, () => ({
        value: "answer",
      }));
    } finally {
      inbox.close();
    }
  }).toThrow();
  expect(wire.subscriptions).toEqual([]);
  expect(wire.sent).toEqual([]);
});

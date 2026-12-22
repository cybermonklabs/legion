// packages/cipher-client/src/__tests__/trade-progress.test.ts
//
// What a caller and the retry loop's line say of a trade that is not answered in time, by how far
// the trade got: still reading the identity it trades, its request handed to `fetch` but not yet
// out of this machine (a name lookup that stalls holds it there), or sent and not answered. Only
// the last is the broker's silence, and only the last is named so. The request that tells the
// last from the others carries the same bytes and the same framing as before: its length, never
// chunked.
//
// The attempt's own timeout runs on Bun's fake clock, which each row moves itself; a row whose
// broker is a real server waits on its socket in turns of the event loop.

import { afterEach, expect, jest, test } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { newDpopKey } from "../dpop";
import type { SubjectToken, TokenSource } from "../source";
import { BrokerTokenClient } from "../token-client";
import { TradeRetryingError, TradeUnansweredError } from "../token-errors";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "../wire";
import { accepted, stubBroker } from "./stub";

/** The trade's own time in the rows whose broker is no real server. */
const ATTEMPT_MS = 25;

/** What every row's identity is named. */
const POD_NAME = "a pod's projected service-account token";

// A fake clock left behind stops the timers of every file the same worker runs after this one.
afterEach(() => {
  jest.useRealTimers();
});

/** How `call` settled, once it has: its value, or what it rejected with. */
function settlement(call: Promise<unknown>): { outcome?: { readonly value: unknown } } {
  const box: { outcome?: { readonly value: unknown } } = {};
  call.then(
    (value) => {
      box.outcome = { value };
    },
    (error: unknown) => {
      box.outcome = { value: error };
    }
  );
  return box;
}

/** A pod's identity, read by `read`. */
function pod(read: TokenSource["read"]): TokenSource {
  return { read, describe: () => POD_NAME };
}

/** A fetch that never answers and never reads the request it is handed, as the runtime's does
 *  while the broker's name is still being looked up; it ends when the request's signal does. */
const unsent = ((_url: string | URL | Request, init?: RequestInit) => {
  const { promise, reject } = Promise.withResolvers<Response>();
  const signal = init?.signal;
  signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
  return promise;
}) as typeof fetch;

/**
 * What a caller whose own deadline ends while the first trade is out is told, and then, once that
 * trade's attempt runs out, what a fail-fast caller is told and what the loop logs. `ready` is
 * when the trade has got as far as the row means it to.
 */
async function toldOf(
  client: BrokerTokenClient,
  lines: string[],
  ready: () => boolean,
  attemptMs: number
): Promise<{ readonly stopped: unknown; readonly failed: unknown; readonly line: string }> {
  const deadline = new AbortController();
  const waiting = settlement(client.token(deadline.signal));
  const fast = settlement(client.token());
  await turnsUntil("the trade as far as the row means it", ready);
  deadline.abort(new Error("the caller's own deadline"));
  await turnsUntil("the caller told", () => waiting.outcome !== undefined);
  jest.advanceTimersByTime(attemptMs);
  await turnsUntil("the fail-fast caller told", () => fast.outcome !== undefined);
  await turnsUntil("the loop's line", () => lines.length > 0);
  return {
    stopped: waiting.outcome?.value,
    failed: fast.outcome?.value,
    line: lines[0] as string,
  };
}

test("a trade still reading its identity says it has not reached the broker, never that the broker did not answer", async () => {
  jest.useFakeTimers();
  let reading = false;
  const lines: string[] = [];
  const client = new BrokerTokenClient({
    brokerUrl: "http://broker.test",
    key: await newDpopKey(),
    subject: pod((signal) => {
      reading = true;
      const { promise, reject } = Promise.withResolvers<SubjectToken>();
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    }),
    attemptMs: ATTEMPT_MS,
    log: (line) => lines.push(line),
    fetch: unsent,
  });
  try {
    const { stopped, failed, line } = await toldOf(client, lines, () => reading, ATTEMPT_MS);
    expect(stopped).toBeInstanceOf(TradeUnansweredError);
    expect((stopped as Error).message).toBe(
      `the trade of ${POD_NAME} has not reached the secrets broker yet: this machine is still reading the identity to trade, and the trade goes on in the background`
    );
    const said = `the trade of ${POD_NAME} did not reach the secrets broker within 0.025 s: this machine was still reading the identity to trade`;
    expect(failed).toBeInstanceOf(TradeRetryingError);
    expect((failed as Error).message).toBe(
      `${said}, and the trade is being retried in the background`
    );
    expect(line).toStartWith(`${said}; trading again in`);
  } finally {
    client.close();
  }
});

test("a request that never left this machine says so, never that the broker did not answer", async () => {
  jest.useFakeTimers();
  let handed = false;
  const lines: string[] = [];
  const client = new BrokerTokenClient({
    brokerUrl: "http://broker.test",
    key: await newDpopKey(),
    subject: pod(async () => ({
      token: fixtureSecret("pod"),
      tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
    })),
    attemptMs: ATTEMPT_MS,
    log: (line) => lines.push(line),
    fetch: ((url: string | URL | Request, init?: RequestInit) => {
      handed = true;
      return unsent(url, init);
    }) as typeof fetch,
  });
  try {
    const { stopped, failed, line } = await toldOf(client, lines, () => handed, ATTEMPT_MS);
    expect(stopped).toBeInstanceOf(TradeUnansweredError);
    expect((stopped as Error).message).toBe(
      `the trade of ${POD_NAME} has not got its request's body out yet: this machine is still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers, and the trade goes on in the background`
    );
    const said = `the trade of ${POD_NAME} did not get its request's body out within 0.025 s: this machine was still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers`;
    expect(failed).toBeInstanceOf(TradeRetryingError);
    expect((failed as Error).message).toBe(
      `${said}, and the trade is being retried in the background`
    );
    expect(line).toStartWith(`${said}; trading again in`);
  } finally {
    client.close();
  }
});

// The broker asks for a DPoP nonce: the first request is answered, and the second, carrying the
// nonce, never leaves this machine. Each send is followed afresh, so the answer to the first is
// not read as the broker's having begun to answer the second.
test("a request sent again for a nonce that never leaves this machine says so", async () => {
  jest.useFakeTimers();
  let sends = 0;
  const lines: string[] = [];
  const client = new BrokerTokenClient({
    brokerUrl: "http://broker.test",
    key: await newDpopKey(),
    subject: pod(async () => ({
      token: fixtureSecret("pod"),
      tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
    })),
    attemptMs: ATTEMPT_MS,
    log: (line) => lines.push(line),
    fetch: (async (url: string | URL | Request, init?: RequestInit) => {
      sends += 1;
      if (sends > 1) return await unsent(url, init);
      return Response.json(
        { error: "use_dpop_nonce", error_description: "the proof carries no nonce" },
        { status: 400, headers: { "DPoP-Nonce": "nonce-1" } }
      );
    }) as typeof fetch,
  });
  try {
    const { stopped, failed } = await toldOf(client, lines, () => sends === 2, ATTEMPT_MS);
    expect((stopped as Error).message).toBe(
      `the trade of ${POD_NAME} has not got its request's body out yet: this machine is still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers, and the trade goes on in the background`
    );
    expect((failed as Error).message).toStartWith(
      `the trade of ${POD_NAME} did not get its request's body out within 0.025 s:`
    );
  } finally {
    client.close();
  }
});

// The broker answers the trade's status and headers, and its body never ends: the broker has
// answered, and this machine is still reading what it said.
test("an answer whose body never ends says the broker began answering, never that it did not answer", async () => {
  jest.useFakeTimers();
  let answered = false;
  const lines: string[] = [];
  const client = new BrokerTokenClient({
    brokerUrl: "http://broker.test",
    key: await newDpopKey(),
    subject: pod(async () => ({
      token: fixtureSecret("pod"),
      tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
    })),
    attemptMs: ATTEMPT_MS,
    log: (line) => lines.push(line),
    fetch: (async (_url: string | URL | Request, init?: RequestInit) => {
      const signal = init?.signal;
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          controller.enqueue(new TextEncoder().encode('{"access_token":'));
          signal?.addEventListener("abort", () => controller.error(signal.reason), {
            once: true,
          });
        },
      });
      answered = true;
      return new Response(body, { headers: { "Content-Type": "application/json" } });
    }) as typeof fetch,
  });
  try {
    const { stopped, failed, line } = await toldOf(client, lines, () => answered, ATTEMPT_MS);
    expect(stopped).toBeInstanceOf(TradeUnansweredError);
    expect((stopped as Error).message).toBe(
      `the secrets broker has begun answering the trade of ${POD_NAME}; this machine is still reading its answer, and the trade goes on in the background`
    );
    const said = `the secrets broker began answering the trade of ${POD_NAME}, but this machine had not read its answer within 0.025 s`;
    expect((failed as Error).message).toBe(
      `${said}, and the trade is being retried in the background`
    );
    expect(line).toStartWith(`${said}; trading again in`);
  } finally {
    client.close();
  }
});

// Through the runtime's own fetch: the broker accepts the connection and never answers the TLS
// handshake, so the request's headers are never written and its body is never read. What the
// client reads of the runtime, and not a fetch of the test's, says the request never left.
test("through the runtime's fetch, a request held in its TLS handshake has not left this machine", async () => {
  let accepted = false;
  const listener = Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open() {
        accepted = true;
      },
      data() {},
    },
  });
  jest.useFakeTimers();
  const lines: string[] = [];
  const client = new BrokerTokenClient({
    brokerUrl: `https://127.0.0.1:${listener.port}`,
    key: await newDpopKey(),
    subject: pod(async () => ({
      token: fixtureSecret("pod"),
      tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
    })),
    attemptMs: 30_000,
    log: (line) => lines.push(line),
  });
  try {
    const { stopped, failed } = await toldOf(client, lines, () => accepted, 30_000);
    expect((stopped as Error).message).toBe(
      `the trade of ${POD_NAME} has not got its request's body out yet: this machine is still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers, and the trade goes on in the background`
    );
    expect((failed as Error).message).toBe(
      `the trade of ${POD_NAME} did not get its request's body out within 30 s: this machine was still signing its request to the secrets broker, resolving the broker's name, connecting or writing the request's headers, and the trade is being retried in the background`
    );
  } finally {
    client.close();
    listener.stop(true);
  }
});

// A real broker takes the whole request and never answers it. The identity's read takes 1.5 s of
// the client's clock, so the runtime reads the request's body 1.5 s into the attempt, and the
// caller is told 2 s after that.
test("a request the broker took and did not answer says no answer came back, and when its body was read", async () => {
  const broker = stubBroker(() => new Promise<never>(() => undefined));
  jest.useFakeTimers();
  const clock = { now: 1_700_000_000_000 };
  const token = fixtureSecret("pod");
  const lines: string[] = [];
  const client = new BrokerTokenClient({
    brokerUrl: broker.url,
    key: await newDpopKey(),
    subject: pod(async () => {
      clock.now += 1_500;
      return { token, tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES };
    }),
    now: () => clock.now,
    attemptMs: 30_000,
    log: (line) => lines.push(line),
  });
  try {
    const deadline = new AbortController();
    const waiting = settlement(client.token(deadline.signal));
    const fast = settlement(client.token());
    await turnsUntil("the broker holding the whole request", () => broker.trades.length === 1);
    expect(broker.trades[0]?.form.get("subject_token")).toBe(token);
    clock.now += 2_000;
    deadline.abort(new Error("the caller's own deadline"));
    await turnsUntil("the caller told", () => waiting.outcome !== undefined);
    const stopped = waiting.outcome?.value;
    expect(stopped).toBeInstanceOf(TradeUnansweredError);
    expect((stopped as Error).message).toBe(
      `the trade of ${POD_NAME} has had no answer yet: this machine has received no response headers since its runtime began reading the body of its request to the secrets broker 2.0 s ago, and the trade goes on in the background`
    );
    jest.advanceTimersByTime(30_000);
    await turnsUntil("the fail-fast caller told", () => fast.outcome !== undefined);
    const said = `the trade of ${POD_NAME} had no answer within 30 s: this machine received no response headers after its runtime began reading the body of its request to the secrets broker 1.5 s into that time`;
    const failed = fast.outcome?.value;
    expect(failed).toBeInstanceOf(TradeRetryingError);
    expect((failed as Error).message).toBe(
      `${said}, and the trade is being retried in the background`
    );
    await turnsUntil("the loop's line", () => lines.length > 0);
    expect(lines[0]).toStartWith(`${said}; trading again in`);
  } finally {
    client.close();
    broker.stop();
  }
});

// The request a trade sends is framed by its length, as the form's own bytes are, and holds the
// whole form: no chunked encoding, whose framing a proxy before the broker may not take.
test("a trade's request carries its form whole, framed by its length", async () => {
  const seen: { length: string | null; chunked: string | null; bytes: number }[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const body = await request.arrayBuffer();
      seen.push({
        length: request.headers.get("content-length"),
        chunked: request.headers.get("transfer-encoding"),
        bytes: body.byteLength,
      });
      return Response.json(accepted(fixtureSecret("granted"), 600));
    },
  });
  const client = new BrokerTokenClient({
    brokerUrl: `http://127.0.0.1:${server.port}`,
    key: await newDpopKey(),
    subject: pod(async () => ({
      token: fixtureSecret("pod"),
      tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
    })),
    log: () => {},
  });
  try {
    await client.token();
    expect(seen).toHaveLength(1);
    expect(seen[0]?.chunked).toBeNull();
    expect(seen[0]?.length).toBe(String(seen[0]?.bytes));
    expect(seen[0]?.bytes).toBeGreaterThan(0);
  } finally {
    client.close();
    server.stop(true);
  }
});

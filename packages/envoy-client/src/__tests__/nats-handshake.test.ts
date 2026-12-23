import { afterEach, describe, expect, jest, test } from "bun:test";
import { join } from "node:path";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import {
  recordTimers,
  type TimerOnTheWay,
  type TimerStep,
} from "@legion/test-fixtures/timer-record";
import { settled, span, timeLeft, until } from "@legion/test-fixtures/wait";
import type { NatsConnection, Status } from "@nats-io/nats-core";
import { NatsConnectionImpl } from "@nats-io/nats-core/internal";
import { connect } from "@nats-io/transport-node";
import { LoggableError } from "../errors";
import {
  connectNats,
  NATS_DIAL_TIMEOUT_MS,
  NATS_MIN_REDIAL_BOUND_MS,
  natsConnectionOptions,
} from "../nats-connection";
import {
  CLOSED_DIAL_REASONS,
  closedWith,
  type DrivenDial,
  dialOnDrivenClock,
  heldBound,
  type Outcome,
  outcomeOf,
} from "./driven-dial-clock";
import { type FakeNatsBehaviour, type FakeNatsServer, startFakeNats } from "./fake-nats-server";
import { type HeldNatsTimers, holdNatsTimers, NATS_ROOTS, natsUtilTimer } from "./held-nats-timers";
import { nodeResolveHost, connectResolving as resolvingConnect } from "./resolving-connect";

const TIMED_ROOTS = [...NATS_ROOTS, join(import.meta.dir, "..")];

const ONCE = { firstDelayMs: 0, maxDelayMs: 0, budgetMs: 0 };

const servers: FakeNatsServer[] = [];
const connections: NatsConnection[] = [];
let stopRecording: (() => void) | undefined;
let nats: HeldNatsTimers | undefined;
afterEach(async () => {
  stopRecording?.();
  stopRecording = undefined;
  markTransport = undefined;
  nats?.release();
  nats = undefined;
  for (const nc of connections.splice(0)) await nc.close().catch(() => undefined);
  for (const server of servers.splice(0)) server.stop();
});

function fake(behaviour: (n: number) => FakeNatsBehaviour): FakeNatsServer {
  const server = startFakeNats(behaviour);
  servers.push(server);
  return server;
}

function options(urls: readonly string[]) {
  return {
    ...natsConnectionOptions({
      servers: urls,
      name: "handshake-test",
      credential: { kind: "none" },
    }),
    noRandomize: true,
  };
}

/** The mark the record takes as a dial makes a transport (`connectMarked`). */
const TRANSPORT_MADE = "transport";

/** Marks the record of the row that records, when a dial makes a transport (`connectMarked`). */
let markTransport: (() => void) | undefined;

function rowOptions(urls: readonly string[]) {
  return { ...options(urls), timeout: timeLeft() };
}

function recordTimed(): { readonly steps: readonly TimerStep[]; mark(what: string): number } {
  const steps: TimerStep[] = [];
  stopRecording = recordTimers(TIMED_ROOTS, (step) => steps.push(step));
  markTransport = () => steps.push({ mark: TRANSPORT_MADE });
  return { steps, mark: (what) => steps.push({ mark: what }) - 1 };
}

function ranBetween(steps: readonly TimerStep[], after: number, before: number): TimerOnTheWay[] {
  const armed = new Map<number, TimerOnTheWay | undefined>();
  const ran: TimerOnTheWay[] = [];
  steps.slice(0, before).forEach((step, index) => {
    if ("timer" in step) armed.set(step.timer, { delayMs: step.delayMs, from: step.from });
    if ("unplaced" in step) armed.set(step.unplaced, undefined);
    if (!("fired" in step) || index <= after) return;
    const timer = armed.get(step.fired);
    if (timer === undefined) {
      throw new Error(`the timer record could not place timer ${step.fired}, which ran on the way`);
    }
    ran.push(timer);
  });
  return ran;
}

function delaysOf(timers: readonly TimerOnTheWay[]): number {
  return timers.reduce((sum, timer) => sum + timer.delayMs, 0);
}

async function dialedAtOnce(
  what: string,
  dialing: () => Promise<NatsConnection>
): Promise<Outcome<NatsConnection>> {
  const record = recordTimed();
  const dialed = record.mark("dial");
  const dial = await settled(what, outcomeOf(dialing()));
  const ran = ranBetween(record.steps, dialed, record.mark("failed"));
  expect(delaysOf(ran), `the timers that ran out on the way: ${JSON.stringify(ran)}`).toBeLessThan(
    1_000
  );
  return dial;
}

const TIMEOUT_TIMER = natsUtilTimer("timeout");

function handshakeTimers(
  steps: readonly TimerStep[],
  after: number,
  before: number = steps.length
): number[] {
  const timers: number[] = [];
  let made = false;
  for (const step of steps.slice(after + 1, before)) {
    if ("mark" in step && step.mark === TRANSPORT_MADE) made = true;
    if (made && "timer" in step && step.from === TIMEOUT_TIMER) {
      timers.push(step.delayMs);
      made = false;
    }
  }
  return timers;
}

function holdNats(): HeldNatsTimers {
  nats = holdNatsTimers();
  return nats;
}

function connectsSettled(run: DrivenDial): () => boolean {
  let settledAll = false;
  void Promise.all(run.dials.map((dial) => outcomeOf(dial.connecting))).then(() => {
    settledAll = true;
  });
  return () => settledAll;
}

function dialLoopEnd(nc: NatsConnection): Promise<unknown> {
  if (!(nc instanceof NatsConnectionImpl)) throw new Error("the connection is no nats.js one");
  const loop = nc.protocol.connectPromise;
  if (loop === null) throw new Error("nats.js runs no dial loop for the connection");
  return outcomeOf(loop);
}

function countStatus(
  nc: NatsConnection,
  type: Status["type"],
  seen: () => void = () => {}
): { count: () => number } {
  let count = 0;
  void (async () => {
    for await (const status of nc.status()) {
      if (status.type !== type) continue;
      count += 1;
      seen();
    }
  })();
  return { count: () => count };
}

function connectResolving(lookup: (host: string) => Promise<string[]>) {
  return resolvingConnect(lookup, () => markTransport?.());
}

/** nats.js's `connect` as transport-node makes it, with each transport a dial makes marked in the
 *  record (`handshakeTimers`). */
const connectMarked = connectResolving(nodeResolveHost);

describe("a NATS dial that the server closes during the handshake", () => {
  test("fails at once with the server's authentication timeout", async () => {
    const server = fake(() => "refuse");
    const dial = await dialedAtOnce("the refused dial", () => connect(rowOptions([server.url])));
    expect(dial.error?.name).toBe("AuthorizationError");
    expect(dial.error?.message).toBe("Authentication Timeout");
  });

  test("fails at once with the socket's error, or nats.js's own, when the server closes with no -ERR", async () => {
    const server = fake(() => "close");
    const dial = await dialedAtOnce("the closed dial", () => connect(rowOptions([server.url])));
    expect(CLOSED_DIAL_REASONS).toContain(closedWith(dial.error));
  });

  test("fails at once with the last server's failure, not an earlier server's refusal", async () => {
    const refusing = fake(() => "refuse");
    const closing = fake(() => "close");
    const dial = await dialedAtOnce("the dial of both servers", () =>
      connect(rowOptions([refusing.url, closing.url]))
    );
    expect(closing.connections()).toBe(1);
    expect(CLOSED_DIAL_REASONS).toContain(closedWith(dial.error));
  });

  // The servers below read the client's CONNECT and PING before they close, so the close carries
  // no error of the client's socket (the `close` server's close usually does, as the client writes
  // its CONNECT into it): what the dial fails with is then only what nats.js recorded of the
  // servers' `-ERR`s.
  test("fails at once with the -ERR its server sent before the close, when the close carries no socket error", async () => {
    const exceeded = fake(() => "exceeded-after-connect");
    const dial = await dialedAtOnce("the dial the server refused", () =>
      connect(rowOptions([exceeded.url]))
    );
    expect(exceeded.connections()).toBe(1);
    expect(dial.error?.name).toBe("ProtocolError");
    expect(dial.error?.message).toBe("Maximum Connections Exceeded");
  });

  test("fails at once with nats.js's own closed connection, not an earlier server's refusal, when the last server closes with no -ERR and no socket error", async () => {
    const refusing = fake(() => "refuse");
    const closing = fake(() => "close-after-connect");
    const dial = await dialedAtOnce("the dial of both servers", () =>
      connect(rowOptions([refusing.url, closing.url]))
    );
    expect(closing.connections()).toBe(1);
    expect(closedWith(dial.error)).toBe("ConnectionError: connection closed");
  });

  test("fails at once on a reconnect: one refused handshake, then exactly one reconnect", async () => {
    const server = fake((n) => (n === 1 ? "refuse" : "serve"));
    const nc = await connect({
      ...rowOptions([server.url]),
      reconnectTimeWait: 200,
      reconnectJitter: 0,
    });
    connections.push(nc);
    const record = recordTimed();
    let reconnectedAt: number | undefined;
    const reconnects = countStatus(nc, "reconnect", () => {
      reconnectedAt ??= record.mark("reconnected");
    });
    const dropped = record.mark("dropped");
    server.dropAll();
    const reconnected = await until("a reconnect", () => reconnectedAt);
    const ran = ranBetween(record.steps, dropped, reconnected);
    expect(
      delaysOf(ran),
      `the timers that ran out between the drop and the reconnect: ${JSON.stringify(ran)}`
    ).toBeLessThan(2 * 200 + 1_000);
    expect(server.connections()).toBe(3);
    await span(500, "a second report of one reconnect leaves no state but the count read below");
    expect(reconnects.count()).toBe(1);
  });

  test("keeps a close during a reconnect's handshake final", async () => {
    const server = fake((n) => (n === 0 ? "serve" : "hold"));
    const nc = await connect({
      ...rowOptions([server.url]),
      reconnectTimeWait: 200,
      reconnectJitter: 0,
    });
    const record = recordTimed();
    server.dropAll();
    await settled("the reconnect's dial", server.opened(2));
    const loopEnd = dialLoopEnd(nc);
    const asked = record.mark("close");
    const closing = outcomeOf(nc.close());
    await settled("the connection's close", nc.closed());
    const ran = ranBetween(record.steps, asked, record.mark("closed"));
    expect(
      delaysOf(ran),
      `the timers that ran out between the close and its end: ${JSON.stringify(ran)}`
    ).toBeLessThan(1_000);
    await closing;
    await settled("the reconnect's dial loop to stop", loopEnd);
    expect(server.connections()).toBe(2);
  });

  test("keeps the authorization rule: refused reconnects end the connection", async () => {
    const server = fake((n) => (n === 0 ? "serve" : "refuse-authorization"));
    const nc = await connect({
      ...rowOptions([server.url]),
      reconnectTimeWait: 200,
      reconnectJitter: 0,
    });
    server.dropAll();
    const closed = await outcomeOf(settled("the close after the refused reconnects", nc.closed()));
    expect(closed.error).toBeUndefined();
    expect(server.connections()).toBeLessThanOrEqual(3);
  });

  test("keeps a close between a reconnect's PONG and its connection final", async () => {
    const server = fake(() => "serve");
    const nc = await connect({
      ...rowOptions([server.url]),
      reconnectTimeWait: 100,
      reconnectJitter: 0,
    });
    const handler = (
      nc as unknown as {
        protocol: {
          connected: boolean;
          processPong: () => void;
          heartbeats: { timer?: unknown };
        };
      }
    ).protocol;
    const processPong = handler.processPong.bind(handler);
    let armed = true;
    let loopEnd: Promise<unknown> | undefined;
    handler.processPong = () => {
      processPong();
      if (!armed) return;
      armed = false;
      loopEnd = dialLoopEnd(nc);
      void nc.close();
    };
    server.dropAll();
    await until("the reconnect's PONG", () => !armed);
    await settled("the connection's close", nc.closed());
    if (loopEnd === undefined) throw new Error("the close ran outside the reconnect's dial loop");
    await settled("the reconnect's dial loop to stop", loopEnd);
    expect(handler.connected).toBe(false);
    expect(handler.heartbeats.timer).toBeUndefined();
  });

  test("keeps a close during a reconnect's name lookup final", async () => {
    const server = fake((n) => (n === 0 ? "serve" : "hold"));
    const port = new URL(server.url).port;
    let lookups = 0;
    const inReconnectLookup = Promise.withResolvers<void>();
    const lookupAnswers = Promise.withResolvers<void>();
    const nc = await connectResolving(async () => {
      lookups += 1;
      if (lookups > 1) {
        inReconnectLookup.resolve();
        await lookupAnswers.promise;
      }
      return ["127.0.0.1"];
    })({
      ...rowOptions([`nats://fake.test:${port}`]),
      reconnectTimeWait: 200,
      reconnectJitter: 0,
    });
    server.dropAll();
    await settled("the reconnect's name lookup", inReconnectLookup.promise);
    const loopEnd = dialLoopEnd(nc);
    await settled("the connection's close", nc.close());
    lookupAnswers.resolve();
    await settled("the reconnect's dial loop to stop", loopEnd);
    expect(server.connections()).toBe(1);
  });

  test("keeps a close during the first of a name's two addresses final", async () => {
    const server = fake((n) => (n === 0 ? "serve" : "hold"));
    const port = new URL(server.url).port;
    const nc = await connectResolving(async () => ["127.0.0.1", "127.0.0.1"])({
      ...rowOptions([`nats://fake.test:${port}`]),
      reconnectTimeWait: 200,
      reconnectJitter: 0,
    });
    server.dropAll();
    await settled("the reconnect's first address", server.opened(2));
    const loopEnd = dialLoopEnd(nc);
    await settled("the connection's close", nc.close());
    await settled("the reconnect's dial loop to stop", loopEnd);
    expect(server.connections()).toBe(2);
  });
});

describe("a NATS dial's bound", () => {
  test("natsConnectionOptions gives each dial NATS_DIAL_TIMEOUT_MS, 10 s, as its timeout", () => {
    expect(NATS_DIAL_TIMEOUT_MS).toBe(10_000);
    expect(options(["nats://127.0.0.1:4222"]).timeout).toBe(10_000);
  });

  test("a server that never answers fails the dial when the bound armed with NATS_DIAL_TIMEOUT_MS, 10 s, runs out", async () => {
    const server = fake(() => "silent");
    jest.useFakeTimers();
    try {
      holdNats();
      const record = recordTimed();
      const dialed = record.mark("dial");
      let dial: Outcome<NatsConnection> | undefined;
      void outcomeOf(connectNats(connectMarked, options([server.url]), ONCE)).then((ended) => {
        dial = ended;
      });
      await turnsUntil(
        "the silent server holding the dial's connection",
        () => server.connections() === 1
      );
      jest.advanceTimersByTime(NATS_DIAL_TIMEOUT_MS - 1);
      await turn();
      const short = record.mark("a millisecond short of the bound");
      expect(dial, "the dial a millisecond short of its bound").toBeUndefined();
      const early = ranBetween(record.steps, dialed, short);
      expect(early, `the timers that ran out short of the bound: ${JSON.stringify(early)}`).toEqual(
        []
      );
      jest.advanceTimersByTime(1);
      await turnsUntil("the dial's end at its bound", () => dial !== undefined);
      const failed = record.mark("failed");
      const ran = ranBetween(record.steps, dialed, failed);
      expect(ran, `the timers that ran out on the way: ${JSON.stringify(ran)}`).toEqual([
        {
          delayMs: NATS_DIAL_TIMEOUT_MS,
          from: expect.stringContaining("/src/nats-connection.ts:"),
        },
      ]);
      expect(handshakeTimers(record.steps, dialed, failed)).toEqual([NATS_DIAL_TIMEOUT_MS]);
      expect(dial?.error?.message).toBe(
        `the NATS dial did not complete within ${NATS_DIAL_TIMEOUT_MS} ms`
      );
    } finally {
      jest.useRealTimers();
    }
  });

  test("two servers that never answer fail the dial at its one bound, of which each server has half", async () => {
    const first = fake(() => "silent");
    const second = fake(() => "silent");
    holdNats();
    const run = dialOnDrivenClock(connect, options([first.url, second.url]), ONCE);
    const bound = await heldBound(run, () => first.connections() === 1);
    expect(bound.ms).toBe(NATS_DIAL_TIMEOUT_MS);
    expect(run.dials.map((dial) => dial.options.timeout)).toEqual([NATS_DIAL_TIMEOUT_MS / 2]);
    run.driven.end(bound);
    const dial = await settled("the dial once its bound ended", run.outcome);
    expect(dial.error?.message).toBe(
      `the NATS dial did not complete within ${NATS_DIAL_TIMEOUT_MS} ms`
    );
  });

  test("is whole: a name with two addresses that never answer fails the dial at the bound", async () => {
    const server = fake(() => "silent");
    holdNats();
    const port = new URL(server.url).port;
    const run = dialOnDrivenClock(
      connectResolving(async () => ["127.0.0.1", "127.0.0.1"]),
      { ...options([`nats://fake.test:${port}`]), timeout: 1_000 },
      ONCE
    );
    const bound = await heldBound(run, () => server.connections() === 1);
    expect(bound.ms).toBe(1_000);
    run.driven.end(bound);
    const dial = await settled("the dial of a name's two silent addresses", run.outcome);
    expect(dial.error?.message).toBe("the NATS dial did not complete within 1000 ms");
  });

  test("is whole: a dial past its bound dials no further address", async () => {
    const server = fake(() => "silent");
    const held = holdNats();
    const port = new URL(server.url).port;
    const run = dialOnDrivenClock(
      connectResolving(async () => ["127.0.0.1", "127.0.0.1", "127.0.0.1"]),
      { ...options([`nats://fake.test:${port}`]), timeout: 600 },
      ONCE
    );
    const bound = await heldBound(run, () => server.connections() === 1);
    run.driven.end(bound);
    const dial = await settled("the dial once its bound ended", run.outcome);
    expect(dial.error?.message).toBe("the NATS dial did not complete within 600 ms");
    const stopped = connectsSettled(run);
    held.runOldest();
    await until(
      "the abandoned connect() to stop, or to dial a further address",
      () => stopped() || server.connections() > 1
    );
    expect(server.connections()).toBe(1);
  });

  test("is whole: a dial past its bound looks no further server's name up", async () => {
    const server = fake(() => "silent");
    const held = holdNats();
    const port = new URL(server.url).port;
    const looked: string[] = [];
    const lookup = async (host: string): Promise<string[]> => {
      looked.push(host);
      return host === "first.test" ? ["127.0.0.1", "127.0.0.1"] : ["127.0.0.1"];
    };
    const run = dialOnDrivenClock(
      connectResolving(lookup),
      { ...options([`nats://first.test:${port}`, `nats://second.test:${port}`]), timeout: 600 },
      ONCE
    );
    await until("the first address's connection", () => server.connections() === 1);
    held.runOldest();
    const bound = await heldBound(run, () => server.connections() === 2);
    run.driven.end(bound);
    const dial = await settled("the dial once its bound ended", run.outcome);
    expect(dial.error?.message).toBe("the NATS dial did not complete within 600 ms");
    const stopped = connectsSettled(run);
    held.runOldest();
    await until(
      "the abandoned connect() to stop, or to look a further name up",
      () => stopped() || looked.length > 1
    );
    expect(looked).toEqual(["first.test"]);
  });

  test("is whole: a name lookup that never answers fails the dial at the bound", async () => {
    let lookups = 0;
    const run = dialOnDrivenClock(
      connectResolving(() => {
        lookups += 1;
        return Promise.withResolvers<string[]>().promise;
      }),
      { ...options(["nats://fake.test:4222"]), timeout: 1_000 },
      ONCE
    );
    const bound = await heldBound(run, () => lookups === 1);
    expect(bound.ms).toBe(1_000);
    run.driven.end(bound);
    const dial = await settled("the dial whose name lookup never answers", run.outcome);
    expect(dial.error?.message).toBe("the NATS dial did not complete within 1000 ms");
  });

  test("is whole: a connect that settles late fails at the bound with the plugin's own error, and its connection is closed", async () => {
    let closed = false;
    const late = Promise.withResolvers<NatsConnection>();
    const run = dialOnDrivenClock(() => late.promise, { timeout: 300 }, ONCE);
    const bound = await heldBound(run);
    expect(bound.ms).toBe(300);
    run.driven.end(bound);
    const dial = await settled("the dial whose connect settles late", run.outcome);
    expect(dial.error?.message).toBe("the NATS dial did not complete within 300 ms");
    late.resolve({
      close: async () => {
        closed = true;
      },
    } as unknown as NatsConnection);
    await until("the late connection's close", () => closed);
  });

  test("shares the bound among the servers, so a dial reaches a second server when the first never answers", async () => {
    const silent = fake(() => "silent");
    const serving = fake(() => "serve");
    const held = holdNats();
    const run = dialOnDrivenClock(
      connect,
      { ...options([silent.url, serving.url]), timeout: 1_000 },
      ONCE
    );
    await until("the first server's connection", () => silent.connections() === 1);
    expect(run.dials.map((dial) => dial.options.timeout)).toEqual([1_000 / 2]);
    held.runOldest();
    const dial = await settled("the dial of a silent server and a serving one", run.outcome);
    if (dial.value !== undefined) connections.push(dial.value);
    expect(dial.error).toBeUndefined();
    expect(serving.connections()).toBe(1);
  });

  test("shares the bound among the servers, and gives each one at least 500 ms", async () => {
    const boundMs = 1_200;
    const servers = [
      fake(() => "silent"),
      fake(() => "gated-serve"),
      fake(() => "silent"),
      fake(() => "silent"),
    ];
    expect(boundMs / servers.length).toBeLessThan(NATS_MIN_REDIAL_BOUND_MS);
    const held = holdNats();
    const record = recordTimed();
    const dialed = record.mark("dial");
    const run = dialOnDrivenClock(
      connectMarked,
      { ...options(servers.map((server) => server.url)), timeout: boundMs },
      ONCE
    );
    const armedOnceAt = (server: FakeNatsServer | undefined, count: number) => () => {
      const timers = handshakeTimers(record.steps, dialed);
      return server?.connections() === 1 && timers.length >= count && timers;
    };
    const [first] = await until(
      "the handshake timer nats.js armed for the first server",
      armedOnceAt(servers[0], 1)
    );
    expect(first).toBeGreaterThanOrEqual(NATS_MIN_REDIAL_BOUND_MS);
    held.runOldest();
    const [, second] = await until(
      "the handshake timer nats.js armed for the second server",
      armedOnceAt(servers[1], 2)
    );
    expect(second).toBeGreaterThanOrEqual(NATS_MIN_REDIAL_BOUND_MS);
    servers[1]?.answer();
    const dial = await settled("the dial of four servers", run.outcome);
    if (dial.value !== undefined) connections.push(dial.value);
    expect(dial.error).toBeUndefined();
    expect(servers[1]?.connections()).toBe(1);
  });

  test("gives a connection that a short bound opened the whole timeout for its reconnects", async () => {
    const server = fake(() => "serve");
    holdNats();
    const record = recordTimed();
    const dialed = record.mark("dial");
    const run = dialOnDrivenClock(
      connectMarked,
      { ...options([server.url]), reconnectTimeWait: 0, reconnectJitter: 0 },
      ONCE,
      { firstBoundMs: 300 }
    );
    const dial = await settled("the dial under a 300 ms bound", run.outcome);
    const nc = dial.value;
    if (!(nc instanceof NatsConnectionImpl)) {
      throw new Error(`the dial under a 300 ms bound opened no connection: ${dial.error?.message}`);
    }
    connections.push(nc);
    expect(handshakeTimers(record.steps, dialed)).toEqual([300]);
    expect(nc.options.timeout).toBe(NATS_DIAL_TIMEOUT_MS);
    let reconnectedAt: number | undefined;
    countStatus(nc, "reconnect", () => {
      reconnectedAt ??= record.mark("reconnected");
    });
    const dropped = record.mark("dropped");
    server.dropAll();
    const reconnected = await until("a reconnect", () => reconnectedAt);
    expect(handshakeTimers(record.steps, dropped, reconnected)).toEqual([NATS_DIAL_TIMEOUT_MS]);
  });

  test("is whole: an error past the bound is the plugin's own, which a log prints whole", async () => {
    const never = Promise.withResolvers<NatsConnection>();
    const error = await settled(
      "the dial whose connect never settles",
      connectNats(() => never.promise, { timeout: 50 }, ONCE).catch((e) => e)
    );
    expect(error).toBeInstanceOf(LoggableError);
  });
});

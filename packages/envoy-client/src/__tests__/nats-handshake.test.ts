import { afterEach, describe, expect, jest, test } from "bun:test";
import { join } from "node:path";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import {
  recordTimers,
  type TimerOnTheWay,
  type TimerStep,
} from "@legion/test-fixtures/timer-record";
import { settled, span, timeLeft, until } from "@legion/test-fixtures/wait";
import type * as Nats from "nats";
import { type ConnectionOptions, connect, Events, type NatsConnection } from "nats";
import { NatsConnectionImpl } from "nats/lib/nats-base-client/nats";
import { setTransportFactory } from "nats/lib/nats-base-client/transport";
import { NodeTransport } from "nats/lib/src/node_transport";
import { LoggableError } from "../errors";
import {
  connectNats,
  NATS_DIAL_TIMEOUT_MS,
  NATS_MIN_REDIAL_BOUND_MS,
  natsConnectionOptions,
} from "../nats-connection";
import {
  type DrivenDial,
  dialOnDrivenClock,
  heldBound,
  type Outcome,
  outcomeOf,
} from "./driven-dial-clock";
import { type FakeNatsBehaviour, type FakeNatsServer, startFakeNats } from "./fake-nats-server";
import { type HeldNatsTimers, holdNatsTimers, NATS_ROOT, natsUtilTimer } from "./held-nats-timers";

// Real nats.js against a local server that speaks only the handshake, so each row reads what
// nats.js 2.29.3, as this repository patches it, does when a server closes or refuses a dial. No
// verdict reads a clock. A row that holds nats.js to a time reads the timers nats.js's own code
// armed and ran on the way (`@legion/test-fixtures/timer-record`), each with the delay it was armed
// with, not the time that passed, which a loaded machine stretches. The rows of a dial that the
// server closes give each dial the time the row has left as its handshake timeout (`rowOptions`),
// so a dial that waits that timer out ends at the row's deadline. The rows of a dial's bound run
// `connectNats`'s waits and bounds on a clock the row drives (`./driven-dial-clock`), which holds
// each bound until the row ends it, and hold nats.js's own timers (`./held-nats-timers`), which run
// only when the row runs them: so no real time orders a bound against a handshake, or against
// nats.js's move to the next address, and a row reads the bound and the handshake timers a dial
// armed and what ending each does. One row runs a silent dial's bound on the process's own timers,
// nats.js's held, so the bound is the one timer that can end it: on Bun's fake clock, which the row
// moves only once the server holds the dial's connection, which it never answers, to a millisecond
// short of the bound and then to it. A fake clock moved while a socket is read runs ahead of it:
// moved a millisecond each turn of the event loop, it ran 1,356 ms ahead while a refused dial's
// socket was read (merge6's pod run). Each other wait for a fact goes through the shared wait. A
// row that says no dial follows a close waits for the end of nats.js's dial loop (`dialLoopEnd`),
// which comes after every dial the loop makes; the row that says no second report of one reconnect
// follows holds a named span, since no state shows it.

/** nats.js's own code and this package's, whose timers a row reads. */
const TIMED_ROOTS = [NATS_ROOT, join(import.meta.dir, "..")];

/** One dial, with no redial. */
const ONCE = { firstDelayMs: 0, maxDelayMs: 0, budgetMs: 0 };

const servers: FakeNatsServer[] = [];
const connections: NatsConnection[] = [];
let stopRecording: (() => void) | undefined;
/** nats.js's own timers, while a row holds them (`./held-nats-timers`). */
let nats: HeldNatsTimers | undefined;
afterEach(async () => {
  stopRecording?.();
  stopRecording = undefined;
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

/**
 * nats.js evaluated a second time, each of its CommonJS files run again, so its classes are its
 * own: what Oh My Pi's extension loader gives an extension loaded after another whose graph reached
 * nats.js through a package file. The first evaluation stays the one every other import here reads.
 */
function secondNats(): typeof Nats {
  const kept = Object.entries(require.cache).filter(([file]) => file.startsWith(NATS_ROOT));
  for (const [file] of kept) delete require.cache[file];
  try {
    return require("nats");
  } finally {
    for (const file of Object.keys(require.cache)) {
      if (file.startsWith(NATS_ROOT)) delete require.cache[file];
    }
    for (const [file, module] of kept) require.cache[file] = module;
  }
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

/**
 * `options(urls)` with the time left before the row's deadline as the handshake's timeout, in
 * place of the product's {@link NATS_DIAL_TIMEOUT_MS}: client and server are one process, and a
 * loaded machine that stalls it past that timeout would run that timer out before the dial reads
 * the server's answer, which is what the row reads. Called inside the row, so it reads that row's
 * deadline.
 */
function rowOptions(urls: readonly string[]) {
  return { ...options(urls), timeout: timeLeft() };
}

/**
 * Records each timer nats.js's code and this package's arm and run, from now to the row's end, in
 * one order with the row's marks; `mark` returns the index of its step.
 */
function recordTimed(): { readonly steps: readonly TimerStep[]; mark(what: string): number } {
  const steps: TimerStep[] = [];
  stopRecording = recordTimers(TIMED_ROOTS, (step) => steps.push(step));
  return { steps, mark: (what) => steps.push({ mark: what }) - 1 };
}

/**
 * The timers of `steps` whose callback ran between the steps at `after` and `before`, whenever
 * they were armed, each with the delay it was armed with and the line that armed it: what the code
 * waited on there. Refuses a timer the record could not place, as `timersBetween` does, since what
 * it leaves out could only read less than the way waited.
 */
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

/** The sum of the delays `timers` were armed with. */
function delaysOf(timers: readonly TimerOnTheWay[]): number {
  return timers.reduce((sum, timer) => sum + timer.delayMs, 0);
}

/**
 * Dials with `dialing` under the timer record, and resolves with how the dial ended once it has.
 * "At once" is held to nats.js's own timers: what ran out between the dial and its end must stay
 * under 1 s. A dial that waits out its handshake's timeout, the row's time left, ends at the row's
 * deadline instead.
 */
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

/** Where nats.js arms a dial's handshake timer (`./held-nats-timers`' `natsUtilTimer`). */
const HANDSHAKE_TIMER = natsUtilTimer("timeout");

/** The handshake timers nats.js armed between the steps at `after` and `before`, in order, each
 *  with the delay it was armed with: one for each address a dial tries. */
function handshakeTimers(
  steps: readonly TimerStep[],
  after: number,
  before: number = steps.length
): number[] {
  return steps
    .slice(after + 1, before)
    .flatMap((step) => ("timer" in step && step.from === HANDSHAKE_TIMER ? [step.delayMs] : []));
}

/** Holds nats.js's own timers to the row's end (`./held-nats-timers`). */
function holdNats(): HeldNatsTimers {
  nats = holdNatsTimers();
  return nats;
}

/** Whether every `connect()` `run` has made so far has settled: an abandoned dial's own state,
 *  which says it stopped trying. */
function connectsSettled(run: DrivenDial): () => boolean {
  let settledAll = false;
  void Promise.all(run.dials.map((dial) => outcomeOf(dial.connecting))).then(() => {
    settledAll = true;
  });
  return () => settledAll;
}

/**
 * Settles once the dial loop nats.js runs for `nc` now has stopped. The loop's promise settles
 * only after every dial the loop made has, and a closed connection starts no dial outside it
 * (nats.js redials only from a disconnect of a connection that is not closed), so a count of dials
 * read there holds every dial the close did not end. Read while the loop runs: a loop that already
 * stopped fails the row here.
 */
function dialLoopEnd(nc: NatsConnection): Promise<unknown> {
  if (!(nc instanceof NatsConnectionImpl)) throw new Error("the connection is no nats.js one");
  const loop = nc.protocol.connectPromise;
  if (loop === null) throw new Error("nats.js runs no dial loop for the connection");
  return outcomeOf(loop);
}

/** Counts each status of `type` on `nc`, calling `seen` at each. */
function countStatus(
  nc: NatsConnection,
  type: string,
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

/**
 * nats.js's `connect`, with the name of each server resolved by `lookup` in place of the system
 * resolver: nats.js's own `connect` sets its transport (and so its resolver) at every call, so a
 * row that needs a name with two addresses, or a slow lookup, opens its connection through the
 * transport factory itself, as that `connect` does.
 */
function connectResolving(lookup: () => Promise<string[]>) {
  return (opts: ConnectionOptions): Promise<NatsConnection> => {
    setTransportFactory({ factory: () => new NodeTransport(), dnsResolveFn: lookup });
    return NatsConnectionImpl.connect(opts);
  };
}

describe("a NATS dial that the server closes during the handshake", () => {
  test("fails at once with the server's authentication timeout", async () => {
    const server = fake(() => "refuse");
    const dial = await dialedAtOnce("the refused dial", () => connect(rowOptions([server.url])));
    expect(dial.error?.code).toBe("AUTHENTICATION_TIMEOUT");
  });

  // The client writes its CONNECT into the closing socket, so the socket's own error (EPIPE or
  // ECONNRESET) is usually what the close carries; DISCONNECT when it carries none.
  const CLOSE_CODES = ["DISCONNECT", "EPIPE", "ECONNRESET"];

  test("fails at once with the socket's error, or DISCONNECT, when the server closes with no -ERR", async () => {
    const server = fake(() => "close");
    const dial = await dialedAtOnce("the closed dial", () => connect(rowOptions([server.url])));
    expect(CLOSE_CODES).toContain(String(dial.error?.code));
  });

  test("fails at once with the last server's failure, not an earlier server's refusal", async () => {
    const refusing = fake(() => "refuse");
    const closing = fake(() => "close");
    const dial = await dialedAtOnce("the dial of both servers", () =>
      connect(rowOptions([refusing.url, closing.url]))
    );
    expect(closing.connections()).toBe(1);
    expect(CLOSE_CODES).toContain(String(dial.error?.code));
  });

  // Between the drop and the reconnect nats.js waits its reconnect wait twice, 200 ms at most each
  // (it counts each from the dial before), and its refused handshake's timer does not run out.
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
    const reconnects = countStatus(nc, Events.Reconnect, () => {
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
    // A second report of the same reconnect would come at once; none does.
    await span(500, "a second report of one reconnect leaves no state but the count read below");
    expect(reconnects.count()).toBe(1);
  });

  // The close settles with no timer of nats.js's running out on the way. A close that waited for
  // the held handshake would wait for that handshake's timer, armed with the time the row had left
  // when it connected, so the row's wait for the close would end first, at the row's deadline,
  // naming the close.
  test("keeps a close during a reconnect's handshake final", async () => {
    const server = fake((n) => (n === 0 ? "serve" : "hold"));
    const nc = await connect({
      ...rowOptions([server.url]),
      reconnectTimeWait: 200,
      reconnectJitter: 0,
    });
    const record = recordTimed();
    server.dropAll();
    // The close comes in the turn the server takes the reconnect's connection, so no timer runs
    // between the two: nats.js's handshake timer cannot run out before it.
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

  // A close() that lands after the reconnect's PONG resolved and before the connection is marked
  // up: the row calls close() inside nats.js's own PONG handling, which is that moment.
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
    // The reconnect's lookup is held until the row has closed the connection, then answers.
    const lookupAnswers = Promise.withResolvers<void>();
    const nc = await connectResolving(async () => {
      lookups += 1;
      if (lookups > 1) {
        // The reconnect's lookup: the row closes while it is held here, then lets it answer.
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
    // The close comes in the turn the server takes the first address's connection, so nats.js's
    // handshake timer for that address cannot run out before it.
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

  // On Bun's fake clock, with nats.js's own timers held: the one timer that can run out is the
  // bound connectNats armed. The row moves the clock only once the silent server holds the dial's
  // connection, which it never answers: a millisecond short of the bound the dial has not ended
  // and no timer has run, and the last millisecond runs the bound, whose error ends the dial.
  // nats.js's own handshake timer was armed with the same timeout.
  test("a server that never answers fails the dial when the bound armed with NATS_DIAL_TIMEOUT_MS, 10 s, runs out", async () => {
    const server = fake(() => "silent");
    jest.useFakeTimers();
    try {
      holdNats();
      const record = recordTimed();
      const dialed = record.mark("dial");
      let dial: Outcome<NatsConnection> | undefined;
      void outcomeOf(connectNats(connect, options([server.url]), ONCE)).then((ended) => {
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

  // nats.js's own timers are held, so the bound is ended while nats.js still waits on the first
  // server's half of it.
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

  // nats.js gives each address of a name a `timeout` of its own, so only the bound around the
  // whole `connect()` ends a dial of two silent addresses: one bound of the whole 1 s, which ends
  // the dial while nats.js, its own timers held, still waits on the first address.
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

  // The attempt nats.js is still making when the bound expires is abandoned with it: it dials no
  // further address, so a redial does not overlap dials whose result would be closed unread.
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
    // The row runs out the first address's own timer, which nats.js holds: the abandoned
    // connect() then stops, and one that went on would dial the next address first.
    const stopped = connectsSettled(run);
    held.runOldest();
    await until(
      "the abandoned connect() to stop, or to dial a further address",
      () => stopped() || server.connections() > 1
    );
    expect(server.connections()).toBe(1);
  });

  // nats.js tries the next server when one fails, and looks its name up first: a dial past its
  // bound looks no further name up, so a lookup that never answers cannot keep it pending. The
  // first name has two silent addresses, each given 500 ms, the floor of a 600 ms bound's half;
  // nats.js's own timers are held, so the row runs out the first address's itself, ends the bound
  // while nats.js dials the second, then runs out the second's too.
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
      connectResolving(lookup as () => Promise<string[]>),
      { ...options([`nats://first.test:${port}`, `nats://second.test:${port}`]), timeout: 600 },
      ONCE
    );
    await until("the first address's connection", () => server.connections() === 1);
    held.runOldest();
    const bound = await heldBound(run, () => server.connections() === 2);
    run.driven.end(bound);
    const dial = await settled("the dial once its bound ended", run.outcome);
    expect(dial.error?.message).toBe("the NATS dial did not complete within 600 ms");
    // The row runs out the second address's timer: the abandoned connect() then leaves the first
    // server and stops, and one that went on would look the second server's name up first.
    const stopped = connectsSettled(run);
    held.runOldest();
    await until(
      "the abandoned connect() to stop, or to look a further name up",
      () => stopped() || looked.length > 1
    );
    expect(looked).toEqual(["first.test"]);
  });

  // nats.js looks a name up before its timer starts, so a lookup that never answers would hold
  // the dial for good: the bound, ended while the lookup is held, ends the dial.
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

  // The connect settles only once the dial has failed at its bound, when the row lets it.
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

  // The bound is on the driven clock and nats.js's own timers are held: the row runs out the timer
  // nats.js armed for the first server, which never answers, and nats.js goes on to the second,
  // whose answer no timer races.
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

  // Each of four servers gets a quarter of a 1 200 ms bound, 300 ms, below the 500 ms floor. The
  // bound is on the driven clock and nats.js's own timers are held, so nothing ends a handshake but
  // the row: it reads the timer nats.js armed for the first server, which never answers, and runs
  // it out; it reads the one nats.js armed for the second, and only then lets the second answer.
  test("shares the bound among the servers, and gives each one at least 500 ms", async () => {
    const boundMs = 1_200;
    const servers = [
      fake(() => "silent"),
      fake(() => "gated-serve"),
      fake(() => "silent"),
      fake(() => "silent"),
    ];
    // The row tests the floor only while a share without it is below it; a change of the floor or
    // of these numbers that breaks that fails here, not silently.
    expect(boundMs / servers.length).toBeLessThan(NATS_MIN_REDIAL_BOUND_MS);
    const held = holdNats();
    const record = recordTimed();
    const dialed = record.mark("dial");
    const run = dialOnDrivenClock(
      connect,
      { ...options(servers.map((server) => server.url)), timeout: boundMs },
      ONCE
    );
    // The handshake timers nats.js has armed once `server` holds its connection, when they are
    // `count` at least.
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

  // The first dial's 300 ms bound is on the driven clock and nats.js's own timers are held, so
  // neither the bound nor nats.js's handshake timer of the same 300 ms ends the dial: it opens. The
  // connection must then hold the whole timeout, which nats.js reads again at its reconnect.
  test("gives a connection that a short bound opened the whole timeout for its reconnects", async () => {
    const server = fake(() => "serve");
    holdNats();
    const record = recordTimed();
    const dialed = record.mark("dial");
    const run = dialOnDrivenClock(
      connect,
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
    countStatus(nc, Events.Reconnect, () => {
      reconnectedAt ??= record.mark("reconnected");
    });
    const dropped = record.mark("dropped");
    server.dropAll();
    const reconnected = await until("a reconnect", () => reconnectedAt);
    expect(handshakeTimers(record.steps, dropped, reconnected)).toEqual([NATS_DIAL_TIMEOUT_MS]);
  });

  // The caller's `connect` can come from another copy of nats.js than the one `connectNats`
  // imports (`secondNats`). Its connection is no instance of this copy's class, and its handler
  // still reads the whole timeout at a reconnect's dial. The first bound is half the whole timeout:
  // short of it, and long enough for a handshake with a local server on a loaded machine, since
  // that copy's timers are the process's own.
  test("gives a connection that another copy of nats.js opened the whole timeout for its reconnects", async () => {
    const other = secondNats();
    expect(other.connect).not.toBe(connect);
    const server = fake(() => "serve");
    const nc = await connectNats(other.connect, options([server.url]), ONCE, {
      firstBoundMs: NATS_DIAL_TIMEOUT_MS / 2,
    });
    connections.push(nc);
    expect(nc).not.toBeInstanceOf(NatsConnectionImpl);
    const opened: unknown = Reflect.get(nc, "options");
    const handler: unknown = Reflect.get(nc, "protocol");
    expect(typeof handler === "object" && handler !== null && Reflect.get(handler, "options")).toBe(
      opened
    );
    expect(opened).toHaveProperty("timeout", NATS_DIAL_TIMEOUT_MS);
    expect(opened).not.toHaveProperty("abandonSignal");
  });

  // A connection whose handler holds no options nats.js reads at a reconnect, as a stand-in's, is
  // left as it opened: one with no handler, and one whose handler holds other options.
  test("leaves a connection with no nats.js protocol handler of its options as it opened", async () => {
    const abandonSignal = new AbortController().signal;
    for (const handler of [undefined, { options: { timeout: 300 } }]) {
      const opened = { timeout: 300, abandonSignal };
      const standIn = { options: opened, protocol: handler, close: async () => undefined };
      await connectNats(
        async () => standIn as unknown as NatsConnection,
        { timeout: NATS_DIAL_TIMEOUT_MS },
        ONCE,
        { firstBoundMs: 300 }
      );
      expect(opened).toEqual({ timeout: 300, abandonSignal });
    }
  });

  test("is whole: an error past the bound is the plugin's own, which a log prints whole", async () => {
    const never = Promise.withResolvers<NatsConnection>();
    // A dial with no bound never settles, and the row fails at its deadline, naming the dial.
    const error = await settled(
      "the dial whose connect never settles",
      connectNats(() => never.promise, { timeout: 50 }, ONCE).catch((e) => e)
    );
    expect(error).toBeInstanceOf(LoggableError);
  });
});

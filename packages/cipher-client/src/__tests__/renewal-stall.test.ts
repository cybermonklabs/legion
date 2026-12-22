// packages/cipher-client/src/__tests__/renewal-stall.test.ts
//
// A renewal through a machine that cannot get a trade out for minutes: a name lookup that stalls
// holds every trade's request on the machine until its attempt runs out. A stall row holds every
// trade that starts inside the stall, and asks for a token at the row's moments: a stall that
// ends with one attempt and a trade to spare before the token lapses must leave every caller a
// live token, whether callers ask every 10 s or the first asks long after the renewal is due; and
// a stall begun with less of the token left than it lasts must lapse it, which shows the check
// can fail.
//
// The stall rows run on Bun's fake clock, which the client reads (`Date.now`) and waits on (its
// retry loop's waits and each attempt's `AbortSignal.timeout`) alike, and which
// the rows' callers are timers on too. One driver moves it to the next timer only once the client
// waits on nothing but a timer, so each timer runs at the moment its code chose, and a caller asks
// at its moment even while a trade is held.

import { afterEach, expect, jest, test } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { newDpopKey } from "../dpop";
import type { SubjectToken, TokenSource } from "../source";
import { BrokerTokenClient } from "../token-client";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "../wire";
import { accepted } from "./stub";

/** A trade's own time, the client's default. */
const ATTEMPT_MS = 30_000;

/** How far apart the callers of a busy row ask. */
const STEP_SECONDS = 10;

/** Where every fake-clock row's clock starts. */
const START = 1_700_000_000_000;

/** The broker every fake-fetch row's client trades at; no such row's fetch reaches it. */
const BROKER = "http://broker.test";

/** A pod's projected token, read afresh at each trade. */
const POD: TokenSource = {
  read: async (): Promise<SubjectToken> => ({
    token: fixtureSecret("pod"),
    tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
  }),
  describe: () => "a pod's projected service-account token",
};

// A fake clock left behind stops the timers of every file the same worker runs after this one.
afterEach(() => {
  jest.useRealTimers();
});

/** The fake clock's seconds since {@link START}. */
function seconds(): number {
  return (Date.now() - START) / 1000;
}

/** A stall row: the life of every token the broker mints, the stall, and when callers ask. */
interface StallRow {
  /** The life, in seconds, of every token the broker mints. */
  readonly life: number;
  /** When the stall begins: at the client's first renewal trade, or at this second of the row. */
  readonly from: "renewal" | number;
  /** How long the stall lasts, in seconds. */
  readonly seconds: number;
  /** The seconds at which a caller asks for a token, beside the first caller at 0. */
  readonly callers: readonly number[];
  /** How long, in seconds, a trade the stall does not hold takes to be answered, from the
   *  renewal on: the trade's own time after the stall, which the recovery has to leave room for. */
  readonly latency: number;
}

/** What a stall row's callers met: each caller handed no live token, by when it asked, in
 *  seconds, and what it was handed; and when, in seconds, each token landed. */
interface Through {
  readonly lapses: { readonly at: number; readonly handed: string }[];
  readonly landed: number[];
}

/** A caller every {@link STEP_SECONDS} through two of a token's lives. */
function everyStep(life: number, from = STEP_SECONDS): number[] {
  const callers: number[] = [];
  for (let at = from; at < 2 * life; at += STEP_SECONDS) callers.push(at);
  return callers;
}

/**
 * Runs `row` for two of its token's lives: a pod's client whose broker mints tokens of the row's
 * life, every trade that starts inside the stall held on this machine, its request never sent,
 * until its attempt runs out, and a caller at each of the row's moments. A caller handed anything
 * but a token still live when it is handed one is a lapse.
 *
 * The client is at rest when it waits on a timer alone: asleep in its retry loop, on a held trade
 * (its attempt's timeout), on a trade being answered (its latency), or idle with every caller
 * answered. A trade the broker answers is at rest once its token is in hand, which a caller that
 * cannot wait (an ended signal) reads.
 */
async function throughStall(row: StallRow): Promise<Through> {
  jest.useFakeTimers({ now: START });
  const landed: number[] = [];
  const lapses: { at: number; handed: string }[] = [];
  let trades = 0;
  let stallFrom = row.from === "renewal" ? Number.POSITIVE_INFINITY : START + row.from * 1000;
  let parked: "idle" | "asleep" | "held" | "answering" | "landing" | "busy" = "idle";
  let landing: string | null = null;
  let waiting = 0;
  const client = new BrokerTokenClient({
    brokerUrl: BROKER,
    key: await newDpopKey(),
    subject: POD,
    // The worst case of the jitter: every wait its whole length.
    random: () => 1,
    attemptMs: ATTEMPT_MS,
    log: () => {},
    sleep: (ms: number, signal?: AbortSignal) =>
      new Promise<void>((resolve) => {
        parked = "asleep";
        const wake = (): void => {
          clearTimeout(timer);
          parked = "busy";
          resolve();
        };
        const timer = setTimeout(wake, ms);
        signal?.addEventListener("abort", wake, { once: true });
      }),
    fetch: (async (_url: string | URL | Request, init?: RequestInit) => {
      trades += 1;
      const now = Date.now();
      if (row.from === "renewal" && trades === 2) stallFrom = now;
      if (now >= stallFrom && now < stallFrom + row.seconds * 1000) {
        parked = "held";
        const { promise, reject } = Promise.withResolvers<Response>();
        const signal = init?.signal;
        signal?.addEventListener(
          "abort",
          () => {
            parked = "busy";
            reject(signal.reason);
          },
          { once: true }
        );
        return await promise;
      }
      if (trades >= 2 && row.latency > 0) {
        // The broker's answer takes the row's latency on the fake clock; once it is in, the client
        // is busy reading it, not at rest, until the token lands.
        parked = "answering";
        const answered = Promise.withResolvers<void>();
        setTimeout(() => {
          parked = "busy";
          answered.resolve();
        }, row.latency * 1000);
        await answered.promise;
      }
      landing = `granted-${trades}`;
      parked = "landing";
      return Response.json(accepted(landing, row.life));
    }) as typeof fetch,
  });
  // Set as the row ends: closing the client answers a caller still waiting, which is no lapse.
  let ended = false;
  const ask = (): void => {
    const at = seconds();
    waiting += 1;
    client.token().then(
      (token) => {
        waiting -= 1;
        if (!ended && token.expiresAt.getTime() <= Date.now()) {
          lapses.push({
            at,
            handed: `a token that lapsed at ${(token.expiresAt.getTime() - START) / 1000} s`,
          });
        }
      },
      (error: unknown) => {
        waiting -= 1;
        if (ended) return;
        lapses.push({
          at,
          handed: error instanceof Error ? `${error.name}: ${error.message}` : String(error),
        });
      }
    );
  };
  // Whether the token the broker answered is in hand: a caller whose signal has ended is handed
  // the token in hand at once, and never starts a trade while one is under way.
  const probe = (): void => {
    const want = landing;
    if (parked !== "landing" || want === null) return;
    client.token(AbortSignal.abort()).then(
      (token) => {
        if (token.accessToken !== want || landing !== want) return;
        landing = null;
        parked = "idle";
        landed.push(seconds());
      },
      () => {}
    );
  };
  const atRest = (): boolean =>
    parked === "asleep" ||
    parked === "held" ||
    parked === "answering" ||
    (parked === "idle" && waiting === 0);
  const state = (): string =>
    `${parked}, ${waiting} callers waiting, ${trades} trades, at ${seconds()} s`;
  const end = 2 * row.life * 1000;
  for (const at of row.callers) setTimeout(ask, at * 1000);
  // The row ends at a timer of its own, so the driver always has a timer to move to.
  setTimeout(() => {}, end);
  ask();
  try {
    for (;;) {
      await turnsUntil("the client at rest", atRest, { each: probe, state });
      if (Date.now() - START >= end) break;
      jest.advanceTimersToNextTimer();
    }
  } finally {
    ended = true;
    client.close();
    jest.useRealTimers();
  }
  return { lapses, landed };
}

/** How long each row's trades take once the stall no longer holds them: a broker that answers in
 *  4 s, so the recovery has to leave the trade's own time, not only the held attempt's. */
const LATENCY = 4;

// The broker's default life, 900 s, through a stall of 400 s from the renewal: longer than the
// 300 s between a renewal five minutes ahead of the expiry and the expiry. The renewal at half the
// token's life leaves the loop 450 s; while the token is live its waits halve toward the expiry,
// so the first trade after the stall lands with 37 s of the token's life to spare, each trade
// after the stall taking 4 s.
test("a stall shorter than half the token's life, from the renewal on, leaves every caller a live token", async () => {
  const { lapses, landed } = await throughStall({
    life: 900,
    from: "renewal",
    seconds: 400,
    callers: everyStep(900),
    latency: LATENCY,
  });
  expect(lapses).toEqual([]);
  expect(landed[0]).toBe(0);
  expect(landed[1]).toBeGreaterThanOrEqual(850 + LATENCY);
  expect(landed[1]).toBeLessThan(900);
});

// A stall that holds the renewal for most of the token's second half, 350 s, and ends with a held
// attempt and more than twice a trade's own 4 s before the expiry: the loop's waits, halved toward
// the expiry, still land a trade in time.
test("a stall that holds most of the second half, ending with room for a trade, still leaves every caller a live token", async () => {
  const { lapses, landed } = await throughStall({
    life: 900,
    from: "renewal",
    seconds: 350,
    callers: everyStep(900),
    latency: LATENCY,
  });
  expect(lapses).toEqual([]);
  expect(landed[1]).toBeGreaterThanOrEqual(800 + LATENCY);
  expect(landed[1]).toBeLessThan(900);
});

// A client whose first caller after the token's half life asks at 740 s, with the stall from 450 s
// to 860 s: the renewal starts late, and its trades at 740 s, 785 s and 845 s are held. The wait
// after the third is cut to 12.5 s, half of what is left of the token, where the schedule's next
// step is 60 s, so the trade at 887.5 s lands at 891.5 s, before the lapse; the uncut 60 s wait
// would end past the expiry.
test("a renewal that starts late, at its first caller, still lands before the token lapses", async () => {
  const { lapses, landed } = await throughStall({
    life: 900,
    from: 450,
    seconds: 410,
    callers: everyStep(900, 740),
    latency: LATENCY,
  });
  expect(lapses).toEqual([]);
  expect(landed[1]).toBeGreaterThanOrEqual(860 + LATENCY);
  expect(landed[1]).toBeLessThan(900);
});

// The control: the same stall from the renewal of a 600 s token, whose half life is 300 s before
// its expiry, as a renewal five minutes ahead of the expiry is. The stall outlasts the token, so
// the callers from its expiry on are handed none: the check above can fail.
test("the control: the same stall from a renewal 300 s before the expiry lapses the token", async () => {
  const { lapses } = await throughStall({
    life: 600,
    from: "renewal",
    seconds: 400,
    callers: everyStep(600),
    latency: LATENCY,
  });
  expect(lapses.length).toBeGreaterThan(0);
  const first = lapses[0]?.at ?? 0;
  expect(first).toBeGreaterThanOrEqual(600);
  expect(first).toBeLessThan(700);
});

import { afterEach, expect, jest, test } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { newDpopKey } from "../dpop";
import type { SubjectToken, TokenSource } from "../source";
import { BrokerTokenClient } from "../token-client";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "../wire";
import { accepted } from "./stub";

const ATTEMPT_MS = 30_000;

const STEP_SECONDS = 10;

const START = 1_700_000_000_000;

const BROKER = "http://broker.test";

const POD: TokenSource = {
  read: async (): Promise<SubjectToken> => ({
    token: fixtureSecret("pod"),
    tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
  }),
  describe: () => "a pod's projected service-account token",
};

afterEach(() => {
  jest.useRealTimers();
});

function seconds(): number {
  return (Date.now() - START) / 1000;
}

interface StallRow {
  readonly life: number;
  readonly from: "renewal" | number;
  readonly seconds: number;
  readonly callers: readonly number[];
  readonly latency: number;
}

interface Through {
  readonly lapses: { readonly at: number; readonly handed: string }[];
  readonly landed: number[];
}

function everyStep(life: number, from = STEP_SECONDS): number[] {
  const callers: number[] = [];
  for (let at = from; at < 2 * life; at += STEP_SECONDS) callers.push(at);
  return callers;
}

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

const LATENCY = 4;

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

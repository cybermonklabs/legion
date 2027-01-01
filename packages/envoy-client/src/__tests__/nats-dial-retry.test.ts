import { afterEach, describe, expect, jest, test } from "bun:test";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled, until } from "@legion/test-fixtures/wait";
import { type ConnectionOptions, errors, type NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { LoggableError } from "../errors";
import {
  connectNats,
  NATS_DIAL_PLAN,
  type NatsDialHooks,
  type NatsDialPlan,
  natsConnectionOptions,
  natsDialBudget,
} from "../nats-connection";
import {
  type BrokerNatsCredential,
  type BrokerTokenRefusal,
  noAuthService,
} from "../nats-credential";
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
import { type HeldNatsTimers, holdNatsTimers } from "./held-nats-timers";

const servers: FakeNatsServer[] = [];
const connections: NatsConnection[] = [];
let nats: HeldNatsTimers | undefined;
afterEach(async () => {
  jest.useRealTimers();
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

function options(url: string): ConnectionOptions {
  return natsConnectionOptions({
    servers: [url],
    name: "retry-test",
    credential: { kind: "none" },
  });
}

interface DialRun {
  readonly steps: readonly string[];
  readonly delays: readonly number[];
  readonly bounds: readonly number[];
  readonly endedAt: number;
  readonly error?: { code?: unknown; message: string };
}

async function endingWaits(
  run: DrivenDial,
  what: string,
  endBound: () => boolean = () => false
): Promise<Outcome<NatsConnection>> {
  for (;;) {
    const next = await until(
      what,
      () => run.ended() ?? run.driven.held().find((timer) => timer.kind === "wait" || endBound())
    );
    if (!("kind" in next)) return next;
    run.driven.end(next);
  }
}

async function dialWith(
  server: FakeNatsServer,
  plan: NatsDialPlan,
  extra: {
    readonly timeout?: number;
    readonly silent?: (dial: number) => boolean;
    readonly stopAfterFirstFailure?: boolean;
    readonly stoppedFromStart?: boolean;
    readonly ignoreAuthErrorAbort?: boolean;
    readonly blockOnRetryMs?: number;
  } = {}
): Promise<DialRun> {
  nats = holdNatsTimers();
  const delays: number[] = [];
  let stopped = extra.stoppedFromStart === true;
  const run = dialOnDrivenClock(
    connect,
    {
      ...options(server.url),
      ...(extra.timeout === undefined ? {} : { timeout: extra.timeout }),
      ...(extra.ignoreAuthErrorAbort === true ? { ignoreAuthErrorAbort: true } : {}),
    },
    plan,
    {
      stopped: () => stopped,
      onRetry: (_error, delayMs) => {
        delays.push(delayMs);
        if (extra.stopAfterFirstFailure === true) stopped = true;
        if (extra.blockOnRetryMs !== undefined && delays.length === 1) {
          run.driven.advance(extra.blockOnRetryMs);
        }
      },
    }
  );
  const silent = extra.silent ?? (() => false);
  const ended = await endingWaits(
    run,
    "the dial's next wait, or the bound of a dial the server holds silent, or the dial's end",
    () => silent(run.dials.length) && server.connections() >= run.dials.length
  );
  if (ended.value !== undefined) connections.push(ended.value);
  return {
    steps: run.steps,
    delays,
    bounds: run.dials.map((dial) => dial.options.timeout ?? Number.NaN),
    endedAt: run.driven.clock.now(),
    error: ended.error,
  };
}

function dialsAndWaits(steps: readonly string[]): string[] {
  return steps.filter((step) => step.startsWith("dial ") || step.startsWith("wait "));
}

function redialsAfter(delays: readonly number[]): string[] {
  return [
    "dial 1",
    ...delays.flatMap((ms, i) => [`wait ${ms} armed`, `wait ${ms} ended`, `dial ${i + 2}`]),
  ];
}

describe("connectNats", () => {
  test("dials again once a wait of 250 ms, then one of 500 ms, has ended, and answers the third dial's connection", async () => {
    const server = fake((n) => (n < 2 ? "refuse" : "serve"));
    const dial = await dialWith(server, NATS_DIAL_PLAN);
    expect(dial.error).toBeUndefined();
    expect(dial.delays).toEqual([250, 500]);
    expect(dialsAndWaits(dial.steps)).toEqual(redialsAfter([250, 500]));
    expect(server.connections()).toBe(3);
  });

  // If this test fails because it is brittle, delete it.
  test("doubles each wait up to the plan's cap", async () => {
    const server = fake(() => "refuse");
    const dial = await dialWith(server, { firstDelayMs: 20, maxDelayMs: 80, budgetMs: 1_000 });
    expect(refusalOf(dial.error)).toEqual(["AuthorizationError", "Authentication Timeout"]);
    expect(dial.delays.slice(0, 4)).toEqual([20, 40, 80, 80]);
    expect(Math.max(...dial.delays)).toBe(80);
    expect(dial.delays).toEqual([20, 40, 80, 80, 80, 80, 80]);
    expect(dialsAndWaits(dial.steps)).toEqual(redialsAfter(dial.delays));
  });

  test("gives a later dial only the budget it has left", async () => {
    const server = fake((n) => (n === 0 ? "refuse" : "silent"));
    const dial = await dialWith(
      server,
      { firstDelayMs: 50, maxDelayMs: 50, budgetMs: 2_000 },
      { timeout: 1_000, silent: (n) => n > 1 }
    );
    expect(dial.error?.message).toBe("the NATS dial did not complete within 900 ms");
    expect(dial.bounds).toEqual([1_000, 1_000, 900]);
    expect(dial.endedAt).toBeLessThanOrEqual(2_000);
  });

  test("ends with the last dial's own error", async () => {
    const server = fake((n) => (n === 0 ? "refuse" : "close"));
    const dial = await dialWith(server, { firstDelayMs: 10, maxDelayMs: 10, budgetMs: 600 });
    expect(CLOSED_DIAL_REASONS).toContain(closedWith(dial.error));
    expect(server.connections()).toBeGreaterThanOrEqual(2);
  });

  test("starts no dial when its wait ran past the budget", async () => {
    const server = fake(() => "refuse");
    const dial = await dialWith(
      server,
      { firstDelayMs: 100, maxDelayMs: 100, budgetMs: 1_200 },
      { blockOnRetryMs: 700 }
    );
    expect(dial.delays).toEqual([100]);
    expect(refusalOf(dial.error)).toEqual(["AuthorizationError", "Authentication Timeout"]);
    expect(server.connections()).toBe(1);
  });

  test("starts no dial once its caller stopped before the first", async () => {
    const server = fake(() => "serve");
    const dial = await dialWith(server, NATS_DIAL_PLAN, { stoppedFromStart: true });
    expect(dial.error).toBeInstanceOf(LoggableError);
    expect(server.connections()).toBe(0);
  });

  test("starts no dial once its caller stops during a wait", async () => {
    const server = fake(() => "refuse");
    const dial = await dialWith(
      server,
      { firstDelayMs: 200, maxDelayMs: 200, budgetMs: 5_000 },
      { stopAfterFirstFailure: true }
    );
    expect(dial.delays).toEqual([200]);
    expect(refusalOf(dial.error)).toEqual(["AuthorizationError", "Authentication Timeout"]);
    expect(server.connections()).toBe(1);
  });

  test("does not dial again after an authorization refusal", async () => {
    const server = fake(() => "refuse-authorization");
    const dial = await dialWith(server, NATS_DIAL_PLAN);
    expect(refusalOf(dial.error)).toEqual(["AuthorizationError", "Authorization Violation"]);
    expect(dial.delays).toEqual([]);
    expect(server.connections()).toBe(1);
  });

  test("dials again after an authorization refusal of a credential renewed between dials", async () => {
    const server = fake((n) => (n === 0 ? "refuse-authorization" : "serve"));
    const dial = await dialWith(
      server,
      { firstDelayMs: 20, maxDelayMs: 20, budgetMs: 2_000 },
      { ignoreAuthErrorAbort: true }
    );
    expect(dial.error).toBeUndefined();
    expect(dial.delays).toEqual([20]);
    expect(server.connections()).toBe(2);
  });

  test("does not dial again after a failure no redial cures", async () => {
    let dials = 0;
    const error = await connectNats(
      async () => {
        dials += 1;
        throw new LoggableError(noAuthService("NATS_AUTH"));
      },
      options("nats://127.0.0.1:4222"),
      { firstDelayMs: 5, maxDelayMs: 5, budgetMs: 2_000 }
    ).catch((e: unknown) => e);
    expect(error).toBeInstanceOf(LoggableError);
    expect(dials).toBe(1);
  });

  test("bounds the first dial at the caller's firstBoundMs", async () => {
    const server = fake(() => "silent");
    nats = holdNatsTimers();
    const run = dialOnDrivenClock(
      connect,
      options(server.url),
      { ...NATS_DIAL_PLAN, budgetMs: 0 },
      { firstBoundMs: 300 }
    );
    const bound = await heldBound(run, () => server.connections() === 1);
    expect(bound.ms).toBe(300);
    expect(run.dials.map((dial) => dial.options.timeout)).toEqual([300]);
    run.driven.end(bound);
    const dial = await settled("the dial once its bound ended", run.outcome);
    expect(dial.error?.message).toBe("the NATS dial did not complete within 300 ms");
  });

  test("with no clock of its caller's, waits and bounds each dial on the process's own timers", async () => {
    jest.useFakeTimers();
    const dials: ConnectionOptions[] = [];
    let waiting = false;
    let stopped = false;
    let ended: Outcome<NatsConnection> | undefined;
    void outcomeOf(
      connectNats(
        async (dialOptions) => {
          dials.push(dialOptions);
          if (dials.length === 1) {
            throw Object.assign(new Error("the socket was reset"), { code: "ECONNRESET" });
          }
          stopped = true;
          return Promise.withResolvers<NatsConnection>().promise;
        },
        { timeout: 1_000 },
        { firstDelayMs: 250, maxDelayMs: 250, budgetMs: 5_000 },
        {
          stopped: () => stopped,
          onRetry: () => {
            waiting = true;
          },
        }
      )
    ).then((outcome) => {
      ended = outcome;
    });
    await turnsUntil("the first dial's failure and its wait", () => waiting);
    jest.advanceTimersByTime(249);
    await turn();
    expect(dials).toHaveLength(1);
    jest.advanceTimersByTime(1);
    await turnsUntil("the second dial", () => dials.length === 2);
    jest.advanceTimersByTime(999);
    await turn();
    expect(ended).toBeUndefined();
    jest.advanceTimersByTime(1);
    await turnsUntil("the second dial's end at its bound", () => ended !== undefined);
    expect(ended?.error?.message).toBe("the NATS dial did not complete within 1000 ms");
  });
});

describe("natsDialBudget", () => {
  // If this test fails because it is brittle, delete it.
  test("gives a pass's dial what the pass has left after the rest of it, at most the plan's budget, and none when nothing is left", () => {
    expect(natsDialBudget(90_000, 20_250, NATS_DIAL_PLAN)).toBe(25_000);
    expect(natsDialBudget(30_000, 20_250, NATS_DIAL_PLAN)).toBe(9_750);
    expect(natsDialBudget(7_500, 20_250, NATS_DIAL_PLAN)).toBe(0);
    expect(natsDialBudget(Number.POSITIVE_INFINITY, 20_250, NATS_DIAL_PLAN)).toBe(25_000);
  });
});

function brokerCredential(drops: readonly boolean[] = [], asksAgain = 0, renewsInMs?: number) {
  const seen = { refused: [] as string[], admitted: [] as (number | undefined)[], trades: 0 };
  const broker = {
    refused: (error: unknown): BrokerTokenRefusal => {
      seen.refused.push(error instanceof Error ? error.message : String(error));
      return {
        droppedBefore: false,
        dropped: drops[seen.refused.length - 1] === true,
        ...(seen.refused.length <= asksAgain ? { asksAgain: true } : {}),
      };
    },
    admitted: (dialedAt?: number) => {
      seen.admitted.push(dialedAt);
    },
    renew: async () => {
      seen.trades += 1;
    },
    renewsAt: () => (renewsInMs === undefined ? undefined : new Date(Date.now() + renewsInMs)),
  } as unknown as BrokerNatsCredential;
  return { credential: { kind: "broker", broker } as const, seen };
}

function refusalOf(error: Outcome<unknown>["error"]): [unknown, string | undefined] {
  return [error?.name, error?.message];
}

async function scriptedDials(
  refusals: readonly string[],
  hooks: Pick<NatsDialHooks, "credential" | "random"> = {},
  budgetMs = Number.POSITIVE_INFINITY
) {
  const delays: number[] = [];
  const dropsAt: number[] = [];
  let dials = 0;
  const run = dialOnDrivenClock(
    async () => {
      const refusal = refusals[dials];
      dials += 1;
      if (refusal !== undefined) throw new errors.AuthorizationError(refusal);
      return { close: async () => {} } as unknown as NatsConnection;
    },
    { servers: ["nats://127.0.0.1:4222"], ignoreAuthErrorAbort: true },
    { firstDelayMs: 250, maxDelayMs: 4_000, budgetMs },
    {
      ...hooks,
      onRetry: (_error, delayMs) => delays.push(delayMs),
      onTokenDropped: (_error, attempt) => dropsAt.push(attempt),
    }
  );
  const ended = await endingWaits(run, "the dial's next wait, or the dial's end");
  return { opened: ended.error === undefined, dials, delays, dropsAt, steps: run.steps };
}

const REFUSED = "Authorization Violation";
const TIMED_OUT = "Authentication Timeout";
const ACCOUNT_EXPIRED = "Account Authentication Expired";

describe("connectNats with a broker token", () => {
  test("waits 2-4 s, 4-8 s, 8-16 s, then 10-20 s after each refusal, its lowest at the lowest draw", async () => {
    const { credential } = brokerCredential();
    const run = await scriptedDials([REFUSED, REFUSED, REFUSED, REFUSED, REFUSED], {
      credential,
      random: () => 0,
    });
    expect(run.opened).toBe(true);
    expect(run.delays).toEqual([2_000, 4_000, 8_000, 10_000, 10_000]);
    expect(dialsAndWaits(run.steps)).toEqual(redialsAfter(run.delays));
  });

  test("and its highest at the highest draw", async () => {
    const { credential } = brokerCredential();
    const run = await scriptedDials([REFUSED, REFUSED, REFUSED, REFUSED, REFUSED], {
      credential,
      random: () => 1 - 1e-12,
    });
    expect(run.delays).toEqual([4_000, 8_000, 16_000, 20_000, 20_000]);
  });

  test("leaves the plan's wait for another failure where it was, undoubled by a refusal", async () => {
    const { credential } = brokerCredential();
    const run = await scriptedDials([REFUSED, TIMED_OUT, REFUSED, TIMED_OUT, TIMED_OUT], {
      credential,
      random: () => 0,
    });
    expect(run.delays).toEqual([2_000, 250, 4_000, 500, 1_000]);
  });

  test("a caller that names no broker credential keeps the plan's waits for a refusal, and drops nothing", async () => {
    const run = await scriptedDials([REFUSED, REFUSED, REFUSED]);
    expect(run.delays).toEqual([250, 500, 1_000]);
    expect(run.dropsAt).toEqual([]);
  });

  test("a refusal that drops the token starts a trade and is told at its dial; an admitted dial is told to the credential with when it began", async () => {
    const { credential, seen } = brokerCredential([false, true]);
    const started = Date.now();
    const run = await scriptedDials([REFUSED, REFUSED, REFUSED], { credential, random: () => 0 });
    expect(run.opened).toBe(true);
    expect(run.dropsAt).toEqual([2]);
    expect(seen.refused).toEqual([REFUSED, REFUSED, REFUSED]);
    expect(seen.trades).toBe(1);
    expect(seen.admitted).toHaveLength(1);
    expect(seen.admitted[0]).toBeGreaterThanOrEqual(started);
    expect(seen.admitted[0]).toBeLessThanOrEqual(Date.now());
  });

  test("a drop in the round that is admitted is told too, and the round's end ends its count", async () => {
    const { credential, seen } = brokerCredential([true, true]);
    const dropsAt: number[] = [];
    let serverRefuses = () => {};
    await connectNats(
      async (dialed: ConnectionOptions & { readonly dialFailed?: (error: unknown) => void }) => {
        serverRefuses = () => dialed.dialFailed?.(new errors.AuthorizationError(REFUSED));
        serverRefuses();
        return { close: async () => {} } as unknown as NatsConnection;
      },
      { servers: ["nats://127.0.0.1:4222", "nats://127.0.0.1:4223"] },
      NATS_DIAL_PLAN,
      { credential, onTokenDropped: (_error, attempt) => dropsAt.push(attempt) }
    );
    serverRefuses();
    expect(dropsAt).toEqual([1]);
    expect(seen.refused).toEqual([REFUSED]);
    expect(seen.trades).toBe(1);
  });

  test("a refusal of a token to try again takes the token anew before the next dial, and drops none", async () => {
    const { credential, seen } = brokerCredential([], 2);
    const run = await scriptedDials([REFUSED, REFUSED, REFUSED], { credential, random: () => 0 });
    expect(run.opened).toBe(true);
    expect(run.delays).toEqual([2_000, 4_000, 8_000]);
    expect(run.dropsAt).toEqual([]);
    expect(seen.trades).toBe(2);
  });

  test.each([
    ["ends where the token is due for its renewal", 2, 3_000, [2_000, 3_000, 8_000]],
    ["is the backoff's where that time has passed", 2, -1, [2_000, 4_000, 8_000]],
  ] as const)(
    "the wait after a refusal of a token to try again %s",
    async (_what, asksAgain, renewsInMs, delays) => {
      const { credential } = brokerCredential([], asksAgain, renewsInMs);
      jest.spyOn(Date, "now").mockReturnValue(1_000_000);
      try {
        const run = await scriptedDials([REFUSED, REFUSED, REFUSED], {
          credential,
          random: () => 0,
        });
        expect(run.delays).toEqual([...delays]);
      } finally {
        jest.restoreAllMocks();
      }
    }
  );

  test("asks the credential only of an authorization refusal, and waits on the backoff for the account's lapse too", async () => {
    const { credential, seen } = brokerCredential();
    const run = await scriptedDials([TIMED_OUT, ACCOUNT_EXPIRED, REFUSED], {
      credential,
      random: () => 0,
    });
    expect(seen.refused).toEqual([ACCOUNT_EXPIRED, REFUSED]);
    expect(run.delays).toEqual([250, 2_000, 4_000]);
  });

  test("tells of a drop at the last dial its budget affords, which no redial follows", async () => {
    const { credential, seen } = brokerCredential([false, true]);
    const run = await scriptedDials(
      [REFUSED, REFUSED, REFUSED],
      { credential, random: () => 0 },
      4_000
    );
    expect(run.opened).toBe(false);
    expect(run.dials).toBe(2);
    expect(run.delays).toEqual([2_000]);
    expect(run.dropsAt).toEqual([2]);
    expect(seen.trades).toBe(1);
  });
});

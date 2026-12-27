import { afterEach, expect, jest, test } from "bun:test";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { newDpopKey } from "../dpop";
import type { SubjectToken, TokenSource } from "../source";
import {
  type BrokerOperation,
  type BrokerToken,
  BrokerTokenClient,
  TRADE_ATTEMPT_MS,
} from "../token-client";
import {
  BrokerRefusedError,
  RegistrationPendingError,
  TradeRetryingError,
  TradeUnansweredError,
} from "../token-errors";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "../wire";
import { accepted, asking, keySetOutage, type StubAnswer } from "./stub";

const SESSION = "implementer-g1";

const UNREGISTERED = `pod_session_not_registered: No registration says this pod may write under the session name '${SESSION}'. A pod writes under a session name its deployment registered for it.`;

const POD: TokenSource = {
  read: async (): Promise<SubjectToken> => ({
    token: fixtureSecret("pod"),
    tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
  }),
  describe: () => "a pod's projected service-account token",
};

const SILENT_ATTEMPT_MS = 25;

const READY = { waitForReady: true } as const;

const APPROVER_UNREACHABLE =
  "The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server. Dispatch could not be asked what kind of member the machine login's approver is, so this broker cannot tell whether the token is held to one project; try again.";

const KEY_SET_OUTAGE = await keySetOutage();

type Answer =
  | "granted"
  | "pending"
  | "503"
  | "dispatch away"
  | "refused"
  | "connect refused"
  | "silent"
  | StubAnswer;

async function respond(answer: Answer, init: RequestInit | undefined): Promise<Response> {
  const signal = init?.signal;
  if (typeof answer === "object") {
    return Response.json(answer.body, { status: answer.status ?? 200, headers: answer.headers });
  }
  switch (answer) {
    case "granted":
      return Response.json(accepted(fixtureSecret("granted"), 600));
    case "pending":
      return Response.json(
        { error: "invalid_grant", error_description: UNREGISTERED },
        { status: 400 }
      );
    case "503":
      return new Response("the broker is away", { status: 503 });
    case "dispatch away":
      return Response.json(
        { error: "temporarily_unavailable", error_description: APPROVER_UNREACHABLE },
        { status: 503 }
      );
    case "refused":
      return Response.json({ error: "invalid_client" }, { status: 401 });
    case "connect refused":
      return await fetch("http://127.0.0.1:1/", signal === null ? {} : { signal });
    case "silent":
      await new Response(init?.body).arrayBuffer();
      return await new Promise<Response>((_resolve, reject) => {
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      });
  }
}

interface Rig {
  readonly client: BrokerTokenClient;
  readonly clock: { now: number };
  readonly waits: number[];
  readonly lines: string[];
  readonly arrivals: number[];
  trades(): number;
  advance(): void;
}

async function rig(
  answer: (trade: number, now: number) => Answer,
  budget: number,
  attemptMs: number
): Promise<Rig> {
  const clock = { now: 1_700_000_000_000 };
  const waits: number[] = [];
  const lines: string[] = [];
  const arrivals: number[] = [];
  const held: (() => void)[] = [];
  let trades = 0;
  let left = budget;
  const client = new BrokerTokenClient({
    brokerUrl: "http://broker.test",
    key: await newDpopKey(),
    subject: POD,
    session: SESSION,
    now: () => clock.now,
    random: () => 1,
    attemptMs,
    sleep: (ms: number, signal?: AbortSignal) => {
      waits.push(ms);
      if (left > 0) {
        left -= 1;
        clock.now += ms;
        return Promise.resolve();
      }
      return new Promise<void>((resolve) => {
        held.push(() => {
          clock.now += ms;
          resolve();
        });
        signal?.addEventListener("abort", () => resolve(), { once: true });
      });
    },
    log: (line: string) => lines.push(line),
    fetch: (async (_url: string | URL | Request, init?: RequestInit) => {
      trades += 1;
      arrivals.push(clock.now);
      return await respond(answer(trades, clock.now), init);
    }) as typeof fetch,
  });
  return {
    client,
    clock,
    waits,
    lines,
    arrivals,
    trades: () => trades,
    advance: () => held.shift()?.(),
  };
}

function until(ready: () => boolean, what: string): Promise<void> {
  return turnsUntil(what, ready, { each: () => jest.advanceTimersByTime(1) });
}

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

async function settledWith(call: Promise<unknown>, what: string): Promise<unknown> {
  const box = settlement(call);
  await until(() => box.outcome !== undefined, what);
  return box.outcome?.value;
}

async function outcome(call: Promise<BrokerToken>): Promise<unknown> {
  const box = settlement(call);
  for (let turns = 0; turns < 3 && box.outcome === undefined; turns += 1) await turn();
  return box.outcome === undefined ? "pending" : box.outcome.value;
}

interface Owning {
  readonly operation: BrokerOperation;
  readonly owed: Promise<void>[];
  end(reason: Error): void;
}

function owning(): Owning {
  const ends = new AbortController();
  const owed: Promise<void>[] = [];
  return {
    operation: {
      signal: ends.signal,
      owe: (settlement) => {
        owed.push(settlement);
      },
    },
    owed,
    end: (reason) => ends.abort(reason),
  };
}

interface Row {
  readonly answer: (trade: number, now: number) => Answer;
  readonly budget: number;
  readonly attemptMs?: number;
  readonly drive: (rig: Rig) => Promise<void>;
}

function waitsOut(outage: StubAnswer, waitMs: number): Row {
  return {
    answer: (n) => (n === 2 ? outage : "granted"),
    budget: 0,
    drive: async ({ client, clock, waits, lines, arrivals, trades, advance }) => {
      const first = await client.token();
      clock.now += 400_000;
      const waiting = client.token(new AbortController().signal, READY);
      await until(() => waits.length === 1, "at the wait after the 503");
      expect(await outcome(waiting)).toBe(first);
      expect(await outcome(client.token())).toBe(first);
      expect(trades()).toBe(2);
      expect(waits).toEqual([waitMs]);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain(
        "could not check a pod's projected service-account token, because its issuer's discovery document or key set could not be read: HTTP 503 temporarily_unavailable"
      );
      expect(lines[0]).toContain(`trading again in ${waitMs / 1000} s`);
      advance();
      await until(() => trades() === 3, "at the trade after the wait");
      expect((arrivals[2] as number) - (arrivals[1] as number)).toBe(waitMs);
      clock.now = first.expiresAt.getTime();
      const renewed = await settledWith(
        client.token(new AbortController().signal, READY),
        "the renewed token"
      );
      expect((renewed as BrokerToken).accessToken).toStartWith("granted-");
      expect(renewed).not.toBe(first);
      expect(trades()).toBe(3);
    },
  };
}

const ROWS: [string, Row][] = [
  [
    "pending, then granted: traded again on the short schedule, said once, and once more when the token lands",
    {
      answer: (n) => (n <= 2 ? "pending" : "granted"),
      budget: 10,
      drive: async ({ client, waits, lines, trades }) => {
        const token = await client.token();
        expect(token.accessToken).toStartWith("granted-");
        expect(trades()).toBe(3);
        expect(waits).toEqual([2_000, 4_000]);
        expect(lines).toHaveLength(2);
        expect(lines[0]).toContain(`no registration for this pod's session ${SESSION}`);
        expect(lines[1]).toContain(
          `answered this pod's session ${SESSION} once it was registered, 6 s and 2 failed trades after the first`
        );
      },
    },
  ],
  [
    "B1: pending, then a broker that never answers: each trade times out and is traded again, with a line at each wait",
    {
      answer: (n) => (n === 1 ? "pending" : "silent"),
      budget: 4,
      attemptMs: SILENT_ATTEMPT_MS,
      drive: async ({ client, waits, lines, trades }) => {
        const life = new AbortController();
        const call = client.token(life.signal, READY);
        await until(() => waits.length === 5, "at its fifth wait");
        expect(trades()).toBe(5);
        expect(waits).toEqual([2_000, 15_000, 30_000, 60_000, 120_000]);
        expect(lines).toHaveLength(5);
        for (const line of lines.slice(1)) {
          expect(line).toContain(
            `the trade of a pod's projected service-account token had no answer within ${SILENT_ATTEMPT_MS / 1000} s: this machine received no response headers`
          );
        }
        expect(await outcome(call)).toBe("pending");
        life.abort();
        const ended = await outcome(call);
        expect(ended).toBeInstanceOf(TradeRetryingError);
        expect((ended as Error).message).toContain("received no response headers");
        client.close();
      },
    },
  ],
  [
    "B2: pending, then a 503, then granted: the 503 is traded again, and the caller takes the token",
    {
      answer: (n) => (n === 1 ? "pending" : n === 2 ? "503" : "granted"),
      budget: 10,
      drive: async ({ client, waits, lines, trades }) => {
        const token = await client.token(new AbortController().signal, READY);
        expect(token.accessToken).toStartWith("granted-");
        expect(trades()).toBe(3);
        expect(waits).toEqual([2_000, 15_000]);
        expect(lines).toHaveLength(3);
        expect(lines[1]).toContain("HTTP 503");
        expect(lines[2]).toContain("once it was registered");
      },
    },
  ],
  [
    "B3: the broker cannot ask Dispatch a member kind through a 57 s restart of Dispatch, then grants: traded again with no person's action, and the caller takes the token",
    {
      answer: (n) => (n <= 3 ? "dispatch away" : "granted"),
      budget: 10,
      drive: async ({ client, waits, lines, trades }) => {
        const token = await client.token(new AbortController().signal, READY);
        expect(token.accessToken).toStartWith("granted-");
        expect(trades()).toBe(4);
        expect(waits).toEqual([15_000, 30_000, 60_000]);
        expect(lines).toHaveLength(3);
        for (const line of lines) expect(line).toContain("HTTP 503");
      },
    },
  ],
  [
    "refused: the loop ends at once, and a call before the next slot is told the same with no trade",
    {
      answer: () => "refused",
      budget: 10,
      drive: async ({ client, clock, lines, trades }) => {
        const first = await client.token().catch((error: unknown) => error);
        expect(first).toBeInstanceOf(BrokerRefusedError);
        expect((first as BrokerRefusedError).permanent).toBe(true);
        expect(trades()).toBe(1);
        expect(lines).toHaveLength(0);
        clock.now += 2_000;
        expect(await client.token().catch((error: unknown) => error)).toBe(first);
        expect(trades()).toBe(1);
        clock.now += 15_000;
        expect(await client.token().catch((error: unknown) => error)).toBeInstanceOf(
          BrokerRefusedError
        );
        expect(trades()).toBe(2);
      },
    },
  ],
  [
    "connect refused twice, then granted: each refused connection is a trade, and the wait doubles",
    {
      answer: (n) => (n <= 2 ? "connect refused" : "granted"),
      budget: 10,
      drive: async ({ client, waits, lines, trades }) => {
        const token = await client.token(new AbortController().signal, READY);
        expect(token.accessToken).toStartWith("granted-");
        expect(trades()).toBe(3);
        expect(waits).toEqual([15_000, 30_000]);
        expect(lines).toHaveLength(2);
        for (const line of lines) expect(line).toContain("http://broker.test");
      },
    },
  ],
  // If this test fails because it is brittle, delete it.
  [
    "never answers: the trade ends at its own timeout, and each caller is told what it waited for",
    {
      answer: () => "silent",
      budget: 0,
      attemptMs: SILENT_ATTEMPT_MS,
      drive: async ({ client, waits }) => {
        const early = new AbortController();
        const before = client.token(early.signal);
        early.abort(new Error("the caller's own deadline"));
        const unanswered = await outcome(before);
        expect(unanswered).toBeInstanceOf(TradeUnansweredError);
        expect((unanswered as Error).message).toBe(
          "the trade of a pod's projected service-account token has not reached the secrets broker yet: this machine is still reading the identity to trade, and the trade goes on in the background"
        );
        const fast = client.token().catch((error: unknown) => error);
        const late = new AbortController();
        const waiting = client.token(late.signal, READY).catch((error: unknown) => error);
        await until(() => waits.length === 1, "at its first wait");
        const told = await settledWith(fast, "the fail-fast caller told");
        expect(told).toBeInstanceOf(TradeRetryingError);
        expect((told as Error).message).toContain("received no response headers");
        late.abort();
        const named = await settledWith(waiting, "the waiting caller told at its deadline");
        expect(named).toBeInstanceOf(TradeRetryingError);
        expect((named as Error).message).toContain("received no response headers");
        client.close();
      },
    },
  ],
  [
    "B3: seven callers during a pending wait, a NATS reconnect's every 2 s, wake nothing",
    {
      answer: () => "pending",
      budget: 0,
      drive: async ({ client, clock, waits, trades, advance }) => {
        const first = client.token(new AbortController().signal).catch(() => undefined);
        await until(() => waits.length === 1, "at its first wait");
        for (let call = 0; call < 7; call++) {
          clock.now += 2_000;
          const deadline = new AbortController();
          const joined = client.token(deadline.signal);
          deadline.abort();
          expect(await outcome(joined)).toBeInstanceOf(RegistrationPendingError);
        }
        expect(trades()).toBe(1);
        advance();
        await until(() => trades() === 2, "at its second trade");
        client.close();
        await settledWith(first, "the first caller told the client closed");
      },
    },
  ],
  // If this test fails because it is brittle, delete it.
  [
    "a registration that lands just after a trade at the cap is traded for within one capped wait, 30 s",
    {
      answer: (n, now) => {
        if (n === 8) LANDS_AT.at = now + 1;
        return n <= 8 || now < LANDS_AT.at ? "pending" : "granted";
      },
      budget: 20,
      drive: async ({ client, clock, waits, trades }) => {
        const token = await client.token();
        expect(token.accessToken).toStartWith("granted-");
        expect(trades()).toBe(9);
        const untilNextTrade = clock.now - LANDS_AT.at;
        expect(untilNextTrade).toBeLessThan(30_000);
        expect(waits).toEqual([2_000, 4_000, 8_000, 16_000, 30_000, 30_000, 30_000, 30_000]);
      },
    },
  ],
  [
    "inside the renewal window, a caller whose deadline ends before the loop's first trade answers takes the live token in hand",
    {
      answer: (n) => (n === 1 ? "granted" : "silent"),
      budget: 10,
      attemptMs: SILENT_ATTEMPT_MS,
      drive: async ({ client, clock, trades }) => {
        const first = await client.token();
        clock.now += 400_000;
        const deadline = new AbortController();
        const call = client.token(deadline.signal);
        await until(() => trades() === 2, "at its second trade");
        deadline.abort();
        expect(await outcome(call)).toBe(first);
        client.close();
      },
    },
  ],
  [
    "after close, a waiting caller is told the client is closed, and nothing is traded again",
    {
      answer: () => "pending",
      budget: 0,
      drive: async ({ client, waits, trades }) => {
        const call = client.token();
        await until(() => waits.length === 1, "at its first wait");
        client.close();
        const told = await outcome(call);
        expect((told as Error).message).toBe(
          "the secrets broker client was closed, and trades no more"
        );
        expect(await outcome(client.token())).toBe(told);
        expect(trades()).toBe(1);
      },
    },
  ],
  [
    "after close, a fail-fast caller behind a failed trade is told the client is closed, not that it is retried",
    {
      answer: () => "503",
      budget: 0,
      drive: async ({ client, waits, trades }) => {
        const first = client.token().catch((error: unknown) => error);
        await until(() => waits.length === 1, "at its first wait");
        expect(await settledWith(first, "the fail-fast caller told")).toBeInstanceOf(
          TradeRetryingError
        );
        client.close();
        const told = await outcome(client.token());
        expect((told as Error).message).toBe(
          "the secrets broker client was closed, and trades no more"
        );
        expect(trades()).toBe(1);
      },
    },
  ],
  [
    "fail-fast: a caller behind a refused connection is told at once, and a wait-for-ready caller waits on",
    {
      answer: (n) => (n <= 1 ? "connect refused" : "granted"),
      budget: 0,
      drive: async ({ client, waits, trades, advance }) => {
        const ready = client.token(new AbortController().signal, READY);
        const fast = client.token(new AbortController().signal).catch((error: unknown) => error);
        await until(() => waits.length === 1, "at its first wait");
        const told = await settledWith(fast, "the fail-fast caller told");
        expect(told).toBeInstanceOf(TradeRetryingError);
        expect((told as Error).message).toContain("ECONNREFUSED");
        expect(await outcome(client.token())).toBeInstanceOf(TradeRetryingError);
        expect(trades()).toBe(1);
        expect(await outcome(ready)).toBe("pending");
        advance();
        expect(await settledWith(ready, "the wait-for-ready caller's token")).toMatchObject({
          accessToken: expect.stringMatching(/^granted-/),
        });
      },
    },
  ],
  [
    "fail-fast: a caller behind a 503 is told at once, and a pending registration still waits within its deadline",
    {
      answer: (n) => (n === 1 ? "503" : "pending"),
      budget: 0,
      drive: async ({ client, waits, trades, advance }) => {
        const fast = client.token(new AbortController().signal).catch((error: unknown) => error);
        await until(() => waits.length === 1, "at its first wait");
        const told = await settledWith(fast, "the fail-fast caller told");
        expect(told).toBeInstanceOf(TradeRetryingError);
        expect((told as Error).message).toContain("HTTP 503");
        advance();
        await until(() => trades() === 2 && waits.length === 2, "at its second wait");
        const deadline = new AbortController();
        const pending = client.token(deadline.signal);
        expect(await outcome(pending)).toBe("pending");
        deadline.abort();
        expect(await outcome(pending)).toBeInstanceOf(RegistrationPendingError);
        client.close();
      },
    },
  ],
  [
    "Retry-After: a trade answered 503 asking 45 s trades again no sooner than 45 s",
    waitsOut(asking(KEY_SET_OUTAGE, "45"), 45_000),
  ],
  [
    "Retry-After: a trade answered 503 asking 5 s trades at its own 15 s step",
    waitsOut(KEY_SET_OUTAGE, 15_000),
  ],
  [
    "Retry-After: a trade answered 503 asking 90 s waits 60 s",
    waitsOut(asking(KEY_SET_OUTAGE, "90"), 60_000),
  ],
  [
    "a caller's operation that ends lets the loop go: with no other caller holding it, its pause ends, the operation is handed the loop's settlement, and the loop trades no more",
    {
      answer: () => "503",
      budget: 0,
      drive: async ({ client, waits, trades }) => {
        const command = owning();
        const call = client.token(undefined, { ...READY, operation: command.operation });
        await until(() => waits.length === 1, "at the pause after the 503");
        command.end(new Error("the caller's deadline"));
        expect(await outcome(call)).toBeInstanceOf(TradeRetryingError);
        expect(command.owed).toHaveLength(1);
        expect(await settledWith(Promise.all(command.owed), "the loop to settle")).toEqual([
          undefined,
        ]);
        expect(trades()).toBe(1);
        expect(waits).toEqual([15_000]);
      },
    },
  ],
  [
    "a second caller whose operation is live keeps the loop trading after the first's ends, and only the second is handed the loop's settlement",
    {
      answer: () => "503",
      budget: 0,
      drive: async ({ client, waits, trades, advance }) => {
        const first = owning();
        const second = owning();
        const early = client.token(undefined, { ...READY, operation: first.operation });
        const late = client.token(undefined, { ...READY, operation: second.operation });
        await until(() => waits.length === 1, "at the pause after the first 503");
        first.end(new Error("the first caller's deadline"));
        expect(await outcome(early)).toBeInstanceOf(TradeRetryingError);
        expect(first.owed).toEqual([]);
        expect(await outcome(late)).toBe("pending");
        advance();
        await until(() => trades() === 2 && waits.length === 2, "at the second pause");
        second.end(new Error("the second caller's deadline"));
        expect(await outcome(late)).toBeInstanceOf(TradeRetryingError);
        expect(second.owed).toHaveLength(1);
        expect(await settledWith(Promise.all(second.owed), "the loop to settle")).toEqual([
          undefined,
        ]);
        expect(trades()).toBe(2);
        expect(waits).toEqual([15_000, 30_000]);
      },
    },
  ],
  [
    "a caller that names no operation keeps the loop trading, as before, after a caller that names one lets go, which is handed nothing to wait for",
    {
      answer: (n) => (n === 1 ? "503" : "granted"),
      budget: 0,
      drive: async ({ client, waits, trades, advance }) => {
        const command = owning();
        const bounded = client.token(undefined, { ...READY, operation: command.operation });
        const unbounded = client.token(new AbortController().signal, READY);
        await until(() => waits.length === 1, "at the pause after the 503");
        command.end(new Error("the bounded caller's deadline"));
        expect(await outcome(bounded)).toBeInstanceOf(TradeRetryingError);
        expect(command.owed).toEqual([]);
        advance();
        expect(await settledWith(unbounded, "the unbounded caller's token")).toMatchObject({
          accessToken: expect.stringMatching(/^granted-/),
        });
        expect(trades()).toBe(2);
      },
    },
  ],
];

const LANDS_AT = { at: Number.POSITIVE_INFINITY };

afterEach(() => {
  jest.useRealTimers();
});

test.each(ROWS)("%s", async (_name, row) => {
  jest.useFakeTimers();
  const one = await rig(row.answer, row.budget, row.attemptMs ?? TRADE_ATTEMPT_MS);
  try {
    await row.drive(one);
  } finally {
    one.client.close();
  }
});

test("a loop that no caller holds any more hands its operation a settlement that resolves only once its trade has ended", async () => {
  const windDown = Promise.withResolvers<void>();
  const order: string[] = [];
  let asked = 0;
  let stopped = false;
  const client = new BrokerTokenClient({
    brokerUrl: "http://broker.test",
    key: await newDpopKey(),
    subject: POD,
    session: SESSION,
    log: () => {},
    fetch: (async (_url: string | URL | Request, init?: RequestInit) => {
      asked += 1;
      await new Response(init?.body).arrayBuffer();
      const signal = init?.signal ?? undefined;
      const { promise, reject } = Promise.withResolvers<Response>();
      signal?.addEventListener(
        "abort",
        () => {
          stopped = true;
          void windDown.promise.then(() => {
            order.push("the trade ended");
            reject(signal.reason);
          });
        },
        { once: true }
      );
      return await promise;
    }) as typeof fetch,
  });
  try {
    const command = owning();
    const call = client
      .token(undefined, { ...READY, operation: command.operation })
      .catch((error: unknown) => error);
    await turnsUntil("the trade to reach the broker", () => asked === 1);
    command.end(new Error("the caller's deadline"));
    expect(await call).toBeInstanceOf(TradeUnansweredError);
    expect(command.owed).toHaveLength(1);
    void Promise.all(command.owed).then(() => order.push("the loop settled"));
    await turnsUntil("the trade to be told to stop", () => stopped);
    windDown.resolve();
    await turnsUntil("the loop to settle", () => order.includes("the loop settled"));
    expect(order).toEqual(["the trade ended", "the loop settled"]);
    expect(asked).toBe(1);
  } finally {
    windDown.resolve();
    client.close();
  }
});

test("while a loop no caller holds stops, a call that does not wait is told at once, and one that waits starts the next loop only once the first has settled, after the rest of its pause", async () => {
  const windDown = Promise.withResolvers<void>();
  const order: string[] = [];
  const pauses: { readonly ms: number; readonly end: () => void }[] = [];
  let asked = 0;
  const client = new BrokerTokenClient({
    brokerUrl: "http://broker.test",
    key: await newDpopKey(),
    subject: POD,
    session: SESSION,
    now: () => 1_700_000_000_000,
    random: () => 1,
    log: () => {},
    sleep: (ms: number, signal?: AbortSignal) =>
      new Promise<void>((resolve) => {
        pauses.push({ ms, end: resolve });
        signal?.addEventListener(
          "abort",
          () => {
            void windDown.promise.then(() => {
              order.push("the pause ended");
              resolve();
            });
          },
          { once: true }
        );
      }),
    fetch: (async (_url: string | URL | Request, init?: RequestInit) => {
      asked += 1;
      return await respond(asked === 1 ? "503" : "granted", init);
    }) as typeof fetch,
  });
  try {
    const first = owning();
    const call = client
      .token(undefined, { ...READY, operation: first.operation })
      .catch((error: unknown) => error);
    await turnsUntil("the pause after the 503", () => pauses.length === 1);
    first.end(new Error("the first caller's deadline"));
    expect(await call).toBeInstanceOf(TradeRetryingError);
    expect(first.owed).toHaveLength(1);
    void Promise.all(first.owed).then(() => order.push("the loop settled"));
    const told = settlement(client.token());
    await turnsUntil("the call that does not wait to be told", () => told.outcome !== undefined);
    expect(told.outcome?.value).toBeInstanceOf(TradeRetryingError);
    const second = owning();
    const waiting = settlement(client.token(undefined, { ...READY, operation: second.operation }));
    windDown.resolve();
    await turnsUntil("the next loop to wait out the rest of the pause", () => pauses.length === 2);
    expect(order).toEqual(["the pause ended", "the loop settled"]);
    expect(waiting.outcome).toBeUndefined();
    pauses[1]?.end();
    await turnsUntil("the waiting call's token", () => waiting.outcome !== undefined);
    expect(waiting.outcome?.value).toMatchObject({
      accessToken: expect.stringMatching(/^granted-/),
    });
    expect(asked).toBe(2);
    expect(pauses.map((pause) => pause.ms)).toEqual([15_000, 15_000]);
  } finally {
    windDown.resolve();
    client.close();
  }
});

test("once a loop its last operation let go has settled, a call that does not wait is still told at once, and a new loop takes up the rest of the pause", async () => {
  const pauses: { readonly ms: number; readonly end: () => void }[] = [];
  let asked = 0;
  const client = new BrokerTokenClient({
    brokerUrl: "http://broker.test",
    key: await newDpopKey(),
    subject: POD,
    session: SESSION,
    now: () => 1_700_000_000_000,
    random: () => 1,
    log: () => {},
    sleep: (ms: number, signal?: AbortSignal) =>
      new Promise<void>((resolve) => {
        pauses.push({ ms, end: resolve });
        signal?.addEventListener("abort", () => resolve(), { once: true });
      }),
    fetch: (async (_url: string | URL | Request, init?: RequestInit) => {
      asked += 1;
      return await respond(asked === 1 ? "503" : "granted", init);
    }) as typeof fetch,
  });
  try {
    const command = owning();
    const call = client
      .token(undefined, { ...READY, operation: command.operation })
      .catch((error: unknown) => error);
    await turnsUntil("the pause after the 503", () => pauses.length === 1);
    command.end(new Error("the command's deadline"));
    expect(await call).toBeInstanceOf(TradeRetryingError);
    expect(command.owed).toHaveLength(1);
    await Promise.all(command.owed);
    const told = settlement(client.token());
    await turnsUntil("the call that does not wait to be told", () => told.outcome !== undefined);
    expect(told.outcome?.value).toBeInstanceOf(TradeRetryingError);
    expect(pauses.map((pause) => pause.ms)).toEqual([15_000, 15_000]);
    expect(asked).toBe(1);
    pauses[1]?.end();
    expect(await client.token(undefined, READY)).toMatchObject({
      accessToken: expect.stringMatching(/^granted-/),
    });
    expect(asked).toBe(2);
  } finally {
    client.close();
  }
});

test("an operation that has already ended starts no trade and is handed nothing to wait for", async () => {
  let asked = 0;
  const client = new BrokerTokenClient({
    brokerUrl: "http://broker.test",
    key: await newDpopKey(),
    subject: POD,
    session: SESSION,
    log: () => {},
    fetch: (async (_url: string | URL | Request, init?: RequestInit) => {
      asked += 1;
      return await respond("granted", init);
    }) as typeof fetch,
  });
  try {
    const command = owning();
    const ended = new Error("the command's deadline");
    command.end(ended);
    const refused = await client
      .token(undefined, { ...READY, operation: command.operation })
      .catch((error: unknown) => error);
    expect(refused).toBe(ended);
    expect(command.owed).toEqual([]);
    expect(await client.token()).toMatchObject({
      accessToken: expect.stringMatching(/^granted-/),
    });
    expect(asked).toBe(1);
  } finally {
    client.close();
  }
});

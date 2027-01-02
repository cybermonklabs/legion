import { expect, test } from "bun:test";
import { URL_NOT_PRINTED } from "@legion/contracts/log-text";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, until } from "@legion/test-fixtures/wait";
import { signedIn, stubIssuer } from "../../test/sign-ins";
import { newDpopKey } from "../dpop";
import { personIdentity } from "../person-identity";
import { SIGNIN_COMMAND } from "../signins";
import type { SubjectToken, TokenSource } from "../source";
import { BrokerTokenClient, isOfTradeAfter, lastTradeBegun, renewalAt } from "../token-client";
import {
  BrokerRefusedError,
  isFinalRefusal,
  SignInEndedError,
  TradeRetryingError,
  TradeUnansweredError,
} from "../token-errors";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "../wire";
import { accepted, keySetOutage, refusalOf, stubBroker } from "./stub";

const PERSON = "ada@example.com";
const CLIENT_ID = "example-device-client";
const CLIENT_SECRET = fixtureSecret("client");

function countingSource(): TokenSource & { tokens: string[] } {
  const source = {
    tokens: [] as string[],
    read: async (): Promise<SubjectToken> => {
      const token = fixtureSecret("subject");
      source.tokens.push(token);
      return { token, tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES };
    },
    describe: () => "a scripted identity",
  };
  return source;
}

async function clientAt(
  url: string,
  clock: { now: number },
  source: TokenSource,
  sleep?: (ms: number, signal?: AbortSignal) => Promise<void>,
  random: () => number = () => 1
): Promise<BrokerTokenClient> {
  return new BrokerTokenClient({
    brokerUrl: url,
    key: await newDpopKey(),
    subject: source,
    now: () => clock.now,
    random,
    log: () => {},
    ...(sleep === undefined ? {} : { sleep }),
  });
}

async function told(call: Promise<unknown>): Promise<unknown> {
  return await call.then(
    () => null,
    (error: unknown) => error
  );
}

function answerOf(client: BrokerTokenClient): Promise<unknown> {
  return settled("the retry loop's answer to a fail-fast caller", told(client.token()));
}

test("the token in hand is reused until half its life, then traded again", async () => {
  const broker = stubBroker((_trade, count) => ({ body: accepted(`token-${count}`, 600) }));
  const clock = { now: Date.now() };
  const source = countingSource();
  const client = await clientAt(broker.url, clock, source);
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    clock.now += 299_999;
    expect((await client.token()).accessToken).toBe("token-1");
    expect(broker.trades.length).toBe(1);
    clock.now += 1;
    expect((await client.token()).accessToken).toBe("token-2");
    expect(broker.trades.length).toBe(2);
    expect(broker.trades[1]?.form.get("subject_token")).toBe(source.tokens[1] as string);
    expect(source.tokens).toHaveLength(2);
  } finally {
    client.close();
    broker.stop();
  }
});

const RENEWAL_CORPUS = new URL(
  "../../../envoy/internal/cipherclient/testdata/renewal.json",
  import.meta.url
);

interface RenewalRow {
  readonly name: string;
  readonly life_seconds: number;
  readonly renews_after_seconds: number;
}

interface RenewalCorpus {
  readonly version: number;
  readonly rows: readonly RenewalRow[];
}

const renewalCorpus = (await Bun.file(RENEWAL_CORPUS).json()) as RenewalCorpus;
if (renewalCorpus.version !== 2 || renewalCorpus.rows.length === 0) {
  throw new Error(
    `the renewal corpus is version ${renewalCorpus.version} with ${renewalCorpus.rows.length} rows, want version 2 with rows`
  );
}

test.each(renewalCorpus.rows.map((row) => [row.name, row] as const))(
  "the renewal corpus: %s",
  async (_, row) => {
    const landed = Date.now();
    const renews = landed + row.renews_after_seconds * 1000;
    expect(renewalAt(landed + row.life_seconds * 1000, landed)).toBe(renews);
    if (row.life_seconds <= 0) return;
    const broker = stubBroker((_trade, count) => ({
      body: accepted(`token-${count}`, row.life_seconds),
    }));
    const clock = { now: landed };
    const client = await clientAt(broker.url, clock, countingSource());
    try {
      expect((await client.token()).accessToken).toBe("token-1");
      clock.now = renews - 1;
      expect((await client.token()).accessToken).toBe("token-1");
      clock.now = renews;
      expect((await client.token()).accessToken).toBe("token-2");
      expect(broker.trades.length).toBe(2);
    } finally {
      client.close();
      broker.stop();
    }
  }
);

test.each([
  { life: 540, number: 0, renewsAfterMs: 216_000 },
  { life: 540, number: 1, renewsAfterMs: 270_000 },
  { life: 500, number: 1 / 3, renewsAfterMs: 216_666 },
])(
  "a token is renewed at a drawn time: a life of $life s and the number $number",
  async ({ life, number, renewsAfterMs }) => {
    const broker = stubBroker((_trade, count) => ({ body: accepted(`token-${count}`, life) }));
    const clock = { now: Date.now() };
    const numbers = [number];
    const random = () => numbers.shift() ?? 0.5;
    const client = await clientAt(broker.url, clock, countingSource(), undefined, random);
    const renews = clock.now + renewsAfterMs;
    try {
      const first = await client.token();
      for (const at of [clock.now, clock.now + 60_000, renews - 1]) {
        clock.now = at;
        expect(client.renewalOf(first)).toBe(renews);
        expect(await client.token()).toBe(first);
      }
      clock.now = renews;
      expect((await client.token()).accessToken).toBe("token-2");
      expect(broker.trades.length).toBe(2);
    } finally {
      client.close();
      broker.stop();
    }
  }
);

test("two callers that need a token at once make one trade", async () => {
  const broker = stubBroker((_trade, count) => ({ body: accepted(`token-${count}`, 600) }));
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource());
  try {
    const [first, second] = await Promise.all([client.token(), client.token()]);
    expect(first.accessToken).toBe("token-1");
    expect(second.accessToken).toBe("token-1");
    expect(broker.trades.length).toBe(1);
  } finally {
    broker.stop();
  }
});

test("a caller that joins a trade under way ends at its own signal", async () => {
  const broker = stubBroker((_trade, count) => ({ body: accepted(`token-${count}`, 600) }));
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  const source: TokenSource = {
    read: async () => {
      await held;
      return { token: "subject-1", tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES };
    },
    describe: () => "an identity that answers once the test lets it",
  };
  const client = await clientAt(broker.url, { now: Date.now() }, source);
  try {
    const first = client.token();
    const ended = new AbortController();
    const joined = client.token(ended.signal);
    ended.abort(new DOMException("The operation timed out.", "TimeoutError"));
    expect(await refusalOf(() => joined)).toBeInstanceOf(TradeUnansweredError);
    release();
    expect((await first).accessToken).toBe("token-1");
    expect(broker.trades.length).toBe(1);
  } finally {
    release();
    broker.stop();
  }
});

test("the starter's signal ends its own wait, and never the trade another caller waits on", async () => {
  const { promise: arrived, resolve: arrive } = Promise.withResolvers<void>();
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  const broker = stubBroker(async (_trade, count) => {
    arrive();
    await held;
    return { body: accepted(`token-${count}`, 600) };
  });
  const client = await clientAt(broker.url, { now: Date.now() }, countingSource());
  try {
    const ended = new AbortController();
    const starter = client.token(ended.signal);
    const joiner = client.token();
    await arrived;
    ended.abort(new DOMException("The operation timed out.", "TimeoutError"));
    const left = await refusalOf(() => starter);
    release();
    const joined = await joiner.then(
      (token) => token.accessToken,
      (error: unknown) => String(error)
    );
    expect({
      left: left?.name,
      joined,
      trades: broker.trades.length,
    }).toEqual({ left: "TradeUnansweredError", joined: "token-1", trades: 1 });
  } finally {
    release();
    broker.stop();
  }
});

test("a broker that does not answer leaves the token in hand working until it lapses", async () => {
  const broker = stubBroker((_trade, count) =>
    count === 1 ? { body: accepted("token-1", 600) } : { status: 503, body: { error: "down" } }
  );
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource());
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    clock.now += 560_000;
    expect((await client.token()).accessToken).toBe("token-1");
    expect(broker.trades.length).toBe(2);
    clock.now += 60_000;
    const refusal = await answerOf(client);
    expect(refusal).toBeInstanceOf(TradeRetryingError);
    expect((refusal as Error).message).toContain("503");
    expect(isFinalRefusal(refusal)).toBe(false);
  } finally {
    client.close();
    broker.stop();
  }
});

test.each([
  ["the library refuses", (token: string) => ({ access_token: token, expires_in: 600 })],
  [
    "this client refuses",
    (token: string) => ({
      access_token: token,
      issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
      token_type: "Bearer",
      expires_in: 600,
    }),
  ],
] as const)(
  "an answer %s names the broker only where its URL is plain, and keeps no cause",
  async (_, body) => {
    const password = fixtureSecret("pw");
    const leaked = `canary-token-${crypto.randomUUID()}`;
    const broker = stubBroker(() => ({ body: body(leaked) }));
    const withUser = broker.url.replace("http://", `http://operator:${password}@`);
    try {
      for (const [url, named] of [
        [broker.url, `${broker.url}/`],
        [withUser, `the broker URL ${URL_NOT_PRINTED}`],
      ] as const) {
        const client = await clientAt(url, { now: Date.now() }, countingSource());
        const refusal = await answerOf(client);
        client.close();
        if (!(refusal instanceof TradeRetryingError)) throw new Error("the trade was answered");
        expect(refusal.message).toContain(named);
        expect(refusal.cause).toBeUndefined();
        expect(Bun.inspect(refusal)).not.toContain(leaked);
        expect(Bun.inspect(refusal)).not.toContain(password);
      }
    } finally {
      broker.stop();
    }
  }
);

// If this test fails because it is brittle, delete it.
test("a token pasted as the broker's URL is refused, and named in no part", async () => {
  const pasted = `ya29.canary-pasted-${crypto.randomUUID()}`;
  const refusal = await clientAt(pasted, { now: Date.now() }, countingSource()).then(
    () => undefined,
    (error: unknown) => error
  );
  if (!(refusal instanceof Error)) throw new Error("the client was made");
  expect(refusal.message).toBe("broker client: the broker URL is not an http or https URL");
  expect(Bun.inspect(refusal)).not.toContain(pasted);
});

test("a trade that got no answer names the failure by its class", async () => {
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => new Response(null, { status: 204 }),
  });
  const url = server.url.origin;
  await server.stop(true);
  const client = await clientAt(url, { now: Date.now() }, countingSource());
  const refusal = await answerOf(client);
  client.close();
  if (!(refusal instanceof TradeRetryingError)) throw new Error("the trade was answered");
  expect(refusal.message).toBe(
    `trade a scripted identity at ${url}/v1/oauth/token: ECONNREFUSED, and the trade is being retried in the background`
  );
  expect(refusal.cause).toBeUndefined();
});

test("a refusal of the identity stops at once, whatever is in hand", async () => {
  const broker = stubBroker((_trade, count) =>
    count === 1
      ? { body: accepted("token-1", 600) }
      : {
          status: 400,
          body: {
            error: "invalid_grant",
            error_description: "no entry lists the account this token names",
          },
        }
  );
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource());
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    clock.now += 560_000;
    const refusal = await client.token().then(
      () => null,
      (error: unknown) => error
    );
    expect(refusal).toBeInstanceOf(BrokerRefusedError);
    expect((refusal as Error).message).toBe(
      "the secrets broker refused a scripted identity: HTTP 400 invalid_grant: no entry lists the account this token names"
    );
    await expect(client.token()).rejects.toThrow("no entry lists the account this token names");
    expect(broker.trades.length).toBe(2);
  } finally {
    client.close();
    broker.stop();
  }
});

test("the broker's rate limit leaves the token in hand working until it lapses", async () => {
  const broker = stubBroker((_trade, count) =>
    count === 1
      ? { body: accepted("token-1", 600) }
      : {
          status: 429,
          body: {
            error: "invalid_request",
            error_description: "too many token requests; try again later",
          },
        }
  );
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource());
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    clock.now += 560_000;
    expect((await client.token()).accessToken).toBe("token-1");
    expect(broker.trades.length).toBe(2);
    clock.now += 60_000;
    const refusal = await answerOf(client);
    expect(refusal).toBeInstanceOf(TradeRetryingError);
    expect(isFinalRefusal(refusal)).toBe(false);
    expect((refusal as Error).message).toContain("too many token requests; try again later");
  } finally {
    client.close();
    broker.stop();
  }
});

test("Retry-After: a live token in hand is answered at once and the broker is not asked before the wait ends", async () => {
  const outage = await keySetOutage();
  const clock = { now: Date.now() };
  const arrivals: number[] = [];
  const arrived = Promise.withResolvers<void>();
  const broker = stubBroker((_trade, count) => {
    arrivals.push(clock.now);
    if (count === 3) arrived.resolve();
    return count === 2 ? outage : { body: accepted(`token-${count}`, 600) };
  });
  const waits: number[] = [];
  const held: (() => void)[] = [];
  const sleep = (ms: number, signal?: AbortSignal): Promise<void> => {
    waits.push(ms);
    const { promise, resolve } = Promise.withResolvers<void>();
    held.push(() => {
      clock.now += ms;
      resolve();
    });
    signal?.addEventListener("abort", () => resolve(), { once: true });
    return promise;
  };
  const client = await clientAt(broker.url, clock, countingSource(), sleep);
  try {
    const first = await client.token();
    expect(first.accessToken).toBe("token-1");
    clock.now += 400_000;
    expect(await client.token()).toBe(first);
    expect(arrivals).toHaveLength(2);
    for (const step of [0, 4_000]) {
      clock.now += step;
      expect(await client.token()).toBe(first);
    }
    expect(arrivals).toHaveLength(2);
    expect(waits).toEqual([15_000]);
    for (const release of held.splice(0)) release();
    await settled("the loop's trade after its wait", arrived.promise);
    expect((arrivals[2] as number) - (arrivals[1] as number)).toBeGreaterThanOrEqual(5_000);
    clock.now = first.expiresAt.getTime();
    const renewed = await settled(
      "the renewal's token",
      client.token(undefined, { waitForReady: true })
    );
    expect(renewed.accessToken).toBe("token-3");
    expect(arrivals).toHaveLength(3);
  } finally {
    client.close();
    broker.stop();
  }
});

test.each([
  [408, false],
  [429, false],
  [400, true],
  [403, true],
] as const)("a trade answered %i with an OAuth error is final: %p", async (status, final) => {
  const third = Promise.withResolvers<void>();
  const broker = stubBroker((_trade, count) => {
    if (count === 3) third.resolve();
    return count === 2
      ? {
          status,
          body: { error: "invalid_request", error_description: "the stand-in answered this trade" },
        }
      : { body: accepted(`token-${count}`, 600) };
  });
  const held: (() => void)[] = [];
  const sleep = (_ms: number, signal?: AbortSignal): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    held.push(resolve);
    signal?.addEventListener("abort", () => resolve(), { once: true });
    return promise;
  };
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource(), sleep);
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    clock.now += 560_000;
    const second = await told(client.token());
    expect(broker.trades.length).toBe(2);
    if (final) {
      expect(second).toBeInstanceOf(BrokerRefusedError);
      expect(isFinalRefusal(second)).toBe(true);
      return;
    }
    expect(second).toBeNull();
    for (const release of held.splice(0)) release();
    await third.promise;
    expect(broker.trades.length).toBe(3);
  } finally {
    client.close();
    broker.stop();
  }
});

test("a broker asking for a nonce is answered with one in the next proof", async () => {
  const broker = stubBroker((trade, count) => {
    if (count === 1) {
      return { status: 400, body: { error: "use_dpop_nonce" }, nonce: "nonce-from-the-broker" };
    }
    return trade.proofClaims.nonce === "nonce-from-the-broker"
      ? { body: accepted("token-after-the-nonce", 600) }
      : { status: 400, body: { error: "use_dpop_nonce" }, nonce: "nonce-from-the-broker" };
  });
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource());
  try {
    expect((await client.token()).accessToken).toBe("token-after-the-nonce");
    expect(broker.trades.length).toBe(2);
    expect(broker.trades[0]?.proofClaims.nonce).toBeUndefined();
  } finally {
    broker.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("a sign-in the issuer ended drops the token in hand, while an issuer that is down keeps it", async () => {
  const broker = stubBroker((_trade, count) => ({ body: accepted(`token-${count}`, 600) }));
  const issuer = await stubIssuer({
    clientId: CLIENT_ID,
    person: PERSON,
    answer: (count) => {
      if (count === 2 || count === 4) return { status: 503, body: "Service Unavailable" };
      if (count === 3) {
        return {
          status: 400,
          body: { error: "invalid_grant", error_description: "Token has been expired or revoked." },
        };
      }
      return undefined;
    },
  });
  const clock = { now: Date.now() };
  const source = personIdentity(await signedIn(PERSON, { client_id: CLIENT_ID }), {
    issuer: issuer.url,
    clientId: CLIENT_ID,
    clientSecret: CLIENT_SECRET,
  });
  const held: (() => void)[] = [];
  const sleep = (_ms: number, signal?: AbortSignal): Promise<void> =>
    new Promise<void>((resolve) => {
      held.push(resolve);
      signal?.addEventListener("abort", () => resolve(), { once: true });
    });
  const client = await clientAt(broker.url, clock, source, sleep);
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    expect(broker.trades[0]?.form.get("subject_token")).toBe(issuer.idTokens[0] as string);
    clock.now += 560_000;
    expect((await client.token()).accessToken).toBe("token-1");
    expect((await client.token()).accessToken).toBe("token-1");
    held.shift()?.();
    const ended = await until("a caller told that the sign-in ended", () => told(client.token()));
    expect(ended).toBeInstanceOf(SignInEndedError);
    expect((ended as Error).message).toContain(SIGNIN_COMMAND);
    clock.now += 60_000;
    const down = await answerOf(client);
    expect(down).toBeInstanceOf(TradeRetryingError);
    expect((down as Error).message).toContain("HTTP 503");
    expect(broker.trades.length).toBe(1);
  } finally {
    client.close();
    broker.stop();
    issuer.stop();
  }
});

// If this test fails because it is brittle, delete it.
test("a broker's refusal of a person's trade names their sign-in", async () => {
  const broker = stubBroker(() => ({
    status: 400,
    body: {
      error: "invalid_grant",
      error_description: `${PERSON} revoked this machine's sign-in`,
    },
  }));
  const issuer = await stubIssuer({ clientId: CLIENT_ID, person: PERSON });
  const source = personIdentity(await signedIn(PERSON), {
    issuer: issuer.url,
    clientId: CLIENT_ID,
    clientSecret: CLIENT_SECRET,
  });
  const client = await clientAt(broker.url, { now: Date.now() }, source);
  try {
    await expect(client.token()).rejects.toThrow(
      `the secrets broker refused ${PERSON}'s sign-in on this machine: HTTP 400 invalid_grant: (its text is withheld)`
    );
  } finally {
    broker.stop();
    issuer.stop();
  }
});

test("drop() makes the next token() trade, and leaves a trade under way alone", async () => {
  const arrived = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const broker = stubBroker(async (_trade, count) => {
    if (count === 3) {
      arrived.resolve();
      await release.promise;
    }
    return { body: accepted(`token-${count}`, 600) };
  });
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource());
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    client.drop();
    expect((await client.token()).accessToken).toBe("token-2");
    expect(broker.trades.length).toBe(2);
    clock.now += 560_000;
    const trading = client.token();
    await settled(
      "the broker receives the pending trade",
      Promise.race([arrived.promise, trading])
    );
    client.drop();
    const joining = client.token();
    release.resolve();
    const [first, second] = await Promise.all([trading, joining]);
    expect(first.accessToken).toBe("token-3");
    expect(second.accessToken).toBe("token-3");
    expect((await client.token()).accessToken).toBe("token-3");
    expect(broker.trades.length).toBe(3);
  } finally {
    release.resolve();
    client.close();
    broker.stop();
  }
});

test("a client says why it has no token until a trade brings one", async () => {
  const broker = stubBroker((_trade, count) =>
    count === 1
      ? { status: 400, body: { error: "invalid_grant", error_description: "this key was revoked" } }
      : { body: accepted(`token-${count}`, 600) }
  );
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource());
  try {
    expect(client.whyNone()).toBeUndefined();
    const refusal = await told(client.token());
    expect(refusal).toBeInstanceOf(Error);
    expect(client.whyNone()).toBe(refusal);
    clock.now += 600_000;
    expect((await client.token()).accessToken).toBe("token-2");
    expect(client.whyNone()).toBeUndefined();
  } finally {
    client.close();
    broker.stop();
  }
});

test("a token that a caller joined is of a trade from before the call, and the next one is not", async () => {
  const arrived = Promise.withResolvers<void>();
  const release = Promise.withResolvers<void>();
  const broker = stubBroker(async (_trade, count) => {
    arrived.resolve();
    await release.promise;
    return { body: accepted(`token-${count}`, 600) };
  });
  const client = await clientAt(broker.url, { now: Date.now() }, countingSource());
  try {
    const before = lastTradeBegun();
    const trading = client.token();
    await arrived.promise;
    const called = lastTradeBegun();
    const joining = client.token();
    release.resolve();
    const [first, joined] = await Promise.all([trading, joining]);
    expect(isOfTradeAfter(first, before)).toBe(true);
    expect(isOfTradeAfter(joined, called)).toBe(false);
    client.drop();
    expect(isOfTradeAfter(await client.token(), called)).toBe(true);
  } finally {
    release.resolve();
    client.close();
    broker.stop();
  }
});

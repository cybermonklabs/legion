import { expect, test } from "bun:test";
import { URL_NOT_PRINTED } from "@legion/contracts/log-text";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled, until } from "@legion/test-fixtures/wait";
import { signedIn, stubIssuer } from "../../test/sign-ins";
import { newDpopKey } from "../dpop";
import { personIdentity } from "../person-identity";
import { SIGNIN_COMMAND } from "../signins";
import type { SubjectToken, TokenSource } from "../source";
import { BrokerTokenClient, renewalAt } from "../token-client";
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

/** A source that answers a token of its own at each read, so a renewal is visibly a fresh one.
 *  `tokens` is each token it answered, in order. */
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
  renewBeforeMs = 60_000,
  sleep?: (ms: number, signal?: AbortSignal) => Promise<void>
): Promise<BrokerTokenClient> {
  return new BrokerTokenClient({
    brokerUrl: url,
    key: await newDpopKey(),
    subject: source,
    renewBeforeMs,
    now: () => clock.now,
    random: () => 1,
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

/** What a fail-fast caller of `client` is told, which the retry loop tells it as soon as the trade
 *  it waits on has failed: what that trade came to. Waited for through the shared wait, so a call
 *  that never answers fails at the row's deadline, naming it. */
function answerOf(client: BrokerTokenClient): Promise<unknown> {
  return settled("the retry loop's answer to a fail-fast caller", told(client.token()));
}

test("the token in hand is reused until the renewal window, then traded again", async () => {
  const broker = stubBroker((_trade, count) => ({ body: accepted(`token-${count}`, 600) }));
  const clock = { now: Date.now() };
  const source = countingSource();
  const client = await clientAt(broker.url, clock, source);
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    clock.now += 500_000;
    expect((await client.token()).accessToken).toBe("token-1");
    expect(broker.trades.length).toBe(1);
    clock.now += 60_000;
    expect((await client.token()).accessToken).toBe("token-2");
    expect(broker.trades.length).toBe(2);
    expect(broker.trades[1]?.form.get("subject_token")).toBe(source.tokens[1] as string);
    expect(source.tokens).toHaveLength(2);
  } finally {
    broker.stop();
  }
});

// A token that lives less than the renewal window, such as the 270 seconds the broker gives a
// restricted member's machine login, is reused until halfway through its life, as the Go client
// renews one (`renewalAt`, packages/envoy/internal/cipherclient/brokerclient.go), not traded
// again at every call: a client that renewed it at once would trade at every Dispatch request
// and every reconnect, into the broker's per-address bucket.
test("a token shorter than the renewal window is reused until halfway through its life", async () => {
  const broker = stubBroker((_trade, count) => ({ body: accepted(`token-${count}`, 300) }));
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource(), 5 * 60_000);
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    clock.now += 100_000;
    expect((await client.token()).accessToken).toBe("token-1");
    expect(broker.trades.length).toBe(1);
    clock.now += 60_000;
    expect((await client.token()).accessToken).toBe("token-2");
    expect(broker.trades.length).toBe(2);
  } finally {
    broker.stop();
  }
});

/** The renewal corpus beside the Go client, read by relative path, never a copy: the Go suite's
 *  `TestRenewalCorpus` replays the same rows through its `renewalAt`. */
const RENEWAL_CORPUS = new URL(
  "../../../envoy/internal/cipherclient/testdata/renewal.json",
  import.meta.url
);

interface RenewalRow {
  readonly name: string;
  readonly life_seconds: number;
  readonly renew_before_seconds: number;
  readonly renews_after_seconds: number;
}

interface RenewalCorpus {
  readonly version: number;
  readonly rows: readonly RenewalRow[];
}

const renewalCorpus = (await Bun.file(RENEWAL_CORPUS).json()) as RenewalCorpus;
// Refused as the Go suite's `readRenewalCorpus` refuses it, so neither suite replays a corpus the
// other refuses.
if (renewalCorpus.version !== 1 || renewalCorpus.rows.length === 0) {
  throw new Error(
    `the renewal corpus is version ${renewalCorpus.version} with ${renewalCorpus.rows.length} rows, want version 1 with rows`
  );
}

test.each(renewalCorpus.rows.map((row) => [row.name, row] as const))(
  "the renewal corpus: %s",
  async (_, row) => {
    const landed = Date.now();
    const window = row.renew_before_seconds * 1000;
    const renews = landed + row.renews_after_seconds * 1000;
    expect(renewalAt(landed + row.life_seconds * 1000, landed, window)).toBe(renews);
    // The broker mints no token that lives no time at all, and the client refuses one.
    if (row.life_seconds <= 0) return;
    const broker = stubBroker((_trade, count) => ({
      body: accepted(`token-${count}`, row.life_seconds),
    }));
    const clock = { now: landed };
    const client = await clientAt(broker.url, clock, countingSource(), window);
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
    // Past its expiry there is nothing live left, so the caller is told what the retry loop's
    // last trade came to, rather than writing with no identity.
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

// A failed trade's text names the broker and what went wrong, and a caller prints it: a plain
// broker URL by itself, and one that carries user info (AGENT_SECRETS_URL can) by its fixed phrase
// alone, no part of it; and no error keeps the library's as its cause, since the body the library
// read hangs off it. The retry loop trades again on such an answer, so a fail-fast caller is told
// the text once the trade failed.
test.each([
  // The library refuses a 200 with no token_type, and hangs the body it read off its error.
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

// A broker URL that is no http or https URL may be a token pasted where the URL goes, so the
// client refuses it before any trade and names no part of it.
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

// A trade that got no answer is named by the failure's class: the runtime's message repeats the
// host it was handed, and the broker is named by `urlForText` already.
test("a trade that got no answer names the failure by its class", async () => {
  const client = await clientAt("http://127.0.0.1:1", { now: Date.now() }, countingSource());
  const refusal = await answerOf(client);
  client.close();
  if (!(refusal instanceof TradeRetryingError)) throw new Error("the trade was answered");
  expect(refusal.message).toBe(
    "trade a scripted identity at http://127.0.0.1:1/v1/oauth/token: ECONNREFUSED, and the trade is being retried in the background"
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
    expect(client.token()).rejects.toThrow("no entry lists the account this token names");
    expect(broker.trades.length).toBe(2);
  } finally {
    client.close();
    broker.stop();
  }
});

test("the broker's rate limit leaves the token in hand working until it lapses", async () => {
  // The broker's token endpoint spends a bucket per source address, and a bucket refills: a 429
  // is one of the refusals a later trade may be answered differently, so a client that holds a
  // live token keeps writing with it rather than failing every call through the renewal window.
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

// The broker answers a renewal 503 with `Retry-After` when it could not check the identity's
// token, because the key set of its issuer could not be read: its own answer, as its real server
// wrote it, asking for 5 s. The live token in hand answers every caller at once through that wait,
// with no trade, and the loop trades again no sooner than the wait allows: here its own 15 s step,
// the longer of the two.
test("Retry-After: a live token in hand is answered at once and the broker is not asked before the wait ends", async () => {
  const outage = await keySetOutage();
  const clock = { now: Date.now() };
  const arrivals: number[] = [];
  const broker = stubBroker((_trade, count) => {
    arrivals.push(clock.now);
    return count === 2 ? outage : { body: accepted(`token-${count}`, 600) };
  });
  // The retry loop's waits are held until the row lets them go, each then moving the clock by its
  // length.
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
  const client = await clientAt(broker.url, clock, countingSource(), 60_000, sleep);
  try {
    const first = await client.token();
    expect(first.accessToken).toBe("token-1");
    // Into the renewal window: the renewal meets the outage, and the caller is answered the live
    // token in hand.
    clock.now += 560_000;
    expect(await client.token()).toBe(first);
    expect(arrivals).toHaveLength(2);
    // At once and 4 s into the 5 s the broker asked for: the token in hand, with no trade.
    for (const step of [0, 4_000]) {
      clock.now += step;
      expect(await client.token()).toBe(first);
    }
    expect(arrivals).toHaveLength(2);
    expect(waits).toEqual([15_000]);
    // The loop's wait ends, and its trade is the next the broker sees, past the 5 s.
    for (const release of held.splice(0)) release();
    await until("the loop's trade after its wait", () => arrivals.length === 3);
    expect((arrivals[2] as number) - (arrivals[1] as number)).toBeGreaterThanOrEqual(5_000);
    // Once the first token has lapsed, a caller that waits for ready takes the renewal's.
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

// An outage (a 408, a 429, a 5xx: `outage` of `@legion/contracts/http-status`) is no refusal a
// trade ends on, whatever OAuth error its body names: the token in hand stays, and the next trade
// is tried. A 400 or a 403 refusal is final, and drops the token in hand.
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
  // The retry loop's waits are held until the row lets them go, so no clock decides the row.
  const held: (() => void)[] = [];
  const sleep = (_ms: number, signal?: AbortSignal): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    held.push(resolve);
    signal?.addEventListener("abort", () => resolve(), { once: true });
    return promise;
  };
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource(), 60_000, sleep);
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

test("a final refusal is the broker's permanent one or a sign-in the issuer ended", () => {
  const identity = "a scripted identity";
  expect(isFinalRefusal(new BrokerRefusedError(400, "invalid_grant", "revoked", identity))).toBe(
    true
  );
  expect(isFinalRefusal(new BrokerRefusedError(429, "invalid_request", "", identity))).toBe(false);
  expect(isFinalRefusal(new BrokerRefusedError(400, "invalid_dpop_proof", "", identity))).toBe(
    false
  );
  expect(isFinalRefusal(new SignInEndedError("https://accounts.example", PERSON))).toBe(true);
  expect(isFinalRefusal(new Error("the broker answered HTTP 503"))).toBe(false);
});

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
  // The retry loop's waits pass only when this row lets them, so what follows a failed renewal is
  // the loop's next trade, at its slot.
  const held: (() => void)[] = [];
  const sleep = (_ms: number, signal?: AbortSignal): Promise<void> =>
    new Promise<void>((resolve) => {
      held.push(resolve);
      signal?.addEventListener("abort", () => resolve(), { once: true });
    });
  const client = await clientAt(broker.url, clock, source, 60_000, sleep);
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
  const broker = stubBroker((_trade, count) => ({ body: accepted(`token-${count}`, 600) }));
  const clock = { now: Date.now() };
  const client = await clientAt(broker.url, clock, countingSource());
  try {
    expect((await client.token()).accessToken).toBe("token-1");
    client.drop();
    expect((await client.token()).accessToken).toBe("token-2");
    expect(broker.trades.length).toBe(2);
    // A drop while a trade is under way leaves that trade alone: its token is a fresh one, and a
    // caller arriving after the drop waits for it rather than trading a second time.
    clock.now += 560_000;
    const trading = client.token();
    client.drop();
    const [first, second] = await Promise.all([trading, client.token()]);
    expect(first.accessToken).toBe("token-3");
    expect(second.accessToken).toBe("token-3");
    expect((await client.token()).accessToken).toBe("token-3");
    expect(broker.trades.length).toBe(3);
  } finally {
    broker.stop();
  }
});

import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { until as waitUntil } from "@legion/test-fixtures/wait";
import { newDpopKey } from "../dpop";
import type { SubjectToken, TokenSource } from "../source";
import { type BrokerToken, BrokerTokenClient } from "../token-client";
import { BrokerRefusedError, isFinalRefusal, RegistrationPendingError } from "../token-errors";
import { SUBJECT_TOKEN_TYPE_KUBERNETES } from "../wire";
import { accepted, type StubAnswer, type StubTrade, stubBroker } from "./stub";

const SESSION = "implementer-g1";

const UNREGISTERED = `pod_session_not_registered: No registration says this pod may write under the session name '${SESSION}'. A pod writes under a session name its deployment registered for it.`;

function unregistered(): StubAnswer {
  return { status: 400, body: { error: "invalid_grant", error_description: UNREGISTERED } };
}

const PROJECTED_TOKEN = fixtureSecret("pod");

const POD: TokenSource = {
  read: async (): Promise<SubjectToken> => ({
    token: PROJECTED_TOKEN,
    tokenType: SUBJECT_TOKEN_TYPE_KUBERNETES,
  }),
  describe: () => "a pod's projected service-account token",
};

interface Waited {
  readonly trades: StubTrade[];
  readonly waits: number[];
  readonly logged: { readonly at: number; readonly line: string }[];
  readonly token: BrokerToken | undefined;
  readonly refusal: unknown;
}

async function waitForRegistration(refusals: number): Promise<Waited> {
  const broker = stubBroker((_trade, count) =>
    count <= refusals ? unregistered() : { body: accepted("token-once-registered", 600) }
  );
  const clock = { now: Date.now() };
  const waits: number[] = [];
  const logged: { at: number; line: string }[] = [];
  const client = new BrokerTokenClient({
    brokerUrl: broker.url,
    key: await newDpopKey(),
    subject: POD,
    session: SESSION,
    now: () => clock.now,
    random: () => 1,
    sleep: async (ms: number) => {
      waits.push(ms);
      clock.now += ms;
    },
    log: (line: string) => logged.push({ at: clock.now, line }),
  });
  try {
    let token: BrokerToken | undefined;
    let refusal: unknown;
    try {
      token = await client.token();
    } catch (error) {
      refusal = error;
    }
    return { trades: broker.trades, waits, logged, token, refusal };
  } finally {
    client.close();
    broker.stop();
  }
}

test("a pod trade waits for its registration however long it takes", async () => {
  const refusals = 14;
  const { trades, waits, logged, token, refusal } = await waitForRegistration(refusals);
  expect(refusal, `the pod's session ${SESSION} was refused for good: ${refusal}`).toBeUndefined();
  expect(token?.accessToken).toBe("token-once-registered");
  expect(trades.length).toBe(refusals + 1);
  for (const trade of trades) {
    expect(trade.form.get("session")).toBe(SESSION);
    expect(trade.form.has("projects")).toBe(false);
  }
  expect(waits).toEqual([2_000, 4_000, 8_000, 16_000, ...Array<number>(10).fill(30_000)]);
  expect(waits.reduce((sum, wait) => sum + wait, 0)).toBeGreaterThan(5 * 60_000);
  expect(logged.length).toBe(2);
  expect(logged[0]?.line).toContain(`no registration for this pod's session ${SESSION} yet`);
  expect(logged[1]?.line).toContain(
    `answered this pod's session ${SESSION} once it was registered`
  );
});

test("an unregistered session is logged once, again every 30 minutes while it lasts, and once when it ends", async () => {
  const { token, logged } = await waitForRegistration(130);
  expect(token?.accessToken).toBe("token-once-registered");
  const pending = logged.filter(({ line }) => line.includes("no registration"));
  expect(pending.length).toBe(3);
  for (const [i, { line, at }] of pending.entries()) {
    expect(line).toContain(SESSION);
    if (i > 0) expect(at - (pending[i - 1]?.at as number)).toBeGreaterThanOrEqual(30 * 60_000);
  }
  expect(logged.at(-1)?.line).toContain("once it was registered, 3810 s and 130 failed trades");
  expect(logged.length).toBe(4);
});

async function heldClient(registered: () => boolean) {
  const broker = stubBroker(() =>
    registered() ? { body: accepted("token-once-registered", 600) } : unregistered()
  );
  const waits: number[] = [];
  const held: (() => void)[] = [];
  const client = new BrokerTokenClient({
    brokerUrl: broker.url,
    key: await newDpopKey(),
    subject: POD,
    session: SESSION,
    sleep: (ms: number, signal?: AbortSignal) => {
      waits.push(ms);
      const { promise, resolve } = Promise.withResolvers<void>();
      held.push(resolve);
      if (signal?.aborted) resolve();
      signal?.addEventListener("abort", () => resolve(), { once: true });
      return promise;
    },
    log: () => {},
  });
  const advance = (): void => held.shift()?.();
  return { broker, client, waits, advance };
}

async function until(ready: () => boolean): Promise<void> {
  while (!ready()) await new Promise((resolve) => setImmediate(resolve));
}

async function outcome(call: Promise<BrokerToken>): Promise<unknown> {
  const bound = Promise.withResolvers<"pending">();
  setImmediate(() => bound.resolve("pending"));
  return await Promise.race([
    call.then(
      (token) => token,
      (error: unknown) => error
    ),
    bound.promise,
  ]);
}

test("a call past its deadline is told its session's registration is pending, and the next call takes the token once it lands", async () => {
  let registered = false;
  const { broker, client, waits, advance } = await heldClient(() => registered);
  try {
    const deadline = new AbortController();
    const call = client.token(deadline.signal);
    await until(() => waits.length === 1);
    deadline.abort();
    const refusal = await outcome(call);
    expect(refusal).toBeInstanceOf(RegistrationPendingError);
    expect((refusal as RegistrationPendingError).session).toBe(SESSION);
    expect((refusal as Error).message).toContain(SESSION);
    expect((refusal as Error).message).toContain("retried");
    expect(isFinalRefusal(refusal)).toBe(false);
    expect(broker.trades.length).toBe(1);
    registered = true;
    const next = client.token(new AbortController().signal);
    expect(await outcome(next)).toBe("pending");
    expect(broker.trades.length).toBe(1);
    advance();
    expect((await next).accessToken).toBe("token-once-registered");
    expect(broker.trades.length).toBe(2);
  } finally {
    client.close();
    broker.stop();
  }
});

test("a call that joins a wait under way stops with its own signal and cuts no wait short, and a call with no deadline does not return", async () => {
  let registered = false;
  const { broker, client, waits, advance } = await heldClient(() => registered);
  try {
    const waiting = client.token();
    await until(() => waits.length === 1);
    const deadline = new AbortController();
    const joined = client.token(deadline.signal);
    expect(await outcome(joined)).toBe("pending");
    expect(waits.length).toBe(1);
    expect(broker.trades.length).toBe(1);
    deadline.abort();
    expect(await outcome(joined)).toBeInstanceOf(RegistrationPendingError);
    expect(await outcome(waiting)).toBe("pending");
    registered = true;
    const again = client.token();
    advance();
    expect((await again).accessToken).toBe("token-once-registered");
    expect((await waiting).accessToken).toBe("token-once-registered");
    expect(broker.trades.length).toBe(2);
  } finally {
    client.close();
    broker.stop();
  }
});

test("calls past their deadline are not kept by the trade they stopped waiting for", async () => {
  const calls = 10;
  const { broker, client, waits } = await heldClient(() => false);
  const waiting = client.token().catch(() => undefined);
  try {
    await until(() => waits.length === 1);
    const collectedCalls = new Set<number>();
    const registry = new FinalizationRegistry<number>((call) => collectedCalls.add(call));
    const stopCall = async (call: number): Promise<void> => {
      const deadline = new AbortController();
      const joined = client.token(deadline.signal);
      deadline.abort();
      const refusal = await joined.catch((error: unknown) => error);
      if (!(refusal instanceof RegistrationPendingError)) {
        throw new Error(`stopped call ${call} was answered ${String(refusal)}`);
      }
      registry.register(refusal, call);
    };
    for (let call = 0; call < calls; call++) await stopCall(call);
    await waitUntil(`each of the ${calls} calls past their deadline to be finalized`, () => {
      Bun.gc(true);
      return collectedCalls.size === calls;
    }).catch(() => undefined);
    const kept = calls - collectedCalls.size;
    expect(
      kept,
      `${kept} of ${calls} calls past their deadline are kept by the trade they stopped waiting for`
    ).toBe(0);
  } finally {
    client.close();
    await waiting;
    broker.stop();
  }
});

test("every other refusal stays permanent", () => {
  const identity = "a pod's projected service-account token";
  const rows: [number, string, string, boolean][] = [
    [400, "invalid_grant", UNREGISTERED, false],
    [429, "invalid_request", "too many token requests", false],
    [400, "invalid_dpop_proof", "", false],
    [400, "use_dpop_nonce", "", false],
    [400, "invalid_grant", "no entry lists the account this token names", true],
    [400, "invalid_grant", `The session name '${SESSION}' belongs to another identity.`, true],
    [400, "invalid_grant", "ada@example.com revoked this machine's sign-in", true],
    [400, "invalid_request", UNREGISTERED, true],
    [400, "invalid_grant", `the refusal was: ${UNREGISTERED}`, true],
    [400, "invalid_grant", "pod_session_not_registered", true],
    [401, "invalid_client", "", true],
    [
      400,
      "invalid_request",
      "The subject token was refused: its audience is not this broker's.",
      true,
    ],
  ];
  for (const [status, code, description, permanent] of rows) {
    const refused = new BrokerRefusedError(status, code, description, identity);
    expect(refused.permanent, `HTTP ${status} ${code} ${JSON.stringify(description)}`).toBe(
      permanent
    );
    expect(isFinalRefusal(refused), `HTTP ${status} ${code} ${JSON.stringify(description)}`).toBe(
      permanent
    );
  }
});

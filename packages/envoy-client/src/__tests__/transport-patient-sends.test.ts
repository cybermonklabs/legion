import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import {
  createEnvoyClient,
  EnvoyApiError,
  EnvoyNotSentError,
  EnvoyPublishUnconfirmedError,
  EnvoySendUnconfirmedError,
  SEND_WAIT_MS,
  type SendPatience,
} from "../transport";

const TARGET = "ses_target";
const TOPIC = "notifications.team.x";

beforeEach(() => {
  jest.useFakeTimers();
});
afterEach(() => {
  jest.useRealTimers();
});

const refusal =
  (code: string | undefined, status = 503, reason?: string) =>
  (): Response =>
    Response.json({ error: `answered ${code ?? status}`, code, reason }, { status });

const stored = (): Response =>
  Response.json({
    event_id: "evt-stored",
    source: "agent",
    source_event_id: "agent.ses_sender.evt-stored",
    topic: TOPIC,
    dedupe_key: "key",
    issued_at: 1,
    payload_summary: "hello",
    trace_id: "trace",
    recipient: TARGET,
  });

const lost = (): Response => {
  throw new DOMException("The operation timed out.", "TimeoutError");
};

const unreached = (): Response => {
  throw Object.assign(new TypeError("Unable to connect."), { code: "ECONNREFUSED" });
};

interface Played {
  readonly keys: ReadonlySet<string>;
  readonly tries: number;
  readonly tookMs: number;
  readonly lastTryMs: number;
  readonly ended: unknown;
}

async function play(
  call: "send" | "publish",
  answer: (elapsedMs: number, attempt: number) => Response,
  patient: SendPatience = {}
): Promise<Played> {
  const began = performance.now();
  const at: number[] = [];
  const keys = new Set<string>();
  const client = createEnvoyClient({
    baseUrl: "http://listener",
    fetch: async (_url, init) => {
      const elapsed = performance.now() - began;
      at.push(elapsed);
      keys.add((JSON.parse(String(init?.body)) as { idempotency_key: string }).idempotency_key);
      return answer(elapsed, at.length);
    },
  });
  const made =
    call === "send"
      ? client.send({
          sourceSessionID: "ses_sender",
          targetSessionID: TARGET,
          message: "hello",
          patient,
        })
      : client.publish({ sourceSessionID: "ses_sender", topic: TOPIC, message: "hello", patient });
  let over: { readonly tookMs: number; readonly ended: unknown } | undefined;
  const end = (ended: unknown) => {
    over = { tookMs: performance.now() - began, ended };
  };
  void made.then(end, end);
  for (let steps = 0; over === undefined; steps += 1) {
    if (steps > 10_000) throw new Error("the send did not end");
    await turn();
    if (over === undefined) jest.advanceTimersByTime(50);
  }
  const tries = at.length;
  jest.advanceTimersByTime(600_000);
  await turn();
  expect(at).toHaveLength(tries);
  return { ...over, keys, tries, lastTryMs: at.at(-1) ?? 0 };
}

const UNCONFIRMED = { send: EnvoySendUnconfirmedError, publish: EnvoyPublishUnconfirmedError };

describe.each(["send", "publish"] as const)("a %s that waits", (call) => {
  test("is stored under its one key once the message log takes messages again", async () => {
    const played = await play(call, (elapsed) =>
      elapsed < 20_000 ? refusal("stream_full")() : stored()
    );
    expect(played.ended).toMatchObject({ envelope: { event_id: "evt-stored" } });
    expect(played.keys.size).toBe(1);
    expect(played.tookMs).toBeLessThan(26_000);
  });

  test("says after two minutes that it was not sent, and sends nothing after that", async () => {
    const played = await play(call, refusal("stream_full"));
    expect(played.ended).toBeInstanceOf(EnvoyNotSentError);
    expect(String(played.ended)).toContain(`Not sent to ${call === "send" ? TARGET : TOPIC}: `);
    expect(played.lastTryMs).toBeGreaterThan(SEND_WAIT_MS - 11_000);
    expect(played.lastTryMs).toBeLessThanOrEqual(SEND_WAIT_MS - 5_000);
  });

  test("says that it may have been sent where one try had no answer", async () => {
    const played = await play(call, (_elapsed, attempt) =>
      attempt === 3 ? lost() : refusal("stream_full")()
    );
    expect(played.ended).toBeInstanceOf(UNCONFIRMED[call]);
    expect(String(played.ended)).toMatch(/may (or may not )?have (been sent|arrived)/);
    expect(played.lastTryMs).toBeGreaterThan(SEND_WAIT_MS - 11_000);
  });

  test.each([
    "stream_full",
    "not_sent",
    "bus_unanswered",
    "listener_stopping",
    "service_starting",
    "role_pass_busy",
    "role_pass_unavailable",
    "role_view_not_ready",
    "refilling",
    "private_projects_unknown",
    "repositories_unknown",
    "identity_unchecked",
    "broker_unreachable",
    "token_unchecked",
  ])("tries again after %s, which says that nothing was stored", async (code) => {
    expect((await play(call, refusal(code))).ended).toBeInstanceOf(EnvoyNotSentError);
  });

  test.each([
    ["a role's holder that took nothing", refusal(undefined, 504, "delivery_failed")],
    ["a listener that it cannot reach", unreached],
  ])("tries again after %s, where nothing was stored", async (_name, answer) => {
    expect((await play(call, answer)).ended).toBeInstanceOf(EnvoyNotSentError);
  });

  test.each([
    ["maybe_stored", refusal("maybe_stored")],
    ["stored_copy_unread", refusal("stored_copy_unread")],
    ["store_conflict", refusal("store_conflict")],
    ["a 502 that no listener wrote", refusal(undefined, 502)],
    ["a 503 that no listener wrote", refusal(undefined)],
    ["a 504 that no listener wrote", refusal(undefined, 504)],
    ["a 408 that no listener wrote", refusal(undefined, 408)],
    ["a try without an answer", lost],
  ])("tries again after %s, where nobody knows", async (_name, answer) => {
    const played = await play(call, answer);
    expect(played.ended).toBeInstanceOf(UNCONFIRMED[call]);
    expect(played.tries).toBeGreaterThan(20);
  });

  test.each([
    ["404", refusal(undefined, 404), 1],
    ["413", refusal(undefined, 413), 1],
    ["429", refusal(undefined, 429, "sender_rate_limited"), 1],
    ["500", refusal(undefined, 500), 2],
    ["a cause that does not pass", refusal("malformed_record"), 2],
  ])("does not wait after %s", async (_name, answer, tries) => {
    const played = await play(call, answer);
    expect(played.tries).toBe(tries);
    expect(played.ended).not.toBeInstanceOf(EnvoyNotSentError);
  });

  test("shows a refusal that comes after a full log as that refusal", async () => {
    const played = await play(call, (_elapsed, attempt) =>
      attempt < 5 ? refusal("stream_full")() : refusal(undefined, 404)()
    );
    expect(played.tries).toBe(5);
    expect(played.ended).toBeInstanceOf(EnvoyApiError);
    expect(played.ended).toMatchObject({ details: { status: 404 } });
  });

  test.each([1, 4])("makes no further try where its signal is aborted in try %d", async (last) => {
    const stop = new AbortController();
    const played = await play(
      call,
      (_elapsed, attempt) => {
        if (attempt === last) stop.abort();
        return refusal("stream_full")();
      },
      { signal: stop.signal }
    );
    expect(played.tries).toBe(last);
    expect(played.ended).toBeInstanceOf(EnvoyNotSentError);
  });

  test("makes no further try where its signal is aborted in the pause after the first", async () => {
    const stop = new AbortController();
    const played = await play(
      call,
      () => {
        setTimeout(() => stop.abort(), 1);
        return refusal("stream_full")();
      },
      { signal: stop.signal }
    );
    expect(played.tries).toBe(1);
    expect(played.ended).toBeInstanceOf(EnvoyNotSentError);
  });
});

test("a send or publish that no tool waits for makes two tries", async () => {
  for (const call of ["send", "publish"] as const) {
    let tries = 0;
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      retryDelayMs: 0,
      fetch: async () => {
        tries += 1;
        return refusal("stream_full")();
      },
    });
    jest.useRealTimers();
    const made =
      call === "send"
        ? client.send({ sourceSessionID: "ses_sender", targetSessionID: TARGET, message: "hello" })
        : client.publish({ sourceSessionID: "ses_sender", topic: TOPIC, message: "hello" });
    await expect(made).rejects.toBeInstanceOf(EnvoyApiError);
    expect(tries).toBe(2);
  }
});

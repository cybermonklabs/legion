import { afterEach, describe, expect, jest, test } from "bun:test";
import { type AddressInfo, createServer, type Socket } from "node:net";
import {
  BrokerRefusedError,
  RegistrationPendingError,
  SignInEndedError,
  TradeRetryingError,
  TradeUnansweredError,
} from "@legion/cipher-client/token-errors";
import {
  type CommentWriteResponse,
  IDEMPOTENCY_ANSWER_NOT_KEPT,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_IN_FLIGHT,
  IDEMPOTENCY_KEY_PATTERN,
  IDEMPOTENCY_KEY_REUSED,
} from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled, until } from "@legion/test-fixtures/wait";
import { type KeyedLayerOptions, keyedLayer } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { bearerCredential, type RequestCredential } from "../bearer";
import {
  AirlockTunnelRefusedError,
  DISPATCH_ANSWER_LOST,
  DISPATCH_WRITE_RETRY,
  DispatchAnswerNotKeptError,
  DispatchClient,
  DispatchGatewayError,
  DispatchServiceError,
  DispatchUnreachableError,
  DispatchWriteLandedError,
  type DispatchWriteRetry,
  DispatchWriteUnsettledError,
  writeOutcomeUnknown,
} from "../dispatch-http";

/** A connection Dispatch read the request from and then reset, as Bun 1.4 fails it (measured in
 *  the review of c5ed36708c, `rr-reset-probe.ts`). */
const reset = () =>
  Object.assign(new TypeError("The socket connection was closed"), { code: "ECONNRESET" });

/** A connection nothing took: Bun 1.4's refused port. */
const refused = () => Object.assign(new TypeError("Unable to connect"), { code: "ECONNREFUSED" });

/** A credential whose presentations after the first fail fast, as a broker credential does once
 *  its token lapsed and the broker is down. */
function failingAfterFirst(): RequestCredential {
  let presented = 0;
  return {
    scheme: "Bearer",
    headers: () => {
      presented += 1;
      if (presented > 1) throw new TradeRetryingError("the secrets broker answered 503");
      return { Authorization: "Bearer secret" };
    },
    secret: () => "secret",
  };
}

/** A credential whose presentations after the first wait until their signal ends, then reject
 *  with its reason, as a broker credential waiting on a broker that does not answer does. */
function waitingAfterFirst(): RequestCredential {
  let presented = 0;
  return {
    scheme: "Bearer",
    headers: (_method, _url, _session, signal) => {
      presented += 1;
      if (presented === 1) return { Authorization: "Bearer secret" };
      const { promise, reject } = Promise.withResolvers<Readonly<Record<string, string>>>();
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    },
    secret: () => "secret",
  };
}

// Every POST or PATCH the `dispatch` command makes, but `dispatch api`'s, carries one
// `Idempotency-Key` for that call, and asks Dispatch again under it while an attempt gets no
// definitive answer, so a dropped answer never makes the session's write land twice and a short
// outage never fails it. A read, a PUT, a DELETE and `dispatch api`'s request go through `#send`
// with no key.
// Every Dispatch that carries `b1c42d1d7d` runs the keyed layer on every write route, and that
// layer answers a repeat under the key from the key rather than running it again, so the write
// asks again whatever failed, and asks nothing else first. `dispatch-keyed-resend.test.ts` uses a
// Bun stand-in; `dispatch-keyed-resend-live.test.ts` is the real-server coverage.

interface Sent {
  readonly method: string;
  readonly url: string;
  readonly headers: Record<string, string>;
  readonly body: RequestInit["body"];
}

/** A scripted answer: a response, one made when the request arrives (given its signal), or a
 *  transport failure. */
type Answer =
  | Response
  | ((signal: AbortSignal | null | undefined) => Response | Promise<Response>)
  | Error;

/** The path of an upload's ask of how much of its body Dispatch has read (`#askReceived`). */
const RECEIVED_PATH = /^\/api\/v1\/request-keys\/([^/]+)\/received$/;

/** One ask of `RECEIVED_PATH` a stand-in was sent: the key it named, its headers, and when it
 *  came. */
interface Asked {
  readonly key: string;
  readonly headers: Record<string, string>;
  readonly at: number;
}

/**
 * A fetch that answers each request with the next of `answers`, recording what it was sent, behind
 * Dispatch's keyed layer (`keyedLayer`, given `options`): a JSON answer stands for one of
 * Dispatch's own, which the layer judged, and names the request's key back unless the options say
 * otherwise; an HTML page stands for a gateway's, which never does. Every request the client makes
 * is one of `sent`, so a row that counts them sees any request a write makes besides its attempts,
 * but an upload's ask of how much of its body Dispatch has read (`RECEIVED_PATH`), which is no
 * request of the write's: it takes none of `answers` and is answered 404, as a Dispatch without
 * the route answers it, which tells the client nothing.
 */
function scripted(answers: readonly Answer[], options: KeyedLayerOptions = {}) {
  const sent: Sent[] = [];
  const fetchImpl = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = String(input);
    const { pathname } = new URL(url);
    if (RECEIVED_PATH.test(pathname) && (init?.method ?? "GET") === "GET") {
      return refusal(404, "NOT_FOUND", `no route for GET ${pathname}`);
    }
    const headers = { ...(init?.headers as Record<string, string>) };
    sent.push({ method: init?.method ?? "GET", url, headers, body: init?.body });
    const answer = answers[sent.length - 1];
    if (answer === undefined) throw new Error(`unexpected request ${sent.length}: ${url}`);
    if (answer instanceof Error) throw answer;
    return typeof answer === "function" ? await answer(init?.signal) : answer;
  };
  return {
    fetchImpl: keyedLayer(fetchImpl, { judged: isDispatchOwn, ...options }) as typeof fetch,
    sent,
  };
}

/** Whether a scripted answer stands for Dispatch's own (JSON) rather than a gateway's page. */
function isDispatchOwn(response: Response): boolean {
  return response.headers.get("Content-Type")?.includes("application/json") ?? false;
}

/** The answers a row gives before the keyed layer (the router's no-route answer, the token
 *  check's, the broker's), which name no key back: of a row's answers, the layer judged only a
 *  2xx. */
function beforeTheLayer(response: Response): boolean {
  return response.ok;
}

/**
 * The production pacing, with a clock that moves only when the client pauses or the test calls
 * `advance`.
 */
function pacing(policy: Omit<DispatchWriteRetry, "pause" | "now"> = DISPATCH_WRITE_RETRY) {
  const pauses: number[] = [];
  let clock = 0;
  const retry: DispatchWriteRetry = {
    ...policy,
    pause: async (ms) => {
      pauses.push(ms);
      clock += ms;
    },
    now: () => clock,
  };
  return {
    retry,
    pauses,
    advance: (ms: number) => {
      clock += ms;
    },
    clock: () => clock,
  };
}

function json(body: unknown, status = 200, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  });
}

function refusal(status: number, code: string, error: string, headers = {}): Response {
  return json({ code, error }, status, headers);
}

function page(status: number, statusText: string): Response {
  return new Response(`<html><body><h1>${status} ${statusText}</h1></body></html>`, {
    status,
    statusText,
    headers: { "Content-Type": "text/html" },
  });
}

const inFlight = () =>
  refusal(409, IDEMPOTENCY_KEY_IN_FLIGHT, "an earlier request with this key is still running", {
    "Retry-After": "1",
  });

/** An answer that never comes: the request waits until its signal aborts, then fails with its
 *  reason, as fetch does. */
function hang(signal: AbortSignal | null | undefined): Promise<Response> {
  const { promise, reject } = Promise.withResolvers<Response>();
  signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
  return promise;
}

const actor = { kind: "session" as const, id: "session-1" };
const comment = { body: "Shipped.", actor };
/** A comment posted on DSP-1 as its route answers it: the route's least answer with the id, the
 *  body and the issue, as Dispatch answers the call's own write. */
const posted = routeAnswer<CommentWriteResponse>("POST /api/v1/issues/{key}/comments", {
  id: "comment-1",
  issue_key: "DSP-1",
  body: "Shipped.",
});
/** An issue's upload as its route answers it. */
const uploaded = routeAnswer("POST /api/v1/issues/{key}/artifacts", {
  artifact: { id: "artifact-1" },
});

function client(fetchImpl: typeof fetch, retry: DispatchWriteRetry, signal?: AbortSignal) {
  return new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
    signal,
    writeRetry: retry,
  });
}

function failure(call: Promise<unknown>): Promise<Error> {
  return call.then(
    () => {
      throw new Error("expected the call to fail");
    },
    (error: Error) => error
  );
}

// A row on Bun's fake clock reads what the client did after one turn of the event loop (`turn`,
// whose `setImmediate` Bun's fake timers leave real): a scripted Dispatch answers in promise jobs
// alone, so by then the client has gone as far as it can without the clock, to its next timer or
// to its end. Such a row that fails part way would leave the next row on that clock.
afterEach(() => {
  jest.useRealTimers();
});

describe("DispatchClient's writes", () => {
  const keyedTail =
    ". Dispatch finishes an attempt it received whatever this command does, so read the write " +
    "back before you send it again: a new command sends it under a new key.";

  test("send one Idempotency-Key per write call and none on a read, PUT or DELETE", async () => {
    const { fetchImpl, sent } = scripted([
      json(posted),
      json(posted),
      json(routeAnswer("PATCH /api/v1/issues/{key}", { key: "DSP-1", status: "testing" })),
      json(
        routeAnswer("POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync", {
          project: "DSP",
          repo: "acme/infra",
        })
      ),
      json(
        routeAnswer("POST /api/v1/issues/{key}/handoffs/{phase}", {
          issue_key: "DSP-1",
          phase: "implement",
        })
      ),
      ...Array.from({ length: 3 }, () => json({})),
    ]);
    const dispatch = client(fetchImpl, pacing().retry);

    await dispatch.comment("DSP-1", comment);
    await dispatch.comment("DSP-1", comment);
    await dispatch.updateIssue("DSP-1", { status: "testing", actor });
    await dispatch.syncArchitectureSource("DSP", "acme/infra");
    await dispatch.writeHandoff("DSP-1", "implement", { actor, body: '{"schemaVersion":1}' });
    await dispatch.getIssue("DSP-1");
    await dispatch.followAsk("ask-1", "session-1", actor);
    await dispatch.unfollowAsk("ask-1", "session-1", actor);

    const keys = sent.map((request): string | undefined => request.headers["Idempotency-Key"]);
    expect(sent.map((request) => request.method)).toEqual([
      "POST",
      "POST",
      "PATCH",
      "POST",
      "POST",
      "GET",
      "PUT",
      "DELETE",
    ]);
    for (const key of keys.slice(0, 5)) expect(key).toMatch(IDEMPOTENCY_KEY_PATTERN);
    // Two presses are two writes: the same comment posted twice is two intents.
    expect(new Set(keys.slice(0, 5)).size).toBe(5);
    expect(keys.slice(5)).toEqual([undefined, undefined, undefined]);
  });

  // A caller whose intent outlives the call names the key itself: AskGate's decision document is
  // created once per session, whatever process reaches for it and however many times, and each of
  // its records is appended once (packages/pi-envoy/extensions/askgate/decision-record.ts). The
  // key it gives goes on every attempt of that write, and on every call it is given to, so
  // Dispatch runs that intent once and replays it rather than writing a second time.
  test("send a caller's own key on every attempt of its write, and mint one only where it gives none", async () => {
    const { fetchImpl, sent } = scripted([
      new TypeError("fetch failed"),
      refusal(503, "UNAVAILABLE", "dispatch is restarting"),
      json(routeAnswer("POST /api/v1/projects/{key}/artifacts", { artifact: { id: "doc-1" } })),
      json(routeAnswer("POST /api/v1/artifacts/{id}/edits", { applied: 1 })),
      json(posted),
    ]);
    const dispatch = client(fetchImpl, pacing().retry);
    const create = "askgate-doc.3f7a91";
    const append = "askgate-rec.0c5e22";

    await dispatch.projectArtifact(
      "DSP",
      { name: "askgate-decisions-sess-1.md", content: "# Decisions", actor },
      create
    );
    await dispatch.docEdit(
      "doc-1",
      { ops: [{ op: "insert", markdown: "```json\n{}\n```", after: "end" }], actor },
      append
    );
    await dispatch.comment("DSP-1", comment);

    const keys = sent.map((request): string | undefined => request.headers["Idempotency-Key"]);
    // The three attempts of the create are one intent, and the key the caller chose is each one's.
    expect(keys.slice(0, 4)).toEqual([create, create, create, append]);
    expect(keys[4]).toMatch(IDEMPOTENCY_KEY_PATTERN);
    expect(keys[4]).not.toBe(create);
  });

  test("ask again under the same key through a transport failure, a 5xx, a 429 and 409 KEY_IN_FLIGHT, answering the first definitive answer", async () => {
    const { fetchImpl, sent } = scripted([
      new TypeError("fetch failed"),
      page(502, "Bad Gateway"),
      page(429, "Too Many Requests"),
      inFlight(),
      json(posted, 201, { "Idempotency-Replayed": "?1" }),
    ]);
    const { retry, pauses } = pacing();

    await expect(client(fetchImpl, retry).comment("DSP-1", comment)).resolves.toEqual(posted);

    expect(sent).toHaveLength(5);
    const key = sent[0]?.headers["Idempotency-Key"];
    expect(key).toBeString();
    for (const request of sent) {
      expect(request.method).toBe("POST");
      expect(request.url).toBe("http://dispatch.test/api/v1/issues/DSP-1/comments");
      expect(request.headers["Idempotency-Key"]).toBe(key as string);
      expect(request.body).toBe(JSON.stringify(comment));
    }
    // After KEY_IN_FLIGHT the write is asked at most 3 s later, not on the schedule's 8 s.
    expect(pauses).toEqual([1_000, 2_000, 4_000, 3_000]);
  });

  // Dispatch's keyed layer runs on every POST and PATCH route of every Dispatch that carries
  // `b1c42d1d7d`, and answers a repeat under the key from the key rather than running it again, so
  // a write asks again under its key after any failure that is no definitive answer: one that names
  // the key back, a gateway's page, a transport failure, and Dispatch's own refusal from outside
  // that layer, which names none. It asks nothing else first: the two requests are the write's two
  // attempts, under one key.
  test("resend under the key after any failure that is no definitive answer, and ask nothing else", async () => {
    for (const [first, namesNoKey] of [
      [refusal(503, "UNAVAILABLE", "database unavailable"), false],
      [page(502, "Bad Gateway"), false],
      [new TypeError("fetch failed"), false],
      [refusal(500, "INTERNAL", "internal server error"), true],
      [page(429, "Too Many Requests"), false],
      [refusal(429, "RATE_LIMITED", "slow down"), true],
      [refusal(503, "STORE_UNAVAILABLE", "database unavailable"), true],
    ] as const) {
      const { fetchImpl, sent } = scripted([first, json(posted, 201)], {
        namesNoKey: (request) => namesNoKey && request === 1,
      });
      const { retry, pauses } = pacing();

      await expect(client(fetchImpl, retry).comment("DSP-1", comment)).resolves.toEqual(posted);

      expect(sent.map((request) => `${request.method} ${request.url}`)).toEqual([
        "POST http://dispatch.test/api/v1/issues/DSP-1/comments",
        "POST http://dispatch.test/api/v1/issues/DSP-1/comments",
      ]);
      expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
      expect(pauses).toEqual([1_000]);
    }
  });

  test("ask again after a gateway's 408 and Dispatch's own 5xx", async () => {
    const { fetchImpl, sent } = scripted([
      page(408, "Request Timeout"),
      refusal(500, "INTERNAL", "internal server error"),
      refusal(503, "UNAVAILABLE", "database unavailable"),
      json({ key: "DSP-1", status: "testing" }),
    ]);

    await expect(
      client(fetchImpl, pacing().retry).updateIssue("DSP-1", { status: "testing", actor })
    ).resolves.toEqual({ key: "DSP-1", status: "testing" } as never);
    expect(sent.map((request) => request.method)).toEqual(["PATCH", "PATCH", "PATCH", "PATCH"]);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
  });

  test("answer any other refusal at once, KEY_REUSED and other 409s included", async () => {
    for (const answer of [
      refusal(422, "KEY_REUSED", "this key was used for another request"),
      refusal(409, "ISSUE_CLAIMED", "session-2 holds DSP-1"),
      refusal(400, "INVALID_COMMENT", "body must not be blank"),
      refusal(404, "ISSUE_NOT_FOUND", "no such issue"),
      page(404, "Not Found"),
    ]) {
      const { fetchImpl, sent } = scripted([answer]);
      const { retry, pauses } = pacing();

      const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

      expect(error).toBeInstanceOf(DispatchServiceError);
      expect(error).toEqual(expect.objectContaining({ status: answer.status }));
      expect(sent).toHaveLength(1);
      expect(pauses).toEqual([]);
    }
  });

  // A status that carries no body - a 304 - cannot be rebuilt around one: the Fetch standard's
  // `new Response` refuses a body for it, as Node's and every browser's does. Bun's accepts one, so
  // the test holds the client to the standard's constructor; the answer is handed on as it came,
  // and the call fails with Dispatch's status rather than with the client's own TypeError.
  test("answer a bodiless refusal at once, as it came", async () => {
    const { fetchImpl, sent } = scripted([
      new Response(null, { status: 304, statusText: "Not Modified" }),
    ]);
    const { retry, pauses } = pacing();
    const BunResponse = globalThis.Response;
    globalThis.Response = class extends BunResponse {
      constructor(body?: BodyInit | null, init?: ResponseInit) {
        if (
          body !== null &&
          body !== undefined &&
          [101, 204, 205, 304].includes(init?.status ?? 200)
        ) {
          throw new TypeError(`Response constructor: a ${init?.status} response has no body`);
        }
        super(body, init);
      }
    } as typeof Response;
    try {
      const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

      expect(error).not.toBeInstanceOf(TypeError);
      expect(error).toEqual(expect.objectContaining({ status: 304 }));
      expect(sent).toHaveLength(1);
      expect(pauses).toEqual([]);
    } finally {
      globalThis.Response = BunResponse;
    }
  });

  test("a stored 409 after a retry keeps its code, candidates and message", async () => {
    const candidates = [{ from: 1, to: 2, context: "same" }];
    const { fetchImpl } = scripted([
      page(502, "Bad Gateway"),
      json({ error: "quote is ambiguous", code: "TARGET_AMBIGUOUS", candidates }, 409),
    ]);

    await expect(
      client(fetchImpl, pacing().retry).docEdit("artifact-1", {
        ops: [{ op: "delete", find: "same" }],
        actor,
      })
    ).rejects.toEqual(
      expect.objectContaining({
        name: "DispatchServiceError",
        code: "TARGET_AMBIGUOUS",
        status: 409,
        message: "quote is ambiguous",
        candidates,
      })
    );
  });

  // R1-8710 (the review of 87105ed7e8): a 5xx can come after Dispatch committed the write, so a
  // write that runs out of attempts on 5xx answers ends unsettled, carrying its key, with the last
  // answer as `last`. It used to throw that answer as it stood, which a caller reads as a refusal
  // ("try again in a minute") and resends under a new key.
  test("stop after five attempts and end unsettled, the last attempt's refusal as its cause", async () => {
    const { fetchImpl, sent } = scripted(Array.from({ length: 5 }, () => page(502, "Bad Gateway")));
    const { retry, pauses } = pacing();

    const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(5);
    expect(pauses).toEqual([1_000, 2_000, 4_000, 8_000]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(
      sent[0]?.headers["Idempotency-Key"] as string
    );
    expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(DispatchGatewayError);
    expect(error.message).toBe(
      "POST http://dispatch.test/api/v1/issues/DSP-1/comments answered 502 Bad Gateway with a " +
        `body that is not Dispatch's error JSON ("502 Bad Gateway"), which looks like a proxy or ` +
        "gateway page rather than Dispatch's own answer (the last of 5 attempts), and an attempt " +
        "of the write may have reached Dispatch, so it may or may not have taken effect. Dispatch " +
        "finishes an attempt it received whatever this command does, so read the write back " +
        "before you send it again: a new command sends it under a new key."
    );
  });

  // The reviewer's R1-8710 case: a silence cut, then Dispatch's broker-token gate answering 503
  // BROKER_UNAVAILABLE (before its keyed layer reads the key) on every later attempt, echoed or
  // not. The write ends unsettled with its key, never "try again in a minute".
  test.each([
    ["un-echoed", false],
    ["echoed", true],
  ] as const)(
    "a silence cut then %s 503s to the end leaves the write unsettled",
    async (_, echoes) => {
      const { retry, stall } = stalling();
      const unavailable = () =>
        refusal(
          503,
          "BROKER_UNAVAILABLE",
          "the secrets broker cannot be reached; try again in a minute"
        );
      const { fetchImpl, sent } = scripted(
        [stall, ...Array.from({ length: 30 }, unavailable)],
        echoes ? {} : { namesNoKey: true }
      );

      const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

      expect(sent.length).toBeGreaterThan(2);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).key).toBe(
        sent[0]?.headers["Idempotency-Key"] as string
      );
      expect((error as DispatchWriteUnsettledError).last).toEqual(
        expect.objectContaining({ code: "BROKER_UNAVAILABLE", status: 503 })
      );
    }
  );

  test("wait a Retry-After longer than the pause, and stop rather than start past 30 s", async () => {
    const { fetchImpl, sent } = scripted([
      refusal(429, "RATE_LIMITED", "slow down", { "Retry-After": "5" }),
      page(503, "Service Unavailable"),
      refusal(429, "RATE_LIMITED", "slow down", { "Retry-After": "40" }),
    ]);
    const { retry, pauses } = pacing();

    const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

    // 5 s honours the first Retry-After; 2 s is the schedule's; 40 s would start past 30 s.
    expect(pauses).toEqual([5_000, 2_000]);
    expect(sent).toHaveLength(3);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toEqual(
      expect.objectContaining({ code: "RATE_LIMITED", status: 429 })
    );
  });

  test("stop at the 30 s bound however few attempts that leaves", async () => {
    const { fetchImpl, sent } = scripted(Array.from({ length: 5 }, () => page(503, "Unavailable")));
    const { retry, pauses } = pacing({
      ...DISPATCH_WRITE_RETRY,
      pausesMs: [10_000, 15_000, 20_000],
    });

    await failure(client(fetchImpl, retry).comment("DSP-1", comment));

    expect(pauses).toEqual([10_000, 15_000]);
    expect(sent).toHaveLength(3);
  });

  test("say a write may have landed when the last refusal alone says it did not", async () => {
    const after502 = scripted([
      page(502, "Bad Gateway"),
      ...Array.from({ length: 4 }, () => page(429, "Too Many Requests")),
    ]);
    const landed = await failure(
      client(after502.fetchImpl, pacing().retry).comment("DSP-1", comment)
    );

    expect(landed).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(landed).not.toBeInstanceOf(DispatchServiceError);
    expect((landed as DispatchWriteUnsettledError).attempts).toBe(5);
    expect((landed as DispatchWriteUnsettledError).last).toBeInstanceOf(DispatchGatewayError);
    expect(landed.message).toBe(
      "POST http://dispatch.test/api/v1/issues/DSP-1/comments answered 429 Too Many Requests " +
        `with a body that is not Dispatch's error JSON ("429 Too Many Requests"), which looks like ` +
        "a proxy or gateway page rather than Dispatch's own answer (the last of 5 attempts), and an " +
        "earlier attempt of the write may have reached Dispatch, so it may or may not have taken " +
        "effect. Dispatch finishes an attempt it received whatever this command does, so read the " +
        "write back before you send it again: a new command sends it under a new key."
    );

    // KEY_IN_FLIGHT says Dispatch may still be running the write, so it is asked every 3 s at most
    // until 55 s: first at 0 s, then at 1 and 3 s on the schedule, then every 3 s from 6 to 54 s.
    const running = scripted([
      new TypeError("fetch failed"),
      ...Array.from({ length: 30 }, () => inFlight()),
    ]);
    const stillRunning = await failure(
      client(running.fetchImpl, pacing().retry).comment("DSP-1", comment)
    );

    expect(running.sent).toHaveLength(20);
    expect(stillRunning).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(stillRunning.message).toBe(
      "KEY_IN_FLIGHT (the last of 20 " +
        "attempts), and Dispatch was still running an earlier attempt of the write, so it may or " +
        "may not have taken effect. Dispatch finishes an attempt it received whatever this " +
        "command does, so read the write back before you send it again: a new command sends it " +
        "under a new key."
    );
  });

  test("a write no attempt of which can have reached Dispatch keeps the last refusal", async () => {
    const { fetchImpl } = scripted(Array.from({ length: 5 }, () => page(429, "Too Many Requests")));

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(error).toBeInstanceOf(DispatchGatewayError);
    expect(error).toEqual(expect.objectContaining({ mayHaveReachedDispatch: false }));
  });

  // The call's deadline is the caller's limit, never a reason to ask again. A write it ends while
  // an attempt is out, which may have reached Dispatch, may or may not have taken effect, and says
  // so; so does the caller's own cancellation once an attempt may have landed, while one before any
  // attempt went out is thrown as it is (the transition table, write-outcome.ts).
  test("the deadline or the caller's cancellation ends a write's attempts", async () => {
    const hung = scripted([hang]);
    const timeout = await failure(
      client(hung.fetchImpl, pacing().retry, AbortSignal.timeout(30)).comment("DSP-1", comment)
    );
    expect(timeout).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((timeout as DispatchWriteUnsettledError).last.name).toBe("TimeoutError");
    expect(timeout.message).toBe(
      "POST http://dispatch.test/api/v1/issues/DSP-1/comments had no definitive answer when its " +
        "deadline ended it (its only attempt), and an attempt of the write may have reached " +
        `Dispatch, so it may or may not have taken effect${keyedTail}`
    );
    expect(hung.sent).toHaveLength(1);

    // A timeout the fetch reports of its own is a deadline too.
    const timedOut = scripted([
      () => {
        throw new DOMException("The operation timed out.", "TimeoutError");
      },
    ]);
    const thrown = await failure(
      client(timedOut.fetchImpl, pacing().retry).comment("DSP-1", comment)
    );
    expect(thrown).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(timedOut.sent).toHaveLength(1);

    // The caller's stop during the pause after a 502, which may have landed: unsettled, with the
    // stop as its cause, and nothing sent after it.
    const controller = new AbortController();
    const cancelled = scripted([page(502, "Bad Gateway"), json(posted, 201)]);
    const paused: DispatchWriteRetry = {
      ...DISPATCH_WRITE_RETRY,
      pause: (_ms, signal) => {
        controller.abort(new DOMException("The operation was aborted.", "AbortError"));
        return Promise.reject(signal.reason);
      },
    };
    const aborted = await failure(
      client(cancelled.fetchImpl, paused, controller.signal).comment("DSP-1", comment)
    );
    expect(aborted).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((aborted as DispatchWriteUnsettledError).last.name).toBe("AbortError");
    expect(cancelled.sent).toHaveLength(1);

    // The caller's stop before any attempt went out is thrown as it is.
    const early = new AbortController();
    early.abort(new DOMException("The operation was aborted.", "AbortError"));
    const none = scripted([json(posted, 201)]);
    const stopped = await failure(
      client(none.fetchImpl, pacing().retry, early.signal).comment("DSP-1", comment)
    );
    expect(stopped.name).toBe("AbortError");
    expect(none.sent).toHaveLength(0);
  });

  // The production pause is a real timer (`pauseFor`), so this row runs it on Bun's fake clock,
  // which holds the call's deadline (`AbortSignal.timeout`) too, and reads what the client has done
  // at each moment it moves the clock to. The second half proves the deadline ends a pause rather
  // than waiting it out: the pause is 30 s, the deadline 50 ms, and the clock moves 50 ms in all,
  // so a pause that ran its time leaves the call unsettled where the row reads it.
  test("the production pause waits out its time and stops when the signal aborts", async () => {
    jest.useFakeTimers();
    const { fetchImpl, sent } = scripted([page(502, "Bad Gateway"), json(posted, 201)]);
    let answered: unknown;
    const call = client(fetchImpl, { ...DISPATCH_WRITE_RETRY, pausesMs: [50], withinMs: 1_000 })
      .comment("DSP-1", comment)
      .then((value) => {
        answered = value;
      });

    // The 502 is in and the client pauses: a millisecond short of the pause, nothing more went.
    await turn();
    jest.advanceTimersByTime(49);
    await turn();
    expect({ sent: sent.length, answered }).toEqual({ sent: 1, answered: undefined });
    jest.advanceTimersByTime(1);
    await turn();
    expect({ sent: sent.length, answered }).toEqual({ sent: 2, answered: posted });
    await call;

    // The deadline ends the pause after a 502 that may have reached Dispatch.
    const stalled = scripted([page(502, "Bad Gateway")]);
    let ended: Error | undefined;
    const stopped = failure(
      client(
        stalled.fetchImpl,
        { ...DISPATCH_WRITE_RETRY, pausesMs: [30_000], withinMs: 120_000 },
        AbortSignal.timeout(50)
      ).comment("DSP-1", comment)
    ).then((error) => {
      ended = error;
    });
    await turn();
    jest.advanceTimersByTime(49);
    await turn();
    expect(ended).toBeUndefined();
    jest.advanceTimersByTime(1);
    await turn();
    expect(ended).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((ended as DispatchWriteUnsettledError).last.name).toBe("TimeoutError");
    expect(stalled.sent).toHaveLength(1);
    await stopped;
  });

  // An attempt that hears nothing for silenceMs is cut off and asked again under its key, so a
  // write Dispatch is slow to finish gets its KEY_IN_FLIGHT and then its replay inside the call's
  // deadline, rather than a bare timeout at its end. The bound is a real timer aborting the fetch's
  // own signal, so this row runs it on Bun's fake clock, at the production 20 s.
  test("cut off an attempt silent for silenceMs and ask again under its key", async () => {
    jest.useFakeTimers();
    let firstAttempt: AbortSignal | null | undefined;
    const { fetchImpl, sent } = scripted([
      (signal) => {
        firstAttempt = signal;
        return hang(signal);
      },
      inFlight(),
      json(posted, 201, { "Idempotency-Replayed": "?1" }),
    ]);
    const { retry, pauses } = pacing();
    let answered: unknown;
    const call = client(fetchImpl, retry)
      .comment("DSP-1", comment)
      .then((value) => {
        answered = value;
      });

    // A millisecond short of the bound the first attempt is still out, and nothing else went.
    await turn();
    jest.advanceTimersByTime(DISPATCH_WRITE_RETRY.silenceMs - 1);
    await turn();
    expect({ sent: sent.length, cut: firstAttempt?.aborted }).toEqual({ sent: 1, cut: false });
    jest.advanceTimersByTime(1);
    await turn();
    expect((firstAttempt?.reason as Error | undefined)?.message).toBe(
      "made no progress for 20 s, so it was cut off"
    );
    expect(answered).toEqual(posted);
    await call;

    expect(sent).toHaveLength(3);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
    expect(pauses).toEqual([1_000, 2_000]);
  });

  /**
   * The production pacing for a write whose attempts stall. The silence cut is a real timer, so it
   * fires here after 20 ms, and the client's clock moves by the production `silenceMs` when it
   * does, as 20 s of real silence would move it; every window and pause is production's.
   */
  function stalling() {
    const paced = pacing({ ...DISPATCH_WRITE_RETRY, silenceMs: 20 });
    const stall = (signal: AbortSignal | null | undefined): Promise<Response> => {
      signal?.addEventListener("abort", () => paced.advance(DISPATCH_WRITE_RETRY.silenceMs), {
        once: true,
      });
      return hang(signal);
    };
    return { ...paced, stall };
  }

  const replayed = () => json(posted, 201, { "Idempotency-Replayed": "?1" });

  // Measured on 2026-11-02 from the transcript store: one write cut off for silence took 52 s
  // when it was sent again, and succeeded. Dispatch finishes a keyed write whatever its client
  // does, so the call keeps asking under its key, each repeat answered 409 KEY_IN_FLIGHT, until
  // the first run's stored answer comes back. Before, it stopped asking 30 s after it began.
  test("collect under its key a write Dispatch finishes 52 s after it began, past a silence cut", async () => {
    const { retry, pauses, clock, stall } = stalling();
    const finished = () => (clock() < 52_000 ? inFlight() : replayed());
    const { fetchImpl, sent } = scripted([stall, ...Array.from({ length: 20 }, () => finished)]);

    await expect(client(fetchImpl, retry).comment("DSP-1", comment)).resolves.toEqual(posted);

    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
    // Cut at 20 s, then asked 1 s later and at most every 3 s while the run lives: the replay is
    // collected at 53 s, inside the 55 s the call keeps for a write Dispatch may still be running.
    expect(pauses).toEqual([1_000, 2_000, ...Array.from({ length: 10 }, () => 3_000)]);
    expect(clock()).toBe(53_000);
  });

  test("ask again under its key after one silent attempt", async () => {
    const { retry, pauses, clock, stall } = stalling();
    const { fetchImpl, sent } = scripted([stall, replayed()]);

    await expect(client(fetchImpl, retry).comment("DSP-1", comment)).resolves.toEqual(posted);

    expect(sent).toHaveLength(2);
    expect(pauses).toEqual([1_000]);
    expect(clock()).toBe(21_000);
  });

  test("ask again under its key after two silent attempts in a row", async () => {
    const { retry, pauses, clock, stall } = stalling();
    const { fetchImpl, sent } = scripted([stall, stall, replayed()]);

    await expect(client(fetchImpl, retry).comment("DSP-1", comment)).resolves.toEqual(posted);

    expect(sent).toHaveLength(3);
    expect(pauses).toEqual([1_000, 2_000]);
    expect(clock()).toBe(43_000);
  });

  test("a write whose every attempt is silent may or may not have taken effect", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted(Array.from({ length: 5 }, () => stall));

    const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

    // Cut at 20, 41 and 63 s; no ask starts past 55 s.
    expect(sent).toHaveLength(3);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error.message).toBe(
      "POST http://dispatch.test/api/v1/issues/DSP-1/comments made no progress for 0.02 s, so it " +
        "was cut off (the last of 3 attempts), and an attempt of the write may have reached " +
        "Dispatch, so it may or may not have taken effect. Dispatch finishes an attempt it " +
        "received whatever this command does, so read the write back before you send it again: " +
        "a new command sends it under a new key."
    );
  });

  // The client's 60 s deadline counts from when it was made, so a write that begins late in the
  // client's life asks no later than 55 s after that, not 55 s after its own first attempt.
  test("no ask starts more than 55 s after the client was made", async () => {
    const { retry, advance, stall } = stalling();
    const { fetchImpl, sent } = scripted([stall, ...Array.from({ length: 20 }, () => inFlight())]);
    const dispatch = client(fetchImpl, retry);
    // Earlier calls of the same client took 30 s of its deadline.
    advance(30_000);

    const error = await failure(dispatch.comment("DSP-1", comment));

    // Cut at 50 s, then asked at 51 and 53 s; the next ask would start at 56 s.
    expect(sent).toHaveLength(3);
    expect(error.message).toBe(
      "KEY_IN_FLIGHT (the last of 3 " +
        "attempts), and Dispatch was still running an earlier attempt of the write, so it may or " +
        `may not have taken effect${keyedTail}`
    );
  });

  // A timer can fire late on a loaded host, so a pause that ends past the bound starts no ask.
  test("a pause that ends past the bound starts no ask", async () => {
    const { retry, advance, clock, stall } = stalling();
    const { fetchImpl, sent } = scripted([stall, ...Array.from({ length: 20 }, () => inFlight())]);
    const late: DispatchWriteRetry = {
      ...retry,
      pause: async (ms) => {
        advance(ms);
        if (clock() > 52_000) advance(3_000);
      },
    };

    await failure(client(fetchImpl, late).comment("DSP-1", comment));

    // Asked at 0, 21, 23, then every 3 s to 50 s; the pause after 50 s ends at 56 s.
    expect(sent).toHaveLength(12);
    expect(clock()).toBe(56_000);
  });

  // Each repeat of an upload sends its whole body again, so an upload keeps the schedule alone.
  test("an upload Dispatch may still be running keeps the five-attempt schedule", async () => {
    const { retry, pauses, stall } = stalling();
    const { fetchImpl, sent } = scripted([stall, ...Array.from({ length: 20 }, () => inFlight())]);

    const error = await failure(
      client(fetchImpl, retry).artifact("DSP-1", {
        name: "build.tar",
        file: new Blob([new Uint8Array(1 << 20)]),
        actor,
      })
    );

    // Cut at 20 s, then asked at 21, 23 and 27 s; 8 s more would pass 30 s.
    expect(sent).toHaveLength(4);
    expect(pauses).toEqual([1_000, 2_000, 4_000]);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
  });

  test("a retried upload sends the bytes and boundary its first attempt sent", async () => {
    const { fetchImpl, sent } = scripted([page(502, "Bad Gateway"), json(uploaded, 201)]);

    await client(fetchImpl, pacing().retry).artifact("DSP-1", {
      name: "spec.md",
      file: new Blob(["# Spec"], { type: "text/markdown" }),
      summary: "Initial spec",
      actor,
    });

    expect(sent).toHaveLength(2);
    const [first, second] = sent as [Sent, Sent];
    expect(second.headers["Content-Type"]).toBe(first.headers["Content-Type"] as string);
    expect(first.headers["Content-Type"]).toStartWith("multipart/form-data; boundary=");
    expect(second.headers["Idempotency-Key"]).toBe(first.headers["Idempotency-Key"] as string);
    expect(first.body).toBeInstanceOf(Uint8Array);
    expect(second.body).toBe(first.body);
    const form = await new Response(first.body, {
      headers: { "Content-Type": first.headers["Content-Type"] as string },
    }).formData();
    expect(form.get("name")).toBe("spec.md");
    expect(form.get("summary")).toBe("Initial spec");
    expect(form.get("actor")).toBe(JSON.stringify(actor));
    expect(await (form.get("file") as Blob).text()).toBe("# Spec");
  });

  // A write Dispatch made whose answer is gone is no refusal: a replay of a first answer Dispatch
  // gives no copy of (2xx ANSWER_NOT_KEPT), or 409 KEY_COMMITTED (the write landed before its
  // answer was lost, and Dispatch will not run it again). It is never asked again, and its one line
  // says what was made and to read it back.
  test("a write whose answer is gone is a landing, never resent", async () => {
    const url = "http://dispatch.test/api/v1/issues/DSP-1/comments";
    for (const [answer, code, status, lost] of [
      [
        json({ code: IDEMPOTENCY_ANSWER_NOT_KEPT, error: "not kept" }, 201, {
          "Idempotency-Replayed": "?1",
        }),
        IDEMPOTENCY_ANSWER_NOT_KEPT,
        201,
        "Dispatch gives no copy of its answer, which was too large to keep or holds a comment " +
          "or a message that was deleted, or a document version name a delete replaced",
      ],
      [
        refusal(409, IDEMPOTENCY_KEY_COMMITTED, "the write landed and its answer was lost"),
        IDEMPOTENCY_KEY_COMMITTED,
        409,
        "its answer was lost on the way back",
      ],
    ] as const) {
      const { fetchImpl, sent } = scripted([
        refusal(503, "UNAVAILABLE", "database unavailable"),
        answer,
        json(posted, 201),
      ]);
      const { retry, pauses } = pacing();

      const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

      expect(sent).toHaveLength(2);
      expect(pauses).toEqual([1_000]);
      expect(error).toBeInstanceOf(DispatchWriteLandedError);
      expect(error).not.toBeInstanceOf(DispatchServiceError);
      expect(error).toEqual(expect.objectContaining({ code, status }));
      expect(error.message).toBe(
        `POST ${url} was made, but ${lost} (${code}), so this command cannot print what it made: ` +
          "read it back with `dispatch read`, or with the matching list for something it created."
      );
    }
  });

  // A landing needs the key Dispatch names back: its keyed layer names it on every answer it gives
  // a keyed write, `409 KEY_COMMITTED` among them, and the 2xx rule reads it the same way
  // (`#writePayload`). A KEY_COMMITTED that names none, or another request's, is no verdict of
  // Dispatch's on this write, which may have reached Dispatch behind what answered it.
  test("a 409 KEY_COMMITTED that does not name the write's key back leaves its outcome unknown", async () => {
    for (const named of [{}, { "Idempotency-Key": "another-request-key" }]) {
      const { fetchImpl, sent } = scripted(
        [
          refusal(
            409,
            IDEMPOTENCY_KEY_COMMITTED,
            "the write landed and its answer was lost",
            named
          ),
        ],
        { namesNoKey: true }
      );

      const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

      expect(
        {
          sent: sent.length,
          landed: error instanceof DispatchWriteLandedError,
          unknown: writeOutcomeUnknown(error),
        },
        JSON.stringify(named)
      ).toEqual({ sent: 1, landed: false, unknown: true });
    }
  });

  // A caller's own key that is empty names no request: an answer that names no key back names
  // nothing, so it is no landing of the call's, on the 2xx path or the 409 path alike.
  test("a caller's empty key is never named back by an answer that names no key", async () => {
    for (const answer of [
      () => json({}, 200),
      () => refusal(409, IDEMPOTENCY_KEY_COMMITTED, "the write landed and its answer was lost"),
    ]) {
      const { fetchImpl, sent } = scripted([answer()], { namesNoKey: true });

      const error = await failure(
        client(fetchImpl, pacing().retry).docEdit(
          "doc-1",
          { ops: [{ op: "insert", markdown: "More.", after: "end" }], actor },
          ""
        )
      );

      expect({
        sent: sent.length,
        landed: error instanceof DispatchWriteLandedError,
        unknown: writeOutcomeUnknown(error),
      }).toEqual({ sent: 1, landed: false, unknown: true });
    }
  });

  // A call that writes nothing (the round trips of a text and of a file, the related-item check, a
  // result's dry run) made nothing, so a replay of an answer Dispatch kept no copy of is no landing
  // and names nothing to read back: the call is asked once more under a new key, which runs it
  // afresh, and that ask's answer is the call's. A second such replay is thrown as an answer not
  // kept, never asked a third time.
  test("a call that writes nothing whose answer Dispatch did not keep is asked once more under a new key", async () => {
    const notKept = () =>
      json({ code: IDEMPOTENCY_ANSWER_NOT_KEPT, error: "not kept" }, 200, {
        "Idempotency-Replayed": "?1",
      });
    const unavailable = () => refusal(503, "UNAVAILABLE", "database unavailable");
    const checked = { outcome: "none", search: "meaning_and_keywords", related: [] };
    const dryRun = { line: "- [x] k1 (implementer): pass at 1111111" };
    for (const [call, url, answer, result] of [
      [
        (dispatch: DispatchClient) => dispatch.markdownRoundTrip("# Notes\n", false),
        "http://dispatch.test/api/v1/markdown/round-trip",
        { markdown: "# Notes\n" },
        "# Notes\n",
      ],
      [
        (dispatch: DispatchClient) =>
          dispatch.fileRoundTrip(new TextEncoder().encode("# Notes\n"), false),
        "http://dispatch.test/api/v1/markdown/file-round-trip",
        { markdown: "# Notes\n" },
        "# Notes\n",
      ],
      [
        (dispatch: DispatchClient) => dispatch.related("DSP", { title: "Retry webhooks" }),
        "http://dispatch.test/api/v1/projects/DSP/related",
        checked,
        checked,
      ],
      [
        (dispatch: DispatchClient) =>
          dispatch.dryRunResult("DSP-1", {
            actor,
            check: "k1",
            role: "implementer",
            verdict: "pass",
            commit: "1111111111111111111111111111111111111111",
          }),
        "http://dispatch.test/api/v1/issues/DSP-1/results/dry-run",
        dryRun,
        dryRun,
      ],
    ] as const) {
      const answered = scripted([unavailable(), notKept(), json(answer)]);

      await expect(call(client(answered.fetchImpl, pacing().retry))).resolves.toEqual(result);

      const keys = answered.sent.map((request) => request.headers["Idempotency-Key"]);
      expect(answered.sent.map((request) => [request.method, request.url])).toEqual([
        ["POST", url],
        ["POST", url],
        ["POST", url],
      ]);
      // The repeat after the 503 goes under the first key; the ask after the replay, under a new one.
      expect(keys[1]).toBe(keys[0] as string);
      expect(keys[2]).toMatch(IDEMPOTENCY_KEY_PATTERN);
      expect(keys[2]).not.toBe(keys[0] as string);
      expect(answered.sent[2]?.body).toBe(answered.sent[0]?.body as string);

      const unkept = scripted([unavailable(), notKept(), unavailable(), notKept(), json(answer)]);

      const error = await failure(call(client(unkept.fetchImpl, pacing().retry)));

      const asked = unkept.sent.map((request) => request.headers["Idempotency-Key"]);
      expect(asked).toHaveLength(4);
      expect(new Set(asked).size).toBe(2);
      expect(error).toBeInstanceOf(DispatchAnswerNotKeptError);
      expect(error).not.toBeInstanceOf(DispatchWriteLandedError);
      expect(error).not.toBeInstanceOf(DispatchServiceError);
      expect(error).toEqual(
        expect.objectContaining({ code: IDEMPOTENCY_ANSWER_NOT_KEPT, status: 200 })
      );
      expect(error.message).toBe(
        `POST ${url} wrote nothing, and Dispatch kept no copy of its answer (ANSWER_NOT_KEPT), so ` +
          "this command has no answer to print: run it again, which asks under a new key."
      );
    }
  });

  test("the production pacing is five attempts within 30 s, each cut off after 20 s of silence, and asks every 3 s until 55 s while Dispatch may be running the write", () => {
    expect(DISPATCH_WRITE_RETRY).toEqual({
      pausesMs: [1_000, 2_000, 4_000, 8_000],
      withinMs: 30_000,
      silenceMs: 20_000,
      inFlightPauseMs: 3_000,
      inFlightWithinMs: 55_000,
    });
  });

  // Current-main credential deadlines and identity changes use the same keyed row contract.

  // F4 (the review of 215510405b): once an attempt may have landed, only a 2xx read whole or a
  // final refusal that names the write's key back settles it. A page something in Dispatch's place
  // wrote, or a refusal Dispatch's auth made before its keyed layer ran (a 401,
  // `403 READ_ONLY_TOKEN`), says nothing of the earlier attempt, so the write is unsettled,
  // carrying its key, never a refusal that reads as nothing written.
  const unjudged: readonly (readonly [string, () => Response, number])[] = [
    ["a gateway's 403 page", () => page(403, "Forbidden"), 403],
    ["a gateway's 404 page", () => page(404, "Not Found"), 404],
    ["Dispatch's auth 401", () => refusal(401, "UNAUTHORIZED", "a token is required"), 401],
    [
      "Dispatch's 403 READ_ONLY_TOKEN",
      () => refusal(403, "READ_ONLY_TOKEN", "this token may only read"),
      403,
    ],
  ];

  // R1-81d8 (the review of 81d860a8f7): a 2xx settles only once its body is read whole, inside the
  // attempt. Before, the body was read after the write had settled, outside every table event, so
  // a deadline during it after a landing threw the runtime's TimeoutError with no key.
  /** A 201 that carries the key back and whose body begins, then meets `then` as the client reads
   *  on: `controller`'s abort (the call's deadline or stop, which ends the body as fetch ends one
   *  its signal ends), or a broken connection. */
  const _partBody =
    (then: "broken" | AbortController, reason?: unknown) =>
    (signal: AbortSignal | null | undefined): Response => {
      const whole = JSON.stringify(posted);
      const body = new ReadableStream<Uint8Array>({
        start(stream) {
          signal?.addEventListener("abort", () => stream.error(signal.reason), { once: true });
          stream.enqueue(new TextEncoder().encode(whole.slice(0, 11)));
        },
        pull(stream) {
          if (then === "broken") stream.error(reset());
          else then.abort(reason);
        },
      });
      return new Response(body, { status: 201, headers: { "Content-Type": "application/json" } });
    };

  // A credential whose trade never comes back within the call. The fail-fast `TradeRetryingError`
  // is presented again on the write's pacing, and the write ends with it once the pacing is spent;
  // a trade still unanswered and a registration still pending are told only once the
  // presentation has waited out its share of the call's deadline, so the write ends with them at
  // once (R3-99b1). Nothing is sent; after a landing each ends unsettled with its key.
  const goingOn = [
    [
      "TradeRetryingError",
      () => new TradeRetryingError("the secrets broker answered 503 temporarily_unavailable"),
    ],
    ["TradeUnansweredError", () => new TradeUnansweredError("this machine's pool identity")],
    [
      "RegistrationPendingError",
      () =>
        new RegistrationPendingError(
          "ses_pod",
          new BrokerRefusedError(
            400,
            "pod_session_not_registered",
            "pod_session_not_registered: No registration says this pod may write as ses_pod",
            "this pod"
          )
        ),
    ],
  ] as const;

  const failing = (make: () => Error) => {
    const presentations: string[] = [];
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: (_method, url) => {
        presentations.push(url);
        throw make();
      },
      secret: () => "",
    };
    return { credential, writes: () => presentations };
  };

  // A5 (the review of be17859eca): Dispatch keys a write per login, the person or the service and
  // never the session (`requestKeyLogin`, request_keys.go), so a repeat as another person or as
  // the machine is a new key there and can run the write a second time. The client's pin is
  // stricter on purpose: it cannot tell whether another session trades as the same person. Once
  // an attempt may have landed, a presentation as another identity than the write's ends the
  // write unsettled with its key, and nothing is presented again; before that, a repeat reaches
  // no handler, and the write goes as the new identity.
  const switching = () => {
    let login = "person-a";
    let presented = 0;
    const byHeaders = new WeakMap<object, string>();
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        presented += 1;
        const headers = { Authorization: `DPoP ${login}-token`, DPoP: "proof" };
        byHeaders.set(headers, login);
        return headers;
      },
      identity: (presentedHeaders) => byHeaders.get(presentedHeaders),
      secret: () => `${login}-token`,
    };
    return {
      credential,
      switchTo: (next: string) => {
        login = next;
      },
      presentations: () => presented,
    };
  };

  // The last attempt's failure is the client's own error: the URL as `urlForText` names it and the
  // failure by its class, since the runtime's message repeats the host it dialed (#4140, B1). A
  // Dispatch that is down refuses the connection (`ECONNREFUSED`, as Bun 1.4 names it), which
  // sends nothing, so no attempt can have landed and the write is told Dispatch is unreachable.
  test("a refused connection on every attempt throws the last one, named by its class", async () => {
    const { fetchImpl, sent } = scripted(Array.from({ length: 5 }, () => refused()));

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(5);
    expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error.message).toBe(
      "Dispatch at http://dispatch.test is unreachable: ECONNREFUSED. If the " +
        "Dispatch URL changed, restart this agent process so it picks up the new configuration."
    );
  });

  // c2 (the review of c5ed36708c): a connection reset after Dispatch read the whole request may
  // follow a write Dispatch received, and its keyed layer runs that write to its end whatever the
  // client does, so a reset on every attempt may have landed: unsettled, never "unreachable". The
  // message names the request and quotes the failure as the client names it, the advice for a
  // moved URL with it.
  test("a connection reset on every attempt leaves the write unsettled", async () => {
    const { fetchImpl, sent } = scripted(Array.from({ length: 5 }, () => reset()));

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(5);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(DispatchUnreachableError);
    expect(error.message).toBe(
      "POST http://dispatch.test/api/v1/issues/DSP-1/comments failed on its last attempt " +
        "(Dispatch at http://dispatch.test is unreachable: ECONNRESET. If the Dispatch URL " +
        "changed, restart this agent process so it picks up the new configuration.) (the last of " +
        "5 attempts), and an attempt of the write may have reached Dispatch, so it may or may not " +
        "have taken effect. Dispatch finishes an attempt it received whatever this command does, " +
        "so read the write back before you send it again: a new command sends it under a new key."
    );
  });

  // A PUT or a DELETE carries no key and is sent again only after an answer that says nothing of it
  // ran, but it is a write: whatever leaves it with no definitive answer may have reached Dispatch,
  // while a read's failure is thrown as it came.
  test("an unkeyed write that fails in transport, at its deadline or with Dispatch's 5xx is unsettled", async () => {
    const follow = (fetchImpl: typeof fetch, signal?: AbortSignal) =>
      failure(client(fetchImpl, pacing().retry, signal).followAsk("ask-1", "session-1", actor));
    const put = "PUT http://dispatch.test/api/v1/asks/ask-1/followers/session-1";
    const checkFirst =
      "(its only attempt), and an attempt of the write may have reached Dispatch, so it may or " +
      "may not have taken effect: check whether it did before retrying it.";
    const moved =
      "If the Dispatch URL changed, restart this agent process so it picks up the new configuration.";

    const dropped = scripted([new TypeError("fetch failed")]);
    const transport = await follow(dropped.fetchImpl);
    expect(transport).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((transport as DispatchWriteUnsettledError).key).toBeUndefined();
    expect(transport.message).toBe(
      `${put} failed on its last attempt (Dispatch at http://dispatch.test is unreachable: ` +
        `TypeError (message withheld). ${moved}) ${checkFirst}`
    );
    // The PUT went once, and nothing else went: no /healthz is asked.
    expect(dropped.sent.map((request) => `${request.method} ${request.url}`)).toEqual([put]);

    // A refused connection sent nothing, so the PUT cannot have landed.
    const unreached = await follow(scripted([refused()]).fetchImpl);
    expect(unreached).toBeInstanceOf(DispatchUnreachableError);
    expect(unreached.message).toBe(
      `Dispatch at http://dispatch.test is unreachable: ECONNREFUSED. ${moved}`
    );

    // So did a tunnel the airlock proxy refused at its CONNECT, which Bun reports with its status
    // line alone, and Dispatch's 503 for a token it could not check, which it answers before any
    // handler runs: each is thrown as it came, with none of an unsettled write's words.
    const tunnelRefused = Object.assign(
      new Error("Proxy refused to open a tunnel: 407 Proxy Authentication Required"),
      { code: "ERR_PROXY_TUNNEL" }
    );
    const tunnel = await follow(scripted([tunnelRefused]).fetchImpl);
    expect(tunnel).toBeInstanceOf(AirlockTunnelRefusedError);
    const unchecked = await follow(
      scripted([refusal(503, "BROKER_UNAVAILABLE", "the secrets broker cannot be reached")])
        .fetchImpl
    );
    expect(unchecked).not.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(unchecked).toEqual(expect.objectContaining({ code: "BROKER_UNAVAILABLE", status: 503 }));

    const hung = scripted([hang]);
    const deadline = await follow(hung.fetchImpl, AbortSignal.timeout(30));
    expect(deadline).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((deadline as DispatchWriteUnsettledError).last.name).toBe("TimeoutError");
    expect(deadline.message).toBe(
      `${put} had no definitive answer when its deadline ended it ${checkFirst}`
    );

    const failed = scripted([refusal(500, "INTERNAL", "internal server error")]);
    const internal = await follow(failed.fetchImpl);
    expect(internal).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(internal.message).toBe(
      "INTERNAL: internal server error (its only attempt), and Dispatch answers a 5xx when a " +
        "write fails, which can be after it committed, so it may or may not have taken effect: " +
        "check whether it did before retrying it."
    );
    expect(failed.sent).toHaveLength(1);

    // A gateway's 5xx already says the write may or may not have reached Dispatch, and a refusal
    // Dispatch decided says it did not.
    const gateway = await follow(scripted([page(502, "Bad Gateway")]).fetchImpl);
    expect(gateway).toBeInstanceOf(DispatchGatewayError);
    expect(gateway.message).toEndWith(
      "so the write may or may not have reached Dispatch: check whether it took effect before " +
        "retrying it."
    );
    const refusedAsk = await follow(
      scripted([refusal(409, "ASK_RESOLVED", "the ask is resolved")]).fetchImpl
    );
    expect(refusedAsk).toBeInstanceOf(DispatchServiceError);
    expect(refusedAsk.message).toBe("the ask is resolved");

    // The caller's own cancellation, once the PUT is out, is thrown as it is.
    const controller = new AbortController();
    const cancelled = scripted([
      (signal) => {
        const answer = hang(signal);
        controller.abort(new DOMException("The operation was aborted.", "AbortError"));
        return answer;
      },
    ]);
    expect((await follow(cancelled.fetchImpl, controller.signal)).name).toBe("AbortError");

    // A read keeps the failure as the client names it, and is never unsettled.
    const read = await failure(
      client(scripted([new TypeError("fetch failed")]).fetchImpl, pacing().retry).getAsk("ask-1")
    );
    expect(read).toBeInstanceOf(DispatchUnreachableError);
    expect(read.message).toBe(
      `Dispatch at http://dispatch.test is unreachable: TypeError (message withheld). ${moved}`
    );
  });

  // c1 and its twin: after a reset the write may have landed, so a credential that then cannot
  // present is unsettled; after a refused connection nothing went out, so the broker's own error
  // stands.
  test.each([
    ["reset", () => reset(), true],
    ["refused", () => refused(), false],
  ] as const)("a credential that fails after a %s connection", async (_, first, unsettled) => {
    const { fetchImpl } = scripted([first()]);
    const error = await failure(
      new DispatchClient("http://dispatch.test", failingAfterFirst(), fetchImpl, {
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    );
    if (unsettled) {
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(TradeRetryingError);
    } else {
      expect(error).toBeInstanceOf(TradeRetryingError);
    }
  });

  // c3 and its twin: the same, where the second credential waits out the client's own deadline.
  test.each([
    ["reset", () => reset(), true],
    ["refused", () => refused(), false],
  ] as const)(
    "a credential that waits out the deadline after a %s connection",
    async (_, first, unsettled) => {
      const { fetchImpl } = scripted([first()]);
      const error = await failure(
        new DispatchClient("http://dispatch.test", waitingAfterFirst(), fetchImpl, {
          writeRetry: pacing().retry,
          deadlineMs: 300,
        }).comment("DSP-1", comment)
      );
      if (unsettled) {
        expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
        expect(error.message).toContain("had no definitive answer when its deadline ended it");
      } else {
        expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
        expect(error.name).toBe("TimeoutError");
      }
    }
  );

  // An attempt cut off for silence may still be running in Dispatch, so a write whose later
  // attempts then fail in transport may have landed: unsettled, not "unreachable", which reads as
  // nothing written.
  test("a transport failure after a silent attempt leaves the write unsettled", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted([
      stall,
      ...Array.from({ length: 20 }, () => new TypeError("fetch failed")),
    ]);

    const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

    expect(sent.length).toBeGreaterThan(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error.message).toStartWith(
      "POST http://dispatch.test/api/v1/issues/DSP-1/comments failed on its last attempt " +
        "(Dispatch at http://dispatch.test is unreachable: TypeError (message withheld)."
    );
    expect(error.message).toContain("so it may or may not have taken effect");
  });

  // A credential that cannot present a later attempt sends nothing, but an earlier attempt that
  // was cut off for silence may still have landed: the write is unsettled, never the broker's
  // error, which reads as nothing having been written and invites a resend under a new key.
  test("a credential that fails after a silent attempt leaves the write unsettled, naming the credential", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted([stall, replayed()]);
    // The write's presentations: the first goes out with attempt 1, every later one fails, as a
    // fail-fast broker credential does once its token lapsed and the broker is down.
    let presented = 0;
    const credential: RequestCredential = {
      scheme: "Bearer",
      headers: () => {
        presented += 1;
        if (presented > 1) {
          throw new TradeRetryingError(
            "the secrets broker answered 503 temporarily_unavailable to the trade"
          );
        }
        return { Authorization: "Bearer secret" };
      },
      secret: () => "secret",
    };

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: retry,
      }).comment("DSP-1", comment)
    );

    expect(sent).toHaveLength(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(TradeRetryingError);
    expect(error.message).toBe(
      "POST http://dispatch.test/api/v1/issues/DSP-1/comments could not present its credential " +
        "for another attempt (the secrets broker answered 503 temporarily_unavailable to the " +
        "trade, and the trade is being retried in the background) (its only attempt), and an " +
        "attempt of the write may have reached Dispatch, so it may or may not have taken effect. " +
        "Dispatch finishes an attempt it received whatever this command does, so read the write " +
        "back before you send it again: a new command sends it under a new key."
    );
  });

  // A write that never sent anything has nothing to settle: the credential's own error stands.
  test("a credential that fails before any attempt is sent throws its own error", async () => {
    const { retry } = stalling();
    const { fetchImpl, sent } = scripted([]);
    const credential: RequestCredential = {
      scheme: "Bearer",
      headers: () => {
        throw new TradeRetryingError("the secrets broker refused the connection");
      },
      secret: () => "",
    };

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: retry,
      }).comment("DSP-1", comment)
    );

    expect(sent).toHaveLength(0);
    expect(error).toBeInstanceOf(TradeRetryingError);
  });

  // A1. A 5xx may have come after Dispatch committed the write, so a write whose later attempts
  // then fail in transport may have landed: unsettled, never "unreachable", which reads as nothing
  // written and invites a resend under a new key.
  test("a transport failure after a 5xx that may have reached Dispatch leaves the write unsettled", async () => {
    const { fetchImpl, sent } = scripted([
      page(502, "Bad Gateway"),
      ...Array.from({ length: 4 }, () => new TypeError("fetch failed")),
    ]);

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(5);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error.message).toStartWith(
      "POST http://dispatch.test/api/v1/issues/DSP-1/comments failed on its last attempt " +
        "(Dispatch at http://dispatch.test is unreachable: TypeError (message withheld)."
    );
  });

  // A1 for an upload: its silence cut keeps the five-attempt schedule rather than the in-flight
  // asking, but the cut attempt may still have landed all the same.
  test("a transport failure after an upload's silence cut leaves the upload unsettled", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted([
      stall,
      ...Array.from({ length: 4 }, () => new TypeError("fetch failed")),
    ]);

    const error = await failure(
      client(fetchImpl, retry).artifact("DSP-1", {
        name: "build.tar",
        file: new Blob([new Uint8Array(1 << 20)]),
        actor,
      })
    );

    expect(sent.length).toBeGreaterThan(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error.message).toContain("failed on its last attempt (Dispatch at");
  });

  // A2. Dispatch answers a dead token 401 BROKER_TOKEN_NOT_ACTIVE before any handler runs, and the
  // client presents afresh and sends again. An earlier attempt of that write cut off for silence
  // may still have landed, so a credential that then cannot present is unsettled too.
  test("a dead token's re-send whose credential fails after a silent attempt leaves the write unsettled", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted([
      stall,
      refusal(
        401,
        "BROKER_TOKEN_NOT_ACTIVE",
        "the secrets broker does not hold this token as live"
      ),
    ]);
    let stale = false;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        if (stale) {
          throw new TradeRetryingError("the secrets broker refused the connection to the trade");
        }
        return { Authorization: "DPoP live-token" };
      },
      stale: () => {
        stale = true;
      },
      secret: () => "live-token",
    };

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: retry,
      }).comment("DSP-1", comment)
    );

    expect(sent).toHaveLength(2);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(TradeRetryingError);
  });

  // A3. While a release rolls out, an attempt that reached the new build and lost its answer can be
  // followed by an old build's no-route answer. The no-route retry sends the write again under the
  // key it already carries, so the new build answers it from that key rather than writing twice.
  test("a no-route retry after a silent attempt sends the write again under its own key", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted(
      [
        stall,
        refusal(404, "NOT_FOUND", "no route for POST /api/v1/issues/DSP-1/comments"),
        replayed(),
      ],
      { namesNoKey: (request) => !(request !== 2) }
    );

    await expect(
      new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
        writeRetry: retry,
        sleep: async () => {},
      }).comment("DSP-1", comment)
    ).resolves.toEqual(posted);

    expect(sent).toHaveLength(3);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
  });

  // A3, exhausted: every later send meets an old build, so the write may have landed on the new
  // one and the call cannot say: unsettled, never the rolling release's "try again".
  test("a write whose later sends all meet no route after a silent attempt is unsettled", async () => {
    const { retry, stall } = stalling();
    const noRoute = () =>
      refusal(404, "NOT_FOUND", "no route for POST /api/v1/issues/DSP-1/comments");
    const { fetchImpl } = scripted([stall, ...Array.from({ length: 10 }, noRoute)], {
      namesNoKey: (request) => !(request === 1),
    });

    const error = await failure(
      new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
        writeRetry: retry,
        sleep: async () => {},
      }).comment("DSP-1", comment)
    );

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error.message).toContain("may or may not have taken effect");
  });

  test.each(unjudged)(
    "%s after a silent attempt leaves the write unsettled, carrying its key",
    async (_, answer, status) => {
      const { retry, stall } = stalling();
      const { fetchImpl, sent } = scripted([stall, answer()], { namesNoKey: true });

      const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

      expect(sent).toHaveLength(2);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      const unsettled = error as DispatchWriteUnsettledError;
      expect(unsettled.key).toBe(sent[0]?.headers["Idempotency-Key"] as string);
      expect((unsettled.last as DispatchServiceError).status).toBe(status);
      expect(error.message).toContain("so it may or may not have taken effect");
    }
  );

  // A handler's 403 runs inside keyedWrites and is stored under the key. When its first answer is
  // lost, the repeat's replay is the final refusal, not an auth refusal before the keyed layer.
  test("a keyed handler 403 replayed after a silent attempt stands as Dispatch's refusal", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted([
      stall,
      refusal(
        403,
        "ACTOR_SESSION_MISMATCH",
        "the actor this write names is not the session its credential proved",
        { "Idempotency-Replayed": "?1" }
      ),
    ]);

    const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(2);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toEqual(expect.objectContaining({ status: 403, code: "ACTOR_SESSION_MISMATCH" }));
  });

  // A second 401 BROKER_TOKEN_NOT_ACTIVE, after the client presented afresh and sent again, is
  // Dispatch's auth refusing before its keyed layer ran: unsettled too.
  test("a second dead-token answer after a silent attempt leaves the write unsettled, carrying its key", async () => {
    const { retry, stall } = stalling();
    const notActive = () =>
      refusal(
        401,
        "BROKER_TOKEN_NOT_ACTIVE",
        "the secrets broker does not hold this token as live"
      );
    const { fetchImpl, sent } = scripted([stall, notActive(), notActive()], { namesNoKey: true });
    let stale = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => ({ Authorization: "DPoP live-token" }),
      stale: () => {
        stale += 1;
      },
      secret: () => "live-token",
    };

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: retry,
      }).comment("DSP-1", comment)
    );

    expect(stale).toBe(1);
    expect(sent).toHaveLength(3);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(
      sent[0]?.headers["Idempotency-Key"] as string
    );
  });

  test.each(unjudged)("%s with nothing landed stands as the refusal", async (_, answer, status) => {
    const { fetchImpl, sent } = scripted([answer()], { namesNoKey: true });

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(1);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect((error as DispatchServiceError).status).toBe(status);
  });

  // The deadline that ends a no-route retry's wait after an attempt that may have landed leaves the
  // write unsettled too, never the runtime's bare "The operation timed out." (the red team of the
  // review of c5ed36708c, F3).
  test("the deadline during a no-route wait after a silent attempt leaves the write unsettled", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl } = scripted(
      [stall, refusal(404, "NOT_FOUND", "no route for POST /api/v1/issues/DSP-1/comments")],
      { namesNoKey: (request) => !(request === 1) }
    );

    const error = await failure(
      new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
        writeRetry: retry,
        deadlineMs: 300,
        // The wait between no-route answers ends only when the client's deadline does.
        sleep: (_ms, signal) =>
          new Promise<void>((_resolve, reject) => {
            signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
          }),
      }).comment("DSP-1", comment)
    );

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error.message).toContain("had no definitive answer when its deadline ended it");
  });

  // R1-81d8 (the review of 81d860a8f7): a 2xx settles only once its body is read whole, inside the
  // attempt. Before, the body was read after the write had settled, outside every table event, so
  // a deadline during it after a landing threw the runtime's TimeoutError with no key.
  /** A 201 that carries the key back and whose body begins, then meets `then` as the client reads
   *  on: `controller`'s abort (the call's deadline or stop, which ends the body as fetch ends one
   *  its signal ends), or a broken connection. */
  const partBody =
    (then: "broken" | AbortController, reason?: unknown) =>
    (signal: AbortSignal | null | undefined): Response => {
      const whole = JSON.stringify(posted);
      const body = new ReadableStream<Uint8Array>({
        start(stream) {
          signal?.addEventListener("abort", () => stream.error(signal.reason), { once: true });
          stream.enqueue(new TextEncoder().encode(whole.slice(0, 11)));
        },
        pull(stream) {
          if (then === "broken") stream.error(reset());
          else then.abort(reason);
        },
      });
      return new Response(body, { status: 201, headers: { "Content-Type": "application/json" } });
    };

  test.each([
    ["deadline", new DOMException("The operation timed out.", "TimeoutError")],
    ["caller's stop", new DOMException("The operation was aborted.", "AbortError")],
  ] as const)(
    "a 201 whose body the %s ends after a landing leaves the write unsettled, carrying its key",
    async (_, reason) => {
      const controller = new AbortController();
      const { fetchImpl, sent } = scripted([
        refusal(503, "UNAVAILABLE", "the database is restarting"),
        partBody(controller, reason),
      ]);

      const error = await failure(
        client(fetchImpl, pacing().retry, controller.signal).comment("DSP-1", comment)
      );

      expect(sent).toHaveLength(2);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).key).toBe(
        sent[0]?.headers["Idempotency-Key"] as string
      );
      expect((error as DispatchWriteUnsettledError).last.name).toBe(reason.name);
    }
  );

  // The same body cut short by the deadline before anything else of the write: a 201's headers came,
  // so it may have landed.
  test("a 201 whose body the deadline ends on the first attempt leaves the write unsettled", async () => {
    const controller = new AbortController();
    const { fetchImpl, sent } = scripted([
      partBody(controller, new DOMException("The operation timed out.", "TimeoutError")),
    ]);

    const error = await failure(
      client(fetchImpl, pacing().retry, controller.signal).comment("DSP-1", comment)
    );

    expect(sent).toHaveLength(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
  });

  // A body that breaks off is asked again under the key, and Dispatch's replay of what it stored is
  // the write's answer.
  test("a 201 whose body breaks off is asked again under its key, and the replay settles it", async () => {
    const { fetchImpl, sent } = scripted([partBody("broken"), replayed()]);

    await expect(client(fetchImpl, pacing().retry).comment("DSP-1", comment)).resolves.toEqual(
      posted
    );

    expect(sent).toHaveLength(2);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
  });

  // A 201 whose body, read whole, is not the JSON it says (cut short on the way) is asked again the
  // same way, where it used to settle the write with the text as its payload.
  test("a 201 whose body is not the JSON it says is asked again under its key", async () => {
    const cut = new Response(JSON.stringify(posted).slice(0, 11), {
      status: 201,
      headers: { "Content-Type": "application/json" },
    });
    const { fetchImpl, sent } = scripted([cut, replayed()]);

    await expect(client(fetchImpl, pacing().retry).comment("DSP-1", comment)).resolves.toEqual(
      posted
    );

    expect(sent).toHaveLength(2);
  });

  // R2-81d8: a fail-fast broker credential tells the write its trade's last failure at once while
  // the trade goes on (`TradeRetryingError`); nothing was sent, so the write presents again, and the
  // presentation after it can succeed. Before, a refused connection and then one such failure
  // ended the write, where the write before the table posted it.
  test("a credential that fails once while its trade goes on is presented again, and the write goes", async () => {
    let presented = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        presented += 1;
        if (presented === 2) {
          throw new TradeRetryingError("the secrets broker answered 503 temporarily_unavailable");
        }
        return { Authorization: "DPoP live" };
      },
      stale: () => {},
      secret: () => "live",
    };
    const { fetchImpl, sent } = scripted([refused(), json(posted, 201)]);

    await expect(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    ).resolves.toEqual(posted);

    expect(sent).toHaveLength(2);
    expect(presented).toBe(3);
  });

  // A broker credential can fail fast while its trade goes on. Nothing of the write is sent until
  // a presentation succeeds, so the write keeps presenting on its pacing.
  test("a fail-fast credential failing every presentation for a time is presented again, and the write goes", async () => {
    let presented = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        presented += 1;
        if (presented <= 2) {
          throw new TradeRetryingError("the secrets broker answered 503 temporarily_unavailable");
        }
        return { Authorization: "DPoP live" };
      },
      stale: () => {},
      secret: () => "live",
    };
    const { fetchImpl, sent } = scripted([json(posted, 201)]);

    await expect(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    ).resolves.toEqual(posted);

    expect(sent).toHaveLength(1);
    expect(presented).toBe(3);
  });

  test("a credential that keeps failing with TradeRetryingError ends the write with it once its pacing is spent", async () => {
    const [, make] = goingOn[0];
    const { credential, writes } = failing(make);
    const { retry, clock } = pacing();
    const { fetchImpl, sent } = scripted([]);

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: retry,
      }).comment("DSP-1", comment)
    );

    expect(error).toBeInstanceOf(TradeRetryingError);
    expect(sent).toHaveLength(0);
    expect(writes().length).toBe(DISPATCH_WRITE_RETRY.pausesMs.length + 1);
    expect(clock()).toBeLessThanOrEqual(DISPATCH_WRITE_RETRY.withinMs);
  });

  test.each(goingOn.slice(1))(
    "a credential that fails with %s, told after its share of the deadline, ends the write at once with it",
    async (_, make) => {
      const { credential, writes } = failing(make);
      const { retry, pauses } = pacing();
      const { fetchImpl, sent } = scripted([]);

      const error = await failure(
        new DispatchClient("http://dispatch.test", credential, fetchImpl, {
          writeRetry: retry,
        }).comment("DSP-1", comment)
      );

      expect(error).toBeInstanceOf(make().constructor as new (...args: never[]) => Error);
      expect(sent).toHaveLength(0);
      expect(writes()).toHaveLength(1);
      expect(pauses).toEqual([]);
    }
  );

  test.each(goingOn)(
    "a credential that keeps failing with %s after a landing ends the write unsettled, carrying its key",
    async (_, make) => {
      let calls = 0;
      const { credential: never } = failing(make);
      const credential: RequestCredential = {
        scheme: "DPoP",
        headers: (method, url, body, signal) => {
          calls += 1;
          return calls === 1
            ? { Authorization: "DPoP live" }
            : never.headers(method, url, body, signal);
        },
        secret: () => "",
      };
      const { fetchImpl, sent } = scripted([
        refusal(503, "UNAVAILABLE", "the database is restarting"),
      ]);

      const error = await failure(
        new DispatchClient("http://dispatch.test", credential, fetchImpl, {
          writeRetry: pacing().retry,
        }).comment("DSP-1", comment)
      );

      expect(sent).toHaveLength(1);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).key).toBe(
        sent[0]?.headers["Idempotency-Key"] as string
      );
      expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(
        make().constructor as new (
          ...args: never[]
        ) => Error
      );
    }
  );

  // Every Dispatch write asks for JSON, so a 2xx whose body is never the JSON it says is asked
  // again under its key until the asking is spent, and then ends unsettled with the key: never a
  // success, and never a loop past the write's limits.
  test("a 201 whose body is never the JSON it says ends unsettled with its key once the asking is spent", async () => {
    const cut = () =>
      new Response(JSON.stringify(posted).slice(0, 11), {
        status: 201,
        headers: { "Content-Type": "application/json" },
      });
    const { fetchImpl, sent } = scripted(Array.from({ length: 20 }, cut));

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(
      sent[0]?.headers["Idempotency-Key"] as string
    );
    expect(sent.length).toBe(DISPATCH_WRITE_RETRY.pausesMs.length + 1);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
  });

  // A 2xx that carries no body (a 204, a 205) has nothing to read whole, so the table settles on it
  // once the keyed layer answered it. A write that stores no row (`rowStores`, the related-item
  // check here) lost nothing, so the bodiless answer is its answer; and a 2xx Dispatch replayed from
  // the key settles once its body is read.
  test.each([204, 205])(
    "a %i the keyed layer answers settles a write that stores no row",
    async (status) => {
      // A bodiless status is no JSON, so the layer is told it judged every answer.
      const { fetchImpl, sent } = scripted([new Response(null, { status })], {
        judged: () => true,
      });

      const answer: unknown = await client(fetchImpl, pacing().retry).related("ACME", {
        title: "A title",
      });

      expect(answer).toBe("");
      expect(sent).toHaveLength(1);
    }
  );

  // The same bodiless answer to a write whose row its callers read gives no row: Dispatch answers a
  // write's 2xx only after the write committed, so the write landed with its answer lost
  // (`#writePayload`), and is never asked again.
  test.each([204, 205])(
    "a %i the keyed layer answers to a write that stores a row is a landing whose answer was lost",
    async (status) => {
      const { fetchImpl, sent } = scripted([new Response(null, { status })], {
        judged: () => true,
      });

      const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

      expect(error).toBeInstanceOf(DispatchWriteLandedError);
      expect(error).toEqual(expect.objectContaining({ code: DISPATCH_ANSWER_LOST, status }));
      expect(sent).toHaveLength(1);
    }
  );

  test("a 201 Dispatch replayed from the key settles once its body is read", async () => {
    const { fetchImpl, sent } = scripted([replayed()]);

    await expect(client(fetchImpl, pacing().retry).comment("DSP-1", comment)).resolves.toEqual(
      posted
    );
    expect(sent).toHaveLength(1);
  });

  // A3 (the review of 99b1e438db): every Dispatch write answers JSON or a bodiless 204 or 205
  // (`WriteJSON`, `api/server.go`), so a 2xx with an empty body or a body that is not JSON
  // is something in Dispatch's place, a captive portal's 200 for one, whatever key it names back:
  // whether that sender passed the write on cannot be told, so the write ends unsettled with its
  // key, never as a success. One that names the key back says so; one that names none is read as
  // every 2xx that names no key back is.
  test.each([
    ["a portal's 200 page", () => page(200, "OK")],
    [
      "an empty 200 that says JSON",
      () => new Response("", { status: 200, headers: { "Content-Type": "application/json" } }),
    ],
    ["a 201 in plain text", () => new Response("created", { status: 201 })],
  ] as const)(
    "%s leaves the write unsettled with its key, whatever key it names back",
    async (_, answer) => {
      for (const [options, says] of [
        [
          { judged: () => true },
          "though every Dispatch write answers JSON, so something in Dispatch's place answered",
        ],
        [{ namesNoKey: true }, "naming no key back"],
      ] as const) {
        const { fetchImpl, sent } = scripted([answer()], options);

        const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

        expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
        expect((error as DispatchWriteUnsettledError).key).toBe(
          sent[0]?.headers["Idempotency-Key"] as string
        );
        expect((error as DispatchWriteUnsettledError).last.message).toContain(says);
        expect(sent).toHaveLength(1);
      }
    }
  );

  // A 2xx whose body breaks off is asked again on its Retry-After, and the replay settles it.
  test("a 201 whose body breaks off is asked again on its Retry-After", async () => {
    const broken = (signal: AbortSignal | null | undefined) => {
      const response = partBody("broken")(signal);
      response.headers.set("Retry-After", "3");
      return response;
    };
    const { fetchImpl, sent } = scripted([broken, replayed()]);
    const { retry, pauses } = pacing();

    await expect(client(fetchImpl, retry).comment("DSP-1", comment)).resolves.toEqual(posted);

    expect(sent).toHaveLength(2);
    expect(pauses).toEqual([3_000]);
  });

  // A credential refused for good (a sign-in its issuer ended) ends the write at once, in its own
  // words: no presentation after it can succeed, and nothing was sent.
  test("a credential refused for good ends the write at once with its refusal", async () => {
    let presented = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        presented += 1;
        throw new SignInEndedError("https://issuer.test", "person@example.test");
      },
      secret: () => "",
    };
    const { fetchImpl, sent } = scripted([]);

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    );

    expect(error).toBeInstanceOf(SignInEndedError);
    expect(sent).toHaveLength(0);
    expect(presented).toBe(1);
  });

  test("a repeat that would present as another login after an attempt that may have landed ends the write unsettled, carrying its key", async () => {
    const { credential, switchTo, presentations } = switching();
    const { fetchImpl, sent } = scripted([
      () => {
        switchTo("person-b");
        return refusal(503, "UNAVAILABLE", "the database is restarting");
      },
      json(posted, 201),
    ]);

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    );

    expect(sent).toHaveLength(1);
    expect(presentations()).toBe(2);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(
      sent[0]?.headers["Idempotency-Key"] as string
    );
    expect((error as DispatchWriteUnsettledError).last.message).toContain(
      "would present as another identity than the attempt before it"
    );
  });

  test("before anything may have landed, a repeat as another login goes as that login", async () => {
    const { credential, switchTo } = switching();
    const { fetchImpl, sent } = scripted([
      () => {
        switchTo("person-b");
        throw refused();
      },
      json(posted, 201),
    ]);

    await expect(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    ).resolves.toEqual(posted);

    expect(sent.map((request) => request.headers.Authorization)).toEqual([
      "DPoP person-a-token",
      "DPoP person-b-token",
    ]);
  });

  // T2 (the review of 4dad905e68): the identity a write is pinned to is the one its attempts
  // last went out as. A switch before anything may have landed moves it, so once the new
  // identity's attempt may have landed, a repeat as that identity is the same write and goes on.
  test("a switch before a landing moves the pin, so a repeat as the new identity after its landing goes on", async () => {
    const { credential, switchTo } = switching();
    const { fetchImpl, sent } = scripted([
      () => {
        switchTo("person-b");
        throw refused();
      },
      refusal(503, "UNAVAILABLE", "the database is restarting"),
      json(posted, 201),
    ]);

    await expect(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    ).resolves.toEqual(posted);

    expect(sent.map((request) => request.headers.Authorization)).toEqual([
      "DPoP person-a-token",
      "DPoP person-b-token",
      "DPoP person-b-token",
    ]);
  });

  // F1 (the review of be17859eca): the failure a write ends with is the latest of its
  // credential's, never an older one: a presentation that the caller's stop ends while it throws
  // its own error ends the write with that error, and one that answered before the stop leaves no
  // earlier failure behind.
  test("a stop during a later presentation ends the write with that presentation's own error, not an earlier one", async () => {
    const controller = new AbortController();
    let presented = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        presented += 1;
        if (presented === 1) {
          throw new TradeRetryingError("the secrets broker answered 503 temporarily_unavailable");
        }
        controller.abort(new DOMException("The operation was aborted.", "AbortError"));
        throw new RegistrationPendingError(
          "ses_pod",
          new BrokerRefusedError(
            400,
            "pod_session_not_registered",
            "pod_session_not_registered: No registration says this pod may write as ses_pod",
            "this pod"
          )
        );
      },
      secret: () => "",
    };
    const { fetchImpl, sent } = scripted([]);

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        signal: controller.signal,
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    );

    expect(sent).toHaveLength(0);
    expect(error).toBeInstanceOf(RegistrationPendingError);
  });

  test("a stop right after a presentation answered ends the write with the stop, not an earlier credential failure", async () => {
    const controller = new AbortController();
    let presented = 0;
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        presented += 1;
        if (presented === 1) {
          throw new TradeRetryingError("the secrets broker answered 503 temporarily_unavailable");
        }
        controller.abort(new DOMException("The operation was aborted.", "AbortError"));
        return { Authorization: "DPoP live", DPoP: "proof" };
      },
      secret: () => "live",
    };
    const { fetchImpl, sent } = scripted([]);

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        signal: controller.signal,
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    );

    expect(sent).toHaveLength(0);
    expect(error).not.toBeInstanceOf(TradeRetryingError);
    expect((error as Error).name).toBe("AbortError");
  });

  // F4 (the review of be17859eca): a JSON answer is one whose media type is `application/json` or
  // ends in `+json`, letter case aside, as Dispatch's own rule reads it (`compressibleAnswer`,
  // response_compression.go); so a proxy that rewrites the type's case leaves Dispatch's answer
  // Dispatch's.
  test.each(["Application/JSON; charset=utf-8", "application/vnd.dispatch+json"])(
    "a 201 typed %s settles the write as Dispatch's answer",
    async (type) => {
      const { fetchImpl, sent } = scripted([
        (signal) => {
          void signal;
          const key = sent[0]?.headers["Idempotency-Key"] ?? "";
          return new Response(JSON.stringify(posted), {
            status: 201,
            headers: { "Content-Type": type, "Idempotency-Key": key },
          });
        },
      ]);

      await expect(client(fetchImpl, pacing().retry).comment("DSP-1", comment)).resolves.toEqual(
        posted
      );
      expect(sent).toHaveLength(1);
    }
  );

  // F3: Dispatch's keyed layer answers every keyed write with its key, so a 2xx without it, here
  // after an answer that named the key back, is something in Dispatch's place (a captive portal's
  // 200), which says nothing of whether the write ran: unsettled, carrying the key, never a success.
  test("a 2xx without the key leaves the write unsettled", async () => {
    const { fetchImpl, sent } = scripted(
      [refusal(503, "UNAVAILABLE", "the database is restarting"), json(posted, 201)],
      { namesNoKey: (request) => request !== 1 }
    );

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(2);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(
      sent[0]?.headers["Idempotency-Key"] as string
    );
    expect((error as DispatchWriteUnsettledError).last.message).toContain("naming no key back");
  });

  // Main's row here read a JSON 2xx that names no key back as the write's answer while no answer of
  // the call had carried the key. Dispatch's keyed layer names the key back on every answer it gives
  // a keyed write (`keyedWrites` in request_keys.go), so such a 2xx is no answer of Dispatch's
  // even as the call's only answer: the write is unsettled, carrying its key, never a success.
  test("a 2xx without the key leaves the write unsettled even while no answer of the call carried the key", async () => {
    const { fetchImpl, sent } = scripted([json(posted, 201)], { namesNoKey: true });

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(
      sent[0]?.headers["Idempotency-Key"] as string
    );
    expect((error as DispatchWriteUnsettledError).last.message).toContain("naming no key back");
  });

  // Dispatch's keyed layer answers every keyed write with its key, so a 2xx without exactly that
  // key, here after an answer of the call that carried it, is something in Dispatch's place (a
  // gateway's own JSON 201), which says nothing of whether the write ran: unsettled, carrying the
  // key. The evidence is each answer's own key: no probe, and nothing kept across calls.
  test.each([
    {
      name: "without the key leaves the write unsettled",
      echoes: false,
      outcome: (key: string) => ({
        error: expect.objectContaining({
          name: "DispatchWriteUnsettledError",
          key,
          message: expect.stringMatching(
            /^POST http:\/\/dispatch\.test\/api\/v1\/issues\/DSP-1\/comments answered 201 .*naming no key back/
          ),
        }),
      }),
    },
    { name: "with the key settles the write", echoes: true, outcome: () => ({ value: posted }) },
  ])("an echoed 503, then a JSON 201 $name", async ({ echoes, outcome }) => {
    const { fetchImpl, sent } = scripted(
      [refusal(503, "UNAVAILABLE", "the database is restarting"), json(posted, 201)],
      { namesNoKey: (request) => request !== 1 && !echoes }
    );

    const settled = await client(fetchImpl, pacing().retry)
      .comment("DSP-1", comment)
      .then(
        (value) => ({ value }),
        (error: unknown) => ({ error })
      );

    expect(sent).toHaveLength(2);
    const key = sent[0]?.headers["Idempotency-Key"] as string;
    expect(sent[1]?.headers["Idempotency-Key"]).toBe(key);
    expect(settled).toEqual(outcome(key));
  });

  // F5: a write behind a redirect names the origin the redirect pointed at, which is what tells a
  // Dispatch URL to correct; the redirect is not followed.
  test("a redirect's refusal names the origin it points at", async () => {
    const { fetchImpl } = scripted([
      new Response("moved", {
        status: 301,
        statusText: "Moved Permanently",
        headers: { Location: "https://user:secret@elsewhere.test:8443/api/v1/x?token=abc" },
      }),
    ]);

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(error).toBeInstanceOf(DispatchGatewayError);
    expect(error.message).toStartWith(
      "POST http://dispatch.test/api/v1/issues/DSP-1/comments answered 301 Moved Permanently (a " +
        "redirect to https://elsewhere.test:8443, which this client does not follow) with a body"
    );
    expect(error.message).not.toContain("secret");
    expect(error.message).not.toContain("token=abc");
  });

  test("a silent attempt is asked again under its key without a probe", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted([stall, replayed()]);

    await expect(client(fetchImpl, retry).comment("DSP-1", comment)).resolves.toEqual(posted);

    expect(sent).toHaveLength(2);
  });
});

// What one write call knows is a fact of the whole call, not of one series of attempts: its one
// key, which the no-route retries of a rolling release and the re-send after a dead token carry
// again, and whether an attempt of it may have reached a handler. An answer that stores nothing
// and proves nothing of an earlier attempt (no route, the token check, a dead token) cannot turn
// a call that may have stored into one that did not: only the keyed layer's verdict on the call's
// key, which echoes it, says what the write did.
describe("a DispatchClient write as one call", () => {
  const result = { commit: "0".repeat(40), check: "p-1", verdict: "pass" } as const;
  /** The router's answer of a build without the route, which runs before the keyed layer. */
  const noRoute = () =>
    refusal(404, "NOT_FOUND", "no route for POST /api/v1/projects/ACME/results", {
      hint: "GET /api/v1 lists every route",
    });
  const keysOf = (sent: readonly Sent[]) =>
    new Set(sent.map((request) => request.headers["Idempotency-Key"]));
  /** A credential that counts its presentations and the times a server called its token dead. */
  const counted = (fails: (presentation: number) => boolean = () => false) => {
    const seen = { presentations: 0, stale: 0 };
    const credential: RequestCredential = {
      scheme: "Bearer",
      headers: () => {
        seen.presentations += 1;
        if (fails(seen.presentations)) throw new Error("the secrets broker could not answer");
        return { Authorization: "Bearer secret" };
      },
      stale: () => {
        seen.stale += 1;
      },
      secret: () => "secret",
    };
    return { credential, seen };
  };
  const make = (
    fetchImpl: typeof fetch,
    retry: DispatchWriteRetry,
    options: { readonly credential?: RequestCredential; readonly deadline?: AbortSignal } = {}
  ) =>
    new DispatchClient(
      "http://dispatch.test",
      options.credential ?? bearerCredential("secret"),
      fetchImpl,
      {
        writeRetry: retry,
        sleep: async () => {},
        ...(options.deadline === undefined ? {} : { signal: options.deadline }),
      }
    );

  // The red team's sequence of the review of 462bc83094 (its F4): a gateway's 502 that may have
  // reached the new build, then no-route answers of the old one. Before, each no-route retry made
  // a key of its own and forgot the 502, and the call ended as a plain NOT_FOUND refusal.
  test("a 502 that may have stored, then a rolling release's no-route answers, ends as unknown under one key", async () => {
    const { fetchImpl, sent } = scripted(
      [page(502, "Bad Gateway"), noRoute(), noRoute(), noRoute(), noRoute()],
      { judged: beforeTheLayer }
    );
    const error = await failure(
      make(fetchImpl, pacing().retry).recordSpecCheckResult("ACME", result)
    );
    expect({
      unsettled: error instanceof DispatchWriteUnsettledError,
      unknown: writeOutcomeUnknown(error),
      posts: sent.length,
      keys: keysOf(sent).size,
    }).toEqual({ unsettled: true, unknown: true, posts: 5, keys: 1 });
  });

  // The re-send after Dispatch said the token was not live carries the same key, and the 502 before
  // it still counts: a second dead-token answer proves nothing of the first attempt.
  test("a 502 that may have stored, then dead-token answers and the re-send, ends as unknown under one key", async () => {
    const dead = () =>
      refusal(401, "BROKER_TOKEN_NOT_ACTIVE", "the broker does not hold this token as live");
    const { fetchImpl, sent } = scripted([page(502, "Bad Gateway"), dead(), dead()], {
      judged: beforeTheLayer,
    });
    const { credential, seen } = counted();
    const error = await failure(
      make(fetchImpl, pacing().retry, { credential }).recordSpecCheckResult("ACME", result)
    );
    expect({
      unsettled: error instanceof DispatchWriteUnsettledError,
      unknown: writeOutcomeUnknown(error),
      posts: sent.length,
      keys: keysOf(sent).size,
      stale: seen.stale,
    }).toEqual({ unsettled: true, unknown: true, posts: 3, keys: 1, stale: 1 });
  });

  // The control: the keyed layer's own verdict on the call's key, a refusal that echoes it, proves
  // what the write did after the 502, and the call ends with that refusal.
  test("a 502, then the keyed layer's own refusal of the key, ends with that refusal", async () => {
    const { fetchImpl, sent } = scripted([
      page(502, "Bad Gateway"),
      refusal(409, "CHECK_NOT_THIS_JOBS", "check p-1 names another job"),
    ]);
    const error = await failure(
      make(fetchImpl, pacing().retry).recordSpecCheckResult("ACME", result)
    );
    expect({
      refused: error instanceof DispatchServiceError && error.code === "CHECK_NOT_THIS_JOBS",
      unknown: writeOutcomeUnknown(error),
      keys: keysOf(sent).size,
    }).toEqual({ refused: true, unknown: false, keys: 1 });
  });

  // An echoed 401 names the key back, and the keyed layer keeps it as no outcome of the key: it
  // releases the key on a 401, which can come after the handler committed. After a 502 that may
  // have stored, it ends the call as unknown, and not as a refusal that says nothing was stored.
  test("a 502 that may have stored, then an echoed 401, ends as unknown under one key", async () => {
    const { fetchImpl, sent } = scripted([
      page(502, "Bad Gateway"),
      refusal(401, "UNAUTHENTICATED", "the session lapsed in the write"),
    ]);
    const error = await failure(
      make(fetchImpl, pacing().retry).recordSpecCheckResult("ACME", result)
    );
    expect({
      unsettled: error instanceof DispatchWriteUnsettledError,
      unknown: writeOutcomeUnknown(error),
      posts: sent.length,
      keys: keysOf(sent).size,
    }).toEqual({ unsettled: true, unknown: true, posts: 2, keys: 1 });
  });

  // This row read an echoed 422 KEY_REUSED after a possible landing as unknown. The rule of #4379
  // holds instead: every attempt of one call sends the call's one key and its body encoded once,
  // and Dispatch's digest of a keyed request covers the method, the route, its path values, the
  // query, the content type less its boundary and the body (`writeRequestFields`,
  // request_keys.go), so a key held under another digest was claimed by no attempt of this write:
  // the 502 stored nothing under it, and the refusal is the call's answer.
  test("a 502 that may have stored, then an echoed 422 KEY_REUSED, ends with that refusal under one key", async () => {
    const { fetchImpl, sent } = scripted([
      page(502, "Bad Gateway"),
      refusal(422, IDEMPOTENCY_KEY_REUSED, "this key was sent with another request"),
    ]);
    const error = await failure(
      make(fetchImpl, pacing().retry).recordSpecCheckResult("ACME", result)
    );
    expect({
      refused: error instanceof DispatchServiceError && error.code === IDEMPOTENCY_KEY_REUSED,
      unknown: writeOutcomeUnknown(error),
      posts: sent.length,
      keys: keysOf(sent).size,
    }).toEqual({ refused: true, unknown: false, posts: 2, keys: 1 });
  });

  // An echoed 401 is a handler's answer, which can come after the handler committed, so on its own
  // it ends the call as unknown. The control: Dispatch's check of the token answers its 401 before
  // the keyed layer, with no key back, and that refusal says nothing was stored.
  test("an echoed 401 ends the call as unknown, and the token check's 401 as a refusal", async () => {
    const outcome = async (echo: boolean) => {
      const { fetchImpl } = scripted(
        [refusal(401, "UNAUTHENTICATED", "the session lapsed in the write")],
        echo ? {} : { judged: beforeTheLayer }
      );
      const error = await failure(
        make(fetchImpl, pacing().retry).recordSpecCheckResult("ACME", result)
      );
      return error instanceof DispatchServiceError ? error.code : writeOutcomeUnknown(error);
    };
    expect({ echoed: await outcome(true), unechoed: await outcome(false) }).toEqual({
      echoed: true,
      unechoed: "UNAUTHENTICATED",
    });
  });

  // The deadline ends a pause the client took after a rate limit, and the pause still returns, as
  // a late timer's does: no next attempt goes out, and the deadline's timeout is thrown as it is,
  // since no attempt of the write may have reached a handler.
  test("an attempt the deadline ends before it is sent sends nothing and reaches nothing", async () => {
    const deadline = new AbortController();
    const { fetchImpl, sent } = scripted([
      refusal(429, "RATE_LIMITED", "too many writes", { "Retry-After": "1" }),
    ]);
    const retry: DispatchWriteRetry = {
      ...pacing().retry,
      pause: async () => {
        deadline.abort(new DOMException("The operation timed out.", "TimeoutError"));
      },
    };
    const error = await failure(
      make(fetchImpl, retry, { deadline: deadline.signal }).recordSpecCheckResult("ACME", result)
    );
    expect({
      timeout: error.name === "TimeoutError",
      unsettled: error instanceof DispatchWriteUnsettledError,
      posts: sent.length,
    }).toEqual({ timeout: true, unsettled: false, posts: 1 });
  });

  // Dispatch's check of the token answered 503 before any handler ran, and the deadline ended the
  // pause before the next attempt: the write ends with that answer, which says why nothing was
  // stored, and not with the bare timeout.
  test("a pause the deadline ends after the token check's 503 ends with that 503", async () => {
    const deadline = new AbortController();
    const { fetchImpl, sent } = scripted(
      [refusal(503, "BROKER_UNAVAILABLE", "the secrets broker cannot be reached")],
      { judged: beforeTheLayer }
    );
    const retry: DispatchWriteRetry = {
      ...pacing().retry,
      pause: (_ms, signal) => {
        deadline.abort(new DOMException("The operation timed out.", "TimeoutError"));
        return Promise.reject(signal.reason);
      },
    };
    const error = await failure(
      make(fetchImpl, retry, { deadline: deadline.signal }).recordSpecCheckResult("ACME", result)
    );
    expect({
      code: error instanceof DispatchServiceError ? error.code : error.name,
      unknown: writeOutcomeUnknown(error),
      posts: sent.length,
    }).toEqual({ code: "BROKER_UNAVAILABLE", unknown: false, posts: 1 });
  });

  // A presentation of the credential that fails inside the write loop never left the process, so
  // it reaches nothing, and the write does not end as one whose outcome is unknown.
  test("a credential that fails inside the write loop reaches nothing", async () => {
    const { fetchImpl, sent } = scripted([
      refusal(429, "RATE_LIMITED", "too many writes", { "Retry-After": "1" }),
    ]);
    const { credential } = counted((presentation) => presentation > 1);
    const error = await failure(
      make(fetchImpl, pacing().retry, { credential }).recordSpecCheckResult("ACME", result)
    );
    expect({
      message: error.message,
      unknown: writeOutcomeUnknown(error),
      posts: sent.length,
    }).toEqual({ message: "the secrets broker could not answer", unknown: false, posts: 1 });
  });
});

/** How one write's connection to `socketDispatch` takes its body. */
type Intake = "full" | "stall" | { readonly pauses: number };

/**
 * One write `socketDispatch` took: the key it carried, its `Content-Length`, what arrived, how many
 * times a paced intake stopped taking it until the row let it go on, the attempt number its
 * `fetch` sent in `ATTEMPT_HEADER`, and whether it has been answered.
 */
interface Taken {
  readonly key: string | undefined;
  readonly length: number;
  received: number;
  pauses: number;
  readonly attempt: string | undefined;
  answered: boolean;
}

/** The header in which `socketDispatch`'s `fetch` numbers each attempt, for its window. */
const ATTEMPT_HEADER = "x-test-attempt";

/** Answers `socket` with `status` and a JSON `body`, carrying back `key`, and closes it. */
function answerOn(socket: Socket, status: number, body: unknown, key?: string): void {
  const text = JSON.stringify(body);
  const reason = status === 201 ? "Created" : status === 404 ? "Not Found" : "OK";
  socket.end(
    `HTTP/1.1 ${status} ${reason}\r\n` +
      "Content-Type: application/json\r\n" +
      (key === undefined ? "" : `Idempotency-Key: ${key}\r\n`) +
      `Content-Length: ${Buffer.byteLength(text)}\r\nConnection: close\r\n\r\n${text}`
  );
}

/**
 * How far past what the server has read of a write the connection to `socketDispatch` takes its
 * body, give or take a 64 KiB chunk read ahead. On loopback the connection's buffers are the
 * kernel's send and receive buffers, and the receive buffer grows to tcp_rmem's maximum: 4 MiB in
 * a gVisor pod, and 32 MiB by Linux 7.0's default, which CI's runner has. They hold most of a body
 * of tens of MiB while the server reads none of it, so the client's progress would be the
 * machine's buffers. A fixed window makes it the server's reads.
 */
const WINDOW = 1 << 20;

/**
 * A Dispatch on a real socket, so a request's body goes out at the pace the connection takes it.
 * Each write's connection takes its body as the next of `intakes` says - at once, in a fixed number
 * of steps the row lets go on one at a time (`paused`), or nothing past the first of it - and
 * answers 201 carrying back its key once it holds all of it: it names the key itself, since
 * `keyedLayer` wraps a fetch-shaped answer and a socket gives none. Its `fetch` is Bun's, with each
 * stream body's next chunk read only while what was read is at most `WINDOW` past what the server
 * has taken of that attempt, so the connection takes the body only as the server reads it,
 * whatever the machine's socket buffers hold. It answers an upload's ask of how much of its body
 * it has read (`RECEIVED_PATH`) as Dispatch does (`getRequestKeyReceived`): what it has read of the
 * newest write under the key while that write is unanswered, and 404 otherwise; an ask is no
 * write, so it takes none of `intakes`, and its `fetch` numbers no attempt for it.
 */
async function socketDispatch(intakes: readonly Intake[]) {
  const writes: Taken[] = [];
  /** For each step a paced intake has stopped at and the row has not let go on, what lets it. */
  const paused: (() => void)[] = [];
  // Each waits for its write to have taken enough, and looks again whenever any write takes more.
  const waiting = new Set<() => void>();
  const sockets = new Set<Socket>();
  const server = createServer((socket) => {
    sockets.add(socket);
    // Closing the server while a client is still writing destroys this socket, and its error would
    // otherwise be an unhandled error that reddens the run and the row after this one.
    socket.on("error", () => {});
    socket.on("close", () => sockets.delete(socket));
    let head = Buffer.alloc(0);
    let taken: Taken | undefined;
    let intake: Intake = "full";
    socket.on("data", (data: Buffer) => {
      let chunk = data;
      if (taken === undefined) {
        head = Buffer.concat([head, chunk]);
        const end = head.indexOf("\r\n\r\n");
        if (end === -1) return;
        const lines = head.subarray(0, end).toString("latin1").split("\r\n");
        const header = (name: string): string | undefined =>
          lines
            .find((line) => line.toLowerCase().startsWith(`${name}:`))
            ?.slice(name.length + 1)
            .trim();
        const [method, target] = (lines[0] ?? "").split(" ");
        const ask = method === "GET" ? RECEIVED_PATH.exec(target ?? "") : null;
        if (ask !== null) {
          const key = decodeURIComponent(ask[1] ?? "");
          const newest = writes.filter((write) => write.key === key).at(-1);
          if (newest !== undefined && !newest.answered) {
            answerOn(socket, 200, { received: newest.received, length: newest.length });
          } else answerOn(socket, 404, { code: "KEY_NOT_RECEIVING", error: "not receiving" });
          return;
        }
        taken = {
          key: header("idempotency-key"),
          length: Number(header("content-length")),
          received: 0,
          pauses: 0,
          attempt: header(ATTEMPT_HEADER),
          answered: false,
        };
        intake = intakes[writes.length] ?? "full";
        writes.push(taken);
        chunk = head.subarray(end + 4);
      }
      taken.received += chunk.length;
      for (const wake of waiting) wake();
      waiting.clear();
      if (intake === "stall") {
        // What the connection took is counted before it stops, so a row can tell an attempt that
        // went out and was cut off part way from one that never started. It stops once the first
        // of the body is in, which is with the headers when they came together.
        if (taken.received > 0) socket.pause();
        return;
      }
      if (taken.received >= taken.length) {
        taken.answered = true;
        answerOn(socket, 201, uploaded, taken.key);
      } else if (typeof intake === "object") {
        // A step of the body, not a rate. Each step stands in for a connection whose far end stops
        // reading for a while, and lasts until the row lets it go. The steps sit in the first
        // quarter of the body, so that when the row lets one go the client always has more of the
        // body to hand the connection: what it holds past the server's reads is `WINDOW` and a
        // chunk, far less than the three quarters left.
        const step = taken.length / 4 / intake.pauses;
        if (taken.pauses < intake.pauses && taken.received >= (taken.pauses + 1) * step) {
          taken.pauses++;
          socket.pause();
          paused.push(() => socket.resume());
        }
      }
    });
  });
  const { promise: listening, resolve } = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", resolve);
  await listening;
  const { port } = server.address() as AddressInfo;

  /** Settles once attempt `attempt` has had `bytes` of its body taken; rejects as `signal` aborts. */
  async function took(attempt: string, bytes: number, signal: AbortSignal) {
    while ((writes.find((write) => write.attempt === attempt)?.received ?? 0) < bytes) {
      signal.throwIfAborted();
      const { promise, resolve: settle } = Promise.withResolvers<void>();
      // One function wakes it from `waiting` and on abort: the listener added is the one removed.
      const wake = (): void => settle();
      waiting.add(wake);
      signal.addEventListener("abort", wake, { once: true });
      await promise;
      signal.removeEventListener("abort", wake);
    }
  }

  let attempts = 0;
  return {
    url: `http://127.0.0.1:${port}`,
    writes,
    paused,
    fetch: ((input: Parameters<typeof fetch>[0], init?: RequestInit) => {
      const body = init?.body;
      // An ask of what the server has read carries no body: it is no attempt and takes no number.
      if (!(body instanceof ReadableStream)) return fetch(input, init);
      const attempt = String(attempts++);
      const headers = new Headers(init?.headers);
      headers.set(ATTEMPT_HEADER, attempt);
      const reader = (body as ReadableStream<Uint8Array>).getReader();
      // The window's wait ends with the attempt: its abort, or Bun's cancel of the body.
      const cancelled = new AbortController();
      const ended = init?.signal
        ? AbortSignal.any([init.signal, cancelled.signal])
        : cancelled.signal;
      let read = 0;
      const windowed = new ReadableStream<Uint8Array>({
        async pull(controller) {
          await took(attempt, read - WINDOW, ended);
          const next = await reader.read();
          if (next.done) {
            controller.close();
            return;
          }
          read += next.value.byteLength;
          controller.enqueue(next.value);
        },
        cancel(reason) {
          cancelled.abort(reason);
          return reader.cancel(reason);
        },
      });
      return fetch(input, { ...init, headers, body: windowed });
    }) as typeof fetch,
    close(): void {
      for (const socket of sockets) socket.destroy();
      server.close();
    },
  };
}

/** A silence cut the client armed through `heldSilenceCuts`: for how long, and whether it was
 *  disarmed. */
interface HeldCut {
  readonly ms: number;
  /** Ends the silence now, as the cut's timer would. */
  readonly fire: () => void;
  disarmed: boolean;
}

/** The cuts `heldSilenceCuts` holds, in the order the client armed them, and the seam it arms
 *  them through (`DispatchWriteRetry.armSilence`). */
interface HeldCuts {
  readonly cuts: readonly HeldCut[];
  readonly armSilence: NonNullable<DispatchWriteRetry["armSilence"]>;
}

/**
 * The client's silence cuts, held rather than left to a timer: the client's own record of each
 * cut it arms and disarms. A held cut fires only when the row fires it, so the row says when an
 * attempt has gone silent, and no cut comes because the machine stalled a healthy attempt.
 */
function heldSilenceCuts(): HeldCuts {
  const cuts: HeldCut[] = [];
  return {
    cuts,
    armSilence: (ms, fire) => {
      const cut = { ms, fire, disarmed: false };
      cuts.push(cut);
      return () => {
        cut.disarmed = true;
      };
    },
  };
}

/**
 * A Dispatch whose connection's buffers take an upload's whole body at once, as a slow line's do,
 * so fetch reads the body to its end and the client hears nothing more of it. The Dispatch behind
 * them then reads the body evenly over `readMs`, and reads nothing more once it has read `stopAt`
 * bytes, a line that went silent. Each attempt starts its read afresh; an attempt read whole is
 * answered 201, behind the keyed layer (`keyedLayer`), and one whose signal aborts fails with the
 * signal's reason, the moment recorded. It answers an ask of how much of the body it has read
 * (`RECEIVED_PATH`) as `ask` says: `report`, what it has read of the newest attempt under the key
 * while that attempt is unanswered and 404 otherwise, as Dispatch does (`getRequestKeyReceived`);
 * `404`, a Dispatch without the route; `fail`, a transport failure; `hang`, an ask never answered.
 * Its clock is the row's.
 */
function bufferedDispatch(options: {
  readonly readMs: number;
  readonly stopAt?: number;
  readonly ask: "report" | "404" | "fail" | "hang";
}) {
  interface Attempt {
    readonly key: string | undefined;
    readonly length: number;
    readonly started: number;
    /** When Dispatch read its last byte: the body's end, or `stopAt`. */
    readonly lastByteAt: number;
    cutAt?: number;
    answeredAt?: number;
  }
  const attempts: Attempt[] = [];
  const asked: (Asked & { readonly signal: AbortSignal | null | undefined })[] = [];
  const read = (attempt: Attempt): number =>
    Math.min(
      options.stopAt ?? attempt.length,
      Math.floor((attempt.length * (performance.now() - attempt.started)) / options.readMs)
    );
  const fetchImpl = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const headers = { ...(init?.headers as Record<string, string>) };
    const ask = RECEIVED_PATH.exec(new URL(String(input)).pathname);
    if (ask !== null) {
      const key = decodeURIComponent(ask[1] ?? "");
      asked.push({ key, headers, at: performance.now(), signal: init?.signal });
      if (options.ask === "fail") throw new TypeError("fetch failed");
      if (options.ask === "hang") return hang(init?.signal);
      const newest = attempts.filter((attempt) => attempt.key === key).at(-1);
      if (options.ask === "404" || newest === undefined || newest.answeredAt !== undefined) {
        return refusal(404, "KEY_NOT_RECEIVING", "not receiving");
      }
      return json({ received: read(newest), length: newest.length });
    }
    // The connection's buffers take the whole body before Dispatch reads any of it.
    const length = (await new Response(init?.body).arrayBuffer()).byteLength;
    const started = performance.now();
    const end = Math.min(length, options.stopAt ?? length);
    const attempt: Attempt = {
      key: headers["Idempotency-Key"],
      length,
      started,
      lastByteAt: started + Math.ceil((options.readMs * end) / length),
    };
    attempts.push(attempt);
    const { promise, resolve, reject } = Promise.withResolvers<Response>();
    const signal = init?.signal;
    const answer =
      end < length
        ? undefined
        : setTimeout(() => {
            attempt.answeredAt = performance.now();
            resolve(json(uploaded, 201));
          }, attempt.lastByteAt - started);
    signal?.addEventListener(
      "abort",
      () => {
        clearTimeout(answer);
        attempt.cutAt = performance.now();
        reject(signal.reason);
      },
      { once: true }
    );
    return promise;
  };
  return { fetchImpl: keyedLayer(fetchImpl) as typeof fetch, attempts, asked };
}

// fetch reads an upload's body into the connection's buffers, which hold megabytes ahead of a slow
// line, so its reads stop long before Dispatch has the body. While the attempt waits for its
// answer, the client asks Dispatch how much of the body it has read, and an answer larger than the
// one before is progress, dated at the ask before it. Each row runs on Bun's fake clock, which the
// attempt's silence cut, the asks' waits and timeouts and the stand-in's reads all keep time by,
// so what a row reads of the bound is the client's own, to the millisecond. The bound is
// 2,000 ms, so an ask goes out each 500 ms the attempt does not move.
describe("DispatchClient's uploads asking Dispatch how much of the body it has read", () => {
  const silenceMs = 2_000;
  /** The upload, sent on Bun's fake clock, which moves 5 ms before each turn of the event loop
   *  until the upload settles; what it settled with, a value or an error. The file's `afterEach`
   *  puts the real clock back. */
  const send = async (fetchImpl: typeof fetch, size = 2 << 20): Promise<unknown> => {
    jest.useFakeTimers();
    let outcome: { value: unknown } | undefined;
    void new DispatchClient("http://dispatch.test", bearerCredential("secret"), fetchImpl, {
      writeRetry: { ...DISPATCH_WRITE_RETRY, silenceMs },
    })
      .artifact("DSP-1", {
        name: "build.tar",
        file: new Blob([new Uint8Array(size).fill(97)]),
        actor,
      })
      .then(
        (value: unknown) => {
          outcome = { value };
        },
        (error: unknown) => {
          outcome = { value: error };
        }
      );
    await turnsUntil(() => outcome !== undefined, "the upload settled", {
      each: () => jest.advanceTimersByTime(5),
    });
    return outcome?.value;
  };

  // The body is read over more than two and a half bounds after fetch took it whole, so fetch's own
  // reads are silent for longer than the bound, and Dispatch's reports are what keep the attempt.
  // 5,250 ms is no multiple of the 500 ms between asks, so no ask falls on the answer's moment.
  test("an upload whose bytes wait in the connection's buffers lands in one attempt while Dispatch reports more of it read", async () => {
    const dispatch = bufferedDispatch({ readMs: 5_250, ask: "report" });

    expect(await send(dispatch.fetchImpl)).toEqual(uploaded);

    expect(dispatch.attempts).toHaveLength(1);
    const [attempt] = dispatch.attempts as [(typeof dispatch.attempts)[number]];
    expect(attempt.cutAt).toBeUndefined();
    expect(attempt.answeredAt).toBeGreaterThanOrEqual(attempt.lastByteAt);
    expect(dispatch.asked.length).toBeGreaterThan(1);
    for (const ask of dispatch.asked) {
      expect(ask.key).toBe(attempt.key as string);
      expect(ask.headers.Authorization).toBe("Bearer secret");
      // Every ask ended with the attempt, and none went out after its answer.
      expect(ask.signal?.aborted).toBe(true);
      expect(ask.at).toBeLessThanOrEqual(attempt.answeredAt as number);
    }
  });

  // A line that goes silent part way: Dispatch reports the same count on every ask after its last
  // byte, so the attempt is cut off within the bound of that byte, and no sooner than half a bound
  // after it, since an increase is dated at the ask before it and asks go out each quarter bound.
  // The write then asks again under its key, and each attempt is cut off the same way.
  test("an upload whose bytes stop reaching Dispatch is cut off within the bound of its last byte and sent again under its key", async () => {
    const dispatch = bufferedDispatch({ readMs: 5_000, stopAt: 1 << 20, ask: "report" });

    const error = await send(dispatch.fetchImpl);

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as Error).message).toContain(`made no progress for ${silenceMs / 1_000} s`);
    expect(dispatch.attempts.length).toBeGreaterThan(1);
    for (const attempt of dispatch.attempts) {
      const after = (attempt.cutAt as number) - attempt.lastByteAt;
      expect(after).toBeLessThanOrEqual(silenceMs);
      expect(after).toBeGreaterThanOrEqual(silenceMs / 2);
    }
    expect(new Set(dispatch.attempts.map((attempt) => attempt.key)).size).toBe(1);
  });

  // A Dispatch without the route, a replica that is not reading the body, an ask that fails and an
  // ask never answered each tell the client nothing: the attempt's bound counts fetch's reads alone,
  // as it did before the route, and the buffered upload is cut off a bound after fetch read it.
  for (const [ask, how] of [
    ["404", "answered 404"],
    ["fail", "failed in transport"],
    ["hang", "never answered"],
  ] as const) {
    test(`an upload whose ask is ${how} is cut off as it was before the route`, async () => {
      const dispatch = bufferedDispatch({ readMs: 60_000, ask });

      const error = await send(dispatch.fetchImpl);

      expect((error as Error).message).toContain(`made no progress for ${silenceMs / 1_000} s`);
      // The bound ran from fetch's last read of the body, which came as it took the body whole.
      const [first] = dispatch.attempts as [(typeof dispatch.attempts)[number]];
      expect((first.cutAt as number) - first.started).toBeGreaterThanOrEqual(silenceMs);
      expect((first.cutAt as number) - first.started).toBeLessThan(silenceMs + silenceMs / 4);
      expect(dispatch.asked.length).toBeGreaterThan(0);
      for (const asked of dispatch.asked) expect(asked.signal?.aborted).toBe(true);
    });
  }

  // A body under `STREAMED_BODY_MIN` leaves in one write, so there is nothing of it to report.
  test("an upload under a megabyte asks nothing", async () => {
    const dispatch = bufferedDispatch({ readMs: 60_000, ask: "report" });

    await send(dispatch.fetchImpl, 512 << 10);

    expect(dispatch.attempts.length).toBeGreaterThan(0);
    expect(dispatch.asked).toHaveLength(0);
  });
});

// An attempt's silence bound counts the connection taking its body and Dispatch reporting more of
// it read as progress, so an upload is bounded by how long it goes unheard, never by how long it
// takes; one whose connection stops taking it is cut off and sent again under its key. Progress is
// the connection taking bytes, which fetch reads from the body's stream only as the connection
// takes them, so these run on a real socket. What the connection holds past the server's reads is
// `WINDOW` and a chunk, not the machine's buffers, and the stand-in answers the client's ask of
// what it has read as Dispatch does. The client's silence cuts are held (`heldSilenceCuts`): each
// row reads the cuts the client armed and disarmed as the connection took the body, and fires one
// itself, so nothing a row checks turns on how fast the socket drains.
describe("DispatchClient's uploads on a real connection", () => {
  const opened: { close(): void }[] = [];
  /** Each row's upload: what stops it, and its end, which never rejects. */
  const uploads: { readonly stop: AbortController; readonly ended: Promise<void> }[] = [];

  // A row that fails part way leaves its upload running and its server open. This hook stops the
  // upload and waits for it to end, and only then closes the server, so neither the upload's
  // failure nor the sockets' errors land on the row after it. It is the one owner of both, which
  // is why no row closes its own server.
  afterEach(async () => {
    for (const { stop } of uploads) stop.abort();
    await settled(
      "the row's uploads to end once stopped",
      Promise.all(uploads.splice(0).map(({ ended }) => ended))
    );
    for (const made of opened.splice(0)) made.close();
  });

  const dispatchOn = async (intakes: readonly Intake[]) => {
    const made = await socketDispatch(intakes);
    opened.push(made);
    return made;
  };

  const upload = (
    dispatch: { url: string; fetch: typeof fetch },
    size: number,
    silence: HeldCuts
  ) => {
    const stop = new AbortController();
    const sending = new DispatchClient(dispatch.url, bearerCredential("secret"), dispatch.fetch, {
      signal: stop.signal,
      writeRetry: { ...DISPATCH_WRITE_RETRY, armSilence: silence.armSilence },
    }).artifact("DSP-1", {
      name: "build.tar",
      file: new Blob([new Uint8Array(size).fill(97)]),
      actor,
    });
    uploads.push({
      stop,
      ended: sending.then(
        () => undefined,
        () => undefined
      ),
    });
    return sending;
  };

  // The connection takes the body in four steps and stops after each until the row lets it go
  // on. Each time the client hands the connection more of the body it disarms its silence cut and
  // arms another, so the cut counts from the connection's last progress, never from the attempt's
  // start, and however long the body is out it lands in one attempt. At each stop one cut stands,
  // and it is not the one the attempt armed when it began: by the first stop the connection has
  // taken 1.5 MiB, which the client handed it a chunk at a time, renewing the cut with each. The
  // row lets each stop go once it has read it. Once the upload has landed, when the client arms no
  // more cuts, the row reads that the client renewed its cut after the last stop: the stops sit in
  // the body's first quarter, and the connection holds at most `WINDOW` and a chunk past the
  // server's reads, so the client still had most of the body to hand there.
  test("an upload's silence cut counts from the connection's last progress, so it lands in one attempt", async () => {
    const dispatch = await dispatchOn([{ pauses: 4 }]);
    const silence = heldSilenceCuts();
    const sending = upload(dispatch, 24 << 20, silence);
    let armedByLastStop = 0;
    for (let stop = 1; stop <= 4; stop++) {
      const goOn = await until(`the connection's stop ${stop} of 4`, () => dispatch.paused.shift());
      const standing = silence.cuts.filter((cut) => !cut.disarmed);
      expect({
        stop,
        standing: standing.length,
        renewed: standing[0] !== silence.cuts[0],
      }).toEqual({ stop, standing: 1, renewed: true });
      armedByLastStop = silence.cuts.length;
      goOn();
    }
    await settled("the upload", sending);

    expect(dispatch.writes).toHaveLength(1);
    const only = dispatch.writes[0] as Taken;
    expect(only.pauses).toBe(4);
    expect(only.received).toBe(only.length);
    // The client renewed its cut as the connection took the body past the last stop.
    expect(silence.cuts.length).toBeGreaterThan(armedByLastStop);
  });

  // The row fires the client's silence cut once the stand-in has stopped taking the first attempt.
  // The body is 16 MiB, far past `WINDOW`, so the connection stops taking it part way, which is
  // the row's subject; `received` shows that the server read the first of the attempt and then
  // stopped, so it is above nothing and below the body.
  test("an upload its connection stops taking is cut off and sent again under its key", async () => {
    const dispatch = await dispatchOn(["stall", "full"]);
    const silence = heldSilenceCuts();
    const sending = upload(dispatch, 16 << 20, silence);
    await until(
      "the stand-in to take the first of the upload and stop",
      () => dispatch.writes[0]?.received
    );
    // One cut stands, armed for the production bound, and nothing else has ended the attempt.
    const standing = silence.cuts.filter((cut) => !cut.disarmed);
    expect(standing.map((cut) => cut.ms)).toEqual([DISPATCH_WRITE_RETRY.silenceMs]);
    expect(dispatch.writes).toHaveLength(1);
    standing[0]?.fire();
    await settled("the upload sent again after its cut", sending);

    const { writes } = dispatch;
    expect(writes).toHaveLength(2);
    const [first, landed] = writes as [Taken, Taken];
    expect(first.received).toBeGreaterThan(0);
    expect(first.received).toBeLessThan(first.length);
    expect(landed.received).toBe(landed.length);
    expect(first.key).toMatch(IDEMPOTENCY_KEY_PATTERN);
    expect(landed.key).toBe(first.key as string);
  });
});

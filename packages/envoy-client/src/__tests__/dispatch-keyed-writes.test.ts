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
  IDEMPOTENCY_KEY_PATTERN,
  IDEMPOTENCY_KEY_REUSED,
} from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled, until } from "@legion/test-fixtures/wait";
import { hang, type KeyedLayerOptions, keyedLayer, keyInFlight } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { bearerCredential, type RequestCredential } from "../bearer";
import { askOnceWithinDryRun } from "../dispatch-commands/context";
import {
  DISPATCH_TOOL_DEADLINE_MS,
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

const reset = () =>
  Object.assign(new TypeError("The socket connection was closed"), { code: "ECONNRESET" });

const refused = () => Object.assign(new TypeError("Unable to connect"), { code: "ECONNREFUSED" });

const refusedBun13 = () =>
  Object.assign(new Error("Unable to connect"), { code: "ConnectionRefused" });
const resetBun13 = () =>
  Object.assign(new Error("The socket connection was closed"), { code: "ECONNRESET" });

const unresolvedBun13 = () => {
  let lookups = 0;
  return () =>
    lookups++ % 2 === 0
      ? Object.assign(new Error("Was there a typo in the url or port?"), {
          code: "FailedToOpenSocket",
        })
      : refusedBun13();
};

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

function waitingAfterFirst(): RequestCredential {
  let presented = 0;
  return {
    scheme: "Bearer",
    headers: (_method, _url, _session, signal) => {
      presented += 1;
      if (presented === 1) return { Authorization: "Bearer secret" };
      return hang<Readonly<Record<string, string>>>(signal);
    },
    secret: () => "secret",
  };
}

interface Sent {
  readonly method: string;
  readonly url: string;
  readonly headers: Record<string, string>;
  readonly body: RequestInit["body"];
}

type Answer =
  | Response
  | ((signal: AbortSignal | null | undefined) => Response | Promise<Response>)
  | Error;

const RECEIVED_PATH = /^\/api\/v1\/request-keys\/([^/]+)\/received$/;

interface Asked {
  readonly key: string;
  readonly headers: Record<string, string>;
  readonly at: number;
}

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

function isDispatchOwn(response: Response): boolean {
  return response.headers.get("Content-Type")?.includes("application/json") ?? false;
}

function beforeTheLayer(response: Response): boolean {
  return response.ok;
}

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

const actor = { kind: "session" as const, id: "session-1" };
const comment = { body: "Shipped.", actor };
const posted = routeAnswer<CommentWriteResponse>("POST /api/v1/issues/{key}/comments", {
  id: "comment-1",
  issue_key: "DSP-1",
  body: "Shipped.",
});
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

afterEach(() => {
  jest.useRealTimers();
});

describe("DispatchClient's unkeyed read-only POST", () => {
  const input = { returned: ["DSP-1"], starting: [] };

  async function rankFailure(
    answer: Answer,
    signal?: AbortSignal,
    ...repeated: Answer[]
  ): Promise<Error> {
    const answers = [answer, ...repeated];
    const { fetchImpl, sent } = scripted(answers);
    const { retry, pauses } = pacing();
    const error = await failure(client(fetchImpl, retry, signal).deliveryRank("DSP", input));

    expect(sent.map((request) => `${request.method} ${request.url}`)).toEqual(
      answers.map(() => "POST http://dispatch.test/api/v1/projects/DSP/delivery-rank")
    );
    expect(sent.map((request) => request.body)).toEqual(answers.map(() => JSON.stringify(input)));
    for (const request of sent) expect(request.headers).not.toHaveProperty("Idempotency-Key");
    expect(pauses).toEqual([]);
    expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error.message).not.toMatch(/write|committed|check whether|taken effect/i);
    return error;
  }

  test.each([
    [500, "INTERNAL"],
    [503, "DATABASE_BUSY"],
    [503, "REQUEST_TIMEOUT"],
    [408, "REQUEST_TIMEOUT"],
  ] as const)("Dispatch's %d %s is a read refusal with no retry", async (status, code) => {
    const error = await rankFailure(
      refusal(status, code, "The database did not answer.", { "Retry-After": "1" })
    );
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({
      fromDispatch: true,
      code,
      status,
      message: "The database did not answer.",
      retryAfterMs: 1_000,
    });
  });

  test("a transport reset of both requests stays the read's unreachable error", async () => {
    const error = await rankFailure(reset(), undefined, reset());
    expect(error).toBeInstanceOf(DispatchUnreachableError);
  });

  test("the deadline in transport stays the read's timeout", async () => {
    const controller = new AbortController();
    const reason = new DOMException("The operation timed out.", "TimeoutError");
    const error = await rankFailure((signal) => {
      const answer = hang(signal);
      controller.abort(reason);
      return answer;
    }, controller.signal);
    expect(error).toBe(reason);
  });

  test("the deadline during a body stays the read's timeout", async () => {
    const controller = new AbortController();
    const reason = new DOMException("The operation timed out.", "TimeoutError");
    const error = await rankFailure(
      (signal) =>
        new Response(
          new ReadableStream<Uint8Array>({
            start(stream) {
              signal?.addEventListener("abort", () => stream.error(signal.reason), { once: true });
              stream.enqueue(new TextEncoder().encode('{"project":"DSP",'));
            },
            pull() {
              controller.abort(reason);
            },
          }),
          { headers: { "Content-Type": "application/json" } }
        ),
      controller.signal
    );
    expect(error).toBe(reason);
  });

  test.each([200, 408, 503])("two interrupted %d bodies stay a read failure", async (status) => {
    const interrupted = (reason: Error) =>
      new Response(
        new ReadableStream<Uint8Array>({
          start(stream) {
            stream.enqueue(new TextEncoder().encode('{"project":"DSP",'));
          },
          pull(stream) {
            stream.error(reason);
          },
        }),
        { status, headers: { "Content-Type": "application/json" } }
      );
    const reason = reset();
    const error = await rankFailure(interrupted(reset()), undefined, interrupted(reason));
    expect(error).toBe(reason);
  });

  // If this test fails because it is brittle, delete it.
  test.each([200, 302, 403, 408, 429, 502, 503])(
    "a gateway's %d has read advice and keeps the POST method",
    async (status) => {
      const error = await rankFailure(page(status, "Gateway answer"));
      expect(error).toBeInstanceOf(DispatchGatewayError);
      expect(error).toMatchObject({
        fromDispatch: false,
        code: `HTTP_${status}`,
        status,
      });
      expect(error.message).toStartWith(
        "POST http://dispatch.test/api/v1/projects/DSP/delivery-rank answered"
      );
    }
  );
});

describe("DispatchClient's writes", () => {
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
    expect(new Set(keys.slice(0, 5)).size).toBe(5);
    expect(keys.slice(5)).toEqual([undefined, undefined, undefined]);
  });

  test("send a caller's own key on every attempt of its write, and mint one only where it gives none", async () => {
    const { fetchImpl, sent } = scripted([
      new TypeError("fetch failed"),
      refusal(503, "UNAVAILABLE", "dispatch is restarting"),
      json(routeAnswer("POST /api/v1/projects/{key}/artifacts", { artifact: { id: "doc-1" } })),
      json(routeAnswer("POST /api/v1/artifacts/{id}/edits", { applied: 1 })),
      json(posted),
    ]);
    const dispatch = client(fetchImpl, pacing().retry);
    const create = "caller-doc.3f7a91";
    const append = "caller-rec.0c5e22";

    await dispatch.projectArtifact(
      "DSP",
      { name: "decisions-sess-1.md", content: "# Decisions", actor },
      create
    );
    await dispatch.docEdit(
      "doc-1",
      { ops: [{ op: "insert", markdown: "```json\n{}\n```", after: "end" }], actor },
      append
    );
    await dispatch.comment("DSP-1", comment);

    const keys = sent.map((request): string | undefined => request.headers["Idempotency-Key"]);
    expect(keys.slice(0, 4)).toEqual([create, create, create, append]);
    expect(keys[4]).toMatch(IDEMPOTENCY_KEY_PATTERN);
    expect(keys[4]).not.toBe(create);
  });

  test("ask again under the same key through a transport failure, a 5xx, a 429 and 409 KEY_IN_FLIGHT, answering the first definitive answer", async () => {
    const { fetchImpl, sent } = scripted([
      new TypeError("fetch failed"),
      page(502, "Bad Gateway"),
      page(429, "Too Many Requests"),
      keyInFlight(),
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
    expect(pauses).toEqual([1_000, 2_000, 4_000, 3_000]);
  });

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

  test("stops after one ambiguous refusal and preserves the answering status and code", async () => {
    for (const [answer, code] of [
      [refusal(422, "KEY_REUSED", "this key was used for another request"), "KEY_REUSED"],
      [refusal(409, "ISSUE_CLAIMED", "session-2 holds DSP-1"), "ISSUE_CLAIMED"],
      [refusal(400, "INVALID_COMMENT", "body must not be blank"), "INVALID_COMMENT"],
      [refusal(404, "ISSUE_NOT_FOUND", "no such issue"), "ISSUE_NOT_FOUND"],
      [page(404, "Not Found"), "HTTP_404"],
    ] as const) {
      const { fetchImpl, sent } = scripted([answer]);
      const { retry, pauses } = pacing();

      const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ status: answer.status, code });
      expect(error.message).toContain("read the write back");
      expect(sent).toHaveLength(1);
      expect(pauses).toEqual([]);
    }
  });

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

  test("a keyed 409 after a retry keeps its code and ambiguity candidates with an unknown outcome", async () => {
    const candidates = [{ from: 1, to: 2, context: "same" }];
    const { fetchImpl, sent } = scripted([
      page(502, "Bad Gateway"),
      json({ error: "quote is ambiguous", code: "TARGET_AMBIGUOUS", candidates }, 409),
    ]);

    const error = await failure(
      client(fetchImpl, pacing().retry).docEdit("artifact-1", {
        ops: [{ op: "delete", find: "same" }],
        actor,
      })
    );
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({
      code: "TARGET_AMBIGUOUS",
      status: 409,
      last: { candidates, message: "quote is ambiguous" },
    });
    expect(sent).toHaveLength(2);
    expect(sent[0]?.headers["Idempotency-Key"]).toBeTruthy();
    expect(sent[1]?.headers["Idempotency-Key"]).toBe(sent[0]?.headers["Idempotency-Key"]);
  });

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
    expect(error).toMatchObject({ last: { status: 502, code: "HTTP_502", fromDispatch: false } });
  });

  test.each([
    ["un-echoed", false],
    ["echoed", true],
  ] as const)(
    "a silence cut then an %s broker refusal retains the uncertain outcome",
    async (_, echoes) => {
      const { retry, stall } = stalling();
      const unavailable = () =>
        refusal(
          503,
          "BROKER_UNAVAILABLE",
          "the secrets broker cannot be reached; try again in a minute"
        );
      const { fetchImpl, sent } = scripted(
        [stall, ...Array.from({ length: 100 }, unavailable)],
        echoes ? {} : { namesNoKey: true }
      );

      const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

      expect(sent).toHaveLength(2);
      expect(sent[1]?.headers["Idempotency-Key"]).toBe(sent[0]?.headers["Idempotency-Key"]);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).key).toBe(
        sent[0]?.headers["Idempotency-Key"] as string
      );
      expect((error as DispatchWriteUnsettledError).last).toEqual(
        expect.objectContaining({ code: "BROKER_UNAVAILABLE", status: 503 })
      );
    }
  );

  test.each(["OVERLOADED", "RATE_LIMITED"])(
    "honor Retry-After on a 429 %s without starting past 30 s",
    async (code) => {
      const { fetchImpl, sent } = scripted([
        refusal(429, code, "slow down", { "Retry-After": "5" }),
        page(503, "Service Unavailable"),
        refusal(429, code, "slow down", { "Retry-After": "40" }),
      ]);
      const { retry, pauses } = pacing();

      const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

      expect(pauses).toEqual([5_000, 2_000]);
      expect(sent).toHaveLength(3);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toMatchObject({
        code,
        status: 429,
      });
    }
  );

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

  test.each([
    ["HTML 502", () => page(502, "Bad Gateway"), "BROKER_TOKEN_RATE_LIMITED"],
    ["uncoded JSON 429", () => Response.json({ error: "slow down" }, { status: 429 }), "HTTP_429"],
  ] as const)(
    "preserve the possible effect after %s and then a typed broker limiter",
    async (_, firstAnswer, code) => {
      const attempts = scripted([
        firstAnswer,
        ...Array.from({ length: 4 }, () =>
          refusal(429, "BROKER_TOKEN_RATE_LIMITED", "the broker limited the token check")
        ),
      ]);
      const landed = await failure(
        client(attempts.fetchImpl, pacing().retry).comment("DSP-1", comment)
      );

      expect(landed).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(landed).not.toBeInstanceOf(DispatchServiceError);
      expect(landed).toMatchObject({ attempts: 2 });
      const keys = attempts.sent.map(({ headers }) => headers["Idempotency-Key"]);
      expect(keys).toHaveLength(2);
      expect(keys[0]).toBeTruthy();
      expect(new Set(keys).size).toBe(1);
      expect((landed as DispatchWriteUnsettledError).key).toBe(keys[0]);
      expect((landed as DispatchWriteUnsettledError).last).toMatchObject({
        code,
        status: 429,
      });
    }
  );

  test("a keyed write retried after plain gateway 429s keeps its key and uncertain outcome", async () => {
    const { fetchImpl, sent } = scripted(
      Array.from({ length: 5 }, () => page(429, "Too Many Requests"))
    );

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(5);
    const keys = sent.map(({ headers }) => headers["Idempotency-Key"]);
    expect(keys[0]).toBeTruthy();
    expect(new Set(keys).size).toBe(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(keys[0]);
    expect((error as DispatchWriteUnsettledError).last).toMatchObject({
      status: 429,
      code: "HTTP_429",
    });
  });

  test("a broker rate-limit code keeps its diagnostic and leaves the write uncertain", async () => {
    const { fetchImpl, sent } = scripted(
      Array.from({ length: 5 }, () =>
        refusal(429, "BROKER_TOKEN_RATE_LIMITED", "the broker limited the token check")
      )
    );

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ last: { code: "BROKER_TOKEN_RATE_LIMITED", status: 429 } });
    expect(writeOutcomeUnknown(error)).toBe(true);
  });

  test("the deadline or the caller's cancellation ends a write's attempts", async () => {
    const deadline = new AbortController();
    const hung = scripted([
      (signal) => {
        const answer = hang(signal);
        deadline.abort(new DOMException("The operation timed out.", "TimeoutError"));
        return answer;
      },
    ]);
    const timeout = await failure(
      client(hung.fetchImpl, pacing().retry, deadline.signal).comment("DSP-1", comment)
    );
    expect(timeout).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((timeout as DispatchWriteUnsettledError).last.name).toBe("TimeoutError");
    expect(hung.sent).toHaveLength(1);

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
    expect(aborted).toMatchObject({ status: 502, code: "HTTP_502" });
    expect(controller.signal.reason).toMatchObject({ name: "AbortError" });
    expect(cancelled.sent).toHaveLength(1);

    const early = new AbortController();
    early.abort(new DOMException("The operation was aborted.", "AbortError"));
    const none = scripted([json(posted, 201)]);
    const stopped = await failure(
      client(none.fetchImpl, pacing().retry, early.signal).comment("DSP-1", comment)
    );
    expect(stopped.name).toBe("AbortError");
    expect(none.sent).toHaveLength(0);
  });

  test("the production pause waits out its time and stops when the signal aborts", async () => {
    jest.useFakeTimers();
    const { fetchImpl, sent } = scripted([page(502, "Bad Gateway"), json(posted, 201)]);
    let answered: unknown;
    const call = client(fetchImpl, { ...DISPATCH_WRITE_RETRY, pausesMs: [50], withinMs: 1_000 })
      .comment("DSP-1", comment)
      .then((value) => {
        answered = value;
      });

    await turn();
    jest.advanceTimersByTime(49);
    await turn();
    expect({ sent: sent.length, answered }).toEqual({ sent: 1, answered: undefined });
    jest.advanceTimersByTime(1);
    await turn();
    expect({ sent: sent.length, answered }).toEqual({ sent: 2, answered: posted });
    await call;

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
    expect(ended).toMatchObject({ status: 502, code: "HTTP_502" });
    expect(stalled.sent).toHaveLength(1);
    await stopped;
  });

  test("cut off an attempt silent for silenceMs and ask again under its key", async () => {
    jest.useFakeTimers();
    let firstAttempt: AbortSignal | null | undefined;
    const { fetchImpl, sent } = scripted([
      (signal) => {
        firstAttempt = signal;
        return hang(signal);
      },
      keyInFlight(),
      json(posted, 201, { "Idempotency-Replayed": "?1" }),
    ]);
    const { retry, pauses } = pacing();
    let answered: unknown;
    const call = client(fetchImpl, retry)
      .comment("DSP-1", comment)
      .then((value) => {
        answered = value;
      });

    await turn();
    jest.advanceTimersByTime(DISPATCH_WRITE_RETRY.silenceMs - 1);
    await turn();
    expect({ sent: sent.length, cut: firstAttempt?.aborted }).toEqual({ sent: 1, cut: false });
    jest.advanceTimersByTime(1);
    await turn();
    expect((firstAttempt?.reason as Error | undefined)?.name).toBe("WriteAttemptSilent");
    expect(answered).toEqual(posted);
    await call;

    expect(sent).toHaveLength(3);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
    expect(pauses).toEqual([1_000, 2_000]);
  });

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

  test("collect under its key a write Dispatch finishes 52 s after it began, past a silence cut", async () => {
    const { retry, pauses, clock, stall } = stalling();
    const finished = () => (clock() < 52_000 ? keyInFlight() : replayed());
    const { fetchImpl, sent } = scripted([stall, ...Array.from({ length: 20 }, () => finished)]);

    await expect(client(fetchImpl, retry).comment("DSP-1", comment)).resolves.toEqual(posted);

    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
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

  // If this test fails because it is brittle, delete it.
  test("a write whose every attempt is silent may or may not have taken effect", async () => {
    const { retry, stall, clock } = stalling();
    const asked: number[] = [];
    const silent = (signal: AbortSignal | null | undefined): Promise<Response> => {
      asked.push(clock());
      return stall(signal);
    };
    const { fetchImpl, sent } = scripted(Array.from({ length: 60 }, () => silent));

    const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
    expect(asked.at(-1)).toBeGreaterThan(DISPATCH_TOOL_DEADLINE_MS);
    expect(Math.max(...asked)).toBeLessThanOrEqual(DISPATCH_WRITE_RETRY.runWithinMs);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ key: sent[0]?.headers["Idempotency-Key"], running: undefined });
  });

  test("a write not known to be running starts no ask past the client's last-ask bound", async () => {
    const { retry, advance, clock } = pacing();
    const asked: number[] = [];
    const unavailable = () => {
      asked.push(clock());
      return refusal(503, "UNAVAILABLE", "the database is restarting");
    };
    const { fetchImpl } = scripted(Array.from({ length: 10 }, () => unavailable));
    const dispatch = client(fetchImpl, retry);
    advance(45_000);

    const error = await failure(dispatch.comment("DSP-1", comment));

    expect(asked.length).toBeGreaterThan(1);
    expect(Math.max(...asked)).toBeLessThanOrEqual(retry.inFlightWithinMs);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({
      running: undefined,
      last: expect.objectContaining({ code: "UNAVAILABLE" }),
    });
  });

  test.each([
    {
      bound: "the client's last-ask bound",
      answer: () => refusal(503, "UNAVAILABLE", "the database is restarting"),
      before: 45_000,
      lastAsk: DISPATCH_WRITE_RETRY.inFlightWithinMs,
    },
    {
      bound: "the run window's end",
      answer: keyInFlight,
      before: 0,
      lastAsk: DISPATCH_WRITE_RETRY.runWithinMs,
    },
  ])("a pause that ends past $bound starts no ask", async (row) => {
    const { retry, advance, clock } = pacing();
    const asked: number[] = [];
    const answer = () => {
      asked.push(clock());
      return row.answer();
    };
    const { fetchImpl } = scripted(Array.from({ length: 200 }, () => answer));
    const late: DispatchWriteRetry = {
      ...retry,
      pause: async (ms) => {
        advance(ms);
        if (clock() > row.lastAsk - 5_000) advance(5_000);
      },
    };
    const dispatch = client(fetchImpl, late);
    advance(row.before);

    await failure(dispatch.comment("DSP-1", comment));

    expect(clock()).toBeGreaterThan(row.lastAsk);
    expect(Math.max(...asked)).toBeLessThanOrEqual(row.lastAsk);
  });

  test("an upload Dispatch may still be running keeps the five-attempt schedule", async () => {
    const { retry, pauses, stall } = stalling();
    const { fetchImpl, sent } = scripted([
      stall,
      ...Array.from({ length: 20 }, () => keyInFlight()),
    ]);

    const error = await failure(
      client(fetchImpl, retry).artifact("DSP-1", {
        name: "build.tar",
        file: new Blob([new Uint8Array(1 << 20)]),
        actor,
      })
    );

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

  test.each([
    ["message", 403, "REPLY_FORBIDDEN", true],
    ["message", 404, "MESSAGE_NOT_FOUND", true],
    ["comment", 404, "COMMENT_NOT_FOUND", true],
    ["comment", 404, "MESSAGE_NOT_FOUND", false],
    ["message", 404, "COMMENT_NOT_FOUND", false],
    ["message", 403, "PROJECT_SCOPE", false],
    ["message", 404, "REPLY_FORBIDDEN", false],
  ] as const)(
    "a %s callback with HTTP %d %s reports whether it can stop",
    async (resource, status, code, terminalReply) => {
      const { fetchImpl, sent } = scripted(
        [refusal(status, code, "this delivery cannot be answered")],
        {
          namesNoKey: true,
        }
      );
      const id = "a368bd92-52d1-453d-ae95-5eeb3d522171";
      const input = { actor: { kind: "session", id: "ses_writer" }, attempt: 1, body: "The reply" };
      const error = await failure(
        client(fetchImpl, pacing().retry).deliveryReply(resource, id, input)
      );

      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ status, code, terminalReply });
      expect(sent).toHaveLength(1);
      expect(sent[0]).toMatchObject({
        method: "POST",
        url: `http://dispatch.test/api/v1/${resource}s/${id}/reply`,
        body: JSON.stringify(input),
      });
      expect(sent[0]?.headers["Idempotency-Key"]).toMatch(IDEMPOTENCY_KEY_PATTERN);
    }
  );

  test("a declined message callback after a quota answer stops with the first status and code", async () => {
    const id = "a368bd92-52d1-453d-ae95-5eeb3d522171";
    const input = { actor: { kind: "session", id: "ses_writer" }, attempt: 1, body: "The reply" };
    const { fetchImpl, sent } = scripted([
      refusal(429, "FIRST_QUOTA", "check the original write"),
      refusal(403, "REPLY_FORBIDDEN", "this session cannot answer"),
    ]);
    const { retry, pauses } = pacing();
    const error = await failure(client(fetchImpl, retry).deliveryReply("message", id, input));

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ status: 429, code: "FIRST_QUOTA", terminalReply: true });
    expect(pauses).toEqual([1_000]);
    expect(sent).toHaveLength(2);
    expect(sent[0]?.headers["Idempotency-Key"]).toMatch(IDEMPOTENCY_KEY_PATTERN);
    expect(sent[1]).toEqual(sent[0]);
  });

  test("a write whose retained answer is gone stops unconfirmed", async () => {
    for (const [answer, code, status] of [
      [
        json({ code: IDEMPOTENCY_ANSWER_NOT_KEPT, error: "not kept" }, 201, {
          "Idempotency-Replayed": "?1",
        }),
        IDEMPOTENCY_ANSWER_NOT_KEPT,
        201,
      ],
      [
        refusal(409, IDEMPOTENCY_KEY_COMMITTED, "the write landed and its answer was lost"),
        IDEMPOTENCY_KEY_COMMITTED,
        409,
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
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).not.toBeInstanceOf(DispatchServiceError);
      expect(error).toEqual(expect.objectContaining({ code, status, terminalReply: true }));
    }
  });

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
    }
  });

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

  const goingOn = [
    [
      "TradeRetryingError",
      () => new TradeRetryingError("the secrets broker answered 503 temporarily_unavailable"),
    ],
    [
      "TradeUnansweredError",
      () =>
        new TradeUnansweredError(
          "the trade of this machine's pool identity has had no answer yet: this machine has received no response headers since its runtime began reading the body of its request to the secrets broker 1.0 s ago"
        ),
    ],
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

  const switching = () => {
    let login = "person-a";
    let renewed = false;
    const token = () => `${login}-token${renewed ? "-renewed" : ""}`;
    let presented = 0;
    const byHeaders = new WeakMap<object, string>();
    const credential: RequestCredential = {
      scheme: "DPoP",
      headers: () => {
        presented += 1;
        const headers = { Authorization: `DPoP ${token()}`, DPoP: "proof" };
        byHeaders.set(headers, login);
        return headers;
      },
      identity: (presentedHeaders) => byHeaders.get(presentedHeaders),
      secret: token,
    };
    return {
      credential,
      switchTo: (next: string) => {
        login = next;
      },
      renew: () => {
        renewed = true;
      },
      presentations: () => presented,
    };
  };

  test.each([
    ["Bun 1.4", refused, "ECONNREFUSED"],
    ["Bun 1.3", refusedBun13, "ConnectionRefused"],
    ["Bun 1.3, a name that does not resolve", unresolvedBun13(), "FailedToOpenSocket"],
  ] as const)(
    "a refused connection reported by a fetch override (%s) preserves uncertainty and its diagnostic",
    async (_, refusal, code) => {
      const { fetchImpl, sent } = scripted(Array.from({ length: 5 }, () => refusal()));

      const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

      expect(sent).toHaveLength(5);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({
        status: undefined,
        last: { reachedNothing: false, failure: code },
      });
      expect(error.message).toContain("read the write back");
    }
  );

  test.each([
    ["Bun 1.4", reset],
    ["Bun 1.3", resetBun13],
  ] as const)(
    "a connection reset on every attempt (%s) leaves the write unsettled",
    async (_, drop) => {
      const { fetchImpl, sent } = scripted(Array.from({ length: 5 }, () => drop()));

      const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

      expect(sent).toHaveLength(5);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(DispatchUnreachableError);
    }
  );

  test("an unkeyed PUT that fails in transport, even refused, at its deadline or with Dispatch's 5xx is unsettled", async () => {
    const follow = (fetchImpl: typeof fetch, signal?: AbortSignal) =>
      failure(client(fetchImpl, pacing().retry, signal).followAsk("ask-1", "session-1", actor));
    const put = "PUT http://dispatch.test/api/v1/asks/ask-1/followers/session-1";

    const dropped = scripted([new TypeError("fetch failed")]);
    const transport = await follow(dropped.fetchImpl);
    expect(transport).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((transport as DispatchWriteUnsettledError).key).toBeUndefined();
    expect(dropped.sent.map((request) => `${request.method} ${request.url}`)).toEqual([put]);

    const refusedAgain = await follow(scripted([refused()]).fetchImpl);
    expect(refusedAgain).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((refusedAgain as DispatchWriteUnsettledError).last).toBeInstanceOf(
      DispatchUnreachableError
    );

    const tunnelRefused = Object.assign(
      new Error("Proxy refused to open a tunnel: 407 Proxy Authentication Required"),
      { code: "ERR_PROXY_TUNNEL" }
    );
    const viaOverride = scripted([tunnelRefused]);
    const tunnel = await follow(viaOverride.fetchImpl);
    expect(tunnel).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(tunnel).toMatchObject({
      attempts: 1,
      status: undefined,
      last: { failure: "ERR_PROXY_TUNNEL", reachedNothing: false },
    });
    expect(viaOverride.sent.map((request) => `${request.method} ${request.url}`)).toEqual([put]);
    const said = (tunnel as Error).message;
    expect(said).toContain(put);
    expect(said).toContain("ERR_PROXY_TUNNEL");
    expect(said).toMatch(/\bcheck\b.*\bbefore retrying\b/i);
    expect(said).not.toContain("nothing was sent");
    const unchecked = await follow(
      scripted([refusal(503, "BROKER_UNAVAILABLE", "the secrets broker cannot be reached")])
        .fetchImpl
    );
    expect(unchecked).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((unchecked as DispatchWriteUnsettledError).last).toEqual(
      expect.objectContaining({ code: "BROKER_UNAVAILABLE", status: 503 })
    );

    const bound = new AbortController();
    const hung = scripted([
      (signal) => {
        const answer = hang(signal);
        bound.abort(new DOMException("The operation timed out.", "TimeoutError"));
        return answer;
      },
    ]);
    const deadline = await follow(hung.fetchImpl, bound.signal);
    expect(deadline).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((deadline as DispatchWriteUnsettledError).last.name).toBe("TimeoutError");

    const failed = scripted([refusal(500, "INTERNAL", "internal server error")]);
    const internal = await follow(failed.fetchImpl);
    expect(internal).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((internal as DispatchWriteUnsettledError).last).toMatchObject({
      code: "INTERNAL",
      status: 500,
    });
    expect(failed.sent).toHaveLength(1);

    const gateway = await follow(scripted([page(502, "Bad Gateway")]).fetchImpl);
    expect(gateway).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(gateway).toMatchObject({ status: 502, code: "HTTP_502", last: { fromDispatch: false } });
    const refusedAsk = await follow(
      scripted([refusal(409, "ASK_RESOLVED", "the ask is resolved")]).fetchImpl
    );
    expect(refusedAsk).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((refusedAsk as DispatchWriteUnsettledError).last).toMatchObject({
      code: "ASK_RESOLVED",
      status: 409,
    });

    const controller = new AbortController();
    const cancelled = scripted([
      (signal) => {
        const answer = hang(signal);
        controller.abort(new DOMException("The operation was aborted.", "AbortError"));
        return answer;
      },
    ]);
    const interrupted = await follow(cancelled.fetchImpl, controller.signal);
    expect(interrupted).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(interrupted).toMatchObject({ status: undefined, last: { name: "AbortError" } });
    expect(cancelled.sent.map((request) => `${request.method} ${request.url}`)).toEqual([put]);

    const unread = scripted([new TypeError("fetch failed"), new TypeError("fetch failed")]);
    const read = await failure(client(unread.fetchImpl, pacing().retry).getAsk("ask-1"));
    expect(read).toBeInstanceOf(DispatchUnreachableError);
  });

  test.each([
    ["reset", reset],
    ["refused", refused],
  ] as const)(
    "a credential failure after an overridden %s leaves the prior attempt uncertain",
    async (_, first) => {
      const { fetchImpl, sent } = scripted([first()]);
      const error = await failure(
        new DispatchClient("http://dispatch.test", failingAfterFirst(), fetchImpl, {
          writeRetry: pacing().retry,
        }).comment("DSP-1", comment)
      );
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(TradeRetryingError);
      expect(sent).toHaveLength(1);
    }
  );

  test.each([
    ["reset", reset],
    ["refused", refused],
  ] as const)(
    "a credential deadline after an overridden %s leaves the prior attempt uncertain",
    async (_, first) => {
      const { fetchImpl, sent } = scripted([first()]);
      const error = await failure(
        new DispatchClient("http://dispatch.test", waitingAfterFirst(), fetchImpl, {
          writeRetry: pacing().retry,
          deadlineMs: 300,
        }).comment("DSP-1", comment)
      );
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as DispatchWriteUnsettledError).last.name).toBe("TimeoutError");
      expect(sent).toHaveLength(1);
    }
  );

  test("a transport failure after a silent attempt leaves the write unsettled", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted([
      stall,
      ...Array.from({ length: 100 }, () => new TypeError("fetch failed")),
    ]);

    const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

    expect(sent.length).toBeGreaterThan(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(DispatchUnreachableError);
  });

  test("a credential that fails after a silent attempt leaves the write unsettled, naming the credential", async () => {
    const { retry, stall } = stalling();
    const { fetchImpl, sent } = scripted([stall, replayed()]);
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
  });

  test("a transport failure after a 5xx that may have reached Dispatch leaves the write unsettled", async () => {
    const { fetchImpl, sent } = scripted([
      page(502, "Bad Gateway"),
      ...Array.from({ length: 4 }, () => new TypeError("fetch failed")),
    ]);

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(5);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).last).toBeInstanceOf(DispatchUnreachableError);
  });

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
  });

  test("a failed refresh of a keyed edit carries the earlier 401 with the uncertain outcome", async () => {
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
      }).docEdit("artifact-1", { ops: [{ op: "delete", find: "same" }], actor })
    );

    expect(sent).toHaveLength(2);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(stale).toBe(true);
    expect(sent[1]?.headers["Idempotency-Key"]).toBe(sent[0]?.headers["Idempotency-Key"]);
    expect(error).toMatchObject({ status: 401, code: "BROKER_TOKEN_NOT_ACTIVE" });
  });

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
    }
  );

  test("a replayed handler 403 keeps an earlier silent write unsettled", async () => {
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
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ status: 403, code: "ACTOR_SESSION_MISMATCH" });
    expect(sent[1]?.headers["Idempotency-Key"]).toBe(sent[0]?.headers["Idempotency-Key"]);
    expect(error.message).toContain("read the write back");
  });

  test("a second dead-token answer after a silent keyed edit ends unknown with the same key", async () => {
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
      }).docEdit("artifact-1", { ops: [{ op: "delete", find: "same" }], actor })
    );

    expect(stale).toBe(1);
    expect(sent).toHaveLength(3);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ status: 401, code: "BROKER_TOKEN_NOT_ACTIVE" });
    expect((error as DispatchWriteUnsettledError).key).toBe(
      sent[0]?.headers["Idempotency-Key"] as string
    );
  });

  test.each(unjudged)(
    "%s on the first attempt leaves the outcome unknown",
    async (_, answer, status) => {
      const { fetchImpl, sent } = scripted([answer()], { namesNoKey: true });

      const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

      expect(sent).toHaveLength(1);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject({ status });
      expect(error.message).toContain("read the write back");
    }
  );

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
        sleep: (_ms, signal) => hang<void>(signal),
      }).comment("DSP-1", comment)
    );

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toEqual(expect.objectContaining({ running: { told: false } }));
  });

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
    "a 201 whose body the %s interrupts leaves the write unsettled, carrying its status and key",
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
      expect(error).toMatchObject({ status: 201, code: "ANSWER_INVALID" });
      expect(controller.signal.reason).toBe(reason);
    }
  );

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

  test("a 201 whose body breaks off is asked again under its key, and the replay settles it", async () => {
    const { fetchImpl, sent } = scripted([partBody("broken"), replayed()]);

    await expect(client(fetchImpl, pacing().retry).comment("DSP-1", comment)).resolves.toEqual(
      posted
    );

    expect(sent).toHaveLength(2);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
  });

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

  // If this test fails because it is brittle, delete it.
  test("a credential that keeps failing with TradeRetryingError ends the write with it once its pacing is spent", async () => {
    const [, make] = goingOn[0];
    const { credential, writes } = failing(make);
    const { retry, pauses } = pacing({ ...DISPATCH_WRITE_RETRY, pausesMs: [17, 41] });
    const { fetchImpl, sent } = scripted([]);

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: retry,
      }).comment("DSP-1", comment)
    );

    expect(error).toBeInstanceOf(TradeRetryingError);
    expect(sent).toHaveLength(0);
    expect(writes()).toHaveLength(3);
    expect(pauses).toEqual([17, 41]);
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

  // If this test fails because it is brittle, delete it.
  test("a 201 whose body is never the JSON it says ends unsettled with its key once the asking is spent", async () => {
    const cut = () =>
      new Response(JSON.stringify(posted).slice(0, 11), {
        status: 201,
        headers: { "Content-Type": "application/json" },
      });
    const { fetchImpl, sent } = scripted([cut, cut, cut, cut]);

    const { retry, pauses } = pacing({ ...DISPATCH_WRITE_RETRY, pausesMs: [23, 37] });
    const error = await failure(client(fetchImpl, retry).comment("DSP-1", comment));

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(
      sent[0]?.headers["Idempotency-Key"] as string
    );
    expect(sent).toHaveLength(3);
    expect(pauses).toEqual([23, 37]);
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
  });

  test.each([204, 205])(
    "a %i the keyed layer answers settles a write that stores no row",
    async (status) => {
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

  test.each([204, 205])(
    "a %i cannot confirm a write that requires a receipt body",
    async (status) => {
      const { fetchImpl, sent } = scripted([new Response(null, { status })], {
        judged: () => true,
      });

      const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toEqual(expect.objectContaining({ code: "ANSWER_INVALID", status }));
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
      for (const options of [{ judged: () => true }, { namesNoKey: true }] as const) {
        const { fetchImpl, sent } = scripted([answer()], options);

        const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

        expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
        expect((error as DispatchWriteUnsettledError).key).toBe(
          sent[0]?.headers["Idempotency-Key"] as string
        );
        expect(sent).toHaveLength(1);
      }
    }
  );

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
  });

  test("an override's refused connection cannot unpin the original caller", async () => {
    const { credential, switchTo, presentations } = switching();
    const { fetchImpl, sent } = scripted([
      () => {
        switchTo("person-b");
        throw refused();
      },
      json(posted, 201),
    ]);

    const error = await failure(
      new DispatchClient("http://dispatch.test", credential, fetchImpl, {
        writeRetry: pacing().retry,
      }).comment("DSP-1", comment)
    );

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ attempts: 1, status: undefined });
    expect(presentations()).toBe(2);
    expect(sent.map((request) => request.headers.Authorization)).toEqual(["DPoP person-a-token"]);
  });

  test("a new credential with the same resolved caller can collect the result under its original key", async () => {
    const { credential, renew } = switching();
    const { fetchImpl, sent } = scripted([
      () => {
        renew();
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
      "DPoP person-a-token-renewed",
      "DPoP person-a-token-renewed",
    ]);
    expect(sent[0]?.headers["Idempotency-Key"]).toBeTruthy();
    expect(new Set(sent.map((request) => request.headers["Idempotency-Key"])).size).toBe(1);
  });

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

  test("a 2xx without the key leaves the write unsettled even while no answer of the call carried the key", async () => {
    const { fetchImpl, sent } = scripted([json(posted, 201)], { namesNoKey: true });

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(sent).toHaveLength(1);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as DispatchWriteUnsettledError).key).toBe(
      sent[0]?.headers["Idempotency-Key"] as string
    );
  });

  test.each([
    {
      name: "without the key leaves the write unsettled",
      echoes: false,
      outcome: (key: string) => ({
        error: expect.objectContaining({
          name: "DispatchWriteUnsettledError",
          key,
          status: 201,
          code: "ANSWER_INVALID",
          message: expect.stringContaining("read the write back"),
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

  test("an ambiguous redirect names the origin without showing its path or credential", async () => {
    const { fetchImpl } = scripted([
      new Response("moved", {
        status: 301,
        statusText: "Moved Permanently",
        headers: { Location: "https://user:secret@elsewhere.test:8443/api/v1/x?token=abc" },
      }),
    ]);

    const error = await failure(client(fetchImpl, pacing().retry).comment("DSP-1", comment));

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ status: 301, code: "HTTP_301" });
    expect(error.message).toContain("https://elsewhere.test:8443");
    expect(error.message).not.toContain("secret");
    expect(error.message).not.toContain("token=abc");
  });
});

describe("DispatchClient's writes under contention", () => {
  const queueError = "the document edit queue is full";
  const BUSY = "EDIT_QUEUE_FULL";
  const START_BOUND_MS = 48_000;
  const edited = routeAnswer("POST /api/v1/artifacts/{id}/edits", { applied: 1 });
  const edit = (dispatch: DispatchClient) =>
    dispatch.docEdit("artifact-1", {
      ops: [{ op: "delete", find: "same" }],
      precondition: { document: "sha256:base" },
      actor,
    });

  function heldIssue(options: {
    readonly heldMs: number;
    readonly waitMs: number;
    readonly codes?: readonly string[];
    readonly readMs?: number;
  }) {
    const { heldMs, waitMs, codes = [], readMs = 0 } = options;
    const { retry, pauses, advance, clock } = pacing();
    const startedAt: number[] = [];
    const keys: (string | null)[] = [];
    const stored: (string | null)[] = [];
    const answer = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      if ((init?.method ?? "GET") === "GET") {
        advance(readMs);
        return json({ key: "DSP-1" });
      }
      const key = new Headers(init?.headers).get("Idempotency-Key");
      const attempt = startedAt.push(clock()) - 1;
      keys.push(key);
      const freeAfterMs = Math.max(0, heldMs - clock());
      if (freeAfterMs <= waitMs) {
        advance(freeAfterMs);
        stored.push(key);
        const path = new URL(String(input)).pathname;
        return json(
          path.endsWith("/edits") ? edited : path.endsWith("/artifacts") ? uploaded : posted,
          201
        );
      }
      advance(waitMs);
      const code = codes[Math.min(attempt, codes.length - 1)] ?? BUSY;
      return refusal(code === BUSY ? 429 : 503, code, queueError, {
        "Retry-After": String((attempt % 3) + 1),
      });
    };
    const dispatch = client(keyedLayer(answer) as typeof fetch, retry);
    return { dispatch, pauses, clock, startedAt, keys, stored };
  }

  function expectUncertain(error: Error): void {
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ last: { code: BUSY, status: 429 } });
    expect(writeOutcomeUnknown(error)).toBe(true);
  }

  test("a conditional document edit that waits 10 s per attempt is stored once when a hold of 45 s ends", async () => {
    const { dispatch, clock, startedAt, keys, stored } = heldIssue({
      heldMs: 45_000,
      waitMs: 10_000,
    });

    await expect(edit(dispatch)).resolves.toMatchObject({ applied: 1 });

    expect(startedAt).toEqual([0, 11_000, 23_000, 37_000]);
    expect(clock()).toBe(45_000);
    expect(keys[0]).toMatch(IDEMPOTENCY_KEY_PATTERN);
    expect(new Set(keys).size).toBe(1);
    expect(stored).toEqual([keys[0] as string]);
  });

  test.each([
    { answered: "after 10 s", waitMs: 10_000, readMs: 0, starts: [0, 11, 23, 37] },
    { answered: "at once", waitMs: 0, readMs: 0, starts: [0, 1, 3, 7, 15, 23, 31, 39, 47] },
    { answered: "after 10 s", waitMs: 10_000, readMs: 20_000, starts: [20, 31, 43] },
    { answered: "at once", waitMs: 0, readMs: 20_000, starts: [20, 21, 23, 27, 35, 43] },
  ])(
    "a document edit's hold that never ends, answered $answered, after $readMs ms of an earlier request, stays uncertain",
    async ({ waitMs, readMs, starts }) => {
      const { dispatch, clock, startedAt, keys, stored } = heldIssue({
        heldMs: Number.POSITIVE_INFINITY,
        waitMs,
        readMs,
      });
      if (readMs > 0) await dispatch.getIssue("DSP-1");

      const error = await failure(edit(dispatch));

      expect(startedAt).toEqual(starts.map((seconds) => seconds * 1_000));
      expect(startedAt.at(-1)).toBeLessThanOrEqual(START_BOUND_MS);
      expect(clock()).toBeLessThan(DISPATCH_TOOL_DEADLINE_MS);
      expect(new Set(keys).size).toBe(1);
      expect(stored).toEqual([]);
      expectUncertain(error);
    }
  );

  test("an upload of a megabyte retries on the ordinary schedule", async () => {
    const { dispatch, startedAt, keys, stored } = heldIssue({ heldMs: 15_000, waitMs: 0 });

    await expect(
      dispatch.artifact("DSP-1", {
        name: "build.tar",
        file: new Blob([new Uint8Array(1 << 20)]),
        actor,
      })
    ).resolves.toMatchObject(uploaded);

    expect(startedAt).toEqual([0, 1_000, 3_000, 7_000, 15_000]);
    expect(new Set(keys).size).toBe(1);
    expect(stored).toHaveLength(1);
  });

  test.each([
    { first: "DATABASE_BUSY", waitMs: 0, pauses: [1_000, 2_000, 4_000, 8_000] },
    { first: BUSY, waitMs: 0, pauses: [1_000, 2_000, 4_000, 8_000] },
    { first: "DATABASE_BUSY", waitMs: 10_000, pauses: [1_000, 2_000] },
    { first: BUSY, waitMs: 10_000, pauses: [1_000, 2_000] },
  ])(
    "DATABASE_BUSY after a first $first, each answered in $waitMs ms, keeps the listed pauses and the 30 s bound",
    async ({ first, waitMs, pauses: listed }) => {
      const { dispatch, pauses, startedAt } = heldIssue({
        heldMs: Number.POSITIVE_INFINITY,
        waitMs,
        codes: [first, "DATABASE_BUSY"],
      });

      const error = await failure(dispatch.comment("DSP-1", comment));

      expect(pauses).toEqual([...listed]);
      expect(startedAt.at(-1)).toBeLessThanOrEqual(30_000);
      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect(error).toMatchObject(
        first === BUSY ? { code: BUSY, status: 429 } : { code: "DATABASE_BUSY", status: 503 }
      );
    }
  );

  test("the one-attempt retry profile leaves a real comment uncertain on ordinary 429", async () => {
    const { fetchImpl, sent } = scripted([refusal(429, BUSY, queueError)]);

    const error = await failure(
      new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl,
        askOnceWithinDryRun()
      ).comment("DSP-1", comment)
    );

    expect(sent).toHaveLength(1);
    expectUncertain(error);
  });

  test("a result dry run reports a refusal without an uncertain write", async () => {
    const { fetchImpl, sent } = scripted([refusal(429, "EDIT_QUEUE_FULL", "fixture limit")]);
    const dispatch = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      askOnceWithinDryRun()
    );

    const error = await failure(
      dispatch.dryRunResult("DSP-1", {
        actor,
        check: "k1",
        role: "implementer",
        verdict: "pass",
        commit: "1111111111111111111111111111111111111111",
      })
    );

    expect(sent.map(({ method, url }) => [method, url])).toEqual([
      ["POST", "http://dispatch.test/api/v1/issues/DSP-1/results/dry-run"],
    ]);
    expect(error).toBeInstanceOf(DispatchServiceError);
    expect(error).toMatchObject({ status: 429, code: "EDIT_QUEUE_FULL" });
    expect(writeOutcomeUnknown(error)).toBe(false);
  });
});

describe("a DispatchClient write as one call", () => {
  const result = { commit: "0".repeat(40), check: "p-1", verdict: "pass" } as const;
  const noRoute = () =>
    refusal(404, "NOT_FOUND", "no route for POST /api/v1/projects/ACME/results", {
      hint: "GET /api/v1 lists every route",
    });
  const keysOf = (sent: readonly Sent[]) =>
    new Set(sent.map((request) => request.headers["Idempotency-Key"]));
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

  test("a 502 and an echoed result refusal leave the result unconfirmed", async () => {
    const { fetchImpl, sent } = scripted([
      page(502, "Bad Gateway"),
      refusal(409, "CHECK_NOT_THIS_JOBS", "check p-1 names another job"),
    ]);
    const error = await failure(
      make(fetchImpl, pacing().retry).recordSpecCheckResult("ACME", result)
    );
    expect({
      code: error instanceof DispatchWriteUnsettledError ? error.code : error.name,
      unknown: writeOutcomeUnknown(error),
      keys: keysOf(sent).size,
    }).toEqual({ code: "CHECK_NOT_THIS_JOBS", unknown: true, keys: 1 });
  });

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

  test("a 502 and an echoed 422 KEY_REUSED leave the result unconfirmed under one key", async () => {
    const { fetchImpl, sent } = scripted([
      page(502, "Bad Gateway"),
      refusal(422, IDEMPOTENCY_KEY_REUSED, "this key was sent with another request"),
    ]);
    const error = await failure(
      make(fetchImpl, pacing().retry).recordSpecCheckResult("ACME", result)
    );
    expect({
      code: error instanceof DispatchWriteUnsettledError ? error.code : error.name,
      unknown: writeOutcomeUnknown(error),
      posts: sent.length,
      keys: keysOf(sent).size,
    }).toEqual({ code: IDEMPOTENCY_KEY_REUSED, unknown: true, posts: 2, keys: 1 });
  });

  test("both an echoed and an unechoed 401 leave the result unconfirmed", async () => {
    const outcome = async (echo: boolean) => {
      const { fetchImpl } = scripted(
        [refusal(401, "UNAUTHENTICATED", "the session lapsed in the write")],
        echo ? {} : { judged: beforeTheLayer }
      );
      const error = await failure(
        make(fetchImpl, pacing().retry).recordSpecCheckResult("ACME", result)
      );
      return error instanceof DispatchWriteUnsettledError ? error.code : error.name;
    };
    expect({ echoed: await outcome(true), unechoed: await outcome(false) }).toEqual({
      echoed: "UNAUTHENTICATED",
      unechoed: "UNAUTHENTICATED",
    });
  });

  test("a deadline before the retry sends no second request and preserves uncertainty", async () => {
    const deadline = new AbortController();
    const { fetchImpl, sent } = scripted([
      refusal(429, "OVERLOADED", "too many writes", { "Retry-After": "1" }),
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
      unknown: writeOutcomeUnknown(error),
      unsettled: error instanceof DispatchWriteUnsettledError,
      posts: sent.length,
    }).toEqual({ unknown: true, unsettled: true, posts: 1 });
  });

  test("a token-check 503 leaves a result unconfirmed without an inner retry", async () => {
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
      code: error instanceof DispatchWriteUnsettledError ? error.code : error.name,
      unknown: writeOutcomeUnknown(error),
      posts: sent.length,
    }).toEqual({ code: "BROKER_UNAVAILABLE", unknown: true, posts: 1 });
  });

  test("a credential failure before retry keeps the preceding 429 uncertain", async () => {
    const { fetchImpl, sent } = scripted([
      refusal(429, "OVERLOADED", "too many writes", { "Retry-After": "1" }),
    ]);
    const { credential } = counted((presentation) => presentation > 1);
    const error = await failure(
      make(fetchImpl, pacing().retry, { credential }).recordSpecCheckResult("ACME", result)
    );
    expect({
      unknown: writeOutcomeUnknown(error),
      posts: sent.length,
    }).toEqual({ unknown: true, posts: 1 });
  });
});

type Intake = "full" | "stall" | { readonly pauses: number };

interface Taken {
  readonly key: string | undefined;
  readonly length: number;
  received: number;
  pauses: number;
  readonly attempt: string | undefined;
  answered: boolean;
}

const ATTEMPT_HEADER = "x-test-attempt";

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

const WINDOW = 1 << 20;

async function socketDispatch(intakes: readonly Intake[]) {
  const writes: Taken[] = [];
  const paused: (() => void)[] = [];
  const waiting = new Set<() => void>();
  const sockets = new Set<Socket>();
  const server = createServer((socket) => {
    sockets.add(socket);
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
        if (taken.received > 0) socket.pause();
        return;
      }
      if (taken.received >= taken.length) {
        taken.answered = true;
        answerOn(socket, 201, uploaded, taken.key);
      } else if (typeof intake === "object") {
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

  async function took(attempt: string, bytes: number, signal: AbortSignal) {
    while ((writes.find((write) => write.attempt === attempt)?.received ?? 0) < bytes) {
      signal.throwIfAborted();
      const { promise, resolve: settle } = Promise.withResolvers<void>();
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
      if (!(body instanceof ReadableStream)) return fetch(input, init);
      const attempt = String(attempts++);
      const headers = new Headers(init?.headers);
      headers.set(ATTEMPT_HEADER, attempt);
      const reader = (body as ReadableStream<Uint8Array>).getReader();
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

interface HeldCut {
  readonly ms: number;
  readonly fire: () => void;
  disarmed: boolean;
}

interface HeldCuts {
  readonly cuts: readonly HeldCut[];
  readonly armSilence: NonNullable<DispatchWriteRetry["armSilence"]>;
}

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

function bufferedDispatch(options: {
  readonly readMs: number;
  readonly stopAt?: number;
  readonly ask: "report" | "duplicate" | "404" | "fail" | "hang";
  readonly receiptContentType?: string | null;
}) {
  interface Attempt {
    readonly key: string | undefined;
    readonly length: number;
    readonly started: number;
    readonly lastByteAt: number;
    cutAt?: number;
    answeredAt?: number;
  }
  interface Ask extends Asked {
    readonly signal: AbortSignal | null | undefined;
    readonly received: number | undefined;
  }
  const attempts: Attempt[] = [];
  const asked: Ask[] = [];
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
      const newest = attempts.filter((attempt) => attempt.key === key).at(-1);
      const reading =
        (options.ask === "report" || options.ask === "duplicate") &&
        newest?.answeredAt === undefined
          ? newest
          : undefined;
      const received = reading === undefined ? undefined : read(reading);
      asked.push({ key, headers, at: performance.now(), signal: init?.signal, received });
      if (options.ask === "fail") throw new TypeError("fetch failed");
      if (options.ask === "hang") return hang(init?.signal);
      if (reading === undefined) return refusal(404, "KEY_NOT_RECEIVING", "not receiving");
      const body =
        options.ask === "duplicate"
          ? `{"received":0,"received":${received},"length":${reading.length}}`
          : JSON.stringify({ received, length: reading.length });
      const contentType =
        options.receiptContentType === undefined ? "application/json" : options.receiptContentType;
      return new Response(new TextEncoder().encode(body), {
        headers: contentType === null ? {} : { "Content-Type": contentType },
      });
    }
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

describe("DispatchClient's uploads asking Dispatch how much of the body it has read", () => {
  const silenceMs = 2_000;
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
    await turnsUntil("the upload settled", () => outcome !== undefined, {
      each: () => jest.advanceTimersByTime(5),
    });
    return outcome?.value;
  };

  test.each([
    ["application/json", "application/json"],
    ["no Content-Type", null],
    ["text/plain", "text/plain"],
  ] as const)(
    "an upload whose bytes wait in the connection's buffers lands in one attempt with increasing %s receipts",
    async (_label, receiptContentType) => {
      const dispatch = bufferedDispatch({ readMs: 5_250, ask: "report", receiptContentType });

      expect(await send(dispatch.fetchImpl)).toEqual(uploaded);

      expect(dispatch.attempts).toHaveLength(1);
      const [attempt] = dispatch.attempts as [(typeof dispatch.attempts)[number]];
      expect(attempt.cutAt).toBeUndefined();
      expect(attempt.answeredAt).toBeGreaterThanOrEqual(attempt.lastByteAt);
      expect(dispatch.asked.length).toBeGreaterThan(1);
      for (const ask of dispatch.asked) {
        expect(ask.key).toBe(attempt.key as string);
        expect(ask.headers.Authorization).toBe("Bearer secret");
        expect(ask.signal?.aborted).toBe(true);
        expect(ask.at).toBeLessThanOrEqual(attempt.answeredAt as number);
      }
    }
  );

  test("an upload whose bytes stop reaching Dispatch is cut off a bound after the ask before its last increase and sent again under its key", async () => {
    const dispatch = bufferedDispatch({ readMs: 5_250, stopAt: 1 << 20, ask: "report" });

    const error = await send(dispatch.fetchImpl);

    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect((error as Error).message).toContain(`made no progress for ${silenceMs / 1_000} s`);
    expect(dispatch.attempts.length).toBeGreaterThan(1);
    for (const attempt of dispatch.attempts) {
      const cutAt = attempt.cutAt as number;
      const asks = dispatch.asked.filter(
        (ask) => ask.at >= attempt.started && ask.at <= cutAt && ask.received !== undefined
      );
      const last = asks.findIndex((ask) => ask.received === 1 << 20);
      expect(last).toBeGreaterThan(0);
      const before = asks[last - 1] as (typeof asks)[number];
      const reported = asks[last] as (typeof asks)[number];
      expect(reported.at).toBeGreaterThanOrEqual(attempt.lastByteAt);
      expect(Math.abs(cutAt - before.at - silenceMs)).toBeLessThan(silenceMs / 8);
      expect(cutAt - attempt.lastByteAt).toBeLessThanOrEqual(silenceMs);
    }
    expect(new Set(dispatch.attempts.map((attempt) => attempt.key)).size).toBe(1);
  });

  for (const [ask, how, receiptContentType] of [
    ["404", "answered 404"],
    ["duplicate", "answered with a repeated count in application/json", "application/json"],
    ["duplicate", "answered with a repeated count and no Content-Type", null],
    ["duplicate", "answered with a repeated count in text/plain", "text/plain"],
    ["fail", "failed in transport"],
    ["hang", "never answered"],
  ] as const) {
    test(`an upload whose ask is ${how} is cut off with no count from Dispatch`, async () => {
      const dispatch = bufferedDispatch({
        readMs: ask === "duplicate" ? 5_250 : 60_000,
        ask,
        receiptContentType,
      });

      const error = await send(dispatch.fetchImpl);

      expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
      expect((error as Error).message).toContain(`made no progress for ${silenceMs / 1_000} s`);
      const [first] = dispatch.attempts as [(typeof dispatch.attempts)[number]];
      expect((first.cutAt as number) - first.started).toBeGreaterThanOrEqual(silenceMs);
      expect((first.cutAt as number) - first.started).toBeLessThan(silenceMs + silenceMs / 4);
      expect(dispatch.asked.length).toBeGreaterThan(0);
      for (const asked of dispatch.asked) expect(asked.signal?.aborted).toBe(true);
    });
  }

  test("an upload under a megabyte asks nothing", async () => {
    const dispatch = bufferedDispatch({ readMs: 60_000, ask: "report" });

    await send(dispatch.fetchImpl, 512 << 10);

    expect(dispatch.attempts.length).toBeGreaterThan(0);
    expect(dispatch.asked).toHaveLength(0);
  });
});

describe("DispatchClient's uploads on a real connection", () => {
  const opened: { close(): void }[] = [];
  const uploads: { readonly stop: AbortController; readonly ended: Promise<void> }[] = [];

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
    expect(silence.cuts.length).toBeGreaterThan(armedByLastStop);
  });

  // If this test fails because it is brittle, delete it.
  test("an upload its connection stops taking is cut off and sent again under its key", async () => {
    const dispatch = await dispatchOn(["stall", "full"]);
    const silence = heldSilenceCuts();
    const sending = upload(dispatch, 16 << 20, silence);
    await until(
      "the stand-in to take the first of the upload and stop",
      () => dispatch.writes[0]?.received
    );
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

describe("DispatchClient's upload silence on a clock whose reading has a fraction", () => {
  const silenceMs = 20_000;
  test.each([25344.94959094047, 25206.478327955305])(
    "an upload's progress at clock reading %p, which plus the bound is no exact sum, re-arms the whole bound",
    async (reading) => {
      const stop = new AbortController();
      const silence = heldSilenceCuts();
      const took = Promise.withResolvers<void>();
      const fetchImpl = (async (_input: RequestInfo | URL, init: RequestInit) => {
        const reader = (init.body as ReadableStream<Uint8Array>).getReader();
        for (let chunk = 0; chunk < 4; chunk++) await reader.read();
        took.resolve();
        return hang(init.signal);
      }) as typeof fetch;
      const sending = client(
        fetchImpl,
        { ...DISPATCH_WRITE_RETRY, silenceMs, armSilence: silence.armSilence, now: () => reading },
        stop.signal
      )
        .artifact("DSP-1", { name: "build.tar", file: new Blob([new Uint8Array(2 << 20)]), actor })
        .then(
          () => undefined,
          () => undefined
        );
      try {
        await settled("the stand-in to read the upload's first chunks", took.promise);

        const standing = silence.cuts.filter((cut) => !cut.disarmed);
        expect({
          standing: standing.map((cut) => cut.ms),
          renewed: standing[0] !== silence.cuts[0],
        }).toEqual({ standing: [silenceMs], renewed: true });
      } finally {
        stop.abort();
        await settled("the upload to end once stopped", sending);
      }
    }
  );
});

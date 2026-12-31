import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test";
import { SignInEndedError } from "@legion/cipher-client/token-errors";
import { IDEMPOTENCY_KEY_COMMITTED, NO_ROUTE_MESSAGE_PREFIX } from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { hang, keyedLayer } from "../../test/keyed-layer";
import { bearerCredential } from "../bearer";
import { type DispatchDelivery, postDeliveryReply } from "../delivery";
import {
  AirlockRefusedError,
  AirlockTunnelRefusedError,
  DispatchNoRouteError,
  DispatchServiceError,
  DispatchUnreachableError,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
} from "../dispatch-http";
import { type AnswerNotice, sendDispatchAnswer } from "./dispatch-answer";

const POST = "5b1f0c7e-2d3a-4c4b-9e5f-6a7b8c9d0e1f";
const ANSWER = "The migration guard.";
const MINUTE = 60_000;

const DELIVERY: DispatchDelivery = {
  resource: "comment",
  id: POST,
  attempt: 1,
  mode: "btw",
  replyFields: { target: "session:ses_reader" },
  issueKey: null,
  body: "What blocks the release?",
  direct: true,
};

const NOT_ALLOWED = new DispatchServiceError("REPLY_FORBIDDEN", 403, "the thread is closed");
const UNAVAILABLE = new DispatchServiceError("UNAVAILABLE", 503, "starting");
const NOT_SIGNED_IN = new DispatchServiceError("UNAUTHENTICATED", 401, "the token is not accepted");
const OLDER_BUILD = new DispatchServiceError(
  "NO_ROUTE",
  404,
  `${NO_ROUTE_MESSAGE_PREFIX}POST /direct-replies`
);

beforeEach(() => void jest.useFakeTimers());
afterEach(() => void jest.useRealTimers());

function send(
  answers: (attempt: number) => Error | undefined,
  tell: (notice: AnswerNotice) => Promise<void> = turn,
  delivery = DELIVERY,
  mayBeStored = false
) {
  const stop = new AbortController();
  const tries: number[] = [];
  const steps: string[] = [];
  const end = sendDispatchAnswer({
    delivery,
    result: { body: ANSWER },
    post: async () => {
      tries.push(Date.now());
      const error = answers(tries.length);
      if (error !== undefined) throw error;
    },
    signal: stop.signal,
    tell: async (notice) => {
      await tell(notice);
      steps.push(notice.text);
    },
    mayBeStored,
  }).then(
    (value) => {
      steps.push("ended");
      return value;
    },
    (error: unknown) => ({ thrown: error })
  );
  const pass = async (ms: number): Promise<void> => {
    await turn();
    for (let left = ms; left > 0; left -= 1_000) {
      jest.advanceTimersByTime(1_000);
      await turn();
      await turn();
    }
  };
  return { end, pass, steps, stop, tries };
}

const waitsOf = (tries: readonly number[]) =>
  tries.slice(1).map((at, index) => (at - (tries[index] ?? 0)) / 1_000);

describe("sendDispatchAnswer", () => {
  test("a refusal of an answer that an earlier process sent says that Dispatch may have stored it", async () => {
    const { end, steps } = send(() => NOT_ALLOWED, turn, DELIVERY, true);

    expect(await end).toEqual({ kind: "refused", error: NOT_ALLOWED });
    expect(steps).toEqual([expect.stringContaining("may have stored your answer"), "ended"]);
  });

  test("a refusal for good is told before the caller hears of it", async () => {
    const { end, steps, tries } = send(() => NOT_ALLOWED);

    expect(await end).toEqual({ kind: "refused", error: NOT_ALLOWED });
    expect(tries).toHaveLength(1);
    expect(steps).toEqual([expect.stringContaining(`did not store your answer`), "ended"]);
    expect(steps[0]).toContain(ANSWER);
  });

  test("a write that landed with no copy of its answer is told as perhaps stored, and counts as stored", async () => {
    const { end, steps, tries } = send(
      () => new DispatchWriteLandedError(IDEMPOTENCY_KEY_COMMITTED, 409, "POST", "/direct-replies")
    );

    expect(await end).toEqual({ kind: "stored" });
    expect(tries).toHaveLength(1);
    expect(steps).toEqual([expect.stringContaining("may have stored your answer"), "ended"]);
  });

  test.each([
    ["an outage", "may have stored", UNAVAILABLE],
    [
      "a connection that broke after the send",
      "may have stored",
      new DispatchWriteUnsettledError(new Error("socket closed"), 1, undefined),
    ],
    [
      "a connection that never stood",
      "did not store",
      new DispatchUnreachableError("no connection", true, "ECONNREFUSED"),
    ],
    ["a refused sign-in", "did not store", NOT_SIGNED_IN],
    ["a release of Dispatch in progress", "did not store", new DispatchNoRouteError()],
  ])("a refusal for good after %s is told as: Dispatch %s", async (_, said, first) => {
    const { end, pass, steps } = send((attempt) => (attempt === 1 ? first : NOT_ALLOWED));

    await pass(2_000);

    expect(await end).toEqual({ kind: "refused", error: NOT_ALLOWED });
    expect(steps).toEqual([expect.stringContaining(`${said} your answer`), "ended"]);
  });

  test.each([
    ["an outage", UNAVAILABLE],
    ["no answer", new DispatchUnreachableError("no answer", false, "ETIMEDOUT")],
    [
      "an outage behind the session's proxy",
      new AirlockRefusedError(503, "BROKER_UNAVAILABLE", "starting"),
    ],
    [
      "a proxy that gave no reason",
      new AirlockTunnelRefusedError(0, "the tunnel closed", undefined),
    ],
  ])(
    "%s for an hour is told to nobody, and the answer is stored once it ends",
    async (_, error) => {
      const started = Date.now();
      const { end, pass, steps, tries } = send(() =>
        Date.now() - started < 60 * MINUTE ? error : undefined
      );

      await pass(62 * MINUTE);

      expect(await end).toEqual({ kind: "stored" });
      expect(steps).toEqual(["ended"]);
      expect(tries.at(-1)).toBeGreaterThanOrEqual(started + 60 * MINUTE);
    }
  );

  test("the tries slow down to one a minute", async () => {
    const { pass, stop, tries } = send(() => UNAVAILABLE);

    await pass(10 * MINUTE);

    expect(waitsOf(tries).slice(0, 8)).toEqual([1, 2, 4, 8, 16, 32, 60, 60]);
    stop.abort(new Error("the session ended"));
  });

  test.each([
    ["is down", { status: 503, code: "UNAVAILABLE", error: "starting" }],
    [
      "is being released",
      { status: 404, code: "NO_ROUTE", error: `${NO_ROUTE_MESSAGE_PREFIX}POST /reply` },
    ],
    ["takes the answer and says nothing", undefined],
  ])("a Dispatch that %s gets one request for each try", async (_, refusal) => {
    const otherFetch = globalThis.fetch;
    let requests = 0;
    globalThis.fetch = Object.assign(
      async (_url: RequestInfo | URL, init?: RequestInit) => {
        if (init?.method === "POST") requests += 1;
        if (refusal === undefined) return await hang(init?.signal);
        const { status, ...said } = refusal;
        return Response.json(said, { status });
      },
      { preconnect: otherFetch.preconnect }
    ) as typeof fetch;
    const sentBefore: number[] = [];
    let isStored = false;
    const end = sendDispatchAnswer({
      delivery: DELIVERY,
      result: { body: ANSWER },
      post: async (client) => {
        sentBefore.push(requests);
        if (sentBefore.length === 9) return;
        await postDeliveryReply(
          { url: "http://dispatch.test", credential: bearerCredential("reply-token") },
          "ses_reader",
          DELIVERY,
          { body: ANSWER },
          undefined,
          client
        );
      },
      signal: new AbortController().signal,
      tell: () => undefined,
    }).then(({ kind }) => {
      isStored = kind === "stored";
    });
    try {
      await turnsUntil("the ninth try to be stored", () => isStored, {
        each: () => jest.advanceTimersByTime(1_000),
      });
      await end;
    } finally {
      globalThis.fetch = otherFetch;
    }

    expect(sentBefore).toEqual([0, 1, 2, 3, 4, 5, 6, 7, 8]);
  });

  test("a direct answer that meets a Dispatch without its route, then one with it, arrives once under one key", async () => {
    const otherFetch = globalThis.fetch;
    const route = `/api/v2/comments/${POST}/direct-replies`;
    const sent: (string | null)[] = [];
    const arrived: unknown[] = [];
    globalThis.fetch = Object.assign(
      keyedLayer(async (url: RequestInfo | URL, init?: RequestInit) => {
        const { pathname } = new URL(String(url));
        sent.push(new Headers(init?.headers).get("Idempotency-Key"));
        if (pathname !== route || sent.length < 3) {
          return Response.json(
            { code: "NO_ROUTE", error: `${NO_ROUTE_MESSAGE_PREFIX}POST ${pathname}` },
            { status: 404 }
          );
        }
        arrived.push(JSON.parse(String(init?.body)));
        return Response.json({}, { status: 201 });
      }),
      { preconnect: otherFetch.preconnect }
    ) as typeof fetch;
    const told: string[] = [];
    let end: string | undefined;
    const result = { body: ANSWER, key: "one-key" };
    const sending = sendDispatchAnswer({
      delivery: DELIVERY,
      result,
      post: (client) =>
        postDeliveryReply(
          { url: "http://dispatch.test", credential: bearerCredential("reply-token") },
          "ses_reader",
          DELIVERY,
          result,
          undefined,
          client
        ),
      signal: new AbortController().signal,
      tell: ({ text }) => void told.push(text),
    }).then(({ kind }) => {
      end = kind;
    });
    try {
      await turnsUntil("the answer to arrive", () => end !== undefined, {
        each: () => jest.advanceTimersByTime(1_000),
      });
      await sending;
    } finally {
      globalThis.fetch = otherFetch;
    }

    expect(end).toBe("stored");
    expect(arrived).toEqual([
      { actor: { kind: "session", id: "ses_reader" }, attempt: 1, body: ANSWER },
    ]);
    expect(sent).toHaveLength(3);
    expect(new Set(sent).size).toBe(1);
    expect(told).toEqual([]);
  });

  test.each([
    ["a 401", NOT_SIGNED_IN],
    ["a refusal by the session's proxy", new AirlockRefusedError(403, "GRANT_REFUSED", "no grant")],
    [
      "a connection that the session's proxy refused",
      new AirlockTunnelRefusedError(407, "Proxy Authentication Required", undefined),
    ],
    ["a sign-in that its issuer ended", new SignInEndedError("cipher", "alice@example.test")],
  ])("%s is told once after ten minutes, and the answer goes on", async (_, error) => {
    const started = Date.now();
    const { end, pass, steps } = send(() =>
      Date.now() - started < 30 * MINUTE ? error : undefined
    );

    await pass(9 * MINUTE);
    expect(steps).toEqual([]);

    await pass(3 * MINUTE);
    expect(steps).toHaveLength(1);
    expect(steps[0]).toContain("sign-in of this session is not accepted");
    expect(steps[0]).toContain(POST);
    expect(steps[0]).toContain(ANSWER);
    expect(steps[0]).not.toContain("dispatch comment");

    await pass(20 * MINUTE);
    expect(await end).toEqual({ kind: "stored" });
    expect(steps).toHaveLength(2);
  });

  test.each([
    ["the route's own refusal", OLDER_BUILD],
    ["the client's error for it", new DispatchNoRouteError()],
  ])(
    "an older build of Dispatch that alone answers (%s) is told once after ten minutes, and the newer one stores the answer once",
    async (_, error) => {
      const started = Date.now();
      const { end, pass, steps, tries } = send(() =>
        Date.now() - started < 30 * MINUTE ? error : undefined
      );

      await pass(9 * MINUTE);
      expect(steps).toEqual([]);

      await pass(3 * MINUTE);
      expect(steps).toHaveLength(1);
      expect(steps[0]).toContain("older build of Dispatch");
      expect(steps[0]).toContain(POST);
      expect(steps[0]).toContain(ANSWER);
      expect(steps[0]).not.toContain(error.message);
      expect(steps[0]).not.toContain("dispatch comment");

      await pass(17 * MINUTE);
      expect(steps).toHaveLength(1);

      await pass(6 * MINUTE);
      expect(await end).toEqual({ kind: "stored" });
      expect(steps).toHaveLength(2);
      expect(tries.filter((at) => at - started >= 30 * MINUTE)).toHaveLength(1);
    }
  );

  test("an older build of Dispatch that answers for nine minutes is told to nobody, and the newer one stores the answer once", async () => {
    const started = Date.now();
    const { end, pass, steps, tries } = send(() =>
      Date.now() - started < 9 * MINUTE ? OLDER_BUILD : undefined
    );

    await pass(15 * MINUTE);

    expect(await end).toEqual({ kind: "stored" });
    expect(steps).toEqual(["ended"]);
    expect(tries.filter((at) => at - started >= 9 * MINUTE)).toHaveLength(1);
  });

  test("an outage between two refusals of the sign-in does not start the ten minutes again", async () => {
    const { pass, steps, stop } = send((attempt) =>
      attempt % 2 === 0 ? UNAVAILABLE : NOT_SIGNED_IN
    );

    await pass(12 * MINUTE);

    expect(steps).toHaveLength(1);
    stop.abort(new Error("the session ended"));
  });

  test("a sign-in that was refused once before a long outage is told to nobody", async () => {
    const { pass, steps, stop } = send((attempt) => (attempt === 1 ? NOT_SIGNED_IN : UNAVAILABLE));

    await pass(30 * MINUTE);

    expect(steps).toEqual([]);
    stop.abort(new Error("the session ended"));
  });

  test("a sign-in notice that is never shown holds up no try, and the answer is stored once the sign-in is back", async () => {
    const started = Date.now();
    const asked: string[] = [];
    const { end, pass, steps, tries } = send(
      () => (Date.now() - started < 30 * MINUTE ? NOT_SIGNED_IN : undefined),
      ({ text }) => {
        asked.push(text);
        return new Promise(() => undefined);
      }
    );

    await pass(32 * MINUTE);

    expect(steps).toEqual(["ended"]);
    expect(await end).toEqual({ kind: "stored" });
    expect(new Set(waitsOf(tries).slice(6))).toEqual(new Set([60]));
    expect(asked).toHaveLength(1);
  });

  test("a sign-in notice that fails is told at the next refused try, once in all, and ends nothing", async () => {
    let asked = 0;
    const { pass, steps, stop } = send(
      () => NOT_SIGNED_IN,
      async () => {
        asked += 1;
        if (asked === 1) throw new Error("the session did not take the notice");
      }
    );

    await pass(30 * MINUTE);

    expect(steps).toEqual([expect.stringContaining("sign-in of this session is not accepted")]);
    expect(asked).toBe(2);
    stop.abort(new Error("the session ended"));
  });

  test("the session's end stops the tries and a sign-in notice that keeps failing", async () => {
    let asked = 0;
    const { pass, steps, stop, tries } = send(
      () => NOT_SIGNED_IN,
      async () => {
        asked += 1;
        throw new Error("the session did not take the notice");
      }
    );
    await pass(15 * MINUTE);
    const before = { asked, tries: tries.length };
    expect(asked).toBeGreaterThan(1);

    stop.abort(new Error("the session ended"));
    await pass(5 * MINUTE);

    expect({ asked, tries: tries.length }).toEqual(before);
    expect(steps).toEqual([]);
  });

  test("the session's end stops the tries, and tells nothing", async () => {
    const { end, pass, steps, stop, tries } = send(() => UNAVAILABLE);
    await turnsUntil("the first try", () => tries.length === 1);
    const ended = new Error("the session ended");

    stop.abort(ended);

    expect(await end).toMatchObject({ thrown: { name: "AbortError", cause: ended } });
    await pass(2 * MINUTE);
    expect(tries).toHaveLength(1);
    expect(steps).toEqual([]);
  });

  test("a notice that the session could not take is no end, so the caller records nothing", async () => {
    const gone = new Error("the session is closed");
    const sending = sendDispatchAnswer({
      delivery: DELIVERY,
      result: { body: ANSWER },
      post: () => Promise.reject(NOT_ALLOWED),
      signal: new AbortController().signal,
      tell: () => Promise.reject(gone),
    });

    await expect(sending).rejects.toBe(gone);
  });

  test.each([
    ["refused", () => NOT_ALLOWED, "did not store", { kind: "answer-lost", beforeRecord: true }],
    [
      "waits",
      () => NOT_SIGNED_IN,
      "has not confirmed",
      { kind: "answer-waits", beforeRecord: false },
    ],
  ] as const)(
    "the notice of an answer that %s names its attempt and recipient, and says whether a record follows",
    async (_, answers, said, { kind, beforeRecord }) => {
      const told: AnswerNotice[] = [];
      const tell = async (notice: AnswerNotice) => void told.push(notice);

      for (const target of ["session:ses_reader", "role:implementer"]) {
        const { pass, stop } = send(answers, tell, { ...DELIVERY, replyFields: { target } });
        await pass(11 * MINUTE);
        stop.abort(new Error("the session ended"));
      }

      const text = expect.stringMatching(new RegExp(`${said} your answer[^]*${ANSWER}`));
      expect(told).toEqual([
        { id: `${kind}:comment ${POST}:session:ses_reader:1`, text, beforeRecord },
        { id: `${kind}:comment ${POST}:role:implementer:1`, text, beforeRecord },
      ]);
    }
  );
});

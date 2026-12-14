import { expect, jest, spyOn, test } from "bun:test";
import {
  IDEMPOTENCY_KEY_TTL_MS,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
} from "@legion/contracts/dispatch-api-constants";
import { jump, onFakeClock, settle } from "../../__tests__/fake-clock";
import { keyMinted } from "../../__tests__/kept-sends-harness";
import {
  ApiError,
  createApiClient,
  NetworkError,
  RequestTimeoutError,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { setPeriodForTests } from "../../lib/periods";
import {
  keyExpired,
  keySpent,
  MAX_BACKOFF_MS,
  OneRequestPerWriteError,
  refusedByDispatch,
  retriesUnderItsKey,
  retryNote,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  stoppedWriteNote,
  unkeyedStoppedError,
  writeUnderKey,
} from "./keyed-write";

/** A v7 key minted at `MINTED_AT`, as `newSendKey` mints one (`keyMinted`). */
const MINTED_AT = 1_700_000_000_000;
const V7_KEY = keyMinted(MINTED_AT);

test("a key is spent once its injected lifetime has passed since it was minted", async () => {
  const lifetimeMs = 71;
  setPeriodForTests("idempotencyKeyTtl", lifetimeMs);
  await onFakeClock(async () => {
    jest.setSystemTime(MINTED_AT);
    await jump(lifetimeMs - 2);
    expect(keyExpired(V7_KEY, Date.now())).toBe(false);
    await jump(0);
    expect(keyExpired(V7_KEY, Date.now())).toBe(true);
  });
});

// A key minted before this release holds no mint time, and calling it spent would mint a new key
// for a write Dispatch may already have done.
test("a key with no mint time is never spent", () => {
  const key = "3f2a8b1c-5d4e-4a7b-9c2d-0e1f2a3b4c5d";
  expect(keyExpired(key, MINTED_AT + 10 * IDEMPOTENCY_KEY_TTL_MS)).toBe(false);
});

// One question, asked in one place, of what the key has already carried: the method that went
// out under it, or `null` where nothing did. `refusalFrom` asks it of what the write's record
// says went out (`KeptWrite.sent`), and the retry loop asks it of what the
// store says the key carried and of its own attempts, so the two cannot answer the same write
// differently.
test("a key is spent for what went out under it, never for a key that carried nothing", () => {
  jest.useFakeTimers();
  const spent = keyMinted(MINTED_AT);
  const now = MINTED_AT + IDEMPOTENCY_KEY_TTL_MS;
  expect(keySpent("POST", spent, now)).toBe(true);
  expect(keySpent("PATCH", spent, now)).toBe(true);
  expect(keySpent("PUT", spent, now)).toBe(false);
  expect(keySpent("DELETE", spent, now)).toBe(false);
  expect(keySpent("POST", spent, now - 1)).toBe(false);
  // Nothing went out under it: Dispatch has never seen the key, so there is nothing under it
  // that a request now would write a second time.
  expect(keySpent(null, spent, now)).toBe(false);
});

// A key Dispatch has forgotten, which a `POST` already went out under, names nothing there any
// more: a request under it would be a second write of what the person pressed rather than a
// repeat of the first. The write makes no attempt at all and ends as a stopped write does, so
// every surface that branches on that class keeps offering Retry and Discard beside it.
test("a write whose key is older than the key's lifetime sends no attempt", async () => {
  jest.useFakeTimers();
  let attempts = 0;
  const refusal = await writeUnderKey(
    () => {
      attempts += 1;
      return Promise.resolve({ key: "CORE-1" });
    },
    keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS),
    { carried: "POST" }
  ).catch((error: unknown) => error);
  expect(attempts).toBe(0);
  expect(refusal).toBeInstanceOf(SendExpiredError);
  expect(refusal).toBeInstanceOf(SendStoppedError);
});

// A write whose key has carried nothing sent nothing, whatever its age: a page that kept it
// across a reload without ever sending it, whose Retry comes a day after the press. Dispatch
// has never seen the key, so the attempt still to come is the first one and it goes out - it is
// not held back to be refused, and then sent only on a second Retry under a new key.
test("a write under a key that has carried nothing makes its attempt a day later", async () => {
  jest.useFakeTimers();
  let attempts = 0;
  const answer = await writeUnderKey(
    () => {
      attempts += 1;
      return Promise.resolve({ key: "CORE-1" });
    },
    keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS),
    { carried: null }
  );
  expect(attempts).toBe(1);
  expect(answer).toEqual({ key: "CORE-1" });
});

// The key carries from the moment its first request goes out, which the loop is told as it goes:
// that request may have reached Dispatch even where the attempt ended without an answer, so the
// attempt after it is the one the spent key stops.
test("a key spent before the write began carries its first attempt and stops the second", async () => {
  await onFakeClock(async () => {
    let attempts = 0;
    const written = writeUnderKey(
      (bounds) => {
        attempts += 1;
        bounds.sent?.({ body: { title: "A thing" }, method: "POST", path: "/api/v1/issues" });
        return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
      },
      keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS),
      { carried: null }
    ).catch((error: unknown) => error);
    await settle();
    await jump(MAX_BACKOFF_MS);
    const refusal = await written;
    expect(attempts).toBe(1);
    expect(refusal).toBeInstanceOf(SendExpiredError);
  });
});

test("a write retries at its injected first backoff and cap, not before", async () => {
  const firstMs = 41;
  const capMs = 67;
  setPeriodForTests("firstBackoff", firstMs);
  setPeriodForTests("maxBackoff", capMs);
  const random = spyOn(Math, "random").mockReturnValue(0);
  try {
    await onFakeClock(async () => {
      const attempts = jest
        .fn()
        .mockRejectedValueOnce(new NetworkError("write", new Error()))
        .mockRejectedValueOnce(new NetworkError("write", new Error()))
        .mockResolvedValue("saved");
      const result = writeUnderKey(attempts, keyMinted(Date.now()), { carried: null });
      await settle();
      expect(attempts).toHaveBeenCalledTimes(1);
      await jump(firstMs - 2);
      expect(attempts).toHaveBeenCalledTimes(1);
      await jump(0);
      expect(attempts).toHaveBeenCalledTimes(2);
      await jump(capMs - 2);
      expect(attempts).toHaveBeenCalledTimes(2);
      await jump(0);
      expect(attempts).toHaveBeenCalledTimes(3);
      expect(await result).toBe("saved");
    });
  } finally {
    random.mockRestore();
  }
});

test("one write attempt aborts at its injected deadline, not before", async () => {
  const attemptMs = 63;
  setPeriodForTests("keyedSendAttempt", attemptMs);
  await onFakeClock(async () => {
    let signal: AbortSignal | undefined;
    const client = createApiClient((_input, init) => {
      const { promise, reject } = Promise.withResolvers<Response>();
      const sent = init?.signal ?? undefined;
      signal = sent;
      sent?.addEventListener("abort", () => reject(sent.reason), { once: true });
      return promise;
    });
    const stop = new AbortController();
    let refusal: unknown;
    const write = writeUnderKey(
      (bounds) =>
        client
          .createIssue({ project: "CORE", title: "A write that went silent" }, bounds)
          .catch((error: unknown) => {
            refusal = error;
            throw error;
          }),
      keyMinted(Date.now()),
      { carried: null, signal: stop.signal }
    ).catch((error: unknown) => error);
    try {
      await jump(attemptMs - 2);
      expect(signal?.aborted).toBe(false);
      expect(refusal).toBeUndefined();
      await jump(0);
      expect(signal?.aborted).toBe(true);
      expect(refusal).toBeInstanceOf(RequestTimeoutError);
    } finally {
      stop.abort();
    }
    expect(await write).toBeInstanceOf(SendStoppedError);
  });
});

/** Whether the error a write ends with is Dispatch's verdict that it made nothing
 *  (`refusedByDispatch`), where its attempts end with `failures` in order, each after the page's
 *  wait, for a person still signed in, so a second `401` is Dispatch's refusal. `carried` is what
 *  an earlier try of the write sent under its key (`KeyedWriteOptions.carried`). */
async function verdictAfter(
  failures: readonly Error[],
  carried: WriteMethod | null = null
): Promise<boolean> {
  jest.useFakeTimers();
  try {
    let attempts = 0;
    const ended = writeUnderKey(
      () => {
        const failure = failures[Math.min(attempts, failures.length - 1)];
        attempts += 1;
        return Promise.reject(failure);
      },
      keyMinted(Date.now()),
      { carried, unauthorized: async () => true }
    ).catch((error: unknown) => error);
    for (let wait = 1; wait < failures.length; wait += 1) {
      await settle();
      jest.advanceTimersByTime(MAX_BACKOFF_MS);
    }
    const error = await ended;
    expect(attempts).toBe(failures.length);
    expect(error).toBe(failures.at(-1));
    return refusedByDispatch(error);
  } finally {
    jest.useRealTimers();
  }
}

// A refusal says Dispatch made nothing only where no attempt went unanswered before it. An attempt
// the page had no answer to - the connection failed - or one answered with a 5xx or a 408 may have
// landed: a 5xx can come after Dispatch committed the write, and a proxy in front of Dispatch can
// answer 408 after it forwarded the request. A retry Dispatch then refuses says nothing of it: a
// snooze is a `PUT` and sends no key, so its retry runs Dispatch's handler again, which refuses a
// moment that has passed or an ask that has gone; and a second `401` refuses any write. That
// write's event may still come.
test("a refusal after an attempt the page had no answer to is no verdict that nothing was made", async () => {
  // Each attempt's error is an object of its own, as each answer is.
  const pastMoment = () =>
    new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until is in the past" });
  const lost = () =>
    new NetworkError("/api/v1/asks/ask-1/snooze", new TypeError("Failed to fetch"));
  const lapsed = () => new ApiError(401, { code: "UNAUTHORIZED", error: "sign in" });

  expect(await verdictAfter([pastMoment()])).toBe(true);
  expect(await verdictAfter([lapsed(), lapsed()])).toBe(true);
  expect(await verdictAfter([lost(), pastMoment()])).toBe(false);
  expect(
    await verdictAfter([
      new ApiError(503, { code: "UNAVAILABLE", error: "down" }),
      new ApiError(404, { code: "ASK_NOT_FOUND", error: "no such ask" }),
    ])
  ).toBe(false);
  expect(
    await verdictAfter([
      new ApiError(408, { error: "request timeout" }),
      new ApiError(404, { code: "ASK_NOT_FOUND", error: "no such ask" }),
    ])
  ).toBe(false);
  // A 429 turns the request away before it runs, so the refusal after it is still a verdict.
  expect(
    await verdictAfter([
      new ApiError(429, { code: "RATE_LIMITED", error: "slow down" }),
      new ApiError(404, { code: "ASK_NOT_FOUND", error: "no such ask" }),
    ])
  ).toBe(true);
  expect(await verdictAfter([lost(), lapsed(), lapsed()])).toBe(false);
});

// A write can be tried more than once: a lapse stops its try, and the page takes it up in a try
// of its own once the same person signs in again. An attempt of the earlier try may have landed
// with its answer lost, so a refusal in the later try says nothing of it either, whether it comes
// first in that try or as a second `401`.
test("a refusal in a try after an earlier try sent under the key is no verdict that nothing was made", async () => {
  const lapsed = () => new ApiError(401, { code: "UNAUTHORIZED", error: "sign in" });
  expect(
    await verdictAfter(
      [new ApiError(400, { code: "SNOOZE_INPUT", error: "snoozed_until is in the past" })],
      "PUT"
    )
  ).toBe(false);
  expect(await verdictAfter([lapsed(), lapsed()], "PUT")).toBe(false);
});

/** A save of a comment's body, held to the ETag its editor read, as `commentBodyRequest` builds
 *  it: the request each attempt of one save tells as it goes out. */
const bodySave = {
  body: { body: "Beta" },
  ifMatch: '"4"',
  method: "PUT",
  path: "/api/v2/comments/comment-1/body",
} as const;

/** What a write ends with whose attempts each tell `request` as it goes out and end with
 *  `failures` in order, each after the page's wait. */
async function endingOf(
  failures: readonly Error[],
  request: (attempt: number) => WriteRequest = () => bodySave
): Promise<unknown> {
  jest.useFakeTimers();
  try {
    let attempts = 0;
    const ended = writeUnderKey(
      (bounds) => {
        bounds.sent?.(request(attempts));
        const failure = failures[Math.min(attempts, failures.length - 1)];
        attempts += 1;
        return Promise.reject(failure);
      },
      keyMinted(Date.now()),
      { carried: null }
    ).catch((error: unknown) => error);
    for (let wait = 1; wait < failures.length; wait += 1) {
      await settle();
      jest.advanceTimersByTime(MAX_BACKOFF_MS);
    }
    return await ended;
  } finally {
    jest.useRealTimers();
  }
}

// The client asks a route no process serves again until none is left that does
// (`NO_ROUTE_ROLLING_RELEASE_MESSAGE`), as on a rollback past the release that added the route. No
// handler ran on that try, which says nothing of an earlier attempt with no answer: that one may
// have landed on a process that does serve the route - a comment body's PUT held to its If-Match
// among them - so the write ends not confirmed, in its method's words, never as refused. With no
// such attempt, the no-route answer is the write's end, as it was given.
test("a write whose route is gone after an attempt with no answer ends not confirmed, never refused", async () => {
  const noRoute = () =>
    new ApiError(404, { code: "NOT_FOUND", error: NO_ROUTE_ROLLING_RELEASE_MESSAGE });
  const lost = new NetworkError(bodySave.path, new TypeError("Failed to fetch"));
  const afterLost = await endingOf([lost, noRoute()]);
  const alone = noRoute();
  const first = await endingOf([alone]);
  expect({
    afterLost: afterLost instanceof SendStoppedError ? afterLost.message : afterLost,
    first: first === alone,
    refused: refusedByDispatch(afterLost),
  }).toEqual({ afterLost: unkeyedStoppedError().message, first: true, refused: false });
});

// Every attempt of a write makes the one request it was planned as, its precondition included: an
// attempt of a body save that names another If-Match than the first did would save over a body
// its editor never read, so it is refused at once as a page bug, never sent on.
test("an attempt that names another If-Match than the write's first is refused at once", async () => {
  const down = () => new ApiError(503, { code: "UNAVAILABLE", error: "down" });
  const ended = await endingOf([down(), down()], (attempt) =>
    attempt === 0 ? bodySave : { ...bodySave, ifMatch: '"5"' }
  );
  expect({
    message: ended instanceof Error ? ended.message : ended,
    refused: ended instanceof OneRequestPerWriteError,
  }).toEqual({
    message: `one write makes one request: ${bodySave.method} ${bodySave.path} If-Match "4", then ${bodySave.method} ${bodySave.path} If-Match "5"`,
    refused: true,
  });
});

// The key stops only the write that sends it. A `PUT` or a `DELETE` sends none, so Dispatch
// keeps nothing under one for it and making it again is the same change: a tab that slept past
// the key's lifetime still makes it. A key a `POST` went out under is the write the guard is
// for, and the write is refused before any attempt.
test("a spent key stops a write that sends it and lets one that does not through", async () => {
  jest.useFakeTimers();
  const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
  let attempts = 0;
  const answer = await writeUnderKey(
    () => {
      attempts += 1;
      return Promise.resolve({ seq: 2 });
    },
    spent,
    {
      carried: "PUT",
      planned: { body: { seq: 2 }, method: "PUT", path: "/api/v1/me/state/CORE-1" },
    }
  );
  expect(attempts).toBe(1);
  expect(answer).toEqual({ seq: 2 });

  const refusal = await writeUnderKey(() => Promise.resolve({}), spent, {
    carried: "POST",
    planned: { body: { body: "hello" }, method: "POST", path: "/api/v1/issues/CORE-1/comments" },
  }).catch((error: unknown) => error);
  expect(refusal).toBeInstanceOf(SendExpiredError);
});

// Retry of a write that ended without Dispatch's verdict asks again under its own key, which
// Dispatch answers with what the first attempt did. Once the key is spent there is nothing to ask
// again under, so the Retry is a new write under a new key, which the store and the three
// surfaces that re-press a write (`send-request.ts`, `broadcast-composition.ts`,
// `useKeyedWrite.ts`) all read from here.
test("a Retry keeps the write's key after a stop and takes a new one once the key is spent", () => {
  expect(retriesUnderItsKey(new SendStoppedError())).toBe(true);
  expect(retriesUnderItsKey(new SendExpiredError())).toBe(false);
});

// Every surface's case builds its expected sentence with `stoppedWriteNote` and pins what the
// surface hands it: the write it names, what it does once it lands, and its control. This case
// pins what each kind of sentence says, written out as the reader reads it, so a sentence that
// promises a Retry the write does not have fails here, whatever the surfaces' cases compute.
test("each kind of stopped write's sentence, and each Retry's promise, reads as written here", () => {
  const stopped = new SendStoppedError();
  expect({
    "a control that is a press of its own": stoppedWriteNote("the new issue", "made", {
      anew: "Pressing Make a new issue again sends it as a new create.",
    }),
    "a Retry of a POST": stoppedWriteNote("your reply", "posted", { method: "POST", stopped }),
    "a Retry of a PUT": stoppedWriteNote("the snooze", "saved", { method: "PUT", stopped }),
    "a Retry of a DELETE": stoppedWriteNote("the un-snooze", "saved", {
      method: "DELETE",
      stopped,
    }),
    "a named control": stoppedWriteNote("the upload", "stored", {
      again: "Upload",
      method: "POST",
      stopped,
    }),
    "a Retry under a key that ran out": stoppedWriteNote("the priority of CORE-1", "saved", {
      method: "PATCH",
      stopped: new SendExpiredError(),
    }),
    "a POST interrupted before anything went out": stoppedWriteNote("your answer", "saved", {
      method: "POST",
      stopped: new SendInterruptedError(),
    }),
    "a closed question interrupted before anything went out": stoppedWriteNote(
      "your answer",
      "saved",
      {
        anew: "The question has closed, and the record above shows how.",
        stopped: new SendInterruptedError(),
      }
    ),
  }).toEqual({
    "a control that is a press of its own":
      "Dispatch has not confirmed the new issue: it may have been made. Pressing Make a new " +
      "issue again sends it as a new create.",
    "a Retry of a POST":
      "Dispatch has not confirmed your reply: it may have been posted. Retry sends it again. If " +
      "you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, " +
      "a Retry is a new write, and it can be posted twice.",
    "a Retry of a PUT":
      "Dispatch has not confirmed the snooze: it may have been saved. A Retry sends the same " +
      "change again, which is the same however often it is made.",
    "a Retry of a DELETE":
      "Dispatch has not confirmed the un-snooze: it may have been saved. A Retry sends the same " +
      "change again, which is the same however often it is made.",
    "a named control":
      "Dispatch has not confirmed the upload: it may have been stored. Pressing Upload again " +
      "retries it. Retry sends it again. If you retry within 24 hours of the first try, " +
      "Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be " +
      "stored twice.",
    "a Retry under a key that ran out":
      "Dispatch has not confirmed the priority of CORE-1: it may have been saved. The first try " +
      "is 24 hours old or more, so a Retry is a new write. It can be saved a second time if the " +
      "first try was.",
    "a POST interrupted before anything went out":
      "Not sent: this page was closed before your answer went out. Retry sends it again. If you " +
      "retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a " +
      "Retry is a new write, and it can be saved twice.",
    "a closed question interrupted before anything went out":
      "Not sent: this page was closed before your answer went out. The question has closed, and " +
      "the record above shows how.",
  });
  expect({
    "a write under its key": retryNote(true, stopped, "posted"),
    "a write that sends no key": retryNote(false, stopped, "saved"),
    "a write whose key ran out": retryNote(true, new SendExpiredError(), "saved"),
  }).toEqual({
    "a write under its key":
      "Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it " +
      "only once. After 24 hours, a Retry is a new write, and it can be posted twice.",
    "a write that sends no key":
      "A Retry sends the same change again, which is the same however often it is made.",
    "a write whose key ran out":
      "The first try is 24 hours old or more, so a Retry is a new write. It can be saved a " +
      "second time if the first try was.",
  });
});

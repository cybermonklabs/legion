import { expect, jest, test } from "bun:test";
import {
  CHECK_STATES_UNSETTLED,
  IDEMPOTENCY_KEY_COMMITTED,
  IDEMPOTENCY_KEY_TTL_MS,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
} from "@legion/contracts/dispatch-api-constants";
import { settle } from "../../__tests__/fake-clock";
import { keyMinted } from "../../__tests__/kept-sends-harness";
import { ApiError, NetworkError, type WriteMethod, type WriteRequest } from "../../api/client";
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

test("a key is spent once Dispatch's whole key lifetime has passed since it was minted", () => {
  expect(keyExpired(V7_KEY, MINTED_AT + IDEMPOTENCY_KEY_TTL_MS)).toBe(true);
  expect(keyExpired(V7_KEY, MINTED_AT + IDEMPOTENCY_KEY_TTL_MS - 1)).toBe(false);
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
  let attempts = 0;
  const refusal = await writeUnderKey(
    (bounds) => {
      attempts += 1;
      bounds.sent?.({ body: { title: "A thing" }, method: "POST", path: "/api/v1/issues" });
      return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
    },
    keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS),
    { carried: null }
  ).catch((error: unknown) => error);
  expect(attempts).toBe(1);
  expect(refusal).toBeInstanceOf(SendExpiredError);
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

/** How a write ends whose first attempt Dispatch answers `first` and whose second it answers with
 *  a 2xx, on a held clock moved past the longest wait between the two: the attempts it made, and
 *  what it resolved or rejected with. */
async function endAfterFirst(first: ApiError): Promise<{ attempts: number; ended: unknown }> {
  jest.useFakeTimers();
  try {
    let attempts = 0;
    const ending = writeUnderKey(
      () => {
        attempts += 1;
        return attempts === 1 ? Promise.reject(first) : Promise.resolve({ key: "CORE-1" });
      },
      keyMinted(Date.now()),
      { carried: null }
    ).catch((error: unknown) => error);
    await settle();
    jest.advanceTimersByTime(MAX_BACKOFF_MS);
    const ended = await ending;
    return { attempts, ended };
  } finally {
    jest.useRealTimers();
  }
}

// A `503 BODY_TOO_SLOW` is Dispatch's verdict on that send: the body had not arrived whole by the
// caller's write-request bound, 45 s after the request arrived, nothing of the request ran, and
// the same send over the same link meets the same bound. So the write ends with it after one send,
// as Dispatch's refusal rather than a write that may have landed. A `503 BODY_STALLED` is no
// verdict: the body stopped arriving, which the next attempt can get past, so the write is sent
// again under its key.
test("a 503 BODY_TOO_SLOW ends the write after one send, and a 503 BODY_STALLED is sent again", async () => {
  const tooSlow = new ApiError(503, { code: "BODY_TOO_SLOW", error: "send it over a faster link" });
  expect(await verdictAfter([tooSlow])).toBe(true);

  const stalled = await endAfterFirst(
    new ApiError(503, { code: "BODY_STALLED", error: "the body stopped arriving" })
  );
  expect(stalled.attempts).toBe(2);
  expect(stalled.ended).toEqual({ key: "CORE-1" });
});

/** The `DELETE` of `write-store.test.ts`'s resent removal of an architecture source. */
const removeSource: WriteRequest = {
  method: "DELETE",
  path: "/api/v1/projects/CORE/architecture-sources/legion/arch",
};

/** How `removeSource` ends where the page has no answer to its first attempt - the fetch failed -
 *  and Dispatch answers its second `repeat`, on a held clock moved past the wait between the two:
 *  the attempts it made, and what it resolved or rejected with. */
async function removalAfterLost(repeat: ApiError): Promise<{ attempts: number; ended: unknown }> {
  jest.useFakeTimers();
  try {
    let attempts = 0;
    const ending = writeUnderKey(
      (bounds) => {
        attempts += 1;
        bounds.sent?.(removeSource);
        return Promise.reject(
          attempts === 1
            ? new NetworkError(removeSource.path, new TypeError("Failed to fetch"))
            : repeat
        );
      },
      keyMinted(Date.now()),
      { carried: null }
    ).catch((error: unknown) => error);
    await settle();
    jest.advanceTimersByTime(MAX_BACKOFF_MS);
    const ended = await ending;
    return { attempts, ended };
  } finally {
    jest.useRealTimers();
  }
}

// A `DELETE` whose answer was lost and that Dispatch answers `404 NOT_FOUND` on the next attempt
// was made: the thing it removes is gone either way, so it lands. A `404` that names no route is
// not that answer: while a release rolls out, an older build that serves no such route gave it,
// so nothing ran there, and the lost attempt may have run on the newer build or not at all. The
// write then ends as one that may have landed: with the build's own answer, which is no verdict,
// or, once the client's attempts at the route are spent, not confirmed in a `DELETE`'s words.
test("a resent DELETE answered 404 NOT_FOUND lands, and one answered no route is not landed", async () => {
  const gone = await removalAfterLost(
    new ApiError(404, { code: "NOT_FOUND", error: "architecture source not found" })
  );
  expect(gone).toEqual({ attempts: 2, ended: null });

  const noRoute = new ApiError(404, {
    code: "NOT_FOUND",
    error: `no route for DELETE ${removeSource.path}`,
  });
  const byTheBuild = await removalAfterLost(noRoute);
  const byTheClient = await removalAfterLost(
    new ApiError(404, { code: "NOT_FOUND", error: NO_ROUTE_ROLLING_RELEASE_MESSAGE })
  );
  expect({
    byTheBuild: {
      attempts: byTheBuild.attempts,
      refused: refusedByDispatch(byTheBuild.ended),
      same: byTheBuild.ended === noRoute,
    },
    byTheClient: {
      attempts: byTheClient.attempts,
      ended:
        byTheClient.ended instanceof SendStoppedError
          ? byTheClient.ended.message
          : byTheClient.ended,
      refused: refusedByDispatch(byTheClient.ended),
    },
  }).toEqual({
    byTheBuild: { attempts: 2, refused: false, same: true },
    byTheClient: { attempts: 2, ended: unkeyedStoppedError().message, refused: false },
  });
});

// A test handoff whose wait for its check states ran out is answered `503 CHECK_STATES_UNSETTLED`,
// which Dispatch stores under the key as its verdict and would replay to a repeat: the write ends
// on it at its first attempt, with that refusal. Any other `503` is an outage, which the write
// asks again after under its key.
test("writeUnderKey stops after one attempt on 503 CHECK_STATES_UNSETTLED and retries an ordinary 503", async () => {
  const unsettled = new ApiError(503, {
    code: CHECK_STATES_UNSETTLED,
    error: "the check states are not all published yet",
  });
  let attempts = 0;
  const refusal = await writeUnderKey(
    () => {
      attempts += 1;
      return attempts === 1 ? Promise.reject(unsettled) : Promise.resolve({ key: "CORE-1" });
    },
    keyMinted(Date.now()),
    { carried: null }
  ).catch((error: unknown) => error);
  expect(attempts).toBe(1);
  expect(refusal).toBe(unsettled);

  jest.useFakeTimers();
  try {
    let busy = 0;
    const ended = writeUnderKey(
      () => {
        busy += 1;
        return busy === 1
          ? Promise.reject(new ApiError(503, { code: "DATABASE_BUSY", error: "busy" }))
          : Promise.resolve({ key: "CORE-1" });
      },
      keyMinted(Date.now()),
      { carried: null }
    );
    await settle();
    jest.advanceTimersByTime(MAX_BACKOFF_MS);
    expect(await ended).toEqual({ key: "CORE-1" });
    expect(busy).toBe(2);
  } finally {
    jest.useRealTimers();
  }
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

// `repeatOnce` sends the same request once more under the same key when a 2xx answer asks for it,
// and resolves with the repeat's answer without sending a third time.
const statusChangeSent: WriteRequest = {
  body: { status: "done" },
  method: "POST",
  path: "/api/v1/issues/CORE-1/status-change",
};
const hasUnwritten = (answer: { unwritten?: readonly string[] }): boolean =>
  (answer.unwritten?.length ?? 0) > 0;

test("repeatOnce sends the same request once more under the same key and returns the repeat's answer", async () => {
  const key = keyMinted(Date.now());
  const keys: string[] = [];
  let attempts = 0;
  const answered = await writeUnderKey(
    (bounds) => {
      attempts += 1;
      keys.push(bounds.key);
      bounds.sent?.(statusChangeSent);
      return Promise.resolve({
        attempt: attempts,
        unwritten: attempts === 1 ? ["comment"] : undefined,
      });
    },
    key,
    { carried: null, repeatOnce: hasUnwritten }
  );
  expect(attempts).toBe(2);
  expect(keys).toEqual([key, key]);
  expect(answered).toEqual({ attempt: 2, unwritten: undefined });

  // Still asking to repeat on the second answer sends no third request.
  let cappedAttempts = 0;
  const capped = await writeUnderKey(
    (bounds) => {
      cappedAttempts += 1;
      bounds.sent?.(statusChangeSent);
      return Promise.resolve({ attempt: cappedAttempts, unwritten: ["comment"] });
    },
    key,
    { carried: null, repeatOnce: hasUnwritten }
  );
  expect(cappedAttempts).toBe(2);
  expect(capped).toEqual({ attempt: 2, unwritten: ["comment"] });
});

// A repeat that ends without a 2xx (refused, stopped by signal, or answered KEY_COMMITTED) leaves
// the first 2xx answer standing, since its steps already committed.
test("repeatOnce for an unwritten answer resolves with the first answer when the repeat is refused, stopped, or answered KEY_COMMITTED", async () => {
  const key = keyMinted(Date.now());
  const first = { status: "done", unwritten: ["comment", "recovery_mark"] };

  // Repeat refused by Dispatch (422): first answer stands.
  let refusedAttempts = 0;
  const afterRefusal = await writeUnderKey(
    (bounds) => {
      refusedAttempts += 1;
      bounds.sent?.(statusChangeSent);
      if (refusedAttempts === 1) return Promise.resolve(first);
      return Promise.reject(new ApiError(422, { code: "KEY_REUSED", error: "reused" }));
    },
    key,
    { carried: null, repeatOnce: hasUnwritten }
  );
  expect(refusedAttempts).toBe(2);
  expect(afterRefusal).toEqual(first);

  // Repeat answered 409 KEY_COMMITTED (unanswered landing): first answer stands.
  let committedAttempts = 0;
  const afterCommitted = await writeUnderKey(
    (bounds) => {
      committedAttempts += 1;
      bounds.sent?.(statusChangeSent);
      if (committedAttempts === 1) return Promise.resolve(first);
      return Promise.reject(
        new ApiError(409, { code: IDEMPOTENCY_KEY_COMMITTED, error: "committed" })
      );
    },
    key,
    { carried: null, repeatOnce: hasUnwritten }
  );
  expect(committedAttempts).toBe(2);
  expect(afterCommitted).toEqual(first);

  // Repeat stopped by the signal while waiting to retry a transient 503: first answer stands.
  jest.useFakeTimers();
  try {
    const stop = new AbortController();
    let stoppedAttempts = 0;
    const pending = writeUnderKey(
      (bounds) => {
        stoppedAttempts += 1;
        bounds.sent?.(statusChangeSent);
        if (stoppedAttempts === 1) return Promise.resolve(first);
        return Promise.reject(new ApiError(503, { code: "SERVICE_BUSY", error: "busy" }));
      },
      key,
      { carried: null, repeatOnce: hasUnwritten, signal: stop.signal }
    );
    await settle();
    expect(stoppedAttempts).toBe(2);
    stop.abort();
    expect(await pending).toEqual(first);
  } finally {
    jest.useRealTimers();
  }
});

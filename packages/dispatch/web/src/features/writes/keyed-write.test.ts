import { expect, jest, spyOn, test } from "bun:test";
import {
  CHECK_STATES_UNSETTLED,
  IDEMPOTENCY_KEY_TTL_MS,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
} from "@legion/contracts/dispatch-api-constants";
import { settle } from "../../__tests__/fake-clock";
import { keyMinted } from "../../__tests__/kept-sends-harness";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { ApiError, api, NetworkError, type SentRequest, type WriteRequest } from "../../api/client";
import {
  doubtedNote,
  endedWithoutVerdict,
  FIRST_BACKOFF_MS,
  keyExpired,
  keySpent,
  leftOpenBy,
  MAX_BACKOFF_MS,
  OneRequestPerWriteError,
  refusedByDispatch,
  retryNote,
  SendExpiredError,
  SendInterruptedError,
  SendStoppedError,
  stoppedWriteNote,
  type Unseen,
  writeUnderKey,
} from "./keyed-write";
import { movedUnderKey } from "./moved-address";

const MINTED_AT = 1_700_000_000_000;
const V7_KEY = keyMinted(MINTED_AT);

test("a key is spent once Dispatch's whole key lifetime has passed since it was minted", () => {
  expect(keyExpired(V7_KEY, MINTED_AT + IDEMPOTENCY_KEY_TTL_MS)).toBe(true);
  expect(keyExpired(V7_KEY, MINTED_AT + IDEMPOTENCY_KEY_TTL_MS - 1)).toBe(false);
});

test("a key with no mint time is never spent", () => {
  const key = "3f2a8b1c-5d4e-4a7b-9c2d-0e1f2a3b4c5d";
  expect(keyExpired(key, MINTED_AT + 10 * IDEMPOTENCY_KEY_TTL_MS)).toBe(false);
});

test("a key is spent for what went out under it, never for a key that carried nothing", () => {
  const spent = keyMinted(MINTED_AT);
  const now = MINTED_AT + IDEMPOTENCY_KEY_TTL_MS;
  const sent: readonly SentRequest[] = [
    { method: "POST", path: "/api/v1/issues" },
    { method: "PATCH", path: "/api/v1/issues/CORE-1" },
    { method: "PUT", path: "/api/v1/me/state/CORE-1" },
    { method: "DELETE", path: "/api/v1/me/asks/ask-1/snooze" },
    { method: "PUT", path: "/api/v2/members/bob%40example.com" },
    { method: "DELETE", path: "/api/v2/me/github-account" },
    { method: "PUT", path: "/api/v2/settings/delivery" },
  ];
  expect(sent.filter((request) => keySpent(request, spent, now))).toEqual([
    { method: "POST", path: "/api/v1/issues" },
    { method: "PATCH", path: "/api/v1/issues/CORE-1" },
    { method: "PUT", path: "/api/v2/members/bob%40example.com" },
    { method: "DELETE", path: "/api/v2/me/github-account" },
  ]);
  expect(sent.filter((request) => keySpent(request, spent, now - 1))).toEqual([]);
  expect(keySpent(null, spent, now)).toBe(false);
});

test("a write whose key is older than the key's lifetime sends no attempt", async () => {
  let attempts = 0;
  const refusal = await writeUnderKey(
    () => {
      attempts += 1;
      return Promise.resolve({ key: "CORE-1" });
    },
    keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS),
    { carried: { method: "POST", path: "/api/v1/issues" } }
  ).catch((error: unknown) => error);
  expect(attempts).toBe(0);
  expect(refusal).toBeInstanceOf(SendExpiredError);
  expect(refusal).toBeInstanceOf(SendStoppedError);
});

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

const UNKEYED_PUT: SentRequest = { method: "PUT", path: "/api/v2/settings/delivery" };

async function verdictAfter(
  failures: readonly Error[],
  carried: SentRequest | null = null,
  request: SentRequest = UNKEYED_PUT
): Promise<boolean> {
  jest.useFakeTimers();
  try {
    let attempts = 0;
    const ended = writeUnderKey(
      ({ sent }) => {
        sent?.(request);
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

test("a refusal after an attempt the page had no answer to is no verdict that nothing was made", async () => {
  const badInput = () =>
    new ApiError(400, { code: "INVALID_INPUT", error: "restricted is not a boolean" });
  const lost = () => new NetworkError(UNKEYED_PUT.path, new TypeError("Failed to fetch"));
  const lapsed = () => new ApiError(401, { code: "UNAUTHORIZED", error: "sign in" });

  expect(await verdictAfter([badInput()])).toBe(true);
  expect(await verdictAfter([lapsed(), lapsed()])).toBe(true);
  expect(await verdictAfter([lost(), badInput()])).toBe(false);
  expect(
    await verdictAfter([lost(), badInput()], null, {
      method: "PUT",
      path: "/api/v2/projects/CORE/access",
    })
  ).toBe(true);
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
  expect(
    await verdictAfter([
      new ApiError(429, { code: "RATE_LIMITED", error: "slow down" }),
      new ApiError(404, { code: "ASK_NOT_FOUND", error: "no such ask" }),
    ])
  ).toBe(true);
  expect(await verdictAfter([lost(), lapsed(), lapsed()])).toBe(false);
});

test("a refusal in a try after an earlier try sent under the key is no verdict that nothing was made", async () => {
  const lapsed = () => new ApiError(401, { code: "UNAUTHORIZED", error: "sign in" });
  expect(
    await verdictAfter(
      [new ApiError(400, { code: "INVALID_INPUT", error: "restricted is not a boolean" })],
      UNKEYED_PUT
    )
  ).toBe(false);
  expect(await verdictAfter([lapsed(), lapsed()], UNKEYED_PUT)).toBe(false);
});

for (const [code, error, passing] of [
  [CHECK_STATES_UNSETTLED, "the check states are not all published yet", "DATABASE_BUSY"],
  ["REWRITE_NO_MODEL", "this deployment sets no model group for Rewrite", "SHUTTING_DOWN"],
] as const) {
  test(`writeUnderKey stops after one attempt on 503 ${code} and retries a 503 ${passing}`, async () => {
    const final = new ApiError(503, { code, error });
    let attempts = 0;
    const refusal = await writeUnderKey(
      () => {
        attempts += 1;
        return attempts === 1 ? Promise.reject(final) : Promise.resolve({ key: "CORE-1" });
      },
      keyMinted(Date.now()),
      { carried: null }
    ).catch((ended: unknown) => ended);
    expect(attempts).toBe(1);
    expect(refusal).toBe(final);

    jest.useFakeTimers();
    try {
      let busy = 0;
      const ended = writeUnderKey(
        () => {
          busy += 1;
          return busy === 1
            ? Promise.reject(new ApiError(503, { code: passing, error: "for a moment" }))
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
}

test("503 ISSUE_CHECKS_UNREADABLE ends the write with the server's refusal before backoff", async () => {
  const unreadable = new ApiError(503, {
    code: "ISSUE_CHECKS_UNREADABLE",
    error: "Dispatch could not read the issue's checks.",
  });
  const stop = new AbortController();
  let attempts = 0;
  let refusal: unknown;
  jest.useFakeTimers();
  const ended = writeUnderKey(
    () => {
      attempts += 1;
      return Promise.reject(unreadable);
    },
    keyMinted(Date.now()),
    { carried: null, signal: stop.signal }
  ).catch((error: unknown) => {
    refusal = error;
  });
  try {
    await settle();
    const beforeBackoff = refusal;
    jest.advanceTimersByTime(FIRST_BACKOFF_MS);
    await settle();
    expect(attempts).toBe(1);
    expect(beforeBackoff).toBe(unreadable);
    expect(refusedByDispatch(beforeBackoff)).toBe(true);
  } finally {
    stop.abort();
    await ended;
    jest.useRealTimers();
  }
});

test.each(["ISSUE_CHECKS_CHANGED", "UNAVAILABLE"])(
  "503 %s retries after the first backoff",
  async (code) => {
    const stop = new AbortController();
    let attempts = 0;
    jest.useFakeTimers();
    const ended = writeUnderKey(
      () => {
        attempts += 1;
        return attempts === 1
          ? Promise.reject(new ApiError(503, { code, error: "try again" }))
          : Promise.resolve({ key: "CORE-1" });
      },
      keyMinted(Date.now()),
      { carried: null, signal: stop.signal }
    ).catch((error: unknown) => error);
    try {
      await settle();
      expect(attempts).toBe(1);
      jest.advanceTimersByTime(FIRST_BACKOFF_MS);
      await settle();
      expect(attempts).toBe(2);
      expect(await ended).toEqual({ key: "CORE-1" });
    } finally {
      stop.abort();
      await ended;
      jest.useRealTimers();
    }
  }
);

const bodySave = {
  body: { body: "Beta" },
  ifMatch: '"4"',
  method: "PUT",
  path: "/api/v2/comments/comment-1/body",
} as const;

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
  }).toEqual({
    afterLost:
      "Dispatch has not confirmed this change: it may have been made. Retry sends it again. If " +
      "you retry within 24 hours of the first try, Dispatch makes this change only once. After 24 " +
      "hours, a Retry is a new write, so check first that nobody has made a newer change.",
    first: true,
    refused: false,
  });
});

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

test("a spent key stops a write that sends it and lets one that does not through", async () => {
  const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
  let attempts = 0;
  const answer = await writeUnderKey(
    () => {
      attempts += 1;
      return Promise.resolve({ seq: 2 });
    },
    spent,
    { carried: { method: "PUT", path: "/api/v1/me/state/CORE-1" } }
  );
  expect(attempts).toBe(1);
  expect(answer).toEqual({ seq: 2 });

  const endings: Record<string, string> = {};
  for (const [name, carried] of Object.entries({
    comment: { method: "POST", path: "/api/v2/issues/CORE-1/comments" },
    "member's kind": { method: "PUT", path: "/api/v2/members/bob%40example.com" },
  } as const)) {
    const refusal = await writeUnderKey(() => Promise.resolve({}), spent, { carried }).catch(
      (error: unknown) => error
    );
    expect(refusal, name).toBeInstanceOf(SendExpiredError);
    endings[name] = (refusal as Error).message;
  }
  expect(endings).toEqual({
    comment:
      "Dispatch has not confirmed your message: it may have been delivered. The first try is 24 " +
      "hours old or more, so a Retry is a new write. It can be delivered a second time if the " +
      "first try was.",
    "member's kind":
      "Dispatch has not confirmed this change: it may have been made. The first try is 24 hours " +
      "old or more, so a Retry is a new write. Check first that nobody has made a newer change.",
  });
});

test.each([
  ["DELETE", "/api/v2/projects/CORE/architecture-sources/legion/arch", "SOURCE_NOT_FOUND", "done"],
  ["DELETE", "/api/v2/projects/CORE/architecture-sources/legion/arch", "PROJECT_NOT_FOUND", 404],
  ["DELETE", "/api/v2/projects/CORE/access/persons/bob%40example.com", "PROJECT_NOT_FOUND", 404],
  ["DELETE", "/api/v1/artifacts/artifact-1/pins/pin-1", "ARTIFACT_NOT_FOUND", 404],
  ["PUT", "/api/v1/artifacts/artifact-1", "ARTIFACT_NOT_FOUND", 404],
  ["DELETE", "/api/v2/artifacts/artifact-1", "ARTIFACT_NOT_FOUND", "done"],
  ["PATCH", "/api/v2/artifacts/artifact-1", "ARTIFACT_NOT_FOUND", 404],
] as const)(
  "a %s %s sent again after a lost answer and answered 404 %s is decided by its route",
  async (method, path, code, expected) => {
    jest.useFakeTimers();
    try {
      const answers = [
        new NetworkError(path, new TypeError("Failed to fetch")),
        new ApiError(404, { code, error: "not found" }),
      ];
      const ended = writeUnderKey(
        ({ sent }) => {
          sent?.({ method, path });
          return Promise.reject(answers.shift());
        },
        keyMinted(Date.now()),
        { carried: null }
      ).then(
        (answer) => (answer === null ? "done" : answer),
        (error: unknown) => (error instanceof ApiError ? error.status : error)
      );
      await settle();
      jest.advanceTimersByTime(MAX_BACKOFF_MS);
      expect(await ended).toBe(expected);
    } finally {
      jest.useRealTimers();
    }
  }
);

async function stoppedAfterALostAnswer(request: WriteRequest, unseen?: Unseen): Promise<Error> {
  jest.useFakeTimers();
  try {
    const stop = new AbortController();
    const ended = writeUnderKey(
      ({ sent }) => {
        sent?.(request);
        return Promise.reject(new NetworkError(request.path, new TypeError("Failed to fetch")));
      },
      keyMinted(Date.now()),
      { carried: null, signal: stop.signal, unseen }
    ).catch((error: unknown) => error);
    await settle();
    stop.abort();
    const stopped = await ended;
    if (!(stopped instanceof SendStoppedError)) throw new Error("the write did not stop");
    return stopped;
  } finally {
    jest.useRealTimers();
  }
}

test("a stopped PUT or DELETE promises one change only where it went under its key", async () => {
  const noteOf = async (method: "DELETE" | "PUT", path: string, unseen?: Unseen) =>
    stoppedWriteNote("the change", "made", {
      method,
      stopped: await stoppedAfterALostAnswer({ method, path }, unseen),
    });
  const oneChange =
    "Dispatch has not confirmed the change: it may have been made. Retry sends it again. If you " +
    "retry within 24 hours of the first try, Dispatch makes this change only once. After 24 " +
    "hours, a Retry is a new write, so check first that nobody has made a newer change.";
  const noPromise =
    "Dispatch has not confirmed the change: it may have been made. A Retry sends the same change " +
    "again, which is the same however often it is made.";
  const twice =
    "Dispatch has not confirmed the change: it may have been made. A Retry can make this change a " +
    "second time, so check first that nobody has made a newer change.";
  expect({
    "a deletion": await noteOf("DELETE", "/api/v2/projects/CORE/architecture-sources/acme/infra"),
    "a setting whose route reads no key": await noteOf("PUT", "/api/v2/settings/delivery"),
    "a v1 setting": await noteOf("PUT", "/api/v1/me/state/CORE-1"),
    "an access row": await noteOf("PUT", "/api/v2/projects/CORE/access"),
    "an access row that also went under an earlier key": await noteOf(
      "PUT",
      "/api/v2/projects/CORE/access",
      "elsewhere"
    ),
  }).toEqual({
    "a deletion": oneChange,
    "a setting whose route reads no key": noPromise,
    "a v1 setting": noPromise,
    "an access row": oneChange,
    "an access row that also went under an earlier key": twice,
  });

  const ownWords = async (path: string) =>
    (await stoppedAfterALostAnswer({ method: "PUT", path })).message;
  expect({
    "a setting whose route reads no key": await ownWords("/api/v2/settings/delivery"),
    "an access row": await ownWords("/api/v2/projects/CORE/access"),
  }).toEqual({
    "a setting whose route reads no key": noPromise.replace("the change", "this change"),
    "an access row": oneChange.replace("the change", "this change"),
  });
});

test("each kind of stopped write's sentence, and each Retry's promise, reads as written here", () => {
  const stopped = new SendStoppedError();
  expect({
    "a control that is a press of its own": stoppedWriteNote("the new issue", "made", {
      anew: "Pressing Make a new issue again sends it as a new create.",
      stopped: new SendStoppedError(),
    }),
    "a press of its own, refused after a try with no answer": doubtedNote(
      leftOpenBy(refusedBeforeKey(), "under-key"),
      "the new issue",
      "made",
      "Pressing Make a new issue again sends it as a new create."
    ),
    "a press of its own, refused": doubtedNote(
      refusedBeforeKey(),
      "the new issue",
      "made",
      "Again."
    ),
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
    "a Retry of a PUT under a key that ran out": stoppedWriteNote("the access change", "saved", {
      method: "PUT",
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
    "a press of its own, refused after a try with no answer":
      "Dispatch has not confirmed the new issue: it may have been made. Dispatch's last answer: " +
      '"This attempt was forbidden". Pressing Make a new issue again sends it as a new create.',
    "a press of its own, refused": undefined,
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
    "a Retry of a PUT under a key that ran out":
      "Dispatch has not confirmed the access change: it may have been saved. The first try is 24 " +
      "hours old or more, so a Retry is a new write. Check first that nobody has made a newer " +
      "change.",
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

for (const [what, meanwhile, roots, ending] of [
  ["goes on to its new address", "nothing", ["/api/v1", "/api/v2"], undefined],
  ["stays unsent where the person has pressed Stop trying", "stop", ["/api/v1"], SendStoppedError],
  ["stays unsent where its key has passed its day", "day", ["/api/v1"], SendExpiredError],
] as const) {
  test(`a kept write whose first address has ended ${what}`, async () => {
    const path = "/api/v1/issues/CORE-1/comments";
    const request = movedUnderKey({ body: { body: "Kept." }, method: "POST", path }, V7_KEY);
    const stop = new AbortController();
    const now = jest.spyOn(Date, "now").mockReturnValue(MINTED_AT + 1_000);
    const asked: string[] = [];
    const fetched = spyOn(globalThis, "fetch").mockImplementation((async (input: RequestInfo) => {
      asked.push(new URL(String(input), "http://dispatch.test").pathname);
      if (asked.length > 1) return Response.json({ id: "comment-1" }, { status: 201 });
      if (meanwhile === "stop") stop.abort();
      if (meanwhile === "day") now.mockReturnValue(MINTED_AT + IDEMPOTENCY_KEY_TTL_MS);
      return Response.json({ code: "API_V1_ENDED", error: "ended" }, { status: 410 });
    }) as typeof fetch);
    try {
      const ended = await writeUnderKey((bounds) => api.send(request, bounds), V7_KEY, {
        carried: { method: "POST", path },
        signal: stop.signal,
      }).catch((error: unknown) => error);
      expect(asked).toEqual(roots.map((root) => `${root}/issues/CORE-1/comments`));
      if (ending === undefined) expect(ended).toEqual({ id: "comment-1" });
      else {
        expect(ended).toBeInstanceOf(ending);
        expect(endedWithoutVerdict(ended)).toBe(true);
      }
    } finally {
      now.mockRestore();
      fetched.mockRestore();
    }
  });
}

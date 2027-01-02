import { expect, spyOn, test } from "bun:test";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { type Receipt, receiptSchema, type Selection } from "../../shared/contract";
import { readActivity, subscribeWarming, untilWarm, warmingNotice } from "./api";

const selection = {
  scope: { kind: "project", project: "TEST" },
  window: { from: "2025-01-01T00:00:00Z", to: "2025-01-02T00:00:00Z" },
} satisfies Selection;
const receipt: Receipt = {
  ...selection,
  label: "TEST",
  generation: "example-generation",
  publishedAt: "2025-01-02T00:00:00Z",
  coverage: [{ source: "example", host: null, through: null, state: "unknown", detail: null }],
  refreshError: null,
};
const schema = z.strictObject({ receipt: receiptSchema });
const words =
  "Activity is building its first data set after a restart. Step 9 of 15: reading coverage. It started 6 minutes ago. This page loads when the data set is ready.";

test("while the service builds its first data set, the page shows the server's words", async () => {
  const responses = [
    Response.json(
      { error: { code: "warming", message: words } },
      { status: 503, headers: { "Retry-After": "1" } }
    ),
    Response.json({ receipt }),
  ];
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => responses.shift() ?? Response.json({ receipt }), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  const seen: (string | null)[] = [];
  const stop = subscribeWarming(() => seen.push(warmingNotice()));
  try {
    expect(warmingNotice()).toBeNull();
    const read = readActivity("/api/example", schema, selection, new AbortController().signal);
    await until("the notice to show", () => warmingNotice() === words);
    expect(await read).toEqual({ receipt });
    expect(warmingNotice()).toBeNull();
    expect(seen).toEqual([words, null]);
  } finally {
    stop();
    fetch.mockRestore();
  }
});

test("a read that the service answered just before its first data set was published tries again", async () => {
  const building =
    "Activity is preparing its first data set. This page loads when the data set is ready.";
  const responses = [
    Response.json(
      { error: { code: "model_building", message: building } },
      { status: 503, headers: { "Retry-After": "1" } }
    ),
    Response.json({ receipt }),
  ];
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => responses.shift() ?? Response.json({ receipt }), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  const seen: (string | null)[] = [];
  const stop = subscribeWarming(() => seen.push(warmingNotice()));
  try {
    const read = readActivity("/api/example", schema, selection, new AbortController().signal);
    expect(await read).toEqual({ receipt });
    expect(fetch).toHaveBeenCalledTimes(2);
    expect(seen).toEqual([building, null]);
  } finally {
    stop();
    fetch.mockRestore();
  }
});

test("a cancelled wait clears the notice", async () => {
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async () =>
        Response.json(
          { error: { code: "warming", message: words } },
          { status: 503, headers: { "Retry-After": "30" } }
        ),
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  const controller = new AbortController();
  try {
    const read = readActivity("/api/example", schema, selection, controller.signal);
    await until("the notice to show", () => warmingNotice() === words);
    controller.abort();
    await read.catch(() => undefined);
    expect(warmingNotice()).toBeNull();
  } finally {
    fetch.mockRestore();
  }
});

const warmingAt = (step: string) =>
  Response.json(
    { error: { code: "warming", message: `Activity is preparing its first data set. ${step}` } },
    { status: 503, headers: { "Retry-After": "1" } }
  );

/** A fetch that answers each path from its own list; an answer that is a promise waits on it,
 * and the request's signal ends that wait as a real fetch's does. */
function answers(byPath: Record<string, (Response | Promise<Response>)[]>) {
  const calls: Record<string, number> = {};
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(
      async (input: string | URL | Request, init?: RequestInit) => {
        const path = new URL(String(input), "http://127.0.0.1").pathname;
        calls[path] = (calls[path] ?? 0) + 1;
        const answer = byPath[path]?.shift();
        if (answer === undefined) throw new Error(`No answer is left for ${path}.`);
        const signal = init?.signal;
        if (!signal) return answer;
        signal.throwIfAborted();
        const aborted = Promise.withResolvers<never>();
        const abort = () => aborted.reject(signal.reason);
        signal.addEventListener("abort", abort, { once: true });
        try {
          return await Promise.race([answer, aborted.promise]);
        } finally {
          signal.removeEventListener("abort", abort);
        }
      },
      { preconnect: globalThis.fetch.preconnect }
    )
  );
  return { fetch, calls: (path: string) => calls[path] ?? 0 };
}

test("the notice shows the words most recently received among the waiting reads", async () => {
  const third = Promise.withResolvers<Response>();
  const never = Promise.withResolvers<Response>();
  const { fetch, calls } = answers({
    "/api/first": [warmingAt("Step 4."), warmingAt("Step 9."), third.promise],
    "/api/second": [warmingAt("Step 5."), never.promise],
  });
  const second = new AbortController();
  try {
    const first = readActivity("/api/first", schema, selection, new AbortController().signal);
    await until("the first read's words", () => warmingNotice()?.endsWith("Step 4.") === true);
    const waiting = readActivity("/api/second", schema, selection, second.signal);
    await until("the second read's words", () => warmingNotice()?.endsWith("Step 5.") === true);
    // The first read's next answer is the newest words, though that read began first.
    await until("the first read to ask a third time", () => calls("/api/first") === 3);
    expect(warmingNotice()).toEndWith("Step 9.");
    third.resolve(Response.json({ receipt }));
    expect(await first).toEqual({ receipt });
    // The second read still waits, so its words show again.
    expect(warmingNotice()).toEndWith("Step 5.");
    second.abort();
    await waiting.catch(() => undefined);
    expect(warmingNotice()).toBeNull();
  } finally {
    second.abort();
    third.resolve(Response.json({ receipt }));
    fetch.mockRestore();
  }
});

test("a read replaces its warming words when its answer says busy, and says that it has not started", async () => {
  const busy = Response.json(
    { error: { code: "busy", message: "Try again." } },
    { status: 503, headers: { "Retry-After": "1" } }
  );
  const later = Promise.withResolvers<Response>();
  const { fetch, calls } = answers({ "/api/example": [warmingAt("Step 4."), busy, later.promise] });
  try {
    const read = readActivity("/api/example", schema, selection, new AbortController().signal);
    await until("the read's words", () => warmingNotice()?.endsWith("Step 4.") === true);
    // The read waits on "busy" now: it no longer says warming, and says that it has not started.
    await until("the read to ask a third time", () => calls("/api/example") === 3);
    expect(warmingNotice()).not.toContain("Step 4.");
    expect(warmingNotice()).toEndWith(
      "The server is busy, so this read has not started. This page asks again in 1 s."
    );
    later.resolve(Response.json({ receipt }));
    expect(await read).toEqual({ receipt });
  } finally {
    later.resolve(Response.json({ receipt }));
    fetch.mockRestore();
  }
});

test("a read with its own onWarming gets its words and then null, and the shell's notice does not show them", async () => {
  const { fetch } = answers({ "/api/example": [warmingAt("Step 4."), Response.json({ receipt })] });
  const got: (string | null)[] = [];
  try {
    const response = await untilWarm("/api/example", {
      signal: new AbortController().signal,
      onWarming: (words) => {
        got.push(words);
        // The shell's notice stays empty while the read waits.
        expect(warmingNotice()).toBeNull();
      },
    });
    expect(await response.json()).toEqual({ receipt });
    expect(got).toEqual(["Activity is preparing its first data set. Step 4.", null]);
    expect(warmingNotice()).toBeNull();
  } finally {
    fetch.mockRestore();
  }
});

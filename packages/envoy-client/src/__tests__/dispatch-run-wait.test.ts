import { afterEach, expect, jest, test } from "bun:test";
import type { CommentWriteResponse, EditArtifactResponse } from "@legion/contracts/dispatch-api";
import { IDEMPOTENCY_KEY_IN_FLIGHT } from "@legion/contracts/dispatch-api-constants";
import { hang, keyedLayer, keyInFlight } from "../../test/keyed-layer";
import { routeAnswer } from "../../test/route-answers";
import { bearerCredential } from "../bearer";
import {
  DISPATCH_IN_PROCESS_DEADLINE_MS,
  DISPATCH_TOOL_DEADLINE_MS,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  type DispatchRunWait,
  type DispatchWriteRetry,
  DispatchWriteUnsettledError,
  stillRunningText,
} from "../dispatch-http";

// Dispatch runs a keyed write to its end whatever the client does, for up to its run limit, and
// renews the run's lease until that limit and no further: by the run limit and one lease after the
// attempt that could have started the run (`DISPATCH_WRITE_RETRY.runWithinMs`), the key holds the
// run's answer or has been released.
const { runWithinMs } = DISPATCH_WRITE_RETRY;

afterEach(() => jest.useRealTimers());

const actor = { kind: "session" as const, id: "session-1" };
const comment = { body: "Shipped.", actor };
const posted = routeAnswer<CommentWriteResponse>("POST /api/v1/issues/{key}/comments", {
  id: "comment-1",
  issue_key: "DSP-1",
  body: "Shipped.",
});

function replayed(): Response {
  return Response.json(posted, { status: 201, headers: { "Idempotency-Replayed": "?1" } });
}

/**
 * The production pacing on Bun's fake clock, which holds the client's deadlines as well as its
 * pauses: each pause, and each attempt Dispatch never answers (`stall`), moves the clock a second
 * at a time until it ends or its signal does, as a real wait would.
 */
function fakePacing() {
  jest.useFakeTimers();
  const started = performance.now();
  const advance = (ms: number, signal?: AbortSignal | null) => {
    for (let left = ms; left > 0 && !signal?.aborted; left -= 1_000) {
      jest.advanceTimersByTime(Math.min(1_000, left));
    }
  };
  const retry: DispatchWriteRetry = {
    ...DISPATCH_WRITE_RETRY,
    pause: async (ms, signal) => {
      advance(ms, signal);
      signal.throwIfAborted();
    },
  };
  const stall = (signal: AbortSignal | null | undefined): Promise<Response> => {
    advance(DISPATCH_WRITE_RETRY.silenceMs, signal);
    return hang(signal);
  };
  return { retry, advance, stall, elapsed: () => performance.now() - started };
}

// A write Dispatch answers 409 KEY_IN_FLIGHT for longer than the client's own minute is asked
// under its one key until the run's stored answer comes back, and its maker is told once that it
// waits, for how long at most. Stopping at the minute would report a write that lands as one that
// may or may not have taken effect.
test("collect a still-running write's stored answer after 70 s, past the default deadline", async () => {
  const { retry, elapsed } = fakePacing();
  const keys: string[] = [];
  const waits: DispatchRunWait[] = [];
  const fetchImpl = keyedLayer(async (_input, init) => {
    keys.push(new Headers(init?.headers).get("Idempotency-Key") ?? "");
    return elapsed() < 70_000 ? keyInFlight() : replayed();
  }) as typeof fetch;
  const dispatch = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("secret"),
    fetchImpl,
    {
      writeRetry: retry,
      onRunWait: (wait) => waits.push(wait),
    }
  );

  const answer = await dispatch.comment("DSP-1", comment).then(
    (value) => ({ value }),
    (error: Error) => ({ error: error.message, elapsed: elapsed() })
  );

  expect(answer).toEqual({ value: posted });
  expect(elapsed()).toBeGreaterThan(DISPATCH_TOOL_DEADLINE_MS);
  expect(new Set(keys)).toEqual(new Set([keys[0] as string]));
  expect(waits).toHaveLength(1);
  expect(waits[0]).toMatchObject({ key: keys[0], toldRunning: true });
  expect(waits[0]?.withinMs).toBeGreaterThan(DISPATCH_TOOL_DEADLINE_MS);
  expect(waits[0]?.withinMs).toBeLessThanOrEqual(runWithinMs + DISPATCH_WRITE_RETRY.silenceMs);
});

// An attempt cut off for silence may have started a run Dispatch never said it holds: the write
// waits for it as well, and its maker is told the write may be running, not that it is.
test("collect a stored answer past the default deadline after a silent first attempt", async () => {
  const { retry, stall, elapsed } = fakePacing();
  const keys: string[] = [];
  const waits: DispatchRunWait[] = [];
  const fetchImpl = keyedLayer(async (_input, init) => {
    keys.push(new Headers(init?.headers).get("Idempotency-Key") ?? "");
    if (keys.length === 1) return stall(init?.signal);
    return elapsed() < 70_000 ? keyInFlight() : replayed();
  }) as typeof fetch;
  const dispatch = new DispatchClient(
    "http://dispatch.test",
    bearerCredential("secret"),
    fetchImpl,
    {
      writeRetry: retry,
      onRunWait: (wait) => waits.push(wait),
    }
  );

  await expect(dispatch.comment("DSP-1", comment)).resolves.toEqual(posted);

  expect(elapsed()).toBeGreaterThan(DISPATCH_TOOL_DEADLINE_MS);
  expect(new Set(keys)).toEqual(new Set([keys[0] as string]));
  expect(waits).toHaveLength(1);
  expect(waits[0]).toMatchObject({ key: keys[0], toldRunning: false });
});

// A multi-step command shares the first write's finite extension. Neither a later read nor
// another running write can renew the client, and an expired client sends nothing else.
test.each(["read", "write"] as const)(
  "a later %s shares the first run wait's deadline without renewing it",
  async (following) => {
    const { retry, advance, elapsed } = fakePacing();
    let first = true;
    let firstDeadline = 0;
    let requests = 0;
    const waits: DispatchRunWait[] = [];
    const fetchImpl = keyedLayer(async (_input, init) => {
      init?.signal?.throwIfAborted();
      requests++;
      if (first) return elapsed() < 70_000 ? keyInFlight() : replayed();
      if (following === "write") return keyInFlight();
      advance(2 * runWithinMs, init?.signal);
      return hang(init?.signal);
    }) as typeof fetch;
    const dispatch = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      {
        writeRetry: retry,
        onRunWait: (wait) => {
          if (waits.length === 0) firstDeadline = elapsed() + wait.withinMs;
          waits.push(wait);
        },
      }
    );

    await expect(dispatch.comment("DSP-1", comment)).resolves.toEqual(posted);
    first = false;
    const beforeFollowing = requests;
    const error = await (following === "read"
      ? dispatch.getArtifact("doc-1")
      : dispatch.comment("DSP-1", comment)
    ).catch((error: unknown) => error);

    expect(elapsed()).toBeGreaterThan(DISPATCH_TOOL_DEADLINE_MS);
    expect(elapsed()).toBeLessThanOrEqual(firstDeadline);
    expect(requests).toBeGreaterThan(beforeFollowing);
    expect(error).toMatchObject(
      following === "read"
        ? { name: "TimeoutError" }
        : { running: { told: true }, last: { name: "TimeoutError" } }
    );
    const sent = requests;
    await expect(dispatch.getArtifact("doc-1")).rejects.toMatchObject({ name: "TimeoutError" });
    expect(requests).toBe(sent);
  }
);

// Sharing the default extension must not bypass the caller's cancellation, either during the
// run wait or on a later request. Named deadlines likewise remain absolute for later requests.
test.each(["caller signal", "named deadline"] as const)(
  "the shared run wait never extends a %s",
  async (stop) => {
    const { retry, elapsed } = fakePacing();
    const controller = new AbortController();
    const cancelled = new Error("the caller stopped");
    let requests = 0;
    const fetchImpl = keyedLayer(async (_input, init) => {
      init?.signal?.throwIfAborted();
      requests++;
      return keyInFlight();
    }) as typeof fetch;
    const dispatch = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      {
        writeRetry: retry,
        ...(stop === "named deadline"
          ? { deadlineMs: DISPATCH_IN_PROCESS_DEADLINE_MS }
          : { signal: controller.signal }),
      }
    );
    if (stop === "caller signal") {
      setTimeout(() => controller.abort(cancelled), 30_000);
    }

    const error = await dispatch.comment("DSP-1", comment).catch((error: unknown) => error);

    expect(elapsed()).toBeLessThanOrEqual(DISPATCH_IN_PROCESS_DEADLINE_MS);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    const sent = requests;
    const later = await dispatch.getArtifact("doc-1").catch((error: unknown) => error);
    if (stop === "caller signal") {
      expect(error).toMatchObject({ last: cancelled });
      expect(later).toBe(cancelled);
    } else {
      expect(error).toMatchObject({ running: { told: true } });
      expect(later).toMatchObject({ name: "TimeoutError" });
    }
    expect(requests).toBe(sent);
  }
);

// Past the window no run can hold the key, so a write still answered 409 KEY_IN_FLIGHT ends
// unsettled there, with no deadline of the client's ending it first. The window counts from the
// latest attempt Dispatch did not answer KEY_IN_FLIGHT when the write entered the wait, the one
// that can have started the run; the first attempt stands in where Dispatch answered every one so,
// since an earlier call under the key started the run then.
test.each([
  { from: "the first ask", before: 0, first: [] as string[] },
  { from: "a silent ask 30 s into the client's life", before: 30_000, first: ["silent"] },
  { from: "a silent ask after a 503", before: 0, first: ["503", "silent"] },
])(
  "an endless KEY_IN_FLIGHT is asked until the run window after $from, and no later",
  async (row) => {
    const { retry, stall, advance, elapsed } = fakePacing();
    const asked: number[] = [];
    const keys = new Set<string>();
    const fetchImpl = keyedLayer(async (_input, init) => {
      const first = row.first[asked.length];
      asked.push(elapsed());
      keys.add(new Headers(init?.headers).get("Idempotency-Key") ?? "");
      if (first === "silent") return stall(init?.signal);
      if (first === "503") {
        return Response.json(
          { code: "UNAVAILABLE", error: "the database is restarting" },
          { status: 503 }
        );
      }
      return keyInFlight();
    }) as typeof fetch;
    const dispatch = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      {
        writeRetry: retry,
      }
    );
    advance(row.before);

    const error = await dispatch.comment("DSP-1", comment).catch((error: unknown) => error);

    const bound = (asked[Math.max(0, row.first.indexOf("silent"))] ?? Number.NaN) + runWithinMs;
    expect(keys.size).toBe(1);
    // Asked to within one pause of the window's end, past the client's minute, and never after it.
    expect(asked.at(-1)).toBeGreaterThan(bound - retry.runPauseMs);
    expect(Math.max(...asked)).toBeLessThanOrEqual(bound);
    expect(elapsed()).toBeLessThanOrEqual(bound);
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({
      running: undefined,
      last: expect.objectContaining({ code: IDEMPOTENCY_KEY_IN_FLIGHT }),
    });
  }
);

// A caller inside an agent's process names a deadline of its own, since an agent's turn or a
// queue of the session's writes waits on its write. That deadline ends a write Dispatch may still
// be running at the minute, as still running rather than failed, naming its key, and the same
// request under that key collects the outcome once Dispatch's run ends. It is told running only
// where Dispatch said so with a 409 KEY_IN_FLIGHT; silence alone says the write may be running.
test.each([
  { how: "KEY_IN_FLIGHT", silent: (_ask: number) => false, told: true },
  { how: "silence", silent: (_ask: number) => true, told: false },
  { how: "silence then KEY_IN_FLIGHT", silent: (ask: number) => ask === 1, told: true },
])(
  "a named minute ends $how as still running, and the same key collects the outcome",
  async (row) => {
    const { retry, stall, elapsed } = fakePacing();
    const keys: string[] = [];
    let ended = false;
    const edited = routeAnswer<EditArtifactResponse>("POST /api/v1/artifacts/{id}/edits", {
      applied: 1,
    });
    const fetchImpl = keyedLayer(async (_input, init) => {
      keys.push(new Headers(init?.headers).get("Idempotency-Key") ?? "");
      if (ended) return Response.json(edited, { headers: { "Idempotency-Replayed": "?1" } });
      return row.silent(keys.length) ? stall(init?.signal) : keyInFlight();
    }) as typeof fetch;
    const options = { deadlineMs: DISPATCH_IN_PROCESS_DEADLINE_MS, writeRetry: retry };
    const key = "caller-rec.0123abcd";
    const edit = { ops: [{ op: "insert" as const, markdown: "A line.", after: "end" }], actor };

    const error = await new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      options
    )
      .docEdit("doc-1", edit, key)
      .catch((error: unknown) => error);

    expect(elapsed()).toBe(DISPATCH_IN_PROCESS_DEADLINE_MS);
    expect(new Set(keys)).toEqual(new Set([key]));
    expect(error).toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ key, running: { told: row.told } });
    expect((error as Error).message).toContain(`${stillRunningText(row.told)} on Dispatch`);
    expect((error as Error).message).toContain(key);

    // Dispatch's run ends, and the same request under the same key is answered its outcome.
    ended = true;
    await expect(
      new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl,
        options
      ).docEdit("doc-1", edit, key)
    ).resolves.toEqual(edited);
    expect(keys.at(-1)).toBe(key);
  }
);

// A call that writes nothing (a conversion, a related-item check, a dry run), with a body under a
// megabyte, keeps only the in-flight asking while Dispatch may still be working on an attempt it
// got. Answered 409 KEY_IN_FLIGHT, the call asks under its key every 3 s at most until 55 s and
// collects an answer that comes inside that time. It never extends the client's deadline and
// tells its maker of no run wait.
const writingNothing = [
  {
    name: "a round trip",
    call: (dispatch: DispatchClient) => dispatch.markdownRoundTrip("# Notes\n"),
    answer: { markdown: "# Notes\n" },
    result: "# Notes\n",
  },
  {
    name: "a related-item check",
    call: (dispatch: DispatchClient) => dispatch.related("DSP", { title: "Retry webhooks" }),
    answer: { outcome: "none", search: "meaning_and_keywords", related: [] },
    result: { outcome: "none", search: "meaning_and_keywords", related: [] },
  },
];

test.each(writingNothing)(
  "$name still running at 41 s is asked every 3 s and collected, inside the client's deadline",
  async (row) => {
    const { retry, advance, elapsed } = fakePacing();
    const asked: number[] = [];
    const keys = new Set<string>();
    const waits: DispatchRunWait[] = [];
    const fetchImpl = keyedLayer(async (_input, init) => {
      init?.signal?.throwIfAborted();
      asked.push(elapsed());
      keys.add(new Headers(init?.headers).get("Idempotency-Key") ?? "");
      return elapsed() < 41_000 ? keyInFlight() : Response.json(row.answer);
    }) as typeof fetch;
    const dispatch = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      {
        writeRetry: retry,
        onRunWait: (wait) => waits.push(wait),
      }
    );

    await expect(row.call(dispatch)).resolves.toEqual(row.result);

    expect(keys.size).toBe(1);
    expect(asked.at(-1)).toBeGreaterThanOrEqual(41_000);
    const gaps = asked.slice(1).map((at, index) => at - (asked[index] ?? at));
    expect(Math.max(...gaps)).toBeLessThanOrEqual(retry.inFlightPauseMs);
    expect(waits).toEqual([]);
    // The client's deadline is still its own 60 s: a read past it sends nothing.
    const sent = asked.length;
    advance(DISPATCH_TOOL_DEADLINE_MS - elapsed() + 1_000);
    await expect(dispatch.getArtifact("doc-1")).rejects.toMatchObject({ name: "TimeoutError" });
    expect(asked).toHaveLength(sent);
  }
);

test.each(writingNothing)(
  "$name answered KEY_IN_FLIGHT throughout stops asking at 55 s, with no run-wait notice",
  async (row) => {
    const { retry, elapsed } = fakePacing();
    const asked: number[] = [];
    const waits: DispatchRunWait[] = [];
    const fetchImpl = keyedLayer(async (_input, init) => {
      init?.signal?.throwIfAborted();
      asked.push(elapsed());
      return keyInFlight();
    }) as typeof fetch;
    const dispatch = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl,
      {
        writeRetry: retry,
        onRunWait: (wait) => waits.push(wait),
      }
    );

    const error = await row.call(dispatch).catch((error: unknown) => error);

    expect(asked.at(-1)).toBeGreaterThan(retry.inFlightWithinMs - retry.inFlightPauseMs);
    expect(Math.max(...asked)).toBeLessThanOrEqual(retry.inFlightWithinMs);
    expect(elapsed()).toBeLessThan(DISPATCH_TOOL_DEADLINE_MS);
    expect(waits).toEqual([]);
    expect(error).not.toBeInstanceOf(DispatchWriteUnsettledError);
    expect(error).toMatchObject({ code: IDEMPOTENCY_KEY_IN_FLIGHT });
  }
);

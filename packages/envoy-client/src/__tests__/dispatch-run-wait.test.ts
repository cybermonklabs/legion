import { afterEach, expect, jest, test } from "bun:test";
import {
  type CommentWriteResponse,
  type EditArtifactResponse,
  IDEMPOTENCY_KEY_IN_FLIGHT,
} from "@legion/contracts";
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
} from "../dispatch-http";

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

function heldKeyReply(init?: RequestInit): Response {
  const key = new Headers(init?.headers).get("Idempotency-Key");
  if (key === null) throw new Error("the held request sent no key");
  const answer = keyInFlight();
  answer.headers.set("Idempotency-Key", key);
  return answer;
}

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

// If this test fails because it is brittle, delete it.
test("collect a receipt after a held-key wait past the default deadline", async () => {
  const { retry, elapsed } = fakePacing();
  const keys: string[] = [];
  const waits: DispatchRunWait[] = [];
  const fetchImpl = keyedLayer(async (_input, init) => {
    keys.push(new Headers(init?.headers).get("Idempotency-Key") ?? "");
    return elapsed() < 70_000 ? heldKeyReply(init) : replayed();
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
  expect(waits[0]).toMatchObject({ key: keys[0], toldRunning: false });
  expect(waits[0]?.withinMs).toBeGreaterThan(DISPATCH_TOOL_DEADLINE_MS);
  expect(waits[0]?.withinMs).toBeLessThanOrEqual(runWithinMs + DISPATCH_WRITE_RETRY.silenceMs);
});

// If this test fails because it is brittle, delete it.
test("collect a stored answer past the default deadline after a silent first attempt", async () => {
  const { retry, stall, elapsed } = fakePacing();
  const keys: string[] = [];
  const waits: DispatchRunWait[] = [];
  const fetchImpl = keyedLayer(async (_input, init) => {
    keys.push(new Headers(init?.headers).get("Idempotency-Key") ?? "");
    if (keys.length === 1) return stall(init?.signal);
    return elapsed() < 70_000 ? heldKeyReply(init) : replayed();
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
      if (first) return elapsed() < 70_000 ? heldKeyReply(init) : replayed();
      if (following === "write") return heldKeyReply(init);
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
        : { status: 409, code: IDEMPOTENCY_KEY_IN_FLIGHT, running: undefined }
    );
    const sent = requests;
    await expect(dispatch.getArtifact("doc-1")).rejects.toMatchObject({ name: "TimeoutError" });
    expect(requests).toBe(sent);
  }
);

// If this test fails because it is brittle, delete it.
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
      return heldKeyReply(init);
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
      expect(error).toMatchObject({
        status: 409,
        code: IDEMPOTENCY_KEY_IN_FLIGHT,
        running: undefined,
      });
      expect(later).toMatchObject({ name: "TimeoutError" });
    }
    expect(requests).toBe(sent);
  }
);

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
      return heldKeyReply(init);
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

// If this test fails because it is brittle, delete it.
test.each([
  { how: "KEY_IN_FLIGHT", silent: (_ask: number) => false, firstSilent: false },
  { how: "silence", silent: (_ask: number) => true, firstSilent: true },
  { how: "silence then KEY_IN_FLIGHT", silent: (ask: number) => ask === 1, firstSilent: true },
])(
  "a named minute ends $how without a confirmed outcome, and the same key collects the receipt",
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
      return row.silent(keys.length) ? stall(init?.signal) : heldKeyReply(init);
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
    expect(error).toMatchObject({
      key,
      running: row.firstSilent ? { told: false } : undefined,
    });
    const message = (error as Error).message;
    expect(message).toMatch(/read (?:the write )?back/i);
    expect(message).not.toMatch(/\bis still running\b/);
    if (!row.firstSilent) {
      expect(error).toMatchObject({ code: IDEMPOTENCY_KEY_IN_FLIGHT, status: 409 });
      expect(message).not.toContain("may still be running");
    }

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
      return elapsed() < 41_000 ? heldKeyReply(init) : Response.json(row.answer);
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
    const sent = asked.length;
    advance(DISPATCH_TOOL_DEADLINE_MS - elapsed() + 1_000);
    await expect(dispatch.getArtifact("doc-1")).rejects.toMatchObject({ name: "TimeoutError" });
    expect(asked).toHaveLength(sent);
  }
);

// If this test fails because it is brittle, delete it.
test.each(writingNothing)(
  "$name answered KEY_IN_FLIGHT throughout stops asking at 55 s, with no run-wait notice",
  async (row) => {
    const { retry, elapsed } = fakePacing();
    const asked: number[] = [];
    const waits: DispatchRunWait[] = [];
    const fetchImpl = keyedLayer(async (_input, init) => {
      init?.signal?.throwIfAborted();
      asked.push(elapsed());
      return heldKeyReply(init);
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

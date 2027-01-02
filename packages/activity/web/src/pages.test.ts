import { expect, jest, spyOn, test } from "bun:test";
import { getEventListeners } from "node:events";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled, until } from "@legion/test-fixtures/wait";
import { InfiniteQueryObserver, QueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { pageSchema, type Receipt, receiptSchema, type Selection } from "../../shared/contract";
import { isStaleGeneration, readActivity } from "./api";
import { activityPageOptions } from "./pages";

const path = "/api/example/records";
const selection = {
  scope: { kind: "project", project: "TEST" },
  window: { from: "2025-01-01T00:00:00Z", to: "2025-01-02T00:00:00Z" },
} satisfies Selection;
const schema = z.strictObject({ receipt: receiptSchema, records: pageSchema(z.string()) });
const receipt: Receipt = {
  ...selection,
  label: "TEST",
  generation: "example-generation",
  publishedAt: "2025-01-02T00:00:00Z",
  coverage: [{ source: "example", host: null, through: null, state: "unknown", detail: null }],
  refreshError: null,
};
const first = { receipt, records: { rows: ["alpha"], next: "after-alpha" } };
const second = { receipt, records: { rows: ["beta"], next: null } };

function replaceFetch(read: (...args: Parameters<typeof fetch>) => Promise<Response>) {
  const stub = Object.assign(read, { preconnect: globalThis.fetch.preconnect });
  return spyOn(globalThis, "fetch").mockImplementation(stub);
}

/**
 * Replaces fetch with `read` and notes the fake clock's time of each request. `waitsMs` gives the
 * time between each request and the next: the wait that the answer to the first request asked for.
 */
function replaceTimedFetch(read: () => Promise<Response>) {
  const at: number[] = [];
  const fetch = replaceFetch(async () => {
    at.push(Date.now());
    return read();
  });
  return { fetch, waitsMs: () => at.slice(1).map((time, index) => time - (at[index] ?? 0)) };
}

function fixture() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const observer = new InfiniteQueryObserver(
    client,
    activityPageOptions(path, schema, selection, { kind: "sample" }, (value) => value.records)
  );
  return { client, observer };
}

/**
 * Runs a read on a fake clock that moves to the next timer each turn until the read ends, so a wait
 * on the server's Retry-After takes no real time and ends at exactly the asked time: a shorter or
 * longer wait shows in the fake clock's time of the next request. Returns the read's value.
 */
async function onFakeClock<T>(what: string, read: () => Promise<T>) {
  jest.useFakeTimers();
  try {
    let outcome: { value: T } | { error: unknown } | undefined;
    read().then(
      (value) => {
        outcome = { value };
      },
      (error: unknown) => {
        outcome = { error };
      }
    );
    await turnsUntil(what, () => outcome !== undefined, {
      each: () => jest.advanceTimersToNextTimer(),
    });
    if (outcome === undefined || "error" in outcome) throw outcome?.error;
    return outcome.value;
  } finally {
    jest.useRealTimers();
  }
}

test("a non-Timeline page uses the same selection, cursor and generation", async () => {
  const requests: string[] = [];
  const fetch = replaceFetch(async (input) => {
    requests.push(String(input));
    return Response.json(requests.length === 1 ? first : second);
  });
  const { client, observer } = fixture();
  try {
    await observer.refetch();
    const result = await observer.fetchNextPage();
    expect(result.data?.pages.flatMap(({ records }) => records.rows)).toEqual(["alpha", "beta"]);
    expect(result.hasNextPage).toBe(false);
    expect(requests).toEqual([
      "/api/example/records?from=2025-01-01T00%3A00%3A00Z&to=2025-01-02T00%3A00%3A00Z&project=TEST&kind=sample",
      "/api/example/records?from=2025-01-01T00%3A00%3A00Z&to=2025-01-02T00%3A00%3A00Z&project=TEST&kind=sample&cursor=after-alpha&generation=example-generation",
    ]);
  } finally {
    client.clear();
    fetch.mockRestore();
  }
});

test.each([
  {
    name: "malformed rows",
    body: { ...second, records: { rows: [42], next: null } },
    error: "The server returned an invalid activity response.",
    stale: false,
  },
  {
    name: "another generation",
    body: { ...second, receipt: { ...receipt, generation: "new-generation" } },
    error: "The data changed. Reload this view.",
    stale: true,
  },
])("a non-Timeline continuation rejects $name", async ({ body, error, stale }) => {
  const fetch = replaceFetch(async (input) =>
    Response.json(
      new URL(String(input), "https://example.test").searchParams.has("cursor") ? body : first
    )
  );
  const { client, observer } = fixture();
  try {
    await observer.refetch();
    const result = await observer.fetchNextPage();
    expect(result.error?.message).toBe(error);
    expect(isStaleGeneration(result.error)).toBe(stale);
    expect(result.data?.pages).toEqual([first]);
  } finally {
    client.clear();
    fetch.mockRestore();
  }
});

test("leaving a non-Timeline view aborts its in-flight continuation", async () => {
  const started = Promise.withResolvers<AbortSignal | null | undefined>();
  const fetch = replaceFetch(async (input, init) => {
    if (!new URL(String(input), "https://example.test").searchParams.has("cursor")) {
      return Response.json(first);
    }
    const signal = init?.signal;
    const aborted = Promise.withResolvers<Response>();
    signal?.addEventListener("abort", () => aborted.reject(signal.reason), { once: true });
    started.resolve(signal);
    return aborted.promise;
  });
  const { client, observer } = fixture();
  const unsubscribe = observer.subscribe(() => {});
  try {
    await observer.refetch();
    const continuation = observer.fetchNextPage();
    const signal = await started.promise;
    expect(signal?.aborted).toBe(false);
    unsubscribe();
    expect(signal?.aborted).toBe(true);
    expect((await continuation).data?.pages).toEqual([first]);
  } finally {
    unsubscribe();
    client.clear();
    fetch.mockRestore();
  }
});

test("a read waits while the service warms, then returns the data, and other errors still fail", async () => {
  const warming = () =>
    Response.json(
      {
        error: {
          code: "warming",
          message: "Activity is loading its data (40%). Try again in a few seconds.",
        },
      },
      { status: 503, headers: { "Retry-After": "1" } }
    );
  const responses = [warming(), warming(), Response.json(first)];
  const { fetch, waitsMs } = replaceTimedFetch(
    async () => responses.shift() ?? Response.json(first)
  );
  const { client, observer } = fixture();
  try {
    const result = await onFakeClock("the read after two warming answers", () =>
      observer.refetch()
    );
    expect(result.data?.pages).toEqual([first]);
    // Each warming answer asks for one second (Retry-After: 1), and the read asks again when it ends.
    expect(waitsMs()).toEqual([1_000, 1_000]);
    expect(responses).toHaveLength(0);
  } finally {
    client.clear();
    fetch.mockRestore();
  }
  const unavailable = replaceFetch(async () =>
    Response.json(
      { error: { code: "model_unavailable", message: "No data yet." } },
      { status: 503 }
    )
  );
  const other = fixture();
  try {
    const result = await other.observer.refetch();
    expect(result.error?.message).toBe("No data yet.");
  } finally {
    other.client.clear();
    unavailable.mockRestore();
  }
});

test.each([
  ["unavailable", "The read worker for this request stopped. Try again in a few seconds."],
  ["busy", "Activity took too long to answer this read. Try again in a few seconds."],
])("a read answered 503 %s tries again, at most three times", async (code, message) => {
  const stopped = () =>
    Response.json({ error: { code, message } }, { status: 503, headers: { "Retry-After": "1" } });
  const once = [stopped(), Response.json(first)];
  const recovered = replaceTimedFetch(async () => once.shift() ?? Response.json(first));
  const { client, observer } = fixture();
  try {
    const result = await onFakeClock("the read after one answer", () => observer.refetch());
    expect(result.data?.pages).toEqual([first]);
    expect(recovered.waitsMs()).toEqual([1_000]);
    expect(once).toHaveLength(0);
  } finally {
    client.clear();
    recovered.fetch.mockRestore();
  }
  const always = replaceTimedFetch(async () => stopped());
  const other = fixture();
  try {
    const result = await onFakeClock("the read's last answer", () => other.observer.refetch());
    expect(result.error?.message).toBe(message);
    // The first request and three more, each when the second that the answer before asked ends.
    expect(always.waitsMs()).toEqual([1_000, 1_000, 1_000]);
  } finally {
    other.client.clear();
    always.fetch.mockRestore();
  }
});

const warmingFor = (retryAfter: string) =>
  Response.json(
    { error: { code: "warming", message: "Activity is loading its data. Try again soon." } },
    { status: 503, headers: { "Retry-After": retryAfter } }
  );

test("a read that waits while the service warms ends at once when it is cancelled", async () => {
  const controller = new AbortController();
  const fetch = replaceFetch(async () => warmingFor("30"));
  try {
    const read = readActivity(path, schema, selection, controller.signal);
    await until(
      "the read to wait for the service",
      () => getEventListeners(controller.signal, "abort").length > 0
    );
    controller.abort(new Error("The page closed."));
    await expect(settled("the cancelled read to end", read)).rejects.toThrow("The page closed.");
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    fetch.mockRestore();
  }
});

test("a read cancelled after the service answered and before its wait starts does not wait", async () => {
  const controller = new AbortController();
  const fetch = replaceFetch(async () => {
    controller.abort(new Error("The page closed."));
    return warmingFor("30");
  });
  try {
    await expect(
      settled("the cancelled read to end", readActivity(path, schema, selection, controller.signal))
    ).rejects.toThrow("The page closed.");
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    fetch.mockRestore();
  }
});

test("a wait that ends on its timer leaves no abort listener on the read's signal", async () => {
  const responses = [warmingFor("1"), Response.json(first)];
  const { fetch, waitsMs } = replaceTimedFetch(
    async () => responses.shift() ?? Response.json(first)
  );
  const { signal } = new AbortController();
  try {
    const value = await onFakeClock("the read after its wait", () =>
      readActivity(path, schema, selection, signal)
    );
    expect(value).toEqual(first);
    expect(waitsMs()).toEqual([1_000]);
    expect(responses).toHaveLength(0);
    expect(getEventListeners(signal, "abort")).toHaveLength(0);
  } finally {
    fetch.mockRestore();
  }
});

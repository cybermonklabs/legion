import { expect, jest, setSystemTime, spyOn, test } from "bun:test";
import { getEventListeners } from "node:events";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { settled, until } from "@legion/test-fixtures/wait";
import { InfiniteQueryObserver, QueryClient } from "@tanstack/react-query";
import { z } from "zod";
import { pageSchema, type Receipt, receiptSchema, type Selection } from "../../shared/contract";
import { parseReadTag, type ReadTag, readHeader, windowKey } from "../../shared/page-markers";
import { isStaleGeneration, readActivity } from "./api";
import { activityPageOptions } from "./pages";

const path = "/api/example/records";
const selection = {
  scope: { kind: "project", project: "TEST" },
  window: { from: "2025-01-01T00:00:00Z", to: "2025-01-02T00:00:00Z" },
} satisfies Selection;
const readFor = windowKey(selection.window);
const tag: ReadTag = { role: "first", attempt: 1, window: readFor };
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

function fixture() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const observer = new InfiniteQueryObserver(
    client,
    activityPageOptions(
      path,
      schema,
      selection,
      { kind: "sample" },
      (value) => value.records,
      "first"
    )
  );
  return { client, observer };
}

/**
 * Runs a read on a fake clock that moves a quarter second each turn until the read ends, so a wait
 * on the server's Retry-After takes no real time. Returns the read's value and the milliseconds the
 * fake clock moved meanwhile.
 */
async function onFakeClock<T>(what: string, read: () => Promise<T>) {
  jest.useFakeTimers();
  try {
    const started = performance.now();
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
      each: () => jest.advanceTimersByTime(250),
    });
    const movedMs = performance.now() - started;
    if (outcome === undefined || "error" in outcome) throw outcome?.error;
    return { value: outcome.value, movedMs };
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

test("a page can tag a rolling window while reading fixed bounds", async () => {
  const requests: { search: Record<string, string>; tag: ReadTag | null }[] = [];
  const fetch = replaceFetch(async (input, init) => {
    const { searchParams } = new URL(String(input), "https://example.test");
    requests.push({
      search: Object.fromEntries(searchParams),
      tag: parseReadTag(new Headers(init?.headers).get(readHeader)),
    });
    return Response.json(requests.length === 1 ? first : second);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const window = { hours: 168 } as const;
  const observer = new InfiniteQueryObserver(
    client,
    activityPageOptions(
      path,
      schema,
      selection,
      {},
      (value) => value.records,
      "press",
      true,
      window
    )
  );
  try {
    expect((await observer.refetch()).isSuccess).toBe(true);
    expect((await observer.fetchNextPage()).isSuccess).toBe(true);
    const search = { ...selection.window, project: selection.scope.project };
    const expected: ReadTag = { role: "press", attempt: 1, window: windowKey(window) };
    expect(requests).toEqual([
      { search, tag: expected },
      {
        search: { ...search, cursor: "after-alpha", generation: receipt.generation },
        tag: expected,
      },
    ]);
  } finally {
    client.clear();
    fetch.mockRestore();
  }
});

test.each([
  { role: "press", nextPage: true, cursor: "after-alpha" },
  { role: "refresh", nextPage: false, cursor: null },
] as const)("a read after the first page is 30 s old is tagged $role", async (row) => {
  const requests: { cursor: string | null; tag: ReadTag | null }[] = [];
  const fetch = replaceFetch(async (input, init) => {
    const cursor = new URL(String(input), "https://example.test").searchParams.get("cursor");
    requests.push({ cursor, tag: parseReadTag(new Headers(init?.headers).get(readHeader)) });
    return Response.json(cursor === null ? first : second);
  });
  const { client, observer } = fixture();
  try {
    setSystemTime(new Date(receipt.publishedAt));
    await observer.refetch();
    setSystemTime(new Date(Date.now() + 30_000));
    const result = await (row.nextPage ? observer.fetchNextPage() : observer.refetch());
    expect(result.isSuccess).toBe(true);
    expect(requests).toEqual([
      { cursor: null, tag },
      { cursor: row.cursor, tag: { ...tag, role: row.role } },
    ]);
  } finally {
    setSystemTime();
    client.clear();
    fetch.mockRestore();
  }
});

test.each([
  { age: "30 s old", wait: 30_000, role: "refresh" },
  { age: "fresh", wait: 0, role: "first" },
] as const)("a refetch of two loaded pages that are $age tags both pages $role", async (row) => {
  const requests: { cursor: string | null; tag: ReadTag | null }[] = [];
  const fetch = replaceFetch(async (input, init) => {
    const cursor = new URL(String(input), "https://example.test").searchParams.get("cursor");
    requests.push({ cursor, tag: parseReadTag(new Headers(init?.headers).get(readHeader)) });
    return Response.json(cursor === null ? first : second);
  });
  const { client, observer } = fixture();
  try {
    setSystemTime(new Date(receipt.publishedAt));
    await observer.refetch();
    await observer.fetchNextPage();
    requests.length = 0;
    setSystemTime(new Date(Date.now() + row.wait));
    expect((await observer.refetch()).isSuccess).toBe(true);
    const refetched = { ...tag, role: row.role };
    expect(requests).toEqual([
      { cursor: null, tag: refetched },
      { cursor: "after-alpha", tag: refetched },
    ]);
  } finally {
    setSystemTime();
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
    expect(result.data?.pages).toEqual([{ ...first, readFor }]);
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
    expect((await continuation).data?.pages).toEqual([{ ...first, readFor }]);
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
  const fetch = replaceFetch(async () => responses.shift() ?? Response.json(first));
  const { client, observer } = fixture();
  try {
    const { value: result, movedMs } = await onFakeClock("the read after two warming answers", () =>
      observer.refetch()
    );
    expect(result.data?.pages).toEqual([{ ...first, readFor }]);
    // Each warming answer asks for one second (Retry-After: 1), and the read waits out both.
    expect(movedMs).toBeGreaterThanOrEqual(2_000);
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
  const recovered = replaceFetch(async () => once.shift() ?? Response.json(first));
  const { client, observer } = fixture();
  try {
    const { value: result, movedMs } = await onFakeClock("the read after one answer", () =>
      observer.refetch()
    );
    expect(result.data?.pages).toEqual([{ ...first, readFor }]);
    expect(movedMs).toBeGreaterThanOrEqual(1_000);
    expect(once).toHaveLength(0);
  } finally {
    client.clear();
    recovered.mockRestore();
  }
  let calls = 0;
  const always = replaceFetch(async () => {
    calls++;
    return stopped();
  });
  const other = fixture();
  try {
    const { value: result, movedMs } = await onFakeClock("the read's last answer", () =>
      other.observer.refetch()
    );
    expect(result.error?.message).toBe(message);
    expect(calls).toBe(4);
    expect(movedMs).toBeGreaterThanOrEqual(3_000);
  } finally {
    other.client.clear();
    always.mockRestore();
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
    const read = readActivity(path, schema, selection, controller.signal, {}, tag);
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
      settled(
        "the cancelled read to end",
        readActivity(path, schema, selection, controller.signal, {}, tag)
      )
    ).rejects.toThrow("The page closed.");
    expect(fetch).toHaveBeenCalledTimes(1);
  } finally {
    fetch.mockRestore();
  }
});

test("a wait that ends on its timer leaves no abort listener on the read's signal", async () => {
  const responses = [warmingFor("1"), Response.json(first)];
  const fetch = replaceFetch(async () => responses.shift() ?? Response.json(first));
  const { signal } = new AbortController();
  try {
    const { value, movedMs } = await onFakeClock("the read after its wait", () =>
      readActivity(path, schema, selection, signal, {}, tag)
    );
    expect(value).toEqual({ ...first, readFor });
    expect(movedMs).toBeGreaterThanOrEqual(1_000);
    expect(responses).toHaveLength(0);
    expect(getEventListeners(signal, "abort")).toHaveLength(0);
  } finally {
    fetch.mockRestore();
  }
});

import { expect, spyOn, test } from "bun:test";
import type { IssueMapResponse } from "@legion/contracts";
import { focusManager, onlineManager, QueryClient, QueryObserver } from "@tanstack/react-query";

import { onFakeClock, tick } from "../__tests__/fake-clock";
import {
  ApiError,
  api,
  createApiClient,
  type FetchImplementation,
  isRetryableQueryError,
} from "./client";
import { issueMapQuery } from "./issue-map";

/** A fetch that answers each request with the next of `answers`, recording the paths it was sent
 *  to. */
function scriptedFetch(answers: readonly (() => Response)[]): {
  fetch: FetchImplementation;
  paths: string[];
} {
  const paths: string[] = [];
  return {
    fetch: async (input) => {
      paths.push(input.toString());
      const answer = answers[paths.length - 1];
      if (answer === undefined) throw new Error(`unexpected request ${paths.length}`);
      return answer();
    },
    paths,
  };
}

/** Lets the promises each step released run to their end. */
async function settle(): Promise<void> {
  for (let index = 0; index < 20; index += 1) {
    await Promise.resolve();
  }
}

const EMPTY_MAP = { arrows: [], lanes: [], outside: [] };

/** The refusal of a walk that passed the server's bound, as the route answers it. */
function tooLarge(): ApiError {
  return new ApiError(422, {
    code: "MAP_TOO_LARGE",
    error: "the issue tree holds more than 10000 issues",
    found: 10_001,
    limit: 10_000,
  });
}

test("the map read asks the issue's map route once", async () => {
  const stub = scriptedFetch([() => Response.json(EMPTY_MAP)]);
  const client = createApiClient(stub.fetch);

  expect(await client.getIssueMap("CORE-1")).toEqual(EMPTY_MAP);
  expect(stub.paths).toEqual(["/api/v1/issues/CORE-1/map"]);
});

// The walk that reads past its bound costs the database the whole of it, and the tree is as large
// on the next read, so the page reads a 422 once and draws what it says in the map's place.
test("a walk past its bound carries what it found and the bound, and is not asked again", async () => {
  const stub = scriptedFetch([
    () =>
      Response.json(
        {
          code: "MAP_TOO_LARGE",
          error: "the issue tree holds more than 10000 issues",
          found: 10_001,
          limit: 10_000,
        },
        { status: 422 }
      ),
  ]);
  const client = createApiClient(stub.fetch);

  const error: unknown = await client.getIssueMap("CORE-1").catch((refusal: unknown) => refusal);

  expect(error).toBeInstanceOf(ApiError);
  const refusal = error as ApiError;
  expect({
    code: refusal.code,
    found: refusal.found,
    limit: refusal.limit,
    status: refusal.status,
  }).toEqual({ code: "MAP_TOO_LARGE", found: 10_001, limit: 10_000, status: 422 });
  expect(isRetryableQueryError(error)).toBe(false);
});

test("a refusal that names no count carries none", async () => {
  const stub = scriptedFetch([
    () => Response.json({ code: "ISSUE_NOT_FOUND", error: "issue not found" }, { status: 404 }),
  ]);
  const client = createApiClient(stub.fetch);

  const error: unknown = await client.getIssueMap("CORE-1").catch((refusal: unknown) => refusal);

  expect(error).toBeInstanceOf(ApiError);
  const refusal = error as ApiError;
  expect({ found: refusal.found, limit: refusal.limit }).toEqual({
    found: undefined,
    limit: undefined,
  });
});

// The retry policy decides whether a failed read is sent again at once; the tab's focus and the
// network's return send it again later, and an event-fresh read in error is read on both
// (`refetchFailedOnFocus`). A refusal of the walk costs the database its whole bound each time, so
// the map holds it against all three. The control is the 503 beside it, refused for a reason that
// can pass: it is read again on each, so the focus and the reconnect did reach these queries.
test("a map refused at the bound is read once through a focus and a reconnect, where a 503 is read again", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // Mounted, as the page's provider mounts it, so its queries hear the tab's focus and the network.
  queryClient.mount();
  const reads = { busy: 0, tooLarge: 0 };
  const getIssueMap = spyOn(api, "getIssueMap").mockImplementation(async (key: string) => {
    if (key === "CORE-1") {
      reads.tooLarge += 1;
      throw tooLarge();
    }
    reads.busy += 1;
    throw new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" });
  });
  const observers = [
    new QueryObserver(queryClient, issueMapQuery("CORE-1")),
    new QueryObserver(queryClient, issueMapQuery("CORE-9")),
  ];
  const unsubscribes = observers.map((observer) => observer.subscribe(() => {}));

  try {
    await settle();
    expect(reads).toEqual({ busy: 1, tooLarge: 1 });

    focusManager.setFocused(false);
    focusManager.setFocused(true);
    await settle();
    expect(reads).toEqual({ busy: 2, tooLarge: 1 });

    onlineManager.setOnline(false);
    onlineManager.setOnline(true);
    await settle();
    expect(reads).toEqual({ busy: 3, tooLarge: 1 });

    // An event of the tree reads it again, which is what a refresh target does to this key
    // (`issueMapTargets` in `api/event-refresh.ts`): a reparent can take the tree under the bound.
    await queryClient.invalidateQueries({ exact: true, queryKey: ["issue-map", "CORE-1"] });
    await settle();
    expect(reads.tooLarge).toBe(2);
  } finally {
    focusManager.setFocused(undefined);
    onlineManager.setOnline(true);
    for (const unsubscribe of unsubscribes) unsubscribe();
    getIssueMap.mockRestore();
    queryClient.unmount();
    queryClient.clear();
  }
});

test("a bounded refusal survives successive observers until invalidation, but a 503 retries on mount", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = { busy: 0, tooLarge: 0 };
  const getIssueMap = spyOn(api, "getIssueMap").mockImplementation(async (key) => {
    if (key === "CORE-1") {
      reads.tooLarge += 1;
      throw tooLarge();
    }
    reads.busy += 1;
    throw new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" });
  });
  const open = () =>
    ["CORE-1", "CORE-9"].map((key) =>
      new QueryObserver(client, issueMapQuery(key)).subscribe(() => {})
    );
  let close = open();
  try {
    await settle();
    expect(reads).toEqual({ busy: 1, tooLarge: 1 });
    for (const unsubscribe of close) unsubscribe();
    close = open();
    await settle();
    expect(reads).toEqual({ busy: 2, tooLarge: 1 });
    for (const unsubscribe of close) unsubscribe();
    close = open();
    await settle();
    expect(reads).toEqual({ busy: 3, tooLarge: 1 });

    await client.invalidateQueries({ exact: true, queryKey: ["issue-map", "CORE-1"] });
    await settle();
    expect(reads.tooLarge).toBe(2);
    for (const unsubscribe of close) unsubscribe();
    close = open();
    await settle();
    expect(reads).toEqual({ busy: 4, tooLarge: 2 });
    for (const unsubscribe of close) unsubscribe();
    await client.invalidateQueries({ exact: true, queryKey: ["issue-map", "CORE-1"] });
    close = open();
    await settle();
    expect(reads).toEqual({ busy: 5, tooLarge: 3 });

    getIssueMap.mockResolvedValueOnce(EMPTY_MAP);
    await client.invalidateQueries({ exact: true, queryKey: ["issue-map", "CORE-1"] });
    expect(client.getQueryData<IssueMapResponse>(["issue-map", "CORE-1"])).toEqual(EMPTY_MAP);
  } finally {
    for (const unsubscribe of close) unsubscribe();
    getIssueMap.mockRestore();
    client.clear();
  }
});

test("a bounded refusal remains cached while the map is hidden beyond normal query collection", async () => {
  await onFakeClock(async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const getIssueMap = spyOn(api, "getIssueMap").mockRejectedValue(tooLarge());
    let close = new QueryObserver(client, issueMapQuery("CORE-1")).subscribe(() => {});
    try {
      await settle();
      expect(getIssueMap).toHaveBeenCalledTimes(1);
      close();
      await tick(6 * 60_000);
      close = new QueryObserver(client, issueMapQuery("CORE-1")).subscribe(() => {});
      await settle();
      expect(getIssueMap).toHaveBeenCalledTimes(1);
    } finally {
      close();
      getIssueMap.mockRestore();
      client.clear();
    }
  });
});

test.each([false, true])(
  "successful map payloads use the client's normal collection, including after refusal (%s)",
  async (refusedFirst) => {
    await onFakeClock(async () => {
      const client = new QueryClient({
        defaultOptions: { queries: { gcTime: 100, retry: false } },
      });
      const getIssueMap = spyOn(api, "getIssueMap").mockResolvedValue(EMPTY_MAP);
      if (refusedFirst) getIssueMap.mockRejectedValueOnce(tooLarge());
      const close = new QueryObserver(client, issueMapQuery("CORE-1")).subscribe(() => {});
      try {
        await settle();
        if (refusedFirst) {
          await client.invalidateQueries({ exact: true, queryKey: ["issue-map", "CORE-1"] });
        }
        expect(client.getQueryData<IssueMapResponse>(["issue-map", "CORE-1"])).toEqual(EMPTY_MAP);
        close();
        await tick(98);
        expect(client.getQueryState(["issue-map", "CORE-1"])).toBeDefined();
        await tick(2);
        expect(client.getQueryState(["issue-map", "CORE-1"])).toBeUndefined();
      } finally {
        close();
        getIssueMap.mockRestore();
        client.clear();
      }
    });
  }
);

test("the map is read under the issue's own key and kept fresh by events alone", () => {
  const query = issueMapQuery("CORE-1");

  // The key the refresh rules name (`issueMapTargets` in `api/event-refresh.ts`), read apart from
  // the answer's type, which the query tags its key with.
  expect([...query.queryKey]).toEqual(["issue-map", "CORE-1"]);
  expect(query.staleTime).toBe(Number.POSITIVE_INFINITY);
});

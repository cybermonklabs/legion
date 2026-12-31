import { expect, test } from "bun:test";
import { InfiniteQueryObserver, QueryClient, QueryObserver } from "@tanstack/react-query";
import { accessMessage, accessUnverified } from "../../shared/contract";
import { ActivityReadError } from "./api";
import { activityQueryClient } from "./query-client";

type Answer = { rows: string[] };

/** Reads that answer with rows until `refuse` makes every read fail with `error`. */
function reads(error: Error) {
  const state = { refused: false, calls: 0 };
  const read = async (rows: string[]): Promise<Answer> => {
    state.calls += 1;
    if (state.refused) throw error;
    return { rows };
  };
  return { state, read };
}

async function scenario(client: QueryClient, error: Error) {
  const { state, read } = reads(error);
  const refused = new QueryObserver(client, {
    queryKey: ["refused"],
    queryFn: () => read(["DEMO-1"]),
  });
  const paged = new InfiniteQueryObserver(client, {
    queryKey: ["paged"],
    queryFn: () => read(["DEMO-2"]),
    initialPageParam: null,
    getNextPageParam: () => undefined,
  });
  const stops = [refused.subscribe(() => {}), paged.subscribe(() => {})];
  // A saved answer that no page shows now, as a page the reader left keeps it.
  await client.prefetchQuery({ queryKey: ["left"], queryFn: () => read(["DEMO-3"]) });
  try {
    await refused.refetch();
    await paged.refetch();
    const before = state.calls;
    state.refused = true;
    await refused.refetch();
    // The refusal restarts the other read on screen; wait for that read to settle.
    await Promise.allSettled(
      client
        .getQueryCache()
        .getAll()
        .map((query) => query.promise)
    );
    return {
      refused: refused.getCurrentResult(),
      paged: paged.getCurrentResult(),
      left: client.getQueryData(["left"]),
      calls: state.calls - before,
    };
  } finally {
    for (const stop of stops) stop();
  }
}

test.each([
  ["access_denied", 403],
  [accessUnverified, 503],
])("a %s refusal leaves no earlier rows in any saved read", async (code) => {
  const error = new ActivityReadError(accessMessage, code);
  const after = await scenario(activityQueryClient(), error);
  expect(after.refused.data).toBeUndefined();
  expect(after.refused.error).toBe(error);
  // The other read on screen starts again and gets its own refusal, not its earlier pages.
  expect(after.paged.data).toBeUndefined();
  expect(after.paged.error).toBe(error);
  expect(after.left).toBeUndefined();
  // The refused read and the restarted read, and no more: the refusals do not restart each other.
  expect(after.calls).toBe(2);
});

test("another read failure keeps the earlier rows", async () => {
  const error = new ActivityReadError(
    "The transcript store refused the read.",
    "source_unavailable"
  );
  const after = await scenario(activityQueryClient(), error);
  expect(after.refused.data).toEqual({ rows: ["DEMO-1"] });
  expect(after.paged.data?.pages).toEqual([{ rows: ["DEMO-2"] }]);
  expect(after.left).toEqual({ rows: ["DEMO-3"] });
});

test("a client without the refusal rule keeps earlier rows after a refusal", async () => {
  const after = await scenario(
    new QueryClient(),
    new ActivityReadError(accessMessage, "access_denied")
  );
  expect(after.refused.data).toEqual({ rows: ["DEMO-1"] });
});

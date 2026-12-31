import { expect, test } from "bun:test";
import { InfiniteQueryObserver, QueryClient, QueryObserver } from "@tanstack/react-query";
import { z } from "zod";
import { accessMessage, accessUnverified } from "../../shared/contract";
import { readActivityResponse } from "./api";
import { activityQueryClient } from "./query-client";

type Answer = { rows: string[] };
const answerSchema = z.strictObject({ rows: z.array(z.string()) });

const refusalOf = (code: string) => () =>
  Response.json(
    { error: { code, message: code === "access_denied" ? accessMessage : "Not read." } },
    { status: code === "access_denied" ? 403 : 503 }
  );

/** Reads parsed as the pages parse them, which answer with rows until `refused` is set. */
function reads(refusal: () => Response) {
  const state = { refused: false, calls: 0 };
  const read = async (rows: string[]): Promise<Answer> => {
    state.calls += 1;
    const response = state.refused ? refusal() : Response.json({ rows });
    return readActivityResponse(response, answerSchema, "Invalid rows.");
  };
  return { state, read };
}

/**
 * Two reads on screen and one saved answer that no page shows now, then a refusal: of the first
 * read on screen, or of a read outside the saved reads, as an Ask request is.
 */
async function scenario(client: QueryClient, refusal: () => Response, outside = false) {
  const { state, read } = reads(refusal);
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
  // A provider mounts the client while it shows it.
  client.mount();
  const stops = [refused.subscribe(() => {}), paged.subscribe(() => {})];
  // A saved answer that no page shows now, as a page the reader left keeps it.
  await client.prefetchQuery({ queryKey: ["left"], queryFn: () => read(["DEMO-3"]) });
  try {
    await refused.refetch();
    await paged.refetch();
    const before = state.calls;
    state.refused = true;
    if (outside) await read(["DEMO-4"]).catch(() => undefined);
    else await refused.refetch();
    // The refusal starts the reads on screen again; wait for them to settle.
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
    client.unmount();
  }
}

for (const code of ["access_denied", accessUnverified])
  for (const outside of [false, true])
    test(`a ${code} refusal of ${outside ? "a read outside the saved reads" : "a saved read"} leaves no earlier rows in any saved read`, async () => {
      const after = await scenario(activityQueryClient(), refusalOf(code), outside);
      // Each read on screen starts again and gets its own refusal, not its earlier rows.
      for (const shown of [after.refused, after.paged]) {
        expect(shown.data).toBeUndefined();
        expect(shown.error).toMatchObject({ code });
      }
      expect(after.left).toBeUndefined();
      // The refused read, then each read on screen once more, and no more: the refusals of the
      // reads started again do not start each other.
      expect(after.calls).toBe(3);
    });

test("another read failure keeps the earlier rows", async () => {
  const after = await scenario(activityQueryClient(), refusalOf("source_unavailable"));
  expect(after.refused.data).toEqual({ rows: ["DEMO-1"] });
  expect(after.paged.data?.pages).toEqual([{ rows: ["DEMO-2"] }]);
  expect(after.left).toEqual({ rows: ["DEMO-3"] });
});

test("a client without the refusal rule keeps earlier rows after a refusal", async () => {
  const after = await scenario(new QueryClient(), refusalOf("access_denied"));
  expect(after.refused.data).toEqual({ rows: ["DEMO-1"] });
});

test("the client drops saved answers after a refusal only while a provider shows it", async () => {
  const client = activityQueryClient();
  /** Saves an answer, has a read outside it refused, and tells whether the answer is still saved. */
  const kept = async () => {
    client.setQueryData(["left"], { rows: ["DEMO-3"] });
    const refusal = refusalOf("access_denied")();
    await readActivityResponse(refusal, answerSchema, "Invalid rows.").catch(() => undefined);
    return client.getQueryData(["left"]) !== undefined;
  };
  expect(await kept()).toBe(true);
  client.mount();
  expect(await kept()).toBe(false);
  // Two providers show the client, and one of them goes away.
  client.mount();
  client.unmount();
  expect(await kept()).toBe(false);
  // The last provider goes away.
  client.unmount();
  expect(await kept()).toBe(true);
  client.mount();
  expect(await kept()).toBe(false);
  client.unmount();
});

import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider, queryOptions, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { ApiError } from "./client";
import { ASK_LOOKUP_KEY, ASK_THREAD_KEY, itemOfRead, keepItemRefusals } from "./item-refusals";
import { type ItemQuery, useWithdrawnItems } from "./withdrawn-items";

interface Row {
  readonly id: string;
  readonly key?: string;
}

interface Answer {
  readonly promise: Promise<string>;
  readonly reject: (reason: unknown) => void;
  readonly resolve: (words: string) => void;
}

interface Read {
  readonly answer: Answer;
  readonly id: string;
}

const ROW: Row = { id: "item-a" };

const NO_ROWS: readonly Row[] = [];

function keyOf(row: Row): readonly string[] {
  return [row.key === "second" ? ASK_LOOKUP_KEY : ASK_THREAD_KEY, row.id];
}

function drawn(
  rows: readonly Row[],
  options: { readonly abortable?: boolean; readonly staleTime?: number } = {}
) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads: Read[] = [];
  const itemQuery = (row: Row): ItemQuery =>
    queryOptions({
      queryFn: (context: { readonly signal: AbortSignal }) => {
        const answer = Promise.withResolvers<string>();
        if (options.abortable === true) {
          context.signal.addEventListener("abort", () => answer.reject(context.signal.reason));
        }
        reads.push({ answer, id: row.id });
        return answer.promise;
      },
      queryKey: keyOf(row),
      staleTime: options.staleTime ?? 0,
    });
  const view = renderHook(
    ({ listed, rows: held }: { listed: readonly Row[]; rows: readonly Row[] }) => {
      const items = useWithdrawnItems({
        idOf: (row: Row) => row.id,
        itemQuery,
        listed: (id) => listed.find((row) => row.id === id),
      });
      useLayoutEffect(() => items.hold(held));
      return items.withdrawn;
    },
    {
      initialProps: { listed: NO_ROWS, rows },
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  const latest = (): Read => {
    const read = reads.at(-1);
    if (read === undefined) throw new Error("no read started");
    return read;
  };
  return {
    client,
    reads,
    refuse: async (status: number) => {
      await act(async () => {
        latest().answer.reject(new ApiError(status, { error: `refused ${status}` }));
      });
    },
    succeed: async (words: string) => {
      await act(async () => {
        latest().answer.resolve(words);
      });
    },
    view,
    withdrawn: (id: string) => view.result.current(id),
  };
}

async function settle(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
  });
}

test("a read that Dispatch answers 403 marks the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    expect(page.withdrawn(ROW.id)).toBe(false);
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
  } finally {
    page.view.unmount();
  }
});

test("a read that Dispatch answers 404 marks the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(404);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
  } finally {
    page.view.unmount();
  }
});

test("a read that fails with 500 does not mark the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(500);
    await waitFor(() => expect(page.client.getQueryState(keyOf(ROW))?.status).toBe("error"));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(false);
  } finally {
    page.view.unmount();
  }
});

test("a read with no answer yet does not mark the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await settle();
    expect(page.client.getQueryState(keyOf(ROW))?.fetchStatus).toBe("fetching");
    expect(page.withdrawn(ROW.id)).toBe(false);
  } finally {
    page.view.unmount();
  }
});

test("the words of an older read that land after the refusal keep the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    const refusedAt = page.client.getQueryState(keyOf(ROW))?.errorUpdatedAt ?? 0;
    act(() => {
      page.client.setQueryData(keyOf(ROW), "Words read before the refusal", {
        updatedAt: refusedAt - 1,
      });
    });
    await settle();
    expect(page.client.getQueryState(keyOf(ROW))?.status).toBe("success");
    expect(page.withdrawn(ROW.id)).toBe(true);
  } finally {
    page.view.unmount();
  }
});

test("a read that starts after the refusal keeps no words while pending, and puts them back when it succeeds", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    act(() => {
      void page.client.invalidateQueries({ queryKey: keyOf(ROW) });
    });
    await waitFor(() => expect(page.reads.length).toBe(2));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("a pending read of the item under another query keeps no words once one read was refused", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(404);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    page.view.rerender({ listed: NO_ROWS, rows: [{ ...ROW, key: "second" }] });
    await waitFor(() => expect(page.reads.length).toBe(2));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("a failed read after the refusal keeps the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    act(() => {
      void page.client.invalidateQueries({ queryKey: keyOf(ROW) });
    });
    await waitFor(() => expect(page.reads.length).toBe(2));
    await page.refuse(500);
    await waitFor(() =>
      expect(page.client.getQueryState(keyOf(ROW))?.fetchFailureReason).toBeInstanceOf(ApiError)
    );
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
  } finally {
    page.view.unmount();
  }
});

test("a row whose read the cache holds fresh is read again once it is held", async () => {
  const page = drawn([], { staleTime: Number.POSITIVE_INFINITY });
  try {
    act(() => {
      page.client.setQueryData(keyOf(ROW), "Words the list read");
    });
    page.view.rerender({ listed: NO_ROWS, rows: [ROW] });
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
  } finally {
    page.view.unmount();
  }
});

test("an item that leaves the held rows and is listed again stays withdrawn until a read that starts after the refusal succeeds", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    page.view.rerender({ listed: [ROW], rows: [] });
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
    await act(async () => {
      await page.client.fetchQuery({
        queryFn: async () => "Words read again",
        queryKey: keyOf(ROW),
      });
    });
    expect(page.withdrawn(ROW.id)).toBe(false);
  } finally {
    page.view.unmount();
  }
});

test("the words of an older read that land while a newer read is pending keep the item withdrawn", async () => {
  const page = drawn([ROW]);
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    const refusedAt = page.client.getQueryState(keyOf(ROW))?.errorUpdatedAt ?? 0;
    act(() => {
      void page.client.invalidateQueries({ queryKey: keyOf(ROW) });
    });
    await waitFor(() => expect(page.reads.length).toBe(2));
    act(() => {
      page.client.setQueryData(keyOf(ROW), "Words read before the refusal", {
        updatedAt: refusedAt - 1,
      });
    });
    await settle();
    expect(page.client.getQueryState(keyOf(ROW))?.status).toBe("success");
    expect(page.withdrawn(ROW.id)).toBe(true);
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("a refusal the cache holds when the row is held withdraws the item before its own read answers", async () => {
  const page = drawn([]);
  try {
    await act(async () => {
      await page.client.prefetchQuery({
        queryFn: () => Promise.reject(new ApiError(403, { error: "refused 403" })),
        queryKey: keyOf(ROW),
      });
    });
    expect(page.client.getQueryState(keyOf(ROW))?.status).toBe("error");
    page.view.rerender({ listed: NO_ROWS, rows: [ROW] });
    await waitFor(() => expect(page.reads.length).toBe(1));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("the item is withdrawn in the render that draws the refusal", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads: Answer[] = [];
  const query = queryOptions({
    queryFn: () => {
      const answer = Promise.withResolvers<string>();
      reads.push(answer);
      return answer.promise;
    },
    queryKey: keyOf(ROW),
  });
  const renders: { readonly refused: boolean; readonly withdrawn: boolean }[] = [];
  const view = renderHook(
    () => {
      const pane = useQuery({ ...query, enabled: false });
      const { hold, withdrawn } = useWithdrawnItems({
        idOf: (row: Row) => row.id,
        itemQuery: () => query,
        listed: () => undefined,
      });
      useLayoutEffect(() => hold([ROW]));
      renders.push({ refused: pane.status === "error", withdrawn: withdrawn(ROW.id) });
      return withdrawn;
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    await waitFor(() => expect(reads.length).toBe(1));
    await act(async () => {
      reads[0]?.reject(new ApiError(403, { error: "refused 403" }));
    });
    await waitFor(() => expect(view.result.current(ROW.id)).toBe(true));
    expect(renders.some((render) => render.refused && render.withdrawn)).toBe(true);
    expect(renders.filter((render) => render.refused && !render.withdrawn)).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a read of the item that started before the refusal and succeeds after it keeps the item withdrawn", async () => {
  const page = drawn([ROW]);
  const second: Row = { ...ROW, key: "second" };
  const older = Promise.withResolvers<string>();
  try {
    await waitFor(() => expect(page.reads.length).toBe(1));
    act(() => {
      void page.client.prefetchQuery({ queryFn: () => older.promise, queryKey: keyOf(second) });
    });
    await page.refuse(403);
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(true));
    page.view.rerender({ listed: NO_ROWS, rows: [second] });
    await settle();
    expect(page.reads.length).toBe(1);
    await act(async () => {
      older.resolve("Words read before the refusal");
    });
    await waitFor(() => expect(page.client.getQueryState(keyOf(second))?.status).toBe("success"));
    await settle();
    expect(page.withdrawn(ROW.id)).toBe(true);
    act(() => {
      void page.client.invalidateQueries({ queryKey: keyOf(second) });
    });
    await waitFor(() => expect(page.reads.length).toBe(2));
    await page.succeed("Words read after the refusal");
    await waitFor(() => expect(page.withdrawn(ROW.id)).toBe(false));
  } finally {
    page.view.unmount();
  }
});

test("a refusal the cache holds over earlier words withdraws the item in the render that the hold's own commit starts", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const query = queryOptions({
    queryFn: () => new Promise<string>(() => undefined),
    queryKey: keyOf(ROW),
  });
  const renders: { readonly held: boolean; readonly withdrawn: boolean }[] = [];
  const view = renderHook(
    ({ rows }: { rows: readonly Row[] }) => {
      const { hold, withdrawn } = useWithdrawnItems({
        idOf: (row: Row) => row.id,
        itemQuery: () => query,
        listed: () => undefined,
      });
      useLayoutEffect(() => hold(rows));
      renders.push({ held: rows.length > 0, withdrawn: withdrawn(ROW.id) });
      return withdrawn;
    },
    {
      initialProps: { rows: [] as readonly Row[] },
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    client.setQueryData(keyOf(ROW), "Words read before the refusal");
    await act(async () => {
      await client.prefetchQuery({
        queryFn: () => Promise.reject(new ApiError(403, { error: "refused 403" })),
        queryKey: keyOf(ROW),
      });
    });
    expect(client.getQueryState(keyOf(ROW))?.status).toBe("error");
    const before = renders.length;
    view.rerender({ rows: [ROW] });
    expect(renders.slice(before)).toEqual([
      { held: true, withdrawn: false },
      { held: true, withdrawn: true },
    ]);
  } finally {
    view.unmount();
  }
});

test("a listed row whose item a read refused stays listed until a page withdrew it, and then is withdrawn with no read of its own", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  await client
    .fetchQuery({
      queryFn: () => Promise.reject(new ApiError(403, { error: "refused 403" })),
      queryKey: keyOf(ROW),
    })
    .catch(() => undefined);
  let reads = 0;
  const view = renderHook(
    () =>
      useWithdrawnItems({
        idOf: (row: Row) => row.id,
        itemQuery: (row: Row) =>
          queryOptions({
            queryFn: () => {
              reads += 1;
              return Promise.resolve("words");
            },
            queryKey: keyOf(row),
          }),
        listed: (id) => (id === ROW.id ? ROW : undefined),
      }).withdrawn,
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    expect(view.result.current(ROW.id), "refused, listed, never withdrawn").toBe(false);
    keepItemRefusals(client).withdraw(itemOfRead(keyOf(ROW)) ?? "");
    expect(view.result.current(ROW.id), "refused, listed, once withdrawn").toBe(true);
    expect(view.result.current("item-b")).toBe(false);
    await settle();
    expect(reads, "no read for a listed row").toBe(0);
  } finally {
    view.unmount();
  }
});

async function readAgain(client: QueryClient, answer: () => Promise<string>): Promise<void> {
  await act(async () => {
    await client
      .fetchQuery(queryOptions({ queryFn: answer, queryKey: keyOf(ROW), staleTime: 0 }))
      .catch(() => undefined);
  });
}

test("a held row whose read is out when the page goes is withdrawn when that read is refused after it", async () => {
  const page = drawn([ROW]);
  const refusals = keepItemRefusals(page.client);
  const item = itemOfRead(keyOf(ROW)) ?? "";
  await waitFor(() => expect(page.reads.length).toBe(1));
  page.view.unmount();
  expect(refusals.withdrawn(item), "while the read is out").toBe(false);
  await page.refuse(403);
  expect(refusals.refused(item)).toBe(true);
  expect(refusals.withdrawn(item)).toBe(true);
});

test("a row the page stopped holding while its read was out is not withdrawn when that read is refused after the page goes", async () => {
  const page = drawn([ROW]);
  const refusals = keepItemRefusals(page.client);
  const item = itemOfRead(keyOf(ROW)) ?? "";
  await waitFor(() => expect(page.reads.length).toBe(1));
  page.view.rerender({ listed: NO_ROWS, rows: NO_ROWS });
  page.view.unmount();
  await page.refuse(403);
  expect(refusals.refused(item)).toBe(true);
  expect(refusals.withdrawn(item)).toBe(false);
});

test("a held row whose read answered before the page went is not withdrawn by a later refusal", async () => {
  const page = drawn([ROW]);
  const refusals = keepItemRefusals(page.client);
  const item = itemOfRead(keyOf(ROW)) ?? "";
  await waitFor(() => expect(page.reads.length).toBe(1));
  await page.succeed("words");
  page.view.unmount();
  await readAgain(page.client, () => Promise.reject(new ApiError(403, { error: "refused" })));
  expect(refusals.refused(item)).toBe(true);
  expect(refusals.withdrawn(item)).toBe(false);
});

test("a held row's read that the page's going aborts is no refusal, and a later refusal withdraws nothing", async () => {
  const page = drawn([ROW], { abortable: true });
  const refusals = keepItemRefusals(page.client);
  const item = itemOfRead(keyOf(ROW)) ?? "";
  await waitFor(() => expect(page.reads.length).toBe(1));
  page.view.unmount();
  await settle();
  expect(page.client.getQueryState(keyOf(ROW))?.fetchStatus, "the read was aborted").toBe("idle");
  expect(refusals.refused(item)).toBe(false);
  expect(refusals.withdrawn(item)).toBe(false);
  await readAgain(page.client, () => Promise.reject(new ApiError(403, { error: "refused" })));
  expect(refusals.refused(item)).toBe(true);
  expect(refusals.withdrawn(item)).toBe(false);
});

test("a read that is out when the page goes and is then cancelled is no refusal, and a later refusal withdraws nothing", async () => {
  const page = drawn([ROW]);
  const refusals = keepItemRefusals(page.client);
  const item = itemOfRead(keyOf(ROW)) ?? "";
  await waitFor(() => expect(page.reads.length).toBe(1));
  page.view.unmount();
  expect(page.client.getQueryState(keyOf(ROW))?.fetchStatus, "the read is out").toBe("fetching");
  await act(async () => {
    await page.client.cancelQueries({ queryKey: keyOf(ROW) });
  });
  await page.refuse(403);
  expect(refusals.refused(item), "the cancelled read's late answer").toBe(false);
  await readAgain(page.client, () => Promise.reject(new ApiError(403, { error: "refused" })));
  expect(refusals.refused(item)).toBe(true);
  expect(refusals.withdrawn(item)).toBe(false);
});

test("an item withdrawn after the page went comes back once a read of it that started after the refusal succeeds", async () => {
  const page = drawn([ROW]);
  const refusals = keepItemRefusals(page.client);
  const item = itemOfRead(keyOf(ROW)) ?? "";
  await waitFor(() => expect(page.reads.length).toBe(1));
  page.view.unmount();
  await page.refuse(403);
  expect(refusals.withdrawn(item)).toBe(true);
  await readAgain(page.client, async () => "words again");
  expect(refusals.refused(item)).toBe(false);
  expect(refusals.withdrawn(item)).toBe(false);
});
